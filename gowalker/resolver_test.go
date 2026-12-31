package gowalker_test

import (
	"encoding"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

// implementsAny reports t or *t implementing one of the interfaces.
func implementsAny(t reflect.Type, interfaces ...reflect.Type) bool {
	implements := func(iface reflect.Type) bool {
		ok := t.Implements(iface) || reflect.PointerTo(t).Implements(iface)
		return ok
	}
	found := slices.ContainsFunc(interfaces, implements)
	return found
}

// outsideJSON is encoding/json's naming as a caller's own resolver gives it, for
// tag names without the characters encoding/json reserves.
func outsideJSON(sf reflect.StructField) (gowalker.FieldRule, error) {
	raw := sf.Tag.Get("json")
	if raw == "-" {
		skipped := gowalker.FieldRule{Skip: true}
		return skipped, nil
	}
	name, rest, _ := strings.Cut(raw, ",")
	options := strings.Split(rest, ",")
	held := sf.Type
	kind := held.Kind()
	if kind == reflect.Pointer {
		held = held.Elem()
		kind = held.Kind()
	}
	embeds := sf.Anonymous && kind == reflect.Struct
	if embeds && name == "" {
		promoted := gowalker.FieldRule{Inline: true, InlineLeaf: true}
		return promoted, nil
	}
	rule := gowalker.FieldRule{Name: name, Explicit: name != "", Atomic: true, CaseStrict: slices.Contains(options, "case:strict")}
	if !sf.IsExported() {
		codesItself := implementsAny(held,
			reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.Unmarshaler](),
			reflect.TypeFor[encoding.TextAppender](), reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextUnmarshaler]())
		callsIsZero := slices.Contains(options, "omitzero") && implementsAny(held, reflect.TypeFor[interface{ IsZero() bool }]())
		rule.PrivateEmbed = embeds && !codesItself && !callsIsZero
		rule.Skip = !rule.PrivateEmbed
	}
	return rule, nil
}

// A resolver outside the package can give every rule WithJSONFields does.
func TestAResolverReproducesWithJSONFields(t *testing.T) {
	leaves := gowalker.WithAtomicImplementers(reflect.TypeFor[json.Marshaler]())
	preset := engine(t, gowalker.WithJSONFields("json"), gowalker.DropTies(), leaves)
	outside := engine(t, gowalker.WithFieldResolver(outsideJSON), gowalker.ResolveByDepth(), gowalker.DropTies(), leaves)
	types := append([]reflect.Type{
		reflect.TypeFor[jsonShadow](), reflect.TypeFor[jsonRenamed](), reflect.TypeFor[jsonDeep](),
		reflect.TypeFor[jsonPointer](), reflect.TypeFor[jsonUnexported](), reflect.TypeFor[jsonTaggedWins](),
		reflect.TypeFor[jsonSelf](), reflect.TypeFor[jsonUntaggedTie](),
		reflect.TypeFor[jsonUnexportedNamed](), reflect.TypeFor[jsonUnexportedNamedPointer](),
		reflect.TypeFor[jsonLeafEmbeds](), reflect.TypeFor[jsonLeafPointers](), reflect.TypeFor[jsonPriced](), reflect.TypeFor[jsonPriceTagged](),
		reflect.TypeFor[jsonStampedPrivately](), reflect.TypeFor[jsonTextStampedPrivately](), reflect.TypeFor[jsonDecodedPrivately](),
		reflect.TypeFor[jsonZeroedPrivately](), reflect.TypeFor[jsonMisnamedPrivately](),
	}, matchTypes...)
	type listed struct {
		route, name string
		state       gowalker.DeclarationState
	}
	declarations := func(shape *gowalker.Shape) []listed {
		var all []listed
		for _, declared := range shape.Declarations() {
			one := listed{route: declared.GoField.Name, state: declared.State}
			if declared.Field != nil {
				one.name = declared.Field.Name()
				one.route = goName(declared.Field)
			}
			all = append(all, one)
		}
		return all
	}
	for _, typ := range types {
		t.Run(typ.Name(), func(t *testing.T) {
			want, err := preset.CompileType(typ)
			if err != nil {
				t.Fatal(err)
			}
			got, err := outside.CompileType(typ)
			if err != nil {
				t.Fatal(err)
			}
			assert.Equal(t, declarations(want.Root()), declarations(got.Root()))
			probes := slices.Clone(matchProbes)
			for _, field := range want.Root().AllFields() {
				probes = append(probes, field.Name(), strings.ToUpper(field.Name()), strings.ToLower(field.Name()))
			}
			for _, probe := range probes {
				wantField, wantMatch := want.Root().Match(probe)
				gotField, gotMatch := got.Root().Match(probe)
				assert.Equal(t, wantMatch, gotMatch, probe)
				assert.Equal(t, goName(wantField), goName(gotField), probe)
			}
		})
	}
}

type ruledEmbed struct{ N int }

type ruledNumber int

// RuledExported is embedded under an exported name.
type RuledExported struct{ N int }

func TestRulesForEmbeddedStructsAreRefusedElsewhere(t *testing.T) {
	const applies = "PrivateEmbed applies to an unexported embedded struct"
	const combined = "PrivateEmbed keeps a field under its name, and cannot be combined with Inline or Unnamed"
	private := gowalker.FieldRule{PrivateEmbed: true}
	tests := []struct {
		name string
		typ  reflect.Type
		rule gowalker.FieldRule
		want string
	}{
		{"private field", reflect.TypeFor[struct{ secret ruledEmbed }](), private, "field secret: " + applies},
		{"exported embed", reflect.TypeFor[struct{ RuledExported }](), private, "field RuledExported: " + applies},
		{"embedded number", reflect.TypeFor[struct{ ruledNumber }](), private, "field ruledNumber: " + applies},
		{"with Inline", reflect.TypeFor[struct{ ruledEmbed }](), gowalker.FieldRule{PrivateEmbed: true, Inline: true}, "field ruledEmbed: " + combined},
		{"with Unnamed", reflect.TypeFor[struct{ ruledEmbed }](), gowalker.FieldRule{PrivateEmbed: true, Unnamed: true}, "field ruledEmbed: " + combined},
		{"InlineLeaf alone", reflect.TypeFor[struct{ RuledExported }](), gowalker.FieldRule{InlineLeaf: true}, "field RuledExported: InlineLeaf needs Inline"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolver := func(sf reflect.StructField) (gowalker.FieldRule, error) {
				if sf.Name == "N" {
					return gowalker.FieldRule{}, nil
				}
				return tt.rule, nil
			}
			_, err := engine(t, gowalker.WithFieldResolver(resolver)).CompileType(tt.typ)
			refused := errors.Is(err, gowalker.ErrSchema) && strings.Contains(err.Error(), tt.want)
			if !refused {
				t.Errorf("got %v; want ErrSchema and %q", err, tt.want)
			}

			skip := func(sf reflect.StructField) (gowalker.FieldRule, error) {
				rule, resolveErr := resolver(sf)
				rule.Skip = true
				return rule, resolveErr
			}
			_, err = engine(t, gowalker.WithFieldResolver(skip)).CompileType(tt.typ)
			assert.NoError(t, err, "a skipped field's other rules do not apply")
		})
	}
}

func TestAllFieldsIsFieldsWithTheirOrdinals(t *testing.T) {
	root := schemaFor[matchPromoted](t, engine(t, gowalker.WithJSONFields("json"), gowalker.DropTies())).Root()
	want := root.Fields()
	var got []*gowalker.Field
	for ordinal, field := range root.AllFields() {
		assert.Equal(t, field.Ordinal(), ordinal)
		got = append(got, field)
	}
	assert.Equal(t, want, got)
	allocations := testing.AllocsPerRun(100, func() {
		for _, field := range root.AllFields() {
			_ = field.Ordinal()
		}
	})
	assert.Equal(t, 0.0, allocations)
}

func TestOnUncachedNamesEachTypeAFullCacheDidNotKeep(t *testing.T) {
	type kept struct{ A int }
	type extra struct{ B int }
	var reported []reflect.Type
	e := engine(t, gowalker.WithCacheCapacity(1), gowalker.WithOnUncached(func(typ reflect.Type) { reported = append(reported, typ) }))
	names := gowalker.NewTypeCache(e, func(s *gowalker.Schema) (int, error) {
		fields := s.Root().NumFields()
		return fields, nil
	})
	for range 2 {
		_, err := names.For[kept]()
		if err != nil {
			t.Fatal(err)
		}
	}
	assert.Equal(t, 0, len(reported))

	_, err := names.For[extra]()
	if err != nil {
		t.Fatal(err)
	}
	// The schema, then what was built from it.
	assert.Equal(t, []reflect.Type{reflect.TypeFor[extra](), reflect.TypeFor[extra]()}, reported)
	assert.Equal(t, uint64(1), e.CacheStats().Uncached)
	assert.Equal(t, uint64(1), names.CacheStats().Uncached)

}
