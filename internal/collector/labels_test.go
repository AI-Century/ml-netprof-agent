package collector_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/netio/netiotest"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func bytesWant(lines ...string) *strings.Reader {
	return strings.NewReader("\n# HELP ml_net_interface_bytes_total Total bytes transferred on a network interface, labeled by transport technology and direction.\n" +
		"# TYPE ml_net_interface_bytes_total counter\n" + strings.Join(lines, "\n") + "\n")
}

// M06 (O7): labels are built once per interface and kept while it stays
// present; a transport change or a new interface gets new labels, and an
// interface that goes away is forgotten. Every scrape's output is what the
// original agent printed for the same counters.
func TestM06LabelsFollowInterfaces(t *testing.T) {
	fake := &netiotest.FakeProvider{Results: []netio.InterfaceStat{
		{Name: "eth0", Transport: "ethernet", RxBytes: 1},
	}}
	c := collector.NewNetIOCollector(fake, nil)
	check := func(lines ...string) {
		t.Helper()
		if err := testutil.CollectAndCompare(c, bytesWant(lines...), "ml_net_interface_bytes_total"); err != nil {
			t.Error(err)
		}
	}
	check(`ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="ethernet"} 1`,
		`ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="ethernet"} 0`)

	// Same interface, new value: same labels, new value.
	fake.Results[0].RxBytes = 7
	check(`ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="ethernet"} 7`,
		`ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="ethernet"} 0`)

	// Transport changes (RoCE detected later), and a second interface appears.
	fake.Results = []netio.InterfaceStat{
		{Name: "eth0", Transport: "roce", RxBytes: 8},
		{Name: "ib0", Transport: "infiniband", TxBytes: 3},
	}
	check(`ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="roce"} 8`,
		`ml_net_interface_bytes_total{direction="rx",interface="ib0",transport="infiniband"} 0`,
		`ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="roce"} 0`,
		`ml_net_interface_bytes_total{direction="tx",interface="ib0",transport="infiniband"} 3`)

	// eth0 goes away, then comes back as ethernet.
	fake.Results = fake.Results[1:]
	check(`ml_net_interface_bytes_total{direction="rx",interface="ib0",transport="infiniband"} 0`,
		`ml_net_interface_bytes_total{direction="tx",interface="ib0",transport="infiniband"} 3`)
	fake.Results = append(fake.Results, netio.InterfaceStat{Name: "eth0", Transport: "ethernet", RxBytes: 9})
	check(`ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="ethernet"} 9`,
		`ml_net_interface_bytes_total{direction="rx",interface="ib0",transport="infiniband"} 0`,
		`ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="ethernet"} 0`,
		`ml_net_interface_bytes_total{direction="tx",interface="ib0",transport="infiniband"} 3`)
}

// M07 (O7): scrapes may overlap (two Prometheus servers); run with -race.
func TestM07ConcurrentScrapes(t *testing.T) {
	fake := &netiotest.FakeProvider{Results: manyIfaces(50)}
	c := collector.NewNetIOCollector(fake, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if n := testutil.CollectAndCount(c); n != 200 {
					t.Errorf("got %d series, want 200", n)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// M08 (O7): a scrape costs about two allocations per series, not ~13.
func TestM08ScrapeAllocations(t *testing.T) {
	fake := &netiotest.FakeProvider{Results: manyIfaces(100)}
	c := collector.NewNetIOCollector(fake, nil)
	ch := make(chan prometheus.Metric, 1024)
	drain := func() {
		c.Collect(ch)
		for len(ch) > 0 {
			<-ch
		}
	}
	drain() // builds the labels
	per := testing.AllocsPerRun(20, drain) / 400
	if per > 1.5 {
		t.Fatalf("%.2f allocations per series", per)
	}
}

func manyIfaces(n int) []netio.InterfaceStat {
	out := make([]netio.InterfaceStat, n)
	for i := range out {
		out[i] = netio.InterfaceStat{Name: fmt.Sprintf("veth%04d", i), Transport: "ethernet",
			RxBytes: uint64(i) * 1000, TxBytes: uint64(i) * 2000, RxPackets: uint64(i), TxPackets: uint64(i) * 2}
	}
	return out
}

// B10: one /metrics NIC scrape of 4 and 1000 interfaces from a fixed
// provider: the registry's Gather, which runs Collect and writes and checks
// every series, as a Prometheus scrape does before encoding.
func BenchmarkScrape(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    int
	}{{"small", 4}, {"large", 1000}} {
		b.Run(tc.name, func(b *testing.B) {
			reg := prometheus.NewRegistry()
			reg.MustRegister(collector.NewNetIOCollector(&netiotest.FakeProvider{Results: manyIfaces(tc.n)}, nil))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := reg.Gather(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
