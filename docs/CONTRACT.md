# Collector contract

Added in the AI-Century fork. This is the behaviour the Go agent and the Rust
collector must share, written down so that both can be tested against it and
against each other. [TESTING.md](TESTING.md) lists the tests that check each
rule; the IDs in brackets point to them.

Where the original agent's behaviour was undefined or wrong, the rule below
says what we do instead and why.

## 1. Reading /proc/net/dev

The NIC path reads `<proc-root>/net/dev` (default `/proc/net/dev`). Every
reader, Go or Rust, baseline or optimized, applies these rules.

1. The first two lines are the header and are skipped, whatever they contain.
   Blank (whitespace-only) lines are skipped and not counted. [P01]
2. A line is only parsed if it ends in `\n`. An unterminated last line is a
   truncated read and is rejected, because a cut-off number still parses as a
   valid, smaller number. [P07]
3. The interface name is everything before the **last** `:` on the line, with
   whitespace trimmed. A line with no `:` is rejected. [P03]
4. The name must be 1 to 15 bytes (the kernel's IFNAMSIZ is 16 including the
   NUL). Longer or empty names are rejected. [P04]
5. After the `:`, fields are split on runs of whitespace, where whitespace
   means exactly the bytes space, `\t`, `\r`, `\v` and `\f`. There must be at
   least 16 fields; fields after the 16th are ignored so a kernel that adds
   columns still parses. [P05, P06]
6. Each of the first 16 fields must be a plain decimal `u64`: digits only, no
   sign, no `_`, no hex, leading zeros allowed, at most 18446744073709551615.
   Anything else rejects the line. [P08, P09]
7. We keep receive bytes and packets (fields 1 and 2) and transmit bytes and
   packets (fields 9 and 10).
8. `lo` and `lo0` are dropped. If `include_interfaces` is not empty, only names
   starting with one of its prefixes are kept. [P10, P11]
9. If a name appears twice in one read, the first line wins and the second is
   rejected. [P12]
10. A rejected line drops only that interface from this sample. It is counted in
    `malformed_lines` (JSONL end line, `ml_net_malformed_lines_total`), which
    counts every read including the one at startup. The other interfaces in the
    same read are kept. [P13]
11. If the file cannot be opened or read at all, the whole read fails: no
    sample is stored and `read_errors` goes up by one. [P14]
12. Interfaces keep the order the file lists them in. [P15]
13. A reader may keep the file open between reads and re-read it from offset
    0 each time, with a buffer that grows until the whole file fits (O2). It
    reopens the file after a failed read and whenever its roots change. On
    procfs the file cannot be deleted or replaced, so a kept-open descriptor
    always reads the current table; a regular file deleted or replaced by
    rename behind it would keep being read until the next failed read or
    root change. [P16–P20]

The original agent used gopsutil, which indexes `fields[12]` without checking
the length and so **panics** on a line with fewer than 13 fields, and fails
the whole read on any bad field. Rules 2, 5, 6 and 10 replace that.

## 2. Interface metadata from /sys

Read under `<sys-root>` (default `/sys`).

- **Transport** of interface `X`: `infiniband` if
  `<sys-root>/class/net/X/device/infiniband` exists (following symlinks; any
  error counts as absent); otherwise by name prefix: `ib` → `infiniband`,
  `efa` → `efa`, `eth` or `en` → `ethernet`, anything else → `unknown`.
  [S01–S05]
- **Link speed** of `X`: `<sys-root>/class/net/X/speed`, with whitespace and
  newlines trimmed from both ends, parsed as a signed decimal integer in Mbit/s
  (an optional `+` or `-`, then digits, at most 2⁶³−1). Only values > 0 are recorded.
  `-1` (link down), an empty file, garbage, a read error (some drivers return
  `EINVAL`) or a missing file all mean "unknown" and the interface is left out
  of `link_mbps`. [S06–S10]

Both are read for the interfaces present at start and written to the JSONL
start line. Transport is also a label on `/metrics`.

Transport is read when an interface first appears in a successful read, and
again when it appears after missing from the previous successful read (the
name may then belong to another device). While the interface stays present
the value is kept, since a netdev's device does not change while it exists;
a failed read in between does not count as the interface going away (O3).
[S11]

## 3. Sampling and time

- One sampler per process reads at `rate_hz` on absolute deadlines
  `start + k × period`, where `period = floor(1e9 / rate_hz)` ns. The deadline
  is computed from `k`, never by adding periods, so it does not drift. [T01, T08]
- A sample's timestamp is the monotonic time when its read started (`mono_ns`,
  CLOCK_MONOTONIC on Linux).
- If the sampler wakes `late` ns after its deadline and `late ≥ period`, the
  `floor(late / period)` slots it slept through are added to
  `missed_deadlines` and it skips ahead to the slot that contains now. It never
  reads twice in a row to catch up. [T02–T04]
- If two consecutive stored samples are more than `degraded_gap` apart
  (default 150 ms), `degraded_gaps` goes up by one. Exactly equal is not
  degraded. [T05]
- A failed read stores nothing and does not move the schedule. [T06]
- Wall time is read once, at the same moment as the monotonic origin. A
  sample's wall time is `wall_origin + (mono_ns − mono_origin)`, so a clock
  step (NTP, manual `date`) after start does not move later timestamps. [T07]
- `rate_hz` must be in (0, 10000], `buffer_seconds` must be > 0, and the ring
  (`rate_hz × buffer_seconds`) may hold at most 10 000 000 samples; anything
  else, NaN included, is a startup error. [K01–K03]

## 4. Ring buffer

- Capacity is `round(rate_hz × buffer_seconds)`, at least 2, allocated at start
  together with room for (interfaces at start + 4) interfaces per sample.
- Samples are numbered from 1 with no gaps. When full, the oldest is
  overwritten. A reader that asks for samples after one that was overwritten
  is told how many it lost. [R01–R03]
- Pushing a sample does not allocate while the interface count fits. [R04]

## 5. JSONL output

The file uses the row format of compute-sweep's tracer (version 1), so
`compute-sweep fingerprint` and `dataset` read it unchanged. One JSON object
per line, keys in exactly this order, no spaces:

```
{"t":1764700000.010000000,"src":"meta","event":"start","tracer_version":1,"collector":"go","collector_version":"0.1.0","sources":["net"],"missing":{},"ifaces":["eth0"],"link_mbps":{"eth0":1000},"transport":{"eth0":"ethernet"},"net_hz":100,"clock":"monotonic","mono_origin_ns":1000000000}
{"t":1764700000.010000000,"mono_ns":1010000000,"src":"net","dev":"eth0","rx_bytes":16977348,"tx_bytes":313947,"rx_packets":1668,"tx_packets":1260}
{"t":1764700000.010000000,"mono_ns":1010000000,"src":"meta","event":"glitch","dev":"eth0","dir":"rx","delta":4294967296,"elapsed_ns":10000000,"link_mbps":1000}
{"t":1764700000.050000000,"src":"meta","event":"lost","samples":3}
{"t":1764700000.090000000,"src":"meta","event":"end","samples":9,"missed_deadlines":0,"read_errors":0,"malformed_lines":0,"degraded_gaps":0,"lost_samples":3}
```

- `t` is wall-clock seconds, printed from integer nanoseconds as
  `<seconds>.<9 digits>`. No float formatting is involved, so Go and Rust
  print the same bytes. [J06]
- Counters are the raw cumulative values the kernel reported, printed as
  exact integers up to 2⁶⁴−1. Wraparounds, resets and driver glitches are
  passed through untouched; `compute-sweep fingerprint` already drops resets
  and corrects 2³² glitches using `link_mbps` from the start line. [C01–C06, J04]
- Glitch lines (O9). A byte counter that grows by `delta` in `elapsed_ns` with
  `delta × 4000 > link_mbps × elapsed_ns` (more than twice line rate), in
  exact integer arithmetic, gets a `glitch` line; the row keeps the raw
  value. `elapsed_ns` runs from the sample at which that counter last
  changed, so a driver that publishes counters in batches is judged over the
  whole batch. A counter that drops (reset or wrap) is never a glitch. The
  link speed is read when the interface is found (at start, or when it comes
  back after missing from a read), and the check starts over then; with no
  valid speed there is no check. The line's `mono_ns` and `t` are the
  sample's; it comes right after that sample's `net` rows, or, if that
  sample was lost, before the rows of the next sample written. At most 4096
  glitch lines wait for the writer; past that they are only counted. [C07,
  C11–C16]
- `net_hz` is printed as the shortest decimal that round-trips, with no
  exponent (`100`, `0.5`, `333.3`).
- Interface names are printed byte by byte: printable ASCII except `"` and `\`
  as is, `"` and `\` with a backslash, every other byte as `\u00XX`. [J05]
- The start line is first and the end line is last. No `net` row is written
  before the first stored sample, and a failed read writes nothing. [J02, J03]
- `collector` and `collector_version` are the only fields allowed to differ
  between implementations.
- If the writer falls behind and samples are overwritten before it reads
  them, it writes a `lost` line (with the `t` of the next sample it does have)
  instead of skipping silently, and the total goes in `lost_samples`. [J08]

## 6. /metrics

- Existing names and labels stay as they are:
  `ml_net_interface_bytes_total` and `ml_net_interface_packets_total` with
  labels `interface`, `transport`, `direction` (`rx`/`tx`), and the
  `ml_sampler_*` series from O1. [M01, M02]
- New series may be added (for example `ml_net_malformed_lines_total`);
  existing ones are not renamed.
- NIC series are served from the newest sample in the ring. Before the first
  sample there are none. [M03]
- The `interface` label is the name with every byte that is not part of a
  valid UTF-8 sequence replaced by U+FFFD, one replacement per byte. Linux
  allows such names, and the original agent panicked on them on every
  scrape. [M05]
- `ml_net_counter_glitches_total{interface,direction}` counts the glitches of
  §5 per interface and direction, with or without JSONL. Only a pair with at
  least one glitch has a series. [C07, C16]
- Go and Rust must expose the same `ml_*` series with the same labels and
  values; formatting may differ. [M04]
- A collector may build a series' label pairs once and reuse them while the
  series exists, as long as each scrape's output is the same as building them
  fresh. [M06–M08, I11]
- InfiniBand (Go, build tag `infiniband`): ports are
  `<sysfs>/<hca>/ports/<port>` where `<hca>` may be a symlink, as it is on
  real hosts. Each port reports the 9 counter files it has (`port_rcv_data`,
  `port_xmit_data` ×4 as `ml_ib_port_data_bytes_total`; `port_*_packets`; and
  5 error counters with `_` replaced by `.` in the `type` label). A missing,
  unreadable, empty, non-decimal or over-`u64` file is skipped. The ×4 is done
  in float64 so it never wraps. The collector may keep counter files open and
  re-read them from offset 0; a port is dropped on its first failed read, and
  ports are looked for again on the scrape after a failure and at least every
  30 s, so an added port appears within 30 s. [I01–I07, I09, I10]
- NVLink and PCIe via DCGM (Go, build tag `nvlink`): each scrape asks DCGM
  for the latest value of each watched field on each GPU, in one call, and
  emits `ml_nvlink_bandwidth_kbps` and the PCIe series from it. A value with
  an error status or one of DCGM's blank sentinels (blank, not found, not
  supported, not permitted) is skipped. DCGM refreshes the fields every
  `nvlink.watch_interval_ms` (default 1000, at least 100; the original left
  DCGM's 30 s default), so a value is at most that old. Links L0–L17 are
  watched; a link DCGM's link status says the GPU doesn't have is never
  reported, and a GPU the status doesn't list reports every link with a real
  value. The Rust collector has no DCGM path and ignores the `nvlink` keys.
  [D01–D13]

## 7. Replay mode (for tests)

Both binaries accept `-replay DIR -jsonl OUT [-metrics-out OUT]`. `DIR` holds a
`scenario.json` and a `steps/` directory; each step is a root with
`proc/net/dev` and optionally `sys/class/net/...`. The binary runs its real
sampler, parser and writer, but on a fake clock (deadlines are met exactly
unless `scenario.json` says a wakeup was late) and a fixed wall origin, so the
output is the same on every run and every machine. See
[`conformance/README.md`](../conformance/README.md).
