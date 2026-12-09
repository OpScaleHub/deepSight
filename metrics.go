package main

// Prometheus collectors beyond the small set kept for backwards compatibility.
// Labels are deliberately low-cardinality: method, normalized route, status.

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
)

var (
	promHTTPRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "deepsight_http_requests_total",
		Help: "HTTP requests by method, route and status code",
	}, []string{"method", "route", "status"})

	promHTTPDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "deepsight_http_request_duration_seconds",
		Help:    "HTTP request latency by method and route",
		Buckets: []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
	}, []string{"method", "route"})

	promHTTPInFlight = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "deepsight_http_in_flight_requests",
		Help: "Requests currently being served",
	})

	promCheckUp = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "deepsight_dependency_up",
		Help: "1 when the configured dependency check succeeded, 0 otherwise",
	}, []string{"name"})

	promCheckLatency = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "deepsight_dependency_latency_ms",
		Help: "Last measured latency of a configured dependency check",
	}, []string{"name"})

	promBuildInfo = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "deepsight_build_info",
		Help: "Always 1; labels carry the running version, commit and environment",
	}, []string{"version", "commit", "environment"})
)

// registerExtraMetrics registers the browser vitals and build info collectors
// and publishes the build info for this process.
func registerExtraMetrics() {
	prometheus.MustRegister(promWebVitalMs, promWebVitalCLS, promBuildInfo)
	b := currentBuildInfo()
	promBuildInfo.WithLabelValues(b.Version, b.CommitShort, b.Environment).Set(1)
}

var knownRoutes = map[string]bool{
	"/":              true,
	"/health":        true,
	"/ready":         true,
	"/version":       true,
	"/whoami":        true,
	"/metrics":       true,
	"/metrics-plain": true,
	"/events":        true,
	"/toggle-ready":  true,
	"/api/recent":    true,
	"/api/checks":    true,
	"/api/build":     true,
	"/api/vitals":    true,
	"/api/heatmap":   true,
	"/build":         true,
	"/chaos":         true,
	"/demo":          true,
}

// routeLabel keeps metric cardinality bounded: known endpoints keep their
// name, everything else is bucketed.
func routeLabel(path string) string {
	if knownRoutes[path] {
		return path
	}
	switch {
	case strings.HasPrefix(path, "/static/"):
		return "/static/*"
	case strings.HasPrefix(path, "/debug/pprof"):
		return "/debug/pprof/*"
	default:
		return "other"
	}
}
