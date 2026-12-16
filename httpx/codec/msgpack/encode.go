package msgpack

import (
	"encoding"
	"encoding/base64"
	"encoding/json"
	"errors"
	"iter"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxPooledBytes is the largest buffer an encoder keeps between calls, so
	// one large document doesn't hold its memory for the life of the process.
	maxPooledBytes = 1 << 20

	// maxPointerDepth bounds the pointers followed on the way to one value.
	// A document can be maxJSONDepth deep with a pointer at each level; only
	// pointers that lead back to themselves go further.
	maxPointerDepth = 10 * maxJSONDepth
)

// errTooLarge reports a document in which a length might not fit the 32 bits
// MessagePack gives it.
var errTooLarge = errors.New("msgpack: document exceeds 4 GiB")

// membersLister is a type that lists the members of its own document. The
// codec writes them as a map, in the order listed.
type membersLister interface {
	JSONMembers() iter.Seq2[string, any]
}

// encoder writes one document.
type encoder struct {
	buf      []byte
	scratch  []byte   // text whose length goes ahead of it
	names    []string // the sorted keys of every map[string]any still open
	counts   []int    // the member counts of the JSON text being converted
	depth    int
	pointers int
	binary   bool
}

var encoders = sync.Pool{ //nolint:gochecknoglobals // buffers kept between calls
	New: func() any {
		e := new(encoder)
		return e
	}}

// encode returns v's document.
func encode(v any, binaryTypes bool) ([]byte, error) {
	e := encoders.Get().(*encoder)
	e.binary = binaryTypes
	err := e.value(v)
	if err == nil && uint64(len(e.buf)) > math.MaxUint32 {
		err = errTooLarge
	}
	var document []byte
	if err == nil {
		document = slices.Clone(e.buf)
	}
	e.release()
	return document, err
}

// release returns e to the pool unless it has grown past what is worth
// keeping.
func (e *encoder) release() {
	if cap(e.buf) > maxPooledBytes || cap(e.scratch) > maxPooledBytes || cap(e.names) > maxPooledBytes/16 || cap(e.counts) > maxPooledBytes/8 {
		return
	}
	clear(e.names) // an error leaves the open maps' keys behind
	*e = encoder{buf: e.buf[:0], scratch: e.scratch[:0], names: e.names[:0], counts: e.counts[:0]}
	encoders.Put(e)
}

// value writes a value held in an interface, the common types without
// reflection.
func (e *encoder) value(v any) error {
	switch v := v.(type) {
	case nil:
		e.buf = append(e.buf, codeNil)
	case bool:
		e.boolean(v)
	case string:
		e.buf = appendString(e.buf, v)
	case int:
		e.buf = appendInt(e.buf, int64(v))
	case int64:
		e.buf = appendInt(e.buf, v)
	case uint64:
		e.buf = appendUint(e.buf, v)
	case float64:
		err := e.float(v)
		return err
	case json.Number:
		err := e.number(string(v))
		return err
	case json.RawMessage:
		err := e.rawMessage(v)
		return err
	case time.Time:
		err := e.time(v)
		return err
	case []any:
		err := e.elements(v)
		return err
	case map[string]any:
		err := e.object(v)
		return err
	default:
		rv := reflect.ValueOf(v)
		plan := encodePlanFor(rv.Type())
		err := plan.encode(e, rv)
		return err
	}
	return nil
}

// enter counts a container in, and reports one nested past the bound.
func (e *encoder) enter() error {
	if e.depth == maxJSONDepth {
		return errNesting
	}
	e.depth++
	return nil
}

func (e *encoder) boolean(b bool) {
	code := byte(codeFalse)
	if b {
		code = codeTrue
	}
	e.buf = append(e.buf, code)
}

func (e *encoder) float(f float64) error {
	err := finiteError(f)
	if err != nil {
		return err
	}
	e.buf = appendFloat(e.buf, f)
	return nil
}

func finiteError(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		err := &json.UnsupportedValueError{Value: reflect.ValueOf(f), Str: strconv.FormatFloat(f, 'g', -1, 64)}
		return err
	}
	return nil
}

func (e *encoder) number(literal string) error {
	literal, err := numberText(literal)
	if err != nil {
		return err
	}
	e.buf, err = appendNumber(e.buf, literal)
	return err
}

// numberText returns the JSON number a json.Number holds, 0 for an empty one.
func numberText(literal string) (string, error) {
	if literal == "" {
		return "0", nil
	}
	end, ok := scanNumber(literal, 0)
	if !ok || end != len(literal) {
		err := &json.UnsupportedValueError{Value: reflect.ValueOf(literal), Str: "invalid number literal " + strconv.Quote(literal)}
		return "", err
	}
	return literal, nil
}

func (e *encoder) rawMessage(raw json.RawMessage) error {
	if raw == nil {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.appendJSONText(raw)
	if err != nil {
		err = &json.MarshalerError{Type: reflect.TypeFor[json.RawMessage](), Err: err}
		return err
	}
	return nil
}

func (e *encoder) time(t time.Time) error {
	if e.binary {
		// The extension holds an instant, and its JSON form is in UTC.
		utc := t.UTC()
		year := utc.Year()
		if year >= 0 && year <= 9999 {
			e.buf = appendTimestamp(e.buf, utc)
			return nil
		}
	}
	text, err := t.AppendText(e.scratch[:0])
	if err != nil {
		err = &json.MarshalerError{Type: reflect.TypeFor[time.Time](), Err: err}
		return err
	}
	e.scratch = text
	e.buf = appendText(e.buf, text)
	return nil
}

func (e *encoder) bytes(b []byte) {
	switch {
	case b == nil:
		e.buf = append(e.buf, codeNil)
	case e.binary:
		e.buf = appendBinary(e.buf, b)
	default:
		e.buf = appendStringHead(e.buf, base64.StdEncoding.EncodedLen(len(b)))
		e.buf = base64.StdEncoding.AppendEncode(e.buf, b)
	}
}

func (e *encoder) elements(values []any) error {
	if values == nil {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.enter()
	if err != nil {
		return err
	}
	e.buf = appendArrayHead(e.buf, len(values))
	for _, value := range values {
		err = e.value(value)
		if err != nil {
			return err
		}
	}
	e.depth--
	return nil
}

func (e *encoder) object(members map[string]any) error {
	if members == nil {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.enter()
	if err != nil {
		return err
	}
	outer := len(e.names)
	for name := range members {
		e.names = append(e.names, name)
	}
	names := e.names[outer:]
	slices.Sort(names)
	e.buf = appendMapHead(e.buf, len(names))
	for _, name := range names {
		e.buf = appendString(e.buf, name)
		err = e.value(members[name])
		if err != nil {
			return err
		}
	}
	clear(e.names[outer:])
	e.names = e.names[:outer]
	e.depth--
	return nil
}

// openMap writes a map's head for the most members it can have, and returns
// where the map starts for closeMap.
func (e *encoder) openMap(most int) int {
	start := len(e.buf)
	e.buf = appendMapHead(e.buf, most)
	return start
}

// closeMap corrects the head openMap wrote at start once the members, count
// of them, follow it.
func (e *encoder) closeMap(start, most, count int) {
	if count == most {
		return
	}
	var reservedHead, head [5]byte
	reserved := len(appendMapHead(reservedHead[:0], most))
	exact := appendMapHead(head[:0], count)
	if len(exact) != reserved {
		members := e.buf[start+reserved:]
		e.buf = append(e.buf[:start+len(exact)], members...)
	}
	copy(e.buf[start:], exact)
}

// The functions below are the encodeFuncs the type plans are made of.

func encodeBool(e *encoder, v reflect.Value) error {
	e.boolean(v.Bool())
	return nil
}

func encodeInt(e *encoder, v reflect.Value) error {
	e.buf = appendInt(e.buf, v.Int())
	return nil
}

func encodeUint(e *encoder, v reflect.Value) error {
	e.buf = appendUint(e.buf, v.Uint())
	return nil
}

func encodeFloat64(e *encoder, v reflect.Value) error {
	err := e.float(v.Float())
	return err
}

func encodeFloat32(e *encoder, v reflect.Value) error {
	f := v.Float()
	err := finiteError(f)
	if err != nil {
		return err
	}
	e.buf = appendFloat(e.buf, widen(float32(f)))
	return nil
}

func encodeString(e *encoder, v reflect.Value) error {
	e.buf = appendString(e.buf, v.String())
	return nil
}

func encodeNumber(e *encoder, v reflect.Value) error {
	err := e.number(v.String())
	return err
}

func encodeRawMessage(e *encoder, v reflect.Value) error {
	err := e.rawMessage(v.Bytes())
	return err
}

func encodeTime(e *encoder, v reflect.Value) error {
	t, _ := reflect.TypeAssert[time.Time](v)
	err := e.time(t)
	return err
}

func encodeBytes(e *encoder, v reflect.Value) error {
	e.bytes(v.Bytes())
	return nil
}

// The quoted functions write what a field's string option asks for: the
// scalar's JSON text as a string.

func encodeQuotedBool(e *encoder, v reflect.Value) error {
	e.buf = appendString(e.buf, strconv.FormatBool(v.Bool()))
	return nil
}

func encodeQuotedInt(e *encoder, v reflect.Value) error {
	e.buf = appendString(e.buf, strconv.FormatInt(v.Int(), 10))
	return nil
}

func encodeQuotedUint(e *encoder, v reflect.Value) error {
	e.buf = appendString(e.buf, strconv.FormatUint(v.Uint(), 10))
	return nil
}

func encodeQuotedFloat(e *encoder, v reflect.Value) error {
	f := v.Float()
	err := finiteError(f)
	if err != nil {
		return err
	}
	e.scratch = appendJSONFloat(e.scratch[:0], f, v.Type().Bits())
	e.buf = appendText(e.buf, e.scratch)
	return nil
}

func encodeQuotedString(e *encoder, v reflect.Value) error {
	e.scratch = appendJSONString(e.scratch[:0], []byte(v.String()))
	e.buf = appendText(e.buf, e.scratch)
	return nil
}

func encodeQuotedNumber(e *encoder, v reflect.Value) error {
	literal, err := numberText(v.String())
	if err != nil {
		return err
	}
	e.buf = appendString(e.buf, literal)
	return nil
}

// methodsOf returns v as interface I, through its address where it has one:
// that finds pointer-receiver methods and doesn't copy the value.
func methodsOf[I any](v reflect.Value) (I, bool) {
	if v.CanAddr() {
		v = v.Addr()
	}
	methods, ok := reflect.TypeAssert[I](v)
	return methods, ok
}

func encodeJSONMethod(e *encoder, v reflect.Value) error {
	marshaler, ok := methodsOf[json.Marshaler](v)
	if !ok {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	document, err := marshaler.MarshalJSON()
	if err == nil {
		err = e.appendJSONText(document)
	}
	if err != nil {
		err = &json.MarshalerError{Type: v.Type(), Err: err}
		return err
	}
	return nil
}

func encodeTextMethod(e *encoder, v reflect.Value) error {
	marshaler, ok := methodsOf[encoding.TextMarshaler](v)
	if !ok {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	text, err := marshaler.MarshalText()
	if err != nil {
		err = &json.MarshalerError{Type: v.Type(), Err: err}
		return err
	}
	e.buf = appendText(e.buf, text)
	return nil
}

func encodeAppendText(e *encoder, v reflect.Value) error {
	appender, ok := methodsOf[encoding.TextAppender](v)
	if !ok {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	text, err := appender.AppendText(e.scratch[:0])
	if err != nil {
		err = &json.MarshalerError{Type: v.Type(), Err: err}
		return err
	}
	e.scratch = text
	e.buf = appendText(e.buf, text)
	return nil
}

// encodeThroughJSON leaves the value to encoding/json, for the few types
// whose JSON form depends on the Go release the program runs.
func encodeThroughJSON(e *encoder, v reflect.Value) error {
	if v.CanAddr() {
		v = v.Addr()
	}
	document, err := json.Marshal(v.Interface())
	if err != nil {
		return err
	}
	err = e.appendJSONText(document)
	return err
}

// members writes a membersLister's members.
func (e *encoder) members(listed iter.Seq2[string, any]) error {
	err := e.enter()
	if err != nil {
		return err
	}
	count := 0
	start := e.openMap(fixContainerMax)
	for name, member := range listed {
		e.buf = appendString(e.buf, name)
		err = e.value(member)
		if err != nil {
			return err
		}
		count++
	}
	e.closeMap(start, fixContainerMax, count)
	e.depth--
	return nil
}

// mapMember is one entry of a map with its key as the document has it.
type mapMember struct {
	name  string
	value reflect.Value
}

func (e *encoder) sortedMap(v reflect.Value, keyText func(reflect.Value) (string, error), elem *encodePlan) error {
	err := e.enter()
	if err != nil {
		return err
	}
	members := make([]mapMember, 0, v.Len())
	key := reflect.New(v.Type().Key()).Elem()
	for entries := v.MapRange(); entries.Next(); {
		key.SetIterKey(entries)
		name, err := keyText(key)
		if err != nil {
			return err
		}
		members = append(members, mapMember{name: name, value: entries.Value()})
	}
	slices.SortFunc(members, func(a, b mapMember) int {
		order := strings.Compare(a.name, b.name)
		return order
	})
	e.buf = appendMapHead(e.buf, len(members))
	for _, member := range members {
		e.buf = appendString(e.buf, member.name)
		err = elem.encode(e, member.value)
		if err != nil {
			return err
		}
	}
	e.depth--
	return nil
}

func stringKey(key reflect.Value) (string, error) {
	name := key.String()
	return name, nil
}

func intKey(key reflect.Value) (string, error) {
	name := strconv.FormatInt(key.Int(), 10)
	return name, nil
}

func uintKey(key reflect.Value) (string, error) {
	name := strconv.FormatUint(key.Uint(), 10)
	return name, nil
}

func textKey(key reflect.Value) (string, error) {
	isNilPointer := key.Kind() == reflect.Pointer && key.IsNil()
	if isNilPointer {
		return "", nil
	}
	marshaler, ok := reflect.TypeAssert[encoding.TextMarshaler](key)
	if !ok {
		return "", nil
	}
	text, err := marshaler.MarshalText()
	if err != nil {
		err = &json.MarshalerError{Type: key.Type(), Err: err}
		return "", err
	}
	name := string(text)
	return name, nil
}
