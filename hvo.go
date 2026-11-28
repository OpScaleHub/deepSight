package main

// HVO integration: traces, browser telemetry and session replay.
// Everything is configured by HVO through environment variables at deploy
// time (OTEL_*, HVO_RUM_*); nothing here is tenant-specific, and the app
// works unchanged outside HVO (all of it switches off).

import (
	"context"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"os"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// tracing exports spans when HVO sets OTEL_EXPORTER_OTLP_ENDPOINT; service
// name, environment and version come from OTEL_SERVICE_NAME and
// OTEL_RESOURCE_ATTRIBUTES. It returns a shutdown func.
func tracing(ctx context.Context) func() {
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func() {}
	}
	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		log.Printf("tracing off: %v", err)
		return func() {}
	}
	res, _ := resource.New(ctx, resource.WithFromEnv(), resource.WithTelemetrySDK())
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return func() { _ = tp.Shutdown(context.Background()) }
}

// traced wraps h in a server span per request, except for probes, metrics
// and long-lived streams, which would only add noise.
func traced(h http.Handler, skip ...string) http.Handler {
	return otelhttp.NewHandler(h, "http",
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string { return r.Method + " " + r.URL.Path }),
		otelhttp.WithFilter(func(r *http.Request) bool {
			for _, p := range skip {
				if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
					return false
				}
			}
			return true
		}))
}

// hvoRUM is the template function for HVO's browser snippet (put it in
// <head>). It is empty unless HVO injected the app's public telemetry key.
// The config is JSON-encoded (encoding/json escapes <, > and &), and the
// script URL must be https.
func hvoRUM() template.HTML {
	token, endpoint, script := os.Getenv("HVO_RUM_TOKEN"), os.Getenv("HVO_RUM_COLLECT_URL"), os.Getenv("HVO_RUM_SCRIPT_URL")
	if token == "" || endpoint == "" || !strings.HasPrefix(script, "https://") {
		return ""
	}
	cfg := map[string]string{"token": token, "endpoint": endpoint}
	b, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	// #nosec G203 -- JSON-encoded config and an escaped https URL.
	return template.HTML(`<script>window.HVO_RUM = ` + string(b) + `;</script>` +
		`<script src="` + template.HTMLEscapeString(script) + `" defer></script>`)
}
