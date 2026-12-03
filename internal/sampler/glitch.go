// Added in the AI-Century fork (O9): counter glitches found by the source
// (netio.ProcProvider.StatsAt), counted per interface and direction for
// /metrics and queued for the JSONL writer's glitch lines.

package sampler

import (
	"sort"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

// GlitchSource is a provider that checks counters against link speed.
type GlitchSource interface {
	StatsAt(t int64, include []string, dst []netio.InterfaceStat) ([]netio.InterfaceStat, error)
	TakeGlitches(dst []netio.Glitch) []netio.Glitch
}

// GlitchEvent is a glitch found in the sample taken at T.
type GlitchEvent struct {
	T int64
	netio.Glitch
}

// MaxPendingGlitches caps the glitch events waiting for the writer. Past it,
// events are not queued (they are still counted for /metrics).
const MaxPendingGlitches = 4096

// GlitchCount is one interface's glitch counts.
type GlitchCount struct {
	Name   string
	Rx, Tx uint64
}

// EnableGlitchEvents makes the sampler queue glitch events for
// TakeGlitchEvents. Call it before Run; without it nothing is queued.
func (s *Sampler) EnableGlitchEvents() {
	s.gmu.Lock()
	s.gqOn = true
	s.gmu.Unlock()
}

// TakeGlitchEvents appends the queued glitch events, oldest first, to dst.
func (s *Sampler) TakeGlitchEvents(dst []GlitchEvent) []GlitchEvent {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	dst = append(dst, s.gq...)
	s.gq = s.gq[:0]
	return dst
}

// GlitchCounts returns every interface with at least one glitch, by name.
func (s *Sampler) GlitchCounts() []GlitchCount {
	s.gmu.Lock()
	out := make([]GlitchCount, 0, len(s.gcounts))
	for name, c := range s.gcounts {
		out = append(out, GlitchCount{Name: name, Rx: c[0], Tx: c[1]})
	}
	s.gmu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// recordGlitches counts and queues the glitches of the sample taken at t.
func (s *Sampler) recordGlitches(t int64, gs []netio.Glitch) {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	if s.gcounts == nil {
		s.gcounts = make(map[string]*[2]uint64)
	}
	for _, g := range gs {
		c := s.gcounts[g.Name]
		if c == nil {
			c = new([2]uint64)
			s.gcounts[g.Name] = c
		}
		c[g.Dir]++
		if s.gqOn && len(s.gq) < MaxPendingGlitches {
			s.gq = append(s.gq, GlitchEvent{T: t, Glitch: g})
		}
	}
}
