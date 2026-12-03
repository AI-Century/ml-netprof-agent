package jsonl

// Benchmark B06 (docs/TESTING.md §B): encoding one sample as JSON lines
// into a reused buffer. Rust twin in rust/benches/hot.rs.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
)

func BenchmarkEncode(b *testing.B) {
	d := os.Getenv("NETPROF_BENCH_FIXTURES")
	if d == "" {
		d, _ = filepath.Abs("../../bench/fixtures")
	}
	for _, size := range []string{"small", "large"} {
		root := filepath.Join(d, size)
		stats, err := netio.NewProcProvider(filepath.Join(root, "proc"), filepath.Join(root, "sys")).Stats(nil)
		if err != nil {
			b.Fatal(err)
		}
		s := &sampler.Sample{Seq: 1, T: 1_000_000_000, Stats: stats}
		buf := make([]byte, 0, 1<<20)
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				buf = AppendSample(buf[:0], 1_764_700_000_000_000_000, s)
			}
		})
	}
}
