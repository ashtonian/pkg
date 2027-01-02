package schema

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config/internal/decode"
)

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
