// Added in the AI-Century fork (O1, O8): a fixed-rate sampler that reads NIC
// counters on its own clock, independent of the Prometheus scrape interval.
//
// The original agent read counters only when Prometheus scraped (every 15 s
// by default), so sub-second bursts were invisible. Here a goroutine locked
// to its OS thread wakes on absolute monotonic deadlines (start + k*period),
// reads the counters, stamps the sample with the monotonic time (O8) and
// stores it in a preallocated Ring. Readers never block the sampler for
// longer than a copy.
//
// Deadlines that pass without a sample are counted, not hidden. When the
// sampler wakes a full period or more late it skips ahead to the current
// slot rather than bursting to catch up, and gaps between samples longer
// than DegradedGap are counted as degraded.

package sampler

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

// MaxRateHz is the highest rate New accepts.
const MaxRateHz = 10000

// MaxBufferSamples caps the ring's capacity (rate_hz × buffer_seconds).
const MaxBufferSamples = 10_000_000

// DefaultDegradedGap is the gap between consecutive samples above which the
// stream is flagged as degraded.
const DefaultDegradedGap = 150 * time.Millisecond

// Config sets up a Sampler.
type Config struct {
	// RateHz is the sampling rate, in (0, MaxRateHz].
	RateHz float64
	// BufferSeconds is how many seconds of samples the ring holds at RateHz.
	BufferSeconds float64
	// Include is passed to the provider on every read; empty means all
	// non-loopback interfaces.
	Include []string
	// DegradedGap overrides DefaultDegradedGap when non-zero.
	DegradedGap time.Duration
	// WallNs returns wall-clock time in Unix nanoseconds. It is read once,
	// at the same moment as the monotonic origin. Nil means time.Now.
	// Replay mode sets it to a fixed value.
	WallNs func() int64
}

// Stats are the sampler's running counts.
type Stats struct {
	Samples         uint64 // successful reads stored in the ring
	MissedDeadlines uint64 // deadlines that passed with no read started
	ReadErrors      uint64 // reads that returned an error (nothing stored)
	DegradedGaps    uint64 // gaps between stored samples longer than DegradedGap
	LastSampleT     int64  // monotonic ns of the newest stored sample, 0 if none
}

// Sampler reads a NetworkStatsProvider at a fixed rate into a Ring.
type Sampler struct {
	src         netio.NetworkStatsProvider
	include     []string
	clock       Clock
	rateHz      float64
	period      int64
	degradedGap int64
	ring        *Ring

	samples, missed, readErrors, degraded atomic.Uint64
	lastT                                 atomic.Int64
	running                               atomic.Bool

	originMono atomic.Int64
	originWall atomic.Pointer[time.Time]
	wallNs     func() int64
	probe      []netio.InterfaceStat
	buf        []netio.InterfaceStat // reused per read when src is a netio.StatsIntoer (O2)

	// Counter glitches (O9, glitch.go).
	gbuf    []netio.Glitch
	gmu     sync.Mutex
	gcounts map[string]*[2]uint64
	gq      []GlitchEvent
	gqOn    bool
}

// New builds a Sampler on the system clock. It reads src once to size the
// ring's per-sample interface storage; that first read's error is returned.
func New(src netio.NetworkStatsProvider, cfg Config) (*Sampler, error) {
	return newWithClock(src, cfg, SystemClock{})
}

// NewWithClock builds a Sampler on the given clock (replay mode and tests).
func NewWithClock(src netio.NetworkStatsProvider, cfg Config, clock Clock) (*Sampler, error) {
	return newWithClock(src, cfg, clock)
}

// ValidateConfig checks the sampling rate and buffer length (docs/CONTRACT.md
// §3): rate_hz in (0, MaxRateHz], buffer_seconds > 0, NaN rejected.
func ValidateConfig(rateHz, bufferSeconds float64) error {
	if !(rateHz > 0 && rateHz <= MaxRateHz) {
		return fmt.Errorf("sampler: rate_hz %v out of range (0, %d]", rateHz, MaxRateHz)
	}
	if !(bufferSeconds > 0) {
		return fmt.Errorf("sampler: buffer_seconds %v must be > 0", bufferSeconds)
	}
	if rateHz*bufferSeconds > MaxBufferSamples {
		return fmt.Errorf("sampler: rate_hz × buffer_seconds = %v samples, more than the %d the ring may hold", rateHz*bufferSeconds, MaxBufferSamples)
	}
	return nil
}

func newWithClock(src netio.NetworkStatsProvider, cfg Config, clock Clock) (*Sampler, error) {
	if err := ValidateConfig(cfg.RateHz, cfg.BufferSeconds); err != nil {
		return nil, err
	}
	period := int64(float64(time.Second) / cfg.RateHz)
	if period < 1 {
		return nil, errors.New("sampler: period rounds to zero")
	}
	probe, err := src.Stats(cfg.Include)
	if err != nil {
		return nil, fmt.Errorf("sampler: first read: %w", err)
	}
	gap := cfg.DegradedGap
	if gap == 0 {
		gap = DefaultDegradedGap
	}
	capacity := int(cfg.RateHz*cfg.BufferSeconds + 0.5)
	// Leave headroom for interfaces that appear after start (VFs, tunnels).
	ifaces := len(probe) + 4
	wallNs := cfg.WallNs
	if wallNs == nil {
		wallNs = func() int64 { return time.Now().UnixNano() }
	}
	return &Sampler{
		wallNs:      wallNs,
		probe:       append([]netio.InterfaceStat(nil), probe...),
		src:         src,
		include:     cfg.Include,
		clock:       clock,
		rateHz:      cfg.RateHz,
		period:      period,
		degradedGap: int64(gap),
		ring:        NewRing(capacity, ifaces),
	}, nil
}

// Ring returns the buffer the sampler writes.
func (s *Sampler) Ring() *Ring { return s.ring }

// RateHz returns the configured rate.
func (s *Sampler) RateHz() float64 { return s.rateHz }

// Period returns the sampling period.
func (s *Sampler) Period() time.Duration { return time.Duration(s.period) }

// Origin returns the monotonic time (ns) and wall-clock time read back to
// back when Run started, for converting sample timestamps to wall time.
// Both are zero before Run starts.
func (s *Sampler) Origin() (mono int64, wall time.Time) {
	if w := s.originWall.Load(); w != nil {
		return s.originMono.Load(), *w
	}
	return 0, time.Time{}
}

// Probe returns the interfaces seen by the first read in New (the
// interfaces present at start).
func (s *Sampler) Probe() []netio.InterfaceStat { return s.probe }

// Source returns the provider the sampler reads.
func (s *Sampler) Source() netio.NetworkStatsProvider { return s.src }

// Stats returns a snapshot of the running counts.
func (s *Sampler) Stats() Stats {
	return Stats{
		Samples:         s.samples.Load(),
		MissedDeadlines: s.missed.Load(),
		ReadErrors:      s.readErrors.Load(),
		DegradedGaps:    s.degraded.Load(),
		LastSampleT:     s.lastT.Load(),
	}
}

// Run samples until ctx is cancelled. It returns within one period of the
// cancellation. Run must be called at most once.
func (s *Sampler) Run(ctx context.Context) {
	if !s.running.CompareAndSwap(false, true) {
		panic("sampler: Run called twice")
	}
	// Keep the loop on one OS thread so its sleeps and wakeups are not
	// migrated between threads by the scheduler.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	start := s.clock.Now()
	wall := time.Unix(0, s.wallNs())
	s.originMono.Store(start)
	s.originWall.Store(&wall)

	var k int64
	var haveLast bool
	var lastT int64
	for ctx.Err() == nil {
		deadline := start + k*s.period
		s.clock.SleepUntil(deadline)
		now := s.clock.Now()
		// A slot is missed when its whole period [deadline, deadline+period)
		// passes without a read starting. Skip ahead to the slot that
		// contains now instead of reading several times to catch up.
		if late := now - deadline; late >= s.period {
			skip := late / s.period
			s.missed.Add(uint64(skip))
			k += skip
		}
		k++

		stats, err := s.read(now)
		end := s.clock.Now()
		if err != nil {
			s.readErrors.Add(1)
			continue
		}
		// Glitches are counted and queued before the sample is pushed, so a
		// writer that sees the sample also sees its glitches.
		if gs, ok := s.src.(GlitchSource); ok {
			if s.gbuf = gs.TakeGlitches(s.gbuf[:0]); len(s.gbuf) > 0 {
				s.recordGlitches(now, s.gbuf)
			}
		}
		if haveLast && now-lastT > s.degradedGap {
			s.degraded.Add(1)
		}
		haveLast, lastT = true, now
		s.ring.Push(now, end-now, stats)
		s.lastT.Store(now)
		s.samples.Add(1)
	}
}

// read takes one reading, stamped now, from the source, into the sampler's
// own slice when the source can fill one. Ring.Push copies it, so reusing it
// is safe. A GlitchSource also checks the counters against link speed (O9).
func (s *Sampler) read(now int64) ([]netio.InterfaceStat, error) {
	if gs, ok := s.src.(GlitchSource); ok {
		stats, err := gs.StatsAt(now, s.include, s.buf)
		if cap(stats) > cap(s.buf) {
			s.buf = stats[:0]
		}
		return stats, err
	}
	if si, ok := s.src.(netio.StatsIntoer); ok {
		stats, err := si.StatsInto(s.include, s.buf)
		if cap(stats) > cap(s.buf) {
			s.buf = stats[:0]
		}
		return stats, err
	}
	return s.src.Stats(s.include)
}

// LatestProvider serves the newest sample in a Ring through the
// netio.NetworkStatsProvider interface, so the existing NetIOCollector
// exports buffered samples instead of reading the OS on each scrape.
type LatestProvider struct {
	ring *Ring
}

// ErrNoSample is returned by LatestProvider.Stats before the first sample.
var ErrNoSample = errors.New("sampler: no sample yet")

// NewLatestProvider returns a provider reading the newest sample of r.
func NewLatestProvider(r *Ring) *LatestProvider { return &LatestProvider{ring: r} }

// Stats returns a copy of the newest sample's counters. The include list is
// ignored: the sampler already applied its own when it read the counters.
func (p *LatestProvider) Stats(_ []string) ([]netio.InterfaceStat, error) {
	var s Sample
	if !p.ring.Latest(&s) {
		return nil, ErrNoSample
	}
	return s.Stats, nil
}
