//! O9 glitch check (docs/TESTING.md C07, C11–C16), the same cases as
//! internal/netio/glitch_test.go and internal/sampler/glitch_test.go.

use netprof::clock::FakeClock;
use netprof::metrics::Exporter;
use netprof::netio::{Glitch, InterfaceStat, Name, ProcProvider, Source, over_link};
use netprof::ring::Sample;
use netprof::sampler::{Config, MAX_PENDING_GLITCHES, Sampler};
use std::io;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};

const HEADER: &str = "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n";
const MS: i64 = 1_000_000;

#[test]
fn c11_over_link_boundary() {
    let cases: &[(u64, i64, i64, bool)] = &[
        (250_000, 1000, 1_000_000, false),
        (250_001, 1000, 1_000_000, true),
        (1 << 32, 1000, 10_000_000, true),
        (1 << 32, 1000, 40_000_000_000, false),
        (1 << 63, 1 << 62, 1 << 62, false),
        (u64::MAX, 1, 1 << 62, true),
        (1 << 40, 0, 10, false),
        (1 << 40, -1, 10, false),
        (1 << 40, 1000, 0, false),
    ];
    for &(d, m, e, want) in cases {
        assert_eq!(over_link(d, m, e), want, "over_link({d}, {m}, {e})");
    }
}

struct Rig {
    proc_: PathBuf,
    sys: PathBuf,
    p: ProcProvider,
    out: Vec<InterfaceStat>,
}

fn rig(tag: &str, speeds: &[(&str, &str)]) -> Rig {
    let d = std::env::temp_dir().join(format!("netprof-test-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    for (n, s) in speeds {
        let p = d.join("sys/class/net").join(n);
        std::fs::create_dir_all(&p).unwrap();
        std::fs::write(p.join("speed"), s).unwrap();
    }
    std::fs::create_dir_all(d.join("proc/net")).unwrap();
    Rig {
        p: ProcProvider::new(d.join("proc"), d.join("sys")),
        proc_: d.join("proc"),
        sys: d.join("sys"),
        out: Vec::new(),
    }
}

impl Rig {
    fn read(&mut self, at: i64, rows: &[(&str, u64, u64)]) -> Vec<Glitch> {
        let mut body = String::from(HEADER);
        for (n, rx, tx) in rows {
            body += &format!("{n}: {rx} 1 0 0 0 0 0 0 {tx} 1 0 0 0 0 0 0\n");
        }
        std::fs::write(self.proc_.join("net/dev"), body).unwrap();
        self.p.stats_at(at, &[], &mut self.out).unwrap();
        let mut g = Vec::new();
        self.p.take_glitches(&mut g);
        g
    }
}

fn name(s: &str) -> Name {
    Name::new(s.as_bytes()).unwrap()
}

#[test]
fn c12_batch_updates_are_not_glitches() {
    let mut r = rig("c12", &[("eth0", "1000\n")]);
    r.read(0, &[("eth0", 0, 0)]);
    for k in 1..4 {
        assert!(r.read(k * 10 * MS, &[("eth0", 0, 0)]).is_empty());
    }
    assert!(r.read(40 * MS, &[("eth0", 4_500_000, 0)]).is_empty());
    let g = r.read(50 * MS, &[("eth0", 9_000_000, 0)]);
    assert_eq!(
        g,
        [Glitch {
            name: name("eth0"),
            dir: 0,
            delta: 4_500_000,
            elapsed_ns: 10 * MS,
            link_mbps: 1000
        }]
    );
}

#[test]
fn c13_drops_are_not_glitches() {
    let mut r = rig("c13", &[("eth0", "1000\n")]);
    r.read(0, &[("eth0", (1 << 32) - 96, 1 << 40)]);
    assert!(r.read(10 * MS, &[("eth0", 100, 0)]).is_empty());
    assert!(r.read(20 * MS, &[("eth0", 200, 1000)]).is_empty());
    let g = r.read(30 * MS, &[("eth0", 200, 1000 + (1 << 32))]);
    assert_eq!(g.len(), 1);
    assert_eq!((g[0].dir_name(), g[0].delta), ("tx", 1 << 32));
}

#[test]
fn c14_speed_read_when_found() {
    let mut r = rig("c14", &[("eth0", "-1\n"), ("eth1", "100\n")]);
    r.read(0, &[("eth0", 0, 0), ("eth1", 0, 0)]);
    let g = r.read(10 * MS, &[("eth0", 1 << 40, 0), ("eth1", 1 << 32, 0)]);
    assert_eq!(g.len(), 1);
    assert_eq!(g[0].name, name("eth1"));
    r.read(20 * MS, &[("eth0", 1 << 40, 0)]);
    std::fs::write(r.sys.join("class/net/eth1/speed"), "400000\n").unwrap();
    assert!(
        r.read(30 * MS, &[("eth0", 1 << 40, 0), ("eth1", 1 << 33, 0)])
            .is_empty()
    );
    let g = r.read(
        40 * MS,
        &[("eth0", 1 << 40, 0), ("eth1", (1 << 33) + (1 << 32), 0)],
    );
    assert_eq!(g.len(), 1);
    assert_eq!(g[0].link_mbps, 400000);
    // stats without a time neither checks nor disturbs the state.
    std::fs::write(
        r.proc_.join("net/dev"),
        format!(
            "{HEADER}eth1: {} 1 0 0 0 0 0 0 0 1 0 0 0 0 0 0\n",
            1u64 << 34
        ),
    )
    .unwrap();
    r.p.stats(&[], &mut r.out).unwrap();
    let mut g = Vec::new();
    r.p.take_glitches(&mut g);
    assert!(g.is_empty());
}

/// Reports `per_call` glitches on every sampling read and stops after
/// `limit` reads.
struct Glitchy {
    reads: u64,
    limit: u64,
    per_call: usize,
    stop: Arc<AtomicBool>,
    at: Vec<i64>,
    pending: Vec<Glitch>,
}

impl Source for Glitchy {
    fn stats(&mut self, _: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()> {
        self.reads += 1;
        if self.reads > self.limit {
            self.stop.store(true, Relaxed);
        }
        out.clear();
        out.push(InterfaceStat {
            name: name("eth0"),
            ..Default::default()
        });
        Ok(())
    }
    fn stats_at(
        &mut self,
        t: i64,
        include: &[Vec<u8>],
        out: &mut Vec<InterfaceStat>,
    ) -> io::Result<()> {
        self.at.push(t);
        for i in 0..self.per_call {
            self.pending.push(Glitch {
                name: name("eth0"),
                dir: (i % 2) as u8,
                delta: 1 << 32,
                elapsed_ns: 10 * MS,
                link_mbps: 1000,
            });
        }
        self.stats(include, out)
    }
    fn take_glitches(&mut self, dst: &mut Vec<Glitch>) {
        dst.append(&mut self.pending);
    }
}

fn run(per_call: usize, n: u64, queue: bool) -> Sampler<Glitchy, FakeClock> {
    let stop = Arc::new(AtomicBool::new(false));
    let src = Glitchy {
        reads: 0,
        limit: n,
        per_call,
        stop: stop.clone(),
        at: Vec::new(),
        pending: Vec::new(),
    };
    let cfg = Config {
        rate_hz: 100.0,
        buffer_seconds: 100.0,
        include: vec![],
        degraded_gap_ns: 0,
    };
    let clock = FakeClock {
        now: 1_000 * MS,
        sleeps: 0,
        late: Default::default(),
    };
    let mut s = Sampler::new(src, cfg, clock).unwrap();
    if queue {
        s.counters().enable_glitch_events();
    }
    s.run(&stop, || 0);
    s
}

fn render(s: &Sampler<Glitchy, FakeClock>) -> String {
    Exporter {
        counters: s.counters(),
        ring: s.ring(),
        rate_hz: 100.0,
        degraded_gap_ns: 0,
    }
    .render(&mut Sample::default())
}

#[test]
fn c16_sampler_counts_and_queues_glitches() {
    let s = run(3, 4, true);
    let c = s.counters();
    let mut ev = Vec::new();
    c.take_glitch_events(&mut ev);
    assert_eq!(ev.len(), 12);
    let mut samples = vec![Sample::default(); 8];
    let (k, _) = s.ring().since(0, &mut samples);
    assert_eq!(k, 4);
    for (i, e) in ev.iter().enumerate() {
        assert_eq!(e.t, samples[i / 3].t);
        assert_eq!(e.t, s.source().at[i / 3]);
    }
    let mut again = Vec::new();
    c.take_glitch_events(&mut again);
    assert!(again.is_empty());
    assert_eq!(c.glitch_counts(), [(name("eth0"), [8, 4])]);
    let text = render(&s);
    assert!(text.contains("# TYPE ml_net_counter_glitches_total counter\n"));
    assert!(
        text.contains("ml_net_counter_glitches_total{direction=\"rx\",interface=\"eth0\"} 8\n")
    );
    assert!(
        text.contains("ml_net_counter_glitches_total{direction=\"tx\",interface=\"eth0\"} 4\n")
    );
}

#[test]
fn c16_queue_off_and_capped() {
    let s = run(1, 3, false);
    let mut ev = Vec::new();
    s.counters().take_glitch_events(&mut ev);
    assert!(ev.is_empty());
    assert_eq!(s.counters().glitch_counts()[0].1[0], 3);

    let s = run(1000, 5, true);
    s.counters().take_glitch_events(&mut ev);
    assert_eq!(ev.len(), MAX_PENDING_GLITCHES);
    let c = s.counters().glitch_counts()[0].1;
    assert_eq!(c[0] + c[1], 5000);

    let s = run(0, 3, true);
    assert!(!render(&s).contains("ml_net_counter_glitches_total"));
}
