# pkg

Independent Go modules for services. Install the module you need; each has
its own dependencies, version, changelog and releases.

## Modules

A module's import path is `github.com/ashtonian/pkg/` followed by its directory.

| Module | Purpose | Read next |
|---|---|---|
| [`config`](config/README.md) | Typed, layered configuration with validation, hot reload and redaction. | [Guides](config/README.md#guides), [cookbook](config/examples/cookbook/README.md) |
| [`config/kongprovider`](config/kongprovider/README.md) | CLI flags as config overrides, with help derived from the config struct. | [Complete programs](config/kongprovider/README.md#complete-programs) |
| [`httpx`](httpx/README.md) | HTTP standards and resilience for `net/http`: retries, circuit breaking, caching, compression, and rate and concurrency limits as `http.RoundTripper` layers. | [Guides](httpx/README.md#guides), [Gin example](httpx/examples/gin/README.md), [tracing example](httpx/examples/tracing/README.md) |
| [`httpx/oauth2`](httpx/oauth2/README.md) | `golang.org/x/oauth2` grants as httpx bearer authentication, refreshing after a 401 and keeping rotated credentials. | |
| [`httpx/codec/cbor`](httpx/codec/cbor/README.md) | A CBOR codec for httpx: the fields `encoding/json` writes, with binary UUIDs, times and bytes. | |
| [`httpx/codec/msgpack`](httpx/codec/msgpack/README.md) | MessagePack codecs for httpx: the API's JSON data model, or native MessagePack. | |
| [`httpx/codec/proto`](httpx/codec/proto/README.md) | A Protocol Buffers codec for httpx, for `application/protobuf`. | |
| [`httpx/compress/brotli`](httpx/compress/brotli/README.md) | Brotli for httpx's compression layer. | |
| [`httpx/metrics/prometheus`](httpx/metrics/prometheus/README.md) | Prometheus metrics for an httpx client, with every label from a fixed set. | |
| [`errcontract`](errcontract/README.md) | Error codes that packages share: the definition of a code, the interfaces an error with one satisfies, and sentinels for the usual kinds of failure. | |
| [`slogx`](slogx/README.md) | A service's JSON logger on `log/slog`: a Trace level, a startup entry no level drops, and ids taken from the context. | |
| [`gowalker`](gowalker/README.md) | Struct-tag plumbing for libraries users configure with tags: field naming conventions, per-type metadata caching, inherited section tags, field readers and writers. | [Guides](gowalker/README.md#guides) |
| [`process`](process/README.md) | Run a command with a timeout, separate stdout and stderr caps, and process group cleanup (Linux, macOS). | |
| [`state`](state/README.md) | Safe local state files: atomic private writes, create-once, bounded reads, a JSON content digest and a lock file. | |
| [`onepassword`](onepassword/README.md) | Read-only 1Password access through the `op` CLI: list a vault's items, fetch selected items in batches and read secret references, within time and size bounds. | |

Every module README has the same shape: what the module is for, a quick start
that compiles, a map of its packages or guides, then configuration,
operations, security and a code map.

Quarry, the struct-tag filter and SQL compiler, and its clients are at
[github.com/ashtonian/quarry](https://github.com/ashtonian/quarry). The last versions under
`github.com/ashtonian/pkg/quarry` stay available and are deprecated.

## Install

Add only the modules you need:

```bash
go get github.com/ashtonian/pkg/config@latest
go get github.com/ashtonian/pkg/httpx@latest
go get github.com/ashtonian/pkg/httpx/codec/msgpack@latest
```

httpx, its add-on modules and slogx require **Go 1.26 or later**; every other
module requires **Go 1.27 or later**.

## Contributing

[Contributing](CONTRIBUTING.md) covers the development loop, tests, lint,
commits and the documentation checks. [Maintaining](MAINTAINING.md) covers CI,
dependency updates and releases.

Report a vulnerability privately, as [Security](SECURITY.md) describes, not in
a public issue.

## Versioning

Modules release independently with path-prefixed tags such as
`gowalker/v0.1.0`, `config/v0.3.0`, `config/kongprovider/v0.1.0` and `httpx/v0.1.0`. During `v0`, minor releases
may change APIs; see [versioning](CONTRIBUTING.md#versioning) and the Changelog link on each
[module page](#modules).

## License

[MIT](LICENSE).
