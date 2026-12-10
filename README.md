# deepSight

A tiny Go web app that provides a simple uptime and runtime dashboard. Built to run in a container and as a Kubernetes pod.

Features:
- Dashboard: `/` — uptime, requests, host, memory, a 60s sparkline, release/commit card, p50/p95/p99 latency and error rate, recent requests, dependency checks, and per-browser chaos controls
- Latency heatmap: `/api/heatmap` — last 60s of request latency as one-second columns × latency bands, streamed live over `/events`
- Health: `/health`, readiness: `/ready`
- Release info: `/version`, `/api/build`
- Metrics: `/metrics` — Prometheus (per-route counters, latency histogram, in-flight gauge, dependency gauges)
- Recent traffic: `/api/recent?limit=50` — ring buffer + SLO summary
- Dependency checks: `/api/checks` — opt-in probes with live status
- Chaos: `/chaos` plus the `/demo?fail=1` target — opt-in, cookie-scoped latency/error injection for demos (only `/demo` is affected; errors require the `fail=1` opt-in, and all faults stay paused for the first 10 minutes of an HVO-managed process so a demo cannot trip release verification)
- HVO integration: OpenTelemetry traces and browser telemetry/session replay switch on automatically when HVO injects `OTEL_*` / `HVO_RUM_*`; nothing is tenant-specific

Deprecated (still served, answer with `Deprecation: true` and a `Link: <successor>; rel="successor-version"` header):

| Deprecated | Use instead |
| --- | --- |
| `/metrics-plain` | `/metrics` |
| `/build` | `/api/build` |
| metric `requests_total` | `deepsight_http_requests_total` |
| metric `last_request_ms` | `deepsight_http_request_duration_seconds` |

Configuration (all optional):
- `PORT` — listen port (default `8080`)
- `DEEPSIGHT_CHECKS="name=url,name=url"` — dependency probes (a loopback `self` probe always runs)
- `DEEPSIGHT_CHECK_INTERVAL` — probe interval as a Go duration (default `30s`)
- `DEEPSIGHT_ALLOW_TEST_ENDPOINTS=1` — enables `/toggle-ready` and `/ready?delay=&status=` (off by default)
- `DEEPSIGHT_ALLOW_CHAOS=0` — disables `/chaos` (on by default; faults only ever touch `/demo`, and only for the opted-in browser)
- `DEEPSIGHT_CHAOS_SETTLE` — how long faults stay paused after process start while HVO verifies a release (default `10m`; `0s` disables the pause)
- `DEEPSIGHT_PPROF=1` — mounts `/debug/pprof/` (off by default)
- `DEEPSIGHT_VERSION`, `DEEPSIGHT_COMMIT` — override build metadata shown on the dashboard

Code layout:
- `main.go` — routes, metric registration, graceful shutdown
- `server.go` — server state and counters
- `handlers.go` — HTTP handlers and the dashboard template
- `middleware.go` — security headers, request accounting, drain, deprecation notices
- `sparkline.go` — sparkline scaling and header allow-lists
- `metrics.go`, `observability.go`, `vitals.go`, `heatmap.go`, `checks.go`, `chaos.go`, `hvo.go`, `buildinfo.go` — metrics, request history and SLOs, web vitals, heatmap, dependency checks, chaos, HVO integration, build info

Quick start (local build):

```bash
# build binary
go build -o deepsight .

# run locally
PORT=8080 ./deepsight
```

Run the tests:

```bash
go test ./...
```

Build Docker image:

```bash
docker build -t ghcr.io/opscalehub/deepsight/workload:latest .
```

Push to registry and update image in `k8s/deployment.yaml`.

Deploy to Kubernetes:

```bash
kubectl apply -f k8s/deployment.yaml
kubectl apply -f k8s/service.yaml
```

Check pods and port-forward to view dashboard locally:

```bash
kubectl get pods -l app=deepsight
kubectl port-forward svc/deepsight 8080:80
# open http://localhost:8080
```

Notes:
- Update the image name in `k8s/deployment.yaml` to match your registry.
- Templates and static files are embedded into the binary with `go:embed`.
