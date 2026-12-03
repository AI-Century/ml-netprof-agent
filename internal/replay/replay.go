// Package replay runs the real sampler, parser and JSONL writer over a
// recorded or synthetic /proc and /sys tree on a fake clock, so the output
// is identical on every run and machine. The conformance harness
// (conformance/run.py) uses it to compare the Go agent and the Rust
// collector byte for byte. Added in the AI-Century fork; the scenario format
// is in conformance/README.md.
package replay

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/jsonl"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"
)

// Scenario is scenario.json. Fields the harness alone reads (description,
// expect) are ignored here.
type Scenario struct {
	RateHz        float64          `json:"rate_hz"`
	BufferSeconds float64          `json:"buffer_seconds"`
	Include       []string         `json:"include"`
	DegradedGapNs int64            `json:"degraded_gap_ns"`
	LateNs        map[string]int64 `json:"late_ns"`
	MonoStartNs   int64            `json:"mono_start_ns"`
	WallOriginNs  int64            `json:"wall_origin_ns"`
	Steps         []string         `json:"steps"`
	// ProbeStep is the step the first read in sampler.New uses (the
	// interfaces present at start). Empty means Steps[0].
	ProbeStep string `json:"probe_step"`
}

// Defaults for fields scenario.json leaves out.
const (
	DefaultBufferSeconds = 30
	DefaultMonoStartNs   = 1_000_000_000
	DefaultWallOriginNs  = 1_764_700_000_000_000_000
)

// Load reads and checks dir/scenario.json.
func Load(dir string) (*Scenario, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "scenario.json"))
	if err != nil {
		return nil, err
	}
	sc := &Scenario{BufferSeconds: DefaultBufferSeconds, MonoStartNs: DefaultMonoStartNs, WallOriginNs: DefaultWallOriginNs}
	if err := json.Unmarshal(raw, sc); err != nil {
		return nil, fmt.Errorf("scenario.json: %w", err)
	}
	if len(sc.Steps) == 0 {
		return nil, fmt.Errorf("scenario.json: no steps")
	}
	return sc, nil
}

// fakeClock meets every deadline exactly unless LateNs says the n-th sleep
// (0-based) woke late.
type fakeClock struct {
	now    int64
	sleeps int
	late   map[string]int64
}

func (c *fakeClock) Now() int64 { return c.now }

func (c *fakeClock) SleepUntil(deadline int64) {
	if deadline > c.now {
		c.now = deadline
	}
	c.now += c.late[strconv.Itoa(c.sleeps)]
	c.sleeps++
}

// source points the provider at step 0 for the probe read in New, then at
// steps 0..n-1 for the sampling reads, and stops the run after the last.
type source struct {
	p      *netio.ProcProvider
	dir    string
	probe  string
	steps  []string
	calls  int
	cancel context.CancelFunc
}

func (s *source) roots(step string) (string, string) {
	d := filepath.Join(s.dir, "steps", step)
	return filepath.Join(d, "proc"), filepath.Join(d, "sys")
}

func (s *source) Stats(include []string) ([]netio.InterfaceStat, error) {
	return s.StatsInto(include, nil)
}

// StatsInto is the path the sampler takes on a real host, so replay runs it.
func (s *source) StatsInto(include []string, dst []netio.InterfaceStat) ([]netio.InterfaceStat, error) {
	step := s.probe
	if s.calls > 0 {
		step = s.steps[s.calls-1]
	}
	s.calls++
	s.p.SetRoots(s.roots(step))
	if s.calls-1 == len(s.steps) {
		s.cancel()
	}
	return s.p.StatsInto(include, dst)
}

// StatsAt steps through the scenario like StatsInto, and checks counters
// against link speed (O9), as on a real host.
func (s *source) StatsAt(t int64, include []string, dst []netio.InterfaceStat) ([]netio.InterfaceStat, error) {
	step := s.probe
	if s.calls > 0 {
		step = s.steps[s.calls-1]
	}
	s.calls++
	s.p.SetRoots(s.roots(step))
	if s.calls-1 == len(s.steps) {
		s.cancel()
	}
	return s.p.StatsAt(t, include, dst)
}

func (s *source) TakeGlitches(dst []netio.Glitch) []netio.Glitch { return s.p.TakeGlitches(dst) }

func (s *source) Malformed() uint64 { return s.p.Malformed() }

// Run replays the scenario in dir, writing JSONL to jsonlPath and, when
// metricsPath is not empty, the /metrics exposition after the last sample.
func Run(dir, jsonlPath, metricsPath, collectorName, version string) error {
	sc, err := Load(dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probe := sc.ProbeStep
	if probe == "" {
		probe = sc.Steps[0]
	}
	src := &source{p: netio.NewProcProvider("", ""), dir: dir, probe: probe, steps: sc.Steps, cancel: cancel}
	clk := &fakeClock{now: sc.MonoStartNs, late: sc.LateNs}
	smp, err := sampler.NewWithClock(src, sampler.Config{
		RateHz:        sc.RateHz,
		BufferSeconds: sc.BufferSeconds,
		Include:       sc.Include,
		DegradedGap:   time.Duration(sc.DegradedGapNs),
		WallNs:        func() int64 { return sc.WallOriginNs },
	}, clk)
	if err != nil {
		return err
	}
	_, sys0 := src.roots(probe)
	si := StartInfo(smp, sys0, collectorName, version)
	si.MonoOrigin, si.WallOrigin = sc.MonoStartNs, sc.WallOriginNs

	smp.EnableGlitchEvents()
	smp.Run(ctx)

	f, err := os.Create(jsonlPath)
	if err != nil {
		return err
	}
	defer f.Close()
	w := jsonl.New(f, 256)
	w.SetGlitchSource(smp.TakeGlitchEvents)
	if err := w.Start(si); err != nil {
		return err
	}
	if _, err := w.Drain(smp.Ring()); err != nil {
		return err
	}
	st := smp.Stats()
	if err := w.End(jsonl.EndInfo{MonoNs: clk.Now(), Samples: st.Samples, Missed: st.MissedDeadlines,
		ReadErrors: st.ReadErrors, Malformed: src.Malformed(), Degraded: st.DegradedGaps}); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if metricsPath == "" {
		return nil
	}
	return WriteMetrics(metricsPath, smp)
}

// StartInfo builds the start line from the sampler's probe read, reading
// link speeds under sysRoot. MonoOrigin and WallOrigin are left for the
// caller, who knows when the sampler started.
func StartInfo(smp *sampler.Sampler, sysRoot, collectorName, version string) jsonl.StartInfo {
	probe := smp.Probe()
	si := jsonl.StartInfo{
		Collector: collectorName, CollectorVersion: version, NetHz: smp.RateHz(),
		LinkMbps: map[string]int64{}, Transport: map[string]string{},
	}
	for _, st := range probe {
		si.Ifaces = append(si.Ifaces, st.Name)
		si.Transport[st.Name] = st.Transport
		if v, ok := netio.LinkSpeedMbps(sysRoot, st.Name); ok {
			si.LinkMbps[st.Name] = v
		}
	}
	return si
}

// WriteMetrics writes the NIC and sampler series as Prometheus text.
func WriteMetrics(path string, smp *sampler.Sampler) error {
	reg := prometheus.NewRegistry()
	reg.MustRegister(sampler.NewMetricsCollector(smp))
	reg.MustRegister(collector.NewNetIOCollector(sampler.NewLatestProvider(smp.Ring()), nil))
	mfs, err := reg.Gather()
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, mf := range mfs {
		if _, err := expfmt.MetricFamilyToText(f, mf); err != nil {
			return err
		}
	}
	return f.Close()
}
