# netprof (Rust collector)

A Rust port of the Go agent's NIC path, held to the same behaviour
([docs/CONTRACT.md](../docs/CONTRACT.md)) by the shared conformance suite
([conformance/](../conformance/)). Added in the AI-Century fork.

## What is ported

| Part | Go file | Rust module |
|---|---|---|
| `/proc/net/dev` parser, transport and link speed from sysfs | `internal/netio/procnetdev.go`, `sysfs.go`, `procprovider.go` | `src/netio.rs` |
| Fixed-rate sampler (absolute `CLOCK_MONOTONIC` deadlines, skip-ahead, degraded gaps) | `internal/sampler/sampler.go`, `clock_linux.go` | `src/sampler.rs`, `src/clock.rs` |
| Preallocated ring buffer | `internal/sampler/ring.go` | `src/ring.rs` |
| JSONL in compute-sweep's tracer v1 format | `internal/jsonl/writer.go` | `src/jsonl.rs` |
| `/metrics` (NIC series and sampler counters, same names and help) | `internal/collector/netio.go`, `internal/sampler/metrics.go` | `src/metrics.rs`, `src/http.rs` |
| Config file (same keys and defaults) | `internal/config` | `src/config.rs` |
| Replay mode for the conformance suite | `internal/replay/replay.go` | `src/replay.rs` |

Flags are the Go agent's: `-config`, `-rate-hz`, `-proc-root`, `-sys-root`, `-jsonl`,
`-jsonl-flush-ms`, `-duration`, `-listen` (`off` disables HTTP), `-replay`, `-metrics-out`,
`-check-config`. The crate has no `unsafe` code (`#![forbid(unsafe_code)]`); system calls go through
`rustix`.

## Not ported yet

- **GPU through NVML.** The `GpuSource` trait and a mock are in `src/gpu.rs`, but there is no real NVML
  backend, so a run lists `gpu` under `missing` in the JSONL start line with the reason. A static musl
  build cannot load the glibc `libnvidia-ml.so`; the NVML backend will need a glibc build.
- **DCGM** (NVLink, PCIe) and **InfiniBand** (`/sys/class/infiniband` port counters). These stay in the Go
  agent until the NIC path has been through the optimization rounds.
- **The Go runtime series** (`go_*`) on `/metrics`, which have no Rust equivalent.
- **Quoted numbers in the config** (`rate_hz: "100"`): the Go agent accepts them through viper, this
  collector rejects them. Recorded as test K07, an expected divergence until O11.

## Build and test

```
cargo build --release                                     # dynamic, for development
cargo build --release --target x86_64-unknown-linux-musl  # static (aarch64-unknown-linux-musl on arm64)
cargo test --release                                      # unit and end-to-end tests
python3 ../conformance/run.py --bin go=../bin/agent --bin rust=target/release/netprof
```

Test names start with their ID in [docs/TESTING.md](../docs/TESTING.md) (`r04_push_does_not_allocate`
is R04). CI runs them on amd64 and arm64 and lists every test on the run's Summary page.
