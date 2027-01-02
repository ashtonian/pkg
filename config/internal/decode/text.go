package decode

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
	URLType           = reflect.TypeFor[url.URL]()
	LocationType      = reflect.TypeFor[time.Location]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

func IsStdText(t reflect.Type) bool {
	ok := t == URLType || t == LocationType
	return ok
}

// ReadsText reports a type a load sets from a string whole: one whose pointer
// is a TextUnmarshaler, a url.URL or a time.Location.
func ReadsText(t reflect.Type) bool {
	ok := IsStdText(t) || reflect.PointerTo(t).Implements(textUnmarshalerType)
	return ok
}

// MarshalsText reports a type [TextOf] has text for: one that is, or whose
// pointer is, a TextMarshaler, a url.URL or a time.Location. Only a type with
// methods can be, so a parser's scalars are never boxed to ask.
func MarshalsText(t reflect.Type) bool {
	if IsStdText(t) || t.Implements(textMarshalerType) {
		return true
	}
	ok := t.Kind() != reflect.Interface && reflect.PointerTo(t).Implements(textMarshalerType)
	return ok
}

// TextOf is the text a load reads v back from: what its MarshalText writes,
// or a url.URL's or a time.Location's own. ok is false for a value with none.
func TextOf(v reflect.Value) (text string, ok bool, err error) {
	t := v.Type()
	if IsStdText(t) {
		text = Addressed(v).(fmt.Stringer).String()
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
	if pointerTo.Implements(textMarshalerType) {
		// Map values are not addressable; use a copy for pointer-receiver methods.
		p := reflect.New(v.Type())
		p.Elem().Set(deepcopy.Value(v))
		marshaler := p.Interface().(encoding.TextMarshaler)
		return marshaler, true
	}
	return nil, false
}

// Detach is a copy of v with no address, so that holding it keeps nothing
// around v alive. time.Local reads the host's zone on first use, and a copy
// made before that would be UTC, so a location is used once first.
func Detach(v reflect.Value) reflect.Value {
	t := v.Type()
	if t == LocationType {
		_ = Addressed(v).(*time.Location).String()
	}
	detached := reflect.ValueOf(v.Interface())
	return detached
}

// Addressed is a pointer to v, or to a copy of a v that has no address.
// time.Local gives its name and offsets only through its own.
func Addressed(v reflect.Value) any {
	if v.CanAddr() {
		p := v.Addr().Interface()
		return p
	}
	made := reflect.New(v.Type())
	made.Elem().Set(v)
	p := made.Interface()
	return p
}

// errURL replaces url.Parse's error, which quotes its input: a URL can carry
// a password, and one that does not parse gives no telling where.
var errURL = errors.New("is not a URL (its text may hold a password and is not shown)")

// readText sets dst, of a type that reads text, from text. An empty string is
// no URL or location, so it is the zero one.
func readText(text string, dst reflect.Value) error {
	t := dst.Type()
	switch {
	case IsStdText(t) && text == "":
		dst.SetZero()
		return nil
	case t == URLType:
		u, err := url.Parse(text)
		if err != nil {
			return errURL
		}
		dst.Set(reflect.ValueOf(u).Elem())
		return nil
	case t == LocationType:
		loc, err := time.LoadLocation(text)
		if err != nil {
			return err
		}
		location := Detach(reflect.ValueOf(loc).Elem())
		dst.Set(location)
		return nil
	}
	// Read into a new value, so text that replaces a value leaves nothing of
	// it, and text that fails leaves it alone.
	made := reflect.New(t)
	err := made.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(text))
	if err != nil {
		return err
	}
	dst.Set(made.Elem())
	return nil
}

// ListElements is the elements a list keeps of parts (see
// config.ListElements).
func ListElements(parts []string) []string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitText is the elements of a list text holds, separated by commas. Empty
// text is no elements.
func splitText(text string) []string {
	if text == "" {
		return []string{}
	}
	elements := ListElements(strings.Split(text, ","))
	return elements
}

// readEntries reads comma-separated key=value entries, a value running to the
// next comma and keeping any "=" after the first. Entries are list elements
// (see [ListElements]): "team=core, tier=1," is two. An empty string is an
// empty map. Errors name an entry by position, never by its text, which may
// hold a credential.
func readEntries(text string) (map[string]any, error) {
	entries := map[string]any{}
	for i, entry := range splitText(text) {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			err := fmt.Errorf("map entry %d is not key=value", i+1)
			return nil, err
		}
		_, repeated := entries[key]
		if repeated {
			err := fmt.Errorf("map entry %d repeats a key", i+1)
			return nil, err
		}
		entries[key] = value
	}
	return entries, nil
}
