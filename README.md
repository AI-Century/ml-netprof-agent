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
InfiniBand, NVLink and PCIe collectors still read on scrape for now.

Tests run without NICs, HCAs or GPUs: `make test` (fake clock and sources, recorded `/proc/net/dev`
snapshots) and `make test-linux-ib` (fake IB sysfs). CI runs both on linux/amd64 and linux/arm64 and
builds the no-cgo binaries for both.
