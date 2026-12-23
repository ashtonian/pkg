package config

import (
	"reflect"
)

// visit identifies a struct pointer, map or slice by its address and type; a
// struct and its first field share an address, so the type is part of it.
type visit struct {
	ptr uintptr
	typ reflect.Type
}

func visitOf(v reflect.Value) visit {
	mapped := visit{ptr: v.Pointer(), typ: v.Type()}
	return mapped
}

// site is where a value sits: the field name or map key a sensitive-name
// check reads, the description to print, and whether an enclosing tag or
// sensitive name already covers it.
type site struct {
	named     bool // its field name or map key looks like a credential's
	desc      string
	sensitive bool
	// keyed marks a map key: a dynamic name whose sensitivity covers
	// everything beneath it, structs included.
	keyed bool
	// beneathInterface marks a value an interface holds, or one beneath
	// it: its map entries are members (keypath.Path.Member), as CanonicalKey
	// spells them.
	beneathInterface bool
}
