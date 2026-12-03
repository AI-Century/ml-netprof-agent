# Conformance suite

Added in the AI-Century fork. One set of recorded and synthetic `/proc` and
`/sys` trees that the Go agent and the Rust collector must both turn into
exactly the same JSONL and `/metrics`. The rules come from
[docs/CONTRACT.md](../docs/CONTRACT.md); the test IDs come from
[docs/TESTING.md](../docs/TESTING.md).

```
python3 conformance/gen.py                    # rebuild scenarios/ after editing gen.py
python3 conformance/gen.py --check            # CI: scenarios/ matches gen.py and ref.py
go build -o bin/agent ./cmd/agent
python3 conformance/run.py --bin go=bin/agent [--bin rust=rust/target/release/netprof] [-k t0]
```

## Files

- `gen.py` defines every scenario (what each step's `/proc/net/dev` and
  `/sys/class/net` contain, and the timing) and writes `scenarios/`.
- `ref.py` is an independent Python model of the contract. It computes each
  scenario's `expected.jsonl` and `expected_metrics.json`, so a golden file is
  not just whatever one implementation printed.
- `run.py` runs each binary in replay mode over each scenario and compares.
- `config/` holds the config validation cases (`cases.json`).
- `recorded/` holds real `/proc/net/dev` captures used by the `p01_recorded_*`
  scenarios. Add homelab and H100 captures here (interface names and counters
  only; no host names or addresses).
- `scenarios/INDEX.md` lists every scenario and the tests it covers.

## Scenario format

```
scenarios/<name>/
  scenario.json          rate_hz, buffer_seconds, include, degraded_gap_ns,
                         late_ns {"<sleep index>": ns}, mono_start_ns,
                         wall_origin_ns, probe_step, steps [...]
  steps/s0/proc/net/dev  one tree per distinct step (a missing net/dev is a
  steps/s0/sys/class/net/<iface>/{speed,device/infiniband}   failed read)
  expected.jsonl
  expected_metrics.json  ml_* series after the last sample
```

Replay runs the binary's real sampler, parser and writer. The first read
(`probe_step`, default the first step) sizes the ring and lists the
interfaces present at start, as at startup on a host. Then step `i` is read at
deadline `i`, on a fake clock that meets every deadline exactly unless
`late_ns` says sleep `i` woke late. The wall origin is fixed, so the output is
the same on every machine.

## Adding a case

1. Add a `scenario(...)` call in `gen.py` with the test IDs it covers.
2. `python3 conformance/gen.py`, then read the new `expected.jsonl`: it is
   what the contract says should happen, so check it by hand.
3. Run `run.py`. If a binary disagrees, either it has a bug or the contract
   (and `ref.py`) needs changing; decide which before touching code.
