//! Benchmarks B01-B06 (docs/TESTING.md §B), the Rust twins of the Go
//! benchmarks with the same names over the same fixtures (bench/fixtures).
//! Besides criterion's timings, this writes allocations per operation to
//! target/bench-allocs.json (or $NETPROF_BENCH_ALLOCS), counted with a
//! wrapping global allocator. CI timings are a regression check only.

use criterion::{BenchmarkId, Criterion, Throughput};
use netprof::jsonl::push_sample;
use netprof::netio::{InterfaceStat, Parser, ProcProvider, Source};
use netprof::ring::{Ring, Sample};
use std::alloc::{GlobalAlloc, Layout, System};
use std::hint::black_box;
use std::path::PathBuf;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};

struct Counting;
static ALLOCS: AtomicU64 = AtomicU64::new(0);
unsafe impl GlobalAlloc for Counting {
    unsafe fn alloc(&self, l: Layout) -> *mut u8 {
        ALLOCS.fetch_add(1, Relaxed);
        unsafe { System.alloc(l) }
    }
    unsafe fn dealloc(&self, p: *mut u8, l: Layout) {
        unsafe { System.dealloc(p, l) }
    }
    unsafe fn realloc(&self, p: *mut u8, l: Layout, n: usize) -> *mut u8 {
        ALLOCS.fetch_add(1, Relaxed);
        unsafe { System.realloc(p, l, n) }
    }
}
#[global_allocator]
static A: Counting = Counting;

const SIZES: [&str; 2] = ["small", "large"];

fn fixtures() -> PathBuf {
    std::env::var_os("NETPROF_BENCH_FIXTURES")
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("../bench/fixtures"))
}

fn provider(size: &str) -> ProcProvider {
    let root = fixtures().join(size);
    ProcProvider::new(root.join("proc"), root.join("sys"))
}

fn stats_of(size: &str) -> Vec<InterfaceStat> {
    let mut out = Vec::new();
    provider(size).stats(&[], &mut out).expect("fixture");
    out
}

/// Allocations per call of f, averaged over n calls after one warm-up.
fn allocs_per_op(n: u64, mut f: impl FnMut()) -> f64 {
    f();
    let before = ALLOCS.load(Relaxed);
    for _ in 0..n {
        f();
    }
    (ALLOCS.load(Relaxed) - before) as f64 / n as f64
}

/// Each benchmark as (group, size, closure), so criterion and the
/// allocation count run the same code.
/// A benchmark: its group, its fixture size, and one operation.
type Case = (&'static str, &'static str, Box<dyn FnMut()>);

fn cases() -> Vec<Case> {
    let mut v: Vec<Case> = Vec::new();
    for size in SIZES {
        let mut p = provider(size);
        v.push((
            "Read",
            size,
            Box::new(move || {
                black_box(p.read().unwrap());
            }),
        ));

        let data = std::fs::read(fixtures().join(size).join("proc/net/dev")).unwrap();
        let mut parser = Parser::default();
        let mut out = Vec::new();
        v.push((
            "Parse",
            size,
            Box::new(move || {
                black_box(parser.parse(&data, &[], &mut out));
            }),
        ));

        // B03: setting every interface's transport for one read (O3: from
        // the cache once each interface has been seen).
        let mut p = provider(size);
        let mut st = Vec::new();
        p.stats(&[], &mut st).expect("fixture");
        v.push((
            "Transport",
            size,
            Box::new(move || {
                p.apply_transport(&mut st);
                black_box(&st);
            }),
        ));

        let mut p = provider(size);
        let mut out = Vec::new();
        v.push((
            "Stats",
            size,
            Box::new(move || {
                p.stats(&[], &mut out).unwrap();
                black_box(&out);
            }),
        ));

        let st = stats_of(size);
        let ring = Ring::new(256, st.len() + 4);
        let mut i = 0i64;
        v.push((
            "RingPush",
            size,
            Box::new(move || {
                i += 1;
                black_box(ring.push(i, 0, &st));
            }),
        ));

        let mut p = provider(size);
        let mut out = Vec::new();
        let ring = Ring::new(256, stats_of(size).len() + 4);
        let mut i = 0i64;
        v.push((
            "Tick",
            size,
            Box::new(move || {
                p.stats(&[], &mut out).unwrap();
                i += 1;
                black_box(ring.push(i, 0, &out));
            }),
        ));

        let s = Sample {
            seq: 1,
            t: 1_000_000_000,
            read_ns: 0,
            stats: stats_of(size),
        };
        let mut buf = Vec::with_capacity(1 << 20);
        v.push((
            "Encode",
            size,
            Box::new(move || {
                buf.clear();
                push_sample(&mut buf, 1_764_700_000_000_000_000, &s);
                black_box(&buf);
            }),
        ));
    }
    v
}

fn main() {
    let mut c = Criterion::default().configure_from_args();
    let mut allocs = Vec::new();
    for (group, size, mut f) in cases() {
        let id = format!("{group}/{size}");
        let mut g = c.benchmark_group(group);
        if group == "Parse" {
            let n = std::fs::metadata(fixtures().join(size).join("proc/net/dev"))
                .unwrap()
                .len();
            g.throughput(Throughput::Bytes(n));
        }
        g.bench_function(BenchmarkId::from_parameter(size), |b| b.iter(&mut f));
        g.finish();
        let n = if size == "large" { 200 } else { 5_000 };
        allocs.push(format!("  \"{id}\": {}", allocs_per_op(n, &mut f)));
    }
    c.final_summary();
    let out = std::env::var_os("NETPROF_BENCH_ALLOCS")
        .map(PathBuf::from)
        .unwrap_or_else(|| {
            PathBuf::from(env!("CARGO_MANIFEST_DIR")).join("target/bench-allocs.json")
        });
    if let Some(dir) = out.parent() {
        let _ = std::fs::create_dir_all(dir);
    }
    std::fs::write(&out, format!("{{\n{}\n}}\n", allocs.join(",\n"))).expect("write allocs");
}
