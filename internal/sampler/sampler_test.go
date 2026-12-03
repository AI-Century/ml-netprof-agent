// Added in the AI-Century fork: tests for the fixed-rate sampler. They run on
// a fake clock and fake counter sources, so they need no NICs or GPUs and
// their timing is exact.

package sampler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

const ms = int64(time.Millisecond)

// fakeClock advances only when the sampler sleeps or the fake source
// charges a read cost. It cancels the run after stopAfter sleeps.
type fakeClock struct {
	now       int64
	sleeps    int
	stopAfter int
	cancel    context.CancelFunc
	// wakeLate adds lateness to the n-th sleep (0-based), as if the
	// scheduler woke the thread late.
	wakeLate map[int]int64
}

func (c *fakeClock) Now() int64 { return c.now }

func (c *fakeClock) SleepUntil(deadline int64) {
	if deadline > c.now {
		c.now = deadline
	}
	c.now += c.wakeLate[c.sleeps]
	c.sleeps++
	if c.sleeps >= c.stopAfter {
		c.cancel()
	}
}

// fakeSource returns one interface whose rx byte counter equals the call
// number, charges cost(call) nanoseconds of fake time per read, and fails
// the calls listed in failOn.
type fakeSource struct {
	clock  *fakeClock
	calls  int
	cost   func(call int) int64
	failOn map[int]bool
}

func (s *fakeSource) Stats(_ []string) ([]netio.InterfaceStat, error) {
	call := s.calls
	s.calls++
	if s.cost != nil {
		s.clock.now += s.cost(call)
	}
	if s.failOn[call] {
		return nil, errors.New("read failed")
	}
	return []netio.InterfaceStat{{Name: "eth0", Transport: "ethernet", RxBytes: uint64(call)}}, nil
}

// runFake runs a sampler at rateHz for n sleeps on a fake clock. The
// source's call 0 is the probe read in New; sampling reads start at call 1.
func runFake(t *testing.T, rateHz float64, n int, src *fakeSource, wakeLate map[int]int64) (*Sampler, []Sample) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := &fakeClock{now: 1_000 * ms, stopAfter: n, cancel: cancel, wakeLate: wakeLate}
	src.clock = clk
	s, err := newWithClock(src, Config{RateHz: rateHz, BufferSeconds: 100}, clk)
	if err != nil {
		t.Fatal(err)
	}
	s.Run(ctx)
	out := make([]Sample, s.Ring().Cap())
	k, lost := s.Ring().Since(0, out)
	if lost != 0 {
		t.Fatalf("lost %d samples in a ring sized to hold all of them", lost)
	}
	return s, out[:k]
}

func TestSteadyRateHitsEveryDeadline(t *testing.T) {
	s, got := runFake(t, 100, 50, &fakeSource{}, nil)
	if len(got) != 50 {
		t.Fatalf("got %d samples, want 50", len(got))
	}
	start, _ := s.Origin()
	for i, smp := range got {
		if want := start + int64(i)*10*ms; smp.T != want {
			t.Fatalf("sample %d at %d, want %d (start + i*10ms)", i, smp.T, want)
		}
		if smp.Seq != uint64(i+1) {
			t.Fatalf("sample %d has Seq %d", i, smp.Seq)
		}
	}
	if st := s.Stats(); st.MissedDeadlines != 0 || st.DegradedGaps != 0 || st.Samples != 50 {
		t.Fatalf("stats %+v, want 50 samples and nothing missed", st)
	}
}

func TestSlowReadsDoNotDrift(t *testing.T) {
	// Every read costs 3 ms of a 10 ms period; deadlines stay absolute.
	src := &fakeSource{cost: func(int) int64 { return 3 * ms }}
	s, got := runFake(t, 100, 20, src, nil)
	start, _ := s.Origin()
	for i, smp := range got {
		if want := start + int64(i)*10*ms; smp.T != want {
			t.Fatalf("sample %d at %d, want %d", i, smp.T, want)
		}
		if smp.ReadNs != 3*ms {
			t.Fatalf("sample %d ReadNs %d, want %d", i, smp.ReadNs, 3*ms)
		}
	}
	if st := s.Stats(); st.MissedDeadlines != 0 {
		t.Fatalf("missed %d deadlines, want 0", st.MissedDeadlines)
	}
}

func TestStallSkipsAheadAndCountsMissedDeadlines(t *testing.T) {
	// Read call 10 (sample index 9, at +90 ms) stalls for 35 ms and ends at
	// +125 ms. The deadlines at +100 and +110 pass with no read, so both
	// count as missed; the next read takes the +120 slot at +125 ms, then the
	// sampler is back on the grid at +130 ms with no catch-up burst.
	src := &fakeSource{cost: func(call int) int64 {
		if call == 10 {
			return 35 * ms
		}
		return 0
	}}
	s, got := runFake(t, 100, 15, src, nil)
	start, _ := s.Origin()
	var offsets []int64
	for _, smp := range got {
		offsets = append(offsets, (smp.T-start)/ms)
	}
	if got, want := fmt.Sprint(offsets), "[0 10 20 30 40 50 60 70 80 90 125 130 140 150 160]"; got != want {
		t.Fatalf("offsets %s, want %s", got, want)
	}
	if st := s.Stats(); st.MissedDeadlines != 2 || st.DegradedGaps != 0 {
		t.Fatalf("stats %+v, want 2 missed deadlines and no degraded gap", st)
	}
}

func TestLateWakeupCountsMissedDeadlines(t *testing.T) {
	// The 5th sleep (deadline +40 ms) wakes 27 ms late at +67 ms: slots +40
	// and +50 are missed, the read lands in the +60 slot.
	s, got := runFake(t, 100, 8, &fakeSource{}, map[int]int64{4: 27 * ms})
	start, _ := s.Origin()
	var offsets []int64
	for _, smp := range got {
		offsets = append(offsets, (smp.T-start)/ms)
	}
	if got, want := fmt.Sprint(offsets), "[0 10 20 30 67 70 80 90]"; got != want {
		t.Fatalf("offsets %s, want %s", got, want)
	}
	if st := s.Stats(); st.MissedDeadlines != 2 {
		t.Fatalf("missed %d, want 2", st.MissedDeadlines)
	}
}

func TestLongStallIsFlaggedDegraded(t *testing.T) {
	src := &fakeSource{cost: func(call int) int64 {
		if call == 3 {
			return 200 * ms
		}
		return 0
	}}
	s, _ := runFake(t, 100, 10, src, nil)
	st := s.Stats()
	if st.DegradedGaps != 1 {
		t.Fatalf("degraded gaps %d, want 1", st.DegradedGaps)
	}
	// The read at +20 ms ends at +220 ms: slots +30 through +210 (19 of
	// them) pass with no read, and the next read takes the +220 slot.
	if st.MissedDeadlines != 19 {
		t.Fatalf("missed %d, want 19", st.MissedDeadlines)
	}
}

func TestReadErrorsAreCountedNotStored(t *testing.T) {
	src := &fakeSource{failOn: map[int]bool{2: true, 3: true}}
	s, got := runFake(t, 100, 10, src, nil)
	st := s.Stats()
	if st.ReadErrors != 2 || st.Samples != 8 || len(got) != 8 {
		t.Fatalf("stats %+v with %d stored, want 2 errors and 8 samples", st, len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].Seq != got[i-1].Seq+1 {
			t.Fatalf("Seq gap between stored samples: %d then %d", got[i-1].Seq, got[i].Seq)
		}
	}
}

func TestNewValidatesConfig(t *testing.T) {
	src := &fakeSource{clock: &fakeClock{}}
	for _, cfg := range []Config{
		{RateHz: 0, BufferSeconds: 1},
		{RateHz: -5, BufferSeconds: 1},
		{RateHz: MaxRateHz + 1, BufferSeconds: 1},
		{RateHz: 100, BufferSeconds: 0},
	} {
		if _, err := newWithClock(src, cfg, src.clock); err == nil {
			t.Errorf("config %+v accepted, want error", cfg)
		}
	}
	bad := &fakeSource{clock: &fakeClock{}, failOn: map[int]bool{0: true}}
	if _, err := newWithClock(bad, Config{RateHz: 100, BufferSeconds: 1}, bad.clock); err == nil {
		t.Error("failing probe read accepted, want error")
	}
	s, err := newWithClock(src, Config{RateHz: 1000, BufferSeconds: 2.5}, src.clock)
	if err != nil {
		t.Fatal(err)
	}
	if s.Ring().Cap() != 2500 || s.Period() != time.Millisecond {
		t.Fatalf("cap %d period %v, want 2500 and 1ms", s.Ring().Cap(), s.Period())
	}
}

func TestPrometheusReadsTheBuffer(t *testing.T) {
	src := &fakeSource{}
	s, _ := runFake(t, 100, 7, src, nil)

	// The NIC collector, fed by the buffer, reports the newest sample
	// (read call 7) without calling the source again.
	calls := src.calls
	c := collector.NewNetIOCollector(NewLatestProvider(s.Ring()), nil)
	const want = `
# HELP ml_net_interface_bytes_total Total bytes transferred on a network interface, labeled by transport technology and direction.
# TYPE ml_net_interface_bytes_total counter
ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="ethernet"} 7
ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="ethernet"} 0
`
	if err := testutil.CollectAndCompare(c, strings.NewReader(want), "ml_net_interface_bytes_total"); err != nil {
		t.Error(err)
	}
	if src.calls != calls {
		t.Errorf("scrape read the source %d times, want 0", src.calls-calls)
	}

	const wantSampler = `
# HELP ml_sampler_missed_deadlines_total Sampling deadlines whose whole period passed without a read starting.
# TYPE ml_sampler_missed_deadlines_total counter
ml_sampler_missed_deadlines_total 0
# HELP ml_sampler_samples_total Samples read and stored in the ring buffer.
# TYPE ml_sampler_samples_total counter
ml_sampler_samples_total 7
# HELP ml_sampler_rate_hz Configured sampling rate.
# TYPE ml_sampler_rate_hz gauge
ml_sampler_rate_hz 100
`
	if err := testutil.CollectAndCompare(NewMetricsCollector(s), strings.NewReader(wantSampler),
		"ml_sampler_missed_deadlines_total", "ml_sampler_samples_total", "ml_sampler_rate_hz"); err != nil {
		t.Error(err)
	}
}

func TestLatestProviderBeforeFirstSample(t *testing.T) {
	p := NewLatestProvider(NewRing(4, 1))
	if _, err := p.Stats(nil); !errors.Is(err, ErrNoSample) {
		t.Fatalf("err %v, want ErrNoSample", err)
	}
	// The NIC collector emits nothing rather than zeros.
	if n := testutil.CollectAndCount(collector.NewNetIOCollector(p, nil)); n != 0 {
		t.Fatalf("collected %d metrics before the first sample, want 0", n)
	}
}

func TestSystemClockSmoke(t *testing.T) {
	// Runs the real clock briefly. Only ordering is checked: timing on a
	// shared CI runner says nothing about the agent's real performance.
	src := &fakeSource{clock: &fakeClock{}}
	s, err := New(src, Config{RateHz: 1000, BufferSeconds: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	s.Run(ctx)
	out := make([]Sample, s.Ring().Cap())
	n, _ := s.Ring().Since(0, out)
	if n < 5 {
		t.Fatalf("only %d samples in 100 ms at 1 kHz", n)
	}
	for i := 1; i < n; i++ {
		if out[i].T <= out[i-1].T {
			t.Fatalf("timestamps not increasing at %d: %d then %d", i, out[i-1].T, out[i].T)
		}
	}
	st := s.Stats()
	if st.Samples+st.MissedDeadlines < uint64(n) {
		t.Fatalf("stats %+v inconsistent with %d stored", st, n)
	}
}
