package schema

import (
	"encoding"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
)

// url.URL and time.Location each have a text form, but implement neither
// encoding.TextUnmarshaler nor TextMarshaler. config reads and writes theirs
// itself, so a field of either is one value, as a netip.Addr is. The list is
// these two: a type of your own implements the interfaces.

//nolint:gochecknoglobals // immutable reflect types
var (
	URLType          = reflect.TypeFor[url.URL]()
	LocationType     = reflect.TypeFor[time.Location]()
	locationPointer  = reflect.TypeFor[*time.Location]()
	textMarshalerTyp = reflect.TypeFor[encoding.TextMarshaler]()
)

func stdText(t reflect.Type) bool {
	ok := t == URLType || t == LocationType
	return ok
}

// ReadsText reports a type a load sets from a string whole: one whose pointer
// is a TextUnmarshaler, a url.URL or a time.Location.
func ReadsText(t reflect.Type) bool {
	ok := stdText(t) || reflect.PointerTo(t).Implements(textUnmarshaler)
	return ok
}

// MarshalsText reports a type [TextOf] has text for: one that is, or whose
// pointer is, a TextMarshaler, a url.URL or a time.Location. Only a type with
// methods can be, so a parser's scalars are never boxed to ask.
func MarshalsText(t reflect.Type) bool {
	if stdText(t) || t.Implements(textMarshalerTyp) {
		return true
	}
	ok := t.Kind() != reflect.Interface && reflect.PointerTo(t).Implements(textMarshalerTyp)
	return ok
}

// errURL replaces url.Parse's error, which quotes its input: a URL can carry
// a password, and one that does not parse gives no telling where.
var errURL = errors.New("is not a URL (its text may hold a password and is not shown)")

// readStdText reads a string bound for a url.URL or a time.Location, or for a
// pointer to one. An empty string is no value: nil for a pointer, otherwise
// the zero URL or location. Anything else but a typed value is refused:
// mapstructure would fill a url.URL's fields from a map, and one that sets
// the path alone would lose the rest of the URL beneath it.
func readStdText(from, to reflect.Type, data any) (any, error) {
	target := to
	isPointer := to.Kind() == reflect.Pointer
	if isPointer {
		target = to.Elem()
	}
	if !stdText(target) {
		return data, nil
	}
	kind := from.Kind()
	switch kind {
	case reflect.Struct, reflect.Pointer:
		return data, nil
	case reflect.String:
	default:
		err := fmt.Errorf("expected text, got %q", kind)
		return nil, err
	}
	text := reflect.ValueOf(data).String()
	if text == "" {
		none := reflect.Zero(to).Interface()
		return none, nil
	}
	if target == LocationType {
		loc, err := time.LoadLocation(text)
		return loc, err
	}
	u, err := url.Parse(text)
	if err != nil {
		return nil, errURL
	}
	return u, nil
}

// setLocation sets a time.Location, or a pointer to one, from the pointer
// from, and stops the decode there. A pointer is set to the same location:
// time.Local and time.UTC are known by their pointers, and mapstructure would
// make a copy.
func setLocation(from, to reflect.Value) (any, error) {
	if !from.IsValid() {
		return nil, nil // an earlier hook set the value
	}
	data := from.Interface()
	loc, ok := data.(*time.Location)
	matched := ok && loc != nil && to.CanSet()
	if !matched {
		return data, nil
	}
	target := to.Type()
	switch target {
	case locationPointer:
		to.Set(from)
		return nil, nil
	case LocationType:
		to.Set(Detach(from.Elem()))
		return nil, nil
	}
	return data, nil
}

// Detach is a copy of v with no address, so that holding it keeps nothing
// around v alive. time.Local reads the host's zone on first use, and a copy
// made before that would be UTC, so a location is used once first.
func Detach(v reflect.Value) reflect.Value {
	t := v.Type()
	if t == LocationType {
		_ = addressed(v).(*time.Location).String()
	}
	detached := reflect.ValueOf(v.Interface())
	return detached
}

// addressed is a pointer to v, or to a copy of a v that has no address.
// time.Local gives its name and offsets only through its own.
func addressed(v reflect.Value) any {
	if v.CanAddr() {
		p := v.Addr().Interface()
		return p
	}
	made := reflect.New(v.Type())
	made.Elem().Set(v)
	p := made.Interface()
	return p
}

// TextOf is the text a load reads v back from: what its MarshalText writes,
// or a url.URL's or a time.Location's own. ok is false for a value with none.
func TextOf(v reflect.Value) (text string, ok bool, err error) {
	t := v.Type()
	if stdText(t) {
		text = addressed(v).(fmt.Stringer).String()
		return text, true, nil
	}
	m, ok := textMarshaler(v)
	if !ok {
		return "", false, nil
	}
	b, err := m.MarshalText()
	text = string(b)
	return text, true, err
}

func textMarshaler(v reflect.Value) (encoding.TextMarshaler, bool) {
	m, ok := v.Interface().(encoding.TextMarshaler)
	if ok {
		return m, true
	}
	pointerTo := reflect.PointerTo(v.Type())
	if pointerTo.Implements(textMarshalerTyp) {
		// Map values are not addressable; use a copy for pointer-receiver methods.
		p := reflect.New(v.Type())
		p.Elem().Set(deepcopy.Value(v))
		marshaler := p.Interface().(encoding.TextMarshaler)
		return marshaler, true
	}
	return nil, false
}

// DisplayText is v's text for a reader: what %v prints, except that a url.URL
// or a time.Location, alone or in a list, is its text. %v shows the fields of
// one held by value.
func DisplayText(v reflect.Value) string {
	switch {
	case stdText(v.Type()):
		text, _, _ := TextOf(v)
		return text
	case IsList(v) && listsStdText(v.Type()):
		items := make([]string, v.Len())
		for i := range items {
			items[i] = DisplayText(DerefValue(v.Index(i)))
		}
		text := "[" + strings.Join(items, " ") + "]"
		return text
	}
	text := fmt.Sprintf("%v", v.Interface())
	return text
}

// listsStdText reports a list, or a list of lists, of URLs or locations.
func listsStdText(t reflect.Type) bool {
	for range maxPointerDepth {
		kind := t.Kind()
		if kind != reflect.Slice && kind != reflect.Array {
			break
		}
		t = DerefType(t.Elem())
	}
	ok := stdText(t)
	return ok
}

// SameWhole reports whether a and b, two values of one type compared whole,
// are equal: by reflect.DeepEqual, or for a location by its name and the
// offsets it gives in a January and a July. A location also holds the lookup
// it last cached, so DeepEqual tells apart one zone loaded before and after a
// clock change.
func SameWhole(a, b reflect.Value) bool {
	matched := a.Type() == LocationType && b.Type() == LocationType
	if matched {
		same := sameLocation(a, b)
		return same
	}
	same := reflect.DeepEqual(a.Interface(), b.Interface())
	return same
}

func sameLocation(a, b reflect.Value) bool {
	la, lb := addressed(a).(*time.Location), addressed(b).(*time.Location)
	nameA, nameB := la.String(), lb.String()
	if nameA != nameB {
		return false
	}
	for _, month := range []time.Month{time.January, time.July} {
		at := time.Date(2000, month, 1, 0, 0, 0, 0, time.UTC)
		_, offsetA := at.In(la).Zone()
		_, offsetB := at.In(lb).Zone()
		if offsetA != offsetB {
			return false
		}
	}
	return true
}
