package schema

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config/internal/decode"
)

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
	if !decode.IsStdText(target) {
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
	if target == decode.LocationType {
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
	case reflect.PointerTo(decode.LocationType):
		to.Set(from)
		return nil, nil
	case decode.LocationType:
		to.Set(decode.Detach(from.Elem()))
		return nil, nil
	}
	return data, nil
}

// DisplayText is v's text for a reader: what %v prints, except that a url.URL
// or a time.Location, alone or in a list, is its text. %v shows the fields of
// one held by value.
func DisplayText(v reflect.Value) string {
	switch {
	case decode.IsStdText(v.Type()):
		text, _, _ := decode.TextOf(v)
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
	ok := decode.IsStdText(t)
	return ok
}

// SameWhole reports whether a and b, two values of one type compared whole,
// are equal: by reflect.DeepEqual, or for a location by its name and the
// offsets it gives in a January and a July. A location also holds the lookup
// it last cached, so DeepEqual tells apart one zone loaded before and after a
// clock change.
func SameWhole(a, b reflect.Value) bool {
	matched := a.Type() == decode.LocationType && b.Type() == decode.LocationType
	if matched {
		same := sameLocation(a, b)
		return same
	}
	same := reflect.DeepEqual(a.Interface(), b.Interface())
	return same
}

func sameLocation(a, b reflect.Value) bool {
	la, lb := decode.Addressed(a).(*time.Location), decode.Addressed(b).(*time.Location)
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
