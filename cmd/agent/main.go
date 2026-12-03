// Command agent runs the ml-netprof monitoring agent.
// It exposes a Prometheus /metrics endpoint with network interface counters
// collected via a platform-specific implementation selected at compile time.
//
// AI-Century fork: NIC counters are read by a fixed-rate sampler into a ring
// buffer (internal/sampler) and /metrics serves the newest buffered sample,
// so the scrape interval no longer sets the resolution. Samples can also be
// written as JSONL in compute-sweep's tracer format (-jsonl), and -replay
// runs the whole pipeline over a recorded tree for the conformance tests.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/AI-Century/ml-netprof-agent/internal/collector"
	"github.com/AI-Century/ml-netprof-agent/internal/config"
	"github.com/AI-Century/ml-netprof-agent/internal/jsonl"
	"github.com/AI-Century/ml-netprof-agent/internal/netio"
	"github.com/AI-Century/ml-netprof-agent/internal/replay"
	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
	"github.com/prometheus/client_golang/prometheus"
	promcollectors "github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Version is written to the JSONL start line.
const Version = "0.1.0"

func main() {
	cfgPath := flag.String("config", "configs/agent_default.yaml", "path to agent config file")
	rateHz := flag.Float64("rate-hz", 0, "sampling rate in Hz; overrides sampler.rate_hz when > 0")
	procRoot := flag.String("proc-root", "/proc", "procfs root to read net/dev from (Linux)")
	sysRoot := flag.String("sys-root", "/sys", "sysfs root to read class/net from (Linux)")
	jsonlPath := flag.String("jsonl", "", "also write samples as JSONL (compute-sweep tracer format) to this file")
	flushMs := flag.Int("jsonl-flush-ms", 200, "how often the JSONL writer drains the ring buffer")
	duration := flag.Duration("duration", 0, "stop after this long (0 = run until SIGINT/SIGTERM)")
	listen := flag.String("listen", "", "override agent.listen_address; \"off\" disables the HTTP server")
	replayDir := flag.String("replay", "", "replay a conformance scenario directory instead of reading the host")
	metricsOut := flag.String("metrics-out", "", "with -replay: write the /metrics exposition here after the last sample")
	checkConfig := flag.Bool("check-config", false, "load and validate the config, then exit")
	flag.Parse()

	if *replayDir != "" {
		if *jsonlPath == "" {
			log.Fatal("-replay needs -jsonl")
		}
		if err := replay.Run(*replayDir, *jsonlPath, *metricsOut, "go", Version); err != nil {
			log.Fatalf("replay: %v", err)
		}
		return
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if *rateHz > 0 {
		cfg.Sampler.RateHz = *rateHz
	}
	if err := sampler.ValidateConfig(cfg.Sampler.RateHz, cfg.Sampler.BufferSeconds); err != nil {
		log.Fatalf("config: %v", err)
	}
	if *checkConfig {
		fmt.Println("config ok")
		return
	}
	if *listen != "" {
		cfg.Agent.ListenAddress = *listen
	}

	provider := newProvider(*procRoot, *sysRoot)
	smp, err := sampler.New(provider, sampler.Config{
		RateHz:        cfg.Sampler.RateHz,
		BufferSeconds: cfg.Sampler.BufferSeconds,
		Include:       cfg.Network.IncludeInterfaces,
	})
	if err != nil {
		log.Fatalf("sampler: %v", err)
	}
	if *jsonlPath != "" {
		smp.EnableGlitchEvents() // glitch lines in the JSONL (O9)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *duration)
		defer cancel()
	}
	sampled := make(chan struct{})
	go func() { smp.Run(ctx); close(sampled) }()
	log.Printf("sampling NIC counters at %g Hz (period %v), ring buffer of %d samples",
		smp.RateHz(), smp.Period(), smp.Ring().Cap())

	written := make(chan error, 1)
	if *jsonlPath != "" {
		go func() {
			written <- writeJSONL(ctx, smp, sampled, *jsonlPath, *sysRoot, time.Duration(*flushMs)*time.Millisecond)
		}()
	} else {
		go func() { <-sampled; written <- nil }()
	}

	if cfg.Agent.ListenAddress != "off" {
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
		srv := &http.Server{Addr: cfg.Agent.ListenAddress, Handler: mux}
		go func() {
			log.Printf("ml-netprof agent listening on %s", cfg.Agent.ListenAddress)
			if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Fatalf("HTTP server: %v", err)
			}
		}()
		defer srv.Close()
	}

	if err := <-written; err != nil {
		log.Fatalf("jsonl: %v", err)
	}
	st := smp.Stats()
	log.Printf("stopped: %d samples, %d missed deadlines, %d read errors, %d degraded gaps",
		st.Samples, st.MissedDeadlines, st.ReadErrors, st.DegradedGaps)
}

// newProvider returns the host's NIC counter source. On Linux it reads the
// given roots; elsewhere (macOS development) the platform provider.
func newProvider(procRoot, sysRoot string) netio.NetworkStatsProvider {
	if runtime.GOOS == "linux" {
		return netio.NewProcProvider(procRoot, sysRoot)
	}
	return netio.NewProvider()
}

// writeJSONL drains the ring to path every flush until sampling stops, then
// writes the end line.
func writeJSONL(ctx context.Context, smp *sampler.Sampler, sampled <-chan struct{}, path, sysRoot string, flush time.Duration) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Wait for the sampler to fix its origin before writing the start line.
	var mono int64
	var wall time.Time
	for {
		if mono, wall = smp.Origin(); !wall.IsZero() {
			break
		}
		select {
		case <-sampled:
			mono, wall = smp.Origin()
		case <-time.After(time.Millisecond):
			continue
		}
		break
	}
	w := jsonl.New(f, 1024)
	w.SetGlitchSource(smp.TakeGlitchEvents)
	si := replay.StartInfo(smp, sysRoot, "go", Version)
	si.MonoOrigin, si.WallOrigin = mono, wall.UnixNano()
	if err := w.Start(si); err != nil {
		return err
	}
	t := time.NewTicker(flush)
	defer t.Stop()
	for done := false; !done; {
		select {
		case <-sampled:
			done = true
		case <-t.C:
		}
		if _, err := w.Drain(smp.Ring()); err != nil {
			return err
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	st := smp.Stats()
	var malformed uint64
	if m, ok := smp.Source().(netio.MalformedCounter); ok {
		malformed = m.Malformed()
	}
	end := st.LastSampleT
	if end == 0 {
		end = mono
	}
	if err := w.End(jsonl.EndInfo{MonoNs: end, Samples: st.Samples, Missed: st.MissedDeadlines,
		ReadErrors: st.ReadErrors, Malformed: malformed, Degraded: st.DegradedGaps}); err != nil {
		return err
	}
	return f.Close()
}
