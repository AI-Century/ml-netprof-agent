package jsonl

import (
	"bytes"
	"strings"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
)

func TestAppendT(t *testing.T) {
	for ns, want := range map[int64]string{
		1764700000000000000: "1764700000.000000000",
		1764700000010000000: "1764700000.010000000",
		1764700000123456789: "1764700000.123456789",
		999999999:           "0.999999999",
		0:                   "0.000000000",
	} {
		if got := string(AppendT(nil, ns)); got != want {
			t.Errorf("AppendT(%d) = %s, want %s", ns, got, want)
		}
	}
}

func TestAppendString(t *testing.T) {
	for in, want := range map[string]string{
		"eth0":         `"eth0"`,
		`we"ird\`:      `"we\"ird\\"`,
		"a\x01b\x7f":   `"a\u0001b\u007f"`,
		"\xff\xfe":     "\"\\u00ff\\u00fe\"",
		"caf\xc3\xa9":  "\"caf\\u00c3\\u00a9\"",
		"tab\there\n!": `"tab\u0009here\u000a!"`,
	} {
		if got := string(AppendString(nil, in)); got != want {
			t.Errorf("AppendString(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestWriterLines(t *testing.T) {
	var out bytes.Buffer
	w := New(&out, 2)
	err := w.Start(StartInfo{Collector: "go", CollectorVersion: "0.1.0", Ifaces: []string{"eth0", "wlan0"},
		LinkMbps: map[string]int64{"eth0": 1000}, Transport: map[string]string{"eth0": "ethernet", "wlan0": "unknown"},
		NetHz: 100, MonoOrigin: 1_000_000_000, WallOrigin: 1_764_700_000_000_000_000})
	if err != nil {
		t.Fatal(err)
	}
	r := sampler.NewRing(2, 1)
	for i := 1; i <= 4; i++ { // ring holds 2, so samples 1 and 2 are lost
		r.Push(1_000_000_000+int64(i)*10_000_000, 0, []netio.InterfaceStat{{Name: "eth0", RxBytes: ^uint64(0), TxBytes: uint64(i)}})
	}
	if _, err := w.Drain(r); err != nil {
		t.Fatal(err)
	}
	if err := w.End(EndInfo{MonoNs: 1_040_000_000, Samples: 4}); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`{"t":1764700000.000000000,"src":"meta","event":"start","tracer_version":1,"collector":"go","collector_version":"0.1.0","sources":["net"],"missing":{},"ifaces":["eth0","wlan0"],"link_mbps":{"eth0":1000},"transport":{"eth0":"ethernet","wlan0":"unknown"},"net_hz":100,"clock":"monotonic","mono_origin_ns":1000000000}`,
		`{"t":1764700000.030000000,"src":"meta","event":"lost","samples":2}`,
		`{"t":1764700000.030000000,"mono_ns":1030000000,"src":"net","dev":"eth0","rx_bytes":18446744073709551615,"tx_bytes":3,"rx_packets":0,"tx_packets":0}`,
		`{"t":1764700000.040000000,"mono_ns":1040000000,"src":"net","dev":"eth0","rx_bytes":18446744073709551615,"tx_bytes":4,"rx_packets":0,"tx_packets":0}`,
		`{"t":1764700000.040000000,"src":"meta","event":"end","samples":4,"missed_deadlines":0,"read_errors":0,"malformed_lines":0,"degraded_gaps":0,"lost_samples":2}`,
	}, "\n") + "\n"
	if out.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestNetHzFormatting(t *testing.T) {
	for hz, want := range map[float64]string{100: `"net_hz":100,`, 0.5: `"net_hz":0.5,`, 333.3: `"net_hz":333.3,`, 0.00001: `"net_hz":0.00001,`} {
		var out bytes.Buffer
		w := New(&out, 1)
		if err := w.Start(StartInfo{NetHz: hz}); err != nil {
			t.Fatal(err)
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("rate %v: %s does not contain %s", hz, out.String(), want)
		}
	}
}

func TestAppendSampleDoesNotAllocate(t *testing.T) {
	s := sampler.Sample{Seq: 1, T: 5, Stats: []netio.InterfaceStat{{Name: "eth0", RxBytes: 1}, {Name: "ib0", RxBytes: 2}}}
	buf := make([]byte, 0, 4096)
	allocs := testing.AllocsPerRun(1000, func() { buf = AppendSample(buf[:0], 1_764_700_000_000_000_000, &s) })
	if allocs != 0 {
		t.Errorf("AppendSample allocated %v times per call", allocs)
	}
}
