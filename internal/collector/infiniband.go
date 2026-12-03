//go:build linux && infiniband

package collector

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// InfinibandCollector scrapes per-port counters from the InfiniBand sysfs tree.
// It reads /sys/class/infiniband/<hca>/ports/<port>/counters/.
//
// All metrics are Prometheus Counters (cumulative, monotonically increasing).
// OFED encodes port_*_data values in 4-byte units; this collector multiplies by 4.
//
// Since O4 the collector finds its ports once and keeps the nine counter files
// of each port open, reading each from offset 0 on every scrape, instead of
// listing three directory levels and opening every file on every scrape. It
// looks for ports again every RescanInterval, and on the scrape after any read
// failed. A port whose read fails is dropped at once (TESTING I06); a port that
// appears is found on the next rescan (I07).
type InfinibandCollector struct {
	sysfsPath  string
	bytesDesc  *prometheus.Desc
	pktsDesc   *prometheus.Desc
	errorsDesc *prometheus.Desc

	// RescanInterval is how often the collector looks for added or removed
	// ports even when every read succeeds. Zero or less means every scrape.
	RescanInterval time.Duration

	mu       sync.Mutex
	ports    []*ibPort
	scanned  bool
	rescan   bool
	lastScan time.Time
	now      func() time.Time
	open     func(path string) (counterFile, error)
	buf      [32]byte
}

// DefaultIBRescanInterval is the RescanInterval of a new collector.
const DefaultIBRescanInterval = 30 * time.Second

type ibKind uint8

const (
	ibBytes ibKind = iota
	ibPackets
	ibErrors
)

// ibCounters lists the counter files the collector reads, with the series each
// one feeds. label is the direction for bytes and packets and the error type
// for errors (the file name with '_' replaced by '.', precomputed).
var ibCounters = [...]struct {
	file  string
	kind  ibKind
	label string
}{
	{"link_downed", ibErrors, "link.downed"},
	{"link_error_recovery", ibErrors, "link.error.recovery"},
	{"port_rcv_data", ibBytes, "rx"},
	{"port_rcv_errors", ibErrors, "port.rcv.errors"},
	{"port_rcv_packets", ibPackets, "rx"},
	{"port_xmit_data", ibBytes, "tx"},
	{"port_xmit_discards", ibErrors, "port.xmit.discards"},
	{"port_xmit_packets", ibPackets, "tx"},
	{"symbol_error", ibErrors, "symbol.error"},
}

// counterFile is an open counter file. Tests replace it to make reads fail.
type counterFile interface {
	io.ReaderAt
	io.Closer
}

type ibPort struct {
	device, port string
	dir          string // .../<device>/ports/<port>/counters
	files        [len(ibCounters)]counterFile
	labels       [len(ibCounters)][]*dto.LabelPair // built when the port is found (O7)
}

func (p *ibPort) close() {
	for i, f := range p.files {
		if f != nil {
			f.Close()
			p.files[i] = nil
		}
	}
}

// NewInfinibandCollector creates an InfinibandCollector rooted at sysfsPath
// (normally /sys/class/infiniband). If the path does not exist at startup, the
// agent exits loudly — a missing sysfs path means the IB driver is not loaded.
func NewInfinibandCollector(sysfsPath string) *InfinibandCollector {
	if _, err := os.Stat(sysfsPath); err != nil {
		log.Fatalf("infiniband: sysfs path %q not found; is the IB driver loaded? (%v)", sysfsPath, err)
	}
	return &InfinibandCollector{
		sysfsPath: sysfsPath,
		bytesDesc: prometheus.NewDesc(
			"ml_ib_port_data_bytes_total",
			"Total data bytes transferred on an InfiniBand port (OFED 4-byte units × 4).",
			[]string{"device", "port", "direction"}, nil,
		),
		pktsDesc: prometheus.NewDesc(
			"ml_ib_port_packets_total",
			"Total packets transferred on an InfiniBand port.",
			[]string{"device", "port", "direction"}, nil,
		),
		errorsDesc: prometheus.NewDesc(
			"ml_ib_port_errors_total",
			"Total errors on an InfiniBand port.",
			[]string{"device", "port", "type"}, nil,
		),
		RescanInterval: DefaultIBRescanInterval,
		now:            time.Now,
		open:           openCounterFile,
	}
}

func openCounterFile(path string) (counterFile, error) { return os.Open(path) }

func (c *InfinibandCollector) Name() string { return "infiniband" }

func (c *InfinibandCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.bytesDesc
	ch <- c.pktsDesc
	ch <- c.errorsDesc
}

func (c *InfinibandCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if !c.scanned || c.rescan || now.Sub(c.lastScan) >= c.RescanInterval {
		c.scan()
		c.scanned, c.rescan, c.lastScan = true, false, now
	}

	kept := c.ports[:0]
	for _, p := range c.ports {
		if c.collectPort(ch, p) {
			kept = append(kept, p)
			continue
		}
		// The port's files no longer read (device removed, driver reset):
		// drop it now and look for ports again on the next scrape.
		p.close()
		c.rescan = true
	}
	for i := len(kept); i < len(c.ports); i++ {
		c.ports[i] = nil
	}
	c.ports = kept
}

// desc is the series a counter of kind k feeds.
func (c *InfinibandCollector) desc(k ibKind) *prometheus.Desc {
	switch k {
	case ibBytes:
		return c.bytesDesc
	case ibPackets:
		return c.pktsDesc
	}
	return c.errorsDesc
}

// collectPort reads every open counter file of p and emits its series. It
// reports false, having emitted nothing, if any read failed.
func (c *InfinibandCollector) collectPort(ch chan<- prometheus.Metric, p *ibPort) bool {
	var vals [len(ibCounters)]uint64
	var ok [len(ibCounters)]bool
	for i, f := range p.files {
		if f == nil {
			continue // missing or unreadable when opened (I03, I04)
		}
		n, err := f.ReadAt(c.buf[:], 0)
		if err != nil && err != io.EOF {
			return false
		}
		if n == len(c.buf) {
			continue // longer than any uint64 counter: not a counter (I05)
		}
		vals[i], ok[i] = parseCounter(c.buf[:n])
	}
	for i, k := range ibCounters {
		if !ok[i] {
			continue // empty or not a number (I05)
		}
		v := float64(vals[i])
		if k.kind == ibBytes {
			v *= 4 // float math: val*4 in uint64 wraps above 2^62 (I02).
		}
		ch <- counter(c.desc(k.kind), p.labels[i], v)
	}
	return true
}

// scan lists <sysfs>/<device>/ports/<port>, keeps the ports it already has
// open, opens the counter files of new ports (and any file of a kept port
// that was missing before), and closes ports that are gone.
func (c *InfinibandCollector) scan() {
	old := make(map[[2]string]*ibPort, len(c.ports))
	for _, p := range c.ports {
		old[[2]string{p.device, p.port}] = p
	}
	var ports []*ibPort

	devices, err := os.ReadDir(c.sysfsPath)
	if err == nil {
		for _, dev := range devices {
			if !dev.IsDir() && dev.Type()&os.ModeSymlink == 0 {
				continue
			}
			device := dev.Name()
			portsPath := filepath.Join(c.sysfsPath, device, "ports")
			entries, err := os.ReadDir(portsPath)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
					continue
				}
				key := [2]string{device, e.Name()}
				p := old[key]
				if p != nil {
					delete(old, key)
				} else {
					p = &ibPort{
						device: device,
						port:   e.Name(),
						dir:    filepath.Join(portsPath, e.Name(), "counters"),
					}
					for i, k := range ibCounters {
						p.labels[i] = labelPairs(c.desc(k.kind), labelSafe(device), labelSafe(p.port), k.label)
					}
				}
				open := 0
				for i, k := range ibCounters {
					if p.files[i] == nil {
						if f, err := c.open(filepath.Join(p.dir, k.file)); err == nil {
							p.files[i] = f
						}
					}
					if p.files[i] != nil {
						open++
					}
				}
				if open == 0 {
					continue // no counters directory (yet)
				}
				ports = append(ports, p)
			}
		}
	}
	for _, p := range old {
		p.close()
	}
	c.ports = ports
}

// parseCounter parses a sysfs counter: optional surrounding spaces, tabs and
// newlines around a decimal uint64. It reports false for an empty value, any
// other byte, or a value that overflows uint64.
func parseCounter(b []byte) (uint64, bool) {
	for len(b) > 0 && isCounterSpace(b[0]) {
		b = b[1:]
	}
	for len(b) > 0 && isCounterSpace(b[len(b)-1]) {
		b = b[:len(b)-1]
	}
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		d := uint64(ch - '0')
		if v > (^uint64(0)-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func isCounterSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
