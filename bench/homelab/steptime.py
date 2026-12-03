#!/usr/bin/env python3
"""Cost of a collector to a workload's step time (spec bar: under 0.5 %).

  steptime.py [--workload-cmd CMD] [--go-bin P] [--rust-bin P] [--rate 100]
              [--repeats 5] [--steps 200] [--skip 20] [--out DIR]

Runs the same workload with no collector, then with each collector sampling at
--rate, in a shuffled order per repeat, and compares step times. The workload
command must print one step time per line, in seconds (a line may carry other
text; the last number on it is taken). With no --workload-cmd a synthetic
CPU-bound step is used (hashing a fixed buffer), which is only a stand-in: for
the paper, pass the real training step, for example compute-sweep's run with
its per-step timing on stdout.

Per repeat the median step time is kept (after dropping the first --skip
steps); cost = (median with collector - median without) / median without, and
p is a two-sided Mann-Whitney U over the repeats. Results go to
DIR/steptime.json and DIR/steptime.md. Stdlib only, Linux only. The host name
is never recorded.
"""
import argparse
import json
import random
import re
import shlex
import signal
import statistics
import subprocess
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent.parent
sys.path.insert(0, str(REPO / "scripts" / "ci"))
from bench_report import mann_whitney_p  # noqa: E402

MAX_COST = 0.005  # spec: collector costs under 0.5 % of step time
NUM = re.compile(r"[-+]?\d+(?:\.\d+)?(?:[eE][-+]?\d+)?")

SYNTHETIC = (
    "import hashlib, sys, time\n"
    "buf = bytes(range(256)) * (8 * 1024 * 1024 // 256)\n"
    "for _ in range({steps}):\n"
    "    t = time.perf_counter()\n"
    "    hashlib.sha256(buf).digest()\n"
    "    print(time.perf_counter() - t, flush=True)\n"
)


def start_collector(kind, binary, rate, td):
    if kind == "none":
        return None
    cfg = Path(td) / "config.yaml"
    cfg.write_text(f"sampler:\n  rate_hz: {rate:g}\n  buffer_seconds: 30\n")
    cmd = [binary, "-config", str(cfg), "-rate-hz", f"{rate:g}",
           "-jsonl", str(Path(td) / "samples.jsonl"), "-listen", "off"]
    return subprocess.Popen(cmd, stdout=subprocess.DEVNULL, stderr=open(Path(td) / "stderr.log", "w"))


def stop(p):
    if p is None or p.poll() is not None:
        return
    p.send_signal(signal.SIGTERM)
    try:
        p.wait(timeout=10)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()


def run_workload(cmd, skip):
    out = subprocess.run(cmd, capture_output=True, text=True, check=True).stdout
    steps = []
    for ln in out.splitlines():
        nums = NUM.findall(ln)
        if nums:
            steps.append(float(nums[-1]))
    return steps[skip:]


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--workload-cmd", default="", help="prints one step time (s) per line")
    ap.add_argument("--go-bin", default=str(REPO / "bin/agent"))
    ap.add_argument("--rust-bin", default=str(REPO / "bin/netprof"))
    ap.add_argument("--rate", type=float, default=100.0)
    ap.add_argument("--repeats", type=int, default=5)
    ap.add_argument("--steps", type=int, default=200, help="steps of the synthetic workload")
    ap.add_argument("--skip", type=int, default=20, help="warm-up steps dropped from each run")
    ap.add_argument("--warmup", type=float, default=2.0, help="seconds between collector start and workload")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--out", default=str(HERE / "results" / "steptime"))
    a = ap.parse_args()

    cmd = shlex.split(a.workload_cmd) if a.workload_cmd else [sys.executable, "-c", SYNTHETIC.format(steps=a.steps)]
    conds = {"none": None}
    skipped = []
    for kind, path in (("go", a.go_bin), ("rust", a.rust_bin)):
        if Path(path).is_file():
            conds[kind] = str(Path(path).resolve())
        else:
            skipped.append({"collector": kind, "reason": f"not found: {path}"})
    rng = random.Random(a.seed)
    med = {k: [] for k in conds}
    for r in range(1, a.repeats + 1):
        order = list(conds)
        rng.shuffle(order)
        for kind in order:
            with tempfile.TemporaryDirectory() as td:
                p = start_collector(kind, conds[kind], a.rate, td)
                try:
                    if p is not None:
                        time.sleep(a.warmup)
                        if p.poll() is not None:
                            sys.exit(f"{kind} collector exited with {p.returncode}")
                    steps = run_workload(cmd, a.skip)
                finally:
                    stop(p)
            if not steps:
                sys.exit("the workload printed no step times")
            med[kind].append(statistics.median(steps))
            print(f"repeat {r}/{a.repeats} {kind}: median step {med[kind][-1] * 1e3:.3f} ms over {len(steps)} steps",
                  file=sys.stderr)

    base = statistics.median(med["none"])
    lines = [f"### Step-time cost at {a.rate:g} Hz",
             "",
             f"Workload: {'synthetic hashing step (stand-in)' if not a.workload_cmd else 'given command'}; "
             f"{a.repeats} repeats in shuffled order, first {a.skip} steps of each run dropped; medians.",
             "",
             "| Collector | Median step | Cost vs none | p | Under 0.5 % |",
             "|---|---|---|---|---|",
             f"| none | {base * 1e3:.3f} ms | | | |"]
    rows = {}
    for kind in conds:
        if kind == "none":
            continue
        m = statistics.median(med[kind])
        cost = (m - base) / base
        p = mann_whitney_p(med[kind], med["none"])
        ok = cost < MAX_COST
        rows[kind] = {"median_step_s": m, "cost": cost, "p": p, "under_bar": ok}
        lines.append(f"| {kind} | {m * 1e3:.3f} ms | {100 * cost:+.2f} % | {p:.3f} | {'yes' if ok else 'no'} |")
    for s in skipped:
        lines.append(f"| {s['collector']} | skipped: {s['reason']} | | | |")
    report = "\n".join(lines) + "\n"
    out = Path(a.out)
    out.mkdir(parents=True, exist_ok=True)
    (out / "steptime.md").write_text(report)
    (out / "steptime.json").write_text(json.dumps(
        {"rate_hz": a.rate, "repeats": a.repeats, "skip": a.skip, "synthetic": not a.workload_cmd,
         "per_repeat_median_s": med, "none_median_s": base, "collectors": rows, "skipped": skipped},
        indent=1))
    print(report)


if __name__ == "__main__":
    main()
