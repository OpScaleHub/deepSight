# deepSight

A tiny Go web app that provides a simple uptime and runtime dashboard. Built to run in a container and as a Kubernetes pod.

Features:
- Dashboard: `/` — uptime, requests, host, memory, a 60s sparkline, release/commit card, p50/p95/p99 latency and error rate, recent requests, dependency checks, and per-browser chaos controls
- Health: `/health`, readiness: `/ready`
- Release info: `/version`, `/build`, `/api/build`
- Metrics: `/metrics` — Prometheus (per-route counters, latency histogram, in-flight gauge, dependency gauges)
- Recent traffic: `/api/recent?limit=50` — ring buffer + SLO summary
- Dependency checks: `/api/checks` — opt-in probes with live status
- Chaos: `/chaos` plus the `/demo?fail=1` target — opt-in, cookie-scoped latency/error injection for demos (only `/demo` is affected; errors require the `fail=1` opt-in so probes and release verification never see synthetic 5xx)
- HVO integration: OpenTelemetry traces and browser telemetry/session replay switch on automatically when HVO injects `OTEL_*` / `HVO_RUM_*`; nothing is tenant-specific

Configuration (all optional):
- `PORT` — listen port (default `8080`)
- `DEEPSIGHT_CHECKS="name=url,name=url"` — dependency probes (a loopback `self` probe always runs)
- `DEEPSIGHT_CHECK_INTERVAL` — probe interval as a Go duration (default `30s`)
- `DEEPSIGHT_ALLOW_TEST_ENDPOINTS=1` — enables `/toggle-ready` and `/ready?delay=&status=` (off by default)
- `DEEPSIGHT_ALLOW_CHAOS=0` — disables `/chaos` (on by default; faults only ever touch `/demo`, and only for the opted-in browser)
- `DEEPSIGHT_PPROF=1` — mounts `/debug/pprof/` (off by default)
- `DEEPSIGHT_VERSION`, `DEEPSIGHT_COMMIT` — override build metadata shown on the dashboard

## Health

To check the app is up, request `/health`. It needs no setup and keeps answering while the app is shutting down:

```bash
curl -i http://localhost:8080/health
# HTTP 200  {"status":"ok","uptime":"1m2s"}
```

- `/ready` — readiness: `200` with `{"status":"ready"}`, or `503` when the app is not ready or is draining.
- `/` — the dashboard; if it loads, the app is serving traffic.
- `/version` — shows which commit is running.

On a deployed app, use the same paths on its URL (for example `https://<your-app-host>/health`).

Quick start (local build):

```bash
# build binary
go build -o deepsight .

# run locally
PORT=8080 ./deepsight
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

# adding CD
---
