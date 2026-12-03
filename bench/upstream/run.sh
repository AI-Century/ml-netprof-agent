#!/usr/bin/env bash
# Times the original agent's NIC read path (BenchmarkStats) on the shared
# fixtures. Usage: bench/upstream/run.sh OUT.txt [COUNT] [BENCHTIME]
# The original is the commit in bench/upstream/REF (the fork's import of
# upstream HEAD, before any fork changes), checked out as a git worktree.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
out="$(realpath -m "$1")"; count="${2:-5}"; benchtime="${3:-1s}"
ref="$(tr -d '[:space:]' < "$here/REF")"
wt="${UPSTREAM_WORKTREE:-$repo/.bench-upstream}"
if [ ! -d "$wt" ]; then
  git -C "$repo" fetch -q origin "$ref" 2>/dev/null || true
  git -C "$repo" worktree add -q --detach "$wt" "$ref"
fi
cp "$here/netio_bench_test.go.in" "$wt/internal/netio/zz_upstream_bench_test.go"
cd "$wt"
NETPROF_BENCH_FIXTURES="$repo/bench/fixtures" go test -run '^$' -bench '^BenchmarkStats$' -benchmem \
  -count "$count" -benchtime "$benchtime" ./internal/netio/ | tee "$out"
