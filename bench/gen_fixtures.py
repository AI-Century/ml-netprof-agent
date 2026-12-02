#!/usr/bin/env python3
"""Writes bench/fixtures/large (1000 veth interfaces plus eth0 and lo, about
150 KB, like a busy container host) and bench/fixtures/ib (a fake
/sys/class/infiniband with 2 HCAs x 2 ports). bench/fixtures/small is a
copy of internal/sampler/testdata/proc_t0. Deterministic; rerun after edits."""
import os

HERE = os.path.dirname(os.path.abspath(__file__))
HDR = ("Inter-|   Receive                                                |  Transmit\n"
       " face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n")


def row(name, i):
    rb, rp, tb, tp = 1_000_000 * i + 17, 900 * i + 3, 2_000_000 * i + 5, 1100 * i + 7
    return f"{name:>15}: {rb:>12} {rp:>9}    0    0    0     0          0         0 {tb:>12} {tp:>9}    0    0    0     0       0          0\n"


def main():
    lines = [HDR, row("lo", 1), row("eth0", 2)]
    lines += [row(f"veth{i:04x}a{i % 7}", i + 3) for i in range(1000)]
    with open(os.path.join(HERE, "fixtures/large/proc/net/dev"), "w") as f:
        f.write("".join(lines))
    for hca in ("mlx5_0", "mlx5_1"):
        for port in ("1", "2"):
            d = os.path.join(HERE, "fixtures/ib", hca, "ports", port, "counters")
            os.makedirs(d, exist_ok=True)
            for i, name in enumerate(["port_rcv_data", "port_xmit_data", "port_rcv_packets", "port_xmit_packets",
                                      "port_rcv_errors", "port_xmit_discards", "symbol_error", "link_downed"]):
                with open(os.path.join(d, name), "w") as f:
                    f.write(f"{(i + 1) * 123456789}\n")


if __name__ == "__main__":
    main()
