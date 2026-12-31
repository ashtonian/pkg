package cbor

import (
	"encoding"
	"reflect"
	"slices"
	"strings"
)

type guardKind int

const (
	guardRefuse guardKind = iota // always read through the JSON document
	guardText
	guardUUID
	guardList
	guardMap
	guardStruct
)

// guard finds the items of a document that the library would store in a Go
// value without calling its UnmarshalText: an integer for an enumeration, or
// bytes of any length for an array. A nil guard finds none.
type guard struct {
	kind   guardKind
	elem   *guard
	fields []guardField
}

type guardField struct {
	name  string
	guard *guard
}

type guards map[reflect.Type]*guard

func (gs guards) of(t reflect.Type) *guard {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	made, ok := gs[t]
	if ok {
		return made
	}
	in := inspect(t, true)
	if !in.guarded {
		return nil
	}
	g := &guard{}
	gs[t] = g
	hasText := reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	switch {
	case hasText && isUUID(t):
		g.kind = guardUUID
	case hasText:
		g.kind = guardText
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		g.kind = guardList
		g.elem = gs.of(t.Elem())
	case t.Kind() == reflect.Map:
		g.kind = guardMap
		g.elem = gs.of(t.Elem())
	case t.Kind() == reflect.Struct:
		g.kind = guardStruct
		gs.addFields(g, t, map[reflect.Type]bool{})
	}
	return g
}

func (gs guards) addFields(g *guard, t reflect.Type, embedded map[reflect.Type]bool) {
	if embedded[t] {
		return
	}
	embedded[t] = true
	for field := range t.Fields() {
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		target := dereference(field.Type)
		isEmbedded := field.Anonymous && name == "" && target.Kind() == reflect.Struct
		if isEmbedded {
			gs.addFields(g, target, embedded)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		own := gs.of(field.Type)
		taken := slices.IndexFunc(g.fields, func(f guardField) bool {
			isSame := f.name == name
			return isSame
		})
		if taken < 0 {
			g.fields = append(g.fields, guardField{name: name, guard: own})
			continue
		}
		if g.fields[taken].guard != own {
			g.fields[taken].guard = &guard{kind: guardRefuse}
		}
	}
}

// admits reports whether the next item suits the guarded type, and moves past
// it. The rest of the document is not read after an item that does not.
func (g *guard) admits(c *cursor) bool {
	if g == nil {
		c.skip()
		return true
	}
	tag := uint64(0)
	item := c.head()
	for item.major == majorTag {
		tag = item.argument
		item = c.head()
	}
	if item.major == majorSimple {
		isNull := item.info == infoNull || item.info == infoUndefined
		return isNull
	}
	switch g.kind {
	case guardText:
		c.skipContent(item)
		isText := item.major == majorText
		return isText
	case guardUUID:
		c.skipContent(item)
		isNative := item.major == majorBytes && item.info != infoIndefinite && item.argument == 16 && tag == tagUUID
		isAdmitted := isNative || item.major == majorText
		return isAdmitted
	case guardList:
		isAdmitted := item.major == majorArray && g.admitsList(c, item)
		return isAdmitted
	case guardMap, guardStruct:
		isAdmitted := item.major == majorMap && g.admitsMap(c, item)
		return isAdmitted
	}
	return false
}

func (g *guard) admitsList(c *cursor, list head) bool {
	for c.next(&list) {
		if !g.elem.admits(c) {
			return false
		}
	}
	return true
}

func (g *guard) admitsMap(c *cursor, m head) bool {
	expected := 0
	for c.next(&m) {
		key := c.head()
		if key.major != majorText || key.info == infoIndefinite {
			return false
		}
		name := c.content(key)
		value := g.elem
		if g.kind == guardStruct {
			value, expected = g.field(name, expected)
		}
		if !value.admits(c) {
			return false
		}
	}
	return true
}

// field returns the guard of the named field, and the index of the field after
// it. Members mostly come in the order of the fields, so the search starts at
// the expected one.
func (g *guard) field(name []byte, expected int) (*guard, int) {
	for i := range g.fields {
		at := (expected + i) % len(g.fields)
		field := g.fields[at]
		following := at + 1
		if field.name == string(name) {
			return field.guard, following
		}
	}
	// Both decoders fall back to a name that differs only in case.
	for _, field := range g.fields {
		if field.guard != nil && strings.EqualFold(field.name, string(name)) {
			return field.guard, expected
		}
	}
	return nil, expected
}
