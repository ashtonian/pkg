package msgpackjson

import (
	"bytes"
	"encoding"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
)

// decoder reads one document into a Go value. Like encoding/json it goes on
// past a value that doesn't fit its target, and reports the first.
type decoder struct {
	data    []byte // checked
	pos     int
	options options
	root    reflect.Type
	err     error
	scratch []byte // JSON text under construction
}

var decoders = sync.Pool{ //nolint:gochecknoglobals // buffers kept between calls
	New: func() any {
		d := new(decoder)
		return d
	}}

// decode stores data's document in the value v points to.
func decode(data []byte, v any, opts options) error {
	d := decoders.Get().(*decoder)
	err := d.document(data, v, opts)
	d.release()
	return err
}

func (d *decoder) document(data []byte, v any, opts options) error {
	var c checker
	err := c.document(data)
	if err != nil {
		err = fmt.Errorf("msgpackjson: document at byte %d: %w", c.pos, err)
		return err
	}
	target := reflect.ValueOf(v)
	settable := target.Kind() == reflect.Pointer && !target.IsNil()
	if !settable {
		err = &json.InvalidUnmarshalError{Type: reflect.TypeOf(v)}
		return err
	}
	root := target.Elem()
	d.data, d.options, d.root = data, opts, root.Type()
	plan := decodePlanFor(d.root)
	plan.decode(d, root)
	return d.err
}

// release returns d to the pool unless it has grown past what is worth
// keeping.
func (d *decoder) release() {
	if cap(d.scratch) > maxPooledBytes {
		return
	}
	*d = decoder{scratch: d.scratch[:0]}
	decoders.Put(d)
}

func (d *decoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

// next reads a head. The check has read every one of them before, so it
// cannot fail.
func (d *decoder) next() head {
	h, pos, _ := readHead(d.data, d.pos)
	d.pos = pos
	return h
}

// nextIsNil consumes a nil if one is next.
func (d *decoder) nextIsNil() bool {
	if d.data[d.pos] != codeNil {
		return false
	}
	d.pos++
	return true
}

// mismatch skips the value that starts at start and reports that t cannot
// hold it, with encoding/json's own error.
func (d *decoder) mismatch(start int, h head, t reflect.Type) {
	d.mismatchValue(start, describe(h), t)
}

func (d *decoder) mismatchValue(start int, value string, t reflect.Type) {
	d.pos = skip(d.data, start)
	if d.err != nil {
		return
	}
	mismatch := &json.UnmarshalTypeError{Value: value, Type: t, Offset: int64(d.pos)}
	path := strings.TrimPrefix(pointerTo(d.data, start), "/")
	if path != "" {
		mismatch.Struct = d.root.Name()
		mismatch.Field = strings.ReplaceAll(path, "/", ".")
	}
	d.err = mismatch
}

// describe names a value's kind as encoding/json's errors do.
func describe(h head) string {
	switch h.kind {
	case wireBool:
		return "bool"
	case wireInt, wireUint, wireFloat32, wireFloat64:
		return "number"
	case wireArray:
		return "array"
	case wireMap:
		return "object"
	case wireNil:
		return "null"
	default:
		return "string"
	}
}

func describeNumber(h head) string {
	number := "number " + string(appendJSONScalar(nil, h))
	return number
}

// text reads the text of a string, binary or time value.
func (d *decoder) text(h head) ([]byte, bool) {
	if h.kind != wireString && h.kind != wireBinary && h.kind != wireExtension {
		return nil, false
	}
	text, end := readText(d.data, d.pos, h)
	d.pos = end
	return text, true
}

// any reads a value with no target type. A number is a float64, as in JSON,
// unless numbers keep their type.
func (d *decoder) any() any {
	h := d.next()
	switch h.kind {
	case wireNil:
		return nil
	case wireBool:
		b := h.n != 0
		return b
	case wireInt, wireUint:
		number := d.integer(h)
		return number
	case wireFloat32, wireFloat64:
		f := h.float()
		return f
	case wireArray:
		values := make([]any, h.n)
		for i := range values {
			values[i] = d.any()
		}
		return values
	case wireMap:
		members := make(map[string]any, h.n)
		d.object(members, h)
		return members
	default:
		text, _ := d.text(h)
		s := string(text)
		return s
	}
}

func (d *decoder) integer(h head) any {
	isLarge := h.kind == wireUint && h.n > math.MaxInt64
	switch {
	case d.options.numberTypes && isLarge:
		return h.n
	case d.options.numberTypes:
		i := int64(h.n)
		return i
	case isLarge:
		f := float64(h.n)
		return f
	default:
		f := float64(int64(h.n))
		return f
	}
}

func (d *decoder) object(members map[string]any, h head) {
	for range h.n {
		name := string(d.key())
		members[name] = d.any()
	}
}

// key reads a map key.
func (d *decoder) key() []byte {
	h := d.next()
	end := d.pos + int(h.n)
	key := d.data[d.pos:end]
	d.pos = end
	return key
}

// float returns a float's value, a float32's by its decimal text.
func (h head) float() float64 {
	if h.kind == wireFloat32 {
		f := widen(math.Float32frombits(uint32(h.n)))
		return f
	}
	f := math.Float64frombits(h.n)
	return f
}

// isNegativeZero reports the one float an integer target takes: both formats
// have a single negative zero, which JSON spells as the integer -0.
func (h head) isNegativeZero() bool {
	matched := (h.kind == wireFloat64 && h.n == 1<<63) || (h.kind == wireFloat32 && h.n == 1<<31)
	return matched
}

// The functions below are the decodeFuncs the type plans are made of. Each
// leaves pos after the value it was given, whether or not it could store it.

func decodeBool(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	switch h.kind {
	case wireNil:
	case wireBool:
		v.SetBool(h.n != 0)
	default:
		d.mismatch(start, h, v.Type())
	}
}

func decodeInt(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	switch {
	case h.kind == wireNil:
	case h.isNegativeZero():
		v.SetInt(0)
	case h.kind == wireInt || (h.kind == wireUint && h.n <= math.MaxInt64):
		i := int64(h.n)
		if v.OverflowInt(i) {
			d.mismatchValue(start, describeNumber(h), v.Type())
			return
		}
		v.SetInt(i)
	case h.kind == wireUint || h.kind == wireFloat32 || h.kind == wireFloat64:
		d.mismatchValue(start, describeNumber(h), v.Type())
	default:
		d.mismatch(start, h, v.Type())
	}
}

func decodeUint(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	switch {
	case h.kind == wireNil:
	case h.kind == wireUint || (h.kind == wireInt && int64(h.n) >= 0):
		if v.OverflowUint(h.n) {
			d.mismatchValue(start, describeNumber(h), v.Type())
			return
		}
		v.SetUint(h.n)
	case h.kind == wireInt || h.kind == wireFloat32 || h.kind == wireFloat64:
		d.mismatchValue(start, describeNumber(h), v.Type())
	default:
		d.mismatch(start, h, v.Type())
	}
}

func decodeFloat(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	single := v.Kind() == reflect.Float32
	var f float64
	switch h.kind {
	case wireNil:
		return
	case wireInt:
		f = float64(int64(h.n))
		if single {
			f = float64(float32(int64(h.n)))
		}
	case wireUint:
		f = float64(h.n)
		if single {
			f = float64(float32(h.n))
		}
	case wireFloat32:
		f = h.float()
		if single {
			f = float64(math.Float32frombits(uint32(h.n)))
		}
	case wireFloat64:
		f = h.float()
		if single {
			f = float64(float32(f))
		}
	default:
		d.mismatch(start, h, v.Type())
		return
	}
	if math.IsInf(f, 0) {
		d.mismatchValue(start, describeNumber(h), v.Type())
		return
	}
	v.SetFloat(f)
}

func decodeString(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	if h.kind == wireNil {
		return
	}
	text, ok := d.text(h)
	if !ok {
		d.mismatch(start, h, v.Type())
		return
	}
	v.SetString(string(text))
}

func decodeNumber(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	switch h.kind {
	case wireNil:
	case wireInt, wireUint, wireFloat32, wireFloat64:
		v.SetString(string(appendJSONScalar(nil, h)))
	default:
		text, ok := d.text(h)
		if !ok {
			d.mismatch(start, h, v.Type())
			return
		}
		literal := string(text)
		end, valid := scanNumber(literal, 0)
		if !valid || end != len(literal) {
			d.mismatchValue(start, "string "+strconv.Quote(literal), v.Type())
			return
		}
		v.SetString(literal)
	}
}

func decodeRawMessage(d *decoder, v reflect.Value) {
	v.SetBytes(d.jsonText())
}

// jsonText reads the next value as JSON text, in memory of its own: a method
// that keeps its argument must not see a later document in it.
func (d *decoder) jsonText() []byte {
	d.scratch, d.pos = appendJSONValue(d.scratch[:0], d.data, d.pos)
	document := bytes.Clone(d.scratch)
	return document
}

func decodeTime(d *decoder, v reflect.Value) {
	if d.data[d.pos] == codeNil {
		d.pos++
		return
	}
	start := d.pos
	h := d.next()
	target := v.Addr().Interface().(*time.Time)
	switch h.kind {
	case wireExtension:
		end := d.pos + 1 + int(h.n)
		t, err := readTimestamp(d.data[d.pos+1 : end])
		d.pos = end
		if err != nil {
			d.fail(err)
			return
		}
		*target = t
	case wireString:
		text, _ := d.text(h)
		err := target.UnmarshalText(text)
		if err != nil {
			d.fail(err)
		}
	default:
		d.mismatch(start, h, v.Type())
	}
}

func decodeJSONMethod(d *decoder, v reflect.Value) {
	document := d.jsonText()
	target := v.Addr().Interface().(json.Unmarshaler)
	err := target.UnmarshalJSON(document)
	if err != nil {
		d.fail(err)
	}
}

func decodeTextMethod(d *decoder, v reflect.Value) {
	start := d.pos
	h := d.next()
	if h.kind == wireNil {
		setNil(v)
		return
	}
	text, ok := d.text(h)
	if !ok {
		d.mismatch(start, h, v.Type())
		return
	}
	target := v.Addr().Interface().(encoding.TextUnmarshaler)
	err := target.UnmarshalText(text)
	if err != nil {
		d.fail(err)
	}
}

// decodeUUID reads 16 raw bytes as the UUID they are, and leaves any other
// value to the type's own method. The method sees the UUID's text, so a type
// that accepts only some UUIDs still refuses the rest.
func decodeUUID(method decodeFunc, fromText func(v reflect.Value, text []byte) error) decodeFunc {
	decodeID := func(d *decoder, v reflect.Value) {
		h, pos, _ := readHead(d.data, d.pos)
		if h.kind != wireBinary || h.n != uuidLength {
			method(d, v)
			return
		}
		d.pos = pos + uuidLength
		id := [uuidLength]byte(d.data[pos:d.pos])
		// No type that holds only a UUID can keep the text, so it needn't be
		// its own.
		d.scratch = appendUUID(d.scratch[:0], id)
		err := fromText(v, d.scratch)
		if err != nil {
			d.fail(err)
		}
	}
	return decodeID
}

func textFromUUID(v reflect.Value, text []byte) error {
	err := v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText(text)
	return err
}

func jsonFromUUID(v reflect.Value, text []byte) error {
	document := appendJSONString(nil, text)
	err := v.Addr().Interface().(json.Unmarshaler).UnmarshalJSON(document)
	return err
}

// decodeThroughJSON leaves the value to encoding/json, for the few types
// whose JSON form depends on the Go release the program runs.
func decodeThroughJSON(d *decoder, v reflect.Value) {
	start := d.pos
	document := d.jsonText()
	lenient := func() error {
		err := json.Unmarshal(document, v.Addr().Interface())
		return err
	}
	if !d.options.disallowUnknown {
		err := lenient()
		if err != nil {
			d.fail(err)
		}
		return
	}
	reader := json.NewDecoder(bytes.NewReader(document))
	reader.DisallowUnknownFields()
	err := reader.Decode(v.Addr().Interface())
	if err == nil {
		return
	}
	// encoding/json has no error to test for here. A document only the
	// strict reading refuses has an unknown field.
	lenientErr := lenient()
	if lenientErr == nil {
		err = &UnknownFieldError{Pointer: pointerTo(d.data, start)}
	}
	d.fail(err)
}

// setNil applies a null to a value: it empties the kinds that have a nil and
// leaves the rest alone.
func setNil(v reflect.Value) {
	kind := v.Kind()
	switch kind {
	case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice:
		v.SetZero()
	}
}

func decodeBytes(elements decodeFunc) decodeFunc {
	decodeContent := func(d *decoder, v reflect.Value) {
		start := d.pos
		h, pos, _ := readHead(d.data, start)
		switch h.kind {
		case wireNil:
			d.pos = pos
			v.SetZero()
		case wireBinary:
			d.pos = pos + int(h.n)
			content := make([]byte, h.n)
			copy(content, d.data[pos:d.pos])
			v.SetBytes(content)
		case wireString:
			d.pos = pos
			text, _ := d.text(h)
			content := make([]byte, base64.StdEncoding.DecodedLen(len(text)))
			n, err := base64.StdEncoding.Decode(content, text)
			if err != nil {
				d.mismatchValue(start, "string", v.Type())
				return
			}
			v.SetBytes(content[:n])
		default:
			elements(d, v)
		}
	}
	return decodeContent
}
