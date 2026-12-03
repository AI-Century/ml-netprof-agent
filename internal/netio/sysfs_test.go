// Added in the AI-Century fork: transport and link speed from a sysfs root
// (docs/CONTRACT.md §2).

package netio

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func mkfile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDetectTransport(t *testing.T) {
	sys := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sys, "class/net/eth2/device/infiniband"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A dangling symlink counts as absent.
	if err := os.MkdirAll(filepath.Join(sys, "class/net/eth3/device"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sys, "nowhere"), filepath.Join(sys, "class/net/eth3/device/infiniband")); err != nil {
		t.Fatal(err)
	}
	for iface, want := range map[string]string{
		"eth2": "infiniband", "eth3": "ethernet", "ib0": "infiniband", "efa0": "efa",
		"eth0": "ethernet", "enp1s0": "ethernet", "wlan0": "unknown", "bond0": "unknown",
	} {
		if got := DetectTransport(sys, iface); got != want {
			t.Errorf("DetectTransport(%s) = %s, want %s", iface, got, want)
		}
	}
}

func TestLinkSpeedMbps(t *testing.T) {
	sys := t.TempDir()
	cases := map[string]struct {
		body string
		want int64
		ok   bool
	}{
		"a": {"1000\n", 1000, true}, "b": {"400000", 400000, true}, "c": {" 100000 \n", 100000, true},
		"d": {"-1\n", 0, false}, "e": {"0\n", 0, false}, "f": {"garbage", 0, false}, "g": {"", 0, false},
		"h": {"99999999999999999999", 0, false}, "i": {"+25000\n", 25000, true}, "j": {"9223372036854775808", 0, false},
	}
	for iface, c := range cases {
		mkfile(t, filepath.Join(sys, "class/net", iface, "speed"), c.body)
	}
	for iface, c := range cases {
		got, ok := LinkSpeedMbps(sys, iface)
		if got != c.want || ok != c.ok {
			t.Errorf("speed %q = %d, %v; want %d, %v", c.body, got, ok, c.want, c.ok)
		}
	}
	if _, ok := LinkSpeedMbps(sys, "missing"); ok {
		t.Error("missing speed file reported a speed")
	}
}

// TestLinkSpeedEINVAL reads the real /sys/class/net/lo/speed, which the
// loopback driver answers with EINVAL (S10).
func TestLinkSpeedEINVAL(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs Linux sysfs")
	}
	if _, err := os.Stat("/sys/class/net/lo/speed"); err != nil {
		t.Skip("no /sys/class/net/lo/speed")
	}
	if _, err := os.ReadFile("/sys/class/net/lo/speed"); err == nil {
		t.Skip("this kernel answers lo's speed without an error")
	}
	if v, ok := LinkSpeedMbps("/sys", "lo"); ok {
		t.Errorf("got %d from a file that fails to read", v)
	}
}
