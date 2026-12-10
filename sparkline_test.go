package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSparkHeights(t *testing.T) {
	got := sparkHeights([]uint64{0, 5, 10})
	if len(got) != 3 || got[0] != sparkMinHeight || got[1] != 60 || got[2] != 120 {
		t.Fatalf("sparkHeights = %v", got)
	}

	// An all-zero window must not divide by zero and stays at the baseline.
	for _, h := range sparkHeights(make([]uint64, 4)) {
		if h != sparkMinHeight {
			t.Fatalf("empty window height = %d, want %d", h, sparkMinHeight)
		}
	}
}

func TestOrderedBucketsIsChronological(t *testing.T) {
	s := testServer()
	s.idx = 3
	s.buckets[3] = 9 // newest
	s.buckets[4] = 1 // oldest
	counts := s.orderedBuckets()
	if len(counts) != len(s.buckets) {
		t.Fatalf("len = %d", len(counts))
	}
	if counts[0] != 1 || counts[len(counts)-1] != 9 {
		t.Fatalf("not oldest..newest: first=%d last=%d", counts[0], counts[len(counts)-1])
	}
}

func TestPickHeadersOnlyAllowListed(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "test")
	req.Header.Set("Authorization", "secret")
	req.Header.Set("Cookie", "a=b")

	got := pickHeaders(req, dashboardHeaders)
	if got["User-Agent"] != "test" {
		t.Errorf("User-Agent missing: %v", got)
	}
	if _, ok := got["Authorization"]; ok {
		t.Errorf("Authorization must never be echoed: %v", got)
	}
	if _, ok := got["Cookie"]; ok {
		t.Errorf("Cookie must never be echoed: %v", got)
	}
}
