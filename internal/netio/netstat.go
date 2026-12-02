// Added in the AI-Century fork (O11): the macOS counter source without
// gopsutil. macOS has no /proc/net/dev; `netstat -ibdnW` prints each
// interface's 64-bit counters, which is also what gopsutil ran. The parser is
// kept free of build tags so it is tested on Linux CI too.

package netio

import (
	"bytes"
	"strconv"
)

// ParseNetstat reads `netstat -ibdnW` output: a header line, then one line
// per interface address. Only the link-level line (Network `<Link#N>`) of
// each interface carries its counters; the first one per name is kept.
// Columns are Name Mtu Network [Address] Ipkts Ierrs Ibytes Opkts Oerrs
// Obytes Coll [Drop]; Address is blank for some interfaces (utun, gif), so
// the counters are found from the Network column. A `-` counter reads as 0.
// Names lose the `*` netstat adds to interfaces that are down. Loopback and
// names not matching include are left out, as on Linux. It returns the
// interfaces and the number of link lines it could not read.
func ParseNetstat(out []byte, include []string) ([]InterfaceStat, int) {
	lines := bytes.Split(out, []byte("\n"))
	hdr := bytes.Fields(lines[0])
	ipkts := -1
	for k, h := range hdr {
		if string(h) == "Ipkts" {
			ipkts = k
		}
	}
	if ipkts < 0 || len(hdr) < ipkts+6 {
		return nil, len(lines)
	}
	var stats []InterfaceStat
	seen := map[string]bool{}
	bad := 0
	for _, line := range lines[1:] {
		f := bytes.Fields(line)
		if len(f) < 3 || !bytes.HasPrefix(f[2], []byte("<Link#")) {
			continue
		}
		at := ipkts
		switch len(f) {
		case len(hdr):
		case len(hdr) - 1: // no Address
			at--
		default:
			bad++
			continue
		}
		var v [6]uint64
		ok := true
		for k := 0; k < 6 && ok; k++ {
			c := f[at+k]
			if string(c) == "-" {
				continue
			}
			var err error
			v[k], err = strconv.ParseUint(string(c), 10, 64)
			ok = err == nil
		}
		if !ok {
			bad++
			continue
		}
		name := string(bytes.TrimRight(f[0], "*"))
		if name == "lo0" || name == "lo" || seen[name] || len(include) > 0 && !hasPrefix(name, include) {
			continue
		}
		seen[name] = true
		stats = append(stats, InterfaceStat{
			Name: name, RxPackets: v[0], RxBytes: v[2], TxPackets: v[3], TxBytes: v[5],
		})
	}
	return stats, bad
}
