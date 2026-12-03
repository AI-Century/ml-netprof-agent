//go:build linux && infiniband && nvlink

package collector

import (
	"github.com/AI-Century/ml-netprof-agent/internal/config"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/prometheus/client_golang/prometheus"
)

// Register adds all active collectors to reg for a full Linux build
// (Ethernet + InfiniBand + NVLink). Fails loudly if either hardware
// subsystem is absent at startup.
func Register(reg *prometheus.Registry, cfg *config.Config, provider netio.NetworkStatsProvider) {
	reg.MustRegister(
		NewNetIOCollector(provider, cfg.Network.IncludeInterfaces),
		NewInfinibandCollector(cfg.Infiniband.SysfsPath),
		NewNVLinkCollector(cfg.NVLink.DCGMHostengine, cfg.NVLink.WatchInterval()),
		NewPCIeCollector(cfg.NVLink.WatchInterval()),
	)
}
