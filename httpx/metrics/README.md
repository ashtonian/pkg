# httpx/metrics

Ready-made metrics hooks for [httpx](../README.md) clients. Each lives in
its own Go module, so a program pulls only the metrics library it uses; the
core module depends on none of them. `CountingHook`, `LatencyHook` and
`MultiHook` are built into the core.

| Module | Metrics system | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/metrics/prometheus`](prometheus/README.md) | Prometheus | `github.com/prometheus/client_golang` |

Importing a metrics module changes no client. A client reports to a
module's hook when the hook is given to `httpx.WithMetrics`; see
[metrics](../docs/security-observability.md#metrics).
