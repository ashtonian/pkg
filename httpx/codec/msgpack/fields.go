package msgpack

import (
	"cmp"
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"unicode"
)

type zeroer interface{ IsZero() bool }

// has reports whether t's method set includes the interface Methods.
func has[Methods any](t reflect.Type) bool {
	implements := t.Implements(reflect.TypeFor[Methods]())
	return implements
}

// addressedHas is has for a value of t that can be addressed, which has the
// pointer's methods too.
func addressedHas[Methods any](t reflect.Type) bool {
	implements := has[Methods](reflect.PointerTo(t))
	return implements
}

// structField is one member encoding/json gives a struct.
type structField struct {
	name      string
	tagged    bool
	index     []int
	typ       reflect.Type
	omitEmpty bool
	omitZero  bool
	quoted    bool
}

// structFields returns the members encoding/json gives struct type t, in the
// order it writes them. ok is false when a tag means something different from
// one Go release to the next; only the encoding/json of the running program
// can then say what the members are.
func structFields(t reflect.Type) (fields []structField, ok bool) {
	fields, ok = selectFields(t, make(map[reflect.Type]bool))
	return fields, ok
}

// selectFields is structFields for a type found inside those in enclosing.
func selectFields(t reflect.Type, enclosing map[reflect.Type]bool) (fields []structField, ok bool) {
	enclosing[t] = true
	type embedded struct {
		typ     reflect.Type
		index   []int
		descend bool
	}
	queue := []embedded{{typ: t, descend: true}}
	seen := map[reflect.Type]bool{t: true}
	for len(queue) > 0 {
		outer := queue[0]
		queue = queue[1:]
		for i := range outer.typ.NumField() {
			field := outer.typ.Field(i)
			tag := field.Tag.Get("json")
			if tag == "-" {
				continue
			}
			elem := field.Type
			isPlainPointer := elem.Kind() == reflect.Pointer && elem.Name() == ""
			if isPlainPointer {
				elem = elem.Elem()
			}
			isStruct := elem.Kind() == reflect.Struct
			if !field.IsExported() && (!field.Anonymous || !isStruct) {
				continue
			}
			name, options, _ := strings.Cut(tag, ",")
			if !portableTag(name, options) {
				return nil, false
			}
			index := append(slices.Clone(outer.index), i)
			if field.Anonymous && name == "" && isStruct {
				if outer.descend {
					queue = append(queue, embedded{typ: elem, index: index, descend: !seen[elem]})
				}
				seen[elem] = true
				continue
			}
			selected := structField{name: name, tagged: name != "", index: index, typ: field.Type}
			if name == "" {
				selected.name = field.Name
			}
			for option := range strings.SplitSeq(options, ",") {
				switch option {
				case "omitempty":
					selected.omitEmpty = true
				case "omitzero":
					selected.omitZero = true
				case "string":
					selected.quoted = isScalar(elem.Kind())
				}
			}
			if !field.IsExported() {
				if hasMethods(elem, selected.omitZero) {
					continue // reflection cannot call a method through an unexported field
				}
				// Nor can it hand the field to encoding/json on its own.
				if !enclosing[elem] {
					_, ok = selectFields(elem, enclosing)
					if !ok {
						return nil, false
					}
				}
			}
			fields = append(fields, selected)
		}
	}
	fields = dominantFields(fields)
	return fields, true
}

// portableTag reports whether every Go release this module supports reads a
// json tag the same way. Go 1.27 takes names that earlier releases ignore,
// and added the embed, case and format options.
func portableTag(name, options string) bool {
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", r) {
			return false
		}
	}
	for option := range strings.SplitSeq(options, ",") {
		if option == "embed" || strings.HasPrefix(option, "case") || strings.HasPrefix(option, "format") {
			return false
		}
	}
	return true
}

func isScalar(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	}
	return false
}

// hasMethods reports whether reading or writing a t calls any method of it.
func hasMethods(t reflect.Type, omitZero bool) bool {
	found := hasMarshalMethods(t) || addressedHas[membersLister](t) ||
		addressedHas[json.Unmarshaler](t) || addressedHas[encoding.TextUnmarshaler](t) || hasUnmarshalJSONFrom(t) ||
		(omitZero && addressedHas[zeroer](t))
	return found
}

// hasMarshalJSONTo reports whether t or *t has the streaming method
// encoding/json calls from Go 1.27 on. Its argument type can't be named
// while the module supports Go 1.26, so the method is matched by shape.
func hasMarshalJSONTo(t reflect.Type) bool {
	method, ok := reflect.PointerTo(t).MethodByName("MarshalJSONTo")
	matched := ok && isStreamMethod(method, "*jsontext.Encoder")
	return matched
}

// hasUnmarshalJSONFrom is hasMarshalJSONTo for the decoding method.
func hasUnmarshalJSONFrom(t reflect.Type) bool {
	method, ok := reflect.PointerTo(t).MethodByName("UnmarshalJSONFrom")
	matched := ok && isStreamMethod(method, "*jsontext.Decoder")
	return matched
}

func isStreamMethod(method reflect.Method, argument string) bool {
	signature := method.Type // the receiver is its first argument
	matched := signature.NumIn() == 2 && signature.In(1).String() == argument &&
		signature.NumOut() == 1 && signature.Out(0) == reflect.TypeFor[error]()
	return matched
}

// dominantFields keeps, of the fields that share a name, the one Go's
// embedding rules promote with a tagged name winning a tie, or none when
// the tie stands. fields arrive shallowest first.
func dominantFields(fields []structField) []structField {
	slices.SortStableFunc(fields, func(a, b structField) int {
		order := cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(len(a.index), len(b.index)))
		if order == 0 && a.tagged != b.tagged {
			order = 1
			if a.tagged {
				order = -1
			}
		}
		return order
	})
	dominant := fields[:0]
	for i := 0; i < len(fields); {
		first := fields[i]
		next := i + 1
		tied := next < len(fields) && fields[next].name == first.name &&
			len(fields[next].index) == len(first.index) && fields[next].tagged == first.tagged
		for next < len(fields) && fields[next].name == first.name {
			next++
		}
		if !tied {
			dominant = append(dominant, first)
		}
		i = next
	}
	slices.SortFunc(dominant, func(a, b structField) int {
		order := slices.Compare(a.index, b.index)
		return order
	})
	return dominant
}

// fieldAt returns the field at index in struct v, or false when a nil
// embedded pointer is in the way.
func fieldAt(v reflect.Value, index []int) (reflect.Value, bool) {
	last := len(index) - 1
	for _, position := range index[:last] {
		v = v.Field(position)
		isPointer := v.Kind() == reflect.Pointer
		if !isPointer {
			continue
		}
		if v.IsNil() {
			return reflect.Value{}, false
		}
		v = v.Elem()
	}
	field := v.Field(index[last])
	return field, true
}

// omits returns the test for a field its options leave out of the document,
// or nil when the field is always written.
func (f *structField) omits() func(reflect.Value) bool {
	zero := isZeroFunc(f.typ)
	switch {
	case f.omitEmpty && f.omitZero:
		either := func(v reflect.Value) bool {
			omitted := isEmpty(v) || zero(v)
			return omitted
		}
		return either
	case f.omitEmpty:
		return isEmpty
	case f.omitZero:
		return zero
	}
	return nil
}

func isEmpty(v reflect.Value) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		empty := v.Len() == 0
		return empty
	}
	canBeEmpty := isScalar(kind) || kind == reflect.Interface || kind == reflect.Pointer
	empty := canBeEmpty && v.IsZero()
	return empty
}

// isZeroFunc returns encoding/json's omitzero test for t: the type's own
// IsZero method where it has one.
func isZeroFunc(t reflect.Type) func(reflect.Value) bool {
	canBeNil := t.Kind() == reflect.Interface || t.Kind() == reflect.Pointer
	switch {
	case has[zeroer](t) && canBeNil:
		return isNilOrZero
	case addressedHas[zeroer](t):
		return isZeroByMethod
	}
	isZero := reflect.Value.IsZero
	return isZero
}

func isZeroByMethod(v reflect.Value) bool {
	value, ok := methodsOf[zeroer](addressable(v))
	zero := ok && value.IsZero()
	return zero
}

// isNilOrZero doesn't call the method of a nil pointer, which need not expect
// one, whether v is the pointer or an interface that holds it.
func isNilOrZero(v reflect.Value) bool {
	if v.IsNil() {
		return true
	}
	held := v.Elem()
	holdsNil := v.Kind() == reflect.Interface && held.Kind() == reflect.Pointer && held.IsNil()
	if holdsNil {
		return true
	}
	value, ok := reflect.TypeAssert[zeroer](v)
	zero := ok && value.IsZero()
	return zero
}

// addressable returns v, or a copy of it that can be addressed.
func addressable(v reflect.Value) reflect.Value {
	if v.CanAddr() {
		return v
	}
	boxed := reflect.New(v.Type()).Elem()
	boxed.Set(v)
	return boxed
}
