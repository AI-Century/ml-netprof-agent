//! Preallocated ring of timestamped samples (docs/CONTRACT.md §4).
//! Ports internal/sampler/ring.go.

use crate::netio::InterfaceStat;
use std::sync::RwLock;

/// One read of every included interface.
#[derive(Clone, Debug, Default)]
pub struct Sample {
    /// Successful reads numbered from 1 with no gaps.
    pub seq: u64,
    /// Monotonic ns when the read started.
    pub t: i64,
    /// How long the read took, in ns.
    pub read_ns: i64,
    pub stats: Vec<InterfaceStat>,
}

impl Sample {
    /// Deep copy reusing self's allocation.
    pub fn copy_from(&mut self, src: &Sample) {
        self.seq = src.seq;
        self.t = src.t;
        self.read_ns = src.read_ns;
        self.stats.clear();
        self.stats.extend_from_slice(&src.stats);
    }
}

struct Inner {
    slots: Vec<Sample>,
    next: u64,
}

/// One writer, any number of readers. Slots and each slot's interface
/// storage are allocated up front, so `push` does not allocate while the
/// interface count fits.
pub struct Ring {
    inner: RwLock<Inner>,
    cap: usize,
}

impl Ring {
    /// `capacity` is raised to at least 2 and `ifaces` to at least 1.
    pub fn new(capacity: usize, ifaces: usize) -> Ring {
        let capacity = capacity.max(2);
        let ifaces = ifaces.max(1);
        let slots = (0..capacity)
            .map(|_| Sample {
                stats: Vec::with_capacity(ifaces),
                ..Sample::default()
            })
            .collect();
        Ring {
            inner: RwLock::new(Inner { slots, next: 1 }),
            cap: capacity,
        }
    }

    pub fn cap(&self) -> usize {
        self.cap
    }

    /// Stores a sample, overwriting the oldest once full, and returns its seq.
    pub fn push(&self, t: i64, read_ns: i64, stats: &[InterfaceStat]) -> u64 {
        let mut g = self.inner.write().unwrap_or_else(|e| e.into_inner());
        let seq = g.next;
        let i = ((seq - 1) % self.cap as u64) as usize;
        let slot = &mut g.slots[i];
        slot.seq = seq;
        slot.t = t;
        slot.read_ns = read_ns;
        slot.stats.clear();
        slot.stats.extend_from_slice(stats);
        g.next += 1;
        seq
    }

    /// Copies the newest sample into dst; false if nothing was pushed.
    pub fn latest(&self, dst: &mut Sample) -> bool {
        let g = self.inner.read().unwrap_or_else(|e| e.into_inner());
        if g.next == 1 {
            return false;
        }
        let i = ((g.next - 2) % self.cap as u64) as usize;
        dst.copy_from(&g.slots[i]);
        true
    }

    /// Copies samples with seq > after into dst, oldest first. Returns how
    /// many were copied and how many after `after` were already overwritten.
    pub fn since(&self, after: u64, dst: &mut [Sample]) -> (usize, u64) {
        let g = self.inner.read().unwrap_or_else(|e| e.into_inner());
        let cap = self.cap as u64;
        let oldest = if g.next > cap + 1 { g.next - cap } else { 1 };
        let mut first = after + 1;
        let mut lost = 0;
        if first < oldest {
            lost = oldest - first;
            first = oldest;
        }
        let mut n = 0;
        let mut seq = first;
        while seq < g.next && n < dst.len() {
            dst[n].copy_from(&g.slots[((seq - 1) % cap) as usize]);
            n += 1;
            seq += 1;
        }
        (n, lost)
    }
}
