#!/usr/bin/env python3
"""Benchmark tables for the run's Summary page and the PR description.

Two tables:

1. Same work, three builds: the original agent (bench/upstream), the Go fork
   and the Rust collector on the same fixtures, ns/op and allocs/op.
2. This PR against its base, on the same runner: Go (go test -bench, runs
   interleaved, Mann-Whitney U test) and Rust (criterion's change against a
   saved baseline). This one is the merge gate: it fails when a benchmark is
   more than 10 % slower with p < 0.05, or allocates more per op.

Timings from shared CI runners are a regression check only and are not
citable; the paper's numbers come from the homelab benchmark (P4), see
bench/homelab/README.md.

    bench_report.py --go head.txt [--go-base base.txt] [--upstream up.txt]
                    [--rust-rounds DIR] [--rust-base-rounds DIR] [--rust-allocs a.json]
                    [--rust-base-allocs b.json] [--gate] [--context TEXT]
"""
import argparse
import json
import math
import os
import re
import statistics
import sys

LINE = re.compile(r"^Benchmark(\S+?)(?:-\d+)?\s+\d+\s+([\d.]+) ns/op(?:.*?\s([\d.]+) B/op\s+([\d.]+) allocs/op)?")
SLOWER = 0.10
ALPHA = 0.05
NOTE = ("CI runner timings are a regression check only and are not citable. "
        "The paper's numbers come from the homelab benchmark (P4); see bench/homelab/README.md.")
ORDER = ["Read", "Parse", "Transport", "Stats", "RingPush", "Tick", "Encode", "IBCollect", "NVLinkCollect", "NVLinkCollectH100", "PCIeCollect", "Scrape"]
WHAT = {"Read": "B01 read /proc/net/dev", "Parse": "B02 parse", "Transport": "B03 transport detection",
        "Stats": "read + parse + transport", "RingPush": "B04 ring push", "Tick": "B05 full tick",
        "Encode": "B06 JSONL encode", "IBCollect": "B07 InfiniBand scrape",
        "NVLinkCollect": "B09 NVLink scrape (8 A100s, 12 links, fake DCGM)",
        "NVLinkCollectH100": "B09 NVLink scrape (8 H100s, 18 links, fake DCGM)", "PCIeCollect": "B09 PCIe scrape (8 GPUs, fake DCGM)",
        "Scrape": "B10 /metrics NIC scrape (Gather)"}


def parse_go(path):
    """name -> {"ns": [runs], "allocs": [runs]}"""
    out = {}
    if not path or not os.path.exists(path):
        return out
    for line in open(path):
        m = LINE.match(line.strip())
        if not m:
            continue
        name = m.group(1)
        r = out.setdefault(name, {"ns": [], "allocs": []})
        r["ns"].append(float(m.group(2)))
        if m.group(4) is not None:
            r["allocs"].append(float(m.group(4)))
    return out


def parse_rounds(root):
    """Criterion output from several rounds (root/<round>/<group>/<size>/new/
    estimates.json) -> name -> {"ns": [median per round], "allocs": []}."""
    out = {}
    if not root or not os.path.isdir(root):
        return out
    for rnd in sorted(os.listdir(root)):
        rdir = os.path.join(root, rnd)
        for group in sorted(os.listdir(rdir)):
            gdir = os.path.join(rdir, group)
            if not os.path.isdir(gdir) or group == "report":
                continue
            for size in sorted(os.listdir(gdir)):
                est = os.path.join(gdir, size, "new", "estimates.json")
                if os.path.exists(est):
                    e = json.load(open(est))
                    out.setdefault(f"{group}/{size}", {"ns": [], "allocs": []})["ns"].append(e["median"]["point_estimate"])
    return out


def load_json(path):
    return json.load(open(path)) if path and os.path.exists(path) else {}


def mann_whitney_p(a, b):
    """Exact two-sided p-value of the Mann-Whitney U test (no tie correction;
    ties count half), as benchstat uses for small samples."""
    n, m = len(a), len(b)
    if n < 2 or m < 2:
        return 1.0
    u = sum(1.0 if x > y else 0.5 if x == y else 0.0 for x in a for y in b)
    # counts[k] = number of arrangements with U = k, built up one element at a time
    counts = {(0, 0): [1]}

    def dist(i, j):
        if (i, j) in counts:
            return counts[(i, j)]
        if i == 0 or j == 0:
            counts[(i, j)] = [1]
            return counts[(i, j)]
        x = dist(i - 1, j)  # largest value comes from b: adds 0
        y = dist(i, j - 1)  # largest from a: adds i... (symmetric form)
        size = i * j + 1
        res = [0] * size
        for k, c in enumerate(x):
            res[k] += c
        for k, c in enumerate(y):
            res[k + i] += c
        counts[(i, j)] = res
        return res

    d = dist(n, m)
    total = sum(d)
    mean = n * m / 2
    dev = abs(u - mean)
    extreme = sum(c for k, c in enumerate(d) if abs(k - mean) >= dev - 1e-9)
    return min(1.0, extreme / total)


def fmt_ns(ns):
    if ns is None:
        return ""
    for unit, div in (("s", 1e9), ("ms", 1e6), ("µs", 1e3)):
        if ns >= div:
            return f"{ns / div:.3g} {unit}"
    return f"{ns:.3g} ns"


def fmt_allocs(a):
    return "" if a is None else (f"{a:.0f}" if a == int(a) else f"{a:.1f}")


def key(name):
    g, _, s = name.partition("/")
    return (ORDER.index(g) if g in ORDER else 99, g, {"small": 0, "large": 1}.get(s, 2), s)


def three_builds(go, up, rust, rallocs):
    names = sorted(set(go) | set(rust) | set(up), key=key)
    rows = ["| Benchmark | What | Original agent | Go fork | Rust | Fork vs original | Rust vs fork |",
            "|---|---|---|---|---|---|---|"]
    for n in names:
        g = go.get(n)
        u = up.get(n)
        r = rust.get(n)
        gns = statistics.median(g["ns"]) if g else None
        uns = statistics.median(u["ns"]) if u else None
        rns = statistics.median(r["ns"]) if r else None
        ga = statistics.median(g["allocs"]) if g and g["allocs"] else None
        ua = statistics.median(u["allocs"]) if u and u["allocs"] else None
        ra = rallocs.get(n)

        def cell(ns, a):
            if ns is None:
                return "n/a"
            return fmt_ns(ns) + (f", {fmt_allocs(a)} alloc{'' if a == 1 else 's'}" if a is not None else "")

        def ratio(base, new):
            if base is None or new is None or new == 0:
                return ""
            x = base / new
            return f"{x:.2f}× faster" if x >= 1 else f"{1 / x:.2f}× slower"

        rows.append(f"| {n} | {WHAT.get(n.split('/')[0], '')} | {cell(uns, ua)} | {cell(gns, ga)} | {cell(rns, ra)} | "
                    f"{ratio(uns, gns)} | {ratio(gns, rns)} |")
    return rows


SAME = ("{} code and the fixtures are identical to the base, so these rows are not gated: "
        "any difference between the columns is runner noise.")


def gate(lang, head, base, head_allocs=None, base_allocs=None, unchanged=False):
    rows = [f"| {lang} benchmark | Base | This PR | Change | p | Allocs base → PR | Verdict |", "|---|---|---|---|---|---|---|"]
    bad = []
    for n in sorted(set(head) & set(base), key=key):
        h, b = head[n], base[n]
        hm, bm = statistics.median(h["ns"]), statistics.median(b["ns"])
        ch = (hm - bm) / bm
        p = mann_whitney_p(h["ns"], b["ns"])
        if head_allocs is not None:
            ha, ba = head_allocs.get(n), base_allocs.get(n)
        else:
            ha = statistics.median(h["allocs"]) if h["allocs"] else 0
            ba = statistics.median(b["allocs"]) if b["allocs"] else 0
        verdict = "ok"
        if unchanged:
            verdict = "same code"
        elif ch > SLOWER and p < ALPHA:
            verdict = "**slower**"
            bad.append(f"{lang} {n} is {ch:+.0%} (p={p:.3f})")
        elif ch < -0.02 and p < ALPHA:
            verdict = "faster"
        if not unchanged and ha is not None and ba is not None and ha > ba:
            verdict = "**more allocs**"
            bad.append(f"{lang} {n} allocates {fmt_allocs(ha)} per op, base {fmt_allocs(ba)}")
        rows.append(f"| {n} | {fmt_ns(bm)} | {fmt_ns(hm)} | {ch:+.1%} | {p:.3f} | {fmt_allocs(ba)} → {fmt_allocs(ha)} | {verdict} |")
    new = sorted(set(head) - set(base), key=key)
    if new:
        rows.append(f"| new in this PR: {', '.join(new)} | | | | | | |")
    return rows, bad


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--go")
    ap.add_argument("--go-base")
    ap.add_argument("--upstream")
    ap.add_argument("--rust-rounds")
    ap.add_argument("--rust-base-rounds")
    ap.add_argument("--rust-allocs")
    ap.add_argument("--rust-base-allocs")
    ap.add_argument("--context", default="")
    ap.add_argument("--go-unchanged", action="store_true",
                    help="Go code and fixtures are identical to the base: show, don't gate")
    ap.add_argument("--rust-unchanged", action="store_true",
                    help="Rust code and fixtures are identical to the base: show, don't gate")
    ap.add_argument("--gate", action="store_true", help="exit 1 when the PR-vs-base check fails")
    ap.add_argument("--title", default="Benchmarks")
    a = ap.parse_args()

    go, up = parse_go(a.go), parse_go(a.upstream)
    rust, rallocs = parse_rounds(a.rust_rounds), load_json(a.rust_allocs)
    lines = [f"## {a.title}", "", f"> {NOTE}", ""]
    if a.context:
        lines += [a.context, ""]
    lines += ["### Same work, three builds", "",
              "Medians over the same fixtures (bench/fixtures: `small` is 4 interfaces, `large` is 1002). "
              "The original agent is timed on its read path only (gopsutil plus its transport check), "
              "which matches the `Stats` rows.", ""]
    lines += three_builds(go, up, rust, rallocs)
    bad = []
    gb = parse_go(a.go_base)
    lines += ["", "### This PR against its base (merge gate)", ""]
    if gb:
        rows, b = gate("Go", go, gb, unchanged=a.go_unchanged)
        lines += rows + [""]
        if a.go_unchanged:
            lines += [SAME.format("Go"), ""]
        bad += b
    else:
        lines += ["Go: the base branch has no benchmarks, so there is nothing to compare yet.", ""]
    rb = parse_rounds(a.rust_base_rounds)
    if rb:
        rows, b = gate("Rust", rust, rb, rallocs, load_json(a.rust_base_allocs), a.rust_unchanged)
        lines += rows + [""]
        if a.rust_unchanged:
            lines += [SAME.format("Rust"), ""]
        bad += b
    else:
        lines += ["Rust: the base branch has no benchmarks, so there is nothing to compare yet.", ""]
    lines += [f"Gate: a benchmark fails if it is more than {SLOWER:.0%} slower with p < {ALPHA} "
              "(Mann-Whitney U test over interleaved rounds; Rust rounds are criterion medians) or allocates more per op.", ""]
    if bad:
        lines += ["**Gate failed:**", ""] + [f"- {x}" for x in bad] + [""]
    else:
        lines += ["Gate passed.", ""]
    report = "\n".join(lines)
    print(report)
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
            f.write(report + "\n")
    return 1 if (bad and a.gate) else 0


if __name__ == "__main__":
    sys.exit(main())
