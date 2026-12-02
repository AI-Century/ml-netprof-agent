// Added in the AI-Century fork: a /proc/net/dev parser with the rules in
// docs/CONTRACT.md §1, replacing gopsutil's IOCounters on Linux. gopsutil
// indexes fields[12] without a length check (one short line panics the
// agent) and fails the whole read on any bad field; this parser drops only
// the bad line and counts it. It builds on every OS so replay mode and the
// conformance tests run anywhere.

package netio

// MaxIfaceName is the longest interface name the kernel allows (IFNAMSIZ 16
// including the terminating NUL).
const MaxIfaceName = 15

// procNetDevFields is the number of counter columns /proc/net/dev has had
// since Linux 2.6; extra columns are ignored.
const procNetDevFields = 16

// isSpace reports whether b is whitespace as the contract defines it:
// space, \t, \r, \v or \f (not \n, which ends a line).
func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\v' || b == '\f'
}

// parseU64 parses a plain decimal uint64: digits only, no sign, no
// underscores, leading zeros allowed, no overflow.
func parseU64(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (^uint64(0)-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && isSpace(b[0]) {
		b = b[1:]
	}
	for len(b) > 0 && isSpace(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	return b
}

// parseLine parses one /proc/net/dev data line (without its '\n'). It
// returns the name bytes and the four counters we keep.
func parseLine(line []byte) (name []byte, rxB, rxP, txB, txP uint64, ok bool) {
	colon := -1
	for i := len(line) - 1; i >= 0; i-- {
		if line[i] == ':' {
			colon = i
			break
		}
	}
	if colon < 0 {
		return nil, 0, 0, 0, 0, false
	}
	name = trimSpace(line[:colon])
	if len(name) == 0 || len(name) > MaxIfaceName {
		return nil, 0, 0, 0, 0, false
	}
	var vals [procNetDevFields]uint64
	rest := line[colon+1:]
	n := 0
	for n < procNetDevFields {
		for len(rest) > 0 && isSpace(rest[0]) {
			rest = rest[1:]
		}
		if len(rest) == 0 {
			break
		}
		end := 0
		for end < len(rest) && !isSpace(rest[end]) {
			end++
		}
		v, good := parseU64(rest[:end])
		if !good {
			return nil, 0, 0, 0, 0, false
		}
		vals[n] = v
		n++
		rest = rest[end:]
	}
	if n < procNetDevFields {
		return nil, 0, 0, 0, 0, false
	}
	return name, vals[0], vals[1], vals[8], vals[9], true
}

// ParseProcNetDev parses the contents of /proc/net/dev per docs/CONTRACT.md
// §1 and returns the kept interfaces (Transport left empty) in file order,
// and how many data lines were rejected as malformed. lo and lo0 are dropped
// without counting; include filters by name prefix when not empty.
func ParseProcNetDev(data []byte, include []string) ([]InterfaceStat, int) {
	var out []InterfaceStat
	malformed := 0
	lineNo := 0
	for len(data) > 0 {
		nl := -1
		for i, c := range data {
			if c == '\n' {
				nl = i
				break
			}
		}
		lineNo++
		if nl < 0 {
			// Unterminated last line: a truncated read (rule 2).
			if lineNo > 2 && len(trimSpace(data)) > 0 {
				malformed++
			}
			break
		}
		line := data[:nl]
		data = data[nl+1:]
		if lineNo <= 2 {
			continue // header (rule 1)
		}
		if len(trimSpace(line)) == 0 {
			continue // blank line: nothing to parse, not counted
		}
		name, rxB, rxP, txB, txP, ok := parseLine(line)
		if !ok {
			malformed++
			continue
		}
		ns := string(name)
		if ns == "lo" || ns == "lo0" {
			continue
		}
		if len(include) > 0 && !hasPrefix(ns, include) {
			continue
		}
		dup := false
		for i := range out {
			if out[i].Name == ns {
				dup = true
				break
			}
		}
		if dup {
			malformed++
			continue
		}
		out = append(out, InterfaceStat{Name: ns, RxBytes: rxB, RxPackets: rxP, TxBytes: txB, TxPackets: txP})
	}
	return out, malformed
}
