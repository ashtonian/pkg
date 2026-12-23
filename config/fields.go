package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

// Field is one leaf key of a configuration struct: the unit a default tag, an
// environment variable or a CLI flag sets.
type Field struct {
	// Path is the koanf dot-path, e.g. "db.max_conns".
	Path string
	// Tag is the leaf's struct tag; read default, flag, desc and the rest from it.
	Tag reflect.StructTag
	// Type is the leaf's declared Go type.
	Type reflect.Type
	// Sensitive reports that PrintRedacted redacts the leaf's value: it, or
	// a struct above it, is tagged sensitive:"true", or its Go field name
	// has a credential word among its words (password, secret, token, key,
	// ...: APIKey and DBPassword do, Keyspace does not) and its type can
	// contain text, without sensitive:"false". Plain numbers, booleans and
	// durations are not inferred sensitive. A struct field's name does not cover the
	// struct it holds.
	Sensitive bool
	// EnvRef marks a string or []string whose decoded values name environment variables.
	EnvRef bool
	// Reload is the inherited reload class: restart by default, live or a custom label.
	Reload string
	// Index is the leaf's index sequence in the config struct, for
	// reflect.Value.FieldByIndex (or FieldByIndexErr, when a pointer on the
	// way may be nil).
	Index []int
}

// Fields reports every leaf key of T in declaration order. It is the single
// definition of how a config struct maps to keys, shared by struct-tag
// defaults, environment-variable mapping, redacted printing and the
// kongprovider flag bridge:
//
//   - A key segment is the koanf tag's name, or the lowercased field name when
//     the tag has none. Options after a comma are not part of the name.
//   - Unexported fields, koanf:"-" and koanf:",remain" are skipped.
//     koanf:",squash" merges a struct's keys into its parent, as mapstructure
//     decodes it — an unexported embedded struct's exported fields too, as
//     encoding/json promotes them. An embedded pointer to an unexported
//     struct cannot be allocated, and a schema squashing one is refused with
//     ErrSchema.
//   - Pointers are followed. A struct is descended into unless it decodes
//     itself — encoding.TextUnmarshaler (time.Time, netip.Addr, ...) or
//     mapstructure's Unmarshaler: such a struct is one leaf decoded whole,
//     exactly as decoding treats it.
//   - Maps, slices, arrays and interfaces are leaves.
//   - A struct type is never re-entered while it is being walked, so a
//     recursive type yields the keys above the recursion rather than
//     recursing forever. Values for the recursive part still decode from
//     files; they just have no default, environment or flag key.
//
// A T that is not a struct (or pointer to one), or whose keys are invalid or
// ambiguous, has no fields. Use [FieldsChecked] to distinguish an empty
// catalog from an invalid schema.
func Fields[T any]() []Field {
	fields := fieldsOf(reflect.TypeFor[T]())
	return fields
}

// FieldsChecked returns the same catalog as [Fields], or ErrSchema for a
// non-struct root, invalid key or ambiguous name. It reads tags as metadata;
// it does not decode defaults or examples. Load validates those separately.
// The returned slice and field indexes are caller-owned copies of cached metadata.
func FieldsChecked[T any]() ([]Field, error) {
	t := derefType(reflect.TypeFor[T]())
	if !isBranch(t) {
		err := fmt.Errorf("%w: %s is not a config struct", ErrSchema, gowalker.TypeText(t))
		return nil, err
	}
	fieldsChecked, err := catalogFieldsChecked(t, false)
	return fieldsChecked, err
}

// FieldName returns the config key segment struct field f is known by: its
// koanf tag name, or its lower-cased Go name when the tag names none — the
// rule [Fields] applies. Register it on a go-playground validator
// (RegisterTagNameFunc) so validation errors read db.max_conns, the key the
// operator wrote, rather than DB.MaxConns. A field tagged koanf:"-" keeps its
// Go name, because "-" tells the validator to skip the field.
func FieldName(f reflect.StructField) string {
	name := koanfTag(f).Name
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

// koanfTag is f's koanf tag: a key segment and options such as squash and remain.
func koanfTag(f reflect.StructField) gowalker.Tag {
	tag, _ := gowalker.LookupTag(f.Tag, "koanf")
	return tag
}

// fieldKey is the key segment struct field f contributes under the rules on
// [Fields]: "" for a squashed field, and skip for one that maps to no key.
// An unexported embedded struct that is squashed contributes its exported
// fields, as encoding/json promotes them and as decoding fills them; through
// a pointer it cannot be allocated, and schemas refuse it (see
// unexportedSquashedPointer).
func fieldKey(f reflect.StructField) (key string, skip bool) {
	tag := koanfTag(f)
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
	ok := !f.IsExported() && f.Anonymous && f.Type.Kind() == reflect.Pointer && koanfTag(f).Has("squash")
	return ok
}

// isBranch reports whether t is a struct whose fields are keys of their own,
// as opposed to a leaf value decoded whole: a struct that decodes itself, from
// text or from a map, is one value.
func isBranch(t reflect.Type) bool {
	ok := t.Kind() == reflect.Struct && !opaque(t)
	return ok
}

// derefType follows pointer types to the type they point at. A chain that
// loops back on itself (type P *P) points at nothing else, and ends at a
// pointer type of the loop.
func derefType(t reflect.Type) reflect.Type {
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

// variableFields is fieldsOf(t) with the format:"json" sections one variable
// can set whole — which Fields descends rather than lists — in declaration
// order: every key the environment reads.
func variableFields(t reflect.Type) []Field {
	fields := catalogFields(t, true)
	return fields
}

// catalogFields returns a copy of the cached catalog. Collections remain leaves;
// ordinary recursive sections contribute keys only above the recursion.
func catalogFields(t reflect.Type, includeSections bool) []Field {
	fields, _ := catalogFieldsChecked(t, includeSections)
	return fields
}

func catalogFieldsChecked(t reflect.Type, includeSections bool) ([]Field, error) {
	e := schemaMetadata(t)
	if e.err != nil {
		return nil, e.err
	}
	e.catalog.Do(func() {
		walking := map[*schemaNode]bool{}
		var walk func(*schemaNode, cursor)
		walk = func(n *schemaNode, c cursor) {
			if n.kind != nodeBranch || walking[n] {
				return
			}
			walking[n] = true
			defer delete(walking, n)
			for _, field := range n.fields {
				next := c.intoField(field)
				f := next.owner
				if field.node.kind == nodeBranch {
					if jsonFormat(f.Tag) {
						e.variables = append(e.variables, f)
					}
					walk(field.node, next)
				} else {
					e.fields = append(e.fields, f)
					e.variables = append(e.variables, f)
				}
			}
		}
		walk(e.node, cursor{})
	})
	fields := e.fields
	if includeSections {
		fields = e.variables
	}
	out := slices.Clone(fields)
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
			out[i].Index = indexes[:n:n]
		}
		indexes = indexes[n:]
	}
	return out, nil
}

// DefaultsFromTags returns T's `default:"value"` struct tags keyed by koanf
// dot-path, ready for [WithDefaults] or a confmap provider: each the tag's
// text (split into a list when sep is set), but a map field's key=value
// entries as a map, so a source that sets one entry merges with the others.
// Load reads them as its lowest-precedence source, and applies a map's or
// slice's element defaults to each entry the sources create; koanf and
// mapstructure do not read the tag themselves.
//
//	type ServerConfig struct {
//	    Host string `koanf:"host" default:"localhost"`
//	    Port int    `koanf:"port" default:"8080"`
//	}
//	type AppConfig struct {
//	    Server ServerConfig `koanf:"server"`
//	    Debug  bool         `koanf:"debug" default:"false"`
//	}
//	config.DefaultsFromTags[AppConfig]()
//	// {"server.host": "localhost", "server.port": "8080", "debug": "false"}
func DefaultsFromTags[T any]() map[string]any {
	defaultsFromTags := defaultsFrom(Fields[T]())
	return defaultsFromTags
}

func defaultsFrom(fields []Field) map[string]any {
	out := make(map[string]any)
	for _, f := range fields {
		v, ok := f.Tag.Lookup("default")
		if !ok {
			continue
		}
		out[f.Path] = v
		_, sep := f.Tag.Lookup("sep")
		if sep || jsonFormat(f.Tag) {
			in, err := tagText(f.Tag, v) // a schema refuses one that is not
			if err == nil {
				out[f.Path] = in
			}
			continue
		}
		// A map's default is its entries, so a source that sets one entry
		// merges with the rest rather than replacing them.
		value := derefType(f.Type)
		if textMap(value) {
			m, err := parseMapEntries(v)
			if err == nil {
				out[f.Path] = m
			}
		}
	}
	return out
}

// fieldsOf is Fields for a type known only at run time.
func fieldsOf(t reflect.Type) []Field {
	fields := catalogFields(t, false)
	return fields
}

// cloneField copies f so a caller changing its Index cannot reach another
// change's.
func cloneField(f Field) Field {
	f.Index = slices.Clone(f.Index)
	return f
}
