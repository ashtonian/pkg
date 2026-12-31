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

// shape is what one Go type asks of the codec. It covers every type the type
// can reach except those behind an interface.
type shape struct {
	needs needs
	// walk is set when a value must be walked before it is encoded: it can
	// hold interfaces, or can contain itself.
	walk bool
	// settle is set when a decoded value must be walked: it can hold times or
	// interfaces.
	settle bool
	// document is set when the type is read through its JSON document.
	document bool
	guard    *guard
	// walked and settled list the struct fields each walk has to enter.
	walked, settled []int
}

// needs says which of the library's settings write a value the way
// encoding/json would.
type needs struct {
	document   bool // no setting does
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

func (c *Codec) shapeOf(t reflect.Type) *shape {
	cached, ok := c.shapes.Load(t)
	if ok {
		return cached.(*shape)
	}
	in := inspect(t)
	s := &shape{needs: in.needs, walk: in.walks(), settle: in.settles(), document: in.document}
	if in.guarded && !in.document {
		s.guard = guards{}.of(t)
	}
	if t.Kind() == reflect.Struct {
		for i := range t.NumField() {
			field := inspection{states: map[reflect.Type]state{}}
			field.visitField(t.Field(i))
			if field.walks() {
				s.walked = append(s.walked, i)
			}
			if field.settles() {
				s.settled = append(s.settled, i)
			}
		}
	}
	kept, _ := c.shapes.LoadOrStore(t, s)
	return kept.(*shape)
}

type state int

const (
	visiting state = iota + 1
	visited
)

type inspection struct {
	states     map[reflect.Type]state
	needs      needs
	document   bool // the type is read through its JSON document
	interfaces bool
	recursive  bool
	times      bool
	guarded    bool
}

func inspect(t reflect.Type) inspection {
	in := inspection{states: map[reflect.Type]state{}}
	in.visit(t)
	return in
}

func (in *inspection) walks() bool   { return in.interfaces || in.recursive }
func (in *inspection) settles() bool { return in.interfaces || in.times }

// useDocument sends both directions through the JSON document.
func (in *inspection) useDocument() {
	in.needs.document = true
	in.document = true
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
	switch {
	case t == reflect.TypeFor[*big.Int]():
	case t == reflect.TypeFor[json.Number]():
		in.useDocument()
	case isTime(t):
		in.times = true
	case t.Kind() == reflect.Interface:
		in.interfaces = true
	case t.Kind() == reflect.Pointer && hasPointerMarshaler(t.Elem()):
		in.visitMethods(t, t.Elem())
	case t.Kind() == reflect.Pointer:
		in.visit(t.Elem())
	default:
		// encoding/json calls such a method only on an addressable value; the
		// library always does.
		in.needs.document = in.needs.document || hasPointerMarshaler(t)
		in.visitMethods(t, t)
	}
}

// visitMethods inspects t, which is target or a pointer to it.
func (in *inspection) visitMethods(t, target reflect.Type) {
	pointer := reflect.PointerTo(target)
	if pointer.Implements(reflect.TypeFor[wire.Marshaler]()) {
		return
	}
	in.guarded = in.guarded || isGuarded(target)
	hasText := t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	hasBinary := pointer.Implements(reflect.TypeFor[encoding.BinaryMarshaler]())
	switch {
	case t.Implements(reflect.TypeFor[json.Marshaler]()):
		in.needs.noText = in.needs.noText || hasText
		in.needs.noBinary = in.needs.noBinary || hasBinary
	case isUUID(t):
		in.needs.merge(needs{uuid: t, binaryUUID: hasBinary})
	default:
		in.needs.noBinary = in.needs.noBinary || hasBinary
		in.needs.text = in.needs.text || hasText
		if !hasText {
			in.visitKind(target)
		}
	}
}

func (in *inspection) visitKind(t reflect.Type) {
	switch t.Kind() {
	case reflect.Slice:
		in.visit(t.Elem())
	case reflect.Array:
		in.needs.byteArrays = in.needs.byteArrays || t.Elem().Kind() == reflect.Uint8
		in.visit(t.Elem())
	case reflect.Map:
		key := t.Key()
		if key.Kind() != reflect.String || implements(key, reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]()) {
			in.useDocument()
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
		in.useDocument()
		return
	}
	tag := field.Tag.Get("json")
	if tag == "-" || !isWritten(field) {
		return
	}
	name, options, _ := strings.Cut(tag, ",")
	if !isPlainName(name) || !areKnownOptions(options) {
		in.useDocument()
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
	t := field.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return field.Anonymous && t.Kind() == reflect.Struct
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

func implements(t reflect.Type, methods ...reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range methods {
		if pointer.Implements(method) {
			return true
		}
	}
	return false
}

func hasPointerMarshaler(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler]()} {
		if pointer.Implements(method) && !t.Implements(method) {
			return true
		}
	}
	return false
}

func isTime(t reflect.Type) bool { return t == reflect.TypeFor[time.Time]() }

// isUUID reports whether t is a 16-byte array whose text is a UUID's. Another
// identifier of 16 bytes, such as a ULID, has a text of its own.
func isUUID(t reflect.Type) bool {
	if t.Kind() != reflect.Array || t.Len() != 16 || t.Elem().Kind() != reflect.Uint8 {
		return false
	}
	if !t.Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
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
