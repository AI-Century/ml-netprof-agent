//! P20 (docs/TESTING.md): reading and parsing /proc/net/dev allocate
//! nothing once the provider has warmed up (O2).

use netprof::netio::{Parser, ProcProvider, Source};
use std::alloc::{GlobalAlloc, Layout, System};
use std::cell::Cell;

/// Counts allocations on the current thread only.
struct Counting;
thread_local! {
    static ALLOCS: Cell<u64> = const { Cell::new(0) };
}
unsafe impl GlobalAlloc for Counting {
    unsafe fn alloc(&self, l: Layout) -> *mut u8 {
        ALLOCS.with(|c| c.set(c.get() + 1));
        unsafe { System.alloc(l) }
    }
    unsafe fn dealloc(&self, p: *mut u8, l: Layout) {
        unsafe { System.dealloc(p, l) }
    }
    unsafe fn realloc(&self, p: *mut u8, l: Layout, n: usize) -> *mut u8 {
        ALLOCS.with(|c| c.set(c.get() + 1));
        unsafe { System.realloc(p, l, n) }
    }
}
#[global_allocator]
static A: Counting = Counting;

#[test]
fn p20_read_and_parse_do_not_allocate() {
    let d = std::env::temp_dir().join(format!("netprof-test-p20-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    std::fs::create_dir_all(d.join("proc/net")).unwrap();
    let mut body = String::from("Inter-|\n face |\n");
    for i in 0..1000 {
        body += &format!("  veth{i:05}: {i} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n");
    }
    std::fs::write(d.join("proc/net/dev"), body).unwrap();
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut parser = Parser::default();
    let mut out = Vec::new();
    let mut step = || {
        let data = p.read().unwrap();
        assert_eq!(parser.parse(data, &[], &mut out), 0);
    };
    step();
    let before = ALLOCS.with(|c| c.get());
    for _ in 0..50 {
        step();
    }
    assert_eq!(
        ALLOCS.with(|c| c.get()) - before,
        0,
        "read + parse allocated"
    );
    assert_eq!(out.len(), 1000);
}

#[test]
fn s12_full_read_with_cached_transport_does_not_allocate() {
    let d = std::env::temp_dir().join(format!("netprof-test-s12-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    std::fs::create_dir_all(d.join("proc/net")).unwrap();
    let mut body = String::from("Inter-|\n face |\n");
    for i in 0..1000 {
        body += &format!("  veth{i:05}: {i} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n");
    }
    std::fs::write(d.join("proc/net/dev"), body).unwrap();
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut out = Vec::new();
    p.stats(&[], &mut out).unwrap();
    let before = ALLOCS.with(|c| c.get());
    for _ in 0..50 {
        p.stats(&[], &mut out).unwrap();
    }
    assert_eq!(
        ALLOCS.with(|c| c.get()) - before,
        0,
        "a full read allocated"
    );
    assert_eq!(out.len(), 1000);
}

#[test]
fn c15_stats_at_does_not_allocate() {
    let d = std::env::temp_dir().join(format!("netprof-test-c15-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    std::fs::create_dir_all(d.join("proc/net")).unwrap();
    let mut body = String::from("Inter-|\n face |\n");
    for i in 0..1000 {
        body += &format!("  veth{i:05}: {i} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n");
    }
    std::fs::write(d.join("proc/net/dev"), body).unwrap();
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut out = Vec::new();
    let mut t = 0;
    p.stats_at(t, &[], &mut out).unwrap();
    let before = ALLOCS.with(|c| c.get());
    for _ in 0..50 {
        t += 10_000_000;
        p.stats_at(t, &[], &mut out).unwrap();
    }
    assert_eq!(
        ALLOCS.with(|c| c.get()) - before,
        0,
        "a read with the glitch check allocated"
    );
}
