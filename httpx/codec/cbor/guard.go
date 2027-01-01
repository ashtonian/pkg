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
	guardInteger // JSON has it in quotes
	guardAny     // a whole float must not become an integer
	guardBytes   // embedded JSON is not the bytes
)

// guard says where a document needs care that depends on the Go type it is read
// into. A nil guard asks for none.
//
//   - The library would store an item without calling the type's UnmarshalText:
//     an integer for an enumeration, or bytes of any length for an array.
//   - It would store the nil UUID too, which a type with a text of its own for
//     its zero value may refuse.
//   - encoding/json wants quotes around an integer with the string option.
//
// With [WithGoPeers] there are two more:
//
//   - An interface has to tell 2.0 from 2, which JSON writes alike.
//   - The library would store the text of embedded JSON in a byte slice.
type guard struct {
	kind    guardKind
	ownZero bool // a UUID type that may refuse the nil UUID
	elem    *guard
	fields  []guardField
}

type guardField struct {
	name   string
	guard  *guard
	depth  int // how many embedded structs it is in
	tagged bool
}

// guards makes the guards of types.
type guards struct {
	made    map[reflect.Type]*guard
	goPeers bool
}

func newGuards(goPeers bool) guards {
	gs := guards{made: map[reflect.Type]*guard{}, goPeers: goPeers}
	return gs
}

func (gs guards) of(t reflect.Type) *guard {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	made, ok := gs.made[t]
	if ok {
		return made
	}
	in := inspect(t, true)
	isPeers := gs.goPeers && (in.interfaces || in.bytes)
	if !in.guarded && !in.needs.quoted && !isPeers {
		return nil
	}
	g := &guard{}
	gs.made[t] = g
	hasText := reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
	switch {
	case hasText && isUUID(t):
		g.kind = guardUUID
		g.ownZero = hasOwnZero(t)
	case hasText:
		g.kind = guardText
	case t.Kind() == reflect.Interface:
		g.kind = guardAny
	case isBytes(t):
		g.kind = guardBytes
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		g.kind = guardList
		g.elem = gs.of(t.Elem())
	case t.Kind() == reflect.Map:
		g.kind = guardMap
		g.elem = gs.of(t.Elem())
	case t.Kind() == reflect.Struct:
		g.kind = guardStruct
		gs.addFields(g, t)
	}
	return g
}

// addFields adds the fields of t, and of the structs it embeds level by level,
// as encoding/json explores them.
func (gs guards) addFields(g *guard, t reflect.Type) {
	seen := map[reflect.Type]bool{t: true}
	level := []reflect.Type{t}
	for depth := 0; len(level) > 0; depth++ {
		var next []reflect.Type
		for _, owner := range level {
			for field := range owner.Fields() {
				tag := field.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, options, _ := strings.Cut(tag, ",")
				target := dereference(field.Type)
				isStruct := name == "" && target.Kind() == reflect.Struct
				// Go 1.27 reads the embed option and Go 1.26 does not, so such
				// a field is found both ways.
				isOption := slices.Contains(strings.Split(options, ","), "embed")
				isEmbedded := isStruct && (field.Anonymous || isOption)
				if isEmbedded && !seen[target] {
					seen[target] = true
					next = append(next, target)
				}
				if isStruct && field.Anonymous || !field.IsExported() {
					continue
				}
				added := guardField{name: name, guard: gs.of(field.Type), depth: depth, tagged: name != ""}
				if !added.tagged {
					added.name = field.Name
				}
				isQuoted := slices.Contains(strings.Split(options, ","), "string") && isPlainInteger(field.Type)
				if isQuoted {
					added.guard = &guard{kind: guardInteger}
				}
				g.add(added)
			}
		}
		level = next
	}
}

// add keeps the field encoding/json would choose for a name: the shallowest,
// then the one with a tag. Fields come in the order of their depth.
func (g *guard) add(field guardField) {
	taken := slices.IndexFunc(g.fields, func(f guardField) bool {
		isSame := f.name == field.name
		return isSame
	})
	if taken < 0 {
		g.fields = append(g.fields, field)
		return
	}
	known := &g.fields[taken]
	switch {
	case known.depth < field.depth || known.tagged && !field.tagged:
	case field.tagged && !known.tagged:
		*known = field
	case known.guard != field.guard:
		known.guard = &guard{kind: guardRefuse}
	}
}

// element returns the guard of what a list or map holds.
func (g *guard) element(kind guardKind) *guard {
	if g != nil && g.kind == guardAny {
		return g
	}
	if g == nil || g.kind != kind {
		return nil
	}
	return g.elem
}

// admits reports whether the next item suits the guarded type, and moves past
// it. The rest of the document is not read after an item that does not.
func (g *guard) admits(c *cursor) bool {
	if g == nil || g.kind == guardAny {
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
	case guardInteger:
		c.skipContent(item)
		return true
	case guardBytes:
		c.skipContent(item)
		isNative := tag != tagEmbeddedJSON
		return isNative
	case guardUUID:
		if item.major == majorText {
			c.skipContent(item)
			return true
		}
		isNative := item.major == majorBytes && item.info != infoIndefinite && item.argument == 16 && tag == tagUUID
		if !isNative {
			return false
		}
		id := c.content(item)
		isAdmitted := !g.ownZero || !isZero(id)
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
