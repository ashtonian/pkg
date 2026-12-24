# pkg

Independent Go modules for services. Install the module you need; each has
its own dependencies, version, changelog and releases.

| Module | Import path | Purpose |
|---|---|---|
| [gowalker](gowalker/README.md) | `github.com/ashtonian/pkg/gowalker` | Struct-tag plumbing for libraries users configure with tags: field naming conventions, per-type metadata caching, inherited section tags, field readers/writers. |
| [process](process/README.md) | `github.com/ashtonian/pkg/process` | Run a command with a timeout, separate stdout and stderr caps, and cleanup of every process it starts (Linux, macOS). |
| [onepassword](onepassword/README.md) | `github.com/ashtonian/pkg/onepassword` | Read-only 1Password access through the `op` CLI: list a vault's items, fetch selected items in batches and read secret references, within time and size bounds. |
| [state](state/README.md) | `github.com/ashtonian/pkg/state` | Safe local state files: atomic private writes, create-once, bounded reads, a JSON content digest and a lock file. |
| [config](config/README.md) | `github.com/ashtonian/pkg/config` | Typed, layered configuration with validation, hot reload and redaction. |
| [httpx](httpx/README.md) | `github.com/ashtonian/pkg/httpx` | HTTP standards and resilience: retries, circuit breaking, caching, compression and request budgets for `net/http`. |
| [Kong provider](config/kongprovider/README.md) | `github.com/ashtonian/pkg/config/kongprovider` | CLI flags as config overrides, with help derived from the config struct. |
| [httpx OAuth2](httpx/oauth2/README.md) | `github.com/ashtonian/pkg/httpx/oauth2` | `golang.org/x/oauth2` grants as httpx bearer authentication, refreshing after a 401 and keeping rotated credentials. |
| [httpx MessagePack](httpx/codec/msgpack/README.md) | `github.com/ashtonian/pkg/httpx/codec/msgpack` | MessagePack codecs for httpx: the API's JSON data model, or native MessagePack. Its `native` package decodes untrusted native MessagePack without httpx. |
| [httpx Protocol Buffers](httpx/codec/proto/README.md) | `github.com/ashtonian/pkg/httpx/codec/proto` | A Protocol Buffers codec for httpx, for `application/protobuf`. |
| [httpx brotli](httpx/compress/brotli/README.md) | `github.com/ashtonian/pkg/httpx/compress/brotli` | Brotli for httpx's compression layer. |
| [httpx Prometheus](httpx/metrics/prometheus/README.md) | `github.com/ashtonian/pkg/httpx/metrics/prometheus` | Prometheus metrics for an httpx client, with every label from a fixed set. |

Quarry, the struct-tag filter and SQL compiler, and its clients are at
[github.com/ashtonian/quarry](https://github.com/ashtonian/quarry). The last versions under
`github.com/ashtonian/pkg/quarry` stay available and are deprecated.

## Install

Add only the modules you need:

```bash
go get github.com/ashtonian/pkg/config@latest
go get github.com/ashtonian/pkg/config/kongprovider@latest   # Kong CLI flags as config overrides
go get github.com/ashtonian/pkg/httpx@latest
go get github.com/ashtonian/pkg/httpx/oauth2@latest          # golang.org/x/oauth2 grants
go get github.com/ashtonian/pkg/httpx/codec/msgpack@latest   # MessagePack bodies
go get github.com/ashtonian/pkg/httpx/codec/proto@latest     # Protocol Buffers bodies
go get github.com/ashtonian/pkg/httpx/compress/brotli@latest # Brotli responses
go get github.com/ashtonian/pkg/httpx/metrics/prometheus@latest # Prometheus metrics
go get github.com/ashtonian/pkg/gowalker@latest
go get github.com/ashtonian/pkg/process@latest
go get github.com/ashtonian/pkg/state@latest
go get github.com/ashtonian/pkg/onepassword@latest
```

httpx and its five add-on modules require **Go 1.26 or later**; every other module requires
**Go 1.27 or later**.

## httpx

Compose `http.RoundTripper` layers and keep using an ordinary `http.Client`:

- **Recover from failures:** safe retries, exponential backoff/jitter, `Retry-After`, per-origin circuit breakers and slow-request hedging.
- **Control request budgets:** per-origin rate/burst limits, in-flight concurrency limits, timeouts and cancellation.
- **Reuse responses:** ETag / Last-Modified revalidation, cache freshness and `Vary`, cache keys that include authorization/cookies and configured headers, stale-if-error fallback and background refresh.
- **Handle representations:** gzip/deflate and optional Brotli, streaming/ranged responses, bounded reads and optional typed decoding.
- **Operate clients:** origin-bound credentials, redacted logging and retry/cache/latency metrics hooks.

HTTP error statuses remain responses; transport and admission failures remain
Go errors. **Selecting a backup host/region is application-owned**—httpx
retries the current target and can serve permitted stale cached responses.
See the [supported patterns and failure behavior](httpx/README.md#common-http-patterns)
or the [standard-client example](httpx/README.md#quick-start).

## Documentation

- [Config quick start](config/README.md): define a struct and load a config.
- [Config guides](config/docs/README.md): schemas, sources, secrets, reloads and reference.
- [Kong provider](config/kongprovider/README.md): flags and generated help.
- [Runnable cookbook](config/examples/cookbook/README.md): complete programs with tests.
- [httpx quick start](httpx/README.md): add compression, retry/backoff and ETag caching to a standard `http.Client`.
- [httpx guides](httpx/docs/README.md): transport composition, use cases, HTTP behaviour, streaming and complete reference.
- [httpx OAuth2](httpx/oauth2/README.md), [MessagePack](httpx/codec/msgpack/README.md), [Protocol Buffers](httpx/codec/proto/README.md), [Brotli](httpx/compress/brotli/README.md) and [Prometheus metrics](httpx/metrics/prometheus/README.md): the add-on modules.
- [httpx Gin example](httpx/examples/gin/README.md): a runnable server and client with integration tests.
- [httpx tracing example](httpx/examples/tracing/README.md): OpenTelemetry's HTTP instrumentation under an httpx client, one span per attempt.
- [Gowalker quick start](gowalker/README.md): when to use it, picking a tag naming convention, reading your first tags.
- [Gowalker recipes](gowalker/docs/usage.md): per-type metadata, `json`/`koanf` naming, nested sections, inherited tags, misspelt tag keys, value walks, errors.
- [process](process/README.md), [state](state/README.md) and [onepassword](onepassword/README.md): each README tours its features with compiled examples.
- [Contributing](CONTRIBUTING.md): the development loop, commits and documentation checks; [Maintaining](MAINTAINING.md): CI and releases.

## Versioning

Modules release independently with path-prefixed tags such as
`gowalker/v0.1.0`, `config/v0.3.0`, `config/kongprovider/v0.1.0` and `httpx/v0.1.0`. During `v0`, minor releases
may change APIs; see [versioning](CONTRIBUTING.md#versioning) and each
module's changelog.

## License

[MIT](LICENSE).
