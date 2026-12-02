//go:build linux && nvlink

package collector

import (
	"log"
	"time"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
)

// fieldInfo maps a DCGM field ID to a human-readable link index and direction.
type fieldInfo struct {
	linkIdx   int
	direction string
}

// nvlinkAllFields is the combined TX+RX field list passed to FieldGroupCreate.
// A100 SXM has 12 NVLink links (L0–L11).
var nvlinkAllFields []dcgm.Short

// nvlinkFieldMeta maps each field ID to its link index and direction label.
var nvlinkFieldMeta map[dcgm.Short]fieldInfo

func init() {
	txFields := []dcgm.Short{
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L0,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L1,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L2,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L3,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L4,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L5,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L6,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L7,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L8,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L9,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L10,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L11,
	}
	rxFields := []dcgm.Short{
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L0,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L1,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L2,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L3,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L4,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L5,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L6,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L7,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L8,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L9,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L10,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L11,
	}

	nvlinkFieldMeta = make(map[dcgm.Short]fieldInfo, len(txFields)+len(rxFields))
	for i, f := range txFields {
		nvlinkAllFields = append(nvlinkAllFields, f)
		nvlinkFieldMeta[f] = fieldInfo{linkIdx: i, direction: "tx"}
	}
	for i, f := range rxFields {
		nvlinkAllFields = append(nvlinkAllFields, f)
		nvlinkFieldMeta[f] = fieldInfo{linkIdx: i, direction: "rx"}
	}
}

// NVLinkCollector collects per-GPU per-link NVLink bandwidth via DCGM.
// Metrics are Gauges (current KB/s) — DCGM bandwidth fields are rates, not
// cumulative counters. Requires CGO_ENABLED=1 and libdcgm.so.4 at runtime.
//
// Since O5 each scrape asks DCGM for the latest value of each field on each
// GPU in one call, and DCGM refreshes the fields at an explicit interval
// (nvlink.watch_interval_ms, default 1 s) keeping only the newest samples.
// Before, each scrape pulled DCGM's sample buffer with GetValuesSince and
// deduplicated it in a new map, and the fields were refreshed at the
// library's default of every 30 s.
type NVLinkCollector struct {
	cleanup  func()
	src      dcgmSource
	entities []dcgm.GroupEntityPair
	bwDesc   *prometheus.Desc
}

func newNVLinkDesc() *prometheus.Desc {
	return prometheus.NewDesc(
		"ml_nvlink_bandwidth_kbps",
		"Current NVLink bandwidth in KB/s per GPU per link (DCGM rate metric).",
		[]string{"gpu_index", "link_index", "direction"}, nil,
	)
}

// NewNVLinkCollector initialises DCGM and registers NVLink bandwidth watches
// refreshed every watchInterval (DefaultDCGMWatchInterval if zero). If DCGM
// init fails the agent exits loudly — missing DCGM means the binary variant
// was wrong for this node. A GPU without NVLink gives a collector that
// emits nothing.
//
// hostengine: empty → embedded mode; "host:port" → standalone TCP connection.
func NewNVLinkCollector(hostengine string, watchInterval time.Duration) *NVLinkCollector {
	var (
		cleanup func()
		err     error
	)
	if hostengine == "" {
		cleanup, err = dcgm.Init(dcgm.Embedded)
	} else {
		// Standalone TCP: args are address and "0" (0 = not a unix socket).
		cleanup, err = dcgm.Init(dcgm.Standalone, hostengine, "0")
	}
	if err != nil {
		log.Fatalf("nvlink: DCGM init failed: %v; is dcgm-hostengine running?", err)
	}
	if watchInterval <= 0 {
		watchInterval = DefaultDCGMWatchInterval
	}

	if _, err := watchFields("ml_nvlink_bw", nvlinkAllFields, watchInterval); err != nil {
		// Do NOT call cleanup() — the DCGM session must stay alive for PCIeCollector.
		// Keep a collector that holds cleanup so it runs on agent shutdown.
		log.Printf("nvlink: watching NVLink fields failed: %v — NVLink not available on this GPU, skipping NVLink metrics", err)
		return &NVLinkCollector{cleanup: cleanup, bwDesc: newNVLinkDesc()}
	}
	entities, err := gpuEntities()
	if err != nil {
		cleanup()
		log.Fatalf("nvlink: listing GPUs failed: %v", err)
	}
	c := newNVLinkCollector(dcgmLive{}, entities)
	c.cleanup = cleanup
	return c
}

// newNVLinkCollector builds a collector over src without touching DCGM.
func newNVLinkCollector(src dcgmSource, entities []dcgm.GroupEntityPair) *NVLinkCollector {
	return &NVLinkCollector{src: src, entities: entities, bwDesc: newNVLinkDesc()}
}

// Close releases the DCGM connection. Defer this in main() after construction.
func (c *NVLinkCollector) Close() {
	if c.cleanup != nil {
		c.cleanup()
	}
}

func (c *NVLinkCollector) Name() string { return "nvlink" }

func (c *NVLinkCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.bwDesc
}

func (c *NVLinkCollector) Collect(ch chan<- prometheus.Metric) {
	if c.src == nil || len(c.entities) == 0 {
		return
	}
	values, err := c.src.Latest(c.entities, nvlinkAllFields)
	if err != nil {
		return
	}
	for i := range values {
		v := &values[i]
		meta, ok := nvlinkFieldMeta[v.FieldID]
		if !ok {
			continue
		}
		n, ok := dcgmNumber(v)
		if !ok {
			continue
		}
		ch <- prometheus.MustNewConstMetric(
			c.bwDesc, prometheus.GaugeValue, n,
			idLabel(v.EntityID), idLabels[meta.linkIdx], meta.direction,
		)
	}
}
