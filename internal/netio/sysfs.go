// Added in the AI-Century fork: interface metadata read from a sysfs root
// (docs/CONTRACT.md §2). Rooted so tests and replay mode can point it at a
// fixture tree.

package netio

import (
	"os"
	"path/filepath"
)

// DetectTransport infers an interface's transport: "infiniband" when
// <sysRoot>/class/net/<iface>/device/infiniband exists (any error counts as
// absent), otherwise from the name prefix: ib → infiniband, efa → efa,
// eth/en → ethernet, anything else → unknown.
func DetectTransport(sysRoot, iface string) string {
	if _, err := os.Stat(filepath.Join(sysRoot, "class", "net", iface, "device", "infiniband")); err == nil {
		return "infiniband"
	}
	switch {
	case hasPrefix(iface, []string{"ib"}):
		return "infiniband"
	case hasPrefix(iface, []string{"efa"}):
		return "efa"
	case hasPrefix(iface, []string{"eth", "en"}):
		return "ethernet"
	default:
		return "unknown"
	}
}

// LinkSpeedMbps reads <sysRoot>/class/net/<iface>/speed. It returns the
// negotiated speed in Mbit/s and true only for a value > 0; -1 (link down),
// an empty or unparsable file, a read error (some drivers return EINVAL) or
// a missing file all return false.
func LinkSpeedMbps(sysRoot, iface string) (int64, bool) {
	raw, err := os.ReadFile(filepath.Join(sysRoot, "class", "net", iface, "speed"))
	if err != nil {
		return 0, false
	}
	return parseSpeed(raw)
}

func parseSpeed(raw []byte) (int64, bool) {
	b := raw
	for len(b) > 0 && (isSpace(b[0]) || b[0] == '\n') {
		b = b[1:]
	}
	for len(b) > 0 && (isSpace(b[len(b)-1]) || b[len(b)-1] == '\n') {
		b = b[:len(b)-1]
	}
	neg := false
	if len(b) > 0 && (b[0] == '-' || b[0] == '+') {
		neg = b[0] == '-'
		b = b[1:]
	}
	v, ok := parseU64(b)
	if !ok || neg || v == 0 || v > 1<<63-1 {
		return 0, false
	}
	return int64(v), true
}
