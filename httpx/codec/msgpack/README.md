# httpx/codec/msgpack

MessagePack codecs for [`httpx`](../../README.md). The default `Codec` carries the API's JSON data model in MessagePack, written from and read into Go values directly; `New` returns the same model with options, such as IDs and times in binary. `NativeCodec` explicitly selects the native semantics of `github.com/vmihailenco/msgpack/v5`. Importing the package registers the default for `application/msgpack` typed responses, and `httpx.EncodeRequest` accepts either codec for requests.

## Installation

```bash
go get github.com/ashtonian/pkg/httpx/codec/msgpack
```

Requires Go 1.26 or later.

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
| `Codec` | `httpx.Codec` | Registered on import | JSON tags, field selection, omission rules and JSON/text marshal methods; the same as `New()` |
| `New(opts...)` | `httpx.Codec` | Not registered | The same model with the options below |
| `WithBinaryTypes()` | `Option` | Off: JSON's text | Writes UUIDs as 16 raw bytes, `time.Time` as the timestamp extension and byte slices as binary |
| `WithDisallowUnknownFields()` | `Option` | Off: ignored | Decode refuses a map key no field of the destination struct takes |
| `NativeCodec` | `httpx.Codec` | Explicit opt-in | Native MessagePack tags, binary values, extensions and marshal methods |
| `httpx.WithMaxResponseBytes(n)` | `int64` decode option | 10 MiB | Bounds a typed helper's response read; direct codec calls receive the caller's byte slice |

A codec is a value with no shared settings. Pass the one an endpoint needs,
or register it at startup to use it for every typed MessagePack response:
`httpx.RegisterCodec(msgpack.New(msgpack.WithBinaryTypes()))`. All of them use
`application/msgpack`, and direct calls do not depend on which one is
registered. `NativeCodec` has a different data model, so both endpoints must
agree on it.

## Representation contract

`Codec` writes the document `encoding/json` describes for a value, in the same
member order, and reads a document into a value by the same rules. `json:"-"`,
`json:"-,"`, embedded fields and name conflicts, `omitempty`, `omitzero`,
`string`, nil pointers, maps and slices mean what they mean in JSON. `msgpack`
tags do not override that model. Nothing passes through JSON text except:

- a type with its own `MarshalJSON` or `UnmarshalJSON` method, for that value
  alone; text methods and `time.Time` are written and read directly;
- a `json.RawMessage`, which holds JSON text on the Go side;
- a type whose JSON form depends on the Go release, left to the `encoding/json`
  of the running program: the methods and struct tag options Go 1.27 added, and
  map keys that are neither strings, integers nor text.

A type can list its own members instead of going through `MarshalJSON`: a
method `JSONMembers() iter.Seq2[string, any]` on the value or its pointer is
written as a map of what it yields, in that order. Struct tags don't apply to
the members, so leaving one out is up to the method. Yield pointers to avoid
copying large members into an `any`. A nil sequence means the value has no
members to list, and the type's other methods or fields apply. `encoding/json`
does not know this method: give the type a `MarshalJSON` that writes the same
document.

### Binary types

`WithBinaryTypes` changes how three kinds of value are written:

| Go value | `Codec` | `WithBinaryTypes` |
|---|---|---|
| A 16-byte array, or a struct of one and a flag, whose text is a UUID's | 36-character string | 16 bytes of binary |
| `time.Time` | RFC 3339 string with its offset | Timestamp extension: the instant, without its offset |
| `[]byte` | Base64 string | Binary |

Every codec made here reads both forms whatever its options, because the type
being filled says what the bytes are. Raw UUID bytes reach a type's
`UnmarshalText` or `UnmarshalJSON` as the UUID's text, so a type that accepts
only some UUIDs still refuses the rest. With no such type to say so (`any`,
`string`, `json.RawMessage`), a binary value reads as base64 and a timestamp as
RFC 3339 in UTC. Map keys are always text, and so is what a type's own
`MarshalJSON` writes, unless it is a nullable UUID. A peer that does not use
this package needs MessagePack's binary and timestamp support, and has to know
which fields are IDs.

### Numbers

A Go integer is a MessagePack integer and a Go float a MessagePack float, so
an integer target refuses a float even when it is whole, as `encoding/json`
refuses `1000.0` for an `int64`. An `any` receives an integer as `int64`, or as
`uint64` above its range, and a float as `float64`: no integer is rounded.

In JSON text, which is what `json.Number`, `json.RawMessage` and a
`MarshalJSON` method hold, an integer literal becomes a MessagePack integer
with full signed or unsigned 64-bit precision. Beyond those ranges, an integer
literal spelled exactly as `encoding/json` writes a float64 (it writes those
from 2^64 up to 1e21 in integer syntax) becomes that float64; any other integer
literal that large is rejected, since a `json.Number` receiver would see it
rounded. A literal with a fraction or exponent (`1e3`, `1000.0`) becomes a
float64, and a MessagePack float becomes JSON text with a fraction or exponent.
Such a literal whose value is an integer in the 64-bit range that float64
cannot hold exactly, such as `9007199254740993.0`, is rejected rather than
rounded: write it as an integer. Other non-integers, and integers beyond the
64-bit range written with a fraction or exponent, round to the nearest float64.

A float32 is written as the float64 with its decimal text, so `0.1` stays
`0.1`. MessagePack has one negative zero, the float `encoding/json` writes as
`-0`, so `-0.0` decodes into an integer as 0 where JSON refuses it.

### Refused documents

A document is checked whole before any of it is stored, so a malformed one
leaves the destination as it was. Refused are truncated or trailing data,
lengths beyond the end of the data (before anything is allocated for them), a
map key that appears twice, keys that are not strings, invalid UTF-8,
nonfinite numbers, timestamps outside the years 0 to 9999, other extensions,
and nesting beyond JSON's 10,000 levels. `encoding/json` takes the last of two
equal keys; here a repeated key is an error even inside a `json.RawMessage`.
Keys that differ only in case are different keys; the later one sets a field
that matches both, as in `encoding/json`.

Also as in `encoding/json`, a value that doesn't fit its Go type is passed over
and the rest of the document is still stored. Decode returns the first such
error: a `*json.UnmarshalTypeError` naming the place in the document, or what
the type's own method returned.

Encode refuses what `encoding/json` refuses: channels, functions, complex and
nonfinite numbers, and values that contain themselves.
It writes the members a `MarshalJSON` or `JSONMembers` method returns as they
come, so a method that repeats a name makes a document Decode refuses.

## API / Interfaces

- `Codec httpx.Codec` — JSON-model `Encode`, `Decode` and `ContentType`.
- `New(opts ...Option) httpx.Codec` — the same model with options; safe for concurrent use.
- `Option` — `WithBinaryTypes()` and `WithDisallowUnknownFields()`.
- `ErrUnknownField` — matched with `errors.Is` by a refusal of `WithDisallowUnknownFields`. `UnknownFieldError` carries the key's place as an RFC 6901 JSON Pointer in `Pointer`.
- `NativeCodec httpx.Codec` — native `msgpack.Marshal` / `msgpack.Unmarshal` and the same content type.
- Importing the package calls `httpx.RegisterCodec(Codec)`.

## Build / Run / Test

The quick start above is mirrored in `example_test.go`. From this module:

```sh
go test -tags=unit -race .
go test -tags=integration -race .
```

The repository's `make httpx-release-check` also tests downloaded module
archives and examples outside the workspace.

## Operations

The codecs hold no connections, goroutines, health endpoints or metrics.
Each Go type's layout is worked out on first use and kept, so that memory is
bounded by the program's types. Encoding buffers are reused; one that has grown
past 1 MiB is dropped. Both directions hold the whole document in memory and
are not streaming operations. A document larger than 4 GiB is not written.

Encoding/decoding failures return to the caller. "repeated map key" means the
sender wrote one name twice in a map: fix the sender. "cannot unmarshal number
1000.0 into … int64" means the sender holds that field as a float: send an
integer, or receive a `float64`. For mismatched fields, check
the selected JSON/native model and both endpoints' tags. For malformed or
unsupported values, inspect the representation under the application's
privacy policy. For `ErrResponseTooLarge`, deliberately change the typed
helper's bound or use a streaming protocol.

Typed helpers decode successful representations by content type. Check
`resp.StatusCode` and close every non-nil response body, including after a
decode error; see [body ownership](../../docs/requests.md#optional-typed-calls).

## Security

The default follows JSON's field visibility and custom marshaler contract.
`NativeCodec` does **not** enforce `json:"-"`: a native peer must use appropriate
`msgpack` tags and its own exposure policy. Choose the model explicitly before
sharing API structs with a native protocol. Apply response-size limits before
decoding untrusted bodies; direct codec calls impose no separate byte limit.
A hostile document cannot name a length it does not contain, nest past the
bound or repeat a key, but what it decodes to can take more memory than its
bytes do: a one-byte null still takes a whole element of a slice of structs.

## External Dependencies

- `github.com/ashtonian/pkg/httpx` — codec interface, registration and typed helpers, required at a published version; the repository workspace supplies local source during development.
- `github.com/vmihailenco/msgpack/v5` — `NativeCodec`. Versions are pinned in `go.mod`.

## Code Map

| File | Responsibility |
|---|---|
| `msgpack.go` | `Codec`, `New`, its options, `NativeCodec` and default registration |
| `encode.go`, `encode_plan.go` | Writing values; the cached plan for each Go type |
| `decode.go`, `decode_plan.go` | Reading values; the cached plan for each Go type |
| `fields.go` | The members `encoding/json` selects from a struct |
| `check.go` | Validation of a whole document before it is decoded |
| `json_read.go`, `json_write.go` | JSON text to MessagePack and back |
| `number.go`, `uuid.go` | Number and UUID forms |
| `wire.go` | MessagePack format bytes |
| `errors.go` | `ErrUnknownField`, `UnknownFieldError` and document pointers |

## References

- Parent: [`httpx`](../../README.md)
- Upstream: [vmihailenco/msgpack](https://github.com/vmihailenco/msgpack)
