// Added in the AI-Century fork: tests for the sampler's ring buffer.

package sampler

import (
	"testing"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

func stat(v uint64) []netio.InterfaceStat {
	return []netio.InterfaceStat{{Name: "eth0", RxBytes: v}, {Name: "ib0", RxBytes: v * 10}}
}

func TestRingLatestAndSince(t *testing.T) {
	r := NewRing(4, 2)
	var s Sample
	if r.Latest(&s) {
		t.Fatal("Latest on empty ring returned true")
	}
	for i := uint64(1); i <= 6; i++ {
		r.Push(int64(i*100), 1, stat(i))
	}
	if !r.Latest(&s) || s.Seq != 6 || s.T != 600 || s.Stats[1].RxBytes != 60 {
		t.Fatalf("Latest = %+v, want Seq 6", s)
	}

	// Capacity 4 after 6 pushes holds Seq 3..6; asking from 0 loses 1 and 2.
	out := make([]Sample, 10)
	n, lost := r.Since(0, out)
	if n != 4 || lost != 2 || out[0].Seq != 3 || out[3].Seq != 6 {
		t.Fatalf("Since(0) = %d samples from Seq %d, lost %d; want 4 from 3, lost 2", n, out[0].Seq, lost)
	}

	// Incremental read with a small dst.
	out = make([]Sample, 2)
	n, lost = r.Since(3, out)
	if n != 2 || lost != 0 || out[0].Seq != 4 || out[1].Seq != 5 {
		t.Fatalf("Since(3) = %d from %d lost %d", n, out[0].Seq, lost)
	}
	n, _ = r.Since(6, out)
	if n != 0 {
		t.Fatalf("Since(newest) returned %d samples, want 0", n)
	}
}

func TestRingCopiesAreIndependent(t *testing.T) {
	r := NewRing(2, 2)
	in := stat(1)
	r.Push(1, 0, in)
	in[0].RxBytes = 999 // caller reuses its slice
	var s Sample
	r.Latest(&s)
	if s.Stats[0].RxBytes != 1 {
		t.Fatal("ring kept a reference to the caller's slice")
	}
	s.Stats[0].RxBytes = 777 // reader scribbles on its copy
	r.Push(2, 0, stat(2))
	r.Push(3, 0, stat(3)) // overwrites slot 1
	if s.Stats[0].RxBytes != 777 {
		t.Fatal("reader copy changed when the ring was overwritten")
	}
}

func TestRingPushDoesNotAllocate(t *testing.T) {
	r := NewRing(64, 2)
	st := stat(5)
	allocs := testing.AllocsPerRun(1000, func() { r.Push(1, 1, st) })
	if allocs != 0 {
		t.Fatalf("Push allocated %v times per call, want 0", allocs)
	}
}
