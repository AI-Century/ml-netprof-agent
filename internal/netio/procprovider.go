// Added in the AI-Century fork: the NIC counter source behind the sampler on
// Linux, reading <procRoot>/net/dev with ParseProcNetDev and detecting each
// interface's transport under <sysRoot>. Roots are configurable so tests,
// replay mode and containers (a host /proc mounted elsewhere) can point it
// at another tree.

package netio

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
)

// ProcProvider reads NIC counters from a procfs root.
type ProcProvider struct {
	procRoot, sysRoot string
	malformed         atomic.Uint64
}

// NewProcProvider returns a provider reading <procRoot>/net/dev and
// <sysRoot>/class/net.
func NewProcProvider(procRoot, sysRoot string) *ProcProvider {
	return &ProcProvider{procRoot: procRoot, sysRoot: sysRoot}
}

// SetRoots points the provider at another tree (used by replay mode between
// steps). It must not be called concurrently with Stats.
func (p *ProcProvider) SetRoots(procRoot, sysRoot string) {
	p.procRoot, p.sysRoot = procRoot, sysRoot
}

// SysRoot returns the sysfs root in use.
func (p *ProcProvider) SysRoot() string { return p.sysRoot }

// Malformed returns how many /proc/net/dev lines have been rejected so far.
func (p *ProcProvider) Malformed() uint64 { return p.malformed.Load() }

// Stats implements NetworkStatsProvider.
func (p *ProcProvider) Stats(include []string) ([]InterfaceStat, error) {
	data, err := os.ReadFile(filepath.Join(p.procRoot, "net", "dev"))
	if err != nil {
		return nil, fmt.Errorf("read net/dev: %w", err)
	}
	stats, bad := ParseProcNetDev(data, include)
	if bad > 0 {
		p.malformed.Add(uint64(bad))
	}
	for i := range stats {
		stats[i].Transport = DetectTransport(p.sysRoot, stats[i].Name)
	}
	return stats, nil
}

// MalformedCounter is implemented by providers that count rejected input.
type MalformedCounter interface {
	Malformed() uint64
}
