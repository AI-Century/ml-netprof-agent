//go:build linux && nvlink

package collector

import (
	"encoding/binary"
	"math"
	"strconv"
	"time"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
)

// dcgmSource is the part of DCGM the NVLink and PCIe collectors read from.
// The live implementation asks DCGM for the latest cached value of each
// watched field on each GPU (O5); tests replace it with a fake, so the
// collectors' logic runs without a GPU or libdcgm.
type dcgmSource interface {
	// Latest returns at most one value per (entity, field): the newest one
	// DCGM holds. Order is not specified.
	Latest(entities []dcgm.GroupEntityPair, fields []dcgm.Short) ([]dcgm.FieldValue_v2, error)
}

// dcgmLive reads from the DCGM session opened by NewNVLinkCollector.
type dcgmLive struct{}

func (dcgmLive) Latest(entities []dcgm.GroupEntityPair, fields []dcgm.Short) ([]dcgm.FieldValue_v2, error) {
	// flags 0: the cached latest value of each watched field, not a live read.
	return dcgm.EntitiesGetLatestValues(entities, fields, 0)
}

// DefaultDCGMWatchInterval is how often DCGM refreshes the watched NVLink
// and PCIe fields when the config does not say. The library's own default is
// 30 s, which left /metrics serving values up to 30 s old.
const DefaultDCGMWatchInterval = time.Second

// MinDCGMWatchInterval is the shortest refresh DCGM supports for profiling
// fields such as PCIe bytes.
const MinDCGMWatchInterval = 100 * time.Millisecond

// dcgmKeepSamples is how many samples DCGM keeps per field. The collectors
// only ever read the newest, so DCGM needs no history (O5).
const dcgmKeepSamples = 2

// watchFields creates a field group and watches it on every GPU at interval,
// keeping only the newest samples.
func watchFields(name string, fields []dcgm.Short, interval time.Duration) (dcgm.FieldHandle, error) {
	fg, err := dcgm.FieldGroupCreate(name, fields)
	if err != nil {
		return fg, err
	}
	if interval < MinDCGMWatchInterval {
		interval = MinDCGMWatchInterval
	}
	err = dcgm.WatchFieldsWithGroupEx(fg, dcgm.GroupAllGPUs(), interval.Microseconds(), 0, dcgmKeepSamples)
	return fg, err
}

// gpuEntities lists the GPUs DCGM supports, as entities for Latest.
func gpuEntities() ([]dcgm.GroupEntityPair, error) {
	ids, err := dcgm.GetSupportedDevices()
	if err != nil {
		return nil, err
	}
	out := make([]dcgm.GroupEntityPair, len(ids))
	for i, id := range ids {
		out[i] = dcgm.GroupEntityPair{EntityGroupId: dcgm.FE_GPU, EntityId: id}
	}
	return out, nil
}

// dcgmNumber returns a field value as a float64. It reports false when DCGM
// says the read failed, or when the value is one of DCGM's sentinels (blank,
// not found, not supported, not permissioned), which the original collectors
// exported as if they were bandwidth. It takes a pointer and reads Value's
// first 8 bytes directly because FieldValue_v2 is over 4 KB and its Int64
// and Float64 methods copy it.
func dcgmNumber(v *dcgm.FieldValue_v2) (float64, bool) {
	if v.Status != 0 {
		return 0, false
	}
	raw := binary.NativeEndian.Uint64(v.Value[:8])
	switch v.FieldType {
	case dcgm.DCGM_FT_INT64:
		n := int64(raw)
		if n >= dcgm.DCGM_FT_INT64_BLANK {
			return 0, false
		}
		return float64(n), true
	case dcgm.DCGM_FT_DOUBLE:
		f := math.Float64frombits(raw)
		if f >= dcgm.DCGM_FT_FP64_BLANK {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// idLabels holds the decimal label for small entity and link IDs, so the
// collectors do not format one on every scrape.
var idLabels = func() (l [64]string) {
	for i := range l {
		l[i] = strconv.Itoa(i)
	}
	return
}()

func idLabel(id uint) string {
	if id < uint(len(idLabels)) {
		return idLabels[id]
	}
	return strconv.FormatUint(uint64(id), 10)
}
