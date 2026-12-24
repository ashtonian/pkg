# httpx/codec/proto

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/codec/proto.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/proto)

A Protocol Buffers codec for [httpx](../../README.md)'s typed helpers, over
[`google.golang.org/protobuf`](https://pkg.go.dev/google.golang.org/protobuf).
Use it to call APIs that send and answer `application/protobuf`.

- **Encode request bodies.** `httpx.EncodeRequest(req, proto.Codec, msg)`
  marshals a generated message and sets the body, its length and
  `Content-Type`.
- **Decode responses.** `httpx.Do`, `Get` and `Post` given
  `httpx.WithResponseCodecs(proto.Codec)`, and `DecodeResponse` given the
  codec, decode a protobuf response into a message pointer. Importing the
  package changes no request.
- **Refuse other media types.** `httpx.WithResponseCodecs(proto.Codec)` makes
  a JSON or XML answer fail with `httpx.ErrNoCodec` instead of decoding into
  the message.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/codec/proto
```

## Quick start

Encode the request, then decode the reply into the message pointer the type
parameter names. This is [`Example`](example_test.go) without its local
server.

```go
// import "github.com/ashtonian/pkg/httpx/codec/proto"
req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
if err != nil {
	return err
}
err = httpx.EncodeRequest(req, proto.Codec, wrapperspb.String("Ada"))
if err != nil {
	return err
}
reply, resp, err := httpx.Do[*wrapperspb.StringValue](client, req, httpx.WithResponseCodecs(proto.Codec))
if resp != nil {
	defer func() { _ = resp.Body.Close() }() // Also on a decoding error.
}
if err != nil {
	return err
}
if resp.StatusCode != http.StatusOK {
	err = fmt.Errorf("greeting: HTTP %d", resp.StatusCode)
	return err
}
```

## Usage

### Refuse answers that are not protobuf

The typed helpers pick a decoder by the response's media type, and without a
selection they decode JSON and XML. A 200 `application/json` answer, such as
a JSON error page, then decodes into the generated struct through
`encoding/json` without an error, and a protobuf answer is `httpx.ErrNoCodec`.
Select `proto.Codec` on protobuf endpoints:

```go
reply, resp, err := httpx.Get[*wrapperspb.StringValue](ctx, client, endpoint,
	httpx.WithResponseCodecs(proto.Codec))
if resp != nil {
	defer func() { _ = resp.Body.Close() }()
}
if errors.Is(err, httpx.ErrNoCodec) {
	err = fmt.Errorf("getting greeting: %s is not protobuf: %w", resp.Header.Get("Content-Type"), err)
	return err
}
```

Only a call that selects the codec lists `application/protobuf` in `Accept`,
so an origin that prefers protobuf answers the program's other calls in JSON.
The option is a value: build it once where the client is built and pass it to
each call that decodes messages.

### Decode a response from client.Do

`httpx.DecodeResponse` decodes a response you already have. Pass a pointer to
a nil message pointer; the codec allocates the message.

```go
var reply *wrapperspb.StringValue
err = httpx.DecodeResponse(resp, proto.Codec, &reply, httpx.WithMaxResponseBytes(1<<20))
```

### Message pointers and empty bodies

- **Decode into a pointer type**, `httpx.Do[*pb.Message]`. A value type,
  `httpx.Do[pb.Message]`, also decodes, but returns a copy of the message
  struct, which protobuf-go forbids.
- **An empty body** decodes to a zero-valued message, never a nil one, since
  protobuf has no null. A response the helpers do not decode (non-2xx, HEAD,
  204, 205 or no `Content-Type`) returns the zero `T`, a nil pointer.
- **Only 2xx responses are decoded.** Check `resp.StatusCode`, and close
  every non-nil `resp.Body`, a decoding failure included.

## Documentation

- [Requests and responses](../../docs/requests.md#choose-the-response-codecs):
  codec selection and the typed helpers.
- [pkg.go.dev](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/proto#pkg-examples):
  the examples with their servers.

## Configuration

The codec has no settings of its own. These choose where and how it is used:

| Setting | Type | Default | Description |
|---|---|---|---|
| `Codec` | `httpx.Codec` | not selected | `application/protobuf`, through `proto.Marshal` and `proto.Unmarshal` with their defaults |
| `httpx.WithResponseCodecs(codecs...)` | decode option | JSON and XML | One call's `Accept` and response decoders |
| `httpx.WithMaxResponseBytes(n)` | `int64` | 10 MiB | A typed helper's or `DecodeResponse`'s read bound; a direct `Codec.Decode` gets the caller's bytes |

`Codec.Encode` takes a `proto.Message`. `Codec.Decode` takes a
`proto.Message` or a pointer to a message pointer (`**pb.Message`, or a
pointer to a defined pointer type), allocating the message when the pointer
is nil; anything else fails.

## Operations

The codec holds no connections, goroutines, health endpoints or metrics.
Every failure returns to the caller:

- `httpx.ErrNoCodec` from a typed helper: the response's media type has no
  codec in this call's selection, or its `Content-Type` is malformed. With
  `WithResponseCodecs(proto.Codec)`, any answer that is not
  `application/protobuf` fails this way. Check the header the origin sent and
  the `Accept` on `resp.Request`.
- `httpx/proto: T is neither a proto.Message nor a pointer to one`: a
  protobuf response reached a destination that is not a message, typically a
  plain Go type on an endpoint whose `Accept` listed protobuf. Give that
  endpoint `httpx.WithResponseCodecs(httpx.JSON)`.
- `httpx/proto: value does not implement proto.Message` from `EncodeRequest`:
  the request body is not a generated message. Pass a message pointer.
- A `proto.Unmarshal` error such as `cannot parse invalid wire-format data`:
  the body is not this message's wire format. Typical causes are a truncated
  body, a different message type, or an HTML or JSON error page labelled
  `application/protobuf`. Inspect the bytes with `httpx.ReadAtMost` under
  the application's privacy policy.
- `httpx.ErrResponseTooLarge`: the body exceeded the typed helper's bound.
  Raise it deliberately with `WithMaxResponseBytes`, or stream.

## Security

Decoding uses `proto.Unmarshal` defaults. Unknown fields are kept on the
message and sent again if it is re-marshaled, so do not forward a decoded
message to a third party expecting only its known fields to travel. Nesting
is limited to protobuf-go's default recursion depth (10,000). Protobuf
checks wire format, not meaning: validate decoded messages before acting
on them. Typed helpers stop reading at 10 MiB by default; a direct
`Codec.Decode` call trusts the slice its caller supplies, so bound it first.

## Dependencies

- `github.com/ashtonian/pkg/httpx`: the codec interface and the typed
  helpers, at the version `go.mod` requires.
- `google.golang.org/protobuf` v1.36.12: the wire encoding.

## Build and test

```sh
go test -race .
go test -tags=unit -race .
go test -tags=integration -race .
```

The first runs the examples. `make docs-check`, from the repository root,
holds each README snippet to them: a block that is not a run of whole lines
of an example fails it. [Development](../../docs/development.md) covers the
test lanes.

## Code map

| File | Responsibility |
|---|---|
| `proto.go` | `Codec` and decoding through message pointers |
| `example_test.go` | The examples the README quotes |
| `proto_test.go`, `proto_integration_test.go` | Unit tests, and loopback servers through the typed helpers |

## License

[MIT](LICENSE).
