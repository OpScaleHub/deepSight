package main

// Live latency heatmap: the last 60 seconds split into one-second columns and
// twelve latency bands. Each cell counts the requests that landed in that
// second and band, which makes slow bursts visible even when the average looks
// healthy. All data comes from the same in-memory window as the request
// sparkline, so it costs no extra storage and no external dependency.

import (
	"fmt"
	"net/http"
	"time"
)

const (
	latencyCols          = 60
	latencyRows          = 12
	latencyWindowSeconds = latencyCols
)

// latencyBandBounds is the inclusive upper bound (milliseconds) of each band.
// Anything slower than the last bound falls into the final "+Inf" band, so
// latencyRows is len(latencyBandBounds)+1.
var latencyBandBounds = [...]int64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000}

// latencyHeatmap is the wire format used by /api/heatmap and the SSE stream.
// Values is indexed [band][second], oldest second first, so a frontend can
// draw it without reordering anything.
type latencyHeatmap struct {
	Columns       int        `json:"columns"`
	Rows          int        `json:"rows"`
	Bands         []string   `json:"bands"`
	Values        [][]uint32 `json:"values"`
	Max           uint32     `json:"max"`
	WindowSeconds int        `json:"window_seconds"`
	GeneratedAt   time.Time  `json:"generated_at"`
}

// latencyBand maps a duration to its band index. Negative durations are
// filtered by the caller; everything at or beyond the last bound is the
// slowest band.
func latencyBand(durationMs int64) int {
	for i, upper := range latencyBandBounds {
		if durationMs <= upper {
			return i
		}
	}
	return latencyRows - 1
}

func formatBand(ms int64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%gs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

// latencyBandLabels is computed once: the label for row i is the upper bound
// of that band, with the final row explicitly open-ended.
func latencyBandLabels() []string {
	labels := make([]string, 0, latencyRows)
	for _, upper := range latencyBandBounds {
		labels = append(labels, "≤"+formatBand(upper))
	}
	labels = append(labels, ">"+formatBand(latencyBandBounds[len(latencyBandBounds)-1]))
	return labels
}

var latencyBands = latencyBandLabels()

// latencyHeatmap snapshots the ring under the same lock the rotate loop uses.
// Columns are reordered oldest-to-newest so callers never see the ring wrap.
func (s *Server) latencyHeatmap() latencyHeatmap {
	s.mu.Lock()
	idx := s.idx
	values := make([][]uint32, latencyRows)
	for r := range values {
		values[r] = make([]uint32, latencyCols)
	}
	var max uint32
	for c := 0; c < latencyCols; c++ {
		src := (idx + 1 + c) % latencyCols
		for r := 0; r < latencyRows; r++ {
			v := s.latency[src][r]
			values[r][c] = v
			if v > max {
				max = v
			}
		}
	}
	s.mu.Unlock()

	return latencyHeatmap{
		Columns:       latencyCols,
		Rows:          latencyRows,
		Bands:         latencyBands,
		Values:        values,
		Max:           max,
		WindowSeconds: latencyWindowSeconds,
		GeneratedAt:   time.Now().UTC(),
	}
}

func (s *Server) heatmapHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, s.latencyHeatmap())
}
