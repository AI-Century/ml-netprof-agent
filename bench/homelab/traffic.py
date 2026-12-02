#!/usr/bin/env python3
"""Synthetic traffic for the homelab benchmark: a steady iperf3 stream plus bursts.

  traffic.py --server PEER --seconds 590 [--steady-mbps 100] \\
             [--bursts 10ms@0.5s,50ms@5s,200ms@30s] [--link-mbps 1000] [--udp]

The peer runs two iperf3 servers: `iperf3 -s -p 5201` (steady) and
`iperf3 -s -p 5202` (bursts). Each burst is one `iperf3 -n BYTES` run, sized
to last the burst's length at --link-mbps. iperf3 needs a few tens of
milliseconds to set up each run, so a burst starts a little after its slot and
a 10 ms burst is only roughly 10 ms long; the log below records when each one
actually ran. A burst that is due while the previous one is still running is
skipped and counted.

stdout gets one JSON line per burst, then a last line
{"netprof_traffic": {"proto", "bytes", "packets", "bursts", "skipped"}} with
the payload iperf3 reports for everything this run sent. run.py reads that
line for the counter-accuracy check. With --udp, every datagram carries
--udp-len bytes of payload, so the bytes on the wire are known exactly.
"""
import argparse
import json
import subprocess
import sys
import time


def parse_bursts(s):
    out = []
    for p in s.split(","):
        p = p.strip()
        if not p:
            continue
        length, every = p.split("@")
        out.append((secs(length), secs(every)))
    return out


def secs(x):
    x = x.strip()
    for suf, mul in (("ms", 1e-3), ("us", 1e-6), ("s", 1.0)):
        if x.endswith(suf):
            return float(x[: -len(suf)]) * mul
    return float(x)


def iperf(a, port, extra):
    cmd = [a.iperf3, "-c", a.server, "-p", str(port), "-J"] + extra
    if a.udp:
        cmd += ["-u", "-l", str(a.udp_len)]
    return cmd


def totals(out):
    try:
        e = json.loads(out).get("end", {})
    except ValueError:
        return 0, 0
    if "sum" in e and "packets" in e["sum"]:
        return e["sum"]["bytes"], e["sum"]["packets"]
    return e.get("sum_sent", {}).get("bytes", 0), None


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--server", required=True, help="host running the two iperf3 servers")
    ap.add_argument("--seconds", type=float, required=True)
    ap.add_argument("--steady-port", type=int, default=5201)
    ap.add_argument("--burst-port", type=int, default=5202)
    ap.add_argument("--steady-mbps", type=float, default=100, help="0 = no steady stream")
    ap.add_argument("--bursts", default="10ms@0.5s,50ms@5s,200ms@30s", help="LENGTH@EVERY,...; empty = none")
    ap.add_argument("--link-mbps", type=float, default=1000, help="sizes each burst: bytes = link × length")
    ap.add_argument("--udp", action="store_true", help="UDP with fixed-size datagrams (for the 1 %% accuracy check)")
    ap.add_argument("--udp-len", type=int, default=1400)
    ap.add_argument("--iperf3", default="iperf3")
    a = ap.parse_args(argv)

    t0 = time.monotonic()
    steady = None
    if a.steady_mbps > 0:
        steady = subprocess.Popen(iperf(a, a.steady_port, ["-t", str(int(a.seconds)), "-b", f"{a.steady_mbps:g}M"]),
                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)

    pats = parse_bursts(a.bursts)
    due = [(every, length, every) for length, every in pats]  # (next due, length, every)
    total_b, total_p, n, skipped = 0, 0, 0, 0
    udp_ok = True
    cur = None
    while True:
        now = time.monotonic() - t0
        if cur is not None and cur[0].poll() is not None:
            out = cur[0].stdout.read()
            b, p = totals(out)
            total_b += b
            if p is None:
                udp_ok = False
            else:
                total_p += p
            print(json.dumps({"burst": {"length_s": cur[1], "start": cur[2], "end": time.time(), "bytes": b}}),
                  flush=True)
            cur = None
        if not due or now >= a.seconds:
            if cur is None:
                break
            time.sleep(0.005)
            continue
        due.sort()
        nxt, length, every = due[0]
        if nxt + length > a.seconds:
            due.pop(0)
            continue
        if now < nxt:
            time.sleep(min(nxt - now, 0.005))
            continue
        due[0] = (nxt + every, length, every)
        if cur is not None:
            skipped += 1
            continue
        nbytes = max(1, int(a.link_mbps * 1e6 / 8 * length))
        extra = ["-n", str(nbytes)]
        if a.udp:
            extra += ["-b", f"{a.link_mbps:g}M"]
        cur = (subprocess.Popen(iperf(a, a.burst_port, extra), stdout=subprocess.PIPE,
                                stderr=subprocess.DEVNULL, text=True), length, time.time())
        n += 1

    if steady is not None:
        out, _ = steady.communicate()
        b, p = totals(out)
        total_b += b
        if p is None:
            udp_ok = False
        else:
            total_p += p
    summary = {"proto": "udp" if a.udp and udp_ok else "tcp", "bytes": total_b,
               "packets": total_p if a.udp and udp_ok else None, "bursts": n, "skipped": skipped}
    print(json.dumps({"netprof_traffic": summary}), flush=True)
    return 0


if __name__ == "__main__":
    sys.exit(main())
