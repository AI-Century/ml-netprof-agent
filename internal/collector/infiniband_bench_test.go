//go:build linux && infiniband

package collector

// Benchmark B07 (docs/TESTING.md §B): one InfiniBand scrape over a fake
// /sys/class/infiniband with 2 HCAs x 2 ports (bench/fixtures/ib).

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func BenchmarkIBCollect(b *testing.B) {
	d := os.Getenv("NETPROF_BENCH_FIXTURES")
	if d == "" {
		d, _ = filepath.Abs("../../bench/fixtures")
	}
	c := NewInfinibandCollector(filepath.Join(d, "ib"))
	ch := make(chan prometheus.Metric, 1024)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c.Collect(ch)
		for len(ch) > 0 {
			<-ch
		}
	}
}
