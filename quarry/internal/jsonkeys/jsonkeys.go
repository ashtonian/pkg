// Package jsonkeys checks that a stored JSON document spells its members as
// encoding/json writes them for the Go value it decodes into, so a document
// read from a row or written by a patch has one spelling per member: the
// row scan of a stored document and typed patch application share it. It
// walks the shape shapes.Document compiles for the value's type, and keeps
// no type metadata of its own.
package jsonkeys

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/shapes"
)

// CanonicalMapKey decodes a member name into a key of map key type t, as
// encoding/json decodes it, and returns the key and the member name
// encoding/json writes for that key (gowalker's Shape.JSONKey).
func CanonicalMapKey(t reflect.Type, name string) (reflect.Value, string, error) {
	if t == nil {
		err := invalidKeyType(t)
		return reflect.Value{}, "", err
	}
	shape, err := shapes.Document(t)
	if err != nil {
		return reflect.Value{}, "", err
	}
	err = shape.CheckJSONKey()
	if err != nil {
		err = invalidKeyType(t)
		return reflect.Value{}, "", err
	}
	key, canonical, ok := shape.JSONKey(name)
	if !ok {
		err = fmt.Errorf("JSON member %q is not a %s map key", name, gowalker.TypeText(t))
		return reflect.Value{}, "", err
	}
	return key, canonical, nil
}

func invalidKeyType(t reflect.Type) error {
	err := fmt.Errorf("invalid JSON map key type %v", gowalker.TypeText(t))
	return err
}

// Validator checks that a document decoded into a value of one type spells
// every member the value holds as encoding/json writes it: a struct member
// by its field's name exactly, not in another case; a map member by its
// key's name, so "01" is not an int key and "0:0:0:0:0:0:0:1" not a
// netip.Addr one; and no member the value holds twice. A member name is
// judged as decoding reads it, invalid UTF-8 replaced. Members the type
// does not hold, and interface, json.RawMessage and self-decoding subtrees,
// are opaque. Only the type is read, through the shape ValidatorFor
// compiles once (shapes.Document), so validation is one pass over the
// document, and none for a type with no member to judge.
type Validator struct {
	// shape is the type's shape; nil for a type whose documents hold no
	// member a validation judges (judges).
	shape *gowalker.Shape
}

// ValidatorFor is the Validator of documents decoded into a value of type t.
func ValidatorFor(t reflect.Type) (Validator, error) {
	shape, err := shapes.Document(t)
	if err != nil {
		err = fmt.Errorf("JSON key validation: %w", err)
		return Validator{}, err
	}
	if !judges(shape, map[*gowalker.Shape]bool{}) {
		return Validator{}, nil
	}
	validator := Validator{shape: shape}
	return validator, nil
}

// Validate checks raw, a document decoded into a value of the validator's
// type; a document that does not decode is the decoder's to refuse. A type
// that judges no member, such as json.RawMessage or a slice of scalars,
// reads nothing: raw decoded, so it is valid JSON, and its members are all
// opaque.
func (val Validator) Validate(raw []byte) error {
	if val.shape == nil {
		return nil
	}
	v, _ := keyValidators.Get().(*keyValidator)
	defer v.release()
	err := v.validate(raw, val.shape, true)
	if errors.Is(err, errInvalidJSONDocument) {
		// The strict read stops at invalid UTF-8, which decoding replaces;
		// read the document again as decoding does.
		err = v.validate(raw, val.shape, false)
	}
	return err
}

// judges reports whether a document decoded into shape can hold a member a
// validation judges: whether a struct with fields, or a map, is reachable
// from it through what decoding reads (keyValidator.value). seen holds the
// shapes on the path, so a cycle through slices ends.
func judges(shape *gowalker.Shape, seen map[*gowalker.Shape]bool) bool {
	shape = decodedShape(shape)
	if shape == nil || shape.Atomic() || seen[shape] {
		return false
	}
	seen[shape] = true
	kind := shape.Kind()
	switch kind {
	case reflect.Struct:
		ok := shape.NumFields() > 0
		return ok
	case reflect.Map:
		return true
	case reflect.Slice, reflect.Array:
		ok := judges(shape.Elem(), seen)
		return ok
	}
	return false
}

// validate reads raw once, strictly or as decoding reads it, from empty
// scratch.
func (v *keyValidator) validate(raw []byte, shape *gowalker.Shape, strict bool) error {
	options := v.decodedOptions
	if strict {
		options = v.strictOptions
	}
	v.strict = strict
	v.clear()
	v.reader.Reset(raw)
	v.dec.Reset(&v.reader, options)
	err := v.value(shape)
	if err != nil {
		return err
	}
	_, err = v.dec.ReadToken()
	if !errors.Is(err, io.EOF) {
		return errInvalidJSONDocument
	}
	return nil
}

var errInvalidJSONDocument = errors.New("invalid JSON document")

// decodedShape follows shape's pointers to the shape a JSON value decodes
// into, stopping at a leaf. A pointer type that leads back to itself, which
// no document decodes into past null, is nil.
func decodedShape(shape *gowalker.Shape) *gowalker.Shape {
	slow := shape
	for shape.Kind() == reflect.Pointer && !shape.Atomic() {
		shape = shape.Elem()
		kind := shape.Kind()
		if kind != reflect.Pointer || shape.Atomic() {
			return shape
		}
		shape, slow = shape.Elem(), slow.Elem()
		if shape == slow {
			return nil
		}
	}
	return shape
}

// CheckDecodable refuses a document type encoding/json cannot decode every
// member it writes into: one holding, at any depth, a struct whose member is
// promoted through an unexported embedded pointer (shapes.CheckWritable).
// encoding/json writes that member while the pointer is set, and decoding
// into a fresh value, where the pointer is nil, fails on it. Self-decoding
// subtrees, UnmarshalText's included, are opaque, as Validate reads them.
func CheckDecodable(t reflect.Type) error {
	kind := t.Kind()
	switch kind {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Pointer:
	default:
		// A scalar or an interface holds no member: the common column
		// needs no compiled shape.
		return nil
	}
	shape, err := shapes.Document(t)
	if err != nil {
		return err
	}
	err = checkDecodable(shape, map[*gowalker.Shape]bool{})
	return err
}

func checkDecodable(shape *gowalker.Shape, seen map[*gowalker.Shape]bool) error {
	shape = decodedShape(shape)
	if shape == nil || shape.Atomic() || seen[shape] {
		return nil
	}
	seen[shape] = true
	kind := shape.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Array:
		err := checkDecodable(shape.Elem(), seen)
		return err
	case reflect.Struct:
		for _, f := range shape.Fields() {
			err := shapes.CheckWritable(f)
			if err == nil {
				err = checkDecodable(f.Shape(), seen)
			}
			if err != nil {
				err = fmt.Errorf("%s: %w", gowalker.TypeText(shape.Type()), err)
				return err
			}
		}
	}
	return nil
}

// keyValidator is one validation's scratch state, pooled so a validation
// allocates nothing per member.
type keyValidator struct {
	reader bytes.Reader
	dec    *jsontext.Decoder
	// decodedOptions read a document as encoding/json decodes one: a
	// repeated member and invalid UTF-8 are accepted, and judged here.
	// strictOptions refuse invalid UTF-8, so the decoder's own scan proves
	// every member name valid and memberName need not scan it again; nearly
	// every stored document reads this way, and one that does not is read
	// again under decodedOptions. Each validator joins them once, when the
	// pool makes it.
	decodedOptions, strictOptions jsonv2.Options
	// strict is a read under strictOptions.
	strict bool
	// name holds the member name just read when it had to be unquoted.
	name []byte
	// seen marks the struct members met in each open struct object, a
	// stack, by their fields' Ordinal.
	seen []bool
	// mapNames and mapSpans hold the member names of each open map object,
	// a stack, to find a repeated one when the object ends.
	mapNames []byte
	mapSpans []nameSpan
}

type nameSpan struct{ start, end int }

var keyValidators = sync.Pool{New: func() any {
	v := &keyValidator{
		decodedOptions: jsonv2.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)),
		strictOptions:  jsonv2.JoinOptions(jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(false)),
	}
	v.dec = jsontext.NewDecoder(&v.reader, v.decodedOptions)
	return v
}}

// maxPooledScratch bounds the scratch a pooled validator keeps.
const maxPooledScratch = 64 << 10

func (v *keyValidator) release() {
	v.reader.Reset(nil)
	v.dec.Reset(&v.reader, v.decodedOptions)
	if cap(v.mapNames) > maxPooledScratch || cap(v.seen) > maxPooledScratch {
		return
	}
	v.clear()
	keyValidators.Put(v)
}

// clear empties the scratch stacks, which a read that failed part way
// leaves holding its open objects.
func (v *keyValidator) clear() {
	v.name = v.name[:0]
	v.seen, v.mapNames, v.mapSpans = v.seen[:0], v.mapNames[:0], v.mapSpans[:0]
}

// value reads one JSON value bound for shape.
func (v *keyValidator) value(shape *gowalker.Shape) error {
	shape = decodedShape(shape)
	if shape == nil || shape.Atomic() {
		err := v.skip()
		return err
	}
	kind := v.dec.PeekKind()
	shapeKind := shape.Kind()
	switch shapeKind {
	case reflect.Struct, reflect.Map:
		if kind == '{' {
			err := v.object(shape)
			return err
		}
	case reflect.Slice, reflect.Array:
		if kind == '[' {
			err := v.list(shape)
			return err
		}
	}
	err := v.skip()
	return err
}

// object reads an object bound for a struct or map shape.
func (v *keyValidator) object(shape *gowalker.Shape) error {
	_, err := v.dec.ReadToken()
	if err != nil {
		return errInvalidJSONDocument
	}
	isStruct := shape.Kind() == reflect.Struct
	seenStart, spansStart, namesStart := len(v.seen), len(v.mapSpans), len(v.mapNames)
	fields := 0
	if isStruct {
		fields = shape.NumFields()
		v.seen = slices.Grow(v.seen, fields)[:seenStart+fields]
		clear(v.seen[seenStart:])
	}
	for v.dec.PeekKind() != '}' {
		name, err := v.memberName()
		if err != nil {
			return err
		}
		if isStruct {
			// Resliced each time: a nested object may have grown v.seen.
			err = v.structMember(shape, v.seen[seenStart:seenStart+fields], name)
		} else {
			err = v.mapMember(shape, name)
		}
		if err != nil {
			return err
		}
	}
	_, err = v.dec.ReadToken()
	if err != nil {
		return errInvalidJSONDocument
	}
	if !isStruct {
		err = v.repeatedMapMember(shape, v.mapSpans[spansStart:])
		if err != nil {
			return err
		}
	}
	v.seen, v.mapSpans, v.mapNames = v.seen[:seenStart], v.mapSpans[:spansStart], v.mapNames[:namesStart]
	return nil
}

// memberName reads a member name as decoding reads it, valid until the
// next read.
func (v *keyValidator) memberName() ([]byte, error) {
	raw, err := v.dec.ReadValue()
	if err != nil || len(raw) < 2 {
		return nil, errInvalidJSONDocument
	}
	quoted := raw[1 : len(raw)-1]
	if !bytes.Contains(quoted, []byte{'\\'}) && (v.strict || utf8.Valid(quoted)) {
		return quoted, nil
	}
	// The decoder has read the name, so the only error left is invalid
	// UTF-8, which a permissive read accepts and decoding replaces, as
	// here.
	v.name, _ = jsontext.AppendUnquote(v.name[:0], raw)
	return v.name, nil
}

// structMember reads the member name of a struct object; seen marks the
// object's members met so far.
func (v *keyValidator) structMember(shape *gowalker.Shape, seen []bool, name []byte) error {
	field, match := shape.MatchBytes(name)
	switch match {
	case gowalker.NoMatch:
		err := v.skip() // not a member of the type
		return err
	case gowalker.FoldedMatch:
		// Decoding gives a member no field names exactly to a field its
		// name matches by case.
		err := fmt.Errorf("JSON member %q is noncanonical for %s; use %q", v.dec.StackPointer(), gowalker.TypeText(shape.Type()), field.Name())
		return err
	}
	ordinal := field.Ordinal()
	if seen[ordinal] {
		err := fmt.Errorf("duplicate JSON member %q in %s", v.dec.StackPointer(), gowalker.TypeText(shape.Type()))
		return err
	}
	seen[field.Ordinal()] = true
	err := v.value(field.Shape())
	return err
}

func (v *keyValidator) mapMember(shape *gowalker.Shape, name []byte) error {
	key := shape.Key()
	if !key.IsCanonicalJSONKey(name) {
		err := fmt.Errorf("JSON map member %q does not preserve its decoded key spelling in %s; use canonical JSON member names", v.dec.StackPointer(), gowalker.TypeText(shape.Type()))
		return err
	}
	start := len(v.mapNames)
	v.mapNames = append(v.mapNames, name...)
	v.mapSpans = append(v.mapSpans, nameSpan{start, len(v.mapNames)})
	err := v.value(shape.Elem())
	return err
}

// repeatedMapMember refuses a name a map object gave twice, at its end:
// every name is canonical, so two members name one key exactly when their
// names are equal.
func (v *keyValidator) repeatedMapMember(shape *gowalker.Shape, spans []nameSpan) error {
	names := v.mapNames
	slices.SortFunc(spans, func(a, b nameSpan) int {
		cmp := bytes.Compare(names[a.start:a.end], names[b.start:b.end])
		return cmp
	})
	for i := 1; i < len(spans); i++ {
		name := names[spans[i].start:spans[i].end]
		if bytes.Equal(name, names[spans[i-1].start:spans[i-1].end]) {
			err := fmt.Errorf("duplicate JSON map member %q in %s", string(v.dec.StackPointer())+"/"+core.EscapePointerToken(string(name)), gowalker.TypeText(shape.Type()))
			return err
		}
	}
	return nil
}

func (v *keyValidator) list(shape *gowalker.Shape) error {
	_, err := v.dec.ReadToken()
	if err != nil {
		return errInvalidJSONDocument
	}
	length := -1 // a slice's
	kind := shape.Kind()
	if kind == reflect.Array {
		length = shape.Type().Len()
	}
	for i := 0; v.dec.PeekKind() != ']'; i++ {
		if length >= 0 && i >= length {
			err = v.skip() // decoding drops elements past an array's end
		} else {
			err = v.value(shape.Elem())
		}
		if err != nil {
			return err
		}
	}
	_, err = v.dec.ReadToken()
	if err != nil {
		return errInvalidJSONDocument
	}
	return nil
}

func (v *keyValidator) skip() error {
	err := v.dec.SkipValue()
	if err != nil {
		return errInvalidJSONDocument
	}
	return nil
}
