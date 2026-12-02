#!/usr/bin/env bash
# Builds the three collector binaries the homelab benchmark runs, for this
# host's architecture, into bin/:
#   bin/agent           the Go fork (static, CGO off)
#   bin/netprof         the Rust collector (static musl when the target is
#                       installed, otherwise the host's default target)
#   bin/agent-upstream  the original agent at bench/upstream/REF
# Needs go, cargo and git. Run from anywhere: bench/homelab/build.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
mkdir -p "$repo/bin"

echo "go fork  -> bin/agent"
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o bin/agent ./cmd/agent)

case "$(uname -m)" in
  x86_64) musl=x86_64-unknown-linux-musl ;;
  aarch64|arm64) musl=aarch64-unknown-linux-musl ;;
  *) musl= ;;
esac
if [ -n "$musl" ] && rustup target list --installed 2>/dev/null | grep -qx "$musl"; then
  echo "rust     -> bin/netprof (static, $musl)"
  (cd "$repo/rust" && cargo build --locked --release --target "$musl")
  cp "$repo/rust/target/$musl/release/netprof" "$repo/bin/netprof"
else
  echo "rust     -> bin/netprof (host target; 'rustup target add $musl' for the static build)"
  (cd "$repo/rust" && cargo build --locked --release)
  cp "$repo/rust/target/release/netprof" "$repo/bin/netprof"
fi

ref="$(tr -d '[:space:]' < "$repo/bench/upstream/REF")"
wt="${UPSTREAM_WORKTREE:-$repo/.bench-upstream}"
if [ ! -d "$wt" ]; then
  git -C "$repo" fetch -q origin "$ref" 2>/dev/null || true
  git -C "$repo" worktree add -q --detach "$wt" "$ref"
fi
echo "original -> bin/agent-upstream ($ref)"
(cd "$wt" && CGO_ENABLED=0 go build -trimpath -o "$repo/bin/agent-upstream" ./cmd/agent)

ls -l "$repo/bin/agent" "$repo/bin/netprof" "$repo/bin/agent-upstream"
