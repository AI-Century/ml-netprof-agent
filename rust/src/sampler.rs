//! Fixed-rate sampler (docs/CONTRACT.md §3). Ports internal/sampler/sampler.go
//! one function at a time: same deadline arithmetic, same skip-ahead and
//! degraded-gap rules.

use crate::clock::Clock;
use crate::netio::{InterfaceStat, Source};
use crate::ring::Ring;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicI64, AtomicU64, Ordering::Relaxed};

pub const MAX_RATE_HZ: f64 = 10000.0;
pub const MAX_BUFFER_SAMPLES: f64 = 10_000_000.0;
pub const DEFAULT_DEGRADED_GAP_NS: i64 = 150_000_000;

#[derive(Clone, Debug)]
pub struct Config {
    pub rate_hz: f64,
    pub buffer_seconds: f64,
    pub include: Vec<Vec<u8>>,
    /// 0 means DEFAULT_DEGRADED_GAP_NS.
    pub degraded_gap_ns: i64,
}

/// rate_hz in (0, 10000], buffer_seconds > 0, at most 10 million samples.
pub fn validate(rate_hz: f64, buffer_seconds: f64) -> Result<(), String> {
    if !(rate_hz > 0.0 && rate_hz <= MAX_RATE_HZ) {
        return Err(format!(
            "sampler: rate_hz {rate_hz} out of range (0, {MAX_RATE_HZ}]"
        ));
    }
    // Written so NaN fails too.
    #[allow(clippy::neg_cmp_op_on_partial_ord)]
    if !(buffer_seconds > 0.0) {
        return Err(format!(
            "sampler: buffer_seconds {buffer_seconds} must be > 0"
        ));
    }
    if rate_hz * buffer_seconds > MAX_BUFFER_SAMPLES {
        return Err(format!(
            "sampler: rate_hz × buffer_seconds = {} samples, more than {MAX_BUFFER_SAMPLES}",
            rate_hz * buffer_seconds
        ));
    }
    Ok(())
}

/// Running counts, shared with the writer and /metrics threads.
#[derive(Default, Debug)]
pub struct Counters {
    pub samples: AtomicU64,
    pub missed: AtomicU64,
    pub read_errors: AtomicU64,
    pub degraded: AtomicU64,
    pub malformed: AtomicU64,
    pub last_t: AtomicI64,
    pub origin_mono: AtomicI64,
    pub origin_wall: AtomicI64,
    pub started: AtomicBool,
}

pub struct Sampler<S: Source, C: Clock> {
    src: S,
    clock: C,
    include: Vec<Vec<u8>>,
    rate_hz: f64,
    period: i64,
    degraded_gap: i64,
    ring: Arc<Ring>,
    counters: Arc<Counters>,
    probe: Vec<InterfaceStat>,
    scratch: Vec<InterfaceStat>,
}

impl<S: Source, C: Clock> Sampler<S, C> {
    /// Validates cfg and reads src once to size the ring.
    pub fn new(mut src: S, cfg: Config, clock: C) -> Result<Self, String> {
        validate(cfg.rate_hz, cfg.buffer_seconds)?;
        let period = (1e9 / cfg.rate_hz) as i64;
        if period < 1 {
            return Err("sampler: period rounds to zero".into());
        }
        let mut probe = Vec::new();
        src.stats(&cfg.include, &mut probe)
            .map_err(|e| format!("sampler: first read: {e}"))?;
        let capacity = (cfg.rate_hz * cfg.buffer_seconds + 0.5) as usize;
        let ifaces = probe.len() + 4;
        let counters = Arc::new(Counters::default());
        counters.malformed.store(src.malformed(), Relaxed);
        Ok(Sampler {
            src,
            clock,
            include: cfg.include,
            rate_hz: cfg.rate_hz,
            period,
            degraded_gap: if cfg.degraded_gap_ns == 0 {
                DEFAULT_DEGRADED_GAP_NS
            } else {
                cfg.degraded_gap_ns
            },
            ring: Arc::new(Ring::new(capacity, ifaces)),
            counters,
            scratch: Vec::with_capacity(ifaces),
            probe,
        })
    }

    pub fn ring(&self) -> Arc<Ring> {
        self.ring.clone()
    }
    pub fn counters(&self) -> Arc<Counters> {
        self.counters.clone()
    }
    pub fn rate_hz(&self) -> f64 {
        self.rate_hz
    }
    pub fn period(&self) -> i64 {
        self.period
    }
    pub fn degraded_gap(&self) -> i64 {
        self.degraded_gap
    }
    pub fn probe(&self) -> &[InterfaceStat] {
        &self.probe
    }
    pub fn clock_mut(&mut self) -> &mut C {
        &mut self.clock
    }
    pub fn source(&self) -> &S {
        &self.src
    }

    /// Samples until `stop` is set (checked once per period). `wall_ns` is
    /// read once, at the same moment as the monotonic origin.
    pub fn run(&mut self, stop: &AtomicBool, wall_ns: impl FnOnce() -> i64) {
        let start = self.clock.now();
        self.counters.origin_mono.store(start, Relaxed);
        self.counters.origin_wall.store(wall_ns(), Relaxed);
        self.counters
            .started
            .store(true, std::sync::atomic::Ordering::Release);

        let mut k: i64 = 0;
        let mut last: Option<i64> = None;
        while !stop.load(Relaxed) {
            let deadline = start + k * self.period;
            self.clock.sleep_until(deadline);
            let now = self.clock.now();
            // Skip ahead to the slot that contains now instead of reading
            // several times to catch up.
            let late = now - deadline;
            if late >= self.period {
                let skip = late / self.period;
                self.counters.missed.fetch_add(skip as u64, Relaxed);
                k += skip;
            }
            k += 1;

            let res = self.src.stats(&self.include, &mut self.scratch);
            let end = self.clock.now();
            self.counters.malformed.store(self.src.malformed(), Relaxed);
            if res.is_err() {
                self.counters.read_errors.fetch_add(1, Relaxed);
                continue;
            }
            if let Some(prev) = last
                && now - prev > self.degraded_gap
            {
                self.counters.degraded.fetch_add(1, Relaxed);
            }
            last = Some(now);
            self.ring.push(now, end - now, &self.scratch);
            self.counters.last_t.store(now, Relaxed);
            self.counters.samples.fetch_add(1, Relaxed);
        }
    }
}
