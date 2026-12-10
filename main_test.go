package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testServer() *Server {
	return &Server{startTime: time.Now(), shutdown: make(chan struct{})}
}

func TestRouteLabel(t *testing.T) {
	cases := map[string]string{
		"/":              "/",
		"/api/recent":    "/api/recent",
		"/static/a.css":  "/static/*",
		"/debug/pprof/":  "/debug/pprof/*",
		"/anything/else": "other",
	}
	for path, want := range cases {
		if got := routeLabel(path); got != want {
			t.Errorf("routeLabel(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestPercentileAndSLO(t *testing.T) {
	s := testServer()
	for _, d := range []int64{1, 2, 3, 4, 5} {
		s.addRecent(recentRequest{Route: "/health", Status: 200, DurationMs: d})
	}
	s.addRecent(recentRequest{Route: "/events", Status: 200, DurationMs: 9000}) // excluded: long-lived
	s.addRecent(recentRequest{Route: "/health", Status: 503, DurationMs: 100})

	slo := s.sloSummary()
	if slo.Count != 6 {
		t.Fatalf("Count = %d, want 6", slo.Count)
	}
	if slo.Errors != 1 {
		t.Fatalf("Errors = %d, want 1", slo.Errors)
	}
	if slo.P50Ms != 3 {
		t.Errorf("P50Ms = %d, want 3", slo.P50Ms)
	}
	if slo.P95Ms != 100 {
		t.Errorf("P95Ms = %d, want 100", slo.P95Ms)
	}
	if slo.MaxMs != 100 {
		t.Errorf("MaxMs = %d, want 100", slo.MaxMs)
	}
	if len(s.recentSnapshot(2)) != 2 {
		t.Errorf("recentSnapshot limit not honored")
	}
	if percentile(nil, 95) != 0 {
		t.Errorf("percentile of empty slice should be 0")
	}
}

func TestSecurityHeadersAndAccounting(t *testing.T) {
	s := testServer()
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.healthHandler)
	handler := instrumentMiddleware(mux, s)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/health", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	for _, h := range []string{"Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Strict-Transport-Security"} {
		if rr.Header().Get(h) == "" {
			t.Errorf("missing header %s", h)
		}
	}
	if got := s.recentSnapshot(1); len(got) != 1 || got[0].Method != http.MethodGet || got[0].Status != 200 {
		t.Fatalf("request was not recorded: %+v", got)
	}
	if s.requestsPerMinute() == 0 {
		t.Errorf("requests-per-minute did not increase")
	}
}

func TestDashboardRenders(t *testing.T) {
	s := testServer()
	s.addRecent(recentRequest{Time: time.Now(), Method: http.MethodGet, Path: "/", Route: "/", Status: 200, DurationMs: 1})
	rr := httptest.NewRecorder()
	s.dashboardHandler(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %.200s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	for _, want := range []string{"</html>", "Recent requests", "Dependency checks", "Chaos", "p95", "Latency heatmap", "/api/heatmap"} {
		if !strings.Contains(body, want) {
			t.Errorf("dashboard missing %q", want)
		}
	}
}

func TestDrainReturnsServiceUnavailable(t *testing.T) {
	s := testServer()
	s.draining = 1
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.dashboardHandler)
	mux.HandleFunc("/health", s.healthHandler)
	handler := instrumentMiddleware(mux, s)

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("draining dashboard status = %d, want 503", rr.Code)
	}

	rr = httptest.NewRecorder()
	handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rr.Code != http.StatusOK {
		t.Errorf("probe during drain status = %d, want 200", rr.Code)
	}
}

func TestTestEndpointGating(t *testing.T) {
	t.Cleanup(func() { readyFlag = 1 })

	t.Setenv("DEEPSIGHT_ALLOW_TEST_ENDPOINTS", "")
	s := testServer()
	rr := httptest.NewRecorder()
	s.toggleReadyHandler(rr, httptest.NewRequest(http.MethodGet, "/toggle-ready", nil))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("disabled toggle status = %d, want 403", rr.Code)
	}

	t.Setenv("DEEPSIGHT_ALLOW_TEST_ENDPOINTS", "1")
	rr = httptest.NewRecorder()
	s.toggleReadyHandler(rr, httptest.NewRequest(http.MethodGet, "/toggle-ready?set=false", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("enabled toggle status = %d, want 200", rr.Code)
	}
	if readyFlag != 0 {
		t.Errorf("readyFlag = %d, want 0", readyFlag)
	}
}

func TestChaosConfigAndInjection(t *testing.T) {
	cfg := normalizeChaos(chaosConfig{Error: 2, LatencyMs: 99_000, JitterMs: 99_000})
	if cfg.Error != 1 || cfg.LatencyMs != int(chaosMaxSleep/time.Millisecond) || cfg.JitterMs != 2000 {
		t.Fatalf("normalizeChaos did not clamp: %+v", cfg)
	}

	raw, _ := json.Marshal(chaosConfig{Error: 1})
	req := httptest.NewRequest(http.MethodGet, "/demo?fail=1", nil)
	req.AddCookie(&http.Cookie{Name: chaosCookie, Value: base64.RawURLEncoding.EncodeToString(raw)})
	if got := chaosFromRequest(req); got.Error != 1 {
		t.Fatalf("chaosFromRequest = %+v", got)
	}

	// A plain GET /demo must stay healthy even with error injection enabled:
	// probes, scanners and HVO release verification must never see a synthetic
	// 5xx. Errors require the explicit ?fail=1 opt-in.
	rr := httptest.NewRecorder()
	plain := httptest.NewRequest(http.MethodGet, "/demo", nil)
	if applied := applyChaos(rr, plain, chaosConfig{Error: 1}, false); applied != "" || rr.Code != http.StatusOK {
		t.Fatalf("plain /demo must not fail: applied=%q code=%d", applied, rr.Code)
	}

	rr = httptest.NewRecorder()
	applied := applyChaos(rr, req, chaosConfig{Error: 1}, false)
	if applied != "error" || rr.Code != http.StatusInternalServerError || rr.Header().Get("X-Chaos") != "error" {
		t.Fatalf("injected error not applied: applied=%q code=%d", applied, rr.Code)
	}

	// Everything except /demo must stay unaffected: probes, the dashboard and
	// its APIs are what the person uses to see and control the faults.
	for _, path := range []string{"/health", "/ready", "/", "/api/recent", "/api/checks", "/metrics", "/events", "/chaos"} {
		rr = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, path, nil)
		if applied := applyChaos(rr, req, chaosConfig{Error: 1}, false); applied != "" || rr.Code != http.StatusOK {
			t.Fatalf("chaos must not touch %s: applied=%q code=%d", path, applied, rr.Code)
		}
	}
}

func TestChaosSettlePausesFaults(t *testing.T) {
	// A local run is never paused.
	t.Setenv("HVO_RUM_TOKEN", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	if chaosPaused(time.Now(), time.Now()) {
		t.Fatal("local run must not pause chaos")
	}

	// An HVO-managed process is paused inside the settle window and resumes
	// after it, so a release can be verified before anyone runs a demo.
	t.Setenv("HVO_RUM_TOKEN", "tok")
	t.Setenv("DEEPSIGHT_CHAOS_SETTLE", "10m")
	start := time.Now()
	if !chaosPaused(start, start.Add(time.Minute)) {
		t.Fatal("chaos must be paused inside the settle window")
	}
	if chaosPaused(start, start.Add(11*time.Minute)) {
		t.Fatal("chaos must resume after the settle window")
	}

	// A paused request must not produce a synthetic 500.
	raw, _ := json.Marshal(chaosConfig{Error: 1})
	req := httptest.NewRequest(http.MethodGet, "/demo?fail=1", nil)
	req.AddCookie(&http.Cookie{Name: chaosCookie, Value: base64.RawURLEncoding.EncodeToString(raw)})
	rr := httptest.NewRecorder()
	if applied := applyChaos(rr, req, chaosConfig{Error: 1}, true); applied != "" || rr.Code != http.StatusOK {
		t.Fatalf("paused chaos injected: applied=%q code=%d", applied, rr.Code)
	}
}

func TestChaosDoesNotBreakDashboard(t *testing.T) {
	// Never inherit a real HVO environment: the settle guard would pause the
	// faults this test expects to see.
	t.Setenv("HVO_RUM_TOKEN", "")
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	s := testServer()
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.dashboardHandler)
	mux.HandleFunc("/api/recent", s.recentHandler)
	mux.HandleFunc("/demo", s.demoHandler)
	handler := instrumentMiddleware(mux, s)

	raw, _ := json.Marshal(chaosConfig{Error: 1})
	cookie := &http.Cookie{Name: chaosCookie, Value: base64.RawURLEncoding.EncodeToString(raw)}
	send := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(cookie)
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr.Code
	}

	if code := send("/"); code != http.StatusOK {
		t.Errorf("dashboard with chaos enabled = %d, want 200", code)
	}
	if code := send("/api/recent"); code != http.StatusOK {
		t.Errorf("/api/recent with chaos enabled = %d, want 200", code)
	}
	if code := send("/demo"); code != http.StatusOK {
		t.Errorf("plain /demo with error injection = %d, want 200", code)
	}
	if code := send("/demo?fail=1"); code != http.StatusInternalServerError {
		t.Errorf("/demo?fail=1 with chaos enabled = %d, want 500", code)
	}
}

func TestChaosHandlerCookie(t *testing.T) {
	s := testServer()
	form := strings.NewReader("error=0.5&latency=250&jitter=50")
	req := httptest.NewRequest(http.MethodPost, "/chaos", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	s.chaosHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	res := rr.Result()
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].Name != chaosCookie {
		t.Fatalf("chaos cookie not set: %+v", cookies)
	}
	var got chaosConfig
	raw, _ := base64.RawURLEncoding.DecodeString(cookies[0].Value)
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != 0.5 || got.LatencyMs != 250 || got.JitterMs != 50 {
		t.Fatalf("cookie config = %+v", got)
	}
}

func TestConfiguredChecks(t *testing.T) {
	t.Setenv("PORT", "9999")
	t.Setenv("DEEPSIGHT_CHECKS", "api=https://example.test/health,dup=https://example.test/health,bad,empty=")
	targets := configuredChecks()

	if len(targets) < 2 || targets[0].name != "self" || !strings.Contains(targets[0].url, "9999") {
		t.Fatalf("self check missing: %+v", targets)
	}
	seen := map[string]int{}
	for _, target := range targets {
		seen[target.url]++
	}
	if seen["https://example.test/health"] != 1 {
		t.Errorf("duplicate URL not removed: %+v", targets)
	}
	for _, target := range targets {
		if target.name == "bad" || target.name == "empty" {
			t.Errorf("malformed entry accepted: %+v", target)
		}
	}
}

func TestBuildInfoOverrides(t *testing.T) {
	t.Setenv("DEEPSIGHT_VERSION", "v9.9.9")
	t.Setenv("DEEPSIGHT_COMMIT", "abcdef1234567")
	t.Setenv("DEEPSIGHT_ENV", "uat")
	t.Setenv("DEEPSIGHT_ALLOW_TEST_ENDPOINTS", "1")

	b := currentBuildInfo()
	if b.Version != "v9.9.9" || b.Commit != "abcdef1234567" || b.CommitShort != "abcdef1" || b.Environment != "uat" {
		t.Fatalf("build info = %+v", b)
	}
	if !b.TestEndpoints {
		t.Errorf("TestEndpoints not reflected")
	}

	if m := pseudoVersionCommit.FindStringSubmatch("v0.0.0-20261128173050-192ed7b74297"); m == nil || m[1] != "192ed7b74297" {
		t.Errorf("pseudo-version commit not parsed: %v", m)
	}
}
