package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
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
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

//go:embed templates/* static/*
var embeddedFiles embed.FS

var tmpl *template.Template

func init() {
	// The template's {{hvoRUM}} head slot carries HVO's browser snippet plus
	// the Web Vitals collector (see vitals.go).
	tmpl = template.Must(template.New("index.html").Funcs(template.FuncMap{
		"hvoRUM": headSnippet,
		"pct":    func(f float64) string { return fmt.Sprintf("%.1f%%", f*100) },
	}).ParseFS(embeddedFiles, "templates/index.html"))
}

// Server holds runtime state and simple in-memory metrics
type Server struct {
	startTime time.Time
	reqTotal  uint64
	// last request duration in ms
	lastReqMs int64

	// sliding window of per-second counts and latency bands (last 60 seconds)
	mu      sync.Mutex
	buckets [60]uint64
	latency [latencyCols][latencyRows]uint32
	idx     int

	// recent requests, newest at recentNext-1
	recentMu   sync.Mutex
	recent     [recentCapacity]recentRequest
	recentNext int
	recentLen  int

	// dependency checks
	checksMu sync.RWMutex
	checks   []checkResult

	// draining is set on SIGTERM: probes keep working, real traffic gets 503
	// so the load balancer can move it before the process exits.
	draining int32

	// closed when the process starts shutting down, to end SSE streams.
	shutdown chan struct{}
}

func NewServer() *Server {
	s := &Server{startTime: time.Now(), shutdown: make(chan struct{})}
	go s.rotateLoop()
	return s
}

func (s *Server) rotateLoop() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.mu.Lock()
		s.idx = (s.idx + 1) % len(s.buckets)
		s.buckets[s.idx] = 0
		s.latency[s.idx] = [latencyRows]uint32{}
		s.mu.Unlock()
	}
}

// recordRequest adds one request to the current second's counters and latency
// band. Keeping both updates under the same lock means the heatmap and the
// request sparkline always describe the same window.
func (s *Server) recordRequest(durationMs int64) {
	atomic.AddUint64(&s.reqTotal, 1)
	s.mu.Lock()
	s.buckets[s.idx]++
	if durationMs >= 0 {
		s.latency[s.idx][latencyBand(durationMs)]++
	}
	s.mu.Unlock()
	// Prometheus counter
	promRequests.Inc()
}

func (s *Server) requestsPerMinute() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sum uint64
	for _, v := range s.buckets {
		sum += v
	}
	return sum
}

// clientIP respects X-Forwarded-For / X-Real-IP when behind proxies/ingress.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		return strings.TrimSpace(parts[0])
	}
	if xr := r.Header.Get("X-Real-IP"); xr != "" {
		return xr
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// truncate bounds attacker-controlled strings kept in the 200-entry ring.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// testEndpointsEnabled gates the endpoints that exist only to poke the app
// (/toggle-ready, and the simulated delay/status of /ready). Off by default:
// on a public host any visitor could otherwise flip readiness and get the pod
// restarted, or hold connections open.
func testEndpointsEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("DEEPSIGHT_ALLOW_TEST_ENDPOINTS")))
	return v == "1" || v == "true" || v == "yes"
}

// Prometheus metrics (basic)
var (
	promRequests = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "requests_total",
		Help: "Total number of HTTP requests",
	})
	promLastReqMs = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "last_request_ms",
		Help: "Last request duration in milliseconds",
	})
)

// whoamiHandler returns machine-friendly request info similar to traefik/whoami
// but only mirrors a fixed set of headers, never credentials or cookies.
func (s *Server) whoamiHandler(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()

	hdrs := map[string]string{}
	for _, k := range []string{"Host", "User-Agent", "Accept", "Accept-Language", "Referer", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Proto"} {
		if v := r.Header.Get(k); v != "" {
			hdrs[k] = v
		}
	}

	out := map[string]interface{}{
		"hostname":  hostname,
		"client_ip": clientIP(r),
		"method":    r.Method,
		"path":      r.URL.Path,
		"headers":   hdrs,
	}
	if v := os.Getenv("VERSION"); v != "" {
		out["version"] = v
	}
	writeJSON(w, out)
}

func (s *Server) dashboardHandler(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// copy buckets under lock and compute bar heights for the template
	s.mu.Lock()
	buckets := make([]uint64, len(s.buckets))
	copy(buckets, s.buckets[:])
	s.mu.Unlock()

	// compute heights (pixels) for a small sparkline; cap to 120px
	heights := make([]int, len(buckets))
	max := uint64(1)
	for _, v := range buckets {
		if v > max {
			max = v
		}
	}
	scale := 1.0
	if max > 0 {
		// scale to max 120px
		scale = 120.0 / float64(max)
	}
	for i, v := range buckets {
		h := int(float64(v) * scale)
		if h < 2 {
			h = 2
		}
		heights[i] = h
	}

	// capture a small set of headers to show (omit sensitive ones)
	hdrs := map[string]string{}
	allowed := []string{"Host", "User-Agent", "Accept", "Accept-Language", "Referer", "X-Forwarded-For", "X-Real-IP"}
	for _, k := range allowed {
		if v := r.Header.Get(k); v != "" {
			hdrs[k] = v
		}
	}

	build := currentBuildInfo()
	build.StartTime = s.startTime.Format(time.RFC3339)
	build.Uptime = time.Since(s.startTime).Truncate(time.Second).String()

	data := map[string]interface{}{
		"StartTime":      s.startTime.Format(time.RFC3339),
		"Uptime":         time.Since(s.startTime).Truncate(time.Second).String(),
		"RequestsTotal":  atomic.LoadUint64(&s.reqTotal),
		"RequestsPerMin": s.requestsPerMinute(),
		"Hostname":       hostname,
		"GoVersion":      runtime.Version(),
		"NumGoroutine":   runtime.NumGoroutine(),
		"MemAllocMB":     float64(m.Alloc) / 1024.0 / 1024.0,
		"BarHeights":     heights,
		// client/request info for the dashboard
		"ClientIP":      clientIP(r),
		"ClientMethod":  r.Method,
		"ClientPath":    r.URL.Path,
		"ClientUA":      r.UserAgent(),
		"ClientHeaders": hdrs,
		// new panels
		"Build":         build,
		"SLO":           s.sloSummary(),
		"Recent":        s.recentSnapshot(20),
		"Checks":        s.checkSnapshot(),
		"TestEndpoints": build.TestEndpoints,
		"ChaosEnabled":  build.Chaos,
	}

	w.Header().Set("Cache-Control", "no-store")
	// Render to a buffer first: a template error must not leave a half page
	// behind with a misleading status code.
	var page bytes.Buffer
	if err := tmpl.Execute(&page, data); err != nil {
		log.Printf("render dashboard: %v", err)
		http.Error(w, "dashboard render failed", http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(page.Bytes())
}

// (env endpoint removed — sensitive envs are not exposed via HTTP)

// Echo endpoint removed (no longer exposed in UI)

func (s *Server) versionHandler(w http.ResponseWriter, r *http.Request) {
	build := currentBuildInfo()
	build.StartTime = s.startTime.Format(time.RFC3339)
	build.Uptime = time.Since(s.startTime).Truncate(time.Second).String()

	// Keep the original keys so existing consumers keep working, and add the
	// build/release fields flat for easy reading.
	info := map[string]interface{}{
		"go_version":     build.GoVersion,
		"start_time":     build.StartTime,
		"uptime":         build.Uptime,
		"version":        build.Version,
		"commit":         build.Commit,
		"commit_short":   build.CommitShort,
		"commit_time":    build.CommitTime,
		"dirty":          build.Dirty,
		"environment":    build.Environment,
		"tracing":        build.Tracing,
		"rum":            build.RUM,
		"module":         build.Module,
		"module_version": build.ModuleVersion,
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, info)
}

func (s *Server) buildHandler(w http.ResponseWriter, r *http.Request) {
	build := currentBuildInfo()
	build.StartTime = s.startTime.Format(time.RFC3339)
	build.Uptime = time.Since(s.startTime).Truncate(time.Second).String()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, build)
}

// readiness state toggled via /toggle-ready (only when explicitly enabled)
var readyFlag int32 = 1

func (s *Server) readyHandler(w http.ResponseWriter, r *http.Request) {
	// simulated delay or status is a test-only feature
	if testEndpointsEnabled() {
		if d := r.URL.Query().Get("delay"); d != "" {
			if ms, err := strconv.Atoi(d); err == nil && ms > 0 && ms <= 10_000 {
				time.Sleep(time.Duration(ms) * time.Millisecond)
			}
		}
		if st := r.URL.Query().Get("status"); st != "" {
			if code, err := strconv.Atoi(st); err == nil && code >= 400 && code <= 599 {
				http.Error(w, http.StatusText(code), code)
				return
			}
		}
	}

	if atomic.LoadInt32(&s.draining) == 1 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "draining"})
		return
	}
	if atomic.LoadInt32(&readyFlag) == 1 {
		writeJSON(w, map[string]string{"status": "ready"})
		return
	}
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "not ready"})
}

func (s *Server) toggleReadyHandler(w http.ResponseWriter, r *http.Request) {
	if !testEndpointsEnabled() {
		http.Error(w, "test endpoints are disabled (set DEEPSIGHT_ALLOW_TEST_ENDPOINTS=1)", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query().Get("set")
	if q == "true" || q == "1" || strings.ToLower(q) == "on" {
		atomic.StoreInt32(&readyFlag, 1)
	} else if q == "false" || q == "0" || strings.ToLower(q) == "off" {
		atomic.StoreInt32(&readyFlag, 0)
	} else {
		// flip
		if atomic.LoadInt32(&readyFlag) == 1 {
			atomic.StoreInt32(&readyFlag, 0)
		} else {
			atomic.StoreInt32(&readyFlag, 1)
		}
	}
	writeJSON(w, map[string]interface{}{"ready": atomic.LoadInt32(&readyFlag) == 1})
}

func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{
		"status": "ok",
		"uptime": time.Since(s.startTime).Truncate(time.Second).String(),
	}
	writeJSON(w, out)
}

func (s *Server) metricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	uptime := time.Since(s.startTime).Seconds()
	fmt.Fprintf(w, "uptime_seconds %d\n", int64(uptime))
	fmt.Fprintf(w, "requests_total %d\n", atomic.LoadUint64(&s.reqTotal))
	fmt.Fprintf(w, "requests_per_min %d\n", s.requestsPerMinute())
	fmt.Fprintf(w, "last_request_ms %d\n", atomic.LoadInt64(&s.lastReqMs))
	fmt.Fprintf(w, "goroutines %d\n", runtime.NumGoroutine())
}

// demoHandler is the only path chaos injection touches. Use it (or the load
// tester) to produce slow/failing requests that HVO can trace and group.
func (s *Server) demoHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"ok":      true,
		"message": "chaos target",
		"time":    time.Now().UTC(),
	})
}

func (s *Server) recentHandler(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= recentCapacity {
			limit = n
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"slo":      s.sloSummary(),
		"requests": s.recentSnapshot(limit),
	})
}

// sseHandler streams periodic server-side events (SSE) with light-weight runtime info
func (s *Server) sseHandler(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	ctx := r.Context()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdown:
			return
		case <-ticker.C:
			var m runtime.MemStats
			runtime.ReadMemStats(&m)

			s.mu.Lock()
			buckets := make([]uint64, len(s.buckets))
			copy(buckets, s.buckets[:])
			idx := s.idx
			s.mu.Unlock()

			// reorder buckets to chronological order (oldest..newest)
			n := len(buckets)
			counts := make([]uint64, n)
			for i := 0; i < n; i++ {
				counts[i] = buckets[(idx+1+i)%n]
			}

			// compute heights (same logic as dashboard) from ordered counts
			heights := make([]int, n)
			max := uint64(1)
			for _, v := range counts {
				if v > max {
					max = v
				}
			}
			scale := 1.0
			if max > 0 {
				scale = 120.0 / float64(max)
			}
			for i, v := range counts {
				h := int(float64(v) * scale)
				if h < 2 {
					h = 2
				}
				heights[i] = h
			}

			// small set of headers to expose
			hdrs := map[string]string{}
			allowed := []string{"Host", "User-Agent", "Accept", "Accept-Language", "Referer", "X-Forwarded-For", "X-Real-IP"}
			for _, k := range allowed {
				if v := r.Header.Get(k); v != "" {
					hdrs[k] = v
				}
			}

			payload := map[string]interface{}{
				"requests_total":   atomic.LoadUint64(&s.reqTotal),
				"requests_per_min": s.requestsPerMinute(),
				"heights":          heights,
				"counts":           counts,
				"mem_alloc_mb":     float64(m.Alloc) / 1024.0 / 1024.0,
				"goroutines":       runtime.NumGoroutine(),
				"uptime":           time.Since(s.startTime).Truncate(time.Second).String(),
				"client_ip":        clientIP(r),
				"client_headers":   hdrs,
				"client_method":    r.Method,
				"client_path":      r.URL.Path,
				"client_ua":        r.UserAgent(),
				"slo":              s.sloSummary(),
				"latency_heatmap":  s.latencyHeatmap(),
			}
			b, _ := json.Marshal(payload)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

// response writer wrapper to capture status
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	// Only the first header write counts, exactly like net/http: a later call
	// (e.g. http.Error after a partial render) must not rewrite history.
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// implement http.Flusher so middleware preserves streaming ability
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// probePath reports whether a path must keep working while draining.
func probePath(path string) bool {
	switch path {
	case "/health", "/ready", "/metrics", "/metrics-plain":
		return true
	}
	return false
}

func securityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("Permissions-Policy", "geolocation=(), microphone=(), camera=()")
	h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	// The page uses inline styles/scripts, loads HVO's RUM script, and posts
	// telemetry to the HVO collector. Everything else stays same-origin.
	h.Set("Content-Security-Policy",
		"default-src 'self'; "+
			"script-src 'self' 'unsafe-inline' https://portal.nalyx.dev; "+
			"style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data: blob:; "+
			"font-src 'self' data:; "+
			"connect-src 'self' https://api.nalyx.dev https://*.nalyx.dev; "+
			"worker-src 'self' blob:; "+
			"frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
}

// instrumentMiddleware applies security headers, per-visitor chaos, request
// accounting (log, in-memory ring, Prometheus) and drain behavior.
func instrumentMiddleware(next http.Handler, s *Server) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)

		if atomic.LoadInt32(&s.draining) == 1 && !probePath(r.URL.Path) {
			w.Header().Set("Connection", "close")
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}

		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		route := routeLabel(r.URL.Path)

		chaos := chaosFromRequest(r)
		chaosApplied := applyChaos(rec, r, chaos)
		if chaosApplied != "error" {
			promHTTPInFlight.Inc()
			next.ServeHTTP(rec, r)
			promHTTPInFlight.Dec()
		}

		dur := time.Since(start)
		ms := dur.Milliseconds()
		atomic.StoreInt64(&s.lastReqMs, ms)
		promLastReqMs.Set(float64(ms))
		s.recordRequest(ms)
		promHTTPRequests.WithLabelValues(r.Method, route, strconv.Itoa(rec.status)).Inc()
		promHTTPDuration.WithLabelValues(r.Method, route).Observe(dur.Seconds())

		s.addRecent(recentRequest{
			Time:       start,
			Method:     r.Method,
			Path:       truncate(r.URL.Path, 200),
			Route:      route,
			Status:     rec.status,
			DurationMs: ms,
			ClientIP:   clientIP(r),
			UserAgent:  truncate(r.UserAgent(), 160),
			Chaos:      chaosApplied,
		})

		// simple access log
		log.Printf("%s %s %s %d %dms", clientIP(r), r.Method, r.URL.Path, rec.status, ms)
	})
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

	mux := http.NewServeMux()
	mux.HandleFunc("/", srv.dashboardHandler)
	mux.HandleFunc("/health", srv.healthHandler)
	// Prometheus handler mounted at /metrics (standard)
	mux.Handle("/metrics", promhttp.Handler())
	// keep the original simple plain-text endpoint for debugging at /metrics-plain
	mux.HandleFunc("/metrics-plain", srv.metricsHandler)
	// SSE stream for live updates used by the dashboard
	mux.HandleFunc("/events", srv.sseHandler)
	mux.HandleFunc("/ready", srv.readyHandler)
	mux.HandleFunc("/toggle-ready", srv.toggleReadyHandler)
	mux.HandleFunc("/version", srv.versionHandler)
	mux.HandleFunc("/build", srv.buildHandler)
	mux.HandleFunc("/whoami", srv.whoamiHandler)
	mux.HandleFunc("/api/recent", srv.recentHandler)
	mux.HandleFunc("/api/checks", srv.checksHandler)
	mux.HandleFunc("/api/build", srv.buildHandler)
	mux.HandleFunc("/api/vitals", srv.vitalsHandler)
	mux.HandleFunc("/api/heatmap", srv.heatmapHandler)
	mux.HandleFunc("/chaos", srv.chaosHandler)
	mux.HandleFunc("/demo", srv.demoHandler)

	// pprof endpoints (useful for debugging)
	// Go's profiler exposes internals and can pin a CPU on request: only
	// when asked for (DEEPSIGHT_PPROF=1), never by default on a public host.
	if os.Getenv("DEEPSIGHT_PPROF") == "1" {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}

	// serve static assets from embedded filesystem (use subdir)
	var staticFS http.FileSystem
	if sub, err := fs.Sub(embeddedFiles, "static"); err == nil {
		staticFS = http.FS(sub)
	} else {
		// fallback to root FS (should not normally happen)
		staticFS = http.FS(embeddedFiles)
	}
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(staticFS)))

	// register Prometheus metrics (some depend on srv, do after it's created)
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

	addr := fmt.Sprintf(":%d", port)
	// wrap with tracing, security/accounting middleware
	handler := traced(instrumentMiddleware(mux, srv),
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
