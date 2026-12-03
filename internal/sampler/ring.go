// Added in the AI-Century fork (O1, O8): a preallocated ring buffer of
// timestamped samples. The sampler writes it; /metrics and (later) file
// output read it.

package sampler

import (
	"sync"

	"github.com/AI-Century/ml-netprof-agent/internal/netio"
)

// Sample is one read of every included interface's counters.
type Sample struct {
	// Seq numbers successful reads from 1 with no gaps, so a reader can tell
	// how many samples it lost to overwrites.
	Seq uint64
	// T is the monotonic time in nanoseconds when the read started (O8).
	T int64
	// ReadNs is how long the read took, in nanoseconds.
	ReadNs int64
	// Stats holds the counters. The slice belongs to the buffer slot; copy
	// it with CopyFrom before keeping it.
	Stats []netio.InterfaceStat
}

// CopyFrom makes s a deep copy of src, reusing s.Stats' backing array.
func (s *Sample) CopyFrom(src *Sample) {
	s.Seq, s.T, s.ReadNs = src.Seq, src.T, src.ReadNs
	s.Stats = append(s.Stats[:0], src.Stats...)
}

// Ring is a fixed-capacity buffer of Samples with one writer and any number
// of readers. All slots, and each slot's Stats slice, are allocated up front,
// so Push does not allocate unless the number of interfaces grows past the
// size given to NewRing.
type Ring struct {
	mu    sync.RWMutex
	slots []Sample
	next  uint64 // Seq the next Push will get
}

// NewRing allocates a ring of capacity samples, each with room for ifaces
// interfaces. capacity is raised to at least 2.
func NewRing(capacity, ifaces int) *Ring {
	if capacity < 2 {
		capacity = 2
	}
	if ifaces < 1 {
		ifaces = 1
	}
	r := &Ring{slots: make([]Sample, capacity), next: 1}
	backing := make([]netio.InterfaceStat, capacity*ifaces)
	for i := range r.slots {
		r.slots[i].Stats = backing[i*ifaces : i*ifaces : (i+1)*ifaces]
	}
	return r
}

// Cap returns the number of samples the ring holds.
func (r *Ring) Cap() int { return len(r.slots) }

// Push stores a sample and returns its Seq. It overwrites the oldest sample
// once the ring is full.
func (r *Ring) Push(t, readNs int64, stats []netio.InterfaceStat) uint64 {
	r.mu.Lock()
	seq := r.next
	slot := &r.slots[(seq-1)%uint64(len(r.slots))]
	slot.Seq, slot.T, slot.ReadNs = seq, t, readNs
	slot.Stats = append(slot.Stats[:0], stats...)
	r.next++
	r.mu.Unlock()
	return seq
}

// Latest copies the newest sample into dst. It returns false if nothing has
// been pushed yet.
func (r *Ring) Latest(dst *Sample) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.next == 1 {
		return false
	}
	dst.CopyFrom(&r.slots[(r.next-2)%uint64(len(r.slots))])
	return true
}

// Since copies samples with Seq > after into dst, oldest first, up to
// len(dst). It returns how many it copied and how many samples after `after`
// were already overwritten (lost). Pass the last Seq you read as `after` on
// the next call; pass 0 to start from the oldest sample held.
func (r *Ring) Since(after uint64, dst []Sample) (n int, lost uint64) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	capacity := uint64(len(r.slots))
	oldest := uint64(1)
	if r.next > capacity+1 {
		oldest = r.next - capacity
	}
	first := after + 1
	if first < oldest {
		lost = oldest - first
		first = oldest
	}
	for seq := first; seq < r.next && n < len(dst); seq++ {
		dst[n].CopyFrom(&r.slots[(seq-1)%capacity])
		n++
	}
	return n, lost
}
