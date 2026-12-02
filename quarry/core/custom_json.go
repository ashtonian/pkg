package core

import (
	"reflect"

	"github.com/ashtonian/pkg/quarry/internal/shapes"
)

// CustomJSON reports a type that encodes or decodes itself as JSON: it has
// encoding/json's MarshalJSON or UnmarshalJSON, or encoding/json/v2's
// MarshalJSONTo or UnmarshalJSONFrom, which encoding/json honours too, on
// its value or its pointer. Its JSON need not follow its Go fields, so what
// a document of it holds is the type's own business. A nil type is false.
func CustomJSON(t reflect.Type) bool {
	unmarshalers := shapes.JSONUnmarshalers()
	customJSON := MarshalsJSON(t) || implementsOnValueOrPointer(t, unmarshalers[:]...)
	return customJSON
}

// MarshalsJSON reports a type that encodes itself as JSON: CustomJSON's
// marshaling half, MarshalJSON or MarshalJSONTo on its value or its
// pointer. A nil type is false.
func MarshalsJSON(t reflect.Type) bool {
	marshalers := shapes.JSONMarshalers()
	marshalsJSON := implementsOnValueOrPointer(t, marshalers[:]...)
	return marshalsJSON
}

// implementsOnValueOrPointer reports t or *t implementing one of ifaces, as
// encoding/json looks for a method on an addressable value's pointer.
func implementsOnValueOrPointer(t reflect.Type, ifaces ...reflect.Type) bool {
	if t == nil {
		return false
	}
	for _, iface := range ifaces {
		matched := t.Implements(iface) || reflect.PointerTo(t).Implements(iface)
		if matched {
			return true
		}
	}
	return false
}
