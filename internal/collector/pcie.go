//go:build linux && nvlink

package collector

import (
	"log"
	"time"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

var pcieFields = []dcgm.Short{
	dcgm.DCGM_FI_PROF_PCIE_TX_BYTES,
	dcgm.DCGM_FI_PROF_PCIE_RX_BYTES,
}

var pcieFieldDirection = map[dcgm.Short]int{
	dcgm.DCGM_FI_PROF_PCIE_TX_BYTES: 0,
	dcgm.DCGM_FI_PROF_PCIE_RX_BYTES: 1,
}

var pcieDirections = [2]string{"tx", "rx"}

// PCIeCollector collects per-GPU PCIe bandwidth via DCGM profiling fields
// (DCGM_FI_PROF_PCIE_TX/RX_BYTES, field IDs 1009/1010).
// Metrics are Gauges (bytes/s current rate). Shares the DCGM session
// initialised by NVLinkCollector — do not call dcgm.Init again. Reads the
// latest value per GPU and field each scrape, as NVLinkCollector does (O5).
type PCIeCollector struct {
	src      dcgmSource
	entities []dcgm.GroupEntityPair
	// labels holds each known GPU's tx and rx label pairs, built once at
	// start (O7) and only read afterwards.
	labels map[uint]*[2][]*dto.LabelPair
	bwDesc *prometheus.Desc
}

// NewPCIeCollector creates a PCIeCollector using an already-initialised DCGM
// session, refreshing the fields every watchInterval
// (DefaultDCGMWatchInterval if zero). Must be called after dcgm.Init()
// (i.e. after NewNVLinkCollector).
func NewPCIeCollector(watchInterval time.Duration) *PCIeCollector {
	if watchInterval <= 0 {
		watchInterval = DefaultDCGMWatchInterval
	}
	if _, err := watchFields("ml_pcie_bw", pcieFields, watchInterval); err != nil {
		log.Fatalf("pcie: watching PCIe fields failed: %v", err)
	}
	entities, err := gpuEntities()
	if err != nil {
		log.Fatalf("pcie: listing GPUs failed: %v", err)
	}
	return newPCIeCollector(dcgmLive{}, entities)
}

// newPCIeCollector builds a collector over src without touching DCGM.
func newPCIeCollector(src dcgmSource, entities []dcgm.GroupEntityPair) *PCIeCollector {
	c := &PCIeCollector{
		src:      src,
		entities: entities,
		bwDesc: prometheus.NewDesc(
			"ml_pcie_bandwidth_bytes_per_sec",
			"Current PCIe bandwidth in bytes/s per GPU (DCGM profiling field).",
			[]string{"gpu_index", "direction"}, nil,
		),
		labels: make(map[uint]*[2][]*dto.LabelPair, len(entities)),
	}
	for _, e := range entities {
		c.labels[e.EntityId] = &[2][]*dto.LabelPair{
			labelPairs(c.bwDesc, idLabel(e.EntityId), "tx"),
			labelPairs(c.bwDesc, idLabel(e.EntityId), "rx"),
		}
	}
	return c
}

func (c *PCIeCollector) Name() string { return "pcie" }

func (c *PCIeCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.bwDesc
}

func (c *PCIeCollector) Collect(ch chan<- prometheus.Metric) {
	if len(c.entities) == 0 {
		return
	}
	values, err := c.src.Latest(c.entities, pcieFields)
	if err != nil {
		return
	}
	for i := range values {
		v := &values[i]
		dir, ok := pcieFieldDirection[v.FieldID]
		if !ok {
			continue
		}
		n, ok := dcgmNumber(v)
		if !ok {
			continue
		}
		var lp []*dto.LabelPair
		if l := c.labels[v.EntityID]; l != nil {
			lp = l[dir]
		} else {
			lp = labelPairs(c.bwDesc, idLabel(v.EntityID), pcieDirections[dir])
		}
		ch <- gauge(c.bwDesc, lp, n)
	}
}
