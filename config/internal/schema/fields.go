package schema

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/gowalker"
)

// Field is one leaf key of a config struct. It is config.Field, which
// documents its fields, as this layer builds it: the root converts one into
// the other.
type Field fieldStruct

type fieldStruct = struct {
	Path      string
	Tag       reflect.StructTag `json:"-"`
	Type      reflect.Type
	Sensitive bool
	EnvRef    bool
	Reload    string
	Index     []int
}

// FieldType is a field as this layer or the root declares it. A declaration
// that drifts from the other's does not satisfy it.
type FieldType interface{ ~fieldStruct }

// EnvVar is config.Field.EnvVar.
func (f Field) EnvVar(prefix string) string {
	list := EnvPrefixList([]string{prefix})
	if len(list) > 0 {
		envVar := envName(list[0], f.Path)
		return envVar
	}
	return ""
}

// EnvVars is config.Field.EnvVars.
func (f Field) EnvVars(prefixes ...string) []string {
	list := EnvPrefixList(prefixes)
	if len(list) == 0 {
		return nil
	}
	names := make([]string, 0, len(list))
	for _, p := range list {
		names = append(names, envName(p, f.Path))
	}
	names = append(names, envTagNames(f.Tag)...)
	return names
}

// PrintableExample is config.Field.PrintableExample.
func (f Field) PrintableExample() (string, bool) {
	ex, ok := f.Tag.Lookup("example")
	matched := !ok || f.Sensitive || MayHoldSensitive(f.Type, map[reflect.Type]bool{}) || redact.Text(ex) != ex
	if matched {
		return "", false
	}
	return ex, true
}

// PrintableDefault is config.Field.PrintableDefault.
func (f Field) PrintableDefault() (string, bool) {
	def, ok := f.Tag.Lookup("default")
	matched := !ok || f.Sensitive || MayHoldSensitive(f.Type, map[reflect.Type]bool{}) || redact.Text(def) != def
	if matched {
		return "", false
	}
	return def, true
}

// FieldsAs is the fields of t (see config.Fields), each as the caller declares
// a field, or nil when t is no config struct (see FieldsCheckedAs).
func FieldsAs[F FieldType](t reflect.Type) []F {
	fields, _ := FieldsCheckedAs[F](t)
	return fields
}

// FieldsCheckedAs is FieldsAs, or why t is no config struct.
func FieldsCheckedAs[F FieldType](t reflect.Type) ([]F, error) {
	err := RefusePointer(t)
	if err != nil {
		return nil, err
	}
	if !IsBranch(t) {
		err = fmt.Errorf("%w: %s is not a config struct", cfgerr.ErrSchema, gowalker.TypeText(t))
		return nil, err
	}
	fields, err := catalogOf(t, false)
	if err != nil {
		return nil, err
	}
	copied := copyFields[F](fields)
	return copied, nil
}

// FieldFor is the field key names in t (see config.FieldFor).
func FieldFor(t reflect.Type, key string) (Field, error) {
	root, err := RootMetadata(t)
	if err != nil {
		return Field{}, err
	}
	p, err := keypath.Parse(key)
	if err != nil {
		return Field{}, err
	}
	c, _, err := root.WalkTo(Cursor{}, p)
	if err != nil {
		return Field{}, err
	}
	return c.Owner, nil
}

// FieldName is the key segment f is known by (see config.FieldName).
func FieldName(f reflect.StructField) string {
	name := ConfigTag(f).Name
	switch name {
	case "-":
		return f.Name
	case "":
		lower := strings.ToLower(f.Name)
		return lower
	default:
		return name
	}
}

// TagKey is the struct tag that names a field's key.
const TagKey = "config"

// ConfigTag is f's config tag: a key segment and options such as squash and remain.
func ConfigTag(f reflect.StructField) gowalker.Tag {
	tag, _ := gowalker.LookupTag(f.Tag, TagKey)
	return tag
}

// FieldKey is the key segment struct field f contributes under the rules on
// config.Fields: "" for a squashed field, and skip for one that maps to no key.
// An unexported embedded struct that is squashed contributes its exported
// fields, as encoding/json promotes them and as decoding fills them; through
// a pointer it cannot be allocated, and schemas refuse it (see
// unexportedSquashedPointer).
func FieldKey(f reflect.StructField) (key string, skip bool) {
	tag := ConfigTag(f)
	promoted := f.Anonymous && f.Type.Kind() == reflect.Struct && tag.Has("squash")
	if !f.IsExported() && !promoted {
		return "", true
	}
	switch {
	case tag.Name == "-", tag.Has("remain"):
		return "", true
	case tag.Has("squash"):
		return "", false
	case tag.Name == "":
		key = strings.ToLower(f.Name)
		return key, false
	}
	return tag.Name, false
}

// unexportedSquashedPointer reports an embedded pointer to an unexported
// struct tagged to squash, which nothing can allocate: reflection cannot set
// an unexported field.
func unexportedSquashedPointer(f reflect.StructField) bool {
	ok := !f.IsExported() && f.Anonymous && f.Type.Kind() == reflect.Pointer && ConfigTag(f).Has("squash")
	return ok
}

// IsBranch reports whether t is a struct whose fields are keys of their own,
// as opposed to a leaf value decoded whole: a struct that decodes itself, from
// text or from a map, is one value.
func IsBranch(t reflect.Type) bool {
	ok := t.Kind() == reflect.Struct && !Opaque(t)
	return ok
}

// DerefType follows pointer types to the type they point at. A chain that
// loops back on itself (type P *P) points at nothing else, and ends at a
// pointer type of the loop.
func DerefType(t reflect.Type) reflect.Type {
	// Floyd's cycle check: ahead takes two links for each of t's, so it
	// meets t again only inside a loop, and no visited set is kept.
	ahead := t
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
		for range 2 {
			kind := ahead.Kind()
			if kind == reflect.Pointer {
				ahead = ahead.Elem()
			}
		}
		matched := t == ahead && t.Kind() == reflect.Pointer
		if matched {
			return t
		}
	}
	return t
}

// maxPointerDepth bounds a walk through pointers that keeps no record of
// where it has been: a chain of values can loop back on itself through an
// interface (var x any; x = &x).
const maxPointerDepth = 32

// VariableFields is FieldsOf(t) with the format:"json" sections one variable
// can set whole — which Fields descends rather than lists — in declaration
// order: every key the environment reads.
func VariableFields(t reflect.Type) []Field {
	fields := catalogFields(t, true)
	return fields
}

// catalogFields returns a copy of the cached catalog. Collections remain leaves;
// ordinary recursive sections contribute keys only above the recursion.
func catalogFields(t reflect.Type, includeSections bool) []Field {
	fields, _ := catalogOf(t, includeSections)
	copied := copyFields[Field](fields)
	return copied
}

// catalogOf is the cached catalog itself, which its caller must not change.
func catalogOf(t reflect.Type, includeSections bool) ([]Field, error) {
	e := EntryOf(t)
	if e.Err != nil {
		return nil, e.Err
	}
	e.catalog.Do(func() {
		walking := map[*Node]bool{}
		var walk func(*Node, Cursor)
		walk = func(n *Node, c Cursor) {
			if n.Kind != NodeBranch || walking[n] {
				return
			}
			walking[n] = true
			defer delete(walking, n)
			for _, field := range n.Fields {
				next := c.IntoField(field)
				f := next.Owner
				if field.Node.Kind == NodeBranch {
					if JsonFormat(f.Tag) {
						e.variables = append(e.variables, f)
					}
					walk(field.Node, next)
				} else {
					e.fields = append(e.fields, f)
					e.variables = append(e.variables, f)
				}
			}
		}
		walk(e.Node, Cursor{})
	})
	if includeSections {
		return e.variables, nil
	}
	return e.fields, nil
}

// copyFields is fields as the caller declares a field, each with an Index of
// its own.
func copyFields[F FieldType](fields []Field) []F {
	if fields == nil {
		return nil
	}
	out := make([]F, len(fields))
	// One detached backing array protects every returned index without one
	// allocation per field. Clip each slice so appends cannot alter its neighbor.
	count := 0
	for _, f := range fields {
		count += len(f.Index)
	}
	indexes := make([]int, count)
	for i, f := range fields {
		n := copy(indexes, f.Index)
		if f.Index != nil {
			f.Index = indexes[:n:n]
		}
		out[i] = F(f)
		indexes = indexes[n:]
	}
	return out
}

func DefaultsFrom(fields []Field) map[string]any {
	out := make(map[string]any)
	for _, f := range fields {
		v, ok := f.Tag.Lookup("default")
		if !ok {
			continue
		}
		out[f.Path] = v
		_, sep := f.Tag.Lookup("sep")
		if sep || JsonFormat(f.Tag) {
			in, err := tagText(f.Tag, v) // a schema refuses one that is not
			if err == nil {
				out[f.Path] = in
			}
			continue
		}
		// A map's default is its entries, so a source that sets one entry
		// merges with the rest rather than replacing them.
		value := DerefType(f.Type)
		plan := PlanOf(value)
		if plan.ReadsEntries() {
			m, err := decode.ReadEntries(v)
			if err == nil {
				out[f.Path] = m
			}
		}
	}
	return out
}

// FieldsOf is Fields for a type known only at run time.
func FieldsOf(t reflect.Type) []Field {
	fields := catalogFields(t, false)
	return fields
}

// CloneField copies f so a caller changing its Index cannot reach another
// change's.
func CloneField(f Field) Field {
	f.Index = slices.Clone(f.Index)
	return f
}
