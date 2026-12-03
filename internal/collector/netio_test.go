package collector_test

import (
	"strings"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/netio/netiotest"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestNetIOCollector(t *testing.T) {
	fake := &netiotest.FakeProvider{
		Results: []netio.InterfaceStat{
			{
				Name:      "eth0",
				Transport: "ethernet",
				RxBytes:   1000,
				TxBytes:   2000,
				RxPackets: 10,
				TxPackets: 20,
			},
		},
	}

	c := collector.NewNetIOCollector(fake, nil)

	// Validate byte counter values.
	const expectedBytes = `
# HELP ml_net_interface_bytes_total Total bytes transferred on a network interface, labeled by transport technology and direction.
# TYPE ml_net_interface_bytes_total counter
ml_net_interface_bytes_total{direction="rx",interface="eth0",transport="ethernet"} 1000
ml_net_interface_bytes_total{direction="tx",interface="eth0",transport="ethernet"} 2000
`
	if err := testutil.CollectAndCompare(c, strings.NewReader(expectedBytes), "ml_net_interface_bytes_total"); err != nil {
		t.Errorf("bytes metric mismatch:\n%v", err)
	}

	// Validate packet counter values.
	const expectedPackets = `
# HELP ml_net_interface_packets_total Total packets transferred on a network interface, labeled by transport technology and direction.
# TYPE ml_net_interface_packets_total counter
ml_net_interface_packets_total{direction="rx",interface="eth0",transport="ethernet"} 10
ml_net_interface_packets_total{direction="tx",interface="eth0",transport="ethernet"} 20
`
	if err := testutil.CollectAndCompare(c, strings.NewReader(expectedPackets), "ml_net_interface_packets_total"); err != nil {
		t.Errorf("packets metric mismatch:\n%v", err)
	}
}

// TestNetIOCollectorInvalidUTF8Name is the M05 regression test: before the
// fix, an interface name with invalid UTF-8 made MustNewConstMetric panic on
// every scrape.
func TestNetIOCollectorInvalidUTF8Name(t *testing.T) {
	fake := &netiotest.FakeProvider{Results: []netio.InterfaceStat{
		{Name: "bad\xff\xfe", Transport: "unknown", RxBytes: 1},
		{Name: "half\xe2\x82", Transport: "unknown", RxBytes: 2},
		{Name: "caf\xc3\xa9", Transport: "unknown", RxBytes: 3},
	}}
	c := collector.NewNetIOCollector(fake, nil)
	if n := testutil.CollectAndCount(c, "ml_net_interface_bytes_total"); n != 6 {
		t.Fatalf("got %d series, want 6", n)
	}
	const r = "\uFFFD"
	want := "\n# HELP ml_net_interface_bytes_total Total bytes transferred on a network interface, labeled by transport technology and direction.\n" +
		"# TYPE ml_net_interface_bytes_total counter\n" +
		"ml_net_interface_bytes_total{direction=\"rx\",interface=\"bad" + r + r + "\",transport=\"unknown\"} 1\n" +
		"ml_net_interface_bytes_total{direction=\"rx\",interface=\"caf\xc3\xa9\",transport=\"unknown\"} 3\n" +
		"ml_net_interface_bytes_total{direction=\"rx\",interface=\"half" + r + r + "\",transport=\"unknown\"} 2\n" +
		"ml_net_interface_bytes_total{direction=\"tx\",interface=\"bad" + r + r + "\",transport=\"unknown\"} 0\n" +
		"ml_net_interface_bytes_total{direction=\"tx\",interface=\"caf\xc3\xa9\",transport=\"unknown\"} 0\n" +
		"ml_net_interface_bytes_total{direction=\"tx\",interface=\"half" + r + r + "\",transport=\"unknown\"} 0\n"
	if err := testutil.CollectAndCompare(c, strings.NewReader(want), "ml_net_interface_bytes_total"); err != nil {
		t.Error(err)
	}
}
