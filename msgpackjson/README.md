# msgpackjson

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/msgpackjson.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/msgpackjson)

MessagePack by `encoding/json`'s rules, for Go programs that already describe
their data with `json` tags. `msgpackjson.Marshal` writes the document
`json.Marshal` would write, in MessagePack: the same members in the same order,
with the same names, omissions and marshal methods. `msgpackjson.Unmarshal`
reads it back as `json.Unmarshal` reads the text. No JSON text is made on the
way for ordinary types.

Go 1.26+ · standard library only · MIT

## Install

```sh
go get github.com/ashtonian/pkg/msgpackjson@latest
```

The module is pre-1.0; minor releases may change its API.

## Quick start

```go
package main

import (
	"encoding/json"
	"fmt"

	"github.com/ashtonian/pkg/msgpackjson"
)

type Reading struct {
	Sensor string            `json:"sensor"`
	Value  float64           `json:"value"`
	Labels map[string]string `json:"labels,omitempty"`
	Secret string            `json:"-"`
}

func main() {
	reading := Reading{Sensor: "t-1", Value: 21.5, Labels: map[string]string{"site": "north"}, Secret: "never sent"}
	data, err := msgpackjson.Marshal(reading)
	if err != nil {
		panic(err)
	}
	text, err := json.Marshal(reading)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%d bytes, JSON takes %d\n", len(data), len(text))

	var received Reading
	err = msgpackjson.Unmarshal(data, &received)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%+v\n", received)
}
```

```text
46 bytes, JSON takes 55
{Sensor:t-1 Value:21.5 Labels:map[site:north] Secret:}
```

## When to use it

| You have | Use |
|---|---|
| Types with `json` tags, and peers that should see the same document in JSON and MessagePack | `msgpackjson.Marshal` and `msgpackjson.Unmarshal` |
| The same types, and every peer uses this package | `msgpackjson.New` with [`WithBinaryTypes`](#binary-ids-times-and-bytes), for smaller documents |
| httpx clients and servers | [`httpx/codec/msgpack`](../httpx/codec/msgpack/README.md), which sets the content type and reads responses |
| Types with `msgpack` tags, or peers that expect MessagePack's own extensions | [`vmihailenco/msgpack`](https://github.com/vmihailenco/msgpack) |
| Readers that are people | `encoding/json` |

`msgpack` tags and methods are ignored here, and there is no streaming encoder
or decoder: a document is one byte slice.

## Options

`msgpackjson.New` returns a `Codec`, safe for concurrent use, whose `Marshal`
and `Unmarshal` apply the options it was given.

| Option | Default | Description |
|---|---|---|
| `WithBinaryTypes()` | Off: JSON's text | Writes UUIDs as 16 bytes, `time.Time` as the timestamp extension and byte slices as binary |
| `WithNumberTypes()` | Off: JSON's numbers | Writes every float as a MessagePack float, and decodes integers into an `any` as `int64` or `uint64` |
| `WithDisallowUnknownFields()` | Off: ignored | Refuses a map key no field of the destination struct takes |

### Binary IDs, times and bytes

```go
	order := sampleOrder()
	binary := msgpackjson.New(msgpackjson.WithBinaryTypes())
	compact, err := binary.Marshal(order)
```

| Go value | Default | `WithBinaryTypes` |
|---|---|---|
| A 16-byte array, or a struct of one and a flag, whose text is a UUID's | 36-character string | 16 bytes of binary |
| `time.Time` | RFC 3339 string with its offset | Timestamp extension: the instant, without its offset |
| `[]byte` | Base64 string | Binary |

**Upgrade receivers first.** `msgpackjson.Unmarshal` reads both forms with or
without the option, because the type being filled says what the bytes are. A
receiver that decodes some other way reads 16 raw bytes where it expects a
UUID's text and fails. Move every receiver to this package, then turn the option
on in the senders.

Raw UUID bytes reach a type's `UnmarshalText` or `UnmarshalJSON` as the UUID's
text, so a type that accepts only some UUIDs still refuses the rest. Where no
type says what the bytes are (`any`, `string`, `json.RawMessage`), a binary
value reads as base64 and a timestamp as RFC 3339 in UTC. Map keys are always
text, and so is what a type's own `MarshalJSON` writes, unless it is a nullable
UUID.

### Numbers that keep their type

```go
	typed := msgpackjson.New(msgpackjson.WithNumberTypes())
	data, err := typed.Marshal(map[string]any{"count": int64(9007199254740993), "ratio": 2.0})
```

JSON has one kind of number: `json.Marshal` writes `2.0` as `2`, and an `any`
receives every number as a `float64`, which rounds integers above 2^53. The
default follows it. With the option the `any` above holds the exact `int64`, and
`ratio` stays a float on the wire, which an integer field then refuses.

### Unknown fields

```go
	unknown, ok := errors.AsType[*msgpackjson.UnknownFieldError](err)
	if ok {
		fmt.Println("no field for", unknown.Pointer)
	}
```

The error matches `ErrUnknownField` with `errors.Is`, and `Pointer` locates the
key as an RFC 6901 JSON Pointer. The rest of the document is still stored.

## What matches encoding/json, and what can't

The tests hold `Marshal` to the bytes that carrying `json.Marshal`'s own text
over to MessagePack gives, and `Unmarshal` to the values `json.Unmarshal` gives,
refusing what it refuses, on every Go release the module supports. These pass
through JSON text to get there:

- a type with its own `MarshalJSON` or `UnmarshalJSON` method, for that value
  alone; text methods and `time.Time` are written and read directly;
- a `json.RawMessage`, which holds JSON text in Go;
- a type whose JSON form depends on the Go release: the methods and tag options
  Go 1.27 added, and map keys that are neither strings, integers nor text.

MessagePack carries a number's value and not its text, which leaves four
differences:

- **A float's spelling is lost.** A `json.Number` of `12.50` arrives as `12.5`,
  and `1e3` as `1000.0`.
- **Some integers are refused, not rounded.** An integer in JSON text (a
  `json.Number`, a `json.RawMessage`, or what `MarshalJSON` returns) that neither
  64 bits nor a `float64` holds exactly fails to encode: `18446744073709551616`,
  and `9007199254740993.0`, which its fraction makes a float. Write it as a
  64-bit integer or a string.
- **An integer field refuses another library's float,** even a whole one, as
  `encoding/json` refuses `1000.0`.
- **`-0.0` decodes into an integer as 0,** where `encoding/json` refuses it:
  MessagePack has one negative zero, and `encoding/json` writes it as `-0`.

## Errors

`Marshal` returns `encoding/json`'s errors: `*json.UnsupportedTypeError`,
`*json.UnsupportedValueError`, which includes a value that contains itself, and
`*json.MarshalerError` around what a type's own method returned.

`Unmarshal` checks the whole document before it stores any of it, so malformed
data leaves the destination as it was. It refuses truncated or trailing data,
lengths beyond the end of the data, keys that are not strings, invalid UTF-8,
numbers that are not finite, timestamps outside the years 0 to 9999, other
extensions, and nesting beyond `encoding/json`'s 10,000 levels. Then, as in
`encoding/json`, a value that doesn't fit its Go type is passed over, the rest is
stored, and the first such error is returned: a `*json.UnmarshalTypeError` whose
`Field` is the place in the document, or the error of the type's own method.

| Symptom | Check |
|---|---|
| `document at byte N: truncated: unexpected EOF` | The data was cut short, or is not MessagePack |
| `cannot unmarshal number 1000.0 into … int64` | The sender writes a float there: another library, or `WithNumberTypes` |
| A receiver without this package fails on UUIDs, times or bytes | The sender has [`WithBinaryTypes`](#binary-ids-times-and-bytes) on |
| `an integer is outside the 64-bit range`, or `has no exact float64 form` | A `json.Number`, `json.RawMessage` or `MarshalJSON` text holds [an integer that would be rounded](#what-matches-encodingjson-and-what-cant) |

## Operations and security

- **Memory.** Each Go type's layout is worked out on first use and kept, so that
  memory is bounded by the program's types. Encoding buffers are reused, and one
  that has grown past 1 MiB is dropped. A document larger than 4 GiB is refused.
- **Untrusted data.** Nothing is allocated for a length the document doesn't
  hold, and nesting is bounded, but a document can take more memory decoded than
  encoded: a one-byte null fills a whole element of a slice of structs. Limit the
  size of what you read before decoding it.
- **Hidden fields.** A `json:"-"` field is never written or filled, whatever its
  other tags say.
- **No I/O.** The package starts no goroutines, logs nothing and exports no
  metrics.

## Build and test

```sh
make test-msgpackjson                                    # tests, race detector on
make msgpackjson-release-check                           # the module as a consumer downloads it
go test -run '^$' -bench . ./msgpackjson                 # against encoding/json and vmihailenco/msgpack
```

The module needs only the standard library. Its tests use
[`vmihailenco/msgpack`](https://github.com/vmihailenco/msgpack) to check
documents against another implementation.

## Code map

| File | Responsibility |
|---|---|
| `msgpackjson.go` | `Marshal`, `Unmarshal`, `Codec` and its options |
| `encode.go`, `encode_plan.go`, `encode_map.go` | Writing values; the cached plan for each Go type; maps in key order |
| `decode.go`, `decode_plan.go` | Reading values; the cached plan for each Go type |
| `fields.go` | The members `encoding/json` selects from a struct |
| `check.go` | Validation of a whole document before it is decoded |
| `json_read.go`, `json_write.go` | JSON text to MessagePack and back |
| `number.go`, `uuid.go` | Number and UUID forms |
| `wire.go` | MessagePack's format bytes |
| `errors.go` | `ErrUnknownField`, `UnknownFieldError` and document pointers |
| `textpath_test.go` | The reference the tests compare with: `encoding/json`'s text carried over by another library |
