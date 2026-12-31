# httpx/codec

Optional codecs for [httpx](../README.md)'s typed helpers. Each lives in its
own Go module, so a program pulls only the wire formats it uses; the core
module depends on none of them. JSON and XML are built into the core.

| Module | Media type | Upstream library |
|---|---|---|
| [`github.com/ashtonian/pkg/httpx/codec/cbor`](cbor/README.md) | `application/cbor` | `github.com/fxamacker/cbor/v2` |
| [`github.com/ashtonian/pkg/httpx/codec/msgpack`](msgpack/README.md) | `application/msgpack` | `github.com/vmihailenco/msgpack/v5` |
| [`github.com/ashtonian/pkg/httpx/codec/proto`](proto/README.md) | `application/protobuf` | `google.golang.org/protobuf` |

Importing a codec module changes no client. A typed call decodes a module's
media type, and lists it in `Accept`, when the call passes the codec with
`httpx.WithResponseCodecs`; see [choose the response
codecs](../docs/typed-calls.md#choose-the-response-codecs). To decode native
MessagePack outside httpx, import
[`httpx/codec/msgpack/native`](msgpack/README.md#which-package-to-import).
