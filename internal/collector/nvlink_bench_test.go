//go:build linux && nvlink

package collector

import (
	"testing"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
)

// An 8-GPU node served by a fake source, so these measure the agent's own
// cost per scrape (B09). DCGM's side of the call needs a GPU and is measured
// on the homelab. NVLinkCollect is an A100 node: 12 links, so DCGM returns
// "not supported" for the fields of links 12-17, which O6 also watches.
// NVLinkCollectH100 has all 18 links.
func benchValues(fields []dcgm.Short, links int) []dcgm.FieldValue_v2 {
	var vals []dcgm.FieldValue_v2
	for g := uint(0); g < 8; g++ {
		for i, f := range fields {
			n := int64(1000 + i)
			if m, ok := nvlinkFieldMeta[f]; ok && m.linkIdx >= links {
				n = dcgm.DCGM_FT_INT64_NOT_SUPPORTED
			}
			vals = append(vals, intVal(g, f, n))
		}
	}
	return vals
}

func benchStatus(links int) []dcgm.NvLinkStatus {
	var st []dcgm.NvLinkStatus
	for g := uint(0); g < 8; g++ {
		for i := uint(0); i < nvlinkMaxLinks; i++ {
			s := dcgm.LS_UP
			if int(i) >= links {
				s = dcgm.LS_NOT_SUPPORTED
			}
			st = append(st, dcgm.NvLinkStatus{ParentId: g, ParentType: dcgm.FE_GPU, State: s, Index: i})
		}
	}
	return st
}

func benchCollect(b *testing.B, c prometheus.Collector) {
	ch := make(chan prometheus.Metric, 1024)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c.Collect(ch)
		for len(ch) > 0 {
			<-ch
		}
	}
}

func BenchmarkNVLinkCollect(b *testing.B) {
	src := &fakeDCGM{values: benchValues(nvlinkAllFields, 12)}
	benchCollect(b, newNVLinkCollector(src, gpus(0, 1, 2, 3, 4, 5, 6, 7), benchStatus(12)))
}

func BenchmarkNVLinkCollectH100(b *testing.B) {
	src := &fakeDCGM{values: benchValues(nvlinkAllFields, nvlinkMaxLinks)}
	benchCollect(b, newNVLinkCollector(src, gpus(0, 1, 2, 3, 4, 5, 6, 7), benchStatus(nvlinkMaxLinks)))
}

func BenchmarkPCIeCollect(b *testing.B) {
	src := &fakeDCGM{values: benchValues(pcieFields, 0)}
	benchCollect(b, newPCIeCollector(src, gpus(0, 1, 2, 3, 4, 5, 6, 7)))
}
