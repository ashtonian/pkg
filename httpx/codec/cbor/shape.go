package cbor

import (
	"encoding"
	"encoding/json"
	"math/big"
	"reflect"
	"strings"
	"time"

	wire "github.com/fxamacker/cbor/v2"
)

// shape is what one Go type asks of the codec when it is written, or when it is
// read. It covers every type the type can reach except those behind an
// interface.
type shape struct {
	needs needs
	guard *guard // reading only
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
}

func (n *needs) merge(other needs) {
	n.document = n.document || other.document
	n.text = n.text || other.text
	n.noText = n.noText || other.noText
	n.noBinary = n.noBinary || other.noBinary
	n.byteArrays = n.byteArrays || other.byteArrays
	n.uuids = n.uuids || other.uuids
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
	s := &shape{needs: in.needs, walk: in.walks()}
	if in.guarded && !in.needs.document {
		s.guard = guards{}.of(t)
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
		in.needs.document = true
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
	if hasCBOR {
		return
	}
	hasText := t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	hasBinary := pointer.Implements(reflect.TypeFor[encoding.BinaryMarshaler]())
	switch {
	case t.Implements(reflect.TypeFor[json.Marshaler]()):
		in.needs.noText = in.needs.noText || hasText
		in.needs.noBinary = in.needs.noBinary || hasBinary
	case isUUID(t):
		own := needs{uuid: t, binaryUUID: hasBinary}
		in.needs.merge(own)
	default:
		in.needs.noBinary = in.needs.noBinary || hasBinary
		in.needs.text = in.needs.text || hasText
		if !hasText {
			in.visitKind(target)
		}
	}
}

func (in *inspection) visitUnmarshalers(t reflect.Type) {
	pointer := reflect.PointerTo(t)
	readsItself := pointer.Implements(reflect.TypeFor[wire.Unmarshaler]()) || pointer.Implements(reflect.TypeFor[json.Unmarshaler]())
	if readsItself {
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
		in.visit(t.Elem())
	case reflect.Array:
		in.needs.byteArrays = in.needs.byteArrays || t.Elem().Kind() == reflect.Uint8
		in.visit(t.Elem())
	case reflect.Map:
		key := t.Key()
		if !isPlainKey(key) {
			in.needs.document = true
			return
		}
		in.visit(t.Elem())
	case reflect.Struct:
		for field := range t.Fields() {
			in.visitField(field)
		}
	}
}

func (in *inspection) visitField(field reflect.StructField) {
	_, tagged := field.Tag.Lookup("cbor")
	if tagged {
		in.needs.document = true
		return
	}
	tag := field.Tag.Get("json")
	if tag == "-" || !isWritten(field) {
		return
	}
	name, options, _ := strings.Cut(tag, ",")
	if !isPlainName(name) || !areKnownOptions(options) {
		in.needs.document = true
		return
	}
	in.visit(field.Type)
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

func areKnownOptions(options string) bool {
	for option := range strings.SplitSeq(options, ",") {
		if option != "" && option != "omitempty" && option != "omitzero" {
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
