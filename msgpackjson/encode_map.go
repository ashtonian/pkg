package msgpackjson

import (
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// mapMember is one member of a map as it stands in the buffer.
type mapMember struct {
	name       string
	start, end int
}

func byName(a, b mapMember) int {
	order := strings.Compare(a.name, b.name)
	return order
}

// sortMembers orders the members written since first by name, as JSON has
// them. A map is written in the order it iterates and sorted afterwards:
// moving bytes costs less than looking each name up again, and needs no copy
// of the map's values.
func (e *encoder) sortMembers(first int) {
	members := e.members[first:]
	sorted := slices.IsSortedFunc(members, byName)
	if !sorted {
		start := members[0].start
		e.scratch = append(e.scratch[:0], e.buf[start:]...)
		slices.SortFunc(members, byName)
		e.buf = e.buf[:start]
		for _, member := range members {
			e.buf = append(e.buf, e.scratch[member.start-start:member.end-start]...)
		}
	}
	clear(members)
	e.members = e.members[:first]
}

func (e *encoder) anyMap(members map[string]any) error {
	if members == nil {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.enter()
	if err != nil {
		return err
	}
	first := len(e.members)
	e.buf = appendMapHead(e.buf, len(members))
	for name, value := range members {
		start := len(e.buf)
		e.buf = appendString(e.buf, name)
		err = e.value(value)
		if err != nil {
			return err
		}
		e.members = append(e.members, mapMember{name: name, start: start, end: len(e.buf)})
	}
	e.sortMembers(first)
	e.depth--
	return nil
}

func (e *encoder) stringMap(members map[string]string) error {
	if members == nil {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.enter()
	if err != nil {
		return err
	}
	first := len(e.members)
	e.buf = appendMapHead(e.buf, len(members))
	for name, value := range members {
		start := len(e.buf)
		e.buf = appendString(e.buf, name)
		e.buf = appendString(e.buf, value)
		e.members = append(e.members, mapMember{name: name, start: start, end: len(e.buf)})
	}
	e.sortMembers(first)
	e.depth--
	return nil
}

func encodeAnyMap(e *encoder, v reflect.Value) error {
	members := asMap[map[string]any](v)
	err := e.anyMap(members)
	return err
}

func encodeStringMap(e *encoder, v reflect.Value) error {
	members := asMap[map[string]string](v)
	err := e.stringMap(members)
	return err
}

// asMap returns the map in v, whose type has M's underlying type. Converting
// a value that can be addressed would copy it, so its pointer is converted.
func asMap[M any](v reflect.Value) M {
	if v.CanAddr() {
		pointer, _ := reflect.TypeAssert[*M](v.Addr().Convert(reflect.TypeFor[*M]()))
		return *pointer
	}
	members, _ := reflect.TypeAssert[M](v.Convert(reflect.TypeFor[M]()))
	return members
}

func (b *encodeBuilder) mapping(t reflect.Type) encodeFunc {
	key, elem := t.Key(), t.Elem()
	hasStringKeys := key == reflect.TypeFor[string]()
	if hasStringKeys {
		switch elem {
		case reflect.TypeFor[any]():
			return encodeAnyMap
		case reflect.TypeFor[string]():
			return encodeStringMap
		}
	}
	var keyText func(reflect.Value) (string, error)
	zero := reflect.Zero(key)
	switch {
	case key.Kind() == reflect.String:
		keyText = stringKey
	case has[encoding.TextMarshaler](key):
		keyText = textKey
	case zero.CanInt():
		keyText = intKey
	case zero.CanUint():
		keyText = uintKey
	default:
		// encoding/json documents no text for these keys, but some releases
		// take a few of them all the same.
		return encodeThroughJSON
	}
	encoder := &mapEncoder{keyText: keyText, elem: b.plan(elem, false), byAddress: addressMatters(elem)}
	encoder.entries.New = func() any {
		entry := &mapEntry{key: reflect.New(key).Elem(), value: reflect.New(elem).Elem()}
		return entry
	}
	encode := encoder.encode
	return encode
}

// mapEncoder writes the maps of one type.
type mapEncoder struct {
	keyText func(reflect.Value) (string, error)
	elem    *encodePlan
	// byAddress says that an element is written differently where it can be
	// addressed, which a map's elements cannot be.
	byAddress bool
	entries   sync.Pool // of *mapEntry
}

// mapEntry is where a map's entries are copied one after the other, which
// saves an allocation for each.
type mapEntry struct {
	key, value reflect.Value
}

func (m *mapEncoder) encode(e *encoder, v reflect.Value) error {
	if v.IsNil() {
		e.buf = append(e.buf, codeNil)
		return nil
	}
	err := e.enter()
	if err != nil {
		return err
	}
	entry := m.entries.Get().(*mapEntry)
	first := len(e.members)
	e.buf = appendMapHead(e.buf, v.Len())
	for iterator := v.MapRange(); iterator.Next(); {
		entry.key.SetIterKey(iterator)
		name, err := m.keyText(entry.key)
		if err != nil {
			return err
		}
		start := len(e.buf)
		e.buf = appendString(e.buf, name)
		value := entry.value
		if m.byAddress {
			value = iterator.Value()
		} else {
			value.SetIterValue(iterator)
		}
		err = m.elem.encode(e, value)
		if err != nil {
			return err
		}
		e.members = append(e.members, mapMember{name: name, start: start, end: len(e.buf)})
	}
	// The pool must not keep what the map holds.
	entry.key.SetZero()
	entry.value.SetZero()
	m.entries.Put(entry)
	e.sortMembers(first)
	e.depth--
	return nil
}

// addressMatters reports whether a t that can be addressed is written
// differently from one that can't: it, or a value inside it, has a marshal
// method on its pointer alone.
func addressMatters(t reflect.Type) bool {
	pointer := reflect.PointerTo(t)
	for _, method := range []string{"MarshalJSON", "MarshalJSONTo", "MarshalText", "AppendText"} {
		_, onPointer := pointer.MethodByName(method)
		_, onValue := t.MethodByName(method)
		if onPointer && !onValue {
			return true
		}
	}
	kind := t.Kind()
	switch kind {
	case reflect.Array:
		matters := addressMatters(t.Elem())
		return matters
	case reflect.Struct:
		for field := range t.Fields() {
			if addressMatters(field.Type) {
				return true
			}
		}
	}
	return false
}

func stringKey(key reflect.Value) (string, error) {
	name := key.String()
	return name, nil
}

func intKey(key reflect.Value) (string, error) {
	name := strconv.FormatInt(key.Int(), 10)
	return name, nil
}

func uintKey(key reflect.Value) (string, error) {
	name := strconv.FormatUint(key.Uint(), 10)
	return name, nil
}

func textKey(key reflect.Value) (string, error) {
	isNilPointer := key.Kind() == reflect.Pointer && key.IsNil()
	if isNilPointer {
		return "", nil
	}
	marshaler, ok := reflect.TypeAssert[encoding.TextMarshaler](key)
	if !ok {
		return "", nil
	}
	text, err := marshaler.MarshalText()
	if err != nil {
		err = &json.MarshalerError{Type: key.Type(), Err: err}
		return "", err
	}
	name := string(text)
	return name, nil
}
