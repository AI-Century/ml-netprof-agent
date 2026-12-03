# ml-netprof-agent (AI-Century fork)

Fork of the `agent/` directory of [Yayka/ml-infra-profiler](https://github.com/Yayka/ml-infra-profiler)
at upstream commit 4c90c8c, with its history. Original work by the ml-infra-profiler authors for MIRI TGT's
*De-risking Interconnect Limits for AI Verification*, under the MIT License (see LICENSE).

AI-Century changes: module path renamed to `github.com/AI-Century/ml-netprof-agent`. Further changes
(fixed-rate sampler, GPU telemetry, JSONL output, arm64 builds) land as separate commits.

## Fixed-rate sampler (AI-Century fork)

The original agent read NIC counters only when Prometheus scraped, so the scrape interval (15 s by
default) set the time resolution. The fork reads them on its own clock instead (`internal/sampler`):

- A goroutine locked to one OS thread wakes on absolute monotonic deadlines (`start + k·period`,
  `clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME)` on Linux), so the period does not drift.
- Each sample carries the `CLOCK_MONOTONIC` time its read started and how long the read took, and goes
  into a preallocated ring buffer.
- `/metrics` serves the newest buffered sample; a scrape never reads the OS for NIC counters.
- Deadlines whose period passes with no read are counted in `ml_sampler_missed_deadlines_total`. The
  sampler skips ahead to the current slot instead of bursting to catch up. Gaps over 150 ms between
  samples are counted in `ml_sampler_degraded_gaps_total`.

Set the rate with `sampler.rate_hz` in the config (default 100, range up to 10000) or `-rate-hz`.
InfiniBand, NVLink and PCIe collectors still read on scrape for now. NVLink and PCIe ask DCGM for
the latest value of each field, and DCGM refreshes them every `nvlink.watch_interval_ms` (default
1000; DCGM's own default is 30 s).

Tests run without NICs, HCAs or GPUs: `make test` (fake clock and sources, recorded `/proc/net/dev`
snapshots), `make test-linux-ib` (fake IB sysfs) and `make test-nvlink` (fake DCGM source; needs cgo
but not DCGM, which go-dcgm loads at run time). CI runs all three on linux/amd64 and linux/arm64.

Every build has an amd64 and an arm64 target (O10): `make build-linux-arm64` (Ethernet; Jetson, Pi),
`build-linux-ib-arm64`, `build-linux-nvidia-arm64` and `build-linux-full-arm64` (Grace Hopper; cgo, so
build them on an arm64 machine), and `rust-arm64` for the Rust collector. The Ethernet, InfiniBand and
Rust builds are static. CI builds all of them on an amd64 and an arm64 machine and runs the Ethernet
builds for 3 s on each (`make smoke BIN=...` does the same by hand).

## JSONL output, roots and replay (AI-Century fork)

- `-jsonl FILE` also writes every sample as JSON lines in compute-sweep's tracer format, so
  `compute-sweep fingerprint` reads it unchanged. A writer goroutine drains the ring every 200 ms
  (`-jsonl-flush-ms`); the sampler never waits on it. SIGINT, SIGTERM or `-duration` end the run with
  a final drain and an end line carrying the sample, missed-deadline and error counts.
- `-proc-root` and `-sys-root` point the NIC reader at another tree (a host `/proc` mounted in a
  container, or a fixture). `-listen off` runs without the HTTP server.
- `/proc/net/dev` is parsed by the fork's own parser (`internal/netio/procnetdev.go`) rather than
  gopsutil, which panicked on a short line. A bad line now drops only that interface and is counted in
  `ml_net_malformed_lines_total`.
- A byte counter that grows faster than twice its link speed (the Jetson nvethernet 2³² jump, for one)
  is counted in `ml_net_counter_glitches_total` and gets a `glitch` line in the JSONL, next to the raw
  value, which is still written as read (O9; [CONTRACT §5](docs/CONTRACT.md)).
- The config file is read with `gopkg.in/yaml.v3` rather than viper, and macOS counters come from
  `netstat -ibdnW` rather than gopsutil (O11). Keys are matched exactly and a quoted number is an
  error, as in the Rust collector. The Makefile's builds are stripped (`-trimpath -ldflags="-s -w"`);
  set `GO_BUILD_FLAGS=` for a debug build.
- `-replay DIR` runs the whole pipeline over a recorded scenario on a fake clock; the conformance suite
  uses it to hold this agent and the Rust collector to the same output, byte for byte.

## Rust collector (AI-Century fork)

[rust/](rust/) holds `netprof`, a Rust port of this agent's NIC path: the same sampler, ring, parser,
JSONL and `/metrics`, with the same flags. It passes the same conformance scenarios as the Go agent and
builds as a static binary for linux/amd64 and linux/arm64. GPU (NVML), DCGM and InfiniBand are not
ported yet; [rust/README.md](rust/README.md) lists what is and is not there.

The behaviour both collectors share is in [docs/CONTRACT.md](docs/CONTRACT.md), the test plan in
[docs/TESTING.md](docs/TESTING.md), and the shared scenarios in [conformance/](conformance/).

## Benchmarks (AI-Century fork)

- **CI regression check:** every pull request runs `bench/micro.sh`, which times the original agent,
  the Go fork and Rust on the same fixtures and compares the PR against its base. The tables are on the
  `bench` workflow run's Summary page. GitHub runner timings only catch slowdowns; they are not citable.
- **Hardware runs (the citable numbers):** [bench/homelab](bench/homelab/README.md) runs every collector
  on one host at each target rate against the same traffic, following the spec's benchmark protocol.
