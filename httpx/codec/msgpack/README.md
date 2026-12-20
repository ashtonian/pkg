# httpx/codec/msgpack

MessagePack codecs for [`httpx`](../../README.md), using `github.com/vmihailenco/msgpack/v5`. The default `Codec` carries the API's JSON data model in MessagePack; `NativeCodec` explicitly selects native MessagePack semantics. Importing the package registers the default for `application/msgpack` typed responses, and `httpx.EncodeRequest` accepts either codec for requests.

The [`native`](native/native.go) package holds the bounded decoder behind `NativeCodec`, for programs that decode native MessagePack outside httpx.

## Installation

```bash
go get github.com/ashtonian/pkg/httpx/codec/msgpack
```

Requires Go 1.26 or later. The `native` package is in the same module.

## Which package to import

- `httpx/codec/msgpack`, for HTTP requests and responses. Importing it registers
  `Codec` with httpx, whose typed helpers then list `application/msgpack` in the
  `Accept` header they send, in the whole program.
- `httpx/codec/msgpack/native`, for native MessagePack from anywhere else, such
  as a message bus. Importing it registers nothing and links no httpx code, so
  the program's HTTP requests stay as they are.

```go
var event Event
err := native.Unmarshal(message, &event)
```

## Quick Start

```go
//go:build unit

package msgpack_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack"
)

type User struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

func Example() {
	// A server that reads and answers MessagePack.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := httpx.ReadAtMost(r.Body, 1<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var in User
		err = msgpack.Codec.Decode(data, &in)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		out, err := msgpack.Codec.Encode(User{ID: in.ID, Name: in.Name + " (saved)"})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", msgpack.Codec.ContentType())
		// The local client reads the whole response; write failures end this handler.
		_, _ = w.Write(out)
	}))
	defer srv.Close()

	// Encode the body as MessagePack; httpx.Do decodes the response by its
	// Content-Type, which importing the package registered.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = httpx.EncodeRequest(req, msgpack.Codec, User{ID: 1, Name: "Ada"})
	if err != nil {
		fmt.Println(err)
		return
	}
	user, resp, err := httpx.Do[User](srv.Client(), req)
	if resp != nil {
		defer resp.Body.Close() // Also close bodies returned alongside decode errors.
	}
	if err != nil {
		fmt.Println(err)
		return
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Println("unexpected status:", resp.Status)
		return
	}
	fmt.Println(resp.StatusCode, user.Name)
	// Output: 200 Ada (saved)
}
```

## Configuration

| Selection | Type | Default | Description |
|---|---|---|---|
| `Codec` | `httpx.Codec` | Registered on import | JSON tags, field selection, omission rules and JSON/text marshal methods |
| `NativeCodec` | `httpx.Codec` | Explicit opt-in | Native MessagePack tags, binary values, extensions and marshal methods |
| `httpx.WithMaxResponseBytes(n)` | `int64` decode option | 10 MiB | Bounds a typed helper's response read; direct codec calls receive the caller's byte slice |

To use the native model for all typed MessagePack responses, call
`httpx.RegisterCodec(msgpack.NativeCodec)` at startup. Both codecs use
`application/msgpack`; endpoints must agree on the data model. Direct calls
to `Codec` or `NativeCodec` do not depend on which one is registered.

## Representation contract

`Codec` uses `encoding/json` for struct selection and typed values. `json:"-"`,
`json:"-,"`, embedded fields, `omitempty`, `omitzero`, pointers, maps and slices
have the same meaning as in JSON. `msgpack` tags do not override that model.
Byte slices become base64 strings; UUIDs, timestamps and other custom JSON/text
values use their JSON form. Decoding invokes the target's JSON unmarshaler.

A number means the same over both codecs: what a receiver decodes from the
MessagePack body is what it decodes from the JSON body, or encoding fails.
JSON integer literals become MessagePack integers with full signed or
unsigned 64-bit precision. Beyond those ranges, an integer literal spelled
exactly as `encoding/json` writes a float64 (it writes those from 2^64 up
to 1e21 in integer syntax) becomes that float64, so every finite Go float64
encodes; any other integer literal that large is rejected, since a
`json.Number` receiver would see it rounded. A literal
with a fraction or exponent (`1e3`, `1000.0`) becomes a float64, and decoding
writes a MessagePack float back with a fraction or exponent, so an integer
target refuses it over both codecs, as `encoding/json` refuses `1e3` for an
`int64`. Such a literal whose value is an integer in the 64-bit range that
float64 cannot hold exactly, such as `9007199254740993.0`, is rejected
rather than rounded: write it as an integer. Other non-integers, and
integers beyond the 64-bit range written with a fraction or exponent,
round to the nearest float64, as `encoding/json` rounds them for a `float64`
or `any` target; a `json.Number` target receives that float64's text, which
can be spelled differently from the literal sent. The one
difference is negative zero: MessagePack has one, the float
`encoding/json` writes as `-0`, so `-0.0` decodes into an integer as 0
where JSON refuses it. Nonfinite numbers, non-string map keys, invalid UTF-8, unsupported
extensions, malformed/trailing data and nesting beyond JSON's 10,000-level
bound are rejected. Native binary and timestamp values decode to their JSON
string forms; native extension callbacks are not invoked by the default codec.

Encoding and decoding materialize a JSON document and intermediate values.
They buffer complete representations and are not streaming operations.
`NativeCodec` calls `native.Marshal` and `native.Unmarshal`, which use the native
library and support its tags, binary/time values and custom extensions without
JSON transcoding.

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
replace it. Bytes after the first
value are ignored, as they are there. Where `msgpack.Unmarshal` panics,
`native.Unmarshal` returns an error. A refusal can leave the target partly filled,
as any decoding error of the library does.

`NativeCodec.Encode` and `native.Marshal` do not detect a value that contains
itself: the library recurses until the stack overflows, which ends the process.

## API / Interfaces

- `Codec httpx.Codec` — JSON-model `Encode`, `Decode` and `ContentType`.
- `NativeCodec httpx.Codec` — `native.Marshal` / `native.Unmarshal` with the same content type.
- Importing the package calls `httpx.RegisterCodec(Codec)`.
- `native.Marshal(v any) ([]byte, error)` — the library's `msgpack.Marshal`.
- `native.Unmarshal(data []byte, v any) error` — the library's `msgpack.Unmarshal` with bounds on what it decodes.

## Build / Run / Test

The quick start above is mirrored in `example_test.go`. From this module:

```sh
go test -tags=unit -race ./...
go test -tags=integration -race ./...
```

The repository's `make httpx-release-check` also tests downloaded module
archives and examples outside the workspace, and that `native` imports no httpx.

## Operations

The codecs hold no connections, goroutines, health endpoints or metrics.
Encoding/decoding failures return to the caller. For mismatched fields, check
the selected JSON/native model and both endpoints' tags. For malformed or
unsupported values, inspect the representation under the application's
privacy policy. For `ErrResponseTooLarge`, deliberately change the typed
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

## External Dependencies

- `github.com/ashtonian/pkg/httpx` — codec interface, registration and typed helpers, required at a published version; the repository workspace supplies local source during development. `native` does not import it.
- `github.com/vmihailenco/msgpack/v5` — MessagePack wire encoding and native codec behavior. Versions are pinned in `go.mod`.

## Code Map

| File | Responsibility |
|---|---|
| `msgpack.go` | `Codec`, `NativeCodec` and default registration |
| `jsonmodel.go` | JSON-model transcoding and wire validation |
| `native/native.go` | `Marshal`, and `Unmarshal` through the bounded reader with panics recovered |
| `internal/limit/limit.go` | The nesting bound both codecs share |
| `internal/limit/reader.go` | The reader both decoders read through: nesting and length bounds |

## References

- Parent: [`httpx`](../../README.md)
- Upstream: [vmihailenco/msgpack](https://github.com/vmihailenco/msgpack)
