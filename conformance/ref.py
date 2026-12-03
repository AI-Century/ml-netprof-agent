"""Reference model of docs/CONTRACT.md, in plain Python.

Added in the AI-Century fork. gen.py uses it to write each scenario's
expected.jsonl and expected_metrics.json, so the golden files come from a
third, independent implementation of the contract rather than from the Go
agent or the Rust collector. If Go and Rust agree with each other but not with
this model, one of the three has a bug and the contract decides which.
"""

WS = b" \t\r\v\f"
U64_MAX = 2**64 - 1
MAX_IFACE_NAME = 15


def parse_u64(b):
    if not b or any(c < 0x30 or c > 0x39 for c in b):
        return None
    v = int(b)
    return v if v <= U64_MAX else None


def parse_line(line):
    colon = line.rfind(b":")
    if colon < 0:
        return None
    name = line[:colon].strip(WS)
    if not 1 <= len(name) <= MAX_IFACE_NAME:
        return None
    fields = [f for f in _split_ws(line[colon + 1:])]
    if len(fields) < 16:
        return None
    vals = []
    for f in fields[:16]:
        v = parse_u64(f)
        if v is None:
            return None
        vals.append(v)
    return name, vals[0], vals[1], vals[8], vals[9]


def _split_ws(b):
    out, cur = [], bytearray()
    for c in b:
        if c in WS:
            if cur:
                out.append(bytes(cur))
                cur = bytearray()
        else:
            cur.append(c)
    if cur:
        out.append(bytes(cur))
    return out


def parse_proc_net_dev(data, include):
    """-> (list of (name, rx_bytes, rx_packets, tx_bytes, tx_packets), malformed)"""
    out, names, malformed = [], set(), 0
    lines = data.split(b"\n")
    terminated = data.endswith(b"\n") or data == b""
    for i, line in enumerate(lines):
        last = i == len(lines) - 1
        if last:
            if not terminated and i >= 2 and line.strip(WS):
                malformed += 1
            break
        if i < 2 or not line.strip(WS):
            continue
        p = parse_line(line)
        if p is None:
            malformed += 1
            continue
        name = p[0]
        if name in (b"lo", b"lo0"):
            continue
        if include and not any(name.startswith(x.encode()) for x in include):
            continue
        if name in names:
            malformed += 1
            continue
        names.add(name)
        out.append(p)
    return out, malformed


def transport(name, sysinfo):
    if sysinfo.get(name, {}).get("ib") is True:
        return "infiniband"
    for prefix, t in ((b"ib", "infiniband"), (b"efa", "efa"), (b"eth", "ethernet"), (b"en", "ethernet")):
        if name.startswith(prefix):
            return t
    return "unknown"


def link_speed(raw):
    if raw is None:
        return None
    b = raw.strip(WS + b"\n")
    neg = False
    if b[:1] in (b"-", b"+"):
        neg = b[:1] == b"-"
        b = b[1:]
    v = parse_u64(b)
    if v is None or neg or v == 0 or v > 2**63 - 1:
        return None
    return v


# ---- JSONL formatting (CONTRACT §5) ----

def fmt_t(ns):
    sign = "-" if ns < 0 else ""
    ns = abs(ns)
    return f"{sign}{ns // 10**9}.{ns % 10**9:09d}"


def fmt_str(b):
    out = ['"']
    for c in b:
        if c in (0x22, 0x5C):
            out.append("\\" + chr(c))
        elif 0x20 <= c < 0x7F:
            out.append(chr(c))
        else:
            out.append("\\" + "u00" + f"{c:02x}")
    out.append('"')
    return "".join(out)


def fmt_hz(x):
    # Shortest round-trip decimal without an exponent (Go 'f' -1, Rust Display).
    r = repr(float(x))
    if "e" in r or "E" in r:
        from decimal import Decimal
        r = format(Decimal(r), "f")
    if r.endswith(".0"):
        r = r[:-2]
    return r


def label_utf8(b):
    """Interface name as a Prometheus label: invalid UTF-8 replaced by U+FFFD
    one byte at a time (CONTRACT §6)."""
    out, i = [], 0
    while i < len(b):
        for n in (1, 2, 3, 4):
            try:
                out.append(b[i:i + n].decode("utf-8"))
                i += n
                break
            except UnicodeDecodeError:
                continue
        else:
            out.append(chr(0xFFFD))
            i += 1
    return "".join(out)


def run(sc, steps, collector="ref", version="0"):
    """Simulate a replay run. sc is scenario.json as a dict; steps maps a step
    name to {"proc": bytes or None, "sys": {name bytes: {"speed": bytes or
    None, "ib": True/False}}}. Returns (jsonl text, metrics dict)."""
    rate = float(sc["rate_hz"])
    buf = float(sc.get("buffer_seconds", 30))
    include = sc.get("include") or []
    gap = sc.get("degraded_gap_ns") or 150_000_000
    late = {int(k): v for k, v in (sc.get("late_ns") or {}).items()}
    mono0 = sc.get("mono_start_ns", 1_000_000_000)
    wall0 = sc.get("wall_origin_ns", 1_764_700_000_000_000_000)
    period = int(1e9 / rate)
    cap = max(2, int(rate * buf + 0.5))
    malformed = 0

    # Transport is detected when an interface is first seen, or seen again
    # after missing from a successful read, and kept while it stays present
    # (CONTRACT.md §2, O3). A failed read changes nothing.
    cached, present = {}, set()
    # Glitch check (O9): the link speed is read when the transport is, and
    # the check starts over then. Per interface: speed, and per direction
    # [last value, time it was first seen], or None before the first sample.
    speed, gstate = {}, {}
    events, gcount = [], {}

    def read(step, t=None):
        nonlocal malformed, present
        st = steps[step]
        if st["proc"] is None:
            return None
        rows, bad = parse_proc_net_dev(st["proc"], include)
        malformed += bad
        for n, *_ in rows:
            if n not in present or n not in cached:
                cached[n] = transport(n, st["sys"])
                speed[n] = link_speed(st["sys"].get(n, {}).get("speed")) or 0
                gstate[n] = None
        present = {r[0] for r in rows}
        if t is not None:
            for n, rb, rp, tb, tp in rows:
                if gstate[n] is None:
                    gstate[n] = [[rb, t], [tb, t]]
                    continue
                for d, v in ((0, rb), (1, tb)):
                    last, chg = gstate[n][d]
                    if v == last:
                        continue
                    delta, el = v - last, t - chg
                    # delta x 8e9 > 2 x mbps x 1e6 x el  <=>  delta x 4000 > mbps x el
                    if v > last and speed[n] > 0 and delta * 4000 > speed[n] * el:
                        events.append((t, n, d, delta, el, speed[n]))
                        gcount[(n, d)] = gcount.get((n, d), 0) + 1
                    gstate[n][d] = [v, t]
        return [(n, rb, rp, tb, tp, cached[n]) for n, rb, rp, tb, tp in rows]

    probe_step = sc.get("probe_step") or sc["steps"][0]
    probe = read(probe_step)
    assert probe is not None, "probe read must succeed"

    now, sleeps, k = mono0, 0, 0
    samples, missed, read_errors, degraded = [], 0, 0, 0
    last_t = None
    for step in sc["steps"]:
        deadline = mono0 + k * period
        if deadline > now:
            now = deadline
        now += late.get(sleeps, 0)
        sleeps += 1
        lateness = now - deadline
        if lateness >= period:
            skip = lateness // period
            missed += skip
            k += skip
        k += 1
        r = read(step, now)
        if r is None:
            read_errors += 1
            continue
        if last_t is not None and now - last_t > gap:
            degraded += 1
        last_t = now
        samples.append((now, r))
    end_mono = now

    def wall(m):
        return wall0 + (m - mono0)

    sys0 = steps[probe_step]["sys"]
    lines = []
    ifaces = [r[0] for r in probe]
    speeds = [(n, link_speed(sys0.get(n, {}).get("speed"))) for n in ifaces]
    lines.append(
        "{" + f'"t":{fmt_t(wall0)},"src":"meta","event":"start","tracer_version":1,'
        f'"collector":{fmt_str(collector.encode())},"collector_version":{fmt_str(version.encode())},'
        '"sources":["net"],"missing":{},"ifaces":[' + ",".join(fmt_str(n) for n in ifaces) + "],"
        '"link_mbps":{' + ",".join(f"{fmt_str(n)}:{v}" for n, v in speeds if v is not None) + "},"
        '"transport":{' + ",".join(f"{fmt_str(r[0])}:{fmt_str(r[5].encode())}" for r in probe) + "},"
        f'"net_hz":{fmt_hz(rate)},"clock":"monotonic","mono_origin_ns":{mono0}' + "}")
    kept = samples[-cap:]
    lost = len(samples) - len(kept)
    if lost and kept:
        lines.append("{" + f'"t":{fmt_t(wall(kept[0][0]))},"src":"meta","event":"lost","samples":{lost}' + "}")
    def glitch_line(e):
        t, n, d, delta, el, mbps = e
        return ("{" + f'"t":{fmt_t(wall(t))},"mono_ns":{t},"src":"meta","event":"glitch","dev":{fmt_str(n)},'
                f'"dir":"{("rx", "tx")[d]}","delta":{delta},"elapsed_ns":{el},"link_mbps":{mbps}' + "}")

    # A glitch line follows the net rows of its sample; glitches of samples
    # that were overwritten come before the next sample written.
    pending = list(events)
    for t, rows in kept:
        while pending and pending[0][0] < t:
            lines.append(glitch_line(pending.pop(0)))
        for n, rb, rp, tb, tp, _ in rows:
            lines.append("{" + f'"t":{fmt_t(wall(t))},"mono_ns":{t},"src":"net","dev":{fmt_str(n)},'
                         f'"rx_bytes":{rb},"tx_bytes":{tb},"rx_packets":{rp},"tx_packets":{tp}' + "}")
        while pending and pending[0][0] == t:
            lines.append(glitch_line(pending.pop(0)))
    lines += [glitch_line(e) for e in pending]
    lines.append("{" + f'"t":{fmt_t(wall(end_mono))},"src":"meta","event":"end","samples":{len(samples)},'
                 f'"missed_deadlines":{missed},"read_errors":{read_errors},"malformed_lines":{malformed},'
                 f'"degraded_gaps":{degraded},"lost_samples":{lost}' + "}")

    m = {}

    def put(name, typ, value, **labels):
        key = name + "{" + ",".join(f"{k}={labels[k]}" for k in sorted(labels)) + "}"
        m[key] = {"type": typ, "value": float(value)}

    put("ml_sampler_samples_total", "counter", len(samples))
    put("ml_sampler_missed_deadlines_total", "counter", missed)
    put("ml_sampler_read_errors_total", "counter", read_errors)
    put("ml_sampler_degraded_gaps_total", "counter", degraded)
    put("ml_net_malformed_lines_total", "counter", malformed)
    put("ml_sampler_rate_hz", "gauge", rate)
    put("ml_sampler_buffer_capacity_samples", "gauge", cap)
    put("ml_sampler_degraded_gap_threshold_seconds", "gauge", gap / 1e9)
    for (n, d), c in gcount.items():
        put("ml_net_counter_glitches_total", "counter", c, interface=label_utf8(n), direction=("rx", "tx")[d])
    if samples:
        put("ml_sampler_last_sample_monotonic_seconds", "gauge", samples[-1][0] / 1e9)
        for n, rb, rp, tb, tp, tr in samples[-1][1]:
            lab = label_utf8(n)
            for d, b, p in (("rx", rb, rp), ("tx", tb, tp)):
                put("ml_net_interface_bytes_total", "counter", float(b), interface=lab, transport=tr, direction=d)
                put("ml_net_interface_packets_total", "counter", float(p), interface=lab, transport=tr, direction=d)
    return "\n".join(lines) + "\n", m
