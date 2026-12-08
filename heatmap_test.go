package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLatencyBand(t *testing.T) {
	cases := []struct {
		ms   int64
		want int
	}{
		{0, 0}, {1, 0},
		{2, 1}, {5, 1},
		{6, 2}, {10, 2},
		{11, 3}, {25, 3},
		{26, 4}, {50, 4},
		{51, 5}, {100, 5},
		{101, 6}, {250, 6},
		{251, 7}, {500, 7},
		{501, 8}, {1000, 8},
		{1001, 9}, {2500, 9},
		{2501, 10}, {5000, 10},
		{5001, 11}, {60000, 11},
	}
	for _, c := range cases {
		if got := latencyBand(c.ms); got != c.want {
			t.Errorf("latencyBand(%d) = %d, want %d", c.ms, got, c.want)
		}
	}
}

func TestLatencyHeatmapSnapshot(t *testing.T) {
	s := testServer()
	for _, ms := range []int64{0, 1, 2, 6, 6000} {
		s.recordRequest(ms)
	}

	hm := s.latencyHeatmap()
	if hm.Columns != latencyCols || hm.Rows != latencyRows {
		t.Fatalf("shape = %dx%d, want %dx%d", hm.Columns, hm.Rows, latencyCols, latencyRows)
	}
	if len(hm.Values) != latencyRows || len(hm.Values[0]) != latencyCols {
		t.Fatalf("values shape = %dx%d", len(hm.Values), len(hm.Values[0]))
	}
	if len(hm.Bands) != latencyRows {
		t.Fatalf("bands = %d, want %d", len(hm.Bands), latencyRows)
	}

	// All five requests landed in the current (last) column. Two are in the
	// fastest band, one each in 2-5ms, 6-10ms and above 5s.
	if got := hm.Values[0][latencyCols-1]; got != 2 {
		t.Errorf("fastest band count = %d, want 2", got)
	}
	if got := hm.Values[1][latencyCols-1]; got != 1 {
		t.Errorf("<=5ms band count = %d, want 1", got)
	}
	if got := hm.Values[2][latencyCols-1]; got != 1 {
		t.Errorf("<=10ms band count = %d, want 1", got)
	}
	if got := hm.Values[latencyRows-1][latencyCols-1]; got != 1 {
		t.Errorf("slowest band count = %d, want 1", got)
	}
	if hm.Max != 2 {
		t.Errorf("Max = %d, want 2", hm.Max)
	}

	var total uint32
	for r := 0; r < latencyRows; r++ {
		for c := 0; c < latencyCols; c++ {
			total += hm.Values[r][c]
		}
	}
	if total != 5 {
		t.Errorf("heatmap total = %d, want 5", total)
	}
}

func TestHeatmapHandler(t *testing.T) {
	s := testServer()
	s.recordRequest(12)

	rr := httptest.NewRecorder()
	s.heatmapHandler(rr, httptest.NewRequest(http.MethodGet, "/api/heatmap", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}

	var hm latencyHeatmap
	if err := json.Unmarshal(rr.Body.Bytes(), &hm); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if hm.Columns != latencyCols || hm.Rows != latencyRows || hm.Max != 1 {
		t.Fatalf("unexpected heatmap: %+v", hm)
	}
}
