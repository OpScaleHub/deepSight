package main

// HTTP handlers and the dashboard template.

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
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

// whoamiHandler returns machine-friendly request info similar to traefik/whoami
// but only mirrors a fixed set of headers, never credentials or cookies.
func (s *Server) whoamiHandler(w http.ResponseWriter, r *http.Request) {
	hostname, _ := os.Hostname()

	out := map[string]interface{}{
		"hostname":  hostname,
		"client_ip": clientIP(r),
		"method":    r.Method,
		"path":      r.URL.Path,
		"headers":   pickHeaders(r, whoamiHeaders),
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

	// sparkline bars, oldest to newest, same as the live /events stream
	heights := sparkHeights(s.orderedBuckets())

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
		"ClientHeaders": pickHeaders(r, dashboardHeaders),
		// new panels
		"Build":         build,
		"SLO":           s.sloSummary(),
		"Recent":        s.recentSnapshot(20),
		"Checks":        s.checkSnapshot(),
		"TestEndpoints": build.TestEndpoints,
		"ChaosEnabled":  build.Chaos,
		"ChaosPaused":   s.chaosPaused(),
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

// buildHandler serves /api/build (and the deprecated /build alias).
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

// metricsHandler is the legacy plain-text metrics page, served at the
// deprecated /metrics-plain. Use /metrics (Prometheus) instead.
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

			// chronological counts (oldest..newest) and their bar heights
			counts := s.orderedBuckets()

			payload := map[string]interface{}{
				"requests_total":   atomic.LoadUint64(&s.reqTotal),
				"requests_per_min": s.requestsPerMinute(),
				"heights":          sparkHeights(counts),
				"counts":           counts,
				"mem_alloc_mb":     float64(m.Alloc) / 1024.0 / 1024.0,
				"goroutines":       runtime.NumGoroutine(),
				"uptime":           time.Since(s.startTime).Truncate(time.Second).String(),
				"client_ip":        clientIP(r),
				"client_headers":   pickHeaders(r, dashboardHeaders),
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
