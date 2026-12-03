//go:build linux

package netio

// NewProvider returns the Linux implementation of NetworkStatsProvider:
// /proc/net/dev parsed by ParseProcNetDev, transport from /sys/class/net.
// AI-Century fork: replaces gopsutil.IOCounters (see procnetdev.go).
func NewProvider() NetworkStatsProvider {
	return NewProcProvider("/proc", "/sys")
}

// detectTransportLinux is DetectTransport on the real /sys.
func detectTransportLinux(iface string) string {
	return DetectTransport("/sys", iface)
}
