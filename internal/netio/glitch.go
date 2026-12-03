// Added in the AI-Century fork (O9): counter glitches, byte counts that grew
// faster than the link can carry. Jetson's nvethernet, for one, sometimes
// adds exactly 2^32 to a counter between two reads. The raw values are still
// written as read (docs/CONTRACT.md §5); a glitch is reported next to them so
// analysis can drop the step without guessing.

package netio

import "math/bits"

// GlitchSlack is how many times the link's line rate a byte counter may
// appear to grow before the step counts as a glitch. Line rate is the most a
// counter can really grow; the slack covers timing jitter and drivers that
// publish counters in batches.
const GlitchSlack = 2

// Glitch is one counter step faster than the link: Delta bytes in ElapsedNs,
// on a link negotiated at LinkMbps. ElapsedNs runs from the sample at which
// the counter last changed, not from the previous sample, so a driver that
// updates its counters once a second is judged over that second.
type Glitch struct {
	Name      string
	Dir       uint8 // 0 rx, 1 tx
	Delta     uint64
	ElapsedNs int64
	LinkMbps  int64
}

// DirName is "rx" or "tx".
func (g *Glitch) DirName() string {
	if g.Dir == 0 {
		return "rx"
	}
	return "tx"
}

// OverLink reports whether delta bytes in elapsedNs is more than GlitchSlack
// times what a mbps link carries: delta × 8 × 10⁹ > 2 × mbps × 10⁶ ×
// elapsedNs, that is delta × 4000 > mbps × elapsedNs, in exact 128-bit
// integer arithmetic so Go, Rust and the reference model agree.
func OverLink(delta uint64, mbps, elapsedNs int64) bool {
	if mbps <= 0 || elapsedNs <= 0 {
		return false
	}
	h1, l1 := bits.Mul64(delta, 8e9/(GlitchSlack*1e6))
	h2, l2 := bits.Mul64(uint64(mbps), uint64(elapsedNs))
	return h1 > h2 || (h1 == h2 && l1 > l2)
}

// checkGlitches updates the glitch state of the last Parse's interfaces for
// a sample taken at t and appends any glitches to p.glitches. stats must be
// that Parse's output.
func (p *ProcProvider) checkGlitches(t int64, stats []InterfaceStat) {
	for i, e := range p.parser.entries {
		st, g := &stats[i], e.g // applyTransport made g
		if !g.valid {
			g.valid = true
			g.lastRx, g.chgRx = st.RxBytes, t
			g.lastTx, g.chgTx = st.TxBytes, t
			continue
		}
		p.step(e.name, g.mbps, 0, st.RxBytes, &g.lastRx, &g.chgRx, t)
		p.step(e.name, g.mbps, 1, st.TxBytes, &g.lastTx, &g.chgTx, t)
	}
}

func (p *ProcProvider) step(name string, mbps int64, dir uint8, v uint64, last *uint64, chg *int64, t int64) {
	if v == *last {
		return
	}
	// A drop is a reset or a wrap, not a glitch; compute-sweep handles those.
	if v > *last && OverLink(v-*last, mbps, t-*chg) {
		p.glitches = append(p.glitches, Glitch{Name: name, Dir: dir, Delta: v - *last, ElapsedNs: t - *chg, LinkMbps: mbps})
	}
	*last, *chg = v, t
}

// StatsAt is StatsInto for a sample taken at monotonic time t: it also checks
// every byte counter against its link speed (O9). Take the glitches found
// with TakeGlitches.
func (p *ProcProvider) StatsAt(t int64, include []string, dst []InterfaceStat) ([]InterfaceStat, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	stats, err := p.statsLocked(include, dst)
	if err != nil {
		return stats, err
	}
	p.checkGlitches(t, stats)
	return stats, nil
}

// TakeGlitches appends the glitches found since the last call to dst.
func (p *ProcProvider) TakeGlitches(dst []Glitch) []Glitch {
	p.mu.Lock()
	defer p.mu.Unlock()
	dst = append(dst, p.glitches...)
	p.glitches = p.glitches[:0]
	return dst
}
