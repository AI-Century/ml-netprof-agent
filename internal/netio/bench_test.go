package netio

// Benchmarks B01-B03 and the per-read path (docs/TESTING.md §B). The same
// names, run over the same fixtures, are in rust/benches/hot.rs and in
// bench/upstream (the original agent), so scripts/ci/bench_report.py can
// put the three side by side. Timings from CI runners are relative only.

import (
	"os"
	"path/filepath"
	"testing"
)

// Fixtures returns bench/fixtures, or $NETPROF_BENCH_FIXTURES if set.
func benchFixtures(tb testing.TB) string {
	if d := os.Getenv("NETPROF_BENCH_FIXTURES"); d != "" {
		return d
	}
	d, err := filepath.Abs("../../bench/fixtures")
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

var benchSizes = []string{"small", "large"}

// B01: one read of /proc/net/dev.
func BenchmarkRead(b *testing.B) {
	for _, size := range benchSizes {
		path := filepath.Join(benchFixtures(b), size, "proc", "net", "dev")
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := os.ReadFile(path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// B02: parsing a file already in memory.
func BenchmarkParse(b *testing.B) {
	for _, size := range benchSizes {
		data, err := os.ReadFile(filepath.Join(benchFixtures(b), size, "proc", "net", "dev"))
		if err != nil {
			b.Fatal(err)
		}
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for i := 0; i < b.N; i++ {
				ParseProcNetDev(data, nil)
			}
		})
	}
}

// B03: transport detection for every interface in the file.
func BenchmarkTransport(b *testing.B) {
	for _, size := range benchSizes {
		root := filepath.Join(benchFixtures(b), size)
		data, err := os.ReadFile(filepath.Join(root, "proc", "net", "dev"))
		if err != nil {
			b.Fatal(err)
		}
		stats, _ := ParseProcNetDev(data, nil)
		sys := filepath.Join(root, "sys")
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				for j := range stats {
					stats[j].Transport = DetectTransport(sys, stats[j].Name)
				}
			}
		})
	}
}

// Stats: read + parse + transport, the work behind one sample. This is the
// row compared with the original agent and with Rust.
func BenchmarkStats(b *testing.B) {
	for _, size := range benchSizes {
		root := filepath.Join(benchFixtures(b), size)
		p := NewProcProvider(filepath.Join(root, "proc"), filepath.Join(root, "sys"))
		b.Run(size, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := p.Stats(nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
