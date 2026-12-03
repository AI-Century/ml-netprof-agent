// Tests for the O2 read path: kept-open file, pread, a buffer that grows,
// and a Parser that is reused between reads (docs/TESTING.md P16, P17–P20).

package netio

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeProc(t *testing.T, root, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "net", "dev"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func manyLines(n int, rx int) string {
	var b strings.Builder
	b.WriteString(hdr)
	for i := 0; i < n; i++ {
		b.WriteString(line(fmt.Sprintf("veth%05d", i), fmt.Sprint(rx+i), "2", "3", "4"))
	}
	return b.String()
}

// P16: a file larger than the first buffer is read whole.
func TestP16BufferGrows(t *testing.T) {
	old := procBufInitial
	procBufInitial = 16
	defer func() { procBufInitial = old }()
	root := t.TempDir()
	body := manyLines(1000, 7)
	writeProc(t, filepath.Join(root, "proc"), body)
	p := NewProcProvider(filepath.Join(root, "proc"), filepath.Join(root, "sys"))
	got, err := p.Stats(nil)
	if err != nil {
		t.Fatal(err)
	}
	want, bad := ParseProcNetDev([]byte(body), nil)
	if bad != 0 || len(got) != 1000 {
		t.Fatalf("got %d interfaces, %d malformed", len(got), bad)
	}
	for i := range want {
		want[i].Transport = "unknown"
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("read through a growing buffer differs from parsing the whole file")
	}
}

// P17: the kept-open file is re-read from offset 0 each time, so a file that
// grows, shrinks or changes between reads is always read as it is now.
func TestP17RereadsChangedFile(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	p := NewProcProvider(proc, filepath.Join(root, "sys"))
	for _, n := range []int{3, 200, 1, 50} {
		writeProc(t, proc, manyLines(n, n))
		got, err := p.Stats(nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != n || got[0].RxBytes != uint64(n) {
			t.Fatalf("after rewriting with %d interfaces: got %d, first rx %d", n, len(got), got[0].RxBytes)
		}
	}
}

// P18: a missing file fails the read; once it is back, reads work again.
func TestP18MissingThenBack(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	p := NewProcProvider(proc, filepath.Join(root, "sys"))
	if _, err := p.Stats(nil); err == nil {
		t.Fatal("read of a missing file succeeded")
	}
	writeProc(t, proc, manyLines(2, 1))
	if got, err := p.Stats(nil); err != nil || len(got) != 2 {
		t.Fatalf("after the file appeared: %v, %d interfaces", err, len(got))
	}
	// SetRoots always reopens, so a replaced file is never read through a stale descriptor.
	other := filepath.Join(root, "proc2")
	writeProc(t, other, manyLines(5, 1))
	p.SetRoots(other, filepath.Join(root, "sys"))
	if got, err := p.Stats(nil); err != nil || len(got) != 5 {
		t.Fatalf("after SetRoots: %v, %d interfaces", err, len(got))
	}
}

// P19: a reused Parser flags duplicates within one read only, and its name
// table stays bounded while interfaces come and go.
func TestP19ParserReuse(t *testing.T) {
	var p Parser
	twice := hdr + line("eth0", "1", "2", "3", "4") + line("eth0", "9", "9", "9", "9")
	for i := 0; i < 3; i++ {
		got, bad := p.Parse([]byte(twice), nil, nil)
		if bad != 1 || len(got) != 1 || got[0].RxBytes != 1 {
			t.Fatalf("read %d: %v, %d malformed", i, got, bad)
		}
	}
	for i := 0; i < 5000; i++ {
		body := hdr + line(fmt.Sprintf("veth%d", i), "1", "2", "3", "4") + line("eth0", "1", "2", "3", "4")
		got, bad := p.Parse([]byte(body), nil, nil)
		if bad != 0 || len(got) != 2 {
			t.Fatalf("read %d: %v, %d malformed", i, got, bad)
		}
	}
	if n := len(p.names); n > 2*2+64+1 {
		t.Fatalf("name table holds %d names after interfaces churned", n)
	}
	a, _ := p.Parse([]byte(hdr+line("eth0", "1", "2", "3", "4")), nil, nil)
	b, _ := p.Parse([]byte(hdr+line("eth0", "1", "2", "3", "4")), nil, nil)
	if a[0].Name != "eth0" || b[0].Name != "eth0" {
		t.Fatal("interned name changed")
	}
}

// P20: reading and parsing allocate nothing once every name has been seen.
func TestP20ReadParseZeroAlloc(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	writeProc(t, proc, manyLines(1000, 1))
	p := NewProcProvider(proc, filepath.Join(root, "sys"))
	var dst []InterfaceStat
	step := func() {
		p.mu.Lock()
		data, err := p.readLocked()
		if err != nil {
			t.Fatal(err)
		}
		dst, _ = p.parser.Parse(data, nil, dst)
		p.mu.Unlock()
	}
	step()
	if n := testing.AllocsPerRun(50, step); n != 0 {
		t.Fatalf("read + parse allocates %v times per read", n)
	}
}

func setIB(t *testing.T, sys, name string, on bool) {
	t.Helper()
	d := filepath.Join(sys, "class", "net", name, "device", "infiniband")
	if on {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	} else if err := os.RemoveAll(d); err != nil {
		t.Fatal(err)
	}
}

func transportOf(t *testing.T, p *ProcProvider, name string) string {
	t.Helper()
	stats, err := p.Stats(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range stats {
		if s.Name == name {
			return s.Transport
		}
	}
	return "(absent)"
}

// S11 (O3): transport is detected once per interface and kept while it is
// present; an interface that disappears and comes back is detected again.
// A failed read in between does not count as the interface going away.
func TestS11TransportCache(t *testing.T) {
	root := t.TempDir()
	proc, sys := filepath.Join(root, "proc"), filepath.Join(root, "sys")
	both := hdr + line("eth0", "1", "1", "1", "1") + line("eth2", "1", "1", "1", "1")
	one := hdr + line("eth0", "1", "1", "1", "1")
	p := NewProcProvider(proc, sys)

	writeProc(t, proc, both)
	setIB(t, sys, "eth2", true)
	if got := transportOf(t, p, "eth2"); got != "infiniband" {
		t.Fatalf("first read: %s", got)
	}
	setIB(t, sys, "eth2", false)
	if got := transportOf(t, p, "eth2"); got != "infiniband" {
		t.Fatalf("still present, so cached: got %s", got)
	}
	// A failed read (replay points at a step with no file, like P14).
	p.SetRoots(filepath.Join(root, "nowhere"), sys)
	if _, err := p.Stats(nil); err == nil {
		t.Fatal("read of a missing file succeeded")
	}
	p.SetRoots(proc, sys)
	if got := transportOf(t, p, "eth2"); got != "infiniband" {
		t.Fatalf("a failed read is not a disappearance: got %s", got)
	}
	writeProc(t, proc, one)
	if got := transportOf(t, p, "eth2"); got != "(absent)" {
		t.Fatalf("gone: got %s", got)
	}
	writeProc(t, proc, both)
	if got := transportOf(t, p, "eth2"); got != "ethernet" {
		t.Fatalf("back with another device, detected again: got %s", got)
	}
}

// O3: with every transport cached, a full read allocates nothing.
func TestS12StatsZeroAlloc(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	writeProc(t, proc, manyLines(1000, 1))
	p := NewProcProvider(proc, filepath.Join(root, "sys"))
	var dst []InterfaceStat
	step := func() {
		var err error
		if dst, err = p.StatsInto(nil, dst); err != nil {
			t.Fatal(err)
		}
	}
	step()
	if n := testing.AllocsPerRun(50, step); n != 0 {
		t.Fatalf("a read allocates %v times", n)
	}
	if dst[0].Transport != "unknown" || len(dst) != 1000 {
		t.Fatalf("got %d interfaces, first transport %q", len(dst), dst[0].Transport)
	}
}
