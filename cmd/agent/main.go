// Command agent runs the ml-netprof monitoring agent.
// It exposes a Prometheus /metrics endpoint with network interface counters
// collected via a platform-specific implementation selected at compile time.
//
// AI-Century fork: NIC counters are read by a fixed-rate sampler into a ring
// buffer (internal/sampler) and /metrics serves the newest buffered sample,
// so the scrape interval no longer sets the resolution.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/config"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
	"github.com/prometheus/client_golang/prometheus"
	promcollectors "github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	cfgPath := flag.String("config", "configs/agent_default.yaml", "path to agent config file")
	rateHz := flag.Float64("rate-hz", 0, "sampling rate in Hz; overrides sampler.rate_hz when > 0")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	// netio.NewProvider() is defined in internal/netio/linux.go or darwin.go,
	// resolved at compile time by the build tag for the target OS.
	provider := netio.NewProvider()

	if *rateHz > 0 {
		cfg.Sampler.RateHz = *rateHz
	}
	smp, err := sampler.New(provider, sampler.Config{
		RateHz:        cfg.Sampler.RateHz,
		BufferSeconds: cfg.Sampler.BufferSeconds,
		Include:       cfg.Network.IncludeInterfaces,
	})
	if err != nil {
		log.Fatalf("sampler: %v", err)
	}
	go smp.Run(context.Background())
	log.Printf("sampling NIC counters at %g Hz (period %v), ring buffer of %d samples",
		smp.RateHz(), smp.Period(), smp.Ring().Cap())

	reg := prometheus.NewRegistry()
	reg.MustRegister(promcollectors.NewGoCollector())
	reg.MustRegister(sampler.NewMetricsCollector(smp))
	// collector.Register is defined in one of register_*.go, selected at
	// compile time by the combination of OS and feature build tags. The NIC
	// collector gets the ring buffer's newest sample instead of the OS
	// provider; InfiniBand, NVLink and PCIe collectors still read on scrape.
	collector.Register(reg, cfg, sampler.NewLatestProvider(smp.Ring()))

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{
		EnableOpenMetrics: true,
	}))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	log.Printf("ml-netprof agent listening on %s", cfg.Agent.ListenAddress)
	if err := http.ListenAndServe(cfg.Agent.ListenAddress, mux); err != nil {
		log.Fatalf("HTTP server: %v", err)
	}
}
