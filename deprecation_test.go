package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDeprecatedAddsHeaders(t *testing.T) {
	h := deprecated("/metrics", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics-plain", nil))

	if rr.Code != http.StatusNoContent {
		t.Fatalf("wrapped handler not called: status = %d", rr.Code)
	}
	if got := rr.Header().Get("Deprecation"); got != "true" {
		t.Errorf("Deprecation = %q, want true", got)
	}
	if got, want := rr.Header().Get("Link"), `</metrics>; rel="successor-version"`; got != want {
		t.Errorf("Link = %q, want %q", got, want)
	}
}

func TestLegacyRoutesStillWorkAndAreMarked(t *testing.T) {
	mux := newMux(testServer())

	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}

	for path, successor := range map[string]string{"/build": "/api/build", "/metrics-plain": "/metrics"} {
		rr := get(path)
		if rr.Code != http.StatusOK {
			t.Errorf("%s status = %d, want 200 (deprecated, not removed)", path, rr.Code)
		}
		if rr.Header().Get("Deprecation") != "true" {
			t.Errorf("%s is missing the Deprecation header", path)
		}
		if want := "<" + successor + ">; rel=\"successor-version\""; rr.Header().Get("Link") != want {
			t.Errorf("%s Link = %q, want %q", path, rr.Header().Get("Link"), want)
		}
	}

	for _, path := range []string{"/api/build", "/version", "/health"} {
		rr := get(path)
		if rr.Code != http.StatusOK {
			t.Errorf("%s status = %d, want 200", path, rr.Code)
		}
		if rr.Header().Get("Deprecation") != "" {
			t.Errorf("%s must not be marked deprecated", path)
		}
	}
}
