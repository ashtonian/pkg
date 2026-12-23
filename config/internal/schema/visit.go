package schema

import (
	"reflect"
)

// Visit identifies a struct pointer, map or slice by its address and type; a
// struct and its first field share an address, so the type is part of it.
type Visit struct {
	Ptr  uintptr
	Type reflect.Type
}

func VisitOf(v reflect.Value) Visit {
	mapped := Visit{Ptr: v.Pointer(), Type: v.Type()}
	return mapped
}

// Site is where a value sits: the field name or map key a sensitive-name
// check reads, the description to print, and whether an enclosing tag or
// sensitive name already covers it.
type Site struct {
	Named     bool // its field name or map key looks like a credential's
	Desc      string
	Sensitive bool
	// Keyed marks a map key: a dynamic name whose sensitivity covers
	// everything beneath it, structs included.
	Keyed bool
	// BeneathInterface marks a value an interface holds, or one beneath
	// it: its map entries are members (keypath.Path.Member), as CanonicalKey
	// spells them.
	BeneathInterface bool
}
