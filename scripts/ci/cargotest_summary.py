#!/usr/bin/env python3
"""Turn `cargo test` output into a table of every test and its result.

The Rust counterpart of gotest_summary.py: lists each test binary's tests on
the workflow run's Summary page and exits non-zero if any failed or if cargo
itself failed (pass cargo's exit code as the third argument).

    cargo test -- --show-output 2>&1 | tee cargo.txt; python3 scripts/ci/cargotest_summary.py cargo.txt "cargo test (amd64)" $?
"""
import os
import re
import sys

RUNNING = re.compile(r"^\s*Running (?:unittests )?(\S+)")
DOCTESTS = re.compile(r"^\s*Doc-tests (\S+)")
TEST = re.compile(r"^test (\S+) \.\.\. (ok|FAILED|ignored)")
STDOUT = re.compile(r"^---- (\S+) stdout ----$")


def main(path, title, cargo_rc):
    rows, outputs, current, where = [], {}, None, "?"
    with open(path, errors="replace") as f:
        for line in f:
            line = line.rstrip("\n")
            m = RUNNING.match(line) or DOCTESTS.match(line)
            if m:
                where = m.group(1).split("/")[-1].split("-")[0].removesuffix(".rs")
                current = None
                continue
            m = TEST.match(line)
            if m:
                rows.append((where, m.group(1), m.group(2)))
                continue
            m = STDOUT.match(line)
            if m:
                current = (where, m.group(1))
                outputs[current] = []
                continue
            if current and line.startswith(("successes:", "failures:", "test result:")):
                current = None
            if current:
                outputs[current].append(line)
    mark = {"ok": "pass", "FAILED": "**FAIL**", "ignored": "skip"}
    counts = {k: sum(1 for r in rows if r[2] == k) for k in mark}
    lines = [f"### {title}: {counts['ok']} passed, {counts['FAILED']} failed, {counts['ignored']} skipped", "",
             "| Binary | Test | Result | Output |", "|---|---|---|---|"]
    for where, name, res in rows:
        out = " ".join(l.strip() for l in outputs.get((where, name), []) if l.strip())
        lines.append(f"| {where} | {name} | {mark[res]} | {out[:200] if res == 'ok' else ''} |")
    for where, name, res in rows:
        if res == "FAILED":
            lines += ["", f"<details><summary>{name} output</summary>", "", "```",
                      "\n".join(outputs.get((where, name), []))[-4000:], "```", "</details>"]
    if cargo_rc != 0 and counts["FAILED"] == 0:
        lines += ["", f"cargo exited with {cargo_rc} before or after the tests; see the job log."]
    report = "\n".join(lines) + "\n"
    print(report)
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
            f.write(report)
    return 1 if counts["FAILED"] or cargo_rc != 0 or not rows else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1], sys.argv[2], int(sys.argv[3]) if len(sys.argv) > 3 else 0))
