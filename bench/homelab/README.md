# Homelab collector benchmark (P4, gate G1)

This is the benchmark whose numbers go in the paper. The CI benchmark
(`bench/micro.sh`, the `bench` workflow) only catches regressions between
commits on a shared GitHub runner; its timings are not citable.

`run.py` follows the spec's benchmark protocol: every collector on the same
host, against the same traffic, at each target rate, 5 repeats of 10 minutes.
It is Python 3.8+ with the standard library only, so the folder can be copied
to any node as is.

## What runs

| Collector | Binary | How it samples |
|---|---|---|
| `upstream` | `bin/agent-upstream`, the original agent at [`bench/upstream/REF`](../upstream/REF) | It has no sampler, so its `/metrics` is scraped every 15 s, every 1 s and back to back (`max`), and each scrape is a sample |
| `go` | `bin/agent`, the AI-Century fork with the optimizations merged so far | Fixed-rate sampler, `-rate-hz`, JSONL |
| `rust` | `bin/netprof`, the Rust collector | Same flags and JSONL as `go` |
| `python` | compute-sweep's tracer (`compute_sweep/probes/tracer.py`) | `--net-hz`, its own JSONL |

A collector whose binary is missing is skipped, and `run.json` and
`summary.md` say so.

## Setup on a node

```
git clone https://github.com/AI-Century/ml-netprof-agent && cd ml-netprof-agent
bench/homelab/build.sh            # go, cargo and git; builds bin/agent, bin/netprof, bin/agent-upstream
```

The compute-sweep tracer comes from your compute-sweep checkout: pass
`--tracer path/to/compute-sweep/compute_sweep/probes/tracer.py` or set
`COMPUTE_SWEEP_TRACER`.

Traffic needs a peer running two iperf3 servers, one for the steady stream and
one for the bursts:

```
iperf3 -s -p 5201 &    # on the peer
iperf3 -s -p 5202 &
```

## Running

Check the plan and how long it takes first:

```
bench/homelab/run.py plan --tracer ~/compute-sweep/compute_sweep/probes/tracer.py --iface enp3s0
```

The default plan is 3 rates × 3 sampling collectors + 3 scrape intervals for
the original agent = 12 cases, × 5 repeats × 10 min, about 10 h. The P4
window is about 4 h, so either split it across windows or cut it down, for
example `--repeats 2` (about 4 h) or `--duration 300` (about 5 h). The
case order is shuffled within each repeat (`--seed`), so a run cut short still
covers every collector.

A full run with traffic and the accuracy check:

```
bench/homelab/run.py run \
  --host-label rtx2060 \
  --tracer ~/compute-sweep/compute_sweep/probes/tracer.py \
  --iface enp3s0 --accuracy-iface enp3s0 \
  --traffic-cmd "bench/homelab/traffic.py --server PEER --seconds {seconds} --link-mbps 1000 --udp"
```

- `--iface` limits every collector to the interface under test. Give the full
  name: go, rust and the original agent treat it as a prefix, the tracer as a
  name. Without it, go and rust sample every non-loopback interface and the
  tracer only the physical ones, so they would not do the same work.
- `--rates` (default `10,100,1000`) sets the target rates for go, rust and
  python. Add higher rates, such as `2000,5000,10000`, to find where each one
  stops keeping up.
- `--upstream-scrapes` (default `15,1,max`) sets the original agent's scrape
  intervals in seconds.
- The traffic command starts `--warmup` seconds after the collector and ends
  `--cooldown` seconds before it stops (3 s each), so there are samples on
  both sides of it.
- `--host-label` is what gets recorded; the hostname never is.

Hosts in the spec: RTX 2060 (NVML), Arc A750 (Intel sysfs), Jetson Orin
(arm64) and a CPU-only arm64 control node. Run the same command on each with
its own `--host-label`.

The spec's traffic is iperf3 bursts of 10, 50 and 200 ms every 0.5, 5 and
30 s plus a steady stream (the `traffic.py` defaults), and the pat-diloco and
pat-streaming workloads. For those, pass compute-sweep's workload as the
traffic command, for example
`--traffic-cmd "torchrun --nproc-per-node 1 wl_pattern.py --pattern diloco --seconds {seconds}"`.
The accuracy check needs traffic.py's or iperf3's byte count, so it is left
out for workload runs.

### In Kubernetes

Run it as a Job pinned to the node with `hostNetwork: true`, so the
collectors read the node's `/proc/net/dev` and `/sys/class/net`, and give it
the repo (or an image built from it) and the tracer. Mount `results/` from a
volume to keep the output. Nothing needs root or extra capabilities.

## What it measures

Per case, in `collector-bench/<collector>-<rate>-r<repeat>.json`, and as
medians over the repeats in `summary.md`:

| Metric | How | Spec bar |
|---|---|---|
| Achieved rate, missed deadlines | Sample instants from the JSONL (`mono_ns`, or `t` for the tracer). Missed = the samples the run's length at the target rate calls for minus the samples recorded, the same count for every collector. For go and rust it matches their own `missed_deadlines`, which is kept as `self_reported` | Under 0.1 % missed |
| Jitter p50 / p99 | \|interval − period\| over all intervals | p99 under 10 % of the interval |
| Highest sustained rate | The highest rate where every repeat met both bars above | Rust ≥ 1 kHz |
| CPU % and RSS | `/proc/<pid>/stat` and `status` once a second | Rust under 2 % CPU at 1 kHz |
| Allocations/s | `go_memstats_mallocs_total` at the start and end (go and the original agent; Rust has no such counter) | Reported |
| Counter accuracy | Counter delta across the traffic window on `--accuracy-iface` against iperf3's payload plus 42 bytes per UDP datagram (Ethernet, IPv4 and UDP headers) | Within 1 % |
| Binary size, time to first sample | File size; first sample's wall time minus the launch time | Reported |

For the original agent, the scraper's own CPU and RSS are kept separately
under `scraper` in each case's JSON and in `run.json`.

The accuracy check is only meaningful with `--udp` traffic on an interface
that carries nothing else: with TCP the counter also counts headers and ACKs,
so the case JSON gives only the raw ratio. Use a dedicated link or VLAN for
the traffic if you want the 1 % bar checked.

## Step-time cost

`steptime.py` measures the spec's step-time bar (a collector costs under
0.5 % of the workload's step time). It runs the workload with no collector and
with each collector at `--rate`, in a shuffled order per repeat, and compares
median step times:

```
bench/homelab/steptime.py --rate 100 --repeats 5 \
  --workload-cmd "python3 path/to/train_step_timer.py --steps 300"
```

The workload prints one step time in seconds per line. Without
`--workload-cmd` it uses a synthetic hashing step, which only checks the
harness; the citable number needs the real training step.

## Not measured yet

- **Burst fidelity** (a burst seen within one interval). traffic.py logs when
  each burst ran, so it can be added to the analysis later.
- GPU sources. The fork's and the Rust collector's NVML paths are not part of
  this benchmark; the tracer runs with `--monitor none`.

## Output

```
results/<run-id>/
  run.json                    everything: host, binaries, plan, skipped collectors, every case
  summary.md                  the table, the highest sustained rates and the G1 checks
  collector-bench/*.json      one record per case (compute-sweep's per-case layout)
  raw/<collector>/<rate>/r<k>/
    samples.jsonl.gz          what the collector wrote
    proc.jsonl                CPU ticks and RSS once a second
    traffic.out, stderr.log, config.yaml, case.json
```

`results/` is in `.gitignore`. `run.py analyze results/<run-id>` recomputes
every case and the summary from `raw/`, so the analysis can change without
rerunning anything.
