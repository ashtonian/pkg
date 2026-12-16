package msgpack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/codec/msgpack/internal/limit"
	wire "github.com/vmihailenco/msgpack/v5"
	"github.com/vmihailenco/msgpack/v5/msgpcode"
)

// Match encoding/json's nesting bound without letting the native decoder
// recurse or allocate containers from untrusted length headers.
const maxJSONDepth = limit.MaxDepth

type jsonCodec struct{}

// Preserve object order and duplicate members: encoding/json's typed decoder
// observes both, including case-insensitive field matches and earlier errors.
type jsonObject []jsonMember

type jsonMember struct {
	name  string
	value any
}

func (jsonCodec) ContentType() string { return httpx.ContentTypeMsgpack }

func (jsonCodec) Encode(v any) ([]byte, error) {
	doc, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(doc))
	decoder.UseNumber()
	value, err := readJSONValue(decoder, 0)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = encodeJSONValue(wire.NewEncoder(&out), value)
	if err != nil {
		return nil, err
	}
	outBytes := out.Bytes()
	return outBytes, nil
}

// json.Marshal supplies valid values, including string object names.
func readJSONValue(dec *json.Decoder, depth int) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		if depth >= maxJSONDepth {
			err = fmt.Errorf("nesting exceeds %d", maxJSONDepth)
			return nil, err
		}
		members := jsonObject{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			value, err := readJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			members = append(members, jsonMember{name: key.(string), value: value})
		}
		_, err := dec.Token()
		return members, err
	case json.Delim('['):
		if depth >= maxJSONDepth {
			nestingExceedsErr := fmt.Errorf("nesting exceeds %d", maxJSONDepth)
			return nil, nestingExceedsErr
		}
		values := []any{}
		for dec.More() {
			value, err := readJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			values = append(values, value)
		}
		_, err := dec.Token()
		return values, err
	default:
		return token, nil
	}
}

func encodeJSONValue(enc *wire.Encoder, value any) error {
	switch v := value.(type) {
	case json.Number:
		// Preserve the complete signed/unsigned integer range rather than
		// routing integers through float64, which loses bits above 2^53.
		if !strings.ContainsAny(string(v), ".eE") && v != "-0" {
			i, err := v.Int64()
			if err == nil {
				err = enc.EncodeInt(i)
				return err
			}
			u, err := strconv.ParseUint(string(v), 10, 64)
			if err == nil {
				err = enc.EncodeUint(u)
				return err
			}
			// encoding/json writes a float64 from 2^64 up to 1e21 in integer
			// syntax. Only that float's own spelling is sent as the float: it
			// decodes to the same float64 over both codecs and no integer
			// target accepts it over either. Any other integer this large
			// would round, so it is refused.
			f, err := v.Float64()
			matched := err == nil && strconv.FormatFloat(f, 'f', -1, 64) == string(v)
			if matched {
				err = enc.EncodeFloat64(f)
				return err
			}
			err = fmt.Errorf("msgpack JSON integer is outside the 64-bit range and is not a float64 as encoding/json writes one")
			return err
		}
		// A fraction or exponent makes the number a float: MessagePack's
		// float carries that, as JSON's syntax does for a typed decoder,
		// so an integer target refuses it over both codecs.
		f, err := v.Float64()
		if err != nil {
			err = fmt.Errorf("msgpack JSON number: %w", err)
			return err
		}
		if !exactFloat(string(v), f) {
			err = fmt.Errorf("msgpack JSON number: an integer written with a fraction or exponent has no exact float64 form; write it as an integer")
			return err
		}
		err = enc.EncodeFloat64(f)
		return err
	case []any:
		err := enc.EncodeArrayLen(len(v))
		if err != nil {
			return err
		}
		for _, item := range v {
			err = encodeJSONValue(enc, item)
			if err != nil {
				return err
			}
		}
		return nil
	case jsonObject:
		err := enc.EncodeMapLen(len(v))
		if err != nil {
			return err
		}
		for _, member := range v {
			err = enc.EncodeString(member.name)
			if err != nil {
				return err
			}
			err = encodeJSONValue(enc, member.value)
			if err != nil {
				return err
			}
		}
		return nil
	default:
		err := enc.Encode(v)
		return err
	}
}

// exactFloat reports whether f, the float64 nearest a JSON number literal
// written with a fraction or exponent, carries the value the literal names
// whenever that value is an integer in the 64-bit range, the values an
// integer-valued receiver could hold exactly. Fractions and integers
// outside that range round to float64 over both codecs, so they pass.
func exactFloat(literal string, f float64) bool {
	integer, ok := integerLiteral(literal)
	if !ok {
		return true
	}
	i, err := strconv.ParseInt(integer, 10, 64)
	if err == nil {
		matched := f >= math.MinInt64 && f < math.MaxInt64 && int64(f) == i
		return matched
	}
	u, err := strconv.ParseUint(integer, 10, 64)
	if err == nil {
		matched := f >= 0 && f < math.MaxUint64 && uint64(f) == u
		return matched
	}
	return true
}

// integerLiteral returns, in decimal, the integer a JSON number literal
// denotes when it denotes a non-zero integer of at most 20 digits, the most
// a 64-bit integer has. It works on the literal's digits, so an exponent of
// any size costs nothing.
func integerLiteral(literal string) (string, bool) {
	sign, s := "", literal
	rest, ok := strings.CutPrefix(s, "-")
	if ok {
		sign, s = "-", rest
	}
	exponent := 0
	i := strings.IndexAny(s, "eE")
	if i >= 0 {
		e, err := strconv.Atoi(s[i+1:])
		if err != nil || e > 1<<20 || e < -(1<<20) {
			return "", false // no 20-digit integer has an exponent this large
		}
		exponent, s = e, s[:i]
	}
	whole, fraction, _ := strings.Cut(s, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return "", false // zero, which float64 holds exactly
	}
	// The value is significant × 10^shift.
	shift := exponent - len(fraction) + len(digits) - len(significant)
	if shift < 0 || len(significant)+shift > 20 {
		return "", false
	}
	text := sign + significant + strings.Repeat("0", shift)
	return text, true
}

func (jsonCodec) Decode(data []byte, v any) error {
	r := bytes.NewReader(data)
	value, err := decodeJSONValue(wire.NewDecoder(r), r, 0)
	if err != nil {
		err = fmt.Errorf("msgpack JSON document: %w", err)
		return err
	}
	rLen := r.Len()
	if rLen != 0 {
		err = fmt.Errorf("msgpack JSON document: trailing data")
		return err
	}
	var doc bytes.Buffer
	err = writeJSONValue(&doc, value)
	if err != nil {
		err = fmt.Errorf("msgpack JSON document: %w", err)
		return err
	}
	err = json.Unmarshal(doc.Bytes(), v)
	return err
}

// Buffer writes cannot fail; only JSON encoding can.
func writeJSONValue(out *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case jsonObject:
		out.WriteByte('{')
		for i, member := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			key, err := json.Marshal(member.name)
			if err != nil {
				return err
			}
			out.Write(key)
			out.WriteByte(':')
			err = writeJSONValue(out, member.value)
			if err != nil {
				return err
			}
		}
		out.WriteByte('}')
	case []any:
		out.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			err := writeJSONValue(out, item)
			if err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case float32, float64:
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		out.Write(data)
		// A MessagePack float stays a float in JSON syntax, so an integer
		// target refuses 1000.0 over this codec as it does over JSON. -0
		// is how encoding/json writes a negative-zero float64, which this
		// codec encodes as a float.
		if !bytes.ContainsAny(data, ".eE") && string(data) != "-0" {
			out.WriteString(".0")
		}
	default:
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		out.Write(data)
	}
	return nil
}

func decodeJSONValue(dec *wire.Decoder, r *bytes.Reader, depth int) (any, error) {
	c, err := dec.PeekCode()
	if err != nil {
		return nil, err
	}
	switch {
	case msgpcode.IsFixedArray(c) || c == msgpcode.Array16 || c == msgpcode.Array32:
		if depth >= maxJSONDepth {
			err = fmt.Errorf("nesting exceeds %d", maxJSONDepth)
			return nil, err
		}
		n, err := dec.DecodeArrayLen()
		if err != nil {
			return nil, err
		}
		matched := n < 0 || n > r.Len()
		if matched {
			return nil, io.ErrUnexpectedEOF
		}
		values := make([]any, n)
		for i := range values {
			values[i], err = decodeJSONValue(dec, r, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return values, nil
	case msgpcode.IsFixedMap(c) || c == msgpcode.Map16 || c == msgpcode.Map32:
		if depth >= maxJSONDepth {
			nestingExceedsErr := fmt.Errorf("nesting exceeds %d", maxJSONDepth)
			return nil, nestingExceedsErr
		}
		n, err := dec.DecodeMapLen()
		if err != nil {
			return nil, err
		}
		matched := n < 0 || n > r.Len()/2
		if matched {
			return nil, io.ErrUnexpectedEOF
		}
		values := make(jsonObject, n)
		for i := range values {
			keyCode, err := dec.PeekCode()
			if err != nil {
				return nil, err
			}
			if !msgpcode.IsString(keyCode) {
				err = fmt.Errorf("map key is not a JSON string")
				return nil, err
			}
			key, err := decodeJSONString(dec)
			if err != nil {
				return nil, err
			}
			values[i].name = key
			values[i].value, err = decodeJSONValue(dec, r, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return values, nil
	case msgpcode.IsString(c):
		jsonValue, decodeJSONStringErr := decodeJSONString(dec)
		return jsonValue, decodeJSONStringErr
	case msgpcode.IsExt(c):
		// Timestamps have a standard JSON form. Decode them explicitly so
		// arbitrary process-global native extension callbacks never run.
		value, err := dec.DecodeTime()
		if err != nil {
			return nil, err
		}
		jsonValue := value.UTC()
		return jsonValue, nil
	default:
		// Scalars only: no recursive native map/array decoding or extension
		// callbacks. JSON marshaling rejects nonfinite numbers.
		jsonValue, decodeInterfaceErr := dec.DecodeInterface()
		return jsonValue, decodeInterfaceErr
	}
}

func decodeJSONString(dec *wire.Decoder) (string, error) {
	value, err := dec.DecodeString()
	if err != nil {
		return "", err
	}
	if !utf8.ValidString(value) {
		err = fmt.Errorf("invalid UTF-8 string")
		return "", err
	}
	return value, nil
}
