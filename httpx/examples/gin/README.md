# Gin API example

Run a local Gin API and an `httpx` client together to see typed JSON requests, caching, compression, retries, and response ownership over real HTTP.

## Run

The repository workspace excludes this module, so these commands set
`GOWORK=off` and build against the httpx version in this example's `go.mod`.

From this directory, start the server:

```sh
GOWORK=off go run ./server
```

In another terminal, run the client:

```sh
GOWORK=off go run ./client
```

The server listens on `127.0.0.1:8080`. Both programs use the same local demonstration token; set `HTTPX_EXAMPLE_TOKEN` in both shells to override it. The client exits with a nonzero status if a request fails or returns an unexpected status. Stop the server with Ctrl+C for graceful shutdown.

The client prints the demonstration to standard output. Both programs log JSON to standard error at `warn` by default, which leaves only each program's `starting` entry. Add `-log-level=debug` to the client to see the hooks' entries, or `-log-level=info` to the server for one entry per request.

## What it demonstrates

| Use case | Code and behavior |
|---|---|
| Several response types | `Get[User]`, `Get[Device]`, and slice responses share one `*http.Client`. |
| Fresh cache hits | Repeated GETs use a bounded private HTTP cache and report `Cache-Status`. |
| Conditional revalidation | A request with `Cache-Control: no-cache` revalidates its ETag; the cache turns the server's bodyless 304 into the stored 200 representation. |
| Authenticated caching | The server sends `Cache-Control: private`; `httpx` partitions entries by the credentials actually sent. Do not mark user-specific responses `public`. |
| Compression | The server honors gzip quality values and varies by `Accept-Encoding`. The client's compression layer decodes the body and removes `Content-Encoding`, so the client prints `resp.Uncompressed` to show the decoding. Weak ETags identify the same representation across gzip and identity encoding. |
| Conditional requests | The server compares `If-None-Match` weakly, as RFC 9110 requires: `W/"a"` and `"a"` match, a list may name several tags, and `*` matches any representation. |
| CRUD and 204 | The typed helpers decode any 2xx answer; the client uses the decoded POST and PUT values only after checking for the exact status. DELETE checks 204. |
| Structured errors | The client accepts the 401 and the 404 it provokes with `WithAcceptedStatus` and decodes their bodies into `APIError`. Any other failed status is an error, which the client reports with up to 16 KiB of the body. |
| Safe retries | The flaky GET fails every third attempt. Retry recovers it; POST is not automatically replayed without a server-supported idempotency contract. |
| Concurrent work | Twenty requests share a limiter, per-origin rate limit, and circuit breaker. All errors are collected and reported. |
| Hooks | Logging, cache, retry, and metrics hooks show the request path through an injected JSON `slog` logger. Logging hooks receive redacted snapshots; other hooks receive live requests. |

The typed helpers read and close each response body. After the last caller returns, `Lifecycle.Close` cancels and joins background cache refreshes and closes idle connections. The server stores copied snapshots so JSON rendering can run concurrently with updates without races. Collection ordering and ETags stay stable until the data changes.

## Configuration

| Program | Flag or environment variable | Default |
|---|---|---|
| Both | `HTTPX_EXAMPLE_TOKEN` | Local demonstration token |
| Both | `-log-level` | `warn`; also `trace`, `debug`, `info`, `error` |
| Server | `-addr` | `127.0.0.1:8080` |
| Server | `-timeout` | `30s` read/write deadline; headers capped at `5s` |
| Server | `-idle-timeout` | `1m` |
| Server | `-shutdown-timeout` | `5s` |
| Client | `-base-url` | `http://127.0.0.1:8080` |
| Client | `-deadline` | `2m` for the entire demonstration |

For a different port:

```sh
GOWORK=off go run ./server -addr 127.0.0.1:9090
GOWORK=off go run ./client -base-url http://127.0.0.1:9090
```

Run those commands in separate terminals. Client transport settings are grouped in `demonstrate` in [client/main.go](client/main.go), including a 30-second per-request timeout. The server limits write bodies to 1 MiB. The typed client initially buffers up to 10 MiB by default. This example reads at most 16 KiB from the replayed error body.

## Server routes

| Route | Auth | Behaviour |
|---|---|---|
| `GET /health` | None | `{"status":"ok"}` with `Cache-Control: no-store`, for a process supervisor. Logged at `trace` |
| `GET /api/users`, `GET /api/users/:id` | Bearer | JSON with a weak ETag; `304` for a matching `If-None-Match` |
| `POST /api/users`, `PUT /api/users/:id` | Bearer | JSON body of at most 1 MiB; `201` or `200` with `Cache-Control: no-store` |
| `DELETE /api/users/:id` | Bearer | `204` with no body |
| `GET /api/devices`, `GET /api/devices/:id` | Bearer | JSON with a weak ETag |
| `GET /api/flaky` | Bearer | `503` on every third call, for the retry demonstration |

Every answer carries an `X-Request-ID`, which the server's log entries repeat as `request_id`. At `info` the server logs one entry per request with method, route template, status and duration; `debug` adds sizes, client address and query parameter names. Bodies are never logged, since they carry email addresses. A panicking handler answers `500` with an `APIError` and logs the panic and stack at `error`.

## Security

This is a local teaching server with in-memory state, a shared demo token, and buffered JSON routes. For a deployed API, use HTTPS, your authentication and authorization system, durable storage, and middleware appropriate for streaming or upgraded connections. Cache invalidation for a resource URL does not automatically invalidate collection URLs; choose freshness or explicit invalidation policies for your API.

## Checks

```sh
GOWORK=off go test -tags=unit,integration -race ./...
```

The unit lane checks the `If-None-Match` parser, the log level names and the startup entry. The integration lane runs the real Gin handler, checks gzip negotiation, weak conditional matching and bodyless 204/304 responses, verifies cache/retry behavior and the per-request log entry, races concurrent reads and writes, and builds and runs the client against the API. It also verifies that invalid credentials make the client command fail.

`make httpx-release-check` at the repository root also runs this module against candidate httpx archives; see [maintaining](../../../MAINTAINING.md#module-archives).

## Code map

| Path | Responsibility |
|---|---|
| `server/main.go` | Stores, Gin routes, request logging, gzip, weak ETag matching, graceful shutdown |
| `client/main.go` | The `httpx` client, its hooks and the demonstration steps |
| `internal/logging` | The JSON `slog` logger both programs use: runtime level, `trace`, request IDs, startup entry |

See the [httpx README](../../README.md) for the library quick start and guides.
