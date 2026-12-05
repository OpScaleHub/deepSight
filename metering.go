package main

// POST /api/measure records one event into Prometheus.
// Disabled (404) until DEEPSIGHT_INGEST_TOKEN is set. Never returns a 5xx on purpose.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	measureMaxBody  = 2 << 10
	measureMaxNames = 100
	measureOther    = "other"
)

var measureNameRe = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,64}$`)

var (
	promMeasureEvents = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "deepsight_measure_events_total",
		Help: "Measurement events accepted, by name and outcome",
	}, []string{"name", "outcome"})
	promMeasureDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "deepsight_measure_duration_seconds",
		Help:    "Reported duration of measured operations, by name",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"name"})
	promMeasureUnits = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "deepsight_measure_units_total",
		Help: "Metered units reported, by name",
	}, []string{"name"})
)

func init() {
	prometheus.MustRegister(promMeasureEvents, promMeasureDuration, promMeasureUnits)
}

type measureIngest struct {
	token string
	mu    sync.Mutex
	names map[string]bool
}

var measureIngestHandler = &measureIngest{
	token: strings.TrimSpace(os.Getenv("DEEPSIGHT_INGEST_TOKEN")),
	names: map[string]bool{},
}

type measureEvent struct {
	Name       string  `json:"name"`
	DurationMs float64 `json:"duration_ms"`
	Status     int     `json:"status"`
	Units      float64 `json:"units"`
}

func (m *measureIngest) allowed(r *http.Request) bool {
	if m.token == "" {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(r.Header.Get("X-Ingest-Token"))))
	want := sha256.Sum256([]byte(m.token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func (m *measureIngest) label(name string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.names[name] {
		return name
	}
	if len(m.names) >= measureMaxNames {
		return measureOther
	}
	m.names[name] = true
	return name
}

func measureReply(w http.ResponseWriter, code int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

func (m *measureIngest) serve(w http.ResponseWriter, r *http.Request) {
	if m.token == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		measureReply(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	if !m.allowed(r) {
		measureReply(w, http.StatusUnauthorized, map[string]any{"error": "missing or wrong token"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, measureMaxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var ev measureEvent
	if err := dec.Decode(&ev); err != nil {
		measureReply(w, http.StatusBadRequest, map[string]any{"error": "body must be one JSON object of at most 2 KB with known fields"})
		return
	}
	if !measureNameRe.MatchString(ev.Name) {
		measureReply(w, http.StatusBadRequest, map[string]any{"error": "name must be 1-64 characters of letters, digits and _ . : / -"})
		return
	}
	if math.IsNaN(ev.DurationMs) || ev.DurationMs < 0 || ev.DurationMs > 3_600_000 {
		measureReply(w, http.StatusBadRequest, map[string]any{"error": "duration_ms must be between 0 and 3600000"})
		return
	}
	if ev.Status == 0 {
		ev.Status = http.StatusOK
	}
	if ev.Status < 100 || ev.Status > 599 {
		measureReply(w, http.StatusBadRequest, map[string]any{"error": "status must be 100-599"})
		return
	}
	if math.IsNaN(ev.Units) || ev.Units < 0 || ev.Units > 1e9 {
		measureReply(w, http.StatusBadRequest, map[string]any{"error": "units must be between 0 and 1e9"})
		return
	}

	name := m.label(ev.Name)
	outcome := "ok"
	if ev.Status >= 400 {
		outcome = "error"
	}
	promMeasureEvents.WithLabelValues(name, outcome).Inc()
	promMeasureDuration.WithLabelValues(name).Observe(ev.DurationMs / 1000.0)
	if ev.Units > 0 {
		promMeasureUnits.WithLabelValues(name).Add(ev.Units)
	}
	measureReply(w, http.StatusAccepted, map[string]any{"accepted": true})
}
