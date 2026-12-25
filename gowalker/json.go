package gowalker

import (
	"encoding"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strconv"
	"unicode/utf8"
)

// jsonKeyRule is how encoding/json reads a member name into a map key of one
// type and writes the key back, decided when the type's shape is built.
// encoding/json is that of the Go that builds the package, as Go builds it
// by default, on encoding/json/v2: under GOEXPERIMENT=nojsonv2 the older
// implementation refuses float, pointer and empty interface keys, which
// these rules read, and on Go 1.27 the name "null", which they read there.
type jsonKeyRule uint8

const (
	// jsonKeyCodec types are read and written through encoding/json itself:
	// text methods (AppendText, MarshalText, UnmarshalText), floats,
	// pointers and the empty interface.
	jsonKeyCodec jsonKeyRule = iota
	// jsonKeyString is a string kind without text methods: the name is the
	// key.
	jsonKeyString
	// jsonKeySigned and jsonKeyUnsigned are integer kinds without text
	// methods, read as base-10 text and written without a sign or leading
	// zero.
	jsonKeySigned
	jsonKeyUnsigned
	// jsonKeyRefused types encoding/json reads no member name into, or
	// writes none for.
	jsonKeyRefused
)

var errJSONKeyRefused = errors.New("encoding/json reads no member name into it, or writes none for it")

// jsonKeyRuleOf is t's rule, and for an integer rule the largest magnitude
// of a positive key.
func jsonKeyRuleOf(t reflect.Type) (jsonKeyRule, uint64) {
	if !t.Comparable() {
		return jsonKeyRefused, 0
	}
	reads, writes := jsonKeyAccess(t, nil)
	if !reads || !writes {
		return jsonKeyRefused, 0
	}
	matched := implementsText(t, reflect.TypeFor[encoding.TextAppender]()) || implementsText(t, reflect.TypeFor[encoding.TextMarshaler]()) || implementsText(t, reflect.TypeFor[encoding.TextUnmarshaler]())
	if matched {
		return jsonKeyCodec, 0
	}
	kind := t.Kind()
	switch kind {
	case reflect.String:
		return jsonKeyString, 0
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := uint64(1)<<(t.Bits()-1) - 1
		return jsonKeySigned, n
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		var n uint64 = math.MaxUint64 >> (64 - t.Bits())
		return jsonKeyUnsigned, n
	}
	return jsonKeyCodec, 0
}

// jsonKeyAccess reports whether encoding/json reads a member name into a map
// key of type t, and whether it writes one for such a key. It ignores JSON
// methods, which encoding/json does not call on a key, and calls
// AppendText or MarshalText only on the key's value: a map key is not
// addressable. A
// pointer reads and writes what it points to, unless it has the text method
// itself; pointers are the types already followed, against a pointer type
// that points to itself.
func jsonKeyAccess(t reflect.Type, pointers []reflect.Type) (reads, writes bool) {
	reads = implementsText(t, reflect.TypeFor[encoding.TextUnmarshaler]())
	writes = t.Implements(reflect.TypeFor[encoding.TextAppender]()) || t.Implements(reflect.TypeFor[encoding.TextMarshaler]())
	kind := t.Kind()
	switch kind {
	case reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true, true
	case reflect.Interface:
		// Decoding cannot choose a type for a non-empty interface; the empty
		// one holds the name as a string.
		reads = t.NumMethod() == 0
		return reads, true
	case reflect.Pointer:
		if !slices.Contains(pointers, t) {
			elemReads, elemWrites := jsonKeyAccess(t.Elem(), append(pointers, t))
			reads, writes = reads || elemReads, writes || elemWrites
		}
	}
	return reads, writes
}

// implementsText reports t or *t implementing iface, as encoding/json finds
// a text method on an addressable value's pointer.
func implementsText(t, iface reflect.Type) bool {
	ok := t.Implements(iface) || t.Kind() != reflect.Interface && reflect.PointerTo(t).Implements(iface)
	return ok
}

// JSONKey reads name, a member name as a decoder reads it, into a key of a
// map whose key type is s's type, as encoding/json reads one, and returns the
// key and its canonical text: the member name encoding/json writes for that
// key. The reference is the encoding/json of the Go that builds the program,
// built on encoding/json/v2; the rules per key type are tabled at
// https://github.com/ashtonian/pkg/blob/main/gowalker/docs/api.md#json-map-keys.
// ok is false when encoding/json reads no key from name or writes no name
// for the key it reads: for a type it refuses ([Shape.CheckJSONKey]), or a
// name such as "x" or "300" for an int8 key.
//
// A string kind is its own text; a name that still holds invalid UTF-8 is
// read as decoding replaces it, each invalid byte with U+FFFD. An integer
// kind reads base-10 text, leading zeros and, for a signed kind, a sign
// included, and writes the key without any of them. Built with Go 1.27 it
// also reads "null", as the key's zero; from Go 1.28 "null" is no key. Any
// other key type, a string or integer with AppendText, MarshalText or
// UnmarshalText included, is read and written by encoding/json itself,
// which allocates on each call. JSON methods play no part: encoding/json
// does not call them on a key.
func (s *Shape) JSONKey(name string) (key reflect.Value, canonical string, ok bool) {
	switch s.jsonKey {
	case jsonKeyRefused:
		return reflect.Value{}, "", false
	case jsonKeyString:
		if !utf8.ValidString(name) {
			// Each invalid byte decodes as one RuneError.
			name = string([]rune(name))
		}
		key = reflect.New(s.typ).Elem()
		key.SetString(name)
		return key, name, true
	case jsonKeySigned:
		key = reflect.New(s.typ).Elem()
		if jsonReadsNullIntegerKey && name == "null" {
			return key, "0", true
		}
		n, err := strconv.ParseInt(name, 10, 64)
		if err != nil || key.OverflowInt(n) {
			return reflect.Value{}, "", false
		}
		key.SetInt(n)
		canonical = strconv.FormatInt(n, 10)
		return key, canonical, true
	case jsonKeyUnsigned:
		key = reflect.New(s.typ).Elem()
		if jsonReadsNullIntegerKey && name == "null" {
			return key, "0", true
		}
		n, err := strconv.ParseUint(name, 10, 64)
		if err != nil || key.OverflowUint(n) {
			return reflect.Value{}, "", false
		}
		key.SetUint(n)
		canonical = strconv.FormatUint(n, 10)
		return key, canonical, true
	}
	key, canonical, ok = codecJSONKey(s.typ, name)
	return key, canonical, ok
}

// IsCanonicalJSONKey reports whether name, a member name as a decoder reads
// it, is the canonical text of the key it reads into: JSONKey reads a key
// from it and returns name as that key's text. So "7" is canonical for an
// int key and "07", "+7" and "null" are not. A decoder's name is unescaped,
// each byte of invalid UTF-8 replaced by U+FFFD, as jsontext.AppendUnquote
// and encoding/json give it, so every name is a string kind's canonical
// text and that rule reads nothing. A name that still holds invalid UTF-8
// is judged as decoding would replace it. For a string or integer kind
// without text methods it allocates nothing; it keeps no reference to name.
func (s *Shape) IsCanonicalJSONKey(name []byte) bool {
	switch s.jsonKey {
	case jsonKeyRefused:
		return false
	case jsonKeyString:
		return true
	case jsonKeySigned:
		negative := len(name) > 0 && name[0] == '-'
		digits := name
		if negative {
			digits = name[1:]
		}
		n, ok := canonicalDigits(digits)
		if !ok || negative && n == 0 {
			return false
		}
		limit := s.jsonKeyMax
		if negative {
			limit++
		}
		isCanonicalJSONKey := n <= limit
		return isCanonicalJSONKey
	case jsonKeyUnsigned:
		n, ok := canonicalDigits(name)
		isCanonicalJSONKey := ok && n <= s.jsonKeyMax
		return isCanonicalJSONKey
	}
	read := string(name)
	if !utf8.ValidString(read) {
		// Each invalid byte decodes as one RuneError.
		read = string([]rune(read))
	}
	_, canonical, ok := codecJSONKey(s.typ, read)
	isCanonicalJSONKey := ok && canonical == read
	return isCanonicalJSONKey
}

// canonicalDigits reads base-10 digits without a leading zero, or "0", and
// fails past the uint64 range.
func canonicalDigits(digits []byte) (uint64, bool) {
	if len(digits) == 0 || digits[0] == '0' && len(digits) > 1 {
		return 0, false
	}
	var n uint64
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		digit := uint64(c - '0')
		if n > (math.MaxUint64-digit)/10 {
			return 0, false
		}
		n = n*10 + digit
	}
	return n, true
}

// CheckJSONKey returns an error matching ErrKey when encoding/json refuses
// s's type as a map key: it reads no member name into a key of the type, or
// writes none for one. That is a type that is not comparable, a non-empty
// interface, a bool, complex, struct, array, channel or unsafe.Pointer kind
// without both UnmarshalText and an AppendText or MarshalText on its value,
// and a pointer
// to a refused type that lacks those methods itself. A nil result does not
// promise that every name reads: [Shape.JSONKey] decides each. The error
// names the type, never a name.
func (s *Shape) CheckJSONKey() error {
	if s.jsonKey != jsonKeyRefused {
		return nil
	}
	err := failure("json key", ErrKey, s.typ, emptyPath, -1, errJSONKeyRefused)
	return err
}

// codecJSONKey asks encoding/json for the key it reads name into and the
// name it writes for that key. The map's values are raw JSON, so no value
// codec runs.
func codecJSONKey(t reflect.Type, name string) (reflect.Value, string, bool) {
	raw, err := json.Marshal(map[string]any{name: nil})
	if err != nil {
		return reflect.Value{}, "", false
	}
	read := reflect.New(reflect.MapOf(t, reflect.TypeFor[json.RawMessage]()))
	failed := json.Unmarshal(raw, read.Interface()) != nil || read.Elem().Len() != 1
	if failed {
		return reflect.Value{}, "", false
	}
	key := read.Elem().MapKeys()[0]
	written, err := json.Marshal(read.Elem().Interface())
	if err != nil {
		return reflect.Value{}, "", false
	}
	var names map[string]json.RawMessage
	err = json.Unmarshal(written, &names)
	if err != nil || len(names) != 1 {
		return reflect.Value{}, "", false
	}
	for canonical := range names {
		return key, canonical, true
	}
	return reflect.Value{}, "", false
}

// jsonCodesItself reports t or *t having a method encoding/json calls to
// code a value of t: MarshalJSON, UnmarshalJSON, AppendText, MarshalText,
// UnmarshalText, or encoding/json/v2's MarshalJSONTo and UnmarshalJSONFrom
// (allMethodTypes in Go 1.27's encoding/json/v2). gowalker does not import
// encoding/json/v2, which Go leaves out under GOEXPERIMENT=nojsonv2, so the
// last two are matched by name and signature. t is not an interface.
func jsonCodesItself(t reflect.Type) bool {
	methods := [...]reflect.Type{
		reflect.TypeFor[json.Marshaler](),
		reflect.TypeFor[json.Unmarshaler](),
		reflect.TypeFor[encoding.TextAppender](),
		reflect.TypeFor[encoding.TextMarshaler](),
		reflect.TypeFor[encoding.TextUnmarshaler](),
	}
	for _, iface := range methods {
		if implementsText(t, iface) {
			return true
		}
	}
	ok := jsontextMethod(t, "MarshalJSONTo", "Encoder") || jsontextMethod(t, "UnmarshalJSONFrom", "Decoder")
	return ok
}

// jsontextMethod reports t or *t having the method name with
// encoding/json/v2's signature for it: func(*jsontext.<param>) error.
func jsontextMethod(t reflect.Type, name, param string) bool {
	for _, receiver := range [...]reflect.Type{t, reflect.PointerTo(t)} {
		method, ok := receiver.MethodByName(name)
		if !ok {
			continue
		}
		// A concrete type's method takes its receiver first.
		signature := method.Type
		matched := signature.NumIn() != 2 || signature.NumOut() != 1 || signature.Out(0) != reflect.TypeFor[error]()
		if matched {
			continue
		}
		arg := signature.In(1)
		matched = arg.Kind() == reflect.Pointer && arg.Elem().PkgPath() == "encoding/json/jsontext" && arg.Elem().Name() == param
		if matched {
			return true
		}
	}
	return false
}

// jsonDropsPrivateEmbed reports an unexported embedded struct, which tag
// names, that encoding/json drops: it cannot call a method through an
// unexported field, so it leaves out one whose struct type codes itself,
// or has IsZero under omitzero ("not exported for method calls" in Go
// 1.27's encoding/json/v2). An untagged one still promotes its fields.
func jsonDropsPrivateEmbed(sf reflect.StructField, tag string) bool {
	t := sf.Type
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
	}
	if jsonCodesItself(t) {
		return true
	}
	ok := jsonTagOption(tag, "omitzero") && implementsText(t, reflect.TypeFor[interface{ IsZero() bool }]())
	return ok
}
