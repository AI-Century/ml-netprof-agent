// Package config loads and validates the agent's YAML configuration.
package config

import (
	"bytes"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Config holds all agent configuration.
type Config struct {
	Agent      AgentConfig      `yaml:"agent"`
	Network    NetworkConfig    `yaml:"network"`
	Infiniband InfinibandConfig `yaml:"infiniband"`
	NVLink     NVLinkConfig     `yaml:"nvlink"`
	Sampler    SamplerConfig    `yaml:"sampler"`
}

// AgentConfig controls the HTTP listener.
type AgentConfig struct {
	ListenAddress string `yaml:"listen_address"`
}

// NetworkConfig controls which network interfaces are collected.
type NetworkConfig struct {
	// IncludeInterfaces is a list of interface name prefixes to include.
	// An empty list means all non-loopback interfaces are included.
	IncludeInterfaces []string `yaml:"include_interfaces"`
}

// InfinibandConfig controls the InfiniBand sysfs collector.
// There is no Enabled flag — the build tag (-tags infiniband) is the switch.
// If the driver is absent at startup the agent exits loudly.
type InfinibandConfig struct {
	SysfsPath string `yaml:"sysfs_path"`
}

// NVLinkConfig controls the DCGM NVLink collector.
// There is no Enabled flag — the build tag (-tags nvlink) is the switch.
// If DCGM is absent at startup the agent exits loudly.
type NVLinkConfig struct {
	// DCGMHostengine is the address of a running dcgm-hostengine process
	// (e.g. "localhost:5555"). Leave empty to use DCGM embedded mode.
	DCGMHostengine string `yaml:"dcgm_hostengine"`
	// WatchIntervalMs is how often DCGM refreshes the NVLink and PCIe fields
	// (O5). At least 100; default 1000. DCGM's own default is 30 s.
	WatchIntervalMs int `yaml:"watch_interval_ms"`
}

// WatchInterval returns WatchIntervalMs as a duration.
func (c NVLinkConfig) WatchInterval() time.Duration {
	return time.Duration(c.WatchIntervalMs) * time.Millisecond
}

// SamplerConfig controls the fixed-rate sampler (added in the AI-Century
// fork, O1). NIC counters are read at RateHz into a ring buffer holding
// BufferSeconds of samples; /metrics serves the newest sample.
type SamplerConfig struct {
	RateHz        float64 `yaml:"rate_hz"`
	BufferSeconds float64 `yaml:"buffer_seconds"`
}

// Defaults returns the configuration used for every key a file leaves out.
func Defaults() Config {
	return Config{
		Agent:      AgentConfig{ListenAddress: ":9100"},
		Infiniband: InfinibandConfig{SysfsPath: "/sys/class/infiniband"},
		NVLink:     NVLinkConfig{WatchIntervalMs: 1000},
		Sampler:    SamplerConfig{RateHz: 100, BufferSeconds: 30},
	}
}

// Load reads a YAML file at path and returns a Config with defaults applied
// for any fields not present in the file.
//
// O11: the file is decoded with gopkg.in/yaml.v3 instead of viper, as the
// Rust collector decodes it with serde: keys are matched exactly, unknown
// keys are ignored, and a value must have the field's type, so a quoted
// number (rate_hz: "100") is an error in both (docs/TESTING.md K07). An
// empty file, or a section that is present but empty, keeps the defaults.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	cfg := Defaults()
	if len(bytes.TrimSpace(raw)) > 0 {
		var f file
		if err := yaml.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("parse config %q: %w", path, err)
		}
		if err := f.apply(&cfg); err != nil {
			return nil, fmt.Errorf("parse config %q: %w", path, err)
		}
	}

	if cfg.NVLink.WatchIntervalMs < 100 {
		return nil, fmt.Errorf("config %q: nvlink.watch_interval_ms must be at least 100, so DCGM's own polling stays cheap; got %d", path, cfg.NVLink.WatchIntervalMs)
	}
	return &cfg, nil
}

// file is the YAML document with each section kept as a node, so a section
// that is absent or empty (null) leaves its defaults in place, and one that
// is present overrides only the keys it has.
type file struct {
	Agent      yaml.Node `yaml:"agent"`
	Network    yaml.Node `yaml:"network"`
	Infiniband yaml.Node `yaml:"infiniband"`
	NVLink     yaml.Node `yaml:"nvlink"`
	Sampler    yaml.Node `yaml:"sampler"`
}

func (f *file) apply(c *Config) error {
	for _, s := range []struct {
		n   *yaml.Node
		out any
	}{
		{&f.Agent, &c.Agent}, {&f.Network, &c.Network}, {&f.Infiniband, &c.Infiniband},
		{&f.NVLink, &c.NVLink}, {&f.Sampler, &c.Sampler},
	} {
		if s.n.Kind == 0 || s.n.Tag == "!!null" {
			continue
		}
		// Decoding a mapping into a struct sets only the keys it has.
		if err := s.n.Decode(s.out); err != nil {
			return err
		}
	}
	return nil
}
