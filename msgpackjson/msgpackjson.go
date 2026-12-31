// Package msgpackjson encodes Go values as MessagePack by encoding/json's
// rules, and decodes them back by the same rules.
//
// A value has the same document in both formats: json tags, omitempty,
// omitzero, the string option, embedded fields and the MarshalJSON and
// MarshalText methods mean what they mean to encoding/json, a json:"-" field
// is never written, and members come in the same order. The value is written
// and read directly. JSON text is made only for a type with its own JSON
// methods, for a [json.RawMessage], and for the few types whose JSON form
// depends on the Go release.
//
// [Marshal] and [Unmarshal] match encoding/json value for value. [New]
// returns a codec with options for peers that both use this package: UUIDs,
// times and bytes in binary ([WithBinaryTypes]) and numbers that keep their
// Go type ([WithNumberTypes]).
//
//	data, err := msgpackjson.Marshal(order)
//	if err != nil {
//		return err
//	}
//	var received Order
//	err = msgpackjson.Unmarshal(data, &received)
package msgpackjson

// Marshal returns v's document in MessagePack. It refuses what
// [encoding/json.Marshal] refuses, and an integer in JSON text that neither a
// 64-bit integer nor a float64 holds exactly.
func Marshal(v any) ([]byte, error) {
	data, err := encode(v, options{})
	return data, err
}

// Unmarshal stores the document in data in the value v points to, as
// [encoding/json.Unmarshal] stores the same document. Data that is not one
// whole document leaves v unchanged. A value that doesn't fit its Go type is
// passed over and the rest is stored; the error is the first of those.
func Unmarshal(data []byte, v any) error {
	err := decode(data, v, options{})
	return err
}

// Codec encodes and decodes with the options [New] was given. The zero value
// has none, and a Codec is safe for concurrent use.
type Codec struct {
	options options
}

// options holds what a codec does differently from encoding/json.
type options struct {
	binaryTypes     bool
	numberTypes     bool
	disallowUnknown bool
}

// Option configures a codec made with [New].
type Option func(*options)

// WithBinaryTypes writes UUIDs as their 16 bytes, time.Time as MessagePack's
// timestamp extension and byte slices as binary data, instead of the text
// JSON has for them. The timestamp holds the instant without its zone.
//
// It changes only what is written. Every codec, [Unmarshal] included, reads
// both forms, because the type being filled says what the bytes are.
func WithBinaryTypes() Option {
	option := func(o *options) { o.binaryTypes = true }
	return option
}

// WithNumberTypes keeps a number's Go type where JSON has only numbers. A
// float is written as a MessagePack float even when it is whole, and an
// integer decoded into an any is an int64 or, above its range, a uint64, so
// none is rounded.
//
// Without it, as in JSON, a whole float is written as an integer and an any
// receives every number as a float64. With it an integer field no longer
// takes a value the sender held as a float.
func WithNumberTypes() Option {
	option := func(o *options) { o.numberTypes = true }
	return option
}

// WithDisallowUnknownFields makes Unmarshal refuse a map key that no field of
// the destination struct takes, with an error that matches [ErrUnknownField].
// Without it such a key is ignored, as encoding/json ignores it.
//
// The rest of the document is still stored. What a type with its own
// UnmarshalJSON does with a key it doesn't know is up to that method.
func WithDisallowUnknownFields() Option {
	option := func(o *options) { o.disallowUnknown = true }
	return option
}

// New returns a codec with opts.
func New(opts ...Option) *Codec {
	codec := new(Codec)
	for _, opt := range opts {
		opt(&codec.options)
	}
	return codec
}

// Marshal is [Marshal] with the codec's options.
func (c *Codec) Marshal(v any) ([]byte, error) {
	data, err := encode(v, c.options)
	return data, err
}

// Unmarshal is [Unmarshal] with the codec's options.
func (c *Codec) Unmarshal(data []byte, v any) error {
	err := decode(data, v, c.options)
	return err
}
