//go:build linux && nvlink

package collector

import (
	"log"
	"time"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// fieldInfo maps a DCGM field ID to a human-readable link index and direction.
type fieldInfo struct {
	linkIdx   int
	direction string
	dir       int // 0 tx, 1 rx: the index into nvlinkLabels
}

// nvlinkLabels are one GPU's label pairs by link and direction (O7).
type nvlinkLabels [nvlinkMaxLinks][2][]*dto.LabelPair

// nvlinkMaxLinks is the most NVLink links a GPU has (H100 SXM: 18; A100: 12).
const nvlinkMaxLinks = 18

// nvlinkAllFields is the combined TX+RX field list passed to FieldGroupCreate:
// links L0–L17 in both directions. Until O6 only L0–L11 were watched, so an
// H100's links 12–17 were never reported.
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
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L12,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L13,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L14,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L15,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L16,
		dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L17,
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
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L12,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L13,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L14,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L15,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L16,
		dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L17,
	}

	nvlinkFieldMeta = make(map[dcgm.Short]fieldInfo, len(txFields)+len(rxFields))
	for i, f := range txFields {
		nvlinkAllFields = append(nvlinkAllFields, f)
		nvlinkFieldMeta[f] = fieldInfo{linkIdx: i, direction: "tx"}
	}
	for i, f := range rxFields {
		nvlinkAllFields = append(nvlinkAllFields, f)
		nvlinkFieldMeta[f] = fieldInfo{linkIdx: i, direction: "rx", dir: 1}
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
//
// Since O6 every link L0–L17 is watched, and the links each GPU actually has
// come from DCGM's link status at start: a link DCGM reports as not
// supported on that GPU is never emitted, whatever value DCGM returns for it.
type NVLinkCollector struct {
	cleanup  func()
	src      dcgmSource
	entities []dcgm.GroupEntityPair
	// links[gpu] has bit i set when the GPU has link i (any state but not
	// supported); bit gpu of listed is set when DCGM's link status listed
	// the GPU at all. For a GPU it didn't list, every link with a real value
	// is emitted, as before O6.
	links  []uint32
	listed uint64
	bwDesc *prometheus.Desc
	// labels holds each known GPU's label pairs, built once at start (O7)
	// and only read afterwards. A GPU not in it gets its labels built on
	// the scrape.
	labels map[uint]*nvlinkLabels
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
	status, err := dcgm.GetNvLinkLinkStatus()
	if err != nil {
		log.Printf("nvlink: reading link status failed: %v; reporting every link that has a value", err)
		status = nil
	}
	c := newNVLinkCollector(dcgmLive{}, entities, status)
	c.cleanup = cleanup
	return c
}

// newNVLinkCollector builds a collector over src without touching DCGM.
// status is DCGM's link status (nil if it gave none).
func newNVLinkCollector(src dcgmSource, entities []dcgm.GroupEntityPair, status []dcgm.NvLinkStatus) *NVLinkCollector {
	links, listed := linkMasks(status)
	c := &NVLinkCollector{src: src, entities: entities, links: links, listed: listed, bwDesc: newNVLinkDesc(),
		labels: make(map[uint]*nvlinkLabels, len(entities))}
	for _, e := range entities {
		l := &nvlinkLabels{}
		for i := 0; i < nvlinkMaxLinks; i++ {
			if !c.hasLink(e.EntityId, i) {
				continue // never emitted, so no labels needed
			}
			l[i][0] = labelPairs(c.bwDesc, idLabel(e.EntityId), idLabels[i], "tx")
			l[i][1] = labelPairs(c.bwDesc, idLabel(e.EntityId), idLabels[i], "rx")
		}
		c.labels[e.EntityId] = l
	}
	return c
}

// linkMasks turns DCGM's link status into one bit mask per GPU ID, and a mask
// of the GPU IDs it listed. NVSwitch links, links past nvlinkMaxLinks and
// GPU IDs past the label table are ignored. masks is nil when status has no
// GPU links.
func linkMasks(status []dcgm.NvLinkStatus) (masks []uint32, listed uint64) {
	for _, l := range status {
		if l.ParentType != dcgm.FE_GPU || l.Index >= nvlinkMaxLinks || l.ParentId >= uint(len(idLabels)) {
			continue
		}
		if masks == nil {
			masks = make([]uint32, len(idLabels))
		}
		listed |= 1 << l.ParentId
		if l.State != dcgm.LS_NOT_SUPPORTED {
			masks[l.ParentId] |= 1 << l.Index
		}
	}
	return masks, listed
}

// hasLink reports whether GPU gpu has link i, as far as DCGM said at start.
// A GPU DCGM didn't list counts as having every link.
func (c *NVLinkCollector) hasLink(gpu uint, i int) bool {
	if gpu >= uint(len(c.links)) || c.listed&(1<<gpu) == 0 {
		return true
	}
	return c.links[gpu]&(1<<uint(i)) != 0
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
		if !ok || !c.hasLink(v.EntityID, meta.linkIdx) {
			continue
		}
		n, ok := dcgmNumber(v)
		if !ok {
			continue
		}
		var lp []*dto.LabelPair
		if l := c.labels[v.EntityID]; l != nil {
			lp = l[meta.linkIdx][meta.dir]
		}
		if lp == nil {
			lp = labelPairs(c.bwDesc, idLabel(v.EntityID), idLabels[meta.linkIdx], meta.direction)
		}
		ch <- gauge(c.bwDesc, lp, n)
	}
}
