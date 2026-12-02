//! Replay mode (docs/CONTRACT.md §7): the real sampler, parser and writer
//! over a recorded or synthetic tree on a fake clock. Ports
//! internal/replay/replay.go; the conformance harness compares the output
//! with the Go agent's byte for byte.

use crate::clock::FakeClock;
use crate::jsonl::{EndInfo, StartInfo, Writer};
use crate::metrics::Exporter;
use crate::netio::{InterfaceStat, ProcProvider, Source, link_speed_mbps};
use crate::ring::Sample;
use crate::sampler::{Config, Sampler};
use serde::Deserialize;
use std::collections::HashMap;
use std::io::{self, Write};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};

pub const DEFAULT_BUFFER_SECONDS: f64 = 30.0;
pub const DEFAULT_MONO_START_NS: i64 = 1_000_000_000;
pub const DEFAULT_WALL_ORIGIN_NS: i64 = 1_764_700_000_000_000_000;

fn default_buffer() -> f64 {
    DEFAULT_BUFFER_SECONDS
}
fn default_mono() -> i64 {
    DEFAULT_MONO_START_NS
}
fn default_wall() -> i64 {
    DEFAULT_WALL_ORIGIN_NS
}

/// scenario.json. Fields only the harness reads are ignored.
#[derive(Debug, Deserialize)]
pub struct Scenario {
    pub rate_hz: f64,
    #[serde(default = "default_buffer")]
    pub buffer_seconds: f64,
    #[serde(default)]
    pub include: Vec<String>,
    #[serde(default)]
    pub degraded_gap_ns: i64,
    #[serde(default)]
    pub late_ns: HashMap<String, i64>,
    #[serde(default = "default_mono")]
    pub mono_start_ns: i64,
    #[serde(default = "default_wall")]
    pub wall_origin_ns: i64,
    pub steps: Vec<String>,
    #[serde(default)]
    pub probe_step: String,
}

pub fn load(dir: &Path) -> Result<Scenario, String> {
    let raw =
        std::fs::read(dir.join("scenario.json")).map_err(|e| format!("scenario.json: {e}"))?;
    let sc: Scenario = serde_json::from_slice(&raw).map_err(|e| format!("scenario.json: {e}"))?;
    if sc.steps.is_empty() {
        return Err("scenario.json: no steps".into());
    }
    Ok(sc)
}

/// Points the provider at the probe step for the first read, then at each
/// step in turn, and sets `stop` during the last.
struct ReplaySource {
    p: ProcProvider,
    dir: PathBuf,
    probe: String,
    steps: Vec<String>,
    calls: usize,
    stop: Arc<AtomicBool>,
}

fn roots(dir: &Path, step: &str) -> (PathBuf, PathBuf) {
    let d = dir.join("steps").join(step);
    (d.join("proc"), d.join("sys"))
}

impl ReplaySource {
    fn next_step(&mut self) {
        let step = if self.calls == 0 {
            &self.probe
        } else {
            &self.steps[self.calls - 1]
        };
        let (p, s) = roots(&self.dir, step);
        self.calls += 1;
        self.p.set_roots(p, s);
        if self.calls - 1 == self.steps.len() {
            self.stop.store(true, Relaxed);
        }
    }
}

impl Source for ReplaySource {
    fn stats(&mut self, include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()> {
        self.next_step();
        self.p.stats(include, out)
    }
    fn stats_at(
        &mut self,
        t: i64,
        include: &[Vec<u8>],
        out: &mut Vec<InterfaceStat>,
    ) -> io::Result<()> {
        self.next_step();
        self.p.stats_at(t, include, out)
    }
    fn take_glitches(&mut self, dst: &mut Vec<crate::netio::Glitch>) {
        self.p.take_glitches(dst)
    }
    fn malformed(&self) -> u64 {
        self.p.malformed()
    }
}

/// Start-line facts from the probe read, link speeds read under sys_root.
pub fn start_info<'a>(
    probe: &[InterfaceStat],
    sys_root: &Path,
    collector: &'a str,
    version: &'a str,
    net_hz: f64,
) -> StartInfo<'a> {
    StartInfo {
        collector,
        collector_version: version,
        ifaces: probe
            .iter()
            .map(|s| (s.name, s.transport, link_speed_mbps(sys_root, &s.name)))
            .collect(),
        missing: Vec::new(),
        net_hz,
        mono_origin: 0,
        wall_origin: 0,
    }
}

/// Replays dir, writing JSONL to jsonl_path and, if given, the /metrics text.
pub fn run(
    dir: &Path,
    jsonl_path: &Path,
    metrics_path: Option<&Path>,
    collector: &str,
    version: &str,
) -> Result<(), String> {
    let sc = load(dir)?;
    let probe = if sc.probe_step.is_empty() {
        sc.steps[0].clone()
    } else {
        sc.probe_step.clone()
    };
    let stop = Arc::new(AtomicBool::new(false));
    let src = ReplaySource {
        p: ProcProvider::new("", ""),
        dir: dir.to_path_buf(),
        probe: probe.clone(),
        steps: sc.steps.clone(),
        calls: 0,
        stop: stop.clone(),
    };
    let late = sc
        .late_ns
        .iter()
        .filter_map(|(k, v)| k.parse::<u64>().ok().map(|k| (k, *v)))
        .collect();
    let clock = FakeClock {
        now: sc.mono_start_ns,
        sleeps: 0,
        late,
    };
    let cfg = Config {
        rate_hz: sc.rate_hz,
        buffer_seconds: sc.buffer_seconds,
        include: sc.include.iter().map(|s| s.as_bytes().to_vec()).collect(),
        degraded_gap_ns: sc.degraded_gap_ns,
    };
    let mut smp = Sampler::new(src, cfg, clock)?;
    let (_, sys0) = roots(dir, &probe);
    let mut si = start_info(smp.probe(), &sys0, collector, version, smp.rate_hz());
    si.mono_origin = sc.mono_start_ns;
    si.wall_origin = sc.wall_origin_ns;

    let wall = sc.wall_origin_ns;
    smp.counters().enable_glitch_events();
    smp.run(&stop, || wall);

    let f =
        std::fs::File::create(jsonl_path).map_err(|e| format!("{}: {e}", jsonl_path.display()))?;
    let io = |e: io::Error| format!("write {}: {e}", jsonl_path.display());
    let mut w = Writer::new(f, 256);
    w.set_glitch_source(smp.counters());
    w.start(&si).map_err(io)?;
    let ring = smp.ring();
    w.drain(&ring).map_err(io)?;
    let c = smp.counters();
    let end = EndInfo {
        mono_ns: crate::clock::Clock::now(smp.clock_mut()),
        samples: c.samples.load(Relaxed),
        missed: c.missed.load(Relaxed),
        read_errors: c.read_errors.load(Relaxed),
        malformed: smp.source().malformed(),
        degraded: c.degraded.load(Relaxed),
    };
    w.end(&end).map_err(io)?;
    drop(w);

    if let Some(mp) = metrics_path {
        let exp = Exporter {
            counters: c,
            ring,
            rate_hz: smp.rate_hz(),
            degraded_gap_ns: smp.degraded_gap(),
        };
        let text = exp.render(&mut Sample::default());
        let mut f = std::fs::File::create(mp).map_err(|e| format!("{}: {e}", mp.display()))?;
        f.write_all(text.as_bytes())
            .map_err(|e| format!("write {}: {e}", mp.display()))?;
    }
    Ok(())
}
