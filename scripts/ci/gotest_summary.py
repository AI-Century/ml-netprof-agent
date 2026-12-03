#!/usr/bin/env python3
"""Turn `go test -json` output into a table of every test and its result.

Added in the AI-Century fork so the names and results of every test show on
the workflow run's Summary page. Exits non-zero if any test or package failed.

    go test -json ./... > test.json; python3 scripts/ci/gotest_summary.py test.json "go test (amd64)"
"""
import json
import os
import sys


def main(path, title):
    tests, pkgs, output = {}, {}, {}
    with open(path) as f:
        for line in f:
            line = line.strip()
            if not line.startswith("{"):
                continue
            e = json.loads(line)
            key = (e.get("Package", ""), e.get("Test"))
            if e.get("Action") == "output":
                output.setdefault(key, []).append(e.get("Output", ""))
            if e.get("Action") in ("pass", "fail", "skip"):
                if e.get("Test"):
                    tests[key] = (e["Action"], e.get("Elapsed", 0))
                else:
                    pkgs[key[0]] = e["Action"]
    counts = {a: sum(1 for v in tests.values() if v[0] == a) for a in ("pass", "fail", "skip")}
    failed_pkgs = [p for p, a in pkgs.items() if a == "fail"]
    mark = {"pass": "pass", "fail": "**FAIL**", "skip": "skip"}
    lines = [f"### {title}: {counts['pass']} passed, {counts['fail']} failed, {counts['skip']} skipped", "",
             "| Package | Test | Result | Seconds |", "|---|---|---|---|"]
    for (pkg, test), (action, secs) in sorted(tests.items()):
        if "/" in test and action == "pass":
            continue  # subtests: listed only when they fail or skip
        lines.append(f"| {pkg.split('/')[-1]} | {test} | {mark[action]} | {secs:.2f} |")
    for (pkg, test), (action, _) in sorted(tests.items()):
        if action == "fail":
            lines += ["", f"<details><summary>{test} output</summary>", "", "```",
                      "".join(output.get((pkg, test), []))[-4000:], "```", "</details>"]
    for p in failed_pkgs:
        if not any(k[0] == p and v[0] == "fail" for k, v in tests.items()):
            lines += ["", f"Package {p} failed to build or run:", "```", "".join(output.get((p, None), []))[-4000:], "```"]
    report = "\n".join(lines) + "\n"
    print(report)
    if os.environ.get("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
            f.write(report)
    sys.exit(1 if counts["fail"] or failed_pkgs else 0)


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2] if len(sys.argv) > 2 else "go test")
