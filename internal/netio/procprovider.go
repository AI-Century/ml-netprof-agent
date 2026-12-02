// Added in the AI-Century fork: the NIC counter source behind the sampler on
// Linux, reading <procRoot>/net/dev with ParseProcNetDev and detecting each
// interface's transport under <sysRoot>. Roots are configurable so tests,
// replay mode and containers (a host /proc mounted elsewhere) can point it
// at another tree.
//
// O3: each interface's transport is cached while it stays present.
//
// O9: with StatsAt, each byte counter is also checked against the link
// speed read when its interface was found (glitch.go).
//
// O2: the file is opened once and re-read with pread into a buffer that is
// kept between reads and grows when the file outgrows it, and the parse
// reuses a Parser and the caller's slice, so a read allocates nothing once
// every interface name has been seen.

package netio

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

// procBufInitial is the read buffer's first size. /proc/net/dev is about
// 120 bytes per interface; the buffer doubles until the whole file fits
// (TESTING.md P16). A variable so tests can start it small.
var procBufInitial = 4096

// ProcProvider reads NIC counters from a procfs root. It is safe for
// concurrent use; reads are serialized.
type ProcProvider struct {
	mu                sync.Mutex
	procRoot, sysRoot string
	path              string
	f                 *os.File
	buf               []byte
	parser            Parser
	malformed         atomic.Uint64
	glitches          []Glitch // found by StatsAt, not yet taken (O9)
}

// NewProcProvider returns a provider reading <procRoot>/net/dev and
// <sysRoot>/class/net.
func NewProcProvider(procRoot, sysRoot string) *ProcProvider {
	p := &ProcProvider{}
	p.SetRoots(procRoot, sysRoot)
	return p
}

// SetRoots points the provider at another tree (used by replay mode between
// steps). The file is reopened on the next read, even if the roots are
// unchanged, so a replaced file is never read through a stale descriptor.
// Cached transports are kept: replay steps are snapshots of one host.
func (p *ProcProvider) SetRoots(procRoot, sysRoot string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.procRoot, p.sysRoot = procRoot, sysRoot
	p.path = filepath.Join(procRoot, "net", "dev")
	p.closeLocked()
}

// Close releases the kept-open file. The provider reopens it if used again.
func (p *ProcProvider) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closeLocked()
}

func (p *ProcProvider) closeLocked() error {
	if p.f == nil {
		return nil
	}
	err := p.f.Close()
	p.f = nil
	return err
}

// SysRoot returns the sysfs root in use.
func (p *ProcProvider) SysRoot() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sysRoot
}

// Malformed returns how many /proc/net/dev lines have been rejected so far.
func (p *ProcProvider) Malformed() uint64 { return p.malformed.Load() }

// Stats implements NetworkStatsProvider. The returned slice is the
// caller's; the sampler uses StatsInto to avoid allocating it.
func (p *ProcProvider) Stats(include []string) ([]InterfaceStat, error) {
	return p.StatsInto(include, nil)
}

// StatsInto reads every included interface into dst[:0] and returns it.
func (p *ProcProvider) StatsInto(include []string, dst []InterfaceStat) ([]InterfaceStat, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.statsLocked(include, dst)
}

func (p *ProcProvider) statsLocked(include []string, dst []InterfaceStat) ([]InterfaceStat, error) {
	data, err := p.readLocked()
	if err != nil {
		return dst[:0], fmt.Errorf("read net/dev: %w", err)
	}
	stats, bad := p.parser.Parse(data, include, dst)
	if bad > 0 {
		p.malformed.Add(uint64(bad))
	}
	p.applyTransport(stats)
	return stats, nil
}

// applyTransport sets each interface's transport from the cache (O3). It is
// detected under the sysfs root when an interface is first seen and again
// when it comes back after missing from a read, since a name can then
// belong to a different device (TESTING.md S11). While an interface stays
// present its transport is not read again: a netdev's device does not
// change while it exists. stats must be the last Parse's output.
func (p *ProcProvider) applyTransport(stats []InterfaceStat) {
	for i, e := range p.parser.entries {
		if e.transport == 0 || e.back {
			p.detect(e)
		}
		stats[i].Transport = transportNames[e.transport]
	}
}

// detect reads e's transport and, for the glitch check (O9), its link
// speed; the check starts over.
func (p *ProcProvider) detect(e *nameEntry) {
	e.transport = transportCode(DetectTransport(p.sysRoot, e.name))
	if e.g == nil {
		e.g = new(glitchState)
	}
	e.g.mbps, _ = LinkSpeedMbps(p.sysRoot, e.name)
	e.g.valid = false
}

// readLocked returns the whole file, read with pread from offset 0 through
// the kept-open descriptor. A failed read closes the descriptor, so the next
// read opens the file again (it may have been missing, TESTING.md P14).
func (p *ProcProvider) readLocked() ([]byte, error) {
	if p.f == nil {
		f, err := os.Open(p.path)
		if err != nil {
			return nil, err
		}
		p.f = f
	}
	if len(p.buf) == 0 {
		p.buf = make([]byte, procBufInitial)
	}
	off := 0
	for {
		n, err := p.f.ReadAt(p.buf[off:], int64(off))
		off += n
		if errors.Is(err, io.EOF) {
			return p.buf[:off], nil
		}
		if err != nil {
			p.closeLocked()
			return nil, err
		}
		if off == len(p.buf) {
			// Full: the file may be longer. Grow and read on (P16).
			grown := make([]byte, 2*len(p.buf))
			copy(grown, p.buf[:off])
			p.buf = grown
		}
	}
}

// MalformedCounter is implemented by providers that count rejected input.
type MalformedCounter interface {
	Malformed() uint64
}

// StatsIntoer is implemented by providers that can fill a caller's slice
// instead of allocating one per read. The sampler uses it when available.
type StatsIntoer interface {
	StatsInto(include []string, dst []InterfaceStat) ([]InterfaceStat, error)
}
