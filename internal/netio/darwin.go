//go:build darwin

package netio

import (
	"fmt"
	"os/exec"
)

// darwinProvider reads per-interface byte and packet counters from
// `netstat -ibdnW` (O11: no longer through gopsutil, which ran the same
// command). Transport type is inferred from interface name patterns since
// macOS does not expose sysfs. macOS is for local development; it runs a
// process per read, so keep the rate low there.
type darwinProvider struct{}

// NewProvider returns the macOS implementation of NetworkStatsProvider.
// Called by main.go; resolved at compile time via the darwin build tag.
func NewProvider() NetworkStatsProvider {
	return &darwinProvider{}
}

func (p *darwinProvider) Stats(include []string) ([]InterfaceStat, error) {
	out, err := exec.Command("netstat", "-ibdnW").Output()
	if err != nil {
		return nil, fmt.Errorf("get interface counters: netstat: %w", err)
	}
	stats, _ := ParseNetstat(out, include)
	for i := range stats {
		stats[i].Transport = detectTransport(stats[i].Name)
	}
	return stats, nil
}

// detectTransport infers the transport type from the interface name on macOS.
// macOS does not expose sysfs, so name patterns are the only signal available.
//
//   - "ib*"        → "infiniband"
//   - "efa*"       → "efa"
//   - "en*","eth*" → "ethernet"
//   - anything else → "unknown"
func detectTransport(iface string) string {
	switch {
	case hasPrefix(iface, []string{"ib"}):
		return "infiniband"
	case hasPrefix(iface, []string{"efa"}):
		return "efa"
	case hasPrefix(iface, []string{"en", "eth"}):
		return "ethernet"
	default:
		return "unknown"
	}
}
