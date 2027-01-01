# httpx/codec/cbor

[![Go Reference](https://pkg.go.dev/badge/github.com/ashtonian/pkg/httpx/codec/cbor.svg)](https://pkg.go.dev/github.com/ashtonian/pkg/httpx/codec/cbor) · [Changelog](CHANGELOG.md)

A CBOR codec for [httpx](../../README.md)'s typed helpers, over
[`github.com/fxamacker/cbor/v2`](https://github.com/fxamacker/cbor). Use it
between Go programs that share `json`-tagged types and want smaller bodies
than JSON.

- **The fields of `encoding/json`.** Names, omission, `json:"-"`, embedding
  and marshal methods come from the same `json` tags and methods, so a type
  that hides or redacts a value in JSON hides it in CBOR.
- **Binary values.** UUIDs, times, bytes and integers have their CBOR forms.
  A page of 100 rows with two UUIDs and two times each is 39% smaller than its
  JSON, and 13% smaller after gzip.
- **One body per value.** [Maps and structs have a fixed order](#order-of-members),
  so a body can be hashed for an `ETag`, signed or compared.
- **Bounded decoding.** Nesting, lengths and repeated keys are checked before
  a document is acted on.

Requires Go 1.26 or later. The module is pre-1.0; minor releases may change
its API.

## Install

```bash
go get github.com/ashtonian/pkg/httpx/codec/cbor
```

## Quick start

Build one codec and share it. Encode the request with it, then decode the
reply with the codec the call selects. This is [`Example`](example_test.go)
without its local server.

```go
// import "github.com/ashtonian/pkg/httpx/codec/cbor"
codec, err := cbor.New()
if err != nil {
	return err
}
req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
if err != nil {
	return err
}
err = httpx.EncodeRequest(req, codec, order)
if err != nil {
	return err
}
confirmed, _, err := httpx.Do[Order](client, req, httpx.WithResponseCodecs(codec))
if err != nil {
	return err
}
```

## Which codec to use

- **CBOR**, when both ends are yours and share Go types. It is the smallest of
  the codecs that follow `json` tags.
- **[MessagePack](../msgpack/README.md)**, when the peer already speaks it.
- **JSON**, for browsers, public APIs and anything read by hand.

## Usage

### Value forms

| Go value | Written as | Also read from |
|---|---|---|
| UUID | Tag 37 over 16 bytes | Its text |
| `time.Time` | Tag 1, seconds from 1970: an integer, or a float with a fraction | RFC 3339 text |
| `[]byte` | Byte string | Base64 text |
| Integer, `*big.Int` | Integer, or a bignum beyond 64 bits | A float with no fraction |
| Integer with `json:",string"` | Integer | Its text |
| `float64`, `float32` | Float of the same size | Integer |
| Type with `MarshalJSON`, or Go 1.27's `MarshalJSONTo` | Its JSON output, converted | The same |
| Type with only `MarshalText`, or only `AppendText` on Go 1.27 | Text | The same |

A UUID is any 16-byte array type whose `MarshalText` writes a UUID's text. That
covers `github.com/google/uuid` and Go 1.27's `uuid`. A type can have another
text for its zero value, such as an empty one for an ID that is not set. That
value is written as its text, and `Decode` gives the nil UUID to the type's
`UnmarshalText`, which can refuse it.

Times under tag 1 are exact to the microsecond. Before 1698 and after 2241 a
float holds only whole seconds that well. A document with a fraction of a second
out there has all its times as RFC 3339 text in UTC, under tag 0.

`WithTextForms` writes every time that way and every UUID as its text. Times
then keep their nanoseconds, and a reader needs to know no binary form. A
document that mixes the two forms is read to the microsecond.

### Order of members

A codec writes one value as the same bytes every time. The members of a map or
struct are in the order of RFC 8949, section 4.2.1: shorter names first, and
names of one length by their bytes. Two parts of a body have another fixed
order:

- A value that [takes its JSON form](#forms-that-depend-on-the-rest-of-the-value)
  has the order of `encoding/json`: map keys sorted, struct fields as declared.
- The JSON a type writes, such as a `json.RawMessage`, keeps its own order.

The bytes still vary when a type's own marshal method varies them, and a new
version of this module can change them.

Sorting makes a document of 100 maps with seven members each take 28% longer to
encode, 42 µs instead of 33 µs on an Apple M4, and allocates nothing more. A map
of 100 structs takes 8% longer. Structs alone take no longer, since their fields
are sorted once per type. These are `encode/map`, `encode/index` and
`encode/rows` in `BenchmarkPage`.

### Forms that depend on the rest of the value

The library's settings cover every type in a value at once, so the codec picks
the ones that suit all of them, including what its interfaces hold. When no
setting gives every type its native form, some use their JSON form. `Decode`
reads each form, so this changes only the size and the speed.

**UUIDs become text** beside:

- a second UUID type
- a type with only `MarshalText`, when the UUID type has no `MarshalBinary`
  (Go 1.27's has none) or some other type has one (`netip.Addr` does)
- another byte array, when the UUID type has no `MarshalBinary`
- a type with `MarshalCBOR`, or a `cbor.Tag`, when the UUID type's zero value
  has a text of its own

**Every UUID, time and byte slice takes its JSON form** when the value holds:

- a type with both `MarshalJSON` and `MarshalText`, beside a type with only
  `MarshalText` or a UUID that becomes text
- a type with `MarshalJSONTo` or `UnmarshalJSONFrom`, or with `AppendText` and
  neither `MarshalText` nor `MarshalJSON`
- a type whose marshal method has a pointer receiver, held by value
- a map whose keys are not plain strings
- a `json.Number` in the type that is decoded into; one that is encoded is
  written as a number beside native forms
- a field with a `cbor` tag, which is ignored as `encoding/json` ignores it
- a field with `omitempty` whose type has `MarshalText`, or has `MarshalJSON`
  and is not a struct, such as `json.RawMessage`; pointers, times and UUIDs are
  not affected
- a field with `string` that is not a plain integer, or with an option other
  than `omitempty`, `omitzero` and `string`
- an integer with `string`, beside a type with `UnmarshalJSON` and no
  `MarshalJSON`

Encoding such a value takes about twice as long as its JSON.

### Untyped targets

An `any` receives what `encoding/json` would put there: a number is a
`float64`, a UUID is its text, a time is RFC 3339 text and bytes are base64
text. A program that turns a body into a generic document handles CBOR and JSON
alike. A pointer already in an `any` is decoded into, as in JSON.

`WithExactNumbers` puts a `json.Number` there instead of a `float64`, as
`json.Decoder`'s `UseNumber` does, so an integer beyond 2^53 keeps its digits.
`Encode` then refuses a `json.Number`, or a number a `MarshalJSON` wrote, that
neither an integer nor a `float64` holds: `0.10000000000000000001` is an
`ErrInexactNumber`. Without the option it is rounded.

`WithGoPeers` [keeps the type of a number](#between-go-programs) instead.

`JSON` returns the JSON document of a body, for a program that reads it with a
JSON decoder of its own. It takes the target's type, which says which integers
go in quotes.

### Between Go programs

`WithGoPeers` is for documents that are both written and read by this codec with
the option on, such as messages between services. It keeps two things that
JSON's data model loses.

**The type of a number.** An `any` receives:

- an `int64` for an integer, a `uint64` above its range and a `*big.Int` beyond
  64 bits
- a `float64` for a float, `2.0` included

Smaller types are not kept: an `int8` arrives as an `int64` and a `float32` as a
`float64`.

**JSON as it was written.** What a `MarshalJSON` method or a `json.RawMessage`
holds goes into the document as text, under tag 262, and is not converted:

- A `json.RawMessage` arrives byte for byte, so `1.50` keeps its zero.
- Any other target reads the text as `encoding/json` does. An `any` receives the
  numbers in it by their spelling: `2` is an `int64` and `2.0` a `float64`.
- A `json.Number` that no `float64` is near, such as `1e400`, is sent this way
  too. An `any` receives it as a `json.Number`.

Three limits:

- `WithMaxDepth`, `WithMaxItems` and the refusal of repeated keys do not reach
  into that text, which is bound only by the limits of `encoding/json`. Use the
  option between programs that trust each other.
- A value that [takes its JSON form](#forms-that-depend-on-the-rest-of-the-value)
  has its floats written as JSON writes them. An `any` in it that holds `2.0`
  arrives as an `int64`.
- A reader without the option takes tag 262 for bytes, so turn the option on in
  every reader before any writer.

`WithGoPeers` excludes `WithExactNumbers`; `New` refuses the two together.

### Differences from encoding/json

- A zero `time.Time` is written as null, and null leaves a time as it was.
- A `float32` carries its exact value, so `float32(1.1)` is
  `1.100000023841858` in an untyped target.
- A `time.Time` can also be read from a number without a tag, in seconds since
  1970, and can lie beyond the year 9999.
- An integer with `json:",string"` is written as a number. An untyped target
  receives a number, by default a `float64` exact up to 2^53, where JSON gives
  it text.
- A type with a `MarshalCBOR` method is written by it, and `omitempty` never
  leaves it out.

### What is refused

- **Encoding:** NaN and infinity, a value that contains itself, and whatever
  `encoding/json` refuses.
- **Decoding:** NaN and infinity, repeated keys, keys that are not text, text
  that is not UTF-8, data after the document, a UUID that does not have 16
  bytes, and a document beyond the [limits](#configuration). A type with
  `UnmarshalText` accepts only text, so a number cannot get past its checks. A
  UUID under tag 37 is stored without calling it, except for the nil UUID above.

A decoding error can leave the target partly filled, as in `encoding/json`.

## Configuration

`New` takes the options and returns an error when a limit is out of range or two
options exclude each other.

| Option | Type | Default | Description |
|---|---|---|---|
| `WithMaxDepth(levels)` | `int` | 32 | Nesting of arrays, maps and tags in a decoded document, 4 to 65535 |
| `WithMaxItems(items)` | `int` | 131072 | Elements of one array and pairs of one map in a decoded document, 16 to 2147483647 |
| `WithDisallowUnknownFields()` | flag | off | `Decode` refuses a member that matches no field |
| `WithTextForms()` | flag | off | Times and UUIDs are written as text |
| `WithExactNumbers()` | flag | off | An `any` receives a `json.Number`, and `Encode` refuses a number it would round |
| `WithGoPeers()` | flag | off | Numbers keep their Go type in an `any`, and the JSON a type writes is sent as it is. [For programs that all have it on](#between-go-programs) |

`httpx.WithMaxResponseBytes` bounds the body a typed helper reads.

## Operations

A codec holds no connections or goroutines, and is safe for concurrent use. It
keeps what it learns about each Go type for the life of the codec, so build one
and share it. Failures return to the caller. For a document that is refused for
its size, raise the limit it names. For a body that is larger than expected,
check the [forms its types take](#forms-that-depend-on-the-rest-of-the-value).

## Security

Treat a body as untrusted: the limits bound depth and lengths, not bytes, so
bound the body too. [`WithGoPeers`](#between-go-programs) admits JSON that the
limits do not reach into. The codec logs nothing. Its errors can name fields and
types, and an error from a type's own method can carry its input.

## Dependencies

- `github.com/fxamacker/cbor/v2` v2.10.0: the CBOR encoder and decoder. It
  brings `github.com/x448/float16`.
- `github.com/google/uuid` and `github.com/stretchr/testify`: tests only.

## Build and test

```bash
make test-httpx-unit test-httpx-integration
go test -tags=unit -run '^$' -bench . ./httpx/codec/cbor
```

`TestEncodeMatchesJSON` and `TestDecodeMatchesJSON` compare the codec with
`encoding/json` case by case.

## Code map

- `cbor.go`: the codec and its options.
- `shape.go`: what a Go type needs from the library.
- `form.go`: the library configurations, and which one a value gets.
- `walk.go`: what interfaces hold, before encoding and after decoding.
- `guard.go`: items a type's `UnmarshalText` would not see.
- `numbers.go`: a `json.Number` on the wire, and the type of a number in an
  interface.
- `transcode.go`: conversion between JSON text and CBOR.
- `cursor.go`: reading CBOR item by item.

## License

[MIT](LICENSE)
