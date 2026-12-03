package collector

import (
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// series is one Prometheus series whose labels were built once (O7). Each
// scrape sends a new series value carrying the shared, already sorted label
// pairs, instead of prometheus.MustNewConstMetric, which validates the label
// values and builds a fresh dto.Metric, label pair slice and string pointers
// for every series on every scrape (about 13 allocations each). The registry
// treats Write's label pairs as read-only, so sharing them is safe.
type series struct {
	desc    *prometheus.Desc
	labels  []*dto.LabelPair
	value   float64
	counter bool
}

func (s *series) Desc() *prometheus.Desc { return s.desc }

func (s *series) Write(out *dto.Metric) error {
	out.Label = s.labels
	if s.counter {
		out.Counter = &dto.Counter{Value: &s.value}
	} else {
		out.Gauge = &dto.Gauge{Value: &s.value}
	}
	return nil
}

// labelPairs builds desc's sorted label pairs for values, once. values must
// be valid UTF-8 and match desc's variable labels in number and order.
func labelPairs(desc *prometheus.Desc, values ...string) []*dto.LabelPair {
	return prometheus.MakeLabelPairs(desc, values)
}

func counter(desc *prometheus.Desc, labels []*dto.LabelPair, v float64) prometheus.Metric {
	return &series{desc: desc, labels: labels, value: v, counter: true}
}

func gauge(desc *prometheus.Desc, labels []*dto.LabelPair, v float64) prometheus.Metric {
	return &series{desc: desc, labels: labels, value: v}
}
