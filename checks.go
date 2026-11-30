package main

// Optional dependency checks. Nothing is checked unless asked for, so the app
// behaves exactly like before when no configuration is present.
//
// Configure with DEEPSIGHT_CHECKS="name=url,name=url" and optionally
// DEEPSIGHT_CHECK_INTERVAL (Go duration, default 30s). HVO's own telemetry
// endpoints are added automatically when the platform injects them, which
// gives the dashboard something real to show on a deployed app.

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	checkTimeout      = 3 * time.Second
	maxChecks         = 8
	defaultCheckEvery = 30 * time.Second
)

type checkResult struct {
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Up        bool      `json:"up"`
	Status    int       `json:"status"`
	LatencyMs int64     `json:"latency_ms"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

type checkTarget struct {
	name string
	url  string
}

func configuredChecks() []checkTarget {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	// A loopback check proves the app's own HTTP stack is serving.
	targets := []checkTarget{{name: "self", url: "http://127.0.0.1:" + port + "/health"}}

	seen := map[string]bool{targets[0].url: true}
	add := func(name, raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seen[raw] || len(targets) >= maxChecks {
			return
		}
		seen[raw] = true
		targets = append(targets, checkTarget{name: name, url: raw})
	}

	for _, item := range strings.Split(os.Getenv("DEEPSIGHT_CHECKS"), ",") {
		name, raw, ok := strings.Cut(strings.TrimSpace(item), "=")
		if !ok {
			continue
		}
		add(strings.TrimSpace(name), raw)
	}

	if ep := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); ep != "" {
		add("tracing", ep)
	}
	if ep := os.Getenv("HVO_RUM_COLLECT_URL"); ep != "" {
		add("rum", ep)
	}
	return targets
}

func (s *Server) checksLoop(ctx context.Context) {
	every := defaultCheckEvery
	if v := os.Getenv("DEEPSIGHT_CHECK_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 5*time.Second {
			every = d
		}
	}

	targets := configuredChecks()
	client := &http.Client{Timeout: checkTimeout}

	run := func() {
		results := make([]checkResult, 0, len(targets))
		for _, t := range targets {
			results = append(results, probeCheck(ctx, client, t))
		}
		s.setChecks(results)
	}

	run()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

func probeCheck(ctx context.Context, client *http.Client, t checkTarget) checkResult {
	start := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, t.url, nil)
	if err != nil {
		return checkResult{Name: t.name, URL: t.url, Error: err.Error(), CheckedAt: time.Now()}
	}
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return checkResult{Name: t.name, URL: t.url, LatencyMs: latency, Error: err.Error(), CheckedAt: time.Now()}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	return checkResult{
		Name:      t.name,
		URL:       t.url,
		Up:        resp.StatusCode < 500,
		Status:    resp.StatusCode,
		LatencyMs: latency,
		CheckedAt: time.Now(),
	}
}

func (s *Server) setChecks(results []checkResult) {
	s.checksMu.Lock()
	s.checks = results
	s.checksMu.Unlock()

	for _, r := range results {
		up := 0.0
		if r.Up {
			up = 1
		}
		promCheckUp.WithLabelValues(r.Name).Set(up)
		promCheckLatency.WithLabelValues(r.Name).Set(float64(r.LatencyMs))
	}
}

func (s *Server) checkSnapshot() []checkResult {
	s.checksMu.RLock()
	defer s.checksMu.RUnlock()
	out := make([]checkResult, len(s.checks))
	copy(out, s.checks)
	return out
}

func (s *Server) checksHandler(w http.ResponseWriter, r *http.Request) {
	results := s.checkSnapshot()
	writeJSON(w, map[string]any{
		"checks":     results,
		"configured": len(results) > 1 || os.Getenv("DEEPSIGHT_CHECKS") != "",
	})
}
