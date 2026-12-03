package collector

import (
	"sync"
	"unicode/utf8"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// NetIOCollector collects per-interface network byte and packet counters and
// exposes them as Prometheus counters labeled by interface name, transport
// technology (ethernet/infiniband/roce/efa), and direction (rx/tx).
//
// Since O7 each interface's label pairs are built once, when the interface
// is first seen or its transport changes, and kept while it stays present.
type NetIOCollector struct {
	provider    netio.NetworkStatsProvider
	include     []string
	bytesDesc   *prometheus.Desc
	packetsDesc *prometheus.Desc

	mu     sync.Mutex
	labels map[string]*ifaceLabels // by the interface's raw name
	gen    uint64
}

// ifaceLabels are one interface's label pairs for rx and tx; the bytes and
// packets series share them (same label names).
type ifaceLabels struct {
	transport string
	rx, tx    []*dto.LabelPair
	gen       uint64 // the last scrape that saw the interface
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
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.labels == nil {
		c.labels = make(map[string]*ifaceLabels, len(stats))
	}
	c.gen++
	for _, s := range stats {
		l := c.labels[s.Name]
		if l == nil || l.transport != s.Transport {
			name := labelSafe(s.Name)
			l = &ifaceLabels{
				transport: s.Transport,
				rx:        labelPairs(c.bytesDesc, name, s.Transport, "rx"),
				tx:        labelPairs(c.bytesDesc, name, s.Transport, "tx"),
			}
			c.labels[s.Name] = l
		}
		l.gen = c.gen
		ch <- counter(c.bytesDesc, l.rx, float64(s.RxBytes))
		ch <- counter(c.bytesDesc, l.tx, float64(s.TxBytes))
		ch <- counter(c.packetsDesc, l.rx, float64(s.RxPackets))
		ch <- counter(c.packetsDesc, l.tx, float64(s.TxPackets))
	}
	// Forget interfaces that are gone, so churning names (veth, containers)
	// don't pile up.
	if len(c.labels) > len(stats) {
		for k, l := range c.labels {
			if l.gen != c.gen {
				delete(c.labels, k)
			}
		}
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
