package decode

import (
	"encoding"
	"reflect"
	"sync"
)

// Shapes says what structs and maps are to a decode.
type Shapes interface {
	// Section is what keys set in a struct of type t.
	Section(t reflect.Type) Section
	// Entries is what struct v holds, each value by the key it has in a source.
	Entries(v reflect.Value) map[string]any
	// Whole reports a type whose value has no keys beneath it, whatever it
	// holds: bytes, a struct read from text, a map whose keys have no text.
	Whole(t reflect.Type) bool
	// EntryName is the text that names the entry of key k in a source's map.
	EntryName(k reflect.Value) string
}

// Section is a struct whose fields are set by key.
type Section struct {
	Fields []Field
	// Squashed is the pointers to structs whose fields are among Fields, each
	// before any it holds. They are allocated before a field is set.
	Squashed [][]int
	// Remain is the map that collects the keys of no field, or nil.
	Remain *Field
}

// Field is one field of a section.
type Field struct {
	Key   string
	Index []int // from the section, through the structs it squashes
	Type  reflect.Type
}

// Unmarshaler is a type that decodes itself. It is handed what the source
// holds.
type Unmarshaler interface {
	UnmarshalMapstructure(input any) error
}

// DecodesItself reports a type that is an [Unmarshaler] by its pointer.
func DecodesItself(t reflect.Type) bool {
	ok := reflect.PointerTo(t).Implements(unmarshalerType)
	return ok
}

//nolint:gochecknoglobals // immutable reflect types
var (
	unmarshalerType     = reflect.TypeFor[Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

type form uint8

const (
	formUnsupported form = iota
	formPointer
	formInterface
	formBool
	formInt
	formUint
	formFloat
	formComplex
	formString
	formList
	formArray
	formMap
	formStruct
	formFunc
)

// Plan is how a value of one type is set. It does not change once built, so
// decodes share it.
type Plan struct {
	plans *Plans
	typ   reflect.Type
	form  form

	decodesItself bool // by UnmarshalMapstructure
	readsText     bool // by UnmarshalText, or as a URL's or location's text

	elem *Plan // what a pointer, a list, an array or a map holds
	key  *Plan // a map's

	fields   []field
	squashed [][]int
	remain   *field

	// whole is a value no key names anything in: what fails in it fails at its
	// own key.
	whole        bool
	readsEntries bool // see ReadsEntries
}

type field struct {
	key   string
	index []int
	plan  *Plan
	// repeats marks a field with the key of one before it: squashing can give
	// a struct two, and a key sets both.
	repeats bool
}

// Plans holds the plan of each type decoded: one per type, so the program's
// types bound it.
type Plans struct {
	shapes Shapes
	byType sync.Map // reflect.Type → *Plan
}

func NewPlans(shapes Shapes) *Plans {
	ps := &Plans{shapes: shapes}
	return ps
}

// Of is the plan for type t.
func (ps *Plans) Of(t reflect.Type) *Plan {
	known, ok := ps.byType.Load(t)
	if ok {
		p := known.(*Plan)
		return p
	}
	b := builder{plans: ps, built: map[reflect.Type]*Plan{}}
	p := b.plan(t)
	// Published only once every plan it reaches is complete.
	for typ, built := range b.built {
		ps.byType.LoadOrStore(typ, built)
	}
	return p
}

// ReadsEntries reports a map one text can fill, as [ReadEntries] reads it: keys
// of a string kind, values that are not sections, and no decoding of its own.
func (p *Plan) ReadsEntries() bool { return p.readsEntries }

// builder builds the plans one type reaches. A type that holds itself meets
// its own plan in built.
type builder struct {
	plans *Plans
	built map[reflect.Type]*Plan
}

func (b builder) plan(t reflect.Type) *Plan {
	known, ok := b.plans.byType.Load(t)
	if ok {
		p := known.(*Plan)
		return p
	}
	p, ok := b.built[t]
	if ok {
		return p
	}
	p = &Plan{plans: b.plans, typ: t, form: formOf(t.Kind())}
	b.built[t] = p
	if p.form != formPointer && p.form != formInterface {
		p.decodesItself = DecodesItself(t)
		p.readsText = ReadsText(t)
		p.whole = b.plans.shapes.Whole(t)
	}
	switch p.form {
	case formPointer, formList, formArray:
		p.elem = b.plan(t.Elem())
	case formMap:
		p.key = b.plan(t.Key())
		p.elem = b.plan(t.Elem())
		p.readsEntries = p.key.form == formString && !p.elem.holdsSection() && !p.decodesItself && !p.readsText
	case formStruct:
		b.section(p)
	}
	return p
}

func (b builder) section(p *Plan) {
	s := b.plans.shapes.Section(p.typ)
	p.squashed = s.Squashed
	seen := make(map[string]bool, len(s.Fields))
	p.fields = make([]field, len(s.Fields))
	for i, f := range s.Fields {
		p.fields[i] = field{key: f.Key, index: f.Index, plan: b.plan(f.Type), repeats: seen[f.Key]}
		seen[f.Key] = true
	}
	if s.Remain != nil {
		p.remain = &field{index: s.Remain.Index, plan: b.plan(s.Remain.Type)}
	}
}

// holdsSection reports a struct set by its keys, or a pointer to one.
func (p *Plan) holdsSection() bool {
	t := p.typ
	for range maxPointers {
		kind := t.Kind()
		if kind != reflect.Pointer {
			break
		}
		t = t.Elem()
	}
	ok := t.Kind() == reflect.Struct && !ReadsText(t) && !DecodesItself(t)
	return ok
}

func formOf(k reflect.Kind) form {
	switch k {
	case reflect.Pointer:
		return formPointer
	case reflect.Interface:
		return formInterface
	case reflect.Bool:
		return formBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return formInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return formUint
	case reflect.Float32, reflect.Float64:
		return formFloat
	case reflect.Complex64, reflect.Complex128:
		return formComplex
	case reflect.String:
		return formString
	case reflect.Slice:
		return formList
	case reflect.Array:
		return formArray
	case reflect.Map:
		return formMap
	case reflect.Struct:
		return formStruct
	case reflect.Func:
		return formFunc
	}
	return formUnsupported
}
