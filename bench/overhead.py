#!/usr/bin/env python3
"""Collector overhead at a fixed sampling rate: CPU % and RSS, PR against base.

  bench/overhead.py --bin go=HEAD_GO --bin rust=HEAD_RUST \\
                    [--base-bin go=BASE_GO --base-bin rust=BASE_RUST] \\
                    [--rate 100] [--window 20] [--warmup 3] [--rounds 5]
                    [--scrape-every S] [--out DIR]

Each binary runs alone, at --rate Hz with JSONL output on, reading this host's
/proc/net/dev and /sys. With --scrape-every S, /metrics is fetched every S
seconds from this script, as Prometheus would (the fetching is not counted,
only the collector's own CPU); without it the HTTP server is off. Base and PR
run interleaved,
round by round, so slow drift on the machine hits both. For each run:

  cpu %     on-CPU time of every thread over the window (from
            /proc/<pid>/task/*/schedstat, nanoseconds), divided by the window.
            The first --warmup seconds (start-up) are left out.
  rss       VmRSS sampled every 0.5 s over the window: max and median, in KiB.
  samples   samples in the JSONL over the whole run, against rate * duration,
            so lower CPU from missed samples can't pass as an improvement.

A PR row is flagged "higher" when its median is more than 5 % above the base
with p < 0.05 (two-sided Mann-Whitney U over the rounds). The flag is a
warning for the reviewer, not a merge gate: runner CPU time is noisy, and the
citable overhead numbers come from bench/homelab/run.py on real hosts.

Stdlib only, Linux only.
"""
import argparse
import json
import os
import statistics
import subprocess
import sys
import socket
import tempfile
import threading
import time
import urllib.request
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "scripts" / "ci"))
from bench_report import mann_whitney_p  # noqa: E402

FLAG_FRAC = 0.05
FLAG_P = 0.05


def cpu_ns(pid):
    """Summed on-CPU nanoseconds of every live thread of pid."""
    total = 0
    for t in os.listdir(f"/proc/{pid}/task"):
        try:
            with open(f"/proc/{pid}/task/{t}/schedstat") as f:
                total += int(f.read().split()[0])
        except (OSError, ValueError, IndexError):
            pass  # thread exited between listdir and open
    return total


def rss_kb(pid):
    with open(f"/proc/{pid}/status") as f:
        for ln in f:
            if ln.startswith("VmRSS:"):
                return int(ln.split()[1])
    return None


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Scraper(threading.Thread):
    def __init__(self, url, every):
        super().__init__(daemon=True)
        self.url, self.every = url, every
        self.stop_ev = threading.Event()
        self.ok = self.failed = 0

    def run(self):
        while not self.stop_ev.wait(self.every):
            try:
                with urllib.request.urlopen(self.url, timeout=5) as r:
                    r.read()
                self.ok += 1
            except OSError:
                self.failed += 1


def one_run(binary, rate, warmup, window, workdir, scrape_every=0.0):
    cfg = workdir / "config.yaml"
    cfg.write_text(f"sampler:\n  rate_hz: {rate:g}\n  buffer_seconds: 30\n")
    jsonl = workdir / "samples.jsonl"
    if jsonl.exists():
        jsonl.unlink()
    total = warmup + window + 1
    listen = "off"
    if scrape_every > 0:
        listen = f"127.0.0.1:{free_port()}"
    cmd = [binary, "-config", str(cfg), "-rate-hz", f"{rate:g}", "-jsonl", str(jsonl),
           "-duration", f"{total}s", "-listen", listen]
    err = open(workdir / "stderr.log", "w")
    p = subprocess.Popen(cmd, stdout=err, stderr=err)
    try:
        time.sleep(warmup)
        if p.poll() is not None:
            raise RuntimeError(f"{binary} exited early with {p.returncode}; see {workdir / 'stderr.log'}")
        scraper = None
        if scrape_every > 0:
            scraper = Scraper(f"http://{listen}/metrics", scrape_every)
            scraper.start()
        t0, c0 = time.monotonic(), cpu_ns(p.pid)
        rss = []
        end = t0 + window
        while time.monotonic() < end:
            r = rss_kb(p.pid)
            if r is not None:
                rss.append(r)
            time.sleep(min(0.5, max(0.0, end - time.monotonic())))
        t1, c1 = time.monotonic(), cpu_ns(p.pid)
        if scraper:
            scraper.stop_ev.set()
            scraper.join(timeout=10)
        p.wait(timeout=total + 30)
    finally:
        if p.poll() is None:
            p.kill()
            p.wait()
        err.close()
    stamps = set()  # one sample = one mono_ns, with a row per interface
    if jsonl.exists():
        with open(jsonl, "rb") as f:
            for ln in f:
                if b'"src":"net"' in ln:
                    stamps.add(json.loads(ln).get("mono_ns"))
    rows = len(stamps)
    return {
        "cpu_pct": 100.0 * (c1 - c0) / ((t1 - t0) * 1e9),
        "rss_max_kb": max(rss) if rss else None,
        "rss_median_kb": statistics.median(rss) if rss else None,
        "rows": rows,
        "expected_samples": int(rate * total),
        "scrapes": scraper.ok if scraper else 0,
        "scrape_errors": scraper.failed if scraper else 0,
        "exit": p.returncode,
    }


def parse_bins(items):
    out = {}
    for it in items or []:
        lang, _, path = it.partition("=")
        if not path or not Path(path).is_file():
            sys.exit(f"--bin {it!r}: not a file")
        out[lang] = str(Path(path).resolve())
    return out


def fmt_pct(x):
    return f"{x:.3f} %"


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--bin", action="append", help="lang=path of the PR's binary (go, rust)")
    ap.add_argument("--base-bin", action="append", help="lang=path of the base's binary")
    ap.add_argument("--rate", type=float, default=100.0)
    ap.add_argument("--window", type=float, default=20.0, help="seconds measured per run")
    ap.add_argument("--warmup", type=float, default=3.0, help="seconds left out after start")
    ap.add_argument("--rounds", type=int, default=5)
    ap.add_argument("--scrape-every", type=float, default=0.0,
                    help="fetch /metrics every this many seconds (0: HTTP server off)")
    ap.add_argument("--out", default="overhead-out")
    a = ap.parse_args()

    head, base = parse_bins(a.bin), parse_bins(a.base_bin)
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    runs = {}  # (lang, side) -> [result]
    for k in range(1, a.rounds + 1):
        # Alternate which side goes first, so neither always runs on a warmer machine.
        sides = ["base", "head"] if k % 2 else ["head", "base"]
        for lang in sorted(head):
            for side in sides:
                b = head[lang] if side == "head" else base.get(lang)
                if not b:
                    continue
                with tempfile.TemporaryDirectory() as td:
                    r = one_run(b, a.rate, a.warmup, a.window, Path(td), a.scrape_every)
                runs.setdefault((lang, side), []).append(r)
                print(f"round {k}/{a.rounds} {lang} {side}: {r['cpu_pct']:.3f} % CPU, "
                      f"{r['rss_max_kb']} KiB max RSS, {r['rows']} samples", file=sys.stderr)

    (out / "overhead.json").write_text(json.dumps(
        {"rate_hz": a.rate, "scrape_every_s": a.scrape_every, "window_s": a.window, "warmup_s": a.warmup, "rounds": a.rounds,
         "runs": {f"{l}-{s}": v for (l, s), v in runs.items()}}, indent=1))

    lines = [f"### Collector overhead at {a.rate:g} Hz",
             "",
             f"Each binary alone, JSONL on, "
             f"{f'/metrics fetched every {a.scrape_every:g} s' if a.scrape_every > 0 else 'HTTP off'}, "
             f"this runner's interfaces; {a.window:g} s measured "
             f"after {a.warmup:g} s start-up, {a.rounds} rounds, base and PR interleaved. Medians; "
             "CPU is all threads' on-CPU time over the window. Runner numbers are a check, not citable.",
             "",
             "| Collector | Base CPU | PR CPU | Δ CPU | p | Base RSS max | PR RSS max | Δ RSS | Samples kept | Verdict |",
             "|---|---|---|---|---|---|---|---|---|---|"]
    flagged = []
    for lang in sorted(head):
        h = runs.get((lang, "head"), [])
        b = runs.get((lang, "base"), [])
        hc = [r["cpu_pct"] for r in h]
        hr = [r["rss_max_kb"] for r in h if r["rss_max_kb"]]
        kept = min((r["rows"] / r["expected_samples"]) for r in h) if h else 0
        kept_s = f"{100 * kept:.1f} %"
        if not b:
            lines.append(f"| {lang} | | {fmt_pct(statistics.median(hc))} | | | | "
                         f"{statistics.median(hr):.0f} KiB | | {kept_s} | no base |")
            continue
        bc = [r["cpu_pct"] for r in b]
        br = [r["rss_max_kb"] for r in b if r["rss_max_kb"]]
        mc_h, mc_b = statistics.median(hc), statistics.median(bc)
        mr_h, mr_b = statistics.median(hr), statistics.median(br)
        p_cpu = mann_whitney_p(hc, bc)
        p_rss = mann_whitney_p(hr, br)
        d_cpu = (mc_h - mc_b) / mc_b if mc_b else 0.0
        d_rss = (mr_h - mr_b) / mr_b if mr_b else 0.0
        verdict = []
        if d_cpu > FLAG_FRAC and p_cpu < FLAG_P:
            verdict.append("CPU higher")
        if d_rss > FLAG_FRAC and p_rss < FLAG_P:
            verdict.append("RSS higher")
        if kept < 0.99:
            verdict.append("missed samples")
        if any(r["scrape_errors"] for r in h):
            verdict.append("scrape errors")
        if not verdict:
            verdict.append("lower" if (d_cpu < -FLAG_FRAC and p_cpu < FLAG_P) else "same")
        else:
            flagged.append(lang)
        lines.append(f"| {lang} | {fmt_pct(mc_b)} | {fmt_pct(mc_h)} | {100 * d_cpu:+.1f} % | {p_cpu:.3f} | "
                     f"{mr_b:.0f} KiB | {mr_h:.0f} KiB | {100 * d_rss:+.1f} % | {kept_s} | {', '.join(verdict)} |")
    if flagged:
        lines += ["", f"**Overhead went up for {', '.join(flagged)}.** Check whether the change "
                  "trades host overhead for latency before merging."]
    report = "\n".join(lines) + "\n"
    print(report)
    (out / "overhead.md").write_text(report)
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
            f.write(report)


if __name__ == "__main__":
    main()
