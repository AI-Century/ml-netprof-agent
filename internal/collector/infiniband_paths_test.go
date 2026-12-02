//go:build linux && infiniband

package collector

// Tests I02-I07 and I09 of docs/TESTING.md §I for the InfiniBand collector,
// written inside the package so they can swap the clock and the file opener.

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// writePort writes counters for <root>/<dev>/ports/<port>/counters/.
func writePort(t *testing.T, root, dev, port string, counters map[string]string) {
	t.Helper()
	dir := filepath.Join(root, dev, "ports", port, "counters")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, val := range counters {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// scrape runs one Collect and returns "metric{labels} value" lines, sorted.
func scrape(t *testing.T, c *InfinibandCollector) []string {
	t.Helper()
	ch := make(chan prometheus.Metric, 256)
	c.Collect(ch)
	close(ch)
	var out []string
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatal(err)
		}
		name := m.Desc().String()
		name = name[strings.Index(name, `"`)+1:]
		name = name[:strings.Index(name, `"`)]
		var labels []string
		for _, l := range pb.GetLabel() {
			labels = append(labels, l.GetName()+"="+l.GetValue())
		}
		out = append(out, name+"{"+strings.Join(labels, ",")+"} "+
			formatFloat(pb.GetCounter().GetValue()))
	}
	sort.Strings(out)
	return out
}

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func hasLine(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func countDevice(lines []string, dev string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, "device="+dev+",") {
			n++
		}
	}
	return n
}

// fakeClock is an injectable time source.
type fakeClock struct{ t time.Time }

func (f *fakeClock) now() time.Time          { return f.t }
func (f *fakeClock) advance(d time.Duration) { f.t = f.t.Add(d) }

// failingOpener opens real files but makes every read of a file under a
// chosen directory fail once fail is set, as reads of a removed device do.
type failingOpener struct {
	mu   sync.Mutex
	dir  string
	fail bool
}

type flakyFile struct {
	*os.File
	o *failingOpener
}

func (f flakyFile) ReadAt(b []byte, off int64) (int, error) {
	f.o.mu.Lock()
	bad := f.o.fail && strings.HasPrefix(f.Name(), f.o.dir)
	f.o.mu.Unlock()
	if bad {
		return 0, errors.New("no such device")
	}
	return f.File.ReadAt(b, off)
}

func (o *failingOpener) open(path string) (counterFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return flakyFile{f, o}, nil
}

// I02: a data counter above 2^62 must not wrap when multiplied by 4.
func TestI02DataCounterAbove2to62(t *testing.T) {
	root := t.TempDir()
	// 2^62 + 1 = 4611686018427387905; ×4 wraps to 4 in uint64. float64 rounds
	// the value to 2^62, so ×4 is 2^64; max uint64 rounds to 2^64, ×4 is 2^66.
	writePort(t, root, "mlx5_0", "1", map[string]string{
		"port_rcv_data":  "4611686018427387905\n",
		"port_xmit_data": "18446744073709551615\n", // max uint64
	})
	c := NewInfinibandCollector(root)
	lines := scrape(t, c)
	want := []string{
		"ml_ib_port_data_bytes_total{device=mlx5_0,direction=rx,port=1} " + formatFloat(math.Ldexp(1, 64)),
		"ml_ib_port_data_bytes_total{device=mlx5_0,direction=tx,port=1} " + formatFloat(math.Ldexp(1, 66)),
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// I03: missing counter files are skipped, present ones reported.
func TestI03MissingCounterFiles(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_xmit_data": "5\n"})
	c := NewInfinibandCollector(root)
	lines := scrape(t, c)
	if len(lines) != 1 || !hasLine(lines, "ml_ib_port_data_bytes_total{device=mlx5_0,direction=tx,port=1} 20") {
		t.Fatalf("got %q", lines)
	}
}

// I04: a counter file that can't be opened is skipped, the rest reported.
func TestI04UnreadableCounterFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a 0000 file")
	}
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_packets": "7\n", "port_xmit_packets": "8\n"})
	if err := os.Chmod(filepath.Join(root, "mlx5_0/ports/1/counters/port_rcv_packets"), 0); err != nil {
		t.Fatal(err)
	}
	c := NewInfinibandCollector(root)
	lines := scrape(t, c)
	if len(lines) != 1 || !hasLine(lines, "ml_ib_port_packets_total{device=mlx5_0,direction=tx,port=1} 8") {
		t.Fatalf("got %q", lines)
	}
}

// I05: empty, non-numeric, overflowing or over-long values are skipped.
func TestI05BadCounterValues(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{
		"port_rcv_data":      "",
		"port_xmit_data":     "12a\n",
		"port_rcv_packets":   "18446744073709551616\n", // 2^64
		"port_xmit_packets":  strings.Repeat("1", 40),
		"symbol_error":       " \t42 \n",
		"link_downed":        "-1\n",
		"port_xmit_discards": "0\n",
	})
	c := NewInfinibandCollector(root)
	lines := scrape(t, c)
	want := []string{
		"ml_ib_port_errors_total{device=mlx5_0,port=1,type=port.xmit.discards} 0",
		"ml_ib_port_errors_total{device=mlx5_0,port=1,type=symbol.error} 42",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// I06: a port whose reads start failing stops reporting at once, is dropped,
// and the next scrape rescans (finding the same port again if it is back).
func TestI06PortReadFailsMidRun(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_data": "1\n"})
	writePort(t, root, "mlx5_1", "1", map[string]string{"port_rcv_data": "2\n"})
	clk := &fakeClock{t: time.Unix(1000, 0)}
	o := &failingOpener{dir: filepath.Join(root, "mlx5_0")}
	c := NewInfinibandCollector(root)
	c.now, c.open = clk.now, o.open

	if l := scrape(t, c); countDevice(l, "mlx5_0") != 1 || countDevice(l, "mlx5_1") != 1 {
		t.Fatalf("first scrape: %q", l)
	}

	// mlx5_0 is removed: its reads fail, its directory goes away.
	o.mu.Lock()
	o.fail = true
	o.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(root, "mlx5_0")); err != nil {
		t.Fatal(err)
	}
	l := scrape(t, c)
	if countDevice(l, "mlx5_0") != 0 || countDevice(l, "mlx5_1") != 1 {
		t.Fatalf("scrape after failure: %q", l)
	}
	if len(c.ports) != 1 || !c.rescan {
		t.Fatalf("want 1 port and a rescan pending, got %d ports, rescan=%v", len(c.ports), c.rescan)
	}

	// Next scrape rescans (no clock change) and the port is still gone.
	l = scrape(t, c)
	if countDevice(l, "mlx5_0") != 0 || c.rescan {
		t.Fatalf("after rescan: %q rescan=%v", l, c.rescan)
	}

	// It comes back: the failure-triggered rescan already ran, so it waits
	// for the periodic one.
	o.mu.Lock()
	o.fail = false
	o.mu.Unlock()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_data": "3\n"})
	if l := scrape(t, c); countDevice(l, "mlx5_0") != 0 {
		t.Fatalf("found before the rescan interval: %q", l)
	}
	clk.advance(c.RescanInterval)
	l = scrape(t, c)
	if !hasLine(l, "ml_ib_port_data_bytes_total{device=mlx5_0,direction=rx,port=1} 12") {
		t.Fatalf("not found after the rescan interval: %q", l)
	}
}

// I07: a port added mid-run is found on the first scrape at or after the
// rescan interval, not before.
func TestI07PortHotplug(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_xmit_packets": "1\n"})
	clk := &fakeClock{t: time.Unix(1000, 0)}
	c := NewInfinibandCollector(root)
	c.now = clk.now

	if l := scrape(t, c); len(l) != 1 {
		t.Fatalf("first scrape: %q", l)
	}
	writePort(t, root, "mlx5_0", "2", map[string]string{"port_xmit_packets": "5\n"})
	clk.advance(c.RescanInterval - time.Nanosecond)
	if l := scrape(t, c); len(l) != 1 {
		t.Fatalf("new port found before the interval: %q", l)
	}
	clk.advance(time.Nanosecond)
	l := scrape(t, c)
	if len(l) != 2 || !hasLine(l, "ml_ib_port_packets_total{device=mlx5_0,direction=tx,port=2} 5") {
		t.Fatalf("new port not found at the interval: %q", l)
	}
}

// Counter values are read fresh on every scrape through the kept-open files.
func TestIBRereadsKeptOpenFiles(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_packets": "1\n"})
	c := NewInfinibandCollector(root)
	scrape(t, c)
	// sysfs rewrites in place; so does WriteFile (truncate + write).
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_packets": "123456789\n"})
	l := scrape(t, c)
	if !hasLine(l, "ml_ib_port_packets_total{device=mlx5_0,direction=rx,port=1} 123456789") {
		t.Fatalf("got %q", l)
	}
	writePort(t, root, "mlx5_0", "1", map[string]string{"port_rcv_packets": "2\n"})
	l = scrape(t, c)
	if !hasLine(l, "ml_ib_port_packets_total{device=mlx5_0,direction=rx,port=1} 2") {
		t.Fatalf("shorter value after a longer one: %q", l)
	}
}

// I09: in real sysfs, /sys/class/infiniband/<hca> is a symlink into
// /sys/devices. The original collector skipped such entries (DirEntry.IsDir
// is false for a symlink) and so reported nothing on real hardware.
func TestI09DeviceIsSymlink(t *testing.T) {
	devices := t.TempDir()
	writePort(t, devices, "pci0000:00/mlx5_0", "1", map[string]string{"port_rcv_packets": "9\n"})
	class := t.TempDir()
	if err := os.Symlink(filepath.Join(devices, "pci0000:00/mlx5_0"), filepath.Join(class, "mlx5_0")); err != nil {
		t.Fatal(err)
	}
	c := NewInfinibandCollector(class)
	l := scrape(t, c)
	if !hasLine(l, "ml_ib_port_packets_total{device=mlx5_0,direction=rx,port=1} 9") {
		t.Fatalf("got %q", l)
	}
}

func TestParseCounter(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want uint64
		ok   bool
	}{
		{"0", 0, true},
		{"42\n", 42, true},
		{" 7\t\r\n", 7, true},
		{"18446744073709551615", 18446744073709551615, true},
		{"18446744073709551616", 0, false},
		{"99999999999999999999", 0, false},
		{"", 0, false},
		{" \n", 0, false},
		{"+1", 0, false},
		{"1 2", 0, false},
		{"0x10", 0, false},
	} {
		got, ok := parseCounter([]byte(tc.in))
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseCounter(%q) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

// A steady-state scrape reads and parses without allocating; what remains is
// prometheus.MustNewConstMetric's own allocations per series.
func TestIBReadParseZeroAlloc(t *testing.T) {
	root := t.TempDir()
	all := map[string]string{}
	for _, k := range ibCounters {
		all[k.file] = "123456\n"
	}
	writePort(t, root, "mlx5_0", "1", all)
	c := NewInfinibandCollector(root)
	c.Collect(make(chan prometheus.Metric, 64)) // first scan
	p := c.ports[0]
	allocs := testing.AllocsPerRun(100, func() {
		for _, f := range p.files {
			n, _ := f.ReadAt(c.buf[:], 0)
			if _, ok := parseCounter(c.buf[:n]); !ok {
				t.Fatal("parse failed")
			}
		}
	})
	if allocs != 0 {
		t.Fatalf("read+parse of 9 counters: %v allocs, want 0", allocs)
	}
}

// I11 (O7): labels are built once per port. A device name that is not valid
// UTF-8 gets U+FFFD per bad byte, as interface names do (M05), instead of
// failing the scrape.
func TestI11LabelsBuiltOncePerPort(t *testing.T) {
	root := t.TempDir()
	writePort(t, root, "mlx5_\xff", "1", map[string]string{"port_rcv_packets": "1\n"})
	c := NewInfinibandCollector(root)
	l := scrape(t, c)
	if !hasLine(l, "ml_ib_port_packets_total{device=mlx5_�,direction=rx,port=1} 1") {
		t.Fatalf("got %q", l)
	}
	writePort(t, root, "mlx5_\xff", "1", map[string]string{"port_rcv_packets": "2\n"})
	if l := scrape(t, c); !hasLine(l, "ml_ib_port_packets_total{device=mlx5_�,direction=rx,port=1} 2") {
		t.Fatalf("second scrape got %q", l)
	}
}
