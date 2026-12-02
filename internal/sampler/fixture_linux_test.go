//go:build linux

// Added in the AI-Century fork: drives the sampler with the real Linux
// provider over recorded /proc/net/dev snapshots (testdata/proc_t*), so the
// whole read path is tested without NICs.

package sampler

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

// replaySource points gopsutil at the next snapshot before each read and
// stays on the last one.
type replaySource struct {
	inner netio.NetworkStatsProvider
	dirs  []string
	calls int
}

func (r *replaySource) Stats(include []string) ([]netio.InterfaceStat, error) {
	i := r.calls
	if i >= len(r.dirs) {
		i = len(r.dirs) - 1
	}
	r.calls++
	os.Setenv("HOST_PROC", r.dirs[i])
	return r.inner.Stats(include)
}

func TestSamplerOverRecordedProcNetDev(t *testing.T) {
	t.Setenv("HOST_PROC", "") // restored after the test
	var dirs []string
	for _, d := range []string{"proc_t0", "proc_t0", "proc_t1", "proc_t2"} { // probe, then 3 samples
		abs, err := filepath.Abs(filepath.Join("testdata", d))
		if err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, abs)
	}
	src := &replaySource{inner: netio.NewProvider(), dirs: dirs}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clk := &fakeClock{now: 5_000 * ms, stopAfter: 3, cancel: cancel}
	s, err := newWithClock(src, Config{RateHz: 200, BufferSeconds: 1, Include: []string{"eth", "ib"}}, clk)
	if err != nil {
		t.Fatal(err)
	}
	s.Run(ctx)

	out := make([]Sample, 8)
	n, _ := s.Ring().Since(0, out)
	if n != 3 {
		t.Fatalf("got %d samples, want 3", n)
	}
	rx := func(smp Sample, iface string) uint64 {
		for _, st := range smp.Stats {
			if st.Name == iface {
				return st.RxBytes
			}
		}
		t.Fatalf("sample %d has no %s (has %+v)", smp.Seq, iface, smp.Stats)
		return 0
	}
	for _, smp := range out[:n] {
		if len(smp.Stats) != 2 {
			t.Fatalf("sample %d has %d interfaces, want eth0 and ib0 only (lo skipped, docker0 filtered)", smp.Seq, len(smp.Stats))
		}
	}
	// eth0 grows 600 bytes per snapshot; ib0 bursts 250000 bytes then idles.
	if d := rx(out[1], "eth0") - rx(out[0], "eth0"); d != 600 {
		t.Errorf("eth0 delta %d, want 600", d)
	}
	if d := rx(out[1], "ib0") - rx(out[0], "ib0"); d != 250000 {
		t.Errorf("ib0 burst delta %d, want 250000", d)
	}
	if d := rx(out[2], "ib0") - rx(out[1], "ib0"); d != 0 {
		t.Errorf("ib0 idle delta %d, want 0", d)
	}
	if dt := out[1].T - out[0].T; dt != 5*ms {
		t.Errorf("sample spacing %d ns, want 5 ms at 200 Hz", dt)
	}
}
