//! The sampler's clock (ports internal/sampler/clock*.go).

/// Monotonic nanoseconds with an absolute-deadline sleep.
pub trait Clock {
    fn now(&mut self) -> i64;
    /// Blocks until now() >= deadline; returns at once if it has passed.
    fn sleep_until(&mut self, deadline: i64);
}

/// CLOCK_MONOTONIC and clock_nanosleep(TIMER_ABSTIME), so the period does not
/// drift and timestamps compare with other tools on the host.
#[derive(Clone, Copy, Default)]
pub struct SystemClock;

#[cfg(target_os = "linux")]
impl Clock for SystemClock {
    fn now(&mut self) -> i64 {
        mono_now()
    }
    fn sleep_until(&mut self, deadline: i64) {
        use rustix::thread::{ClockId, clock_nanosleep_absolute};
        let ts = rustix::time::Timespec {
            tv_sec: deadline.div_euclid(1_000_000_000),
            tv_nsec: deadline.rem_euclid(1_000_000_000) as _,
        };
        // EINTR restarts the same absolute sleep, so the deadline never shifts.
        while let Err(rustix::io::Errno::INTR) = clock_nanosleep_absolute(ClockId::Monotonic, &ts) {
        }
    }
}

/// CLOCK_MONOTONIC in ns.
#[cfg(target_os = "linux")]
pub fn mono_now() -> i64 {
    let ts = rustix::time::clock_gettime(rustix::time::ClockId::Monotonic);
    ts.tv_sec as i64 * 1_000_000_000 + ts.tv_nsec as i64
}

#[cfg(not(target_os = "linux"))]
pub fn mono_now() -> i64 {
    use std::sync::OnceLock;
    use std::time::Instant;
    static BASE: OnceLock<Instant> = OnceLock::new();
    BASE.get_or_init(Instant::now).elapsed().as_nanos() as i64
}

#[cfg(not(target_os = "linux"))]
impl Clock for SystemClock {
    fn now(&mut self) -> i64 {
        mono_now()
    }
    fn sleep_until(&mut self, deadline: i64) {
        let d = deadline - mono_now();
        if d > 0 {
            std::thread::sleep(std::time::Duration::from_nanos(d as u64));
        }
    }
}

/// Wall-clock Unix ns.
pub fn wall_now() -> i64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_nanos() as i64)
        .unwrap_or(0)
}

/// A clock that only moves when the sampler sleeps: every deadline is met
/// exactly unless `late` says the n-th sleep (0-based) woke late. Used by
/// replay mode and tests.
pub struct FakeClock {
    pub now: i64,
    pub sleeps: u64,
    pub late: std::collections::HashMap<u64, i64>,
}

impl Clock for FakeClock {
    fn now(&mut self) -> i64 {
        self.now
    }
    fn sleep_until(&mut self, deadline: i64) {
        if deadline > self.now {
            self.now = deadline;
        }
        self.now += self.late.get(&self.sleeps).copied().unwrap_or(0);
        self.sleeps += 1;
    }
}
