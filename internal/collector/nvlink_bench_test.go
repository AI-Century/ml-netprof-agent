//go:build linux && nvlink

package collector

import (
	"testing"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
)

// An 8-GPU node: every NVLink field and both PCIe fields on each GPU, served
// by a fake source, so these measure the agent's own cost per scrape (B08).
// DCGM's side of the call needs a GPU and is measured on the homelab.
func benchValues(fields []dcgm.Short) []dcgm.FieldValue_v2 {
	var vals []dcgm.FieldValue_v2
	for g := uint(0); g < 8; g++ {
		for i, f := range fields {
			vals = append(vals, intVal(g, f, int64(1000+i)))
		}
	}
	return vals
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
	src := &fakeDCGM{values: benchValues(nvlinkAllFields)}
	benchCollect(b, newNVLinkCollector(src, gpus(0, 1, 2, 3, 4, 5, 6, 7)))
}

func BenchmarkPCIeCollect(b *testing.B) {
	src := &fakeDCGM{values: benchValues(pcieFields)}
	benchCollect(b, newPCIeCollector(src, gpus(0, 1, 2, 3, 4, 5, 6, 7)))
}
