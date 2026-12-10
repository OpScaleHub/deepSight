package main

// Wiring only: routes, metric registration and graceful shutdown. Handlers
// live in handlers.go, state in server.go, middleware in middleware.go.

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// newMux wires every route. Deprecated routes keep working but announce their
// successor (see deprecated in middleware.go).
func newMux(srv *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.dashboardHandler)
	mux.HandleFunc("/health", srv.healthHandler)
	mux.HandleFunc("/ready", srv.readyHandler)
	mux.HandleFunc("/toggle-ready", srv.toggleReadyHandler)
	mux.HandleFunc("/version", srv.versionHandler)
	mux.HandleFunc("/whoami", srv.whoamiHandler)
	mux.HandleFunc("/events", srv.sseHandler) // SSE stream used by the dashboard
	mux.HandleFunc("/chaos", srv.chaosHandler)
	mux.HandleFunc("/demo", srv.demoHandler)

	// metrics: Prometheus at /metrics is the standard endpoint
	mux.Handle("/metrics", promhttp.Handler())

	// JSON API
	mux.HandleFunc("/api/recent", srv.recentHandler)
	mux.HandleFunc("/api/checks", srv.checksHandler)
	mux.HandleFunc("/api/build", srv.buildHandler)
	mux.HandleFunc("/api/vitals", srv.vitalsHandler)
	mux.HandleFunc("/api/heatmap", srv.heatmapHandler)

	// Deprecated: still served, marked with Deprecation and Link headers.
	mux.Handle("/metrics-plain", deprecated("/metrics", http.HandlerFunc(srv.metricsHandler)))
	mux.Handle("/build", deprecated("/api/build", http.HandlerFunc(srv.buildHandler)))

	// Go's profiler exposes internals and can pin a CPU on request: only
	// when asked for (DEEPSIGHT_PPROF=1), never by default on a public host.
	if os.Getenv("DEEPSIGHT_PPROF") == "1" {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}

	// static assets come from the embedded filesystem
	var staticFS http.FileSystem
	if sub, err := fs.Sub(embeddedFiles, "static"); err == nil {
		staticFS = http.FS(sub)
	} else {
		// fallback to root FS (should not normally happen)
		staticFS = http.FS(embeddedFiles)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(staticFS)))
	return mux
}

// registerMetrics registers every Prometheus collector. Call it once: some
// collectors read from srv, so it runs after the server exists.
func registerMetrics(srv *Server) {
	prometheus.MustRegister(promRequests)
	prometheus.MustRegister(promLastReqMs)
	prometheus.MustRegister(promHTTPRequests)
	prometheus.MustRegister(promHTTPDuration)
	prometheus.MustRegister(promHTTPInFlight)
	prometheus.MustRegister(promCheckUp)
	prometheus.MustRegister(promCheckLatency)
	// browser Web Vitals histograms and the build info gauge
	registerExtraMetrics()
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "uptime_seconds",
		Help: "Server uptime in seconds",
	}, func() float64 { return time.Since(srv.startTime).Seconds() }))
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "requests_per_min",
		Help: "Requests received in the last 60 seconds",
	}, func() float64 { return float64(srv.requestsPerMinute()) }))
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "goroutines",
		Help: "Number of goroutines",
	}, func() float64 { return float64(runtime.NumGoroutine()) }))
}

func main() {
	defer tracing(context.Background())()
	// If built with modules that disable symbol table info, enable it for stack traces.
	_ = debug.SetGCPercent(100)

	port := 8080
	if p := os.Getenv("PORT"); p != "" {
		if v, err := strconv.Atoi(p); err == nil {
			port = v
		}
	}

	srv := NewServer()
	registerMetrics(srv)

	addr := fmt.Sprintf(":%d", port)
	// wrap with tracing, security/accounting middleware
	handler := traced(instrumentMiddleware(newMux(srv), srv),
		"/health", "/ready", "/metrics", "/metrics-plain", "/events",
		"/static", "/api/recent", "/api/checks", "/api/build", "/api/vitals")

	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout stays 0: SSE responses are long-lived.
		MaxHeaderBytes: 1 << 20,
	}

	// graceful shutdown
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	// Bind before starting the checks loop so its loopback self-check sees a
	// listening socket, and so a port conflict fails fast.
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("listen on %s: %v", addr, err)
	}
	go srv.checksLoop(context.Background())

	go func() {
		log.Printf("starting deepSight on %s\n", addr)
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server failed: %v", err)
		}
	}()

	<-stop
	log.Printf("shutting down server...")
	// Stop reporting ready first, give the load balancer a moment to notice,
	// then close SSE streams and shut down.
	atomic.StoreInt32(&srv.draining, 1)
	atomic.StoreInt32(&readyFlag, 0)
	time.Sleep(2 * time.Second)
	close(srv.shutdown)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("graceful shutdown: %v", err)
	}
	log.Printf("server stopped")
}
