# httpx/codec

Optional codecs for [httpx](../README.md)'s typed helpers. Each lives in its
own Go module, so a program pulls only the wire formats it uses; the core
module depends on none of them. JSON and XML are built into the core.

| Module | Media type | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/codec/msgpack`](msgpack/README.md) | `application/msgpack` | `github.com/vmihailenco/msgpack/v5` |
| [`github.com/ashtonian/pkg/httpx/codec/proto`](proto/README.md) | `application/protobuf` | `google.golang.org/protobuf` |

Importing a codec module registers it for the whole program: every typed
request then lists its media type in `Accept`. Select codecs per call with
`httpx.WithResponseCodecs`; see [choose the response
codecs](../docs/requests.md#choose-the-response-codecs). To decode native
MessagePack without registering a codec, import
[`httpx/codec/msgpack/native`](msgpack/README.md#which-package-to-import).
