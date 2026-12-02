//! netprof: the Rust NIC collector. Flags mirror cmd/agent (Go flag syntax:
//! -name value, -name=value, --name value).

use netprof::clock::{SystemClock, wall_now};
use netprof::jsonl::{EndInfo, Writer};
use netprof::metrics::Exporter;
use netprof::netio::ProcProvider;
use netprof::sampler::{Config, Counters, Sampler, validate};
use netprof::{VERSION, config, gpu, http, replay};
use std::path::{Path, PathBuf};
use std::process::exit;
use std::sync::Arc;
use std::sync::atomic::{
    AtomicBool,
    Ordering::{Acquire, Relaxed, Release},
};
use std::time::Duration;

struct Flags {
    config: String,
    rate_hz: f64,
    proc_root: String,
    sys_root: String,
    jsonl: String,
    flush_ms: u64,
    duration: Duration,
    listen: String,
    replay: String,
    metrics_out: String,
    check_config: bool,
}

const USAGE: &str = "usage: netprof [flags]
  -config path          agent config file (default configs/agent_default.yaml)
  -rate-hz hz           sampling rate; overrides sampler.rate_hz when > 0
  -proc-root dir        procfs root to read net/dev from (default /proc)
  -sys-root dir         sysfs root to read class/net from (default /sys)
  -jsonl path           also write samples as JSONL (compute-sweep tracer format)
  -jsonl-flush-ms ms    how often the JSONL writer drains the ring (default 200)
  -duration d           stop after this long, e.g. 30s (default: until SIGINT/SIGTERM)
  -listen addr          override agent.listen_address; \"off\" disables HTTP
  -replay dir           replay a conformance scenario instead of reading the host
  -metrics-out path     with -replay: write the /metrics text here
  -check-config         load and validate the config, then exit";

fn die(msg: impl std::fmt::Display) -> ! {
    eprintln!("netprof: {msg}");
    exit(1)
}

/// Go time.ParseDuration for the forms people type: 1.5s, 200ms, 1m30s.
fn parse_duration(s: &str) -> Option<Duration> {
    if s == "0" {
        return Some(Duration::ZERO);
    }
    let mut rest = s;
    let mut total = 0f64;
    while !rest.is_empty() {
        let num_end = rest.find(|c: char| !(c.is_ascii_digit() || c == '.'))?;
        let n: f64 = rest[..num_end].parse().ok()?;
        rest = &rest[num_end..];
        let unit_end = rest
            .find(|c: char| c.is_ascii_digit() || c == '.')
            .unwrap_or(rest.len());
        let mult = match &rest[..unit_end] {
            "ns" => 1e-9,
            "us" | "µs" => 1e-6,
            "ms" => 1e-3,
            "s" => 1.0,
            "m" => 60.0,
            "h" => 3600.0,
            _ => return None,
        };
        total += n * mult;
        rest = &rest[unit_end..];
    }
    Some(Duration::from_secs_f64(total))
}

fn parse_flags() -> Flags {
    let mut f = Flags {
        config: "configs/agent_default.yaml".into(),
        rate_hz: 0.0,
        proc_root: "/proc".into(),
        sys_root: "/sys".into(),
        jsonl: String::new(),
        flush_ms: 200,
        duration: Duration::ZERO,
        listen: String::new(),
        replay: String::new(),
        metrics_out: String::new(),
        check_config: false,
    };
    let mut args = std::env::args().skip(1);
    while let Some(a) = args.next() {
        let Some(stripped) = a.strip_prefix("--").or_else(|| a.strip_prefix('-')) else {
            die(format!("unexpected argument {a:?}\n{USAGE}"));
        };
        let (name, inline) = match stripped.split_once('=') {
            Some((n, v)) => (n.to_string(), Some(v.to_string())),
            None => (stripped.to_string(), None),
        };
        if name == "h" || name == "help" {
            println!("{USAGE}");
            exit(0);
        }
        if name == "check-config" {
            f.check_config = match inline.as_deref() {
                None | Some("true") | Some("1") => true,
                Some("false") | Some("0") => false,
                Some(v) => die(format!("invalid value {v:?} for -check-config")),
            };
            continue;
        }
        let v = inline
            .or_else(|| args.next())
            .unwrap_or_else(|| die(format!("flag needs an argument: -{name}")));
        let bad = |what: &str| -> ! { die(format!("invalid value {v:?} for -{name}: {what}")) };
        match name.as_str() {
            "config" => f.config = v.clone(),
            "rate-hz" => f.rate_hz = v.parse().unwrap_or_else(|_| bad("not a number")),
            "proc-root" => f.proc_root = v.clone(),
            "sys-root" => f.sys_root = v.clone(),
            "jsonl" => f.jsonl = v.clone(),
            "jsonl-flush-ms" => {
                f.flush_ms = v.parse().unwrap_or_else(|_| bad("not a whole number"))
            }
            "duration" => f.duration = parse_duration(&v).unwrap_or_else(|| bad("not a duration")),
            "listen" => f.listen = v.clone(),
            "replay" => f.replay = v.clone(),
            "metrics-out" => f.metrics_out = v.clone(),
            _ => die(format!("flag provided but not defined: -{name}\n{USAGE}")),
        }
    }
    f
}

fn main() {
    let f = parse_flags();

    if !f.replay.is_empty() {
        if f.jsonl.is_empty() {
            die("-replay needs -jsonl");
        }
        let mo = (!f.metrics_out.is_empty()).then(|| PathBuf::from(&f.metrics_out));
        if let Err(e) = replay::run(
            Path::new(&f.replay),
            Path::new(&f.jsonl),
            mo.as_deref(),
            "rust",
            VERSION,
        ) {
            die(format!("replay: {e}"));
        }
        return;
    }

    let mut cfg = config::load(&f.config).unwrap_or_else(|e| die(format!("load config: {e}")));
    if f.rate_hz > 0.0 {
        cfg.sampler.rate_hz = f.rate_hz;
    }
    if let Err(e) = validate(cfg.sampler.rate_hz, cfg.sampler.buffer_seconds) {
        die(format!("config: {e}"));
    }
    if f.check_config {
        println!("config ok");
        return;
    }
    if !f.listen.is_empty() {
        cfg.agent.listen_address = f.listen.clone();
    }

    let provider = ProcProvider::new(&f.proc_root, &f.sys_root);
    let scfg = Config {
        rate_hz: cfg.sampler.rate_hz,
        buffer_seconds: cfg.sampler.buffer_seconds,
        include: cfg
            .network
            .include_interfaces
            .iter()
            .map(|s| s.as_bytes().to_vec())
            .collect(),
        degraded_gap_ns: 0,
    };
    let mut smp = Sampler::new(provider, scfg, SystemClock).unwrap_or_else(|e| die(e));
    let counters = smp.counters();
    let ring = smp.ring();
    eprintln!(
        "netprof: sampling NIC counters at {} Hz (period {} ns), ring buffer of {} samples",
        smp.rate_hz(),
        smp.period(),
        ring.cap()
    );

    // GPU sampling is not ported yet; probe() says why, and the reason goes
    // to the log so nobody mistakes a NIC-only run for a full one.
    let gpu_missing = match gpu::probe() {
        Ok(_) => None,
        Err(why) => {
            eprintln!("netprof: gpu: {why}");
            Some(why)
        }
    };

    let stop = Arc::new(AtomicBool::new(false));
    for sig in [signal_hook::consts::SIGINT, signal_hook::consts::SIGTERM] {
        signal_hook::flag::register(sig, stop.clone())
            .unwrap_or_else(|e| die(format!("signal: {e}")));
    }
    if !f.duration.is_zero() {
        let stop = stop.clone();
        let d = f.duration;
        std::thread::spawn(move || {
            std::thread::sleep(d);
            stop.store(true, Relaxed);
        });
    }

    let done = Arc::new(AtomicBool::new(false));
    let start_info = replay::start_info(
        smp.probe(),
        Path::new(&f.sys_root),
        "rust",
        VERSION,
        smp.rate_hz(),
    );
    let ifaces = start_info.ifaces.clone();
    let rate_hz = smp.rate_hz();

    if !f.jsonl.is_empty() {
        counters.enable_glitch_events();
    }
    let writer = (!f.jsonl.is_empty()).then(|| {
        let (counters, ring, done, path) = (
            counters.clone(),
            ring.clone(),
            done.clone(),
            f.jsonl.clone(),
        );
        let flush = Duration::from_millis(f.flush_ms.max(1));
        std::thread::Builder::new()
            .name("jsonl".into())
            .spawn(move || {
                write_jsonl(
                    &path,
                    counters,
                    ring,
                    done,
                    flush,
                    ifaces,
                    rate_hz,
                    gpu_missing,
                )
            })
            .unwrap_or_else(|e| die(e))
    });

    if cfg.agent.listen_address != "off" {
        let exp = Exporter {
            counters: counters.clone(),
            ring: ring.clone(),
            rate_hz,
            degraded_gap_ns: smp.degraded_gap(),
        };
        match http::serve(&cfg.agent.listen_address, exp) {
            Ok(_) => eprintln!("netprof: listening on {}", cfg.agent.listen_address),
            Err(e) => die(format!("HTTP server: {e}")),
        }
    }

    // The sampling loop runs on the main thread.
    smp.run(&stop, wall_now);
    done.store(true, Release);
    if let Some(h) = writer {
        match h.join() {
            Ok(Ok(())) => {}
            Ok(Err(e)) => die(format!("jsonl: {e}")),
            Err(_) => die("jsonl: writer panicked"),
        }
    }
    eprintln!(
        "netprof: stopped: {} samples, {} missed deadlines, {} read errors, {} degraded gaps",
        counters.samples.load(Relaxed),
        counters.missed.load(Relaxed),
        counters.read_errors.load(Relaxed),
        counters.degraded.load(Relaxed)
    );
}

/// Drains the ring to path every flush until sampling stops, then writes
/// the end line.
#[allow(clippy::too_many_arguments)]
fn write_jsonl(
    path: &str,
    counters: Arc<Counters>,
    ring: Arc<netprof::ring::Ring>,
    done: Arc<AtomicBool>,
    flush: Duration,
    ifaces: Vec<(netprof::netio::Name, netprof::netio::Transport, Option<i64>)>,
    rate_hz: f64,
    gpu_missing: Option<String>,
) -> std::io::Result<()> {
    let file = std::fs::File::create(path)?;
    // Wait for the sampler to fix its origin before writing the start line.
    while !counters.started.load(Acquire) && !done.load(Acquire) {
        std::thread::sleep(Duration::from_millis(1));
    }
    let mono = counters.origin_mono.load(Relaxed);
    let si = netprof::jsonl::StartInfo {
        collector: "rust",
        collector_version: VERSION,
        ifaces,
        // A NIC-only run says why GPU rows are absent (TESTING.md G01).
        missing: gpu_missing.into_iter().map(|why| ("gpu", why)).collect(),
        net_hz: rate_hz,
        mono_origin: mono,
        wall_origin: counters.origin_wall.load(Relaxed),
    };
    let mut w = Writer::new(file, 1024);
    w.set_glitch_source(counters.clone());
    w.start(&si)?;
    loop {
        let finished = done.load(Acquire);
        w.drain(&ring)?;
        w.flush()?;
        if finished {
            break;
        }
        // Wait out the flush interval, but notice the end of sampling
        // within a few ms so shutdown does not wait for a whole interval.
        let until = std::time::Instant::now() + flush;
        while !done.load(Acquire) {
            let left = until.saturating_duration_since(std::time::Instant::now());
            if left.is_zero() {
                break;
            }
            std::thread::sleep(left.min(Duration::from_millis(5)));
        }
    }
    let last = counters.last_t.load(Relaxed);
    w.end(&EndInfo {
        mono_ns: if last == 0 { mono } else { last },
        samples: counters.samples.load(Relaxed),
        missed: counters.missed.load(Relaxed),
        read_errors: counters.read_errors.load(Relaxed),
        malformed: counters.malformed.load(Relaxed),
        degraded: counters.degraded.load(Relaxed),
    })
}
