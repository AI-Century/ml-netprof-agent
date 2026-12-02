package sampler

// Benchmarks B04 and B05 (docs/TESTING.md §B); Rust twins in
// rust/benches/hot.rs.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

func benchRoot(tb testing.TB, size string) string {
	d := os.Getenv("NETPROF_BENCH_FIXTURES")
	if d == "" {
		var err error
		if d, err = filepath.Abs("../../bench/fixtures"); err != nil {
			tb.Fatal(err)
		}
	}
	return filepath.Join(d, size)
}

// B04: storing one sample in the ring.
func BenchmarkRingPush(b *testing.B) {
	for _, size := range []string{"small", "large"} {
		root := benchRoot(b, size)
		stats, err := netio.NewProcProvider(filepath.Join(root, "proc"), filepath.Join(root, "sys")).Stats(nil)
		if err != nil {
			b.Fatal(err)
		}
		r := NewRing(256, len(stats)+4)
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				r.Push(int64(i), 0, stats)
			}
		})
	}
}

// B05: one full tick, read + parse + transport + push, as the sampler does
// it between two deadlines.
func BenchmarkTick(b *testing.B) {
	for _, size := range []string{"small", "large"} {
		root := benchRoot(b, size)
		p := netio.NewProcProvider(filepath.Join(root, "proc"), filepath.Join(root, "sys"))
		first, err := p.Stats(nil)
		if err != nil {
			b.Fatal(err)
		}
		r := NewRing(256, len(first)+4)
		var stats []netio.InterfaceStat
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var err error
				if stats, err = p.StatsInto(nil, stats); err != nil {
					b.Fatal(err)
				}
				r.Push(int64(i), 0, stats)
			}
		})
	}
}
