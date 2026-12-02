// Tests for the O9 glitch check (docs/TESTING.md C07, C11–C14). The
// conformance scenarios c01 and c11 check the same behaviour end to end, in
// Go and Rust.

package netio

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// C11: the boundary is exact: delta × 4000 > mbps × elapsed_ns.
func TestC11OverLinkBoundary(t *testing.T) {
	for _, c := range []struct {
		delta    uint64
		mbps, el int64
		want     bool
	}{
		{250_000, 1000, 1_000_000, false}, // exactly 2x a 1000 Mbit/s link over 1 ms
		{250_001, 1000, 1_000_000, true},
		{1 << 32, 1000, 10_000_000, true}, // the Jetson 2^32 jump in one 10 ms period
		{1 << 32, 1000, 40_000_000_000, false},
		{1 << 63, 1 << 62, 1 << 62, false}, // needs all 128 bits
		{^uint64(0), 1, 1 << 62, true},
		{1 << 40, 0, 10, false},  // speed unknown
		{1 << 40, -1, 10, false}, // speed file read -1
		{1 << 40, 1000, 0, false},
	} {
		if got := OverLink(c.delta, c.mbps, c.el); got != c.want {
			t.Errorf("OverLink(%d, %d, %d) = %v, want %v", c.delta, c.mbps, c.el, got, c.want)
		}
	}
}

type glitchRig struct {
	t    *testing.T
	proc string
	sys  string
	p    *ProcProvider
	dst  []InterfaceStat
}

func newGlitchRig(t *testing.T, speeds map[string]string) *glitchRig {
	root := t.TempDir()
	r := &glitchRig{t: t, proc: filepath.Join(root, "proc"), sys: filepath.Join(root, "sys")}
	for name, sp := range speeds {
		d := filepath.Join(r.sys, "class", "net", name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "speed"), []byte(sp), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.p = NewProcProvider(r.proc, r.sys)
	return r
}

// read writes the given rx/tx byte counters and reads them at time at.
func (r *glitchRig) read(at int64, rows ...[3]any) []Glitch {
	r.t.Helper()
	body := hdr
	for _, row := range rows {
		body += line(row[0].(string), fmt.Sprint(row[1]), "1", fmt.Sprint(row[2]), "1")
	}
	writeProc(r.t, r.proc, body)
	var err error
	if r.dst, err = r.p.StatsAt(at, nil, r.dst); err != nil {
		r.t.Fatal(err)
	}
	return r.p.TakeGlitches(nil)
}

func row(name string, rx, tx uint64) [3]any { return [3]any{name, rx, tx} }

const ms = int64(1_000_000)

// C12: a driver that publishes its counters in batches is judged over the
// time since the counter last changed, so the batch is not a glitch; the
// same delta over one period would be.
func TestC12BatchUpdatesAreNotGlitches(t *testing.T) {
	r := newGlitchRig(t, map[string]string{"eth0": "1000\n"})
	r.read(0, row("eth0", 0, 0))
	for k := int64(1); k < 4; k++ {
		if g := r.read(k*10*ms, row("eth0", 0, 0)); len(g) != 0 {
			t.Fatalf("unchanged counter: %v", g)
		}
	}
	if g := r.read(40*ms, row("eth0", 4_500_000, 0)); len(g) != 0 {
		t.Fatalf("4.5 MB after 40 ms on 1000 Mbit/s flagged: %v", g)
	}
	g := r.read(50*ms, row("eth0", 9_000_000, 0))
	want := Glitch{Name: "eth0", Dir: 0, Delta: 4_500_000, ElapsedNs: 10 * ms, LinkMbps: 1000}
	if len(g) != 1 || g[0] != want {
		t.Fatalf("4.5 MB in 10 ms: got %+v, want %+v", g, want)
	}
}

// C13: a drop (reset or wrap) is never a glitch, and the step after it is
// measured from the new value.
func TestC13DropsAreNotGlitches(t *testing.T) {
	r := newGlitchRig(t, map[string]string{"eth0": "1000\n"})
	r.read(0, row("eth0", 1<<32-96, 1<<40))
	if g := r.read(10*ms, row("eth0", 100, 0)); len(g) != 0 {
		t.Fatalf("wrap and reset flagged: %v", g)
	}
	if g := r.read(20*ms, row("eth0", 200, 1000)); len(g) != 0 {
		t.Fatalf("small step after a drop flagged: %v", g)
	}
	g := r.read(30*ms, row("eth0", 200, 1000+1<<32))
	if len(g) != 1 || g[0].Dir != 1 || g[0].DirName() != "tx" || g[0].Delta != 1<<32 {
		t.Fatalf("tx jump: %+v", g)
	}
}

// C14: speed is read when an interface is found; unknown speed means no
// check, and an interface that comes back starts over with its new speed.
func TestC14SpeedReadWhenFound(t *testing.T) {
	r := newGlitchRig(t, map[string]string{"eth0": "-1\n", "eth1": "100\n"})
	r.read(0, row("eth0", 0, 0), row("eth1", 0, 0))
	if g := r.read(10*ms, row("eth0", 1<<40, 0), row("eth1", 1<<32, 0)); len(g) != 1 || g[0].Name != "eth1" {
		t.Fatalf("want only eth1 flagged, got %+v", g)
	}
	// eth1 goes away; its speed file now says 400000.
	r.read(20*ms, row("eth0", 1<<40, 0))
	if err := os.WriteFile(filepath.Join(r.sys, "class", "net", "eth1", "speed"), []byte("400000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if g := r.read(30*ms, row("eth0", 1<<40, 0), row("eth1", 1<<33, 0)); len(g) != 0 {
		t.Fatalf("first read after coming back flagged: %+v", g)
	}
	// 2^32 in 10 ms is 3.4 Tbit/s, over 2x 400 Gbit/s.
	g := r.read(40*ms, row("eth0", 1<<40, 0), row("eth1", 1<<33+1<<32, 0))
	if len(g) != 1 || g[0].LinkMbps != 400000 {
		t.Fatalf("after coming back: %+v", g)
	}
	// Stats without a time neither checks nor disturbs the state.
	writeProc(t, r.proc, hdr+line("eth1", fmt.Sprint(uint64(1<<34)), "1", "0", "1"))
	if _, err := r.p.Stats(nil); err != nil {
		t.Fatal(err)
	}
	if g := r.p.TakeGlitches(nil); len(g) != 0 {
		t.Fatalf("Stats checked: %+v", g)
	}
}

// O9 adds no allocation to a read once warmed up when nothing glitches.
func TestC15StatsAtZeroAlloc(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	writeProc(t, proc, manyLines(1000, 1))
	p := NewProcProvider(proc, filepath.Join(root, "sys"))
	var dst []InterfaceStat
	now := int64(0)
	step := func() {
		now += 10 * ms
		var err error
		if dst, err = p.StatsAt(now, nil, dst); err != nil {
			t.Fatal(err)
		}
	}
	step()
	if n := testing.AllocsPerRun(50, step); n != 0 {
		t.Fatalf("a read allocates %v times", n)
	}
}
