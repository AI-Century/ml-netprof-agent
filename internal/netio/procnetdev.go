// Added in the AI-Century fork: a /proc/net/dev parser with the rules in
// docs/CONTRACT.md §1, replacing gopsutil's IOCounters on Linux. gopsutil
// indexes fields[12] without a length check (one short line panics the
// agent) and fails the whole read on any bad field; this parser drops only
// the bad line and counts it. It builds on every OS so replay mode and the
// conformance tests run anywhere.

package netio

import "bytes"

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
//
// It is a one-shot wrapper around Parser; the sampler keeps a Parser so
// repeated reads do not allocate.
func ParseProcNetDev(data []byte, include []string) ([]InterfaceStat, int) {
	var p Parser
	return p.Parse(data, include, nil)
}

// Parser parses /proc/net/dev repeatedly without allocating once it has seen
// every interface name (O2). It interns names, so a name is allocated once
// for as long as the interface exists, and checks duplicates in O(1) with a
// per-read generation stamp instead of scanning the interfaces kept so far.
// A Parser is not safe for concurrent use.
type Parser struct {
	names   map[string]*nameEntry
	gen     uint64
	entries []*nameEntry // entries[i] belongs to the i-th interface of the last Parse
}

type nameEntry struct {
	name string
	// seen is the read (generation) that last kept this name, with
	// seenBack set when the interface was missing from the read before
	// that, so it may be a different device under the same name. The flag
	// shares the word so nameEntry stays 48 bytes with g added (O9).
	seen uint64
	// Transport cache (O3), kept by ProcProvider; "" until detected.
	transport string
	// Glitch check (O9), kept by ProcProvider: the link speed read when the
	// transport was, and the counter state, kept apart so the transport
	// pass reads only the fields above.
	g *glitchState
}

// seenBack marks a name that came back after missing from a read. A
// generation never reaches it.
const seenBack = 1 << 63

func (e *nameEntry) back() bool { return e.seen&seenBack != 0 }

type glitchState struct {
	mbps           int64 // 0 if unknown
	valid          bool  // last and chg hold a reading
	lastRx, lastTx uint64
	chgRx, chgTx   int64 // when last* was first seen
}

// Parse appends the kept interfaces to dst[:0] and returns them, with the
// number of rejected lines. The rules are ParseProcNetDev's.
func (p *Parser) Parse(data []byte, include []string, dst []InterfaceStat) ([]InterfaceStat, int) {
	if p.names == nil {
		p.names = make(map[string]*nameEntry)
	}
	p.gen++
	p.entries = p.entries[:0]
	out := dst[:0]
	malformed := 0
	lineNo := 0
	for len(data) > 0 {
		nl := bytes.IndexByte(data, '\n')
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
		if string(name) == "lo" || string(name) == "lo0" {
			continue
		}
		if len(include) > 0 && !hasPrefixBytes(name, include) {
			continue
		}
		e := p.names[string(name)] // no allocation for the lookup
		if e == nil {
			e = &nameEntry{name: string(name)}
			p.names[e.name] = e
		}
		if e.seen&^seenBack == p.gen {
			malformed++ // the same name twice in one read: the first wins (rule 9)
			continue
		}
		if e.seen&^seenBack == p.gen-1 {
			e.seen = p.gen
		} else {
			e.seen = p.gen | seenBack
		}
		p.entries = append(p.entries, e)
		out = append(out, InterfaceStat{Name: e.name, RxBytes: rxB, RxPackets: rxP, TxBytes: txB, TxPackets: txP})
	}
	// Interfaces come and go (veths, VFs). Forget names that were not in
	// this read once they outnumber the live ones, so the table stays
	// bounded by roughly the number of interfaces that exist.
	if len(p.names) > 2*len(out)+64 {
		for k, e := range p.names {
			if e.seen&^seenBack != p.gen {
				delete(p.names, k)
			}
		}
	}
	return out, malformed
}

// hasPrefixBytes is hasPrefix for a name still in the read buffer.
func hasPrefixBytes(name []byte, prefixes []string) bool {
	for _, pre := range prefixes {
		if len(name) >= len(pre) && string(name[:len(pre)]) == pre {
			return true
		}
	}
	return false
}
