package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRecordVitalsFiltersValues(t *testing.T) {
	got := recordVitals(map[string]float64{
		"LCP":     1200,  // kept
		"CLS":     0.05,  // kept
		"INP":     -1,    // negative
		"TTFB":    90_000, // too large
		"unknown": 5,     // not a known vital
	})
	if got != 2 {
		t.Fatalf("recordVitals kept %d values, want 2", got)
	}
}

func TestVitalsHandler(t *testing.T) {
	s := testServer()

	rr := httptest.NewRecorder()
	s.vitalsHandler(rr, httptest.NewRequest(http.MethodGet, "/api/vitals", nil))
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", rr.Code)
	}

	rr = httptest.NewRecorder()
	body := strings.NewReader(`{"metrics":{"LCP":1500,"CLS":0.02}}`)
	s.vitalsHandler(rr, httptest.NewRequest(http.MethodPost, "/api/vitals", body))
	if rr.Code != http.StatusNoContent {
		t.Errorf("POST status = %d, want 204", rr.Code)
	}

	rr = httptest.NewRecorder()
	s.vitalsHandler(rr, httptest.NewRequest(http.MethodPost, "/api/vitals", strings.NewReader("not json")))
	if rr.Code != http.StatusBadRequest {
		t.Errorf("bad body status = %d, want 400", rr.Code)
	}

	rr = httptest.NewRecorder()
	big := strings.NewReader(`{"metrics":{"LCP":1},"pad":"` + strings.Repeat("x", 4096) + `"}`)
	s.vitalsHandler(rr, httptest.NewRequest(http.MethodPost, "/api/vitals", big))
	if rr.Code != http.StatusBadRequest {
		t.Errorf("oversized body status = %d, want 400", rr.Code)
	}
}

func TestDashboardIncludesVitalsCollector(t *testing.T) {
	s := testServer()
	rr := httptest.NewRecorder()
	s.dashboardHandler(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rr.Body.String(), "/api/vitals") {
		t.Errorf("dashboard does not include the Web Vitals collector")
	}
}
