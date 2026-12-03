//! Ring buffer tests R01–R04 and C09 (docs/TESTING.md).

use netprof::netio::{InterfaceStat, Name};
use netprof::ring::{Ring, Sample};
use std::alloc::{GlobalAlloc, Layout, System};
use std::cell::Cell;

/// Counts allocations made on the current thread, so tests running in
/// parallel do not disturb each other.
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

fn allocs() -> u64 {
    ALLOCS.with(|c| c.get())
}

fn stats(n: usize, v: u64) -> Vec<InterfaceStat> {
    (0..n)
        .map(|i| InterfaceStat {
            name: Name::new(format!("eth{i}").as_bytes()).unwrap(),
            rx_bytes: v,
            ..Default::default()
        })
        .collect()
}

#[test]
fn r01_overwrite_oldest() {
    let r = Ring::new(4, 2);
    for i in 1..=7u64 {
        r.push(i as i64 * 10, 1, &stats(2, i));
    }
    let mut dst = vec![Sample::default(); 8];
    let (n, lost) = r.since(3, &mut dst);
    assert_eq!((n, lost), (4, 0));
    let seqs: Vec<u64> = dst[..n].iter().map(|s| s.seq).collect();
    assert_eq!(seqs, [4, 5, 6, 7]);
    assert_eq!(dst[3].stats[0].rx_bytes, 7);
    assert_eq!(dst[0].t, 40);
}

#[test]
fn r02_reader_told_how_many_were_lost() {
    let r = Ring::new(4, 1);
    for i in 1..=10u64 {
        r.push(i as i64, 0, &stats(1, i));
    }
    let mut dst = vec![Sample::default(); 8];
    // Oldest kept is seq 7; asking after 2 loses 3..=6.
    let (n, lost) = r.since(2, &mut dst);
    assert_eq!((n, lost), (4, 4));
    assert_eq!(dst[0].seq, 7);
    // Nothing new after the newest.
    assert_eq!(r.since(10, &mut dst), (0, 0));
    // A short destination returns the oldest first and leaves the rest.
    let mut two = vec![Sample::default(); 2];
    assert_eq!(r.since(6, &mut two), (2, 0));
    assert_eq!((two[0].seq, two[1].seq), (7, 8));
}

#[test]
fn r03_latest_before_push_and_minimum_capacity() {
    for cap in [0, 1, 2] {
        let r = Ring::new(cap, 0);
        assert_eq!(r.cap(), 2);
        let mut s = Sample::default();
        assert!(!r.latest(&mut s));
        r.push(5, 0, &stats(1, 9));
        assert!(r.latest(&mut s));
        assert_eq!((s.seq, s.t, s.stats[0].rx_bytes), (1, 5, 9));
    }
}

#[test]
fn r04_push_does_not_allocate() {
    let r = Ring::new(64, 8);
    let st = stats(8, 1);
    for _ in 0..64 {
        r.push(0, 0, &st); // first lap touches every slot
    }
    let before = allocs();
    for i in 0..10_000 {
        r.push(i, 0, &st);
    }
    assert_eq!(allocs() - before, 0, "push allocated");

    // Readers that reuse their buffers do not allocate either.
    // (vec! clones drop spare capacity, so warm the buffers with one read.)
    let mut dst = vec![Sample::default(); 16];
    let mut latest = Sample::default();
    r.since(0, &mut dst);
    r.latest(&mut latest);
    let before = allocs();
    for _ in 0..100 {
        r.since(10_000, &mut dst);
        r.latest(&mut latest);
    }
    assert_eq!(allocs() - before, 0, "readers allocated");
}

#[test]
fn c09_more_interfaces_than_headroom_grows_once() {
    let r = Ring::new(4, 2);
    let big = stats(40, 1);
    for _ in 0..4 {
        r.push(0, 0, &big); // each slot grows once
    }
    let before = allocs();
    for _ in 0..100 {
        r.push(0, 0, &big);
    }
    assert_eq!(allocs() - before, 0);
    let mut s = Sample::default();
    r.latest(&mut s);
    assert_eq!(s.stats.len(), 40);
}
