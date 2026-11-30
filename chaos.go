package main

// Opt-in, per-browser fault injection for demos. The configuration travels in
// a cookie, so one visitor can make their own requests fail or run slow to
// exercise HVO insights/traces without touching anyone else's traffic.

import (
	"encoding/base64"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	chaosCookie   = "deep_chaos"
	chaosMaxAge   = 3600
	chaosMaxSleep = 5 * time.Second
)

type chaosConfig struct {
	Error     float64 `json:"error"`
	LatencyMs int     `json:"latency_ms"`
	JitterMs  int     `json:"jitter_ms"`
}

func (c chaosConfig) active() bool {
	return c.Error > 0 || c.LatencyMs > 0
}

func chaosEnabled() bool {
	return os.Getenv("DEEPSIGHT_ALLOW_CHAOS") != "0"
}

func chaosFromRequest(r *http.Request) chaosConfig {
	c, err := r.Cookie(chaosCookie)
	if err != nil || c.Value == "" {
		return chaosConfig{}
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return chaosConfig{}
	}
	var cfg chaosConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return chaosConfig{}
	}
	return normalizeChaos(cfg)
}

func normalizeChaos(c chaosConfig) chaosConfig {
	if c.Error < 0 {
		c.Error = 0
	}
	if c.Error > 1 {
		c.Error = 1
	}
	if c.LatencyMs < 0 {
		c.LatencyMs = 0
	}
	if c.LatencyMs > int(chaosMaxSleep/time.Millisecond) {
		c.LatencyMs = int(chaosMaxSleep / time.Millisecond)
	}
	if c.JitterMs < 0 {
		c.JitterMs = 0
	}
	if c.JitterMs > 2000 {
		c.JitterMs = 2000
	}
	return c
}

// errorOptIn reports whether this request explicitly asked to receive injected
// failures. Latency is harmless to apply implicitly, but a 5xx is not: probes,
// release verification and public scanners treat any 5xx as a real outage, so
// an error demo must never be triggered by a plain GET /demo. HVO auto-rolled
// back a release because two hands-on /demo 500s landed inside its verify
// window and looked like an 8.4% failure rate.
func errorOptIn(r *http.Request) bool {
	return r.URL.Query().Get("fail") == "1" || r.Header.Get("X-Chaos-Demo") == "1"
}

// applyChaos waits and/or injects a 500. It returns how it acted, if at all.
func applyChaos(w http.ResponseWriter, r *http.Request, cfg chaosConfig) string {
	if !cfg.active() || chaosExempt(r.URL.Path) {
		return ""
	}

	applied := ""
	if cfg.LatencyMs > 0 {
		delay := cfg.LatencyMs
		if cfg.JitterMs > 0 {
			delay += rand.IntN(cfg.JitterMs + 1)
		}
		if delay > int(chaosMaxSleep/time.Millisecond) {
			delay = int(chaosMaxSleep / time.Millisecond)
		}
		time.Sleep(time.Duration(delay) * time.Millisecond)
		applied = "latency"
	}

	if cfg.Error > 0 && errorOptIn(r) && rand.Float64() < cfg.Error {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Chaos", "error")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"injected failure","source":"deepsight chaos"}`))
		return "error"
	}

	if applied != "" {
		w.Header().Set("X-Chaos", applied)
	}
	return applied
}

// Only the dedicated demo endpoint is affected. The dashboard, its APIs,
// probes, metrics and streams never are, so enabling chaos cannot break the
// page that controls it.
func chaosExempt(path string) bool {
	return path != "/demo"
}

func (s *Server) chaosHandler(w http.ResponseWriter, r *http.Request) {
	if !chaosEnabled() {
		http.Error(w, "chaos injection is disabled", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_ = r.ParseForm()

	// A GET without any setting just reports what this browser has configured.
	if r.Method == http.MethodGet && r.FormValue("error") == "" && r.FormValue("latency") == "" && r.FormValue("jitter") == "" && r.FormValue("off") == "" {
		cfg := chaosFromRequest(r)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, map[string]any{"chaos": cfg, "enabled": cfg.active()})
		return
	}

	var cfg chaosConfig
	if r.FormValue("off") == "1" || r.FormValue("off") == "true" {
		cfg = chaosConfig{}
	} else {
		cfg.Error, _ = strconv.ParseFloat(r.FormValue("error"), 64)
		cfg.LatencyMs, _ = strconv.Atoi(r.FormValue("latency"))
		cfg.JitterMs, _ = strconv.Atoi(r.FormValue("jitter"))
		cfg = normalizeChaos(cfg)
	}

	raw, _ := json.Marshal(cfg)
	cookie := &http.Cookie{
		Name:     chaosCookie,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     "/",
		MaxAge:   chaosMaxAge,
		HttpOnly: false, // the dashboard reads it to show the current settings
		SameSite: http.SameSiteLaxMode,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	}
	http.SetCookie(w, cookie)

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"chaos":   cfg,
		"enabled": cfg.active(),
	})
}
