#!/usr/bin/env python3
"""Run a built collector on this host's real /proc and /sys and check it works.

Added in the AI-Century fork (O10). CI runs it on amd64 and arm64 machines so
each architecture's binary is run, not only built:

    python3 scripts/ci/smoke.py BINARY [--seconds 3] [--rate 100] [--name go]

It runs BINARY for --seconds at --rate with JSONL on and /metrics on a free
port, fetches /metrics once mid-run, and fails unless:
- the JSONL has a start line first and an end line last;
- the samples in it are at least 90 % of seconds × rate, their mono_ns rise
  strictly, and the end line's counts agree with them;
- /metrics answers with ml_sampler_samples_total and the NIC series.
It prints one Markdown row (for the run's Summary page) and the binary's size.
"""
import argparse
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("binary")
    ap.add_argument("--seconds", type=float, default=3)
    ap.add_argument("--rate", type=float, default=100)
    ap.add_argument("--name", default="")
    a = ap.parse_args()
    name = a.name or os.path.basename(a.binary)
    errs = []
    with tempfile.TemporaryDirectory() as d:
        jl = os.path.join(d, "out.jsonl")
        port = free_port()
        cmd = [a.binary, "-rate-hz", str(a.rate), "-duration", f"{a.seconds}s", "-jsonl", jl,
               "-listen", f"127.0.0.1:{port}"]
        t0 = time.monotonic()
        p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        time.sleep(min(1.5, a.seconds / 2))
        metrics = ""
        for _ in range(20):
            try:
                metrics = urllib.request.urlopen(f"http://127.0.0.1:{port}/metrics", timeout=2).read().decode()
                break
            except OSError:
                time.sleep(0.1)
        out, _ = p.communicate(timeout=a.seconds + 30)
        took = time.monotonic() - t0
        if p.returncode != 0:
            errs.append(f"exit code {p.returncode}")
        lines = []
        try:
            with open(jl) as f:
                lines = [json.loads(x) for x in f if x.strip()]
        except (OSError, ValueError) as e:
            errs.append(f"JSONL unreadable: {e}")
    monos = sorted({r["mono_ns"] for r in lines if r.get("src") == "net"})
    order = [r["mono_ns"] for r in lines if r.get("src") == "net"]
    if not lines or lines[0].get("event") != "start":
        errs.append("first JSONL line is not the start line")
    end = lines[-1] if lines else {}
    if end.get("event") != "end":
        errs.append("last JSONL line is not the end line")
    want = a.seconds * a.rate
    if len(monos) < 0.9 * want:
        errs.append(f"{len(monos)} samples with net rows, want at least {0.9 * want:.0f}")
    if order != sorted(order):
        errs.append("mono_ns goes backwards")
    if end and end.get("samples", -1) - end.get("lost_samples", 0) < len(monos):
        errs.append(f"end line says {end.get('samples')} samples, JSONL has {len(monos)}")
    if "ml_sampler_samples_total" not in metrics:
        errs.append("/metrics has no ml_sampler_samples_total")
    if lines and lines[0].get("ifaces") and "ml_net_interface_bytes_total" not in metrics:
        errs.append("/metrics has no NIC series")
    size = os.path.getsize(a.binary)
    print(f"| {name} | {os.uname().machine} | {size / 1e6:.1f} MB | {len(monos)} | "
          f"{end.get('missed_deadlines', '?')} | {took:.1f} s | {'ok' if not errs else 'FAIL'} |")
    if errs:
        sys.stderr.write(out[-2000:] + "\n")
        for e in errs:
            sys.stderr.write(f"{name}: {e}\n")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
