package main

// Middleware: security headers, request accounting, drain behaviour and
// deprecation notices.

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"
)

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

// deprecated keeps a route working but tells clients where to go instead:
// a Deprecation header plus a Link to the successor (RFC 8288).
func deprecated(successor string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Deprecation", "true")
		h.Set("Link", fmt.Sprintf("<%s>; rel=\"successor-version\"", successor))
		next.ServeHTTP(w, r)
	})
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
		chaosApplied := applyChaos(rec, r, chaos, s.chaosPaused())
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
