# httpx/codec/msgpack

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/codec/msgpack.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/msgpack)

MessagePack codecs for [httpx](../../README.md)'s typed helpers, over
[`github.com/vmihailenco/msgpack/v5`](https://github.com/vmihailenco/msgpack).
Use it to call APIs that send and answer `application/msgpack`.

- **JSON's data model by default.** `Codec` carries what `encoding/json`
  would send, so one set of `json` tags serves a JSON and a MessagePack
  endpoint, and a number means the same over both.
- **Native MessagePack when a peer needs it.** `NativeCodec` uses `msgpack`
  tags, binary values and timestamp extensions.
- **Bounded decoding.** Both codecs refuse nesting beyond 10,000 levels and
  lengths beyond the end of the document, so a size limit bounds the memory
  a body takes.
- **A standalone decoder.** The
  [`native`](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/msgpack/native)
  package decodes native MessagePack from anywhere, such as a message bus,
  with the same bounds and no httpx code.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/codec/msgpack
```

## Which package to import

- `httpx/codec/msgpack`, for HTTP requests and responses. Importing it registers
  `Codec` with httpx, whose typed helpers then list `application/msgpack` in the
  `Accept` header they send, in the whole program.
- `httpx/codec/msgpack/native`, for native MessagePack from anywhere else.
  Importing it registers nothing and links no httpx code, so the program's
  HTTP requests stay as they are.

```go
var event Event
err := native.Unmarshal(message, &event)
```

## Quick start

Encode the request, then decode the reply with the codec the call selects.
This is [`Example`](example_test.go) without its local server.

```go
// import "github.com/ashtonian/pkg/httpx/codec/msgpack"
req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
if err != nil {
	return err
}
err = httpx.EncodeRequest(req, msgpack.Codec, User{ID: 1, Name: "Ada"})
if err != nil {
	return err
}
user, resp, err := httpx.Do[User](client, req, httpx.WithResponseCodecs(msgpack.Codec))
if resp != nil {
	defer func() { _ = resp.Body.Close() }() // Also on a decoding error.
}
if err != nil {
	return err
}
if resp.StatusCode != http.StatusOK {
	err = fmt.Errorf("saving user: HTTP %d", resp.StatusCode)
	return err
}
```

## Usage

### Choose the codec per call

`httpx.WithResponseCodecs` picks one call's decoders and the `Accept` it
sends. Without it, the call accepts every registered codec, and JSON is
listed before MessagePack with equal weight. Select `NativeCodec` on the
endpoints of a native peer:

```go
attachment, resp, err := httpx.Get[Attachment](ctx, client, endpoint,
	httpx.WithResponseCodecs(msgpack.NativeCodec))
```

To use the native model for every typed MessagePack response instead, call
`httpx.RegisterCodec(msgpack.NativeCodec)` at startup. Both codecs use
`application/msgpack`, so every endpoint in the program must then speak the
native model. Direct calls to `Codec` or `NativeCodec` do not depend on which
one is registered.

### Data models

`Codec` uses `encoding/json` for struct selection and typed values. `json:"-"`,
`json:"-,"`, embedded fields, `omitempty`, `omitzero`, pointers, maps and slices
have the same meaning as in JSON, and `msgpack` tags do not override that model.
Byte slices become base64 strings; UUIDs, timestamps and other custom JSON or
text values use their JSON form. Decoding invokes the target's JSON
unmarshaler. `NativeCodec` uses the library's own model and does not honor
`json:"-"`. The same value on the wire:

```go
jsonModel, err := msgpack.Codec.Encode(attachment)
if err != nil {
	return err
}
nativeModel, err := msgpack.NativeCodec.Encode(attachment)
```

Here `jsonModel` decodes to `map[data:AQID name:a.bin]` and `nativeModel` to
`map[data:[1 2 3] name:a.bin secret:s3]`: base64 text against binary, and
the `json:"-"` field left out against kept.

`Codec` materializes a JSON document and intermediate values, so it buffers
complete representations and does not stream. `NativeCodec` calls
`native.Marshal` and `native.Unmarshal`, which support the library's tags,
binary and time values and custom extensions without JSON transcoding.

### Numbers over Codec

What a receiver decodes from the MessagePack body is what it decodes from the
JSON body, or encoding fails:

- **64-bit integers**, signed or unsigned, become MessagePack integers at full
  precision.
- **Larger integers spelled as `encoding/json` writes a float64** (it writes
  those from 2^64 up to 1e21 in integer syntax) become that float64, so every
  finite Go float64 encodes. Any other integer literal that large is
  rejected, since a `json.Number` receiver would see it rounded.
- **A fraction or exponent** (`1e3`, `1000.0`) makes a float64, which decodes
  back with a fraction or exponent, so an integer target refuses it over both
  codecs, as `encoding/json` refuses `1e3` for an `int64`.
- **A fraction or exponent on an integer in the 64-bit range that float64
  cannot hold exactly**, such as `9007199254740993.0`, is rejected rather than
  rounded: write it as an integer.
- **Other non-integers**, and integers beyond the 64-bit range written with a
  fraction or exponent, round to the nearest float64, as `encoding/json`
  rounds them for a `float64` or `any` target. A `json.Number` target
  receives that float64's text, which can be spelled differently from the
  literal sent.
- **Negative zero** is the one difference: MessagePack has one, the float
  `encoding/json` writes as `-0`, so `-0.0` decodes into an integer as 0 where
  JSON refuses it.
- **Nonfinite numbers** are rejected.

### What each direction refuses

Decoding with `Codec` rejects non-string map keys, invalid UTF-8, unsupported
extensions, malformed or trailing data and nesting beyond JSON's 10,000-level
bound. Native binary and timestamp values decode to their JSON string forms,
and native extension callbacks are not run. Encoding goes through
`encoding/json` first, so it does what `encoding/json` does: integer and
text-marshaling map keys become strings, and invalid UTF-8 becomes U+FFFD.

### Bounded decoding

Both decoders read the document one value header at a time and refuse two
kinds of document before acting on them:

- Arrays and maps nested deeper than 10,000 levels. The decoders recurse on
  nesting, and a Go stack overflow ends the process.
- An array, map, string, binary value or extension longer than the rest of the
  document. The lengths of nested arrays and maps count together, each value
  as at least one byte. A decoder that believed the lengths would allocate
  what they claim: five bytes claiming 5 million map entries take the native
  library 350 MB, and a 15 KB chain of nested arrays, each claiming the rest
  of the document, adds up to 371 MB. A body size limit does not help against
  that.

Apart from these refusals, `native.Unmarshal` decodes every document as
`msgpack.Unmarshal` decodes it, to the same values and errors, so it can
replace it. Bytes after the first value are ignored, as they are there.
Where `msgpack.Unmarshal` panics, `native.Unmarshal` returns an error. A
refusal can leave the target partly filled, as any decoding error of the
library does. `ExampleUnmarshal` shows a five-byte map header refused.

`NativeCodec.Encode` and `native.Marshal` do not detect a value that contains
itself: the library recurses until the stack overflows, which ends the process.

## Documentation

- [Requests and responses](../../docs/requests.md#choose-the-response-codecs):
  codec selection and the typed helpers.
- [Compression and codecs](../../docs/codecs-compression.md): the codec
  registry and its process-wide effect.
- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/msgpack#pkg-examples):
  the examples with their servers.

## Configuration

| Setting | Type | Default | Description |
|---|---|---|---|
| `Codec` | `httpx.Codec` | registered on import | JSON tags, field selection, omission rules and JSON or text marshal methods |
| `NativeCodec` | `httpx.Codec` | not registered | Native MessagePack tags, binary values, extensions and marshal methods |
| `httpx.WithResponseCodecs(codecs...)` | decode option | every registered codec | One call's `Accept` and response decoders |
| `httpx.WithMaxResponseBytes(n)` | `int64` | 10 MiB | A typed helper's read bound; direct codec calls get the caller's bytes |

`native.Marshal(v)` is the library's `msgpack.Marshal`, and
`native.Unmarshal(data, v)` its `msgpack.Unmarshal` with the bounds above.

## Operations

The codecs hold no connections, goroutines, health endpoints or metrics.
Encoding/decoding failures return to the caller. For mismatched fields, check
the selected JSON/native model and both endpoints' tags. For malformed or
unsupported values, inspect the representation under the application's
privacy policy. For `httpx.ErrResponseTooLarge`, deliberately change the typed
helper's bound or use a streaming protocol.

Both codecs name the value they refused and its byte offset; `Codec` puts
`msgpack JSON document: ` in front:

- `msgpack: map of length 5000000 at byte 0: at least 10000000 more bytes are
  due and 0 remain: unexpected EOF`: the body was cut short, isn't
  MessagePack, or is hostile. Compare its size with what the sender wrote.
  The error matches `io.ErrUnexpectedEOF`. Code that passes the same bodies to
  `msgpack.Unmarshal` itself has no such bound: a few bytes there can exhaust
  memory whatever `httpx.WithMaxResponseBytes` allows.
- `msgpack: array at byte 10000: nesting exceeds 10000`: the sender nests
  without end, or the body is hostile. Check the sender for a structure that
  contains itself.
- `msgpack: the decoder panicked decoding into *api.Event: reflect: call of
  reflect.Value.IsNil on struct Value` (`NativeCodec` and `native.Unmarshal`
  only): the body holds a nil for a `time.Time` field, on which the library
  panics. Have the sender leave the field out, or
  receive a `*time.Time`. Any other value after the type comes from a bug in the
  library or in a type's own decode method: the error names the target, so
  decode the same body into it in a test to get the stack trace.

Typed helpers decode successful representations by content type. Check
`resp.StatusCode` and close every non-nil response body, including after a
decode error; see [body ownership](../../docs/requests.md#optional-typed-calls).

## Security

The default follows JSON's field visibility and custom marshaler contract.
`NativeCodec` does **not** enforce `json:"-"`: a native peer must use appropriate
`msgpack` tags and its own exposure policy. Choose the model explicitly before
sharing API structs with a native protocol.

Both codecs refuse lengths beyond the document and nesting beyond 10,000
levels, so the memory a body takes grows linearly with its size and a size
limit bounds it. Apply one before decoding untrusted bodies: typed helpers
use `httpx.WithMaxResponseBytes`, while direct codec calls and
`native.Unmarshal` decode whatever slice they are given. How much memory per
byte depends on the target. Into `any` or maps, valid bodies measured up to
about 250 bytes of heap per body byte with `Codec`, which builds a JSON
document and lets `encoding/json` decode it, and about 170 with `NativeCodec`.

The bounds of `NativeCodec` and `native.Unmarshal` cover what the library decodes.
They do not cover:

- a type's own `DecodeMsgpack`, `UnmarshalMsgpack` or extension decoder that
  recurses by itself or calls `msgpack.Unmarshal` on its payload;
- a map type whose values are that same type, such as
  `type Tree map[string]Tree`, where extensions can hide nesting. Don't decode
  untrusted documents into one;
- the size of the target's elements. A one-byte value can fill a whole struct
  in a slice, so the response-size limit, or the size of the message passed to
  `native.Unmarshal`, still decides how much memory a valid document takes.

## Dependencies

- `github.com/ashtonian/pkg/httpx`: the codec interface, registry and typed
  helpers, at the version `go.mod` requires. `native` does not import it.
- `github.com/vmihailenco/msgpack/v5` v5.4.1: the wire encoding and the
  native model.

## Build and test

```sh
go test -race ./...
go test -tags=unit -race ./...
go test -tags=integration -race ./...
```

The first runs the examples; the unit lane also checks that each README
snippet is an excerpt of one. [Development](../../docs/development.md) covers
the test lanes.

## Code map

| File | Responsibility |
|---|---|
| `msgpack.go` | `Codec`, `NativeCodec` and default registration |
| `jsonmodel.go` | JSON-model transcoding and wire validation |
| `native/native.go` | `Marshal`, and `Unmarshal` through the bounded reader with panics recovered |
| `internal/limit/limit.go` | The nesting bound both codecs share |
| `internal/limit/reader.go` | The reader both decoders read through: nesting and length bounds |
| `example_test.go`, `native/example_test.go` | The examples the README quotes |
| `readme_test.go` | Fails when a README snippet is not an excerpt of an example |

## License

[MIT](LICENSE).
