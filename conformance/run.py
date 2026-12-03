#!/usr/bin/env python3
"""Run every conformance scenario against one or more collector binaries.

Added in the AI-Century fork. For each scenario in conformance/scenarios and
each binary, runs `<bin> -replay <scenario> -jsonl out -metrics-out out` and
checks that:

  * the JSONL equals expected.jsonl byte for byte (only the `collector` and
    `collector_version` fields of the start line may differ);
  * every row parses the way compute-sweep's fingerprint reads it;
  * the ml_* series in the /metrics text equal expected_metrics.json;
  * all binaries agree with each other.

It also runs the config cases in conformance/config (startup errors and
defaults). Results are printed as a table and, under GitHub Actions, added to
the run's Summary page.

    python3 conformance/run.py --bin go=bin/agent --bin rust=rust/target/release/netprof
"""
import argparse
import json
import os
import re
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
START_ID = re.compile(rb'^(\{"t":[0-9.]+,"src":"meta","event":"start","tracer_version":1,)'
                      rb'"collector":"(?:[^"\\]|\\.)*","collector_version":"(?:[^"\\]|\\.)*",')


def normalize(jsonl):
    lines = jsonl.split(b"\n", 1)
    lines[0] = START_ID.sub(rb'\1"collector":"ref","collector_version":"0",', lines[0])
    return b"\n".join(lines)


def unescape_label(s):
    out, i = [], 0
    while i < len(s):
        c = s[i]
        if c == "\\" and i + 1 < len(s):
            out.append({"n": "\n", "\\": "\\", '"': '"'}.get(s[i + 1], "\\" + s[i + 1]))
            i += 2
        else:
            out.append(c)
            i += 1
    return "".join(out)


def parse_metrics(text):
    """Prometheus text format -> {name{k=v,...}: {"type", "value"}} for ml_* series."""
    types, out = {}, {}
    for line in text.splitlines():
        if line.startswith("# TYPE "):
            _, _, name, typ = line.split(" ", 3)
            types[name] = typ
            continue
        if not line or line.startswith("#"):
            continue
        m = re.match(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})?\s+(\S+)', line)
        if not m:
            raise ValueError(f"bad metrics line: {line!r}")
        name, labels_raw, value = m.group(1), m.group(3) or "", m.group(4)
        if not name.startswith("ml_"):
            continue
        labels = dict((k, unescape_label(v)) for k, v in re.findall(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"', labels_raw))
        key = name + "{" + ",".join(f"{k}={labels[k]}" for k in sorted(labels)) + "}"
        out[key] = {"type": types.get(name, "untyped"), "value": float(value)}
    return out


def check_rows(jsonl):
    """The rows compute-sweep's fingerprint.counter_rates reads (J07)."""
    errs, prev_t = [], None
    recs = [json.loads(l) for l in jsonl.decode("utf-8").splitlines()]
    if not recs or recs[0].get("event") != "start" or recs[-1].get("event") != "end":
        errs.append("start line must be first and end line last")
    start = recs[0] if recs else {}
    if not isinstance(start.get("link_mbps"), dict):
        errs.append("start line has no link_mbps dict")
    for r in recs:
        if not isinstance(r.get("t"), (int, float)):
            errs.append(f"t is not a number: {r}")
        if r.get("src") == "net":
            for k in ("rx_bytes", "tx_bytes", "rx_packets", "tx_packets", "mono_ns"):
                if not isinstance(r.get(k), int) or r[k] < 0:
                    errs.append(f"{k} is not a non-negative integer: {r}")
            if prev_t is not None and r["t"] < prev_t:
                errs.append(f"t went backwards: {r}")
            prev_t = r["t"]
    return errs[:3]


def first_diff(a, b):
    al, bl = a.split(b"\n"), b.split(b"\n")
    for i, (x, y) in enumerate(zip(al, bl)):
        if x != y:
            return f"line {i + 1}:\n  got:  {x[:300]!r}\n  want: {y[:300]!r}"
    return f"line count {len(al)} vs {len(bl)}"


def run_scenario(binary, sdir, tmp):
    out, met = os.path.join(tmp, "out.jsonl"), os.path.join(tmp, "metrics.txt")
    for p in (out, met):
        if os.path.exists(p):
            os.remove(p)
    p = subprocess.run([binary, "-replay", sdir, "-jsonl", out, "-metrics-out", met],
                       capture_output=True, timeout=120)
    if p.returncode != 0:
        return None, None, f"exit {p.returncode}: {p.stderr.decode(errors='replace')[-500:]}"
    with open(out, "rb") as f:
        jsonl = f.read()
    with open(met, encoding="utf-8") as f:
        metrics = f.read()
    return jsonl, metrics, None


def compare_metrics(got, want):
    errs = []
    for k in sorted(set(got) | set(want)):
        if k not in got:
            errs.append(f"missing {k}")
        elif k not in want:
            errs.append(f"unexpected {k}")
        elif got[k] != want[k]:
            errs.append(f"{k}: got {got[k]}, want {want[k]}")
    return errs


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", action="append", required=True, help="NAME=PATH, repeatable")
    ap.add_argument("--scenarios", default=os.path.join(HERE, "scenarios"))
    ap.add_argument("-k", default="", help="only scenarios whose name contains this")
    ap.add_argument("--summary", default=os.environ.get("GITHUB_STEP_SUMMARY"))
    a = ap.parse_args()
    bins = [b.split("=", 1) for b in a.bin]
    names = sorted(n for n in os.listdir(a.scenarios) if os.path.isdir(os.path.join(a.scenarios, n)) and a.k in n)

    results, failures = [], []
    with tempfile.TemporaryDirectory() as tmp:
        for name in names:
            sdir = os.path.join(a.scenarios, name)
            with open(os.path.join(sdir, "scenario.json")) as f:
                sc = json.load(f)
            with open(os.path.join(sdir, "expected.jsonl"), "rb") as f:
                want_jsonl = f.read()
            with open(os.path.join(sdir, "expected_metrics.json")) as f:
                want_metrics = json.load(f)
            row, outputs = [name, ", ".join(sc.get("tests", []))], {}
            for bname, bpath in bins:
                jsonl, metrics, err = run_scenario(os.path.abspath(bpath), sdir, tmp)
                problems = []
                if err:
                    problems.append(err)
                else:
                    norm = normalize(jsonl)
                    outputs[bname] = norm
                    if norm != want_jsonl:
                        problems.append("JSONL differs from expected, " + first_diff(norm, want_jsonl))
                    problems += check_rows(jsonl)
                    problems += compare_metrics(parse_metrics(metrics), want_metrics)[:5]
                row.append("pass" if not problems else "FAIL")
                if problems:
                    failures.append((name, bname, problems))
            if len(set(outputs.values())) > 1:
                failures.append((name, "cross-check", ["binaries disagree with each other"]))
                row.append("FAIL")
            else:
                row.append("pass" if len(outputs) == len(bins) else "-")
            results.append(row)
        config_rows = run_config_cases(bins, tmp, failures)

    header = ["Scenario", "Tests"] + [b for b, _ in bins] + ["all agree"]
    lines = ["| " + " | ".join(header) + " |", "|" + "---|" * len(header)]
    lines += ["| " + " | ".join(r) + " |" for r in results]
    lines += ["", "| Config case | Tests | Expect | " + " | ".join(b for b, _ in bins) + " |",
              "|" + "---|" * (3 + len(bins))]
    lines += ["| " + " | ".join(r) + " |" for r in config_rows]
    passed = sum(1 for r in results if all(c != "FAIL" for c in r[2:]))
    title = (f"### Conformance: {passed}/{len(results)} scenarios and "
             f"{sum(1 for r in config_rows if 'FAIL' not in r)}/{len(config_rows)} config cases pass "
             f"({', '.join(b for b, _ in bins)})")
    report = title + "\n\n" + "\n".join(lines) + "\n"
    if failures:
        report += "\n#### Failures\n\n" + "\n".join(
            f"- `{n}` on {b}:\n" + "\n".join(f"    - {p}" for p in ps) for n, b, ps in failures) + "\n"
    print(report)
    if a.summary:
        with open(a.summary, "a") as f:
            f.write(report)
    sys.exit(1 if failures else 0)


def run_config_cases(bins, tmp, failures):
    cdir = os.path.join(HERE, "config")
    with open(os.path.join(cdir, "cases.json")) as f:
        cases = json.load(f)
    rows = []
    for c in cases:
        row = [c["file"] + (" " + " ".join(c.get("args", [])) if c.get("args") else ""), c["id"],
               "ok" if c["ok"] else "error"]
        for bname, bpath in bins:
            p = subprocess.run([os.path.abspath(bpath), "-config", os.path.join(cdir, c["file"]), "-check-config",
                                *c.get("args", [])], capture_output=True, timeout=30)
            good = (p.returncode == 0) == c["ok"]
            if c.get("divergence"):
                row.append("known gap" if not good else "pass")
                continue
            row.append("pass" if good else "FAIL")
            if not good:
                failures.append((c["file"], bname, [f"exit {p.returncode}, expected {'ok' if c['ok'] else 'error'}: "
                                                    f"{p.stderr.decode(errors='replace')[-300:]}"]))
        rows.append(row)
    return rows


if __name__ == "__main__":
    main()
