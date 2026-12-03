package config

import (
	"os"
	"path/filepath"
	"reflect"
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

// K04, K07, K09–K11 (O11): defaults fill what a file leaves out, a present
// section overrides only its own keys, an empty section keeps its defaults,
// keys are matched exactly and values must have the field's type.
func TestK09DecodeLikeRust(t *testing.T) {
	c, err := load(t, "sampler:\n  rate_hz: 1000\nnetwork:\n  include_interfaces: [eth, ib]\n")
	if err != nil {
		t.Fatal(err)
	}
	want := Defaults()
	want.Sampler.RateHz = 1000
	want.Network.IncludeInterfaces = []string{"eth", "ib"}
	if !reflect.DeepEqual(*c, want) {
		t.Fatalf("got %+v\nwant %+v", *c, want)
	}
	for _, doc := range []string{"", "\n  \n", "sampler:\nagent:\n", "# only a comment\n", "Sampler:\n  Rate_Hz: 5\n"} {
		c, err := load(t, doc)
		if err != nil {
			t.Fatalf("%q: %v", doc, err)
		}
		if !reflect.DeepEqual(*c, Defaults()) {
			t.Fatalf("%q: got %+v, want the defaults", doc, *c)
		}
	}
	for _, doc := range []string{"sampler:\n  rate_hz: \"100\"\n", "sampler:\n  rate_hz: [1]\n", "sampler: 5\n",
		"nvlink:\n  watch_interval_ms: 1.5\n", "agent: [\n"} {
		if _, err := load(t, doc); err == nil {
			t.Fatalf("%q: accepted", doc)
		}
	}
	// The shipped default file gives exactly the defaults.
	c, err = Load("../../configs/agent_default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want = Defaults()
	want.Network.IncludeInterfaces = []string{} // the file says [], not nothing
	if !reflect.DeepEqual(*c, want) {
		t.Fatalf("configs/agent_default.yaml: got %+v, want %+v", *c, want)
	}
}
