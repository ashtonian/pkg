# httpx/metrics

Package `metrics` holds the hook an [httpx](../README.md) client reports
to, `metrics.Hook`, with `metrics.CountingHook`, `metrics.LatencyHook` and
`metrics.MultiHook` built in. The ready-made hooks below it each live in
their own Go module, so a program pulls only the metrics library it uses;
the core module depends on none of them.

| Module | Metrics system | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/metrics/prometheus`](prometheus/README.md) | Prometheus | `github.com/prometheus/client_golang` |

Importing a metrics module changes no client. A client reports to a
module's hook when the hook is given to `httpx.WithMetrics`; see
[metrics](../docs/security-observability.md#metrics).
