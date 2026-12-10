package main

import "net/http"

const (
	// sparkMaxHeight is the tallest sparkline bar, in pixels.
	sparkMaxHeight = 120.0
	// sparkMinHeight keeps empty seconds visible as a thin baseline.
	sparkMinHeight = 2
)

// Header allow-lists: only these request headers are ever echoed back, never
// credentials or cookies.
var (
	dashboardHeaders = []string{"Host", "User-Agent", "Accept", "Accept-Language", "Referer", "X-Forwarded-For", "X-Real-IP"}
	whoamiHeaders    = []string{"Host", "User-Agent", "Accept", "Accept-Language", "Referer", "X-Forwarded-For", "X-Real-IP", "X-Forwarded-Proto"}
)

// sparkHeights scales per-second counts to bar heights in pixels: the busiest
// second gets sparkMaxHeight, and no bar is shorter than sparkMinHeight.
func sparkHeights(counts []uint64) []int {
	peak := uint64(1)
	for _, v := range counts {
		if v > peak {
			peak = v
		}
	}
	scale := sparkMaxHeight / float64(peak)
	heights := make([]int, len(counts))
	for i, v := range counts {
		h := int(float64(v) * scale)
		if h < sparkMinHeight {
			h = sparkMinHeight
		}
		heights[i] = h
	}
	return heights
}

// pickHeaders returns the non-empty values of the allow-listed headers.
func pickHeaders(r *http.Request, keys []string) map[string]string {
	out := map[string]string{}
	for _, k := range keys {
		if v := r.Header.Get(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// orderedBuckets returns a copy of the 60-second request window ordered
// oldest to newest.
func (s *Server) orderedBuckets() []uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.buckets)
	counts := make([]uint64, n)
	for i := 0; i < n; i++ {
		counts[i] = s.buckets[(s.idx+1+i)%n]
	}
	return counts
}
