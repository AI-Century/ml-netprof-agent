//! Sampler timing tests T03, T07, T08, T09, T11, plus M03 (docs/TESTING.md).
//! The fake clock makes the schedule exact; T09 and T11 use the real clock.

use netprof::clock::{FakeClock, SystemClock};
use netprof::jsonl::{StartInfo, Writer};
use netprof::metrics::Exporter;
use netprof::netio::{InterfaceStat, Name, Source};
use netprof::ring::Sample;
use netprof::sampler::{Config, Sampler, validate};
use std::collections::HashMap;
use std::io;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};
use std::time::{Duration, Instant};

/// Returns one interface; stops the run after `limit` sampling reads.
struct Fixed {
    reads: u64,
    limit: u64,
    stop: Arc<AtomicBool>,
    fail_at: Option<u64>,
}

impl Source for Fixed {
    fn stats(&mut self, _: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()> {
        self.reads += 1;
        if self.reads > self.limit {
            self.stop.store(true, Relaxed);
        }
        out.clear();
        if Some(self.reads) == self.fail_at {
            return Err(io::Error::other("injected"));
        }
        out.push(InterfaceStat {
            name: Name::new(b"eth0").unwrap(),
            rx_bytes: self.reads,
            ..Default::default()
        });
        Ok(())
    }
}

fn cfg(rate_hz: f64) -> Config {
    Config {
        rate_hz,
        buffer_seconds: 2000.0,
        include: vec![],
        degraded_gap_ns: 0,
    }
}

fn fake(late: &[(u64, i64)]) -> FakeClock {
    FakeClock {
        now: 1_000_000_000,
        sleeps: 0,
        late: late.iter().copied().collect::<HashMap<_, _>>(),
    }
}

/// Runs n sampling reads (plus the probe) and returns every stored sample.
fn run(
    rate_hz: f64,
    n: u64,
    late: &[(u64, i64)],
    fail_at: Option<u64>,
) -> (Vec<Sample>, u64, u64, u64) {
    let stop = Arc::new(AtomicBool::new(false));
    // reads counts the probe read too, so the run stops after read n+1.
    let src = Fixed {
        reads: 0,
        limit: n,
        stop: stop.clone(),
        fail_at,
    };
    let mut s = Sampler::new(src, cfg(rate_hz), fake(late)).unwrap();
    s.run(&stop, || 0);
    let ring = s.ring();
    let mut out = vec![Sample::default(); n as usize + 1];
    let (got, _) = ring.since(0, &mut out);
    out.truncate(got);
    let c = s.counters();
    (
        out,
        c.missed.load(Relaxed),
        c.read_errors.load(Relaxed),
        c.degraded.load(Relaxed),
    )
}

#[test]
fn t08_no_drift_at_awkward_rates() {
    for (hz, n) in [(3.0, 1000u64), (7.0, 1000), (333.0, 1000)] {
        let period = (1e9 / hz) as i64;
        let (samples, missed, _, _) = run(hz, n, &[], None);
        assert_eq!(samples.len() as u64, n, "{hz} Hz");
        assert_eq!(missed, 0);
        for (k, s) in samples.iter().enumerate() {
            assert_eq!(
                s.t,
                1_000_000_000 + k as i64 * period,
                "{hz} Hz, sample {k}"
            );
        }
    }
}

#[test]
fn t03_late_wakeup_skips_ahead_once() {
    // 100 Hz, the 3rd sleep (index 2) wakes 25 ms late: two slots are
    // missed and the next read lands in the current slot.
    let (samples, missed, _, _) = run(100.0, 6, &[(2, 25_000_000)], None);
    assert_eq!(missed, 2);
    let t: Vec<i64> = samples
        .iter()
        .map(|s| (s.t - 1_000_000_000) / 1_000_000)
        .collect();
    assert_eq!(t, [0, 10, 45, 50, 60, 70]);
}

#[test]
fn t06_read_error_keeps_schedule() {
    let (samples, missed, errs, _) = run(100.0, 5, &[], Some(3));
    assert_eq!((missed, errs), (0, 1));
    let t: Vec<i64> = samples
        .iter()
        .map(|s| (s.t - 1_000_000_000) / 1_000_000)
        .collect();
    assert_eq!(t, [0, 20, 30, 40]);
}

#[test]
fn t04_stall_counts_missed_and_one_degraded_gap() {
    let (_, missed, _, degraded) = run(100.0, 5, &[(2, 2_000_000_000)], None);
    assert_eq!((missed, degraded), (200, 1));
}

#[test]
fn t07_wall_clock_read_once() {
    // The wall clock is read once at start; every later t comes from the
    // monotonic clock, so a wall step after start cannot move it.
    let stop = Arc::new(AtomicBool::new(false));
    let src = Fixed {
        reads: 0,
        limit: 3,
        stop: stop.clone(),
        fail_at: None,
    };
    let mut s = Sampler::new(src, cfg(100.0), fake(&[])).unwrap();
    let mut calls = 0;
    s.run(&stop, || {
        calls += 1;
        5_000_000_000_000_000_000
    });
    assert_eq!(calls, 1);
    let c = s.counters();
    let si = StartInfo {
        collector: "rust",
        collector_version: "0",
        ifaces: vec![],
        missing: vec![],
        net_hz: 100.0,
        mono_origin: c.origin_mono.load(Relaxed),
        wall_origin: c.origin_wall.load(Relaxed),
    };
    let mut out = Vec::new();
    let mut w = Writer::new(&mut out, 8);
    w.start(&si).unwrap();
    w.drain(&s.ring()).unwrap();
    w.flush().unwrap();
    drop(w);
    let text = String::from_utf8(out).unwrap();
    let ts: Vec<&str> = text.lines().map(|l| &l[5..l.find(',').unwrap()]).collect();
    assert_eq!(
        ts,
        [
            "5000000000.000000000",
            "5000000000.000000000",
            "5000000000.010000000",
            "5000000000.020000000"
        ]
    );
}

#[test]
fn m03_no_nic_series_before_first_sample() {
    let stop = Arc::new(AtomicBool::new(false));
    let src = Fixed {
        reads: 0,
        limit: 0,
        stop: stop.clone(),
        fail_at: None,
    };
    let s = Sampler::new(src, cfg(100.0), fake(&[])).unwrap();
    let exp = Exporter {
        counters: s.counters(),
        ring: s.ring(),
        rate_hz: 100.0,
        degraded_gap_ns: s.degraded_gap(),
    };
    let text = exp.render(&mut Sample::default());
    assert!(text.contains("ml_sampler_samples_total 0"));
    assert!(!text.contains("ml_net_interface_bytes_total"));
    assert!(!text.contains("ml_sampler_last_sample_monotonic_seconds"));
}

#[test]
fn k01_k02_validation() {
    assert!(validate(100.0, 30.0).is_ok());
    assert!(validate(10_000.0, 1.0).is_ok());
    for (hz, buf) in [
        (0.0, 30.0),
        (-1.0, 30.0),
        (10_000.5, 30.0),
        (f64::NAN, 30.0),
        (100.0, 0.0),
        (100.0, -1.0),
        (10_000.0, 1001.0),
    ] {
        assert!(validate(hz, buf).is_err(), "{hz} {buf}");
    }
}

#[test]
fn t09_stop_returns_within_a_period() {
    let stop = Arc::new(AtomicBool::new(false));
    let src = Fixed {
        reads: 0,
        limit: u64::MAX,
        stop: Arc::new(AtomicBool::new(false)),
        fail_at: None,
    };
    let mut s = Sampler::new(src, cfg(20.0), SystemClock).unwrap(); // 50 ms period
    let st = stop.clone();
    let h = std::thread::spawn(move || {
        s.run(&st, || 0);
        Instant::now()
    });
    std::thread::sleep(Duration::from_millis(120));
    let asked = Instant::now();
    stop.store(true, Relaxed);
    let returned = h.join().unwrap();
    // One 50 ms period plus generous scheduling slack for shared runners.
    assert!(
        returned.duration_since(asked) < Duration::from_millis(250),
        "took {:?}",
        returned.duration_since(asked)
    );
}

#[test]
fn t11_real_clock_100hz_for_2s() {
    let stop = Arc::new(AtomicBool::new(false));
    let src = Fixed {
        reads: 0,
        limit: u64::MAX,
        stop: Arc::new(AtomicBool::new(false)),
        fail_at: None,
    };
    let mut s = Sampler::new(src, cfg(100.0), SystemClock).unwrap();
    let st = stop.clone();
    let c = s.counters();
    let h = std::thread::spawn(move || s.run(&st, || 0));
    std::thread::sleep(Duration::from_secs(2));
    stop.store(true, Relaxed);
    h.join().unwrap();
    // Reported, not gated: shared runners are noisy.
    let (n, missed, degraded) = (
        c.samples.load(Relaxed),
        c.missed.load(Relaxed),
        c.degraded.load(Relaxed),
    );
    println!(
        "T11 real clock 100 Hz for 2 s: {n} samples, {missed} missed deadlines, {degraded} degraded gaps"
    );
    assert!(n > 0);
}
