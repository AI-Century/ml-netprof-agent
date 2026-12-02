#!/usr/bin/env python3
"""Build the conformance scenarios in conformance/scenarios/.

Added in the AI-Century fork. Each scenario is a list of /proc and /sys trees
(steps), a scenario.json and the expected output, which ref.py (an
independent Python model of docs/CONTRACT.md) computes. Run this after editing
a scenario; commit the generated files so the Go tests and CI need no Python
to read them.

    python3 conformance/gen.py            # rewrite every scenario
    python3 conformance/gen.py --check    # fail if the files on disk are stale
"""
import argparse
import hashlib
import json
import os
import shutil
import sys
import tempfile

import ref

HERE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(HERE, "scenarios")
TESTDATA = os.path.join(HERE, "..", "internal", "sampler", "testdata")
RECORDED = os.path.join(HERE, "recorded")

HDR = (b"Inter-|   Receive                                                |  Transmit\n"
       b" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n")
MS = 1_000_000


def row(name, rxb=0, rxp=0, txb=0, txp=0):
    """One line in the kernel's own format (net/core/net-procfs.c)."""
    if isinstance(name, str):
        name = name.encode()
    return (b"%6s:%8d %7d %4d %4d %4d %5d %10d %9d %8d %7d %4d %4d %4d %5d %7d %10d\n"
            % (name, rxb, rxp, 0, 0, 0, 0, 0, 0, txb, txp, 0, 0, 0, 0, 0, 0))


def dev(*rows, header=HDR):
    return header + b"".join(rows)


def step(proc, sys_=None):
    """proc: bytes of net/dev, or None for a missing file. sys_: {name:
    {"speed": bytes or None, "ib": True | "dangling" | False}}."""
    sysinfo = {}
    for k, v in (sys_ or {}).items():
        sysinfo[k.encode() if isinstance(k, str) else k] = v
    return {"proc": proc, "sys": sysinfo}


SCENARIOS = []


def scenario(name, ids, description, steps, **params):
    SCENARIOS.append((name, ids, description, steps, params))


def eth(rxb, txb=0, name="eth0"):
    return row(name, rxb, rxb // 1000, txb, txb // 1000)


# ---------------------------------------------------------------- recorded

def _read(path):
    with open(path, "rb") as f:
        return f.read()


scenario("p01_recorded_testdata", ["P01"],
         "The three hand-checked snapshots from internal/sampler/testdata (real Linux 6.x layout).",
         [step(_read(os.path.join(TESTDATA, f"proc_t{i}/net/dev"))) for i in (0, 1, 2)],
         rate_hz=200, include=["eth", "ib"])

scenario("p01_recorded_sandbox", ["P01", "S07", "S08"],
         "Four /proc/net/dev snapshots recorded on a Linux 6.x cloud VM while it fetched from GitHub; "
         "eth0's speed file reads -1 there and the ifb devices' speed fails with EINVAL (left out here).",
         [step(_read(os.path.join(RECORDED, f"sandbox/dev{i}")), {"eth0": {"speed": b"-1\n"}}) for i in range(4)],
         rate_hz=100)

# ------------------------------------------------------------------- parse

scenario("p02_spacing_variants", ["P02"],
         "Old-kernel spacing, a counter wide enough to touch the colon, and names padded with spaces.",
         [step(dev(b"  eth0:123456789012 4 0 0 0 0 0 0 5 6 0 0 0 0 0 0\n",
                   b"eth1:1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
                   b"      ib0:    7    8    0    0    0     0          0         0        9       10    0    0    0     0       0          0\n"))] * 2,
         rate_hz=100)

scenario("p03_malformed_mix", ["P03", "P04", "P12", "P13"],
         "No colon, empty name, a 16-byte name, a duplicate and a bad field, among three good lines.",
         [step(dev(eth(1000), b"garbage line with no colon\n", b"   : 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
                   row("abcdefghijklmnop", 1, 1, 1, 1), row("abcdefghijklmno", 5, 5, 5, 5),
                   eth(9999), b"  ens5: 1 2 x 0 0 0 0 0 3 4 0 0 0 0 0 0\n", row("ib0", 7, 7, 7, 7)))] * 2,
         rate_hz=100)

scenario("p05_whitespace", ["P05"],
         "Tabs, CRLF line endings, vertical tab and form feed between fields.",
         [step(HDR + b"eth0:\t1\t2 0 0 0 0 0 0\x0b3\x0c4 0 0 0 0 0 0\r\n" + b"eth1:  5 6 0 0 0 0 0 0 7 8 0 0 0 0 0 0\r\n")] * 2,
         rate_hz=100)

scenario("p06_extra_fields", ["P06"],
         "A 17th column, as a future kernel might add.",
         [step(HDR + b"eth0: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0 99\n")] * 2, rate_hz=100)

scenario("p07_truncated_last_line", ["P07"],
         "The last line is cut off mid-number with no newline, as a short read would leave it.",
         [step(dev(eth(1000)) + b"  eth1: 1234 2 0 0 0 0 0 0 3 4 0 0 0 0 0 12"),
          step(dev(eth(2000), row("eth1", 123456, 2, 3, 4)))],
         rate_hz=100)

scenario("p08_short_line", ["P08"],
         "A line with only 12 fields; gopsutil indexes fields[12] and panics on it.",
         [step(dev(b"  eth0: 1 2 0 0 0 0 0 0 3 4 0 0\n", eth(5, name="eth1")))] * 2, rate_hz=100)

scenario("p09_numbers", ["P09", "P09b", "J04"],
         "Signs, hex, underscores, exponents and 2^64 are rejected; 2^64-1 and leading zeros are kept.",
         [step(dev(*[b"  bad%d: %s 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n" % (i, v) for i, v in enumerate(
             [b"-5", b"+5", b"0x10", b"1_000", b"1e3", b"18446744073709551616"])],
                   b"  big: 18446744073709551615 0000123 0 0 0 0 0 0 18446744073709551615 1 0 0 0 0 0 0\n"))] * 2,
         rate_hz=100)

scenario("p10_include_filter", ["P10"],
         "include_interfaces [eth, ib] with docker0, a veth and ens5 present.",
         [step(dev(eth(1), row("docker0", 2), row("veth1a2b3c", 3), row("ens5", 4), row("ib0", 5), row("eth1", 6)))] * 2,
         rate_hz=100, include=["eth", "ib"])

scenario("p11_loopback", ["P11"],
         "lo and lo0 are dropped with an empty include list; lo1 and loop0 are kept.",
         [step(dev(row("lo", 9), row("lo0", 9), row("lo1", 1), row("loop0", 2), eth(3)))] * 2, rate_hz=100)

scenario("p14_missing_file_midrun", ["P14", "T06"],
         "net/dev is missing at the third step and back at the fourth.",
         [step(dev(eth(100))), step(dev(eth(200))), step(None), step(dev(eth(400))), step(dev(eth(500)))],
         rate_hz=100)

scenario("p15_thousand_ifaces", ["P15"],
         "A container host with 1000 veth interfaces (about 120 KB), in file order.",
         [step(dev(*[row(f"veth{i:05x}", i * 1000 + s, i, s, 1) for i in range(1000)])) for s in (0, 7)],
         rate_hz=100)

scenario("p17_empty_file", ["P17"],
         "Header only, then a zero-byte file, then data: empty samples are stored but write no rows.",
         [step(HDR), step(b""), step(dev(eth(5)))], rate_hz=100, probe_step="s2")

scenario("p18_name_escaping", ["P18", "P19", "J05", "M05"],
         "Names with a quote, a backslash, control bytes and invalid UTF-8; JSONL escapes them per byte and "
         "/metrics replaces invalid UTF-8 one byte at a time (the original agent panicked on these).",
         [step(dev(row(b'we"ird\\', 1, 1, 1, 1), row(b"ctl\x01\x7f", 2, 2, 2, 2), row(b"bad\xff\xfe", 3, 3, 3, 3),
                   row(b"caf\xc3\xa9", 4, 4, 4, 4), row(b"half\xe2\x82", 5, 5, 5, 5)))] * 2,
         rate_hz=100)

# ------------------------------------------------------------------- sysfs

TRANSPORT_SYS = {"eth2": {"ib": True}, "eth3": {"ib": "dangling"}}
scenario("s01_transport", ["S01", "S02", "S03", "S04"],
         "IPoIB renamed to eth2 (device/infiniband present), a dangling device/infiniband link, and name prefixes.",
         [step(dev(*[row(n, i) for i, n in enumerate(["eth2", "eth3", "ib0", "efa0", "eth0", "enp1s0", "wlan0", "bond0"])]),
               TRANSPORT_SYS)] * 2,
         rate_hz=100)

scenario("s05_rename_midrun", ["S05", "C10"],
         "eth0 is renamed ens5 between samples, keeping its counters.",
         [step(dev(eth(100), row("ib0", 1))), step(dev(eth(200), row("ib0", 2))),
          step(dev(row("ens5", 300, 0, 0, 0), row("ib0", 3))), step(dev(row("ens5", 400, 0, 0, 0), row("ib0", 4)))],
         rate_hz=100)

# O3: transport is cached while an interface stays present. eth2 loses its
# device/infiniband while present (stays infiniband), then disappears and
# comes back without it (detected again: ethernet by name). /metrics shows the
# last sample's labels, so the two scenarios stop at either point.
S11_BOTH, S11_ONE = dev(eth(1), row("eth2", 1)), dev(eth(2))
S11_STEPS = [step(S11_BOTH, {"eth2": {"ib": True}}), step(S11_BOTH, {}), step(None, {}),
             step(S11_BOTH, {})]
scenario("s11a_transport_cached", ["S11"],
         "eth2's device/infiniband goes away while eth2 stays present, and a read fails: still infiniband.",
         S11_STEPS, rate_hz=100)
scenario("s11b_transport_redetected", ["S11"],
         "eth2 then disappears for one read and comes back without device/infiniband: detected again as ethernet.",
         S11_STEPS + [step(S11_ONE, {}), step(S11_BOTH, {}), step(S11_BOTH, {})], rate_hz=100)

SPEEDS = {"a": b"1000\n", "b": b"400000\n", "c": b" 100000 \n", "d": b"-1\n", "e": b"0\n", "f": b"garbage\n",
          "g": b"", "h": b"99999999999999999999\n", "i": b"+25000\n", "j": b"9223372036854775808\n", "k": None,
          "l": b"\n10000\n"}
scenario("s06_link_speed", ["S06", "S07", "S08", "S09"],
         "Speed files: valid, -1, 0, garbage, empty, overflowing, signed, missing, and with blank lines.",
         [step(dev(*[row("eth" + k, 1) for k in SPEEDS]), {"eth" + k: {"speed": v} for k, v in SPEEDS.items()})] * 2,
         rate_hz=100)

# ----------------------------------------------------------- counter values

W32 = 2**32
scenario("c01_counter_edges", ["C01", "C02", "C03", "C04", "C05", "C06", "C07", "C08"],
         "32-bit wrap, 64-bit wrap, a reset, the Jetson nvethernet 2^32 jump on a 1000 Mbit/s link, an over-speed "
         "jump and a big jump with unknown speed. Every value is written raw.",
         [step(dev(row("eth0", W32 - 96, 10, 0, 0), row("eth1", 2**64 - 16, 1, 2**53 + 1, 0),
                   row("eth2", 5_000_000, 5, 0, 0), row("eth3", 1_000_000, 1, 0, 0), row("eth4", 1000, 1, 0, 0),
                   row("eth5", 10, 1, 0, 0)),
               {"eth3": {"speed": b"1000\n"}, "eth4": {"speed": b"1000\n"}, "eth5": {"speed": b"-1\n"}}),
          step(dev(row("eth0", 100, 11, 0, 0), row("eth1", 50, 2, 2**53 + 3, 0), row("eth2", 0, 0, 0, 0),
                   row("eth3", 1_000_000 + W32 + 1200, 2, 0, 0), row("eth4", 1000 + 3 * 10**9, 2, 0, 0),
                   row("eth5", 10 + 5 * 10**12, 2, 0, 0)),
               {"eth3": {"speed": b"1000\n"}, "eth4": {"speed": b"1000\n"}, "eth5": {"speed": b"-1\n"}})],
         rate_hz=100)

# O9: glitch checks. eth0 (1000 Mbit/s) is a driver that publishes counters
# every 4th read: +4.5 MB after 40 ms is within 2x line rate (10 MB), so no
# glitch, though 4.5 MB in one 10 ms period would be. Its tx then jumps 2^32
# in one period (glitch). eth1 (100 Mbit/s) jumps at step 2, disappears at
# step 4 and comes back at step 5 with a counter 2^32 higher: back means
# detected again, so no glitch then, and a jump at step 6 is a glitch again.
# The ring holds 3 samples and is drained at the end, so glitch lines of
# overwritten samples come before the first kept sample's rows.
def _c11(i):
    b = 1000 + (i // 4) * 4_500_000
    t = 0 if i < 6 else W32
    rows = [row("eth0", b, i, t, i)]
    e1 = {0: 10, 1: 20, 2: 20 + W32, 3: 30 + W32, 5: 40 + 2 * W32, 6: 40 + 3 * W32, 7: 50 + 3 * W32}
    if i in e1:
        rows.append(row("eth1", e1[i], i, 0, 0))
    return step(dev(*rows), {"eth0": {"speed": b"1000\n"}, "eth1": {"speed": b"100\n"}})


scenario("c11_glitch_events", ["C07"],
         "O9: a driver that updates counters in batches (no glitch), 2^32 jumps on rx and tx (glitches), an "
         "interface that comes back (check starts over) and glitches of samples the writer lost.",
         [_c11(i) for i in range(9)], rate_hz=100, buffer_seconds=0.03)

scenario("c09_ifaces_come_and_go", ["C09", "C10"],
         "One interface at start, then seven (past the ring's +4 headroom), then two.",
         [step(dev(eth(1))), step(dev(*[row(f"eth{i}", 10 + i) for i in range(7)])),
          step(dev(*[row(f"eth{i}", 20 + i) for i in range(7)])), step(dev(row("eth3", 30), row("eth6", 31)))],
         rate_hz=100)

# ------------------------------------------------------------------ timing

TICK = [step(dev(eth(i * 1500, i * 700))) for i in range(12)]
scenario("t01_on_time", ["T01", "J02"], "100 Hz, every wakeup on time.", TICK[:10], rate_hz=100)
scenario("t02_late_under_period", ["T02"], "One wakeup 4 ms late at 100 Hz: no miss, back on the grid next tick.",
         TICK[:6], rate_hz=100, late_ns={"2": 4 * MS})
scenario("t03_late_over_period", ["T03"], "One wakeup 25 ms late at 100 Hz: 2 missed, one read in the current slot.",
         TICK[:6], rate_hz=100, late_ns={"2": 25 * MS})
scenario("t04_long_stall", ["T04"], "A 2 s stall at 100 Hz: 200 missed deadlines and one degraded gap.",
         TICK[:6], rate_hz=100, late_ns={"3": 2000 * MS})
scenario("t05_degraded_threshold", ["T05"],
         "Gaps of exactly 150 ms (not degraded) and 150 ms + 1 ns (degraded).",
         TICK[:6], rate_hz=100, degraded_gap_ns=150 * MS, late_ns={"1": 140 * MS, "3": 140 * MS + 1})
scenario("t08_rate_3hz_long", ["T08"], "3 Hz for 1000 samples: deadline k is exactly start + k x 333333333 ns.",
         [TICK[0]] * 1000, rate_hz=3, buffer_seconds=400)
scenario("t08_rate_7hz", ["T08"], "7 Hz (period 142857142 ns) for 50 samples.", TICK[:10] * 5, rate_hz=7)
scenario("t08_rate_fractional", ["T08"], "0.5 Hz and a rate that is not a whole number of ns.",
         TICK[:4], rate_hz=0.5)
scenario("t08_rate_odd", ["T08"], "333.3 Hz.", TICK[:8], rate_hz=333.3)

scenario("r06_writer_lost_samples", ["R06", "J08"],
         "A ring of 3 samples drained only at the end: 7 samples are lost and reported.",
         TICK[:10], rate_hz=100, buffer_seconds=0.03)

scenario("j03_first_read_fails", ["J03"],
         "The first sampling read fails; no net row is written until the next one succeeds.",
         [step(None), step(dev(eth(10))), step(dev(eth(20)))], rate_hz=100, probe_step="s1")


# ------------------------------------------------------------------ writer

def write_tree(root, st):
    proc = os.path.join(root, "proc", "net")
    os.makedirs(proc, exist_ok=True)
    if st["proc"] is not None:
        with open(os.path.join(proc, "dev"), "wb") as f:
            f.write(st["proc"])
    for name, info in st["sys"].items():
        d = os.path.join(os.fsencode(root), b"sys", b"class", b"net", name)
        os.makedirs(d, exist_ok=True)
        if info.get("speed") is not None:
            with open(os.path.join(d, b"speed"), "wb") as f:
                f.write(info["speed"])
        if info.get("ib") is True:
            os.makedirs(os.path.join(d, b"device", b"infiniband"), exist_ok=True)
        elif info.get("ib") == "dangling":
            os.makedirs(os.path.join(d, b"device"), exist_ok=True)
            os.symlink(b"../../../../nowhere", os.path.join(d, b"device", b"infiniband"))


def build(dest):
    index = []
    for name, ids, desc, steps, params in SCENARIOS:
        sdir = os.path.join(dest, name)
        os.makedirs(os.path.join(sdir, "steps"))
        # One directory per distinct step content, named s0, s1, ... in first-use order.
        names, by_hash, stepmap = [], {}, {}
        for st in steps:
            h = hashlib.sha256(repr(sorted((k, sorted(v.items(), key=str)) for k, v in st["sys"].items())).encode()
                               + b"|" + (st["proc"] if st["proc"] is not None else b"<none>")).hexdigest()
            if h not in by_hash:
                by_hash[h] = f"s{len(by_hash)}"
                stepmap[by_hash[h]] = st
                write_tree(os.path.join(sdir, "steps", by_hash[h]), st)
            names.append(by_hash[h])
        sc = {"description": desc, "tests": ids, **params, "steps": names}
        with open(os.path.join(sdir, "scenario.json"), "w") as f:
            json.dump(sc, f, indent=1)
            f.write("\n")
        jsonl, metrics = ref.run(sc, stepmap)
        with open(os.path.join(sdir, "expected.jsonl"), "w") as f:
            f.write(jsonl)
        with open(os.path.join(sdir, "expected_metrics.json"), "w") as f:
            json.dump(metrics, f, indent=1, sort_keys=True, ensure_ascii=True)
            f.write("\n")
        index.append((name, ids, desc))
    keep_empty_dirs(dest)
    with open(os.path.join(dest, "INDEX.md"), "w") as f:
        f.write("# Conformance scenarios\n\nGenerated by `conformance/gen.py`; do not edit by hand.\n\n"
                "| Scenario | Tests | What it checks |\n|---|---|---|\n")
        for name, ids, desc in index:
            f.write(f"| `{name}` | {', '.join(ids)} | {desc} |\n")


def keep_empty_dirs(root):
    """Git does not store empty directories, and some fixtures rely on one
    existing (an IPoIB interface's device/infiniband). A .keep file in every
    empty directory makes the checked-in tree match the generated one."""
    for dirpath, dirnames, filenames in os.walk(root):
        if not dirnames and not filenames:
            open(os.path.join(dirpath, ".keep"), "w").close()


def tree_digest(root):
    h = hashlib.sha256()
    for dirpath, dirnames, filenames in sorted(os.walk(root)):
        dirnames.sort()
        rel = os.path.relpath(dirpath, root)
        h.update(b"dir:" + rel.encode("utf-8", "surrogateescape") + b"\0")
        for fn in sorted(filenames + [d for d in dirnames if os.path.islink(os.path.join(dirpath, d))]):
            p = os.path.join(dirpath, fn)
            h.update(os.path.join(rel, fn).encode("utf-8", "surrogateescape"))
            h.update(os.readlink(p).encode() if os.path.islink(p) else open(p, "rb").read())
    return h.hexdigest()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--check", action="store_true", help="fail if scenarios/ differs from what gen.py would write")
    a = ap.parse_args()
    with tempfile.TemporaryDirectory() as tmp:
        dest = os.path.join(tmp, "scenarios")
        os.makedirs(dest)
        build(dest)
        if a.check:
            if not os.path.isdir(OUT) or tree_digest(dest) != tree_digest(OUT):
                print("conformance/scenarios is stale: run python3 conformance/gen.py", file=sys.stderr)
                sys.exit(1)
            print(f"{len(SCENARIOS)} scenarios up to date")
            return
        if os.path.isdir(OUT):
            shutil.rmtree(OUT)
        shutil.copytree(dest, OUT, symlinks=True)
    print(f"wrote {len(SCENARIOS)} scenarios to {OUT}")


if __name__ == "__main__":
    main()
