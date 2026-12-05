package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

const measureTestHeader = "X-Ingest-Token"

func newMeasureTestHandler(value string) *measureIngest {
	return &measureIngest{token: value, names: map[string]bool{}}
}

func doMeasureTest(h *measureIngest, method, header, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/measure", strings.NewReader(body))
	if header != "" {
		req.Header.Set(measureTestHeader, header)
	}
	rec := httptest.NewRecorder()
	h.serve(rec, req)
	return rec
}

func TestMeasureDisabledWithoutConfig(t *testing.T) {
	h := newMeasureTestHandler("")
	rec := doMeasureTest(h, http.MethodPost, "anything", `{"name":"a"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}

func TestMeasureMethodNotAllowed(t *testing.T) {
	h := newMeasureTestHandler("abc123")
	rec := doMeasureTest(h, http.MethodGet, "abc123", "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("want 405, got %d", rec.Code)
	}
}

func TestMeasureRejectsMissingOrWrongHeader(t *testing.T) {
	h := newMeasureTestHandler("abc123")
	for _, hv := range []string{"", "nope"} {
		rec := doMeasureTest(h, http.MethodPost, hv, `{"name":"a"}`)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("header %q: want 401, got %d", hv, rec.Code)
		}
	}
}

func TestMeasureRejectsBadInput(t *testing.T) {
	h := newMeasureTestHandler("abc123")
	cases := map[string]string{
		"not json":        `nope`,
		"unknown field":   `{"name":"a","extra":1}`,
		"empty name":      `{"name":""}`,
		"bad name chars":  `{"name":"a b"}`,
		"long name":       `{"name":"` + strings.Repeat("a", 65) + `"}`,
		"negative time":   `{"name":"a","duration_ms":-1}`,
		"huge time":       `{"name":"a","duration_ms":3600001}`,
		"bad status low":  `{"name":"a","status":99}`,
		"bad status high": `{"name":"a","status":600}`,
		"negative units":  `{"name":"a","units":-1}`,
		"huge units":      `{"name":"a","units":2000000000}`,
		"body too large":  `{"name":"a","pad":"` + strings.Repeat("x", 3000) + `"}`,
	}
	for label, body := range cases {
		rec := doMeasureTest(h, http.MethodPost, "abc123", body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %d", label, rec.Code)
		}
	}
}

func TestMeasureAcceptsValidEvent(t *testing.T) {
	h := newMeasureTestHandler("abc123")
	bodies := []string{
		`{"name":"checkout","duration_ms":120,"status":200,"units":3}`,
		`{"name":"checkout","duration_ms":80,"status":500}`,
		`{"name":"search"}`,
	}
	for _, body := range bodies {
		rec := doMeasureTest(h, http.MethodPost, "abc123", body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("%s: want 202, got %d (%s)", body, rec.Code, rec.Body.String())
		}
	}
}

func TestMeasureCapsDistinctNames(t *testing.T) {
	h := newMeasureTestHandler("abc123")
	for i := 0; i < measureMaxNames; i++ {
		if got := h.label("n" + strconv.Itoa(i)); got != "n"+strconv.Itoa(i) {
			t.Fatalf("name %d: got label %q", i, got)
		}
	}
	if got := h.label("one-more"); got != measureOther {
		t.Fatalf("want %q after cap, got %q", measureOther, got)
	}
	if got := h.label("n0"); got != "n0" {
		t.Fatalf("known name should keep its label, got %q", got)
	}
}
