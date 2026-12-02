package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, yaml string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// D09: DCGM's watch interval defaults to 1 s and refuses anything under 100 ms.
func TestD09WatchInterval(t *testing.T) {
	c, err := load(t, "agent:\n  listen_address: \":9100\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.NVLink.WatchInterval(); got != time.Second {
		t.Fatalf("default %v, want 1s", got)
	}
	c, err = load(t, "nvlink:\n  watch_interval_ms: 250\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.NVLink.WatchInterval(); got != 250*time.Millisecond {
		t.Fatalf("got %v, want 250ms", got)
	}
	for _, bad := range []string{"99", "0", "-5"} {
		_, err := load(t, "nvlink:\n  watch_interval_ms: "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "watch_interval_ms") {
			t.Fatalf("watch_interval_ms %s: err %v, want a refusal", bad, err)
		}
	}
}
