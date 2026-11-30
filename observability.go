package main

// In-memory request history and the small SLO summary shown on the dashboard.
// A fixed ring keeps memory flat no matter how long the process runs.

import (
	"sort"
	"time"
)

const recentCapacity = 200

type recentRequest struct {
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Route      string    `json:"route"`
	Status     int       `json:"status"`
	DurationMs int64     `json:"duration_ms"`
	ClientIP   string    `json:"client_ip,omitempty"`
	UserAgent  string    `json:"user_agent,omitempty"`
	Chaos      string    `json:"chaos,omitempty"`
}

type sloSummary struct {
	Window         int     `json:"window"`
	Count          int     `json:"count"`
	Errors         int     `json:"errors"`
	ErrorRate      float64 `json:"error_rate"`
	P50Ms          int64   `json:"p50_ms"`
	P95Ms          int64   `json:"p95_ms"`
	P99Ms          int64   `json:"p99_ms"`
	AvgMs          float64 `json:"avg_ms"`
	MaxMs          int64   `json:"max_ms"`
	RequestsPerMin uint64  `json:"requests_per_min"`
}

func (s *Server) addRecent(rr recentRequest) {
	s.recentMu.Lock()
	s.recent[s.recentNext] = rr
	s.recentNext = (s.recentNext + 1) % recentCapacity
	if s.recentLen < recentCapacity {
		s.recentLen++
	}
	s.recentMu.Unlock()
}

// recentSnapshot returns the newest requests first.
func (s *Server) recentSnapshot(limit int) []recentRequest {
	s.recentMu.Lock()
	defer s.recentMu.Unlock()

	if limit <= 0 || limit > s.recentLen {
		limit = s.recentLen
	}
	out := make([]recentRequest, 0, limit)
	for i := 0; i < limit; i++ {
		idx := (s.recentNext - 1 - i + recentCapacity*2) % recentCapacity
		out = append(out, s.recent[idx])
	}
	return out
}

func (s *Server) sloSummary() sloSummary {
	s.recentMu.Lock()
	entries := make([]recentRequest, 0, s.recentLen)
	for i := 0; i < s.recentLen; i++ {
		idx := (s.recentNext - 1 - i + recentCapacity*2) % recentCapacity
		entries = append(entries, s.recent[idx])
	}
	s.recentMu.Unlock()

	sum := sloSummary{Window: len(entries), RequestsPerMin: s.requestsPerMinute()}
	durations := make([]int64, 0, len(entries))
	var total int64
	var max int64

	for _, e := range entries {
		if e.Status == 0 || e.Route == "/events" || e.Route == "/static/*" || e.DurationMs > 60_000 {
			continue
		}
		sum.Count++
		total += e.DurationMs
		if e.DurationMs > max {
			max = e.DurationMs
		}
		if e.Status >= 500 {
			sum.Errors++
		}
		durations = append(durations, e.DurationMs)
	}
	if sum.Count == 0 {
		return sum
	}

	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	sum.ErrorRate = float64(sum.Errors) / float64(sum.Count)
	sum.AvgMs = float64(total) / float64(sum.Count)
	sum.MaxMs = max
	sum.P50Ms = percentile(durations, 50)
	sum.P95Ms = percentile(durations, 95)
	sum.P99Ms = percentile(durations, 99)
	return sum
}

// percentile uses the nearest-rank method on an already sorted slice.
func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(float64(len(sorted))*p/100.0 + 0.999999)
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}
