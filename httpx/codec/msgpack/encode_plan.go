package msgpack

import (
	"bytes"
	"encoding"
	"encoding/json"
	"reflect"
	"sync"
	"time"
)

type encodeFunc func(e *encoder, v reflect.Value) error

// encodePlan is how one type is written. Plans refer to each other by
// pointer, so a recursive type's plan can be complete before it is used.
type encodePlan struct {
	encode encodeFunc
}

// planKey identifies a plan: a field's string option changes how its scalar
// is written and read.
type planKey struct {
	typ    reflect.Type
	quoted bool
}

// encodePlans caches the finished plans. A program has a fixed set of types,
// which bounds it.
var encodePlans sync.Map //nolint:gochecknoglobals // planKey to *encodePlan: immutable per-type data

func encodePlanFor(t reflect.Type) *encodePlan {
	key := planKey{typ: t}
	cached, ok := encodePlans.Load(key)
	if ok {
		plan := cached.(*encodePlan)
		return plan
	}
	// Two goroutines may build the same plan; either copy is right.
	builder := encodeBuilder{plans: make(map[planKey]*encodePlan)}
	plan := builder.plan(t, false)
	for built, finished := range builder.plans {
		encodePlans.LoadOrStore(built, finished)
	}
	return plan
}

// encodeBuilder builds a type's plan and those it needs, publishing none of
// them until all are complete.
type encodeBuilder struct {
	plans map[planKey]*encodePlan
}

func (b *encodeBuilder) plan(t reflect.Type, quoted bool) *encodePlan {
	key := planKey{typ: t, quoted: quoted}
	cached, ok := encodePlans.Load(key)
	if ok {
		plan := cached.(*encodePlan)
		return plan
	}
	building, ok := b.plans[key]
	if ok {
		return building
	}
	plan := new(encodePlan)
	b.plans[key] = plan
	plan.encode = b.encoder(t, quoted)
	return plan
}

func (b *encodeBuilder) encoder(t reflect.Type, quoted bool) encodeFunc {
	switch t {
	case reflect.TypeFor[time.Time]():
		return encodeTime
	case reflect.TypeFor[json.RawMessage]():
		return encodeRawMessage
	case reflect.TypeFor[json.Number]():
		if quoted {
			return encodeQuotedNumber
		}
		return encodeNumber
	}
	kind := t.Kind()
	switch kind {
	case reflect.Pointer:
		elem := b.plan(t.Elem(), quoted && t.Elem().Kind() != reflect.Pointer)
		encode := encodePointer(elem)
		return encode
	case reflect.Interface:
		encode := encodeInterface(t)
		return encode
	}
	encode := b.jsonMethods(t, quoted)
	listsMembers := addressedHas[membersLister](t)
	if listsMembers {
		encode = encodeMembers(encode)
	}
	return encode
}

// jsonMethods, textMethods and kind choose the encoder in encoding/json's
// order of preference. A method on the pointer receiver counts only for a
// value that can be addressed; otherwise the next choice applies.
func (b *encodeBuilder) jsonMethods(t reflect.Type, quoted bool) encodeFunc {
	switch {
	case addressedHas[json.Marshaler](t):
		encode := encodeFunc(encodeJSONMethod)
		id, ok := uuidField(t)
		if ok {
			encode = encodeJSONUUID(id)
		}
		if !has[json.Marshaler](t) {
			encode = ifAddressable(encode, b.textMethods(t, quoted))
		}
		return encode
	case hasMarshalJSONTo(t):
		return encodeThroughJSON
	}
	encode := b.textMethods(t, quoted)
	return encode
}

func (b *encodeBuilder) textMethods(t reflect.Type, quoted bool) encodeFunc {
	switch {
	case addressedHas[encoding.TextMarshaler](t):
		encode := encodeFunc(encodeTextMethod)
		switch {
		case isUUID(t):
			encode = encodeUUID(t)
		case addressedHas[encoding.TextAppender](t):
			encode = encodeAppendText
		}
		if !has[encoding.TextMarshaler](t) {
			encode = ifAddressable(encode, b.kind(t, quoted))
		}
		return encode
	case addressedHas[encoding.TextAppender](t):
		return encodeThroughJSON
	}
	encode := b.kind(t, quoted)
	return encode
}

func ifAddressable(method, other encodeFunc) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		chosen := other
		if v.CanAddr() {
			chosen = method
		}
		err := chosen(e, v)
		return err
	}
	return encode
}

func (b *encodeBuilder) kind(t reflect.Type, quoted bool) encodeFunc {
	kind := t.Kind()
	plain, asText := scalarEncoders(kind)
	if quoted && asText != nil {
		return asText
	}
	if plain != nil {
		return plain
	}
	var encode encodeFunc
	switch kind {
	case reflect.Struct:
		encode = b.structure(t)
	case reflect.Map:
		encode = b.mapping(t)
	case reflect.Slice:
		elem := t.Elem()
		if isByte(elem) && !hasMarshalMethods(elem) {
			return encodeBytes
		}
		encode = encodeSlice(b.plan(elem, false))
	case reflect.Array:
		encode = encodeArray(b.plan(t.Elem(), false))
	default:
		encode = encodeUnsupported(t)
	}
	return encode
}

// scalarEncoders returns a scalar kind's encoder and the one its string
// option selects, or nil for any other kind.
func scalarEncoders(k reflect.Kind) (plain, quoted encodeFunc) {
	switch k {
	case reflect.Bool:
		return encodeBool, encodeQuotedBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return encodeInt, encodeQuotedInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return encodeUint, encodeQuotedUint
	case reflect.Float32:
		return encodeFloat32, encodeQuotedFloat
	case reflect.Float64:
		return encodeFloat64, encodeQuotedFloat
	case reflect.String:
		return encodeString, encodeQuotedString
	}
	return nil, nil
}

func hasMarshalMethods(t reflect.Type) bool {
	found := addressedHas[json.Marshaler](t) || addressedHas[encoding.TextMarshaler](t) ||
		addressedHas[encoding.TextAppender](t) || hasMarshalJSONTo(t)
	return found
}

func encodeUnsupported(t reflect.Type) encodeFunc {
	encode := func(*encoder, reflect.Value) error {
		err := &json.UnsupportedTypeError{Type: t}
		return err
	}
	return encode
}

func encodePointer(elem *encodePlan) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		if v.IsNil() {
			e.buf = append(e.buf, codeNil)
			return nil
		}
		if e.pointers == maxPointerDepth {
			err := &json.UnsupportedValueError{Value: v, Str: "encountered a cycle"}
			return err
		}
		e.pointers++
		err := elem.encode(e, v.Elem())
		e.pointers--
		return err
	}
	return encode
}

func encodeInterface(t reflect.Type) encodeFunc {
	// encoding/json calls a method the interface itself names even on a nil
	// pointer, which it writes as null everywhere else.
	var onNilPointer encodeFunc
	switch {
	case has[json.Marshaler](t):
		onNilPointer = encodeJSONMethod
	case has[encoding.TextMarshaler](t):
		onNilPointer = encodeTextMethod
	}
	encode := func(e *encoder, v reflect.Value) error {
		if v.IsNil() {
			e.buf = append(e.buf, codeNil)
			return nil
		}
		held := v.Elem()
		holdsNil := held.Kind() == reflect.Pointer && held.IsNil()
		if holdsNil && onNilPointer != nil {
			err := onNilPointer(e, held)
			return err
		}
		err := e.value(v.Interface())
		return err
	}
	return encode
}

// encodeMembers prefers a type's JSONMembers method. A nil sequence says the
// value has no members to list, so other encodes it.
func encodeMembers(other encodeFunc) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		lister, ok := methodsOf[membersLister](addressable(v))
		if ok {
			listed := lister.JSONMembers()
			if listed != nil {
				err := e.members(listed)
				return err
			}
		}
		err := other(e, v)
		return err
	}
	return encode
}

func encodeSlice(elem *encodePlan) encodeFunc {
	encodeElements := encodeArray(elem)
	encode := func(e *encoder, v reflect.Value) error {
		if v.IsNil() {
			e.buf = append(e.buf, codeNil)
			return nil
		}
		err := encodeElements(e, v)
		return err
	}
	return encode
}

func encodeArray(elem *encodePlan) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		err := e.enter()
		if err != nil {
			return err
		}
		count := v.Len()
		e.buf = appendArrayHead(e.buf, count)
		for i := range count {
			err = elem.encode(e, v.Index(i))
			if err != nil {
				return err
			}
		}
		e.depth--
		return nil
	}
	return encode
}

func (b *encodeBuilder) mapping(t reflect.Type) encodeFunc {
	var keyText func(reflect.Value) (string, error)
	key := t.Key()
	zero := reflect.Zero(key)
	switch {
	case key.Kind() == reflect.String:
		keyText = stringKey
	case has[encoding.TextMarshaler](key):
		keyText = textKey
	case zero.CanInt():
		keyText = intKey
	case zero.CanUint():
		keyText = uintKey
	default:
		encode := encodeOtherMap(t)
		return encode
	}
	elem := b.plan(t.Elem(), false)
	encode := func(e *encoder, v reflect.Value) error {
		if v.IsNil() {
			e.buf = append(e.buf, codeNil)
			return nil
		}
		err := e.sortedMap(v, keyText, elem)
		return err
	}
	return encode
}

// encodeOtherMap is for keys encoding/json documents no text for. Some
// releases take a few of them all the same, so it decides.
func encodeOtherMap(t reflect.Type) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		if v.IsNil() {
			e.buf = append(e.buf, codeNil)
			return nil
		}
		err := encodeThroughJSON(e, v)
		return err
	}
	return encode
}

// fieldEncoder writes one member of a struct.
type fieldEncoder struct {
	name  []byte // as an encoded string
	index []int
	omit  func(reflect.Value) bool // nil when the field is always written
	plan  *encodePlan
}

func (b *encodeBuilder) structure(t reflect.Type) encodeFunc {
	selected, ok := structFields(t)
	if !ok {
		return encodeThroughJSON
	}
	fields := make([]fieldEncoder, len(selected))
	for i := range selected {
		field := &selected[i]
		fields[i] = fieldEncoder{
			name:  appendString(nil, field.name),
			index: field.index,
			omit:  field.omits(),
			plan:  b.plan(field.typ, field.quoted),
		}
	}
	encode := func(e *encoder, v reflect.Value) error {
		err := e.structure(v, fields)
		return err
	}
	return encode
}

func (e *encoder) structure(v reflect.Value, fields []fieldEncoder) error {
	err := e.enter()
	if err != nil {
		return err
	}
	start := e.openMap(len(fields))
	count := 0
	for i := range fields {
		field := &fields[i]
		value, ok := fieldAt(v, field.index)
		if !ok {
			continue
		}
		if field.omit != nil && field.omit(value) {
			continue
		}
		e.buf = append(e.buf, field.name...)
		err = field.plan.encode(e, value)
		if err != nil {
			return err
		}
		count++
	}
	e.closeMap(start, len(fields), count)
	e.depth--
	return nil
}

// isUUID reports whether t has a UUID's shape: 16 bytes that write
// themselves as text.
func isUUID(t reflect.Type) bool {
	matched := isUUIDArray(t) && addressedHas[encoding.TextMarshaler](t)
	return matched
}

// encodeUUID writes t's values as their text or, with binary types, as their
// 16 bytes. Only a value whose text is the standard one for its bytes is
// written as bytes, so a 16-byte type that isn't a UUID keeps its own text.
func encodeUUID(t reflect.Type) encodeFunc {
	standard := writesStandardUUIDs(t)
	encode := func(e *encoder, v reflect.Value) error {
		id := uuidBytes(v)
		if standard {
			e.uuid(id)
			return nil
		}
		marshaler, _ := methodsOf[encoding.TextMarshaler](v)
		text, err := marshaler.MarshalText()
		if err != nil {
			err = &json.MarshalerError{Type: t, Err: err}
			return err
		}
		e.scratch = appendUUID(e.scratch[:0], id)
		if e.binary && string(text) == string(e.scratch) {
			e.uuid(id)
			return nil
		}
		e.buf = appendText(e.buf, text)
		return nil
	}
	return encode
}

// encodeJSONUUID is encodeJSONMethod for a type that holds one UUID, at index
// id. With binary types the UUID's own text is written as its 16 bytes, so
// that a nullable ID has the form every other ID has.
func encodeJSONUUID(id []int) encodeFunc {
	encode := func(e *encoder, v reflect.Value) error {
		if !e.binary {
			err := encodeJSONMethod(e, v)
			return err
		}
		marshaler, _ := methodsOf[json.Marshaler](v)
		document, err := marshaler.MarshalJSON()
		if err == nil {
			held := uuidBytes(v.FieldByIndex(id))
			text := appendUUID([]byte{'"'}, held)
			text = append(text, '"')
			if string(document) == string(text) {
				e.uuid(held)
				return nil
			}
			err = e.appendJSONText(document)
		}
		if err != nil {
			err = &json.MarshalerError{Type: v.Type(), Err: err}
			return err
		}
		return nil
	}
	return encode
}

// writesStandardUUIDs reports whether MarshalText is the standard form for
// every value of t, which saves calling it for each one. The two samples are
// the zero value, which some types write as empty text, and bytes that carry
// no valid version or variant, which a type that checks them refuses.
func writesStandardUUIDs(t reflect.Type) bool {
	var counting [uuidLength]byte
	for i := range counting {
		counting[i] = byte(i + 1)
	}
	for _, id := range [][uuidLength]byte{{}, counting} {
		sample := reflect.New(t)
		for i, b := range id {
			sample.Elem().Index(i).SetUint(uint64(b))
		}
		marshaler, ok := reflect.TypeAssert[encoding.TextMarshaler](sample)
		if !ok {
			return false
		}
		text, err := marshaler.MarshalText()
		standard := appendUUID(nil, id)
		if err != nil || !bytes.Equal(text, standard) {
			return false
		}
	}
	return true
}

func (e *encoder) uuid(id [uuidLength]byte) {
	if e.binary {
		e.buf = appendBinary(e.buf, id[:])
		return
	}
	e.buf = appendStringHead(e.buf, uuidTextLength)
	e.buf = appendUUID(e.buf, id)
}
