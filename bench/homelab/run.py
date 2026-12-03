#!/usr/bin/env python3
"""Homelab collector benchmark (P4, gate G1): the citable numbers.

Runs every collector on this host, at each target rate, against the same
traffic, and measures what the spec's benchmark protocol asks for. Stdlib only,
Python 3.8+, so it can be copied to any homelab node as is.

  run.py plan  [options]            print the cases and how long they take
  run.py run   [options]            run them and write results/<run-id>/
  run.py analyze results/<run-id>   recompute every case and the summary from raw files

Collectors (each one is skipped, with the reason, if its binary is missing):
  go        the AI-Century fork (bin/agent), fixed-rate sampler, JSONL output
  rust      the Rust collector (bin/netprof), same flags and JSONL
  python    compute-sweep's tracer (--tracer path/to/tracer.py), --net-hz
  upstream  the original agent at bench/upstream/REF (bin/agent-upstream); it
            has no sampler, so it is scraped over /metrics every 15 s, every
            1 s and back to back ("max"), and the scrapes become the samples

Results follow compute-sweep's layout: run.json (everything, including what
was skipped and why), one JSON per case under collector-bench/, and
summary.md. Raw samples are kept gzipped under raw/ so `analyze` can redo the
numbers. The host name is never recorded; pass --host-label.

See README.md next to this file for the setup and what is not measured yet.
"""
import argparse
import gzip
import json
import math
import os
import platform
import random
import re
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.request
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
SUITE = "collector-bench"
TOOL_VERSION = 1

# Pass bars from the spec's benchmark protocol.
MAX_MISSED_FRAC = 0.001      # "highest sustained rate": < 0.1 % missed deadlines
MAX_JITTER_P99 = 0.10        # p99 interval error < 10 % of the interval
MAX_ACCURACY_ERR = 0.01      # counters within 1 % of iperf3
RUST_MIN_HZ = 1000           # Rust must sustain >= 1 kHz
RUST_MAX_CPU_AT_1K = 2.0     # Rust < 2 % CPU at 1 kHz

TICKS = os.sysconf("SC_CLK_TCK") if hasattr(os, "sysconf") else 100


# --------------------------------------------------------------------------
# The case list


def rate_label(r, collector=""):
    if collector == "upstream":
        return "scrape-max" if r == "max" else f"scrape-{1 / r:g}s"
    return f"{r:g}hz"


def parse_rates(s):
    out = []
    for p in s.split(","):
        p = p.strip()
        if p:
            out.append(float(p))
    return out


def parse_scrapes(s):
    """Scrape intervals for the original agent: seconds, or 'max'."""
    out = []
    for p in s.split(","):
        p = p.strip()
        if not p:
            continue
        out.append("max" if p == "max" else 1.0 / float(p.rstrip("s")))
    return out


def collectors(a):
    """Which collectors run, and why the others don't."""
    have, skipped = {}, []
    want = [c.strip() for c in a.collectors.split(",") if c.strip()]
    paths = {"go": a.go_bin, "rust": a.rust_bin, "upstream": a.upstream_bin, "python": a.tracer}
    for c in want:
        if c not in paths:
            sys.exit(f"unknown collector {c!r} (go, rust, python, upstream)")
        p = paths[c]
        if not p or not Path(p).is_file():
            skipped.append({"collector": c, "reason": f"not found: {p or '(no path given)'}"})
            continue
        have[c] = str(Path(p).resolve())
    return have, skipped


def cases(a, have):
    base = []
    for c in have:
        rates = parse_scrapes(a.upstream_scrapes) if c == "upstream" else parse_rates(a.rates)
        for r in rates:
            base.append((c, r))
    rng = random.Random(a.seed)
    out = []
    for k in range(1, a.repeats + 1):
        order = base[:]
        rng.shuffle(order)  # spread slow drift (thermal, background) over every collector
        out += [(c, r, k) for c, r in order]
    return out


# --------------------------------------------------------------------------
# Watching a process: CPU and RSS from /proc/<pid>


class ProcWatch(threading.Thread):
    def __init__(self, pid, path, every=1.0):
        super().__init__(daemon=True)
        self.pid, self.path, self.every = pid, path, every
        self.stop_ev = threading.Event()

    def read(self):
        try:
            with open(f"/proc/{self.pid}/stat") as f:
                rest = f.read().rsplit(")", 1)[1].split()
            ticks = int(rest[11]) + int(rest[12])  # utime + stime
            rss = None
            with open(f"/proc/{self.pid}/status") as f:
                for ln in f:
                    if ln.startswith("VmRSS:"):
                        rss = int(ln.split()[1])
            return {"t": time.time(), "mono": time.monotonic(), "ticks": ticks, "rss_kb": rss}
        except (OSError, IndexError, ValueError):
            return None

    def run(self):
        with open(self.path, "w") as f:
            while True:
                r = self.read()
                if r is None:
                    return
                f.write(json.dumps(r) + "\n")
                f.flush()
                if self.stop_ev.wait(self.every):
                    r = self.read()
                    if r:
                        f.write(json.dumps(r) + "\n")
                    return

    def stop(self):
        self.stop_ev.set()
        self.join(timeout=5)


# --------------------------------------------------------------------------
# /metrics: the original agent's samples, and Go allocation counts


METRIC = re.compile(r'^(ml_net_interface_(bytes|packets)_total)\{([^}]*)\}\s+(\S+)')
LABEL = re.compile(r'(\w+)="((?:[^"\\]|\\.)*)"')


def get_metrics(url, timeout=5):
    with urllib.request.urlopen(url, timeout=timeout) as r:
        return r.read().decode("utf-8", "replace")


def parse_net(text):
    """ml_net_interface_{bytes,packets}_total → {iface: {rx_bytes: ...}}."""
    out = {}
    for ln in text.splitlines():
        m = METRIC.match(ln)
        if not m:
            continue
        labels = dict(LABEL.findall(m.group(3)))
        dev, d = labels.get("interface"), labels.get("direction")
        if dev is None or d not in ("rx", "tx"):
            continue
        # The original agent exports counters as float64, so values above 2^53 lose precision.
        out.setdefault(dev, {})[f"{d}_{m.group(2)}"] = int(float(m.group(4)))
    return out


def go_mallocs(text):
    for ln in text.splitlines():
        if ln.startswith("go_memstats_mallocs_total "):
            return float(ln.split()[1])
    return None


def scrape(a):
    """Subcommand: scrape the original agent and write its samples as JSONL rows."""
    interval = None if a.interval == "max" else float(a.interval)
    include = a.iface or []
    end = time.monotonic() + a.seconds
    first = True
    with open(a.out, "w") as f:
        # Wait for the agent to come up; the first successful scrape is its first sample.
        while time.monotonic() < end:
            try:
                get_metrics(a.url, timeout=1)
                break
            except OSError:
                time.sleep(0.01)
        start = time.monotonic_ns()
        k = 0
        while time.monotonic() < end:
            mono = time.monotonic_ns()
            t = time.time_ns()
            try:
                stats = parse_net(get_metrics(a.url))
            except OSError as e:
                f.write(json.dumps({"t": t / 1e9, "src": "meta", "event": "scrape_error", "error": str(e)}) + "\n")
                stats = None
            if stats is not None:
                for dev, v in stats.items():
                    if include and not any(dev.startswith(p) for p in include):
                        continue
                    row = {"t": t / 1e9, "mono_ns": mono, "src": "net", "dev": dev}
                    for key in ("rx_bytes", "tx_bytes", "rx_packets", "tx_packets"):
                        row[key] = v.get(key)
                    f.write(json.dumps(row) + "\n")
                if first:
                    f.flush()
                    first = False
            if interval is None:
                continue
            k += 1
            nxt = start + int(k * interval * 1e9)
            now = time.monotonic_ns()
            if nxt > now:
                time.sleep((nxt - now) / 1e9)
            else:
                k = (now - start) // int(interval * 1e9)  # skip what we slept through, like the fork
    return 0


# --------------------------------------------------------------------------
# One case


def free_port(preferred):
    for p in range(preferred, preferred + 200):
        with socket.socket() as s:
            try:
                s.bind(("127.0.0.1", p))
                return p
            except OSError:
                continue
    sys.exit("no free port for the collector's HTTP server")


def write_config(path, port, include, rate=None):
    inc = "[" + ", ".join(json.dumps(i) for i in include) + "]"
    lines = [
        "agent:", f'  listen_address: "127.0.0.1:{port}"',
        "network:", f"  include_interfaces: {inc}",
    ]
    if rate is not None:
        lines += ["sampler:", f"  rate_hz: {rate:g}", "  buffer_seconds: 30"]
    Path(path).write_text("\n".join(lines) + "\n")


def fill(template, **kw):
    return [p.format(**kw) for p in shlex.split(template)]


def stop(proc, grace=10):
    if proc is None or proc.poll() is not None:
        return
    proc.send_signal(signal.SIGTERM)
    try:
        proc.wait(timeout=grace)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()


def run_case(a, have, collector, rate, k, root):
    lab = rate_label(rate, collector)
    d = root / "raw" / collector / lab / f"r{k}"
    d.mkdir(parents=True, exist_ok=True)
    samples = d / "samples.jsonl"
    port = free_port(a.port)
    url = f"http://127.0.0.1:{port}/metrics"
    seconds = a.duration
    binary = have[collector]
    info = {"collector": collector, "rate": rate, "rate_label": lab, "repeat": k,
            "duration_s": seconds, "binary": Path(binary).name,
            "binary_bytes": Path(binary).stat().st_size}
    err = open(d / "stderr.log", "w")
    scraper = None

    if collector in ("go", "rust"):
        cfg = d / "config.yaml"
        write_config(cfg, port, a.iface, rate)
        cmd = [binary, "-config", str(cfg), "-rate-hz", f"{rate:g}", "-jsonl", str(samples),
               "-duration", f"{seconds}s", "-listen", f"127.0.0.1:{port}",
               "-proc-root", a.proc_root, "-sys-root", a.sys_root]
    elif collector == "python":
        cmd = fill(a.tracer_cmd, python=sys.executable, tracer=binary, out=str(samples),
                   rate=f"{rate:g}", seconds=str(seconds))
        for i in a.iface:
            cmd += ["--iface", i]
    else:  # upstream
        cfg = d / "config.yaml"
        write_config(cfg, port, a.iface)
        cmd = [binary, "-config", str(cfg)]
    info["cmd"] = [Path(cmd[0]).name] + cmd[1:]

    env = dict(os.environ)
    if collector == "upstream" and a.proc_root != "/proc":
        env["HOST_PROC"] = a.proc_root
    t_launch = time.time_ns()
    proc = subprocess.Popen(cmd, stdout=err, stderr=err, env=env)
    watch = ProcWatch(proc.pid, d / "proc.jsonl")
    watch.start()
    if collector == "upstream":
        sc = [sys.executable, str(Path(__file__).resolve()), "scrape", "--url", url, "--out", str(samples),
              "--interval", "max" if rate == "max" else f"{1 / rate:g}", "--seconds", str(seconds)]
        for i in a.iface:
            sc += ["--iface", i]
        scraper = subprocess.Popen(sc, stdout=err, stderr=err)
        swatch = ProcWatch(scraper.pid, d / "scraper-proc.jsonl")
        swatch.start()

    # Go allocations: read go_memstats_mallocs_total once the collector is up and once at the end.
    mallocs = []
    time.sleep(a.warmup)
    if collector in ("go", "upstream"):
        try:
            mallocs.append((time.monotonic(), go_mallocs(get_metrics(url))))
        except OSError:
            pass

    traffic = None
    if a.traffic_cmd:
        tsecs = max(1, int(seconds - a.warmup - a.cooldown))
        tcmd = fill(a.traffic_cmd, seconds=str(tsecs), collector=collector, rate=lab, repeat=str(k))
        tout = open(d / "traffic.out", "w")
        info["traffic_start_ns"] = time.time_ns()
        traffic = subprocess.Popen(tcmd, stdout=tout, stderr=err)
        try:
            traffic.wait(timeout=tsecs + 60)
        except subprocess.TimeoutExpired:
            stop(traffic)
            info["traffic_note"] = "traffic command overran and was stopped"
        info["traffic_end_ns"] = time.time_ns()
        info["traffic_rc"] = traffic.returncode
        tout.close()

    deadline = time.monotonic() + seconds - (time.time_ns() - t_launch) / 1e9 - 1
    while time.monotonic() < deadline and proc.poll() is None:
        time.sleep(0.2)
    if collector in ("go", "upstream") and proc.poll() is None:
        try:
            mallocs.append((time.monotonic(), go_mallocs(get_metrics(url))))
        except OSError:
            pass
    if scraper is not None:
        try:
            scraper.wait(timeout=30)
        except subprocess.TimeoutExpired:
            stop(scraper)
        swatch.stop()
    if collector == "upstream":
        stop(proc)
    else:
        try:
            proc.wait(timeout=30)  # they stop on their own after -duration / --seconds
        except subprocess.TimeoutExpired:
            info["note"] = "did not stop on its own and was killed"
            stop(proc)
    watch.stop()
    err.close()
    info["returncode"] = proc.returncode
    info["launch_ns"] = t_launch
    if len(mallocs) == 2 and None not in (mallocs[0][1], mallocs[1][1]):
        info["go_allocs_per_s"] = (mallocs[1][1] - mallocs[0][1]) / (mallocs[1][0] - mallocs[0][0])
    (d / "case.json").write_text(json.dumps(info, indent=2))
    if samples.exists():
        with open(samples, "rb") as src, gzip.open(str(samples) + ".gz", "wb") as dst:
            shutil.copyfileobj(src, dst)
        samples.unlink()
    return d


# --------------------------------------------------------------------------
# Analysis of one case


def open_samples(d):
    gz = d / "samples.jsonl.gz"
    if gz.exists():
        return gzip.open(gz, "rt")
    return open(d / "samples.jsonl")


def pct(xs, q):
    if not xs:
        return None
    xs = sorted(xs)
    i = min(len(xs) - 1, max(0, math.ceil(q * len(xs)) - 1))
    return xs[i]


def analyze_case(d, a):
    info = json.loads((d / "case.json").read_text())
    rate = info["rate"]
    times = []          # one entry per sample instant, ns
    walls = []          # wall t of each instant, ns
    per_dev = {}        # dev -> list of (wall_ns, row) for the accuracy check
    end = None
    acc_dev = a.accuracy_iface
    last_key = None
    with open_samples(d) as f:
        for ln in f:
            try:
                r = json.loads(ln)
            except ValueError:
                continue
            src = r.get("src")
            if src == "meta":
                if r.get("event") == "end":
                    end = r
                continue
            if src != "net":
                continue
            wall = int(round(float(r["t"]) * 1e9))
            key = r.get("mono_ns", wall)
            if key != last_key:
                times.append(key)
                walls.append(wall)
                last_key = key
            if acc_dev and r.get("dev") == acc_dev:
                per_dev.setdefault(acc_dev, []).append((wall, r))

    res = {"samples": len(times)}
    if len(times) < 2:
        res["ok"] = False
        res["error"] = "fewer than two samples"
        return info, res
    span = (times[-1] - times[0]) / 1e9
    iv = [(b - a_) / 1e9 for a_, b in zip(times, times[1:])]
    period = 1.0 / rate if rate != "max" else (pct(iv, 0.5) or 0)
    # Missed deadlines = samples the target rate calls for over the run, minus the samples there
    # are. It needs no knowledge of how a collector schedules itself, so it is the same count for
    # every collector, and for the fork and Rust it matches their own missed_deadlines to within one.
    missed = None
    if rate != "max":
        missed = max(0, round(span / period) + 1 - len(times))
    err = [abs(x - period) for x in iv]
    res.update({
        "achieved_hz": (len(times) - 1) / span if span > 0 else None,
        "period_s": period,
        "missed": missed,
        "missed_frac": None if missed is None else missed / (len(times) + missed),
        "jitter_p50_s": pct(err, 0.50),
        "jitter_p99_s": pct(err, 0.99),
        "max_interval_s": max(iv),
        "time_to_first_sample_s": (walls[0] - info["launch_ns"]) / 1e9,
        "binary_bytes": info.get("binary_bytes"),
    })
    if period > 0:
        res["jitter_p99_frac"] = res["jitter_p99_s"] / period
    if end is not None and "missed_deadlines" in end:
        res["self_reported"] = {k: end.get(k) for k in
                                ("samples", "missed_deadlines", "read_errors", "malformed_lines",
                                 "degraded_gaps", "lost_samples")}

    res.update(cost(d / "proc.jsonl"))
    if (d / "scraper-proc.jsonl").exists():
        res["scraper"] = cost(d / "scraper-proc.jsonl")
    if "go_allocs_per_s" in info:
        res["allocs_per_s"] = info["go_allocs_per_s"]

    acc = accuracy(d, info, per_dev.get(acc_dev or "", []), a)
    if acc:
        res["accuracy"] = acc

    res["sustained"] = (missed is not None and res["missed_frac"] < MAX_MISSED_FRAC
                        and res.get("jitter_p99_frac", 0) < MAX_JITTER_P99)
    res["ok"] = info.get("returncode") in (0, -15, None) or info["collector"] == "upstream"
    return info, res


def cost(path):
    rows = []
    if path.exists():
        for ln in path.read_text().splitlines():
            try:
                rows.append(json.loads(ln))
            except ValueError:
                pass
    if len(rows) < 2:
        return {}
    pcts = []
    for x, y in zip(rows, rows[1:]):
        dt = y["mono"] - x["mono"]
        if dt > 0:
            pcts.append(100.0 * (y["ticks"] - x["ticks"]) / TICKS / dt)
    total = rows[-1]["mono"] - rows[0]["mono"]
    rss = [r["rss_kb"] for r in rows if r.get("rss_kb") is not None]
    return {
        "cpu_pct_mean": 100.0 * (rows[-1]["ticks"] - rows[0]["ticks"]) / TICKS / total if total > 0 else None,
        "cpu_pct_p99": pct(pcts, 0.99),
        "rss_kb_max": max(rss) if rss else None,
        "rss_kb_median": pct(rss, 0.5),
    }


def traffic_totals(path):
    """Payload bytes and packets the traffic command reports: traffic.py's summary line, or iperf3 -J."""
    if not path.exists():
        return None
    text = path.read_text()
    for ln in reversed(text.splitlines()):
        try:
            j = json.loads(ln)
        except ValueError:
            continue
        if isinstance(j, dict) and "netprof_traffic" in j:
            return j["netprof_traffic"]
    try:
        j = json.loads(text)
    except ValueError:
        return None
    e = j.get("end", {})
    if "sum" in e and "packets" in e["sum"]:  # UDP
        return {"proto": "udp", "bytes": e["sum"]["bytes"], "packets": e["sum"]["packets"]}
    if "sum_sent" in e:
        return {"proto": "tcp", "bytes": e["sum_sent"]["bytes"], "packets": None}
    return None


def accuracy(d, info, rows, a):
    """Counter delta across the traffic window against what iperf3 says it sent."""
    tot = traffic_totals(d / "traffic.out")
    if not tot or not rows or "traffic_start_ns" not in info:
        return None
    t0, t1 = info["traffic_start_ns"], info["traffic_end_ns"]
    before = [r for w, r in rows if w <= t0]
    after = [r for w, r in rows if w >= t1]
    if not before or not after:
        return {"note": "no sample before the traffic started or after it ended"}
    k = f"{a.accuracy_dir}_bytes"
    pk = f"{a.accuracy_dir}_packets"
    got = after[0][k] - before[-1][k]
    pkts = after[0][pk] - before[-1][pk]
    out = {"collector_bytes": got, "collector_packets": pkts, "iperf3_payload_bytes": tot["bytes"],
           "proto": tot.get("proto")}
    if tot.get("proto") == "udp" and tot.get("packets"):
        expect = tot["bytes"] + tot["packets"] * a.wire_overhead
        out["expected_wire_bytes"] = expect
        out["error_frac"] = (got - expect) / expect
    else:
        out["raw_ratio"] = got / tot["bytes"] if tot["bytes"] else None
        out["note"] = "TCP: headers make the counter larger than the payload; use --udp traffic for the 1 % check"
    return out


# --------------------------------------------------------------------------
# Summary


def fmt(x, unit="", nd=3):
    if x is None:
        return "–"
    if unit == "s":
        if x >= 1:
            return f"{x:.2f} s"
        if x >= 1e-3:
            return f"{x * 1e3:.2f} ms"
        return f"{x * 1e6:.0f} µs"
    if unit == "%":
        return f"{x:.2f} %"
    if unit == "MiB":
        return f"{x / 1024:.1f} MiB"
    return f"{x:.{nd}g}"


def fmt_pct(x):
    return "–" if x is None else f"{x * 100:.3f} %"


def fmt_size(b):
    if b is None:
        return "–"
    return f"{b / 1048576:.1f} MiB" if b >= 1048576 else f"{b / 1024:.0f} KiB"


def median(xs):
    xs = [x for x in xs if x is not None]
    return pct(xs, 0.5) if xs else None


def summarize(meta, recs):
    groups = {}
    for r in recs:
        groups.setdefault((r["collector"], r["rate_label"]), []).append(r)

    def sort_key(k):
        c, lab = k
        order = {"upstream": 0, "python": 1, "go": 2, "rust": 3}
        rate = groups[k][0]["rate"]
        return (order.get(c, 9), float("inf") if rate == "max" else rate)

    L = [f"# Collector benchmark on {meta.get('host_label') or 'unlabelled host'}", "",
         f"Run {meta['run_id']}, {meta['host']['arch']}, {meta['host']['cpu']} "
         f"({meta['host']['nproc']} CPUs), kernel {meta['host']['kernel']}. "
         f"{meta['repeats']} repeats of {meta['duration_s']} s per case; medians over repeats.", "",
         "| Collector | Rate | Achieved | Missed | Jitter p50 | Jitter p99 | CPU | RSS | Allocs/s "
         "| First sample | Binary | Counter error | Sustained |",
         "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|"]
    best = {}
    for key in sorted(groups, key=sort_key):
        rs = [r["result"] for r in groups[key] if r.get("result", {}).get("samples", 0) >= 2]
        if not rs:
            L.append(f"| {key[0]} | {key[1]} | no samples | | | | | | | | | | |")
            continue
        sust = all(r.get("sustained") for r in rs)
        acc = [r.get("accuracy", {}).get("error_frac") for r in rs]
        acc = [abs(x) for x in acc if x is not None]
        L.append("| " + " | ".join([
            key[0], key[1],
            f"{median([r.get('achieved_hz') for r in rs]):.4g} Hz",
            fmt_pct(median([r.get("missed_frac") for r in rs])),
            fmt(median([r.get("jitter_p50_s") for r in rs]), "s"),
            fmt(median([r.get("jitter_p99_s") for r in rs]), "s"),
            fmt(median([r.get("cpu_pct_mean") for r in rs]), "%"),
            fmt(median([r.get("rss_kb_max") for r in rs]), "MiB"),
            fmt(median([r.get("allocs_per_s") for r in rs])),
            fmt(median([r.get("time_to_first_sample_s") for r in rs]), "s"),
            fmt_size(rs[0].get("binary_bytes")),
            f"{max(acc) * 100:.2f} %" if acc else "–",
            f"yes ({len(rs)}/{len(groups[key])})" if sust else "no",
        ]) + " |")
        rate = groups[key][0]["rate"]
        if sust and rate != "max":
            best[key[0]] = max(best.get(key[0], 0), rate)
    L += ["", "Sustained means every repeat missed under 0.1 % of its deadlines and kept p99 "
          "interval error under 10 % of the interval. Missed deadlines are the samples "
          "the run's length at the target rate calls for minus the samples recorded, counted the "
          "same way for every collector. "
          "The original agent's rows are its /metrics scraped at that interval, and scrape-max "
          "scrapes back to back, so its achieved rate is the fastest it sustains; the scraper's own "
          "cost is in run.json.", ""]
    L.append("Highest sustained rate: " + (", ".join(f"{c} {best[c]:g} Hz" for c in
                                                     sorted(best)) or "none") + ".")
    gates = []
    if "rust" in {k[0] for k in groups}:
        gates.append(f"Rust ≥ {RUST_MIN_HZ} Hz sustained: "
                     + ("pass" if best.get("rust", 0) >= RUST_MIN_HZ else "fail"))
        at1k = [r["result"].get("cpu_pct_mean") for r in recs
                if r["collector"] == "rust" and r["rate"] == 1000 and "result" in r]
        m = median(at1k)
        if m is not None:
            gates.append(f"Rust CPU at 1 kHz < {RUST_MAX_CPU_AT_1K:g} %: {m:.2f} %, "
                         + ("pass" if m < RUST_MAX_CPU_AT_1K else "fail"))
    if gates:
        L += ["", "Gate G1 checks from the spec:", ""] + [f"- {g}" for g in gates]
    if meta.get("skipped"):
        L += ["", "Skipped: " + "; ".join(f"{s['collector']} ({s['reason']})" for s in meta["skipped"]) + "."]
    L += ["", "Not measured by this harness yet: burst fidelity and the cost to workload step time "
          "(see bench/homelab/README.md)."]
    return "\n".join(L) + "\n"


def host_info():
    cpu = platform.processor() or ""
    try:
        for ln in open("/proc/cpuinfo"):
            if ln.lower().startswith(("model name", "hardware", "cpu model")):
                cpu = ln.split(":", 1)[1].strip()
                break
    except OSError:
        pass
    return {"arch": platform.machine(), "cpu": cpu or "unknown", "nproc": os.cpu_count(),
            "kernel": platform.release(), "python": platform.python_version()}


def analyze_dir(root, a):
    meta = json.loads((root / "run.json").read_text())
    recs = []
    for case in sorted((root / "raw").glob("*/*/r*/case.json")):
        d = case.parent
        info, res = analyze_case(d, a)
        rec = {"suite": SUITE, "device": meta.get("host_label") or "host",
               "collector": info["collector"], "rate": info["rate"], "rate_label": info["rate_label"],
               "repeat": info["repeat"], "state": "Complete" if res.get("ok") else "Failed",
               "result": res}
        (root / SUITE).mkdir(exist_ok=True)
        (root / SUITE / f"{info['collector']}-{info['rate_label']}-r{info['repeat']}.json").write_text(
            json.dumps(rec, indent=2))
        recs.append(rec)
    meta["results"] = recs
    (root / "run.json").write_text(json.dumps(meta, indent=2))
    (root / "summary.md").write_text(summarize(meta, recs))
    return root / "summary.md"


# --------------------------------------------------------------------------
# CLI


def add_common(ap):
    ap.add_argument("--collectors", default="go,rust,python,upstream")
    ap.add_argument("--go-bin", default=str(REPO / "bin/agent"))
    ap.add_argument("--rust-bin", default=str(REPO / "bin/netprof"))
    ap.add_argument("--upstream-bin", default=str(REPO / "bin/agent-upstream"))
    ap.add_argument("--tracer", default=os.environ.get("COMPUTE_SWEEP_TRACER", ""),
                    help="path to compute-sweep's compute_sweep/probes/tracer.py")
    ap.add_argument("--tracer-cmd", default="{python} {tracer} --out {out} --net-hz {rate} "
                                            "--monitor none --seconds {seconds}",
                    help="how to start the tracer; {python} {tracer} {out} {rate} {seconds}")
    ap.add_argument("--rates", default="10,100,1000", help="target rates in Hz for go, rust and python")
    ap.add_argument("--upstream-scrapes", default="15,1,max",
                    help="scrape intervals in seconds for the original agent, or max (back to back)")
    ap.add_argument("--duration", type=int, default=600, help="seconds per case (spec: 600)")
    ap.add_argument("--repeats", type=int, default=5, help="repeats per case (spec: 5)")
    ap.add_argument("--iface", action="append", default=[],
                    help="interface name prefix to sample (repeat); default all but loopback")
    ap.add_argument("--settle", type=float, default=5, help="seconds of idle between cases")
    ap.add_argument("--seed", type=int, default=1, help="seed for the case order")


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    p = sub.add_parser("plan", help="print the cases and the total time")
    add_common(p)
    r = sub.add_parser("run", help="run the benchmark")
    add_common(r)
    for x in (r,):
        x.add_argument("--out", default=str(REPO / "bench/homelab/results"))
        x.add_argument("--host-label", default=os.environ.get("TRACE_HOST_LABEL", ""),
                       help="name to record for this host (the hostname is never recorded)")
        x.add_argument("--port", type=int, default=19100, help="first port to try for collector HTTP servers")
        x.add_argument("--proc-root", default="/proc")
        x.add_argument("--sys-root", default="/sys")
        x.add_argument("--warmup", type=float, default=3, help="seconds before traffic starts")
        x.add_argument("--cooldown", type=float, default=3, help="seconds between traffic end and collector stop")
        x.add_argument("--traffic-cmd", default="",
                       help="started once per case; {seconds} {collector} {rate} {repeat}. "
                            "Its stdout is kept and read for the accuracy check")
    an = sub.add_parser("analyze", help="recompute results from raw files")
    an.add_argument("dir")
    for x in (r, an):
        x.add_argument("--accuracy-iface", default="", help="interface the traffic crosses")
        x.add_argument("--accuracy-dir", default="tx", choices=["tx", "rx"],
                       help="direction the traffic crosses that interface from this host")
        x.add_argument("--wire-overhead", type=int, default=42,
                       help="bytes per UDP datagram the counter sees beyond iperf3's payload "
                            "(Ethernet 14 + IPv4 20 + UDP 8)")
    sc = sub.add_parser("scrape", help=argparse.SUPPRESS)
    sc.add_argument("--url", required=True)
    sc.add_argument("--out", required=True)
    sc.add_argument("--interval", required=True)
    sc.add_argument("--seconds", type=float, required=True)
    sc.add_argument("--iface", action="append", default=[])
    a = ap.parse_args(argv)

    if a.cmd == "scrape":
        return scrape(a)
    if a.cmd == "analyze":
        print(analyze_dir(Path(a.dir), a).read_text())
        return 0

    have, skipped = collectors(a)
    plan = cases(a, have)
    secs = len(plan) * (a.duration + a.settle)
    for s in skipped:
        print(f"skip  {s['collector']:9s} {s['reason']}")
    if not a.iface:
        print("note  no --iface: go and rust sample every non-loopback interface and the tracer only "
              "the physical ones, so they do different work; pass the interface under test")
    if a.cmd == "plan":
        for c, rate, k in plan:
            print(f"case  {c:9s} {rate_label(rate, c):11s} repeat {k}")
        print(f"{len(plan)} cases × {a.duration} s ≈ {secs / 3600:.1f} h")
        return 0
    if not plan:
        sys.exit("nothing to run")
    run_id = datetime.now(timezone.utc).strftime("%Y%m%d-%H%M%S")
    root = Path(a.out) / run_id
    root.mkdir(parents=True)
    meta = {"run_id": run_id, "tool": "netprof-homelab-bench", "tool_version": TOOL_VERSION,
            "started": datetime.now(timezone.utc).isoformat(), "host_label": a.host_label,
            "host": host_info(), "collectors": {c: Path(p).name for c, p in have.items()},
            "skipped": skipped, "rates": a.rates, "upstream_scrapes": a.upstream_scrapes,
            "duration_s": a.duration, "repeats": a.repeats, "iface": a.iface, "seed": a.seed,
            "traffic_cmd": a.traffic_cmd, "results": []}
    (root / "run.json").write_text(json.dumps(meta, indent=2))
    print(f"{len(plan)} cases, about {secs / 3600:.1f} h; writing {root}")
    for i, (c, rate, k) in enumerate(plan, 1):
        t0 = time.time()
        print(f"[{i}/{len(plan)}] {c} {rate_label(rate, c)} repeat {k}", flush=True)
        run_case(a, have, c, rate, k, root)
        print(f"      done in {time.time() - t0:.0f} s", flush=True)
        time.sleep(a.settle)
    meta = json.loads((root / "run.json").read_text())
    meta["finished"] = datetime.now(timezone.utc).isoformat()
    (root / "run.json").write_text(json.dumps(meta, indent=2))
    print(analyze_dir(root, a).read_text())
    return 0


if __name__ == "__main__":
    sys.exit(main())
