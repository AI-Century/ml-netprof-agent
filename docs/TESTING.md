# Test plan: Go agent and Rust collector

Added in the AI-Century fork. This is the shared test suite for both
implementations of the NIC collector, the edge cases it covers, and where each
test runs. The behaviour being tested is written down in
[CONTRACT.md](CONTRACT.md).

## How the suite is built

There are three layers, and every edge case lives in the cheapest layer that
can check it.

1. **Conformance scenarios** (`conformance/`): a recorded or synthetic
   `/proc` and `/sys` tree per step, a `scenario.json`, and a golden JSONL and
   `/metrics` result. Both binaries run each scenario in replay mode and must
   produce the golden output byte for byte (JSONL) or series for series
   (`/metrics`). The goldens are computed by `conformance/ref.py`, a small,
   independent Python model of the contract, so they are not simply "whatever
   Go printed": three implementations have to agree. This is the quality bar:
   **bit-for-bit agreement on counters between Go, Rust and the reference.**
2. **Unit tests** in each language for things a scenario cannot reach:
   allocation counts, concurrency, the real system clock, error paths inside a
   single function.
3. **Benchmarks** (`go test -bench`, criterion) on the same fixtures, compared
   against the PR's base branch on the same CI runner.

Hardware tests (real NICs, real traffic, GPUs) run on the homelab and the H100
pair under the [benchmark protocol](#hardware-runs-homelab-and-h100); CI never
claims hardware numbers.

Columns below:

- **Where**: `conf` = shared conformance scenario (runs against Go and Rust);
  `go` / `rust` = unit test in that language; `both` = a unit test in each.
- **Runs on**: `CI` (every PR, amd64 and arm64), `homelab`, `H100`.
- **When**: `now` = in the first test PRs; `O2`, `O3`, ... = lands with that
  optimization (the optimization must keep every earlier test green);
  `later` = after the NIC path is at parity.

## P. Parsing /proc/net/dev

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| P01 | Real Linux 6.x file, header plus `lo`, `eth0`, `ib0`, `docker0` | Header skipped, `lo` dropped, counters exact | conf | CI | now |
| P02 | Kernel 3.x/4.x header spacing, names padded with spaces, wide counters that touch the `:` (`eth0:123`) | Same values as a normally spaced file | conf | CI | now |
| P03 | Line with no `:` among valid lines | Line skipped, `malformed_lines` +1, others kept | conf | CI | now |
| P04 | Name longer than 15 bytes; empty name (`   : 1 2 ...`) | Line rejected, counted | conf | CI | now |
| P05 | Tabs, `\r\n` endings, `\v`/`\f` between fields | Parsed as whitespace | conf | CI | now |
| P06 | 17+ fields (future kernel column) | First 16 used, line kept | conf | CI | now |
| P07 | Last line cut off mid-number with no `\n` (truncated read) | Line rejected, counted; the cut number is never reported | conf | CI | now |
| P08 | Line with 12 fields (the case that panics gopsutil) | Line rejected, counted, no crash | conf, go | CI | now |
| P09 | Field is `-5`, `+5`, `0x10`, `1_000`, `1e3`, `18446744073709551616` (2⁶⁴), empty | Line rejected, counted | conf | CI | now |
| P09b | Field is `18446744073709551615` (2⁶⁴−1), `0000123` | Accepted, exact value | conf | CI | now |
| P10 | `include_interfaces: ["eth","ib"]` with `docker0`, `veth1a2b`, `ens5` present | Only `eth*`, `ib*` kept | conf | CI | now |
| P11 | `lo` and `lo0` present, empty include list | Both dropped, all others kept | conf | CI | now |
| P12 | Same name twice in one read | First kept, second rejected and counted | conf | CI | now |
| P13 | One bad line among 3 good | 3 rows written for that sample | conf | CI | now |
| P14 | `/proc/net/dev` missing at one step, present again later | That step: no rows, `read_errors` +1; sampling continues | conf | CI | now |
| P15 | 1000 interfaces (container host with veths), file ≈ 120 KB | All parsed, file order kept | conf | CI | now |
| P16 | File larger than the reader's initial buffer | Buffer grows, nothing truncated | both | CI | O2 |
| P17 | The file is rewritten between reads, growing and shrinking | Each read sees the file as it is now (pread from offset 0 on the kept-open file) | both | CI | O2 |
| P18 | File missing, then present; roots changed | The missing read fails; later reads reopen and succeed; a root change always reopens | both | CI | O2 |
| P19 | The same parser reused across reads, interfaces churning, duplicates past the scan limit | Duplicates caught within a read only; name table stays bounded | both | CI | O2 |
| P20 | Read + parse of a 1000-interface file, after one warm-up read | Zero allocations | both | CI | O2 |
| P17 | Empty file (header only, or zero bytes) | Sample stored with no interfaces; no rows; no error | conf | CI | now |
| P18 | Non-UTF-8 and control bytes in a name | Escaped as `\u00XX` in JSONL, identically | conf | CI | now |
| P19 | Name containing `"` and `\` | Escaped `\"` and `\\` | conf | CI | now |

## S. Interface metadata from /sys

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| S01 | `device/infiniband` present on an interface named `eth2` (IPoIB renamed) | `transport: infiniband` | conf | CI | now |
| S02 | `ib0` with no sysfs entry at all | `infiniband` by prefix | conf | CI | now |
| S03 | `efa0`, `eth0`, `enp1s0`, `wlan0`, `bond0` | `efa`, `ethernet`, `ethernet`, `unknown`, `unknown` | conf | CI | now |
| S04 | `device/infiniband` is a dangling symlink | Treated as absent | both | CI | now |
| S05 | Interface renamed mid-run (`eth0` disappears, `ens5` appears with same counters) | New name gets its own rows and transport; old name stops | conf | CI | now |
| S06 | `speed` = `1000\n`, `400000`, `100000` | Recorded in `link_mbps` | conf | CI | now |
| S07 | `speed` = `-1` (link down), `0` | Not recorded | conf | CI | now |
| S08 | `speed` file missing (virtual NIC, WiFi) | Not recorded | conf | CI | now |
| S09 | `speed` = `garbage`, empty, `99999999999999999999` | Not recorded, no error | conf | CI | now |
| S10 | Reading `speed` fails with EINVAL (real driver behaviour) | Not recorded | go, rust | CI (fault-injecting reader) | now |
| S11 | Transport cached once; `device/infiniband` goes away while the interface stays (and a read fails); then the interface disappears for one read and returns with a different device | Cached value kept while present, failed read included; detected again on return (`s11a`, `s11b`) | both | CI | O3 |
| S12 | A full read (read + parse + transport) of 1000 interfaces once every transport is cached | Zero allocations | both | CI | O3 |

## C. Counter values across samples

Collectors pass counters through raw (CONTRACT §5). These scenarios check
that nothing in either implementation "fixes", clamps or loses them, and that
`compute-sweep fingerprint` can still see the event.

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| C01 | Counter steps 4294967200 → 100 (32-bit wraparound, armv7 or old driver) | Both values written exactly | conf | CI | now |
| C02 | Counter steps 18446744073709551600 → 50 (64-bit wrap) | Both written exactly, no float rounding | conf | CI | now |
| C03 | Counter resets to 0 (driver reload, `ip link set down/up` on some NICs) | Written exactly | conf | CI | now |
| C04 | Jetson nvethernet glitch: counter jumps by exactly 2³² between two 10 ms samples on a 1000 Mbit/s link | Written raw; `link_mbps` present so analysis rejects it | conf | CI | now |
| C05 | Delta faster than link speed that is not a 2³² multiple | Written raw | conf | CI | now |
| C06 | Link speed unknown or 0 with a big jump | Written raw; no `link_mbps` entry | conf | CI | now |
| C07 | O9 in the collector: deltas faster than link speed counted per device (`ml_net_counter_glitches_total`, a `glitch` meta line); raw values still written | Counter +1, values unchanged; scenarios c01 and c11 | conf | CI | now |
| C08 | Values above 2⁵³ in `/metrics` (float64) | Same rounding in Go and Rust | conf | CI | now |
| C09 | Interface appears mid-run (VF, tunnel) beyond the ring's +4 headroom | Rows correct; ring grows once | conf, both | CI | now |
| C10 | Interface disappears mid-run | Its rows stop; others continue | conf | CI | now |
| C11 | O9 boundary: exactly 2× line rate is not a glitch, one byte more is; 128-bit products do not overflow; speed unknown, −1 or elapsed 0 means no check | As stated | unit, both | CI | now |
| C12 | O9: a driver that publishes counters every 4th read; the 4.5 MB batch after 40 ms on 1000 Mbit/s is not a glitch, the same 4.5 MB in 10 ms is | Judged over time since the counter last changed | unit, both; conf c11 | CI | now |
| C13 | O9: a wrap or reset is not a glitch; the next step is measured from the new value; a tx jump is reported as `tx` | As stated | unit, both | CI | now |
| C14 | O9: link speed is read when an interface is found; one that comes back starts over with its new speed; a read without a time (the probe) checks nothing | As stated | unit, both; conf c11 | CI | now |
| C15 | O9: a read with the glitch check allocates nothing once warmed up | 0 allocations | unit, both | CI | now |
| C16 | O9 sampler: glitches stamped with the sample's time, counted for /metrics, queued for the writer only with JSONL on and at most 4096; glitch lines of lost samples come before the next written sample | As stated | unit, both; conf c11 | CI | now |

## T. Timing

Scenario timing runs on the fake clock, so lateness is exact and the
expected counts are computed by hand in `scenario.json`.

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| T01 | 100 Hz, every wakeup on time, 10 samples | `mono_ns` spaced exactly 10 ms, `missed_deadlines` 0 | conf | CI | now |
| T02 | One wakeup 4 ms late at 100 Hz | That sample stamped 4 ms late; next sample back on the 10 ms grid; 0 missed | conf | CI | now |
| T03 | One wakeup 25 ms late at 100 Hz | 2 missed; the next read happens once, in the current slot; no burst of catch-up reads | conf | CI | now |
| T04 | 2 s stall at 100 Hz | 200 missed, 1 degraded gap | conf | CI | now |
| T05 | Gap exactly 150 ms, then 150 ms + 1 ns (degraded_gap 150 ms) | First not degraded, second degraded | conf | CI | now |
| T06 | Read error at one step | Schedule unchanged; next sample on its own deadline | conf | CI | now |
| T07 | Wall clock steps back 1 h after start | `t` keeps advancing with `mono_ns` | both | CI | now |
| T08 | 3 Hz (period 333 333 333 ns) for 1000 samples; 7 Hz | Deadline k is exactly start + k × period; no accumulated drift | conf, both | CI | now |
| T09 | Cancellation | Run returns within one period | both | CI | now |
| T10 | `clock_nanosleep` interrupted (EINTR) | Same absolute deadline retried | go | CI | now |
| T11 | Real clock, 100 Hz for 2 s on a CI runner | Runs, counts are reported; not gated (shared runners are noisy) | both | CI | now |
| T12 | Highest sustained rate (< 0.1 % missed), jitter p50/p99 | Spec pass bars | bench | homelab, H100 | later |

## R. Ring buffer

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| R01 | Push capacity + 3 samples | Oldest 3 overwritten, newest kept in order | both | CI | now |
| R02 | Reader asks for samples after an overwritten one | Told exactly how many were lost | both | CI | now |
| R03 | Latest before any push; capacity 0 or 1 asked for | No sample; capacity raised to 2 | both | CI | now |
| R04 | Push with the interface count within the preallocated size | 0 allocations per push (Go `testing.AllocsPerRun`, Rust counting allocator) | both | CI | now |
| R05 | One writer, readers draining concurrently | No data race (`go test -race`); Rust by construction | go | CI | now |
| R06 | Writer falls behind on a tiny ring | `lost` line and `lost_samples` in JSONL match the overwritten count | conf | CI | now |

## J. JSONL output

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| J01 | Every scenario | Go and Rust JSONL identical byte for byte except `collector`, `collector_version` | conf | CI | now |
| J02 | Start line first, end line last, end line counts match the run | Yes | conf | CI | now |
| J03 | First read fails, later reads succeed | No `net` rows until the first success | conf | CI | now |
| J04 | 2⁶⁴−1 counter | Printed exactly | conf | CI | now |
| J05 | Names needing escapes | Same escaping in both | conf | CI | now |
| J06 | `t` formatting at a second boundary and with 9 significant decimals | `<s>.<9 digits>`, identical | conf | CI | now |
| J07 | Output read by compute-sweep's `counter_rates` | Reads unchanged (checked by a small stdlib Python test in CI) | conf | CI | now |
| J08 | SIGTERM during a real run | Ring drained, end line written, file valid | both | CI | now |

## M. /metrics

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| M01 | NIC series names and labels | Unchanged from the original agent | conf | CI | now |
| M02 | `ml_sampler_*` series | Present with the same values in both | conf | CI | now |
| M03 | Scrape before the first sample | No NIC series | both | CI | now |
| M04 | Every scenario | Parsed `ml_*` series equal between Go, Rust and golden | conf | CI | now |
| M05 | Interface name with invalid UTF-8 (Linux allows it) | Label gets U+FFFD per bad byte; the original agent panicked on every scrape | conf, go | CI | now |
| M06 | Interface seen again, its transport changes, a new one appears, one goes away and comes back | Each scrape prints exactly what the original printed for the same counters; labels are built once per interface and rebuilt on a transport change | go (`TestM06…`) | CI | O7 |
| M07 | Overlapping scrapes | Every scrape complete, no data race (`-race`) | go (`TestM07…`) | CI | O7 |
| M08 | Allocations per NIC series in `Collect` | At most 1.5 (the original built a new metric with ~13 allocations per series) | go (`TestM08…`) | CI | O7 |

## K. Configuration

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| K01 | `rate_hz` 0, −1, 10001, `.nan` | Startup error, non-zero exit | conf | CI | now |
| K02 | `buffer_seconds` 0 or negative; ring over 10 million samples | Startup error | conf | CI | now |
| K03 | Missing config file | Startup error | conf | CI | now |
| K04 | Empty file; only `sampler:` set | Defaults fill the rest | conf | CI | now |
| K05 | Unknown keys | Ignored by both | conf | CI | now |
| K06 | `-rate-hz` flag overrides the file | Flag wins | conf | CI | now |
| K07 | Quoted number (`rate_hz: "100"`) | Startup error in both. Before O11 the Go agent's viper accepted it | conf | CI | now |
| K08 | macOS counters from `netstat -ibdnW` (O11, no gopsutil): the `<Link#N>` line per interface, blank Address, `*` on a down interface, `-` counters, values up to 2⁶⁴−1, bad lines counted | As stated | go (`TestK08…`, runs on Linux) | CI | now |
| K09 | A section that is present but empty (`sampler:`) | Its defaults stay | conf, go | CI | now |
| K10 | Keys in another case (`Sampler: Rate_Hz:`) | Ignored as unknown keys in both. Before O11 viper matched them case-insensitively | conf, go | CI | now |
| K11 | A value of the wrong type (a list, a mapping, `1.5` for an integer) | Startup error | conf, go | CI | now |

## G. GPU via NVML (Rust)

NVML is behind a trait so it can be tested without a GPU. The Go fork has no
NVML yet, so these are Rust-only for now.

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| G01 | `libnvidia-ml.so` absent | Start line lists `gpu` under `missing` with the reason; NIC sampling unaffected | rust | CI | now |
| G02 | Mock NVML with 2 GPUs | `gpu` rows with `power_w`, `sm_pct`, `mem_used_mib`, clocks, throttle mask | rust | CI | later |
| G03 | One field errors (NOT_SUPPORTED on a consumer card) | That field `null`, others present | rust | CI | later |
| G04 | Real RTX 2060 | Values match `nvidia-smi` within its update period | rust | homelab | later |
| G05 | H100 SXM, 18 NVLink links | All 18 present (O6) | rust | H100 | later |

## D. GPU links and PCIe via DCGM (Go)

The Go agent's NVLink and PCIe collectors (build tag `nvlink`, cgo) read DCGM
through a small interface, so they are tested with a fake source and need no
GPU. go-dcgm loads `libdcgm` at run time, so the tests build and run on any
Linux host with a C compiler.

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| D01 | Latest NVLink values for 2 GPUs | One series per GPU, link and direction, from one latest-value call (the original read DCGM's whole sample buffer and kept the newest per field in a map) | go (`TestD01…`) | CI | O5 |
| D02 | A value with an error status, or DCGM's blank / not-found / not-supported / not-permitted sentinels | Skipped (the original exported the sentinel as bandwidth) | go (`TestD02…`) | CI | O5 |
| D03 | A field the collector didn't ask for, or a string field | Ignored | go (`TestD03…`) | CI | O5 |
| D04 | DCGM call fails | Nothing emitted for that scrape, no crash | go (`TestD04…`) | CI | O5 |
| D05 | No NVLink (field group refused) or no GPUs | No series, no crash; DCGM stays open for PCIe | go (`TestD05…`) | CI | O5 |
| D06 | PCIe TX/RX as integer and as double | Both reported | go (`TestD06…`) | CI | O5 |
| D07 | GPU and link index labels | Precomputed strings, the same as `strconv` gives | go (`TestD07…`) | CI | O5 |
| D08 | Reading one value | No allocation (the value struct is over 4 KB; it is read through a pointer) | go (`TestD08…`) | CI | O5 |
| D09 | `nvlink.watch_interval_ms` | Default 1000; below 100 refused at load; DCGM watches at that interval (the original left DCGM's 30 s default) | go (config test) | CI | O5 |
| D11 | All 18 links watched; values for links 12 and 17 | Reported (the original watched L0–L11 only, so an H100's links 12–17 were never reported) | go (`TestD11…`) | CI | O6 |
| D12 | Link status says a GPU lacks a link (A100: links 12–17), but DCGM returns a plain 0 for it | Not reported; links that are down or disabled are still reported | go (`TestD12…`, `TestLinkMasks`) | CI | O6 |
| D13 | DCGM gives no link status, or doesn't list a GPU | Every link with a real value is reported for that GPU, as in O5 | go (`TestD13…`) | CI | O6 |
| D10 | Real H100 / A100 under NCCL traffic | Values match `dcgmi dmon` within one watch interval; an H100 shows 18 links per GPU and an A100 12 | go | H100 | later |

## I. InfiniBand sysfs

The Go agent has an InfiniBand collector (build tag `infiniband`). The Rust IB
path follows once the NIC path is at parity.

| ID | Case | Expected | Where | Runs on | When |
|---|---|---|---|---|---|
| I01 | `port_rcv_data` / `port_xmit_data` in 4-byte units | Reported ×4 | go (exists), conf | CI | now (Go), later (Rust) |
| I02 | Counter > 2⁶² so ×4 overflows `u64` | Original wraps silently; O4 multiplies in float64 for `/metrics` (IB has no JSONL rows yet; when it does they need exact integers) | go (`TestI02…`) | CI | O4 |
| I03 | Some of the 9 counter files missing (older OFED, `port_rcv_packets` absent) | Present ones reported, missing skipped | go (`TestI03…`, added in O4) | CI | O4 |
| I04 | Counter file unreadable (permission denied) | Skipped, no crash | go (`TestI04…`, skipped as root) | CI | O4 |
| I05 | Non-numeric, empty, over 2⁶⁴ or over-long counter file | Skipped | go (`TestI05…`, `TestParseCounter`) | CI | O4 |
| I06 | Device or port removed mid-run | Its series stop at once, no crash; the port's open files are dropped on the first failed read and the next scrape rescans | go (`TestI06…`, failing reader) | CI | O4 |
| I07 | Port added mid-run (hotplug) | Found on the first scrape at or after `RescanInterval` (30 s) | go (`TestI07…`, injected clock) | CI | O4 |
| I09 | `/sys/class/infiniband/<hca>` is a symlink into `/sys/devices`, as on real hosts | Device reported (the original skipped symlinked entries and reported nothing) | go (`TestI09…`) | CI | O4 |
| I10 | Counter rewritten in place between scrapes, longer then shorter | Each scrape reads the current value through the kept-open file | go (`TestIBRereadsKeptOpenFiles`) | CI | O4 |
| I11 | HCA name that is not valid UTF-8 | Label gets U+FFFD per bad byte (the original panicked on the scrape); labels are built once per port | go (`TestI11…`) | CI | O7 |
| I08 | Real ConnectX on the H100 pair | Bytes match `perfquery` | go, rust | H100 | later |

## A. Architectures and builds (O10)

| ID | Case | Expected | Kind | Where | Status |
|---|---|---|---|---|---|
| A01 | Go Ethernet and InfiniBand builds (`CGO_ENABLED=0`) and the Rust musl build, on linux/amd64 and linux/arm64 | Each builds and is statically linked | build | CI | now |
| A02 | Go NVLink and full builds (cgo, go-dcgm) on linux/amd64 and linux/arm64 | Each builds; libdcgm is loaded at run time, so the build machine needs no DCGM | build | CI | now |
| A03 | The static Go and Rust Ethernet builds run for 3 s at 100 Hz on each architecture's own machine, on its real `/proc` and `/sys` (`scripts/ci/smoke.py`) | JSONL starts and ends right, at least 90 % of the samples, `mono_ns` rising, end-line counts agree, `/metrics` answers | run | CI | now |
| A04 | The arm64 builds on a Jetson Orin and a Raspberry Pi | Same as A03, plus H01–H05 and H07 | run | homelab | by hand |

## B. Benchmarks (CI, relative only)

CI timings are a regression check only and are not citable: they come from
shared GitHub runners. The paper's numbers come from the hardware runs below.

Each runs on the fixtures in `bench/fixtures` (a 4-interface and a
1000-interface `/proc/net/dev`, an empty `/sys`, and a fake InfiniBand tree),
in Go (`go test -bench -benchmem`) and in Rust (criterion plus a counting
allocator in `rust/benches/hot.rs`). Go and Rust use the same names, so the
report lines them up.

| ID | Benchmark | What is timed | Reported |
|---|---|---|---|
| B01 | `Read/{small,large}` | Read `/proc/net/dev` into a buffer | ns/op, allocs/op |
| B02 | `Parse/{small,large}` | Parse a 4-interface and a 1000-interface file | ns/op, allocs/op |
| B03 | `Transport/{small,large}` | Transport detection for all interfaces | ns/op, allocs/op |
| B04 | `RingPush` | Ring push | ns/op, allocs/op |
| B05 | `Tick/{small,large}`, `Stats/{small,large}` | One full sample (read + parse + transport + push), and read + parse + transport alone | ns/op, allocs/op |
| B06 | `Encode` | JSONL encode of one sample | ns/op, allocs/op |
| B07 | `IBCollect` | InfiniBand collect over the fake sysfs (Go, `-tags infiniband`) | ns/op, allocs/op |
| B09 | `NVLinkCollect`, `NVLinkCollectH100`, `PCIeCollect` | One scrape of 8 GPUs from a fake DCGM source: A100s (12 links; links 12–17 come back "not supported"), H100s (18 links), and both PCIe fields, so the agent's own cost (Go, `-tags nvlink`, cgo) | ns/op, allocs/op |
| B10 | `Scrape/{small,large}` | One `/metrics` NIC scrape of 4 and 1000 interfaces from a fixed provider: the registry's `Gather`, which runs `Collect` and writes and checks every series (Go) | ns/op, allocs/op |
| B08 | `Stats/{small,large}` on the original agent | gopsutil's read path at `bench/upstream/REF`, built in a worktree, for reference | ns/op, allocs/op |

`bench/micro.sh` runs them all. In CI (`.github/workflows/bench.yml`) it runs
the PR's head and its base on the same runner in 8 interleaved rounds each,
and writes two tables to the run's Summary page: the same work in the original
agent, the Go fork and Rust, and this PR against its base.

Merge gate: every test and conformance scenario passes; no benchmark is slower
than its base by more than 10 % with p < 0.05 (two-sided Mann-Whitney U over
the rounds, the same test for Go and Rust); allocs/op never goes up.
A language whose code and benchmark fixtures are byte-identical to the base
is shown but not gated: with nothing changed, any difference is runner noise
(a local run on a busy machine showed Rust `Read/large` 26 % "slower" on
identical Rust code).

Overhead at a fixed rate: `bench/overhead.py` runs the PR's and the base's
Go and Rust binaries at 100 Hz (JSONL on, `/metrics` fetched every 1 s) for a 20 s window after
3 s of start-up, 5 rounds interleaved, and reports each one's CPU % (on-CPU
time of all threads over the window) and RSS. It also counts the samples
written, so a drop in CPU from missed samples can't pass as an improvement.
A PR whose CPU or RSS is more than 5 % above the base with p < 0.05 is flagged
on the Summary page. The flag is a warning, not a gate: an optimization should
lower per-read latency without raising overhead, and one that raises it has to
say why. The same CPU and RSS numbers come from the homelab run, and
`bench/homelab/steptime.py` adds the cost to a workload's step time.

## Hardware runs (homelab and H100)

These follow the spec's benchmark protocol and are not run in CI.
[`bench/homelab`](../bench/homelab/README.md) runs them: every collector (the
original agent scraped at 15 s, 1 s and back to back, the Go fork, Rust and
compute-sweep's tracer) at each rate, 5 repeats of 10 minutes.

| ID | Metric | Pass bar (spec) | Hosts | In bench/homelab |
|---|---|---|---|---|
| H01 | Highest sustained rate (< 0.1 % missed deadlines) | Rust ≥ 1 kHz on NICs | RTX 2060, Arc A750, Jetson Orin, arm64 control, then H100 | Yes |
| H02 | Sampling jitter p50/p99 | p99 < 10 % of the interval | same | Yes |
| H03 | Burst fidelity vs iperf3 schedule (10/50/200 ms bursts every 0.5/5/30 s) | Within one sample interval | same | Traffic and burst log only; analysis not yet |
| H04 | Counter accuracy vs iperf3 bytes | Within 1 % | same | Yes, with UDP traffic |
| H05 | Collector cost at 10/100/1000 Hz: CPU %, RSS, allocs/s | Rust < 2 % CPU at 1 kHz | same | Yes (allocs/s for Go builds only) |
| H06 | Cost to a fixed training run (step time) | < 0.5 % slower | RTX 2060, H100 | Yes, `bench/homelab/steptime.py` |
| H07 | Binary size, time to first sample | Reported | all | Yes |
| H08 | Jetson nvethernet glitch seen live | Rejected by analysis, and counted as a glitch by O9 | Jetson Orin | No, checked by hand |

Each hardware result records the exact build (Go version and flags, Rust
profile and target), and only release builds are timed.

## Running it

```
go test -race ./...                       # Go unit tests
go test -tags infiniband ./...            # plus the InfiniBand collector
(cd rust && cargo test)                   # Rust unit tests
python3 conformance/run.py                # both binaries over every scenario
bench/micro.sh --out bench-out          # all micro-benchmarks, three-way table in bench-out/report.md
bench/micro.sh --base ../other-checkout --gate   # also time a base checkout and apply the merge gate
make build-linux-arm64 rust-arm64 && make smoke BIN=bin/agent-linux-arm64   # build for arm64 and run it for 3 s on this host
bench/homelab/build.sh && bench/homelab/run.py plan --iface IFACE   # hardware runs, see bench/homelab
```
