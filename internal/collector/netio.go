package collector

import (
	"unicode/utf8"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus"
)

// NetIOCollector collects per-interface network byte and packet counters and
// exposes them as Prometheus counters labeled by interface name, transport
// technology (ethernet/infiniband/roce/efa), and direction (rx/tx).
type NetIOCollector struct {
	provider    netio.NetworkStatsProvider
	include     []string
	bytesDesc   *prometheus.Desc
	packetsDesc *prometheus.Desc
}

// NewNetIOCollector creates a NetIOCollector using the given provider.
// includeInterfaces is forwarded to provider.Stats(); empty means all non-loopback.
func NewNetIOCollector(provider netio.NetworkStatsProvider, includeInterfaces []string) *NetIOCollector {
	labels := []string{"interface", "transport", "direction"}
	return &NetIOCollector{
		provider: provider,
		include:  includeInterfaces,
		bytesDesc: prometheus.NewDesc(
			"ml_net_interface_bytes_total",
			"Total bytes transferred on a network interface, labeled by transport technology and direction.",
			labels, nil,
		),
		packetsDesc: prometheus.NewDesc(
			"ml_net_interface_packets_total",
			"Total packets transferred on a network interface, labeled by transport technology and direction.",
			labels, nil,
		),
	}
}

func (c *NetIOCollector) Name() string { return "netio" }

func (c *NetIOCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.bytesDesc
	ch <- c.packetsDesc
}

func (c *NetIOCollector) Collect(ch chan<- prometheus.Metric) {
	stats, err := c.provider.Stats(c.include)
	if err != nil {
		// Emit nothing on error; the Prometheus scrape will show staleness.
		return
	}
	for _, s := range stats {
		s.Name = labelSafe(s.Name)
		ch <- prometheus.MustNewConstMetric(
			c.bytesDesc, prometheus.CounterValue,
			float64(s.RxBytes), s.Name, s.Transport, "rx",
		)
		ch <- prometheus.MustNewConstMetric(
			c.bytesDesc, prometheus.CounterValue,
			float64(s.TxBytes), s.Name, s.Transport, "tx",
		)
		ch <- prometheus.MustNewConstMetric(
			c.packetsDesc, prometheus.CounterValue,
			float64(s.RxPackets), s.Name, s.Transport, "rx",
		)
		ch <- prometheus.MustNewConstMetric(
			c.packetsDesc, prometheus.CounterValue,
			float64(s.TxPackets), s.Name, s.Transport, "tx",
		)
	}
}

// labelSafe makes an interface name a valid Prometheus label value. Linux
// allows any bytes in an interface name except '/', ':', whitespace and NUL,
// and client_golang panics on a label value that is not valid UTF-8, which
// took the whole agent down on every scrape (AI-Century fork fix; see
// docs/CONTRACT.md §6). Each byte that is not part of a valid UTF-8 sequence
// becomes U+FFFD, one per byte, the same rule the Rust collector uses.
func labelSafe(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out := make([]byte, 0, len(s)+8)
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
		} else {
			out = append(out, s[i:i+n]...)
		}
		i += n
	}
	return string(out)
}
