// Added in the AI-Century fork (O1): Prometheus metrics about the sampler
// itself, so missed deadlines and gaps show up next to the data.

package sampler

import (
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus"
)

// MetricsCollector exports a Sampler's counts.
type MetricsCollector struct {
	s                                          *Sampler
	samples, missed, readErrors, degraded      *prometheus.Desc
	rate, capacity, lastSample, degradedGapSec *prometheus.Desc
	malformed                                  *prometheus.Desc
	glitches                                   *prometheus.Desc
}

// NewMetricsCollector returns a collector for s.
func NewMetricsCollector(s *Sampler) *MetricsCollector {
	d := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, nil, nil)
	}
	return &MetricsCollector{
		s:              s,
		samples:        d("ml_sampler_samples_total", "Samples read and stored in the ring buffer."),
		missed:         d("ml_sampler_missed_deadlines_total", "Sampling deadlines whose whole period passed without a read starting."),
		readErrors:     d("ml_sampler_read_errors_total", "Counter reads that failed; nothing was stored for them."),
		degraded:       d("ml_sampler_degraded_gaps_total", "Gaps between consecutive stored samples longer than the degraded-gap threshold."),
		rate:           d("ml_sampler_rate_hz", "Configured sampling rate."),
		capacity:       d("ml_sampler_buffer_capacity_samples", "Number of samples the ring buffer holds."),
		lastSample:     d("ml_sampler_last_sample_monotonic_seconds", "Monotonic timestamp of the newest stored sample (CLOCK_MONOTONIC on Linux)."),
		degradedGapSec: d("ml_sampler_degraded_gap_threshold_seconds", "Gap length above which a gap counts as degraded."),
		malformed:      d("ml_net_malformed_lines_total", "Lines of /proc/net/dev rejected as malformed; the interface on that line was left out of that sample."),
		glitches: prometheus.NewDesc("ml_net_counter_glitches_total",
			"Byte counter steps faster than the interface's link speed (O9); the raw values are kept. Only interfaces with a glitch have a series.",
			[]string{"interface", "direction"}, nil),
	}
}

// Name implements collector.Collector.
func (c *MetricsCollector) Name() string { return "sampler" }

// Describe implements prometheus.Collector.
func (c *MetricsCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.samples, c.missed, c.readErrors, c.degraded, c.rate, c.capacity, c.lastSample, c.degradedGapSec, c.malformed, c.glitches} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *MetricsCollector) Collect(ch chan<- prometheus.Metric) {
	st := c.s.Stats()
	counter := func(d *prometheus.Desc, v uint64) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v))
	}
	gauge := func(d *prometheus.Desc, v float64) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v)
	}
	counter(c.samples, st.Samples)
	counter(c.missed, st.MissedDeadlines)
	counter(c.readErrors, st.ReadErrors)
	counter(c.degraded, st.DegradedGaps)
	gauge(c.rate, c.s.rateHz)
	gauge(c.capacity, float64(c.s.ring.Cap()))
	gauge(c.degradedGapSec, float64(c.s.degradedGap)/1e9)
	if m, ok := c.s.src.(netio.MalformedCounter); ok {
		counter(c.malformed, m.Malformed())
	}
	if st.LastSampleT != 0 {
		gauge(c.lastSample, float64(st.LastSampleT)/1e9)
	}
	for _, g := range c.s.GlitchCounts() {
		name := netio.LabelSafe(g.Name)
		if g.Rx > 0 {
			ch <- prometheus.MustNewConstMetric(c.glitches, prometheus.CounterValue, float64(g.Rx), name, "rx")
		}
		if g.Tx > 0 {
			ch <- prometheus.MustNewConstMetric(c.glitches, prometheus.CounterValue, float64(g.Tx), name, "tx")
		}
	}
}
