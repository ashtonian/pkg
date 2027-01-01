package cbor

import (
	"encoding"
	"encoding/json"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	wire "github.com/fxamacker/cbor/v2"
)

// shape is what one Go type asks of the codec when it is written, or when it is
// read. It covers every type the type can reach except those behind an
// interface.
type shape struct {
	needs   needs
	guard   *guard // reading only
	guarded bool   // guard has to admit a document
	bytes   bool   // guard has to admit a document with embedded JSON
	// walk is set when a value has to be walked. Writing, it can hold
	// interfaces or contain itself. Reading, it can hold interfaces or times.
	walk   bool
	fields []int // the struct fields the walk has to enter
}

// needs says which of the library's settings write a value the way
// encoding/json would.
type needs struct {
	document   bool // no setting does: the value goes through its JSON document
	text       bool // a type is written by its MarshalText
	noText     bool // a type's MarshalJSON must win over its MarshalText
	noBinary   bool // a type's MarshalBinary must not be called
	byteArrays bool // a byte array is written as an array of numbers
	uuid       reflect.Type
	binaryUUID bool // uuid has MarshalBinary
	uuids      bool // there is more than one UUID type
	ownZero    bool // uuid's zero value has a text of its own
	ownCBOR    bool // a type chooses its own tags, which can be that of a UUID
	quoted     bool // an integer that JSON quotes is written as a number
	readsJSON  bool // a type that only reads JSON would find the number unquoted
	numbers    bool // there is a json.Number
}

func (n *needs) merge(other needs) {
	n.document = n.document || other.document
	n.text = n.text || other.text
	n.noText = n.noText || other.noText
	n.noBinary = n.noBinary || other.noBinary
	n.byteArrays = n.byteArrays || other.byteArrays
	n.uuids = n.uuids || other.uuids
	n.ownZero = n.ownZero || other.ownZero
	n.ownCBOR = n.ownCBOR || other.ownCBOR
	n.quoted = n.quoted || other.quoted
	n.readsJSON = n.readsJSON || other.readsJSON
	n.numbers = n.numbers || other.numbers
	if other.uuid == nil || other.uuid == n.uuid {
		return
	}
	n.uuids = n.uuids || n.uuid != nil
	n.uuid = other.uuid
	n.binaryUUID = other.binaryUUID
}

func (c *Codec) shapeOf(t reflect.Type, reading bool) *shape {
	shapes := &c.written
	if reading {
		shapes = &c.read
	}
	cached, ok := shapes.Load(t)
	if ok {
		known := cached.(*shape)
		return known
	}
	in := inspect(t, reading)
	s := &shape{needs: in.needs, walk: in.walks(), guarded: in.guarded, bytes: in.bytes}
	if reading {
		s.guard = newGuards(c.settings.goPeers).of(t)
	}
	kind := t.Kind()
	if kind == reflect.Struct {
		for i := range t.NumField() {
			field := newInspection(reading)
			field.visitField(t.Field(i))
			if field.walks() {
				s.fields = append(s.fields, i)
			}
		}
	}
	kept, _ := shapes.LoadOrStore(t, s)
	known := kept.(*shape)
	return known
}

type state int

const (
	visiting state = iota + 1
	visited
)

type inspection struct {
	reading    bool
	states     map[reflect.Type]state
	needs      needs
	interfaces bool
	recursive  bool
	times      bool
	guarded    bool
	bytes      bool
}

func newInspection(reading bool) inspection {
	in := inspection{reading: reading, states: map[reflect.Type]state{}}
	return in
}

func inspect(t reflect.Type, reading bool) inspection {
	in := newInspection(reading)
	in.visit(t)
	return in
}

func (in *inspection) walks() bool {
	walks := in.interfaces || in.reading && in.times || !in.reading && in.recursive
	return walks
}

func (in *inspection) visit(t reflect.Type) {
	if in.states[t] != 0 {
		in.recursive = in.recursive || in.states[t] == visiting
		return
	}
	in.states[t] = visiting
	in.visitType(t)
	in.states[t] = visited
}

func (in *inspection) visitType(t reflect.Type) {
	kind := t.Kind()
	switch {
	case t == reflect.TypeFor[*big.Int]():
	case t == reflect.TypeFor[json.Number]():
		// Reading, the library would leave a number out of it.
		in.needs.document = in.needs.document || in.reading
		in.needs.numbers = true
	case isTime(t):
		in.times = true
	case kind == reflect.Interface:
		in.interfaces = true
	case in.reading && kind == reflect.Pointer:
		in.visit(t.Elem())
	case in.reading:
		in.visitUnmarshalers(t)
	case kind == reflect.Pointer && hasPointerMarshaler(t.Elem()):
		in.visitMarshalers(t, t.Elem())
	case kind == reflect.Pointer:
		in.visit(t.Elem())
	default:
		// encoding/json calls such a method only on an addressable value; the
		// library always does.
		in.needs.document = in.needs.document || hasPointerMarshaler(t)
		in.visitMarshalers(t, t)
	}
}

// visitMarshalers inspects t, which is target or a pointer to it.
func (in *inspection) visitMarshalers(t, target reflect.Type) {
	pointer := reflect.PointerTo(target)
	hasCBOR := pointer.Implements(reflect.TypeFor[wire.Marshaler]())
	in.needs.ownCBOR = in.needs.ownCBOR || hasCBOR || target == reflect.TypeFor[wire.Tag]()
	if hasCBOR {
		return
	}
	if writesUnseen(pointer) {
		in.needs.document = true
		return
	}
	hasText := t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	hasBinary := pointer.Implements(reflect.TypeFor[encoding.BinaryMarshaler]())
	switch {
	case t.Implements(reflect.TypeFor[json.Marshaler]()):
		in.needs.noText = in.needs.noText || hasText
		in.needs.noBinary = in.needs.noBinary || hasBinary
	case isUUID(t):
		own := needs{uuid: t, binaryUUID: hasBinary, ownZero: hasOwnZero(t)}
		in.needs.merge(own)
	default:
		in.needs.noBinary = in.needs.noBinary || hasBinary
		in.needs.text = in.needs.text || hasText
		in.needs.readsJSON = in.needs.readsJSON || pointer.Implements(reflect.TypeFor[json.Unmarshaler]())
		if !hasText {
			in.visitKind(target)
		}
	}
}

func (in *inspection) visitUnmarshalers(t reflect.Type) {
	pointer := reflect.PointerTo(t)
	readsCBOR := pointer.Implements(reflect.TypeFor[wire.Unmarshaler]())
	if readsCBOR {
		return
	}
	if readsUnseen(pointer) {
		in.needs.document = true
		return
	}
	readsJSON := pointer.Implements(reflect.TypeFor[json.Unmarshaler]())
	if readsJSON {
		return
	}
	hasText := pointer.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	if hasText {
		// The library stores nothing but text in a string.
		in.guarded = in.guarded || t.Kind() != reflect.String
		return
	}
	in.visitKind(t)
}

func (in *inspection) visitKind(t reflect.Type) {
	kind := t.Kind()
	switch kind {
	case reflect.Slice:
		in.bytes = in.bytes || isBytes(t)
		in.visit(t.Elem())
	case reflect.Array:
		in.needs.byteArrays = in.needs.byteArrays || t.Elem().Kind() == reflect.Uint8
		in.visit(t.Elem())
	case reflect.Map:
		key := t.Key()
		in.needs.document = in.needs.document || !isPlainKey(key)
		in.visit(t.Elem())
	case reflect.Struct:
		for field := range t.Fields() {
			in.visitField(field)
		}
	}
}

func (in *inspection) visitField(field reflect.StructField) {
	_, tagged := field.Tag.Lookup("cbor")
	in.needs.document = in.needs.document || tagged
	tag := field.Tag.Get("json")
	if tag == "-" || !isWritten(field) {
		return
	}
	name, options, _ := strings.Cut(tag, ",")
	in.needs.document = in.needs.document || !isPlainName(name)
	for option := range strings.SplitSeq(options, ",") {
		in.visitOption(field.Type, option)
	}
	in.visit(field.Type)
}

func (in *inspection) visitOption(t reflect.Type, option string) {
	switch option {
	case "", "omitzero":
	case "omitempty":
		in.needs.document = in.needs.document || !in.reading && !agreesOnEmpty(t)
	case "string":
		isInteger := isPlainInteger(t)
		in.needs.quoted = in.needs.quoted || isInteger
		in.needs.document = in.needs.document || !isInteger
	default:
		in.needs.document = true
	}
}

// agreesOnEmpty reports whether the library and encoding/json leave out the
// same values of t under omitempty. encoding/json looks at the Go value. The
// library never leaves out one with a MarshalJSON method, and looks at what
// MarshalText returns.
func agreesOnEmpty(t reflect.Type) bool {
	kind := t.Kind()
	if kind == reflect.Pointer || kind == reflect.Interface || isTime(t) || isUUID(t) {
		return true
	}
	pointer := reflect.PointerTo(t)
	hasCBOR := pointer.Implements(reflect.TypeFor[wire.Marshaler]())
	if hasCBOR {
		return true
	}
	hasJSON := t.Implements(reflect.TypeFor[json.Marshaler]())
	if hasJSON {
		// encoding/json never leaves out a struct.
		isStruct := kind == reflect.Struct
		return isStruct
	}
	hasText := t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	agrees := !hasText
	return agrees
}

// isPlainInteger reports whether t is an integer, or a pointer to one, that
// neither encoding/json nor the library leaves to a method.
func isPlainInteger(t reflect.Type) bool {
	target := dereference(t)
	kind := target.Kind()
	if kind < reflect.Int || kind > reflect.Uint64 {
		return false
	}
	pointer := reflect.PointerTo(target)
	methods := []reflect.Type{
		reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](),
		reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler](),
		reflect.TypeFor[wire.Marshaler](), reflect.TypeFor[wire.Unmarshaler](),
	}
	hasMethod := slices.ContainsFunc(methods, pointer.Implements) || writesUnseen(pointer) || readsUnseen(pointer)
	isPlain := !hasMethod
	return isPlain
}

// isWritten reports whether encoding/json looks at a field: an unexported one
// counts only for the fields of a struct it embeds.
func isWritten(field reflect.StructField) bool {
	if field.IsExported() {
		return true
	}
	embedded := dereference(field.Type)
	isStruct := field.Anonymous && embedded.Kind() == reflect.Struct
	return isStruct
}

func dereference(t reflect.Type) reflect.Type {
	kind := t.Kind()
	if kind != reflect.Pointer {
		return t
	}
	target := t.Elem()
	return target
}

func isPlainName(name string) bool {
	for _, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if !letter && !digit && r != '_' && r != '-' && r != '.' {
			return false
		}
	}
	return true
}

func isPlainKey(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	hasText := pointer.Implements(reflect.TypeFor[encoding.TextMarshaler]()) || pointer.Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	isPlain := t.Kind() == reflect.String && !hasText
	return isPlain
}

// writesUnseen reports whether pointer, or what it points to, has a method that
// encoding/json may write it by and the library does not know: the library
// would write the fields the method hides. Its JSON document is right either
// way, so MarshalJSONTo is looked for by name. Its interface needs Go 1.27, or
// an experiment before that.
func writesUnseen(pointer reflect.Type) bool {
	_, streams := pointer.MethodByName("MarshalJSONTo")
	if streams {
		return true
	}
	appends := pointer.Implements(reflect.TypeFor[encoding.TextAppender]()) &&
		!pointer.Implements(reflect.TypeFor[json.Marshaler]()) &&
		!pointer.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	return appends
}

// readsUnseen is writesUnseen for reading: the library would fill in fields
// that UnmarshalJSONFrom checks.
func readsUnseen(pointer reflect.Type) bool {
	_, streams := pointer.MethodByName("UnmarshalJSONFrom")
	return streams
}

func hasPointerMarshaler(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()} {
		needsPointer := pointer.Implements(method) && !t.Implements(method)
		if needsPointer {
			return true
		}
	}
	return false
}

func isBytes(t reflect.Type) bool {
	isBytes := t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8
	return isBytes
}

func isTime(t reflect.Type) bool {
	isTime := t == reflect.TypeFor[time.Time]()
	return isTime
}

// isUUID reports whether t is a 16-byte array whose text is a UUID's. Another
// identifier of 16 bytes, such as a ULID, has a text of its own.
func isUUID(t reflect.Type) bool {
	isArray := t.Kind() == reflect.Array && t.Len() == 16 && t.Elem().Kind() == reflect.Uint8
	isText := t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	if !isArray || !isText {
		return false
	}
	sample := reflect.New(t).Elem()
	var id [16]byte
	for i := range id {
		id[i] = byte(i*16 + i)
		sample.Index(i).SetUint(uint64(id[i]))
	}
	text, err := sample.Interface().(encoding.TextMarshaler).MarshalText()
	matches := err == nil && string(text) == uuidText(id)
	return matches
}

// zeroText returns the text of the zero value of a UUID type, and false when it
// has none.
func zeroText(t reflect.Type) (string, bool) {
	zero := reflect.Zero(t).Interface().(encoding.TextMarshaler)
	text, err := zero.MarshalText()
	isText := err == nil && utf8.Valid(text)
	form := string(text)
	return form, isText
}

// hasOwnZero reports whether the zero value of a UUID type is written as
// something else than the nil UUID, as one that stands for an unset ID is.
func hasOwnZero(t reflect.Type) bool {
	text, isText := zeroText(t)
	isOwn := !isText || text != uuidText([16]byte{})
	return isOwn
}
