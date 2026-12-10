package main

// Server state: request counters, the 60-second window, and small helpers
// shared by the handlers.

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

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

// Legacy Prometheus metrics, kept so existing dashboards keep working. New
// dashboards should use the labelled collectors in metrics.go.
var (
	promRequests = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "requests_total",
		Help: "Deprecated: use deepsight_http_requests_total. Total number of HTTP requests",
	})
	promLastReqMs = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "last_request_ms",
		Help: "Deprecated: use deepsight_http_request_duration_seconds. Last request duration in milliseconds",
	})
)
