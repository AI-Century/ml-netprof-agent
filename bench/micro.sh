#!/usr/bin/env bash
# Microbenchmarks B01-B09 for the Go fork, the Rust collector and the
# original agent, on the shared fixtures, with one Markdown report.
#
#   bench/micro.sh [--out DIR] [--count N] [--benchtime T] [--base DIR] [--gate]
#
# --base DIR is a checkout of another commit (CI passes the PR's base):
# its Go benchmarks run interleaved with this checkout's, round by round,
# and its Rust benchmarks are saved as criterion's "base" baseline, so the
# report can compare the two on the same machine. Works the same on a CI
# runner and on a homelab host; only the homelab numbers are citable.
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
out="$repo/bench-out"; count=8; benchtime=300ms; base=""; gate=""
crit=(--warm-up-time 1 --measurement-time 3 --noplot)
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$(realpath -m "$2")"; shift 2 ;;
    --count) count="$2"; shift 2 ;;
    --benchtime) benchtime="$2"; shift 2 ;;
    --base) base="$(realpath "$2")"; shift 2 ;;
    --gate) gate="--gate"; shift ;;
    *) echo "unknown argument $1" >&2; exit 2 ;;
  esac
done
mkdir -p "$out/bin"
export NETPROF_BENCH_FIXTURES="$repo/bench/fixtures"
rm -f "$out"/go-head.txt "$out"/go-base.txt

# Go: build each package's test binary once per side, then interleave runs.
build_side() { # side dir
  local side="$1" dir="$2" pkg tags
  for pkg in netio sampler jsonl collector; do
    grep -qs "func Benchmark" "$dir"/internal/$pkg/*_test.go || continue
    tags=""; cgo=""
    if [ "$pkg" = collector ]; then
      tags="-tags infiniband"
      # The DCGM benchmarks (B09) need the nvlink tag, which needs cgo; go-dcgm
      # loads libdcgm at run time, so no GPU or DCGM install is needed to build.
      if grep -qs "func BenchmarkNVLink" "$dir"/internal/collector/*_test.go; then
        tags="-tags infiniband,nvlink"; cgo=1
      fi
    fi
    (cd "$dir" && env ${cgo:+CGO_ENABLED=1} go test $tags -c -o "$out/bin/$side-$pkg" ./internal/$pkg)
  done
}
build_side head "$repo"
[ -n "$base" ] && build_side base "$base"
for i in $(seq "$count"); do
  for side in base head; do
    for bin in "$out"/bin/$side-*; do
      [ -e "$bin" ] || continue
      "$bin" -test.run '^$' -test.bench . -test.benchmem -test.benchtime "$benchtime" -test.count 1 \
        | grep '^Benchmark' >> "$out/go-$side.txt"
    done
  done
  echo "go round $i/$count done" >&2
done

# The original agent's read path.
"$repo/bench/upstream/run.sh" "$out/upstream.txt" "$count" "$benchtime" > /dev/null

# Rust: build each side's bench binary once, then interleave short
# criterion runs round by round, like the Go runs, each into its own
# directory. Sequential base-then-head runs drifted enough on a shared
# machine to flag identical code as slower.
rust_exe() { # dir target-dir
  (cd "$1/rust" && CARGO_TARGET_DIR="$2" cargo bench --bench hot --no-run --message-format=json 2>/dev/null) \
    | python3 -c 'import sys,json
for l in sys.stdin:
    m = json.loads(l)
    if m.get("reason") == "compiler-artifact" and m.get("executable") and m["target"]["name"] == "hot":
        print(m["executable"])'
}
rm -rf "$out/crit"
declare -A rexe
rexe[head]="$(rust_exe "$repo" "$repo/rust/target")"
if [ -n "$base" ] && [ -f "$base/rust/benches/hot.rs" ]; then
  rexe[base]="$(rust_exe "$base" "$base/rust/target")"
fi
rcrit=(--warm-up-time 0.3 --measurement-time 1 --noplot)
for i in $(seq "$count"); do
  for side in base head; do
    [ -n "${rexe[$side]:-}" ] || continue
    CRITERION_HOME="$out/crit/$side/$i" NETPROF_BENCH_ALLOCS="$out/rust-$side-allocs.json" \
      "${rexe[$side]}" --bench "${rcrit[@]}" > "$out/rust-$side.txt" 2>&1
  done
  echo "rust round $i/$count done" >&2
done

# A language whose code and fixtures are byte-identical to the base can't have
# regressed: its rows are still shown (the spread is runner noise) but not gated.
src_digest() { # dir lang
  local spec
  if [ "$2" = rust ]; then spec=(rust/src rust/benches rust/Cargo.toml rust/Cargo.lock bench/fixtures)
  else spec=('*.go' go.mod go.sum bench/fixtures ':!rust'); fi
  (cd "$1" && git ls-files -co --exclude-standard -- "${spec[@]}" | LC_ALL=C sort -u \
    | while IFS= read -r f; do [ -f "$f" ] && printf '%s\n' "$f"; done \
    | xargs -r -d '\n' sha256sum | sha256sum | cut -c1-64)
}
same=""
if [ -n "$base" ]; then
  for lang in go rust; do
    [ "$(src_digest "$repo" $lang)" = "$(src_digest "$base" $lang)" ] && same="$same --${lang}-unchanged"
  done
fi

cpu="$(grep -m1 'model name' /proc/cpuinfo 2>/dev/null | cut -d: -f2 | sed 's/^ //' || true)"
ctx="Host: $(uname -m), ${cpu:-unknown CPU}, $(nproc) CPUs; $(go version | cut -d' ' -f3); $(rustc --version | cut -d' ' -f1-2); $count rounds (Go $benchtime per benchmark, Rust criterion 1 s), base and PR interleaved."
python3 "$repo/scripts/ci/bench_report.py" --go "$out/go-head.txt" \
  $( [ -s "$out/go-base.txt" ] && echo --go-base "$out/go-base.txt" ) \
  --upstream "$out/upstream.txt" --rust-rounds "$out/crit/head" --rust-allocs "$out/rust-head-allocs.json" \
  $( [ -d "$out/crit/base" ] && echo --rust-base-rounds "$out/crit/base" --rust-base-allocs "$out/rust-base-allocs.json" ) \
  --context "$ctx" $same $gate | tee "$out/report.md"
