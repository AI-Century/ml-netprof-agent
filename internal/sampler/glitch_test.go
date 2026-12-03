// Tests for how the sampler handles counter glitches (O9, docs/TESTING.md
// C07, C16): stamped with the sample's time, counted for /metrics, queued for
// the writer only when enabled and only up to MaxPendingGlitches.

package sampler

import (
	"context"
	"strings"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// glitchSource reports perCall glitches on every sampling read and records
// the time each read was stamped with.
type glitchSource struct {
	fakeSource
	perCall int
	at      []int64
	pending []netio.Glitch
}

func (g *glitchSource) StatsAt(t int64, include []string, _ []netio.InterfaceStat) ([]netio.InterfaceStat, error) {
	g.at = append(g.at, t)
	for i := 0; i < g.perCall; i++ {
		g.pending = append(g.pending, netio.Glitch{Name: "eth0", Dir: uint8(i % 2), Delta: 1 << 32, ElapsedNs: 10 * ms, LinkMbps: 1000})
	}
	return g.Stats(include)
}

func (g *glitchSource) TakeGlitches(dst []netio.Glitch) []netio.Glitch {
	dst = append(dst, g.pending...)
	g.pending = g.pending[:0]
	return dst
}

func runGlitch(t *testing.T, src *glitchSource, n int, queue bool) *Sampler {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := &fakeClock{now: 1_000 * ms, stopAfter: n, cancel: cancel}
	src.clock = clk
	s, err := newWithClock(src, Config{RateHz: 100, BufferSeconds: 100}, clk)
	if err != nil {
		t.Fatal(err)
	}
	if queue {
		s.EnableGlitchEvents()
	}
	s.Run(ctx)
	return s
}

func TestC16SamplerCountsAndQueuesGlitches(t *testing.T) {
	src := &glitchSource{perCall: 3}
	s := runGlitch(t, src, 4, true)
	ev := s.TakeGlitchEvents(nil)
	if len(ev) != 12 {
		t.Fatalf("got %d events, want 12", len(ev))
	}
	samples := make([]Sample, 8)
	k, _ := s.Ring().Since(0, samples)
	for i, e := range ev {
		if e.T != samples[i/3].T || e.T != src.at[i/3] {
			t.Fatalf("event %d stamped %d, sample %d at %d", i, e.T, i/3, samples[i/3].T)
		}
	}
	if k != 4 || len(s.TakeGlitchEvents(nil)) != 0 {
		t.Fatal("events were not taken")
	}
	c := s.GlitchCounts()
	if len(c) != 1 || c[0].Rx != 8 || c[0].Tx != 4 {
		t.Fatalf("counts %+v", c)
	}
	const want = `
# HELP ml_net_counter_glitches_total Byte counter steps faster than the interface's link speed (O9); the raw values are kept. Only interfaces with a glitch have a series.
# TYPE ml_net_counter_glitches_total counter
ml_net_counter_glitches_total{direction="rx",interface="eth0"} 8
ml_net_counter_glitches_total{direction="tx",interface="eth0"} 4
`
	if err := testutil.CollectAndCompare(NewMetricsCollector(s), strings.NewReader(want), "ml_net_counter_glitches_total"); err != nil {
		t.Error(err)
	}
}

func TestC16QueueOffAndCapped(t *testing.T) {
	s := runGlitch(t, &glitchSource{perCall: 1}, 3, false)
	if n := len(s.TakeGlitchEvents(nil)); n != 0 || s.GlitchCounts()[0].Rx != 3 {
		t.Fatalf("queued %d events with the queue off; counts %+v", n, s.GlitchCounts())
	}
	s = runGlitch(t, &glitchSource{perCall: 1000}, 5, true)
	if n := len(s.TakeGlitchEvents(nil)); n != MaxPendingGlitches {
		t.Fatalf("queued %d, want the cap %d", n, MaxPendingGlitches)
	}
	c := s.GlitchCounts()[0]
	if c.Rx+c.Tx != 5000 {
		t.Fatalf("counted %d, want all 5000", c.Rx+c.Tx)
	}
	// No glitches, no series.
	s = runGlitch(t, &glitchSource{}, 3, true)
	if n := testutil.CollectAndCount(NewMetricsCollector(s), "ml_net_counter_glitches_total"); n != 0 {
		t.Fatalf("%d glitch series with no glitches", n)
	}
}
