package defaults

import (
	"reflect"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// Elements applies the defaults of a map's or slice's element struct
// to every entry the merged tree holds, below whatever the sources set: an
// entry features["audit"] gets features["audit"].limit = "50" from `Limit int
// default:"50"` unless a source set it, and what the element type's
// Defaulters set above its tags. The defaults of keys outside maps and
// slices are loaded as the lowest sources instead; entries exist only once a
// source names them, so their defaults are filled here, after every source
// has merged. The tree is keyed in the fields' own spelling and finite, so
// walking it ends even for a recursive type.
//
// A value set to null is explicit and stays null — an entry, or a field on
// the way to a default — so a null that turns an optional part off is not
// turned back on. Write {} for an entry that should take its defaults. The
// collection shapes decoding accepts weakly — a map for a one-element slice,
// a list of maps for one map — are filled the same way.
type Elements struct {
	hook mapstructure.DecodeHookFunc // what an element's tags are decoded through
	code map[reflect.Type]map[string]any
	// filled records, by map and key, which kind of default filled each key
	// in, so provenance attributes it; nil when the load records none.
	filled map[uintptr]map[string]Kind
}

// Kind is which of an element type's defaults filled a key.
type Kind int

const (
	FromTag  Kind = iota + 1 // a default tag
	FromCode                 // a Defaulter
)

// NewElements returns a filler for one load; with record, it notes
// what it fills for provenance.
func NewElements(hook mapstructure.DecodeHookFunc, record bool) *Elements {
	e := &Elements{hook: hook, code: map[reflect.Type]map[string]any{}}
	if record {
		e.filled = map[uintptr]map[string]Kind{}
	}
	return e
}

// Fill fills the element defaults of t's collections into data. A
// Defaulter element type that cannot run fails with ErrSchema.
func (e *Elements) Fill(t reflect.Type, data any) error {
	t = schema.DerefType(t)
	v := reflect.ValueOf(data)
	if !v.IsValid() || schema.Opaque(t) {
		return nil
	}
	switch {
	case t.Kind() == reflect.Map && v.Kind() == reflect.Map:
		for it := v.MapRange(); it.Next(); {
			err := e.element(t.Elem(), it.Value().Interface())
			if err != nil {
				return err
			}
		}
	case t.Kind() == reflect.Map && schema.IsList(v):
		for i := range v.Len() {
			err := e.Fill(t, v.Index(i).Interface())
			if err != nil {
				return err
			}
		}
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && schema.IsList(v):
		for i := range v.Len() {
			err := e.element(t.Elem(), v.Index(i).Interface())
			if err != nil {
				return err
			}
		}
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && v.Kind() == reflect.Map:
		err := e.element(t.Elem(), data)
		return err
	case t.Kind() == reflect.Struct && v.Kind() == reflect.Map:
		m, ok := data.(map[string]any)
		if !ok {
			return nil
		}
		n, err := schema.Of(t)
		if err != nil {
			return nil
		}
		for _, f := range n.Fields {
			child, matched := m[f.Key]
			if matched {
				err = e.Fill(f.StructField.Type, child)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// element fills one entry of element type elem with elem's defaults, in
// place: its Defaulters' first, then its tags beneath them. An entry that is
// not a map — null included — is left alone.
func (e *Elements) element(elem reflect.Type, entry any) error {
	st := schema.DerefType(elem)
	m, ok := entry.(map[string]any)
	matched := !ok || st.Kind() != reflect.Struct || schema.Opaque(st)
	if matched {
		err := e.Fill(elem, entry)
		return err
	}
	code, err := e.codeOf(st)
	if err != nil {
		return err
	}
	e.fillAbsent(m, code)
	for path, def := range schema.DefaultsFrom(schema.FieldsOf(st)) {
		e.setIfAbsent(m, strings.Split(path, "."), def)
	}
	err = e.Fill(st, m)
	return err
}

// codeOf is what st's Defaulters set above its tags, once per load.
func (e *Elements) codeOf(st reflect.Type) (map[string]any, error) {
	entries, ok := e.code[st]
	if ok {
		return entries, nil
	}
	var code map[string]any
	if SetsDefaults(st) {
		root, err := schema.Of(st)
		if err != nil {
			return nil, err
		}
		tags, unrecorded := map[string]any{}, &Elements{}
		for path, def := range schema.DefaultsFrom(schema.FieldsOf(st)) {
			unrecorded.setIfAbsent(tags, strings.Split(path, "."), def)
		}
		code, err = codeDefaults(st, root, tags, e.hook)
		if err != nil {
			return nil, err
		}
	}
	e.code[st] = code
	return code, nil
}

// fillAbsent copies into m every key of defaults m does not hold, merging
// into a map m holds; anything else m holds — a value, or an explicit null —
// stays.
func (e *Elements) fillAbsent(m, declared map[string]any) {
	for key, def := range declared {
		existing, ok := m[key]
		if !ok {
			if def != nil {
				def = deepcopy.Value(reflect.ValueOf(def)).Interface() // each entry its own
			}
			m[key] = def
			e.record(m, key, FromCode)
			continue
		}
		into, isMap := existing.(map[string]any)
		from, fromMap := def.(map[string]any)
		if isMap && fromMap {
			e.fillAbsent(into, from)
		}
	}
}

// setIfAbsent sets the value at key path segs in m when nothing is there,
// creating the maps on the way. Anything already on the way — a value, or
// an explicit null — leaves m as it is.
func (e *Elements) setIfAbsent(m map[string]any, segs []string, value any) {
	for _, seg := range segs[:len(segs)-1] {
		next, ok := m[seg]
		if !ok {
			child := map[string]any{}
			m[seg] = child
			e.record(m, seg, FromTag)
			m = child
			continue
		}
		child, ok := next.(map[string]any)
		if !ok {
			return
		}
		m = child
	}
	last := segs[len(segs)-1]
	existing, ok := m[last]
	if !ok {
		m[last] = value
		e.record(m, last, FromTag)
	} else {
		declared, ok := value.(map[string]any)
		if ok {
			entries, existingOK := existing.(map[string]any)
			if existingOK {
				for key, def := range declared {
					e.setIfAbsent(entries, []string{key}, def)
				}
			}
		}
	}
}

func (e *Elements) record(m map[string]any, key string, kind Kind) {
	if e.filled == nil {
		return
	}
	at := reflect.ValueOf(m).Pointer()
	if e.filled[at] == nil {
		e.filled[at] = map[string]Kind{}
	}
	e.filled[at][key] = kind
}

// FilledKind is the kind of default that filled key into m, when one did.
func (e *Elements) FilledKind(m reflect.Value, key string) (Kind, bool) {
	matched := e == nil || e.filled == nil || m.Kind() != reflect.Map
	if matched {
		return 0, false
	}
	kind, ok := e.filled[m.Pointer()][key]
	return kind, ok
}
