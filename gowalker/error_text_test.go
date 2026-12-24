package gowalker_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

// secretMarker stands for a secret a tag holds, such as a default password.
const secretMarker = "SECRET-MARKER"

type secretDuplicateKey struct {
	//lint:ignore SA5008 the repeated key is what compilation refuses
	Password string `default:"SECRET-MARKER" default:"x"`
}

type secretBox[T any] struct {
	V T
}

// secretType is an unnamed struct whose field's tag holds the marker, after
// characters reflect escapes when it prints the tag.
var secretType = reflect.StructOf([]reflect.StructField{
	{Name: "Password", Type: reflect.TypeFor[string](), Tag: `json:"password" default:"a\"b\\ SECRET-MARKER"`},
})

// The text of an error leaves out every struct tag, wherever the error
// formats a type or a tag: a malformed or repeated tag on a named or unnamed
// struct, a name conflict whose owner is unnamed, an unnamed struct in an
// error's type, and one in a generic type's arguments. The structured error
// keeps what a caller that inspects it needs.
func TestErrorTextOmitsTagValues(t *testing.T) {
	malformed := reflect.StructOf([]reflect.StructField{
		{Name: "Password", Type: reflect.TypeFor[string](), Tag: `default:"SECRET-MARKER" env: "X"`},
	})
	repeated := reflect.StructOf([]reflect.StructField{
		{Name: "Password", Type: reflect.TypeFor[string](), Tag: `default:"SECRET-MARKER" default:"x"`},
	})
	conflict := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"same" default:"SECRET-MARKER"`},
		{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"same"`},
	})
	tagged := engine(t, gowalker.WithTaggedFields("json"))
	for name, tc := range map[string]struct {
		engine *gowalker.Engine
		typ    reflect.Type
		is     error
		want   string
		check  func(t *testing.T, err error)
	}{
		"repeated key on a named struct": {
			engine: gowalker.Default(), typ: reflect.TypeFor[secretDuplicateKey](), is: gowalker.ErrSchema,
			want: `field Password: struct tag repeats the key "default" at byte 24`,
			check: func(t *testing.T, err error) {
				tagErr, ok := errors.AsType[*gowalker.TagError](err)
				if !ok || tagErr.Key != "default" || tagErr.Offset != 24 || !strings.Contains(string(tagErr.Tag), secretMarker) {
					t.Errorf("TagError %#v", tagErr)
				}
			},
		},
		"malformed tag on an unnamed struct": {
			engine: gowalker.Default(), typ: malformed, is: gowalker.ErrSchema,
			want: "compile struct { Password string }: invalid schema: field Password: struct tag is malformed at byte 24",
			check: func(t *testing.T, err error) {
				tagErr, ok := errors.AsType[*gowalker.TagError](err)
				unexpected := !ok || tagErr.Offset != 24 || tagErr.Tag != malformed.Field(0).Tag
				if unexpected {
					t.Errorf("TagError %#v", tagErr)
				}
			},
		},
		"repeated key on an unnamed struct": {
			engine: gowalker.Default(), typ: repeated, is: gowalker.ErrSchema,
			want: `compile struct { Password string }: invalid schema: field Password: struct tag repeats the key "default"`,
		},
		"name conflict on an unnamed owner": {
			engine: tagged, typ: conflict, is: gowalker.ErrSchema,
			want: `fields A and B of struct { A string; B string } both use the name "same"`,
			check: func(t *testing.T, err error) {
				c, ok := errors.AsType[*gowalker.NameConflict](err)
				unexpected := !ok || c.Owner != conflict || c.First.GoField().Tag.Get("default") != secretMarker
				if unexpected {
					t.Errorf("NameConflict %#v", c)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tc.engine.CompileType(tc.typ)
			if !errors.Is(err, tc.is) {
				t.Fatalf("compiled: %v", err)
			}
			text := err.Error()
			if strings.Contains(text, secretMarker) || !strings.Contains(text, tc.want) {
				t.Errorf("text %q, want it to hold %q and no tag value", text, tc.want)
			}
			if tc.check != nil {
				tc.check(t, err)
			}
		})
	}
}

// An error that is not a compilation's formats the type the same way, and
// keeps the full type for a caller that inspects it.
func TestErrorTextOmitsTagsOfAnUnnamedRoot(t *testing.T) {
	schema, err := gowalker.CompileType(secretType)
	if err != nil {
		t.Fatal(err)
	}
	_, err = schema.ResolveText("missing")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatalf("resolved: %v", err)
	}
	text := err.Error()
	if strings.Contains(text, secretMarker) || !strings.Contains(text, "struct { Password string }") {
		t.Errorf("text %q", text)
	}
	e, ok := errors.AsType[*gowalker.Error](err)
	if !ok || e.Type != secretType {
		t.Errorf("Error %#v", e)
	}
	// A generic type's name holds its arguments' text.
	generic := reflect.TypeFor[secretBox[struct {
		Password string `default:"SECRET-MARKER"`
	}]]()
	schema, err = gowalker.CompileType(generic)
	if err != nil {
		t.Fatal(err)
	}
	_, err = schema.ResolveText("missing")
	text = err.Error()
	if strings.Contains(text, secretMarker) || !strings.Contains(text, "secretBox[struct { Password string }]") {
		t.Errorf("text %q", text)
	}
	// The type's text runs from one quote to the next, skipping escaped ones.
	pair := reflect.StructOf([]reflect.StructField{
		{Name: "A", Type: secretType, Tag: `note:"\"quoted\" SECRET-MARKER"`},
		{Name: "B", Type: reflect.TypeFor[map[string]int]()},
	})
	schema, err = gowalker.CompileType(pair)
	if err != nil {
		t.Fatal(err)
	}
	_, err = schema.ResolveText("missing")
	text = err.Error()
	if strings.Contains(text, secretMarker) || !strings.Contains(text, "struct { A struct { Password string }; B map[string]int }") {
		t.Errorf("text %q", text)
	}
}

// New names the option it refuses, once, and the rule the option enforces.
func TestNewNamesTheInvalidOption(t *testing.T) {
	limits := func(change func(*gowalker.Limits)) gowalker.Option {
		l := gowalker.DefaultLimits()
		change(&l)
		option := gowalker.WithLimits(l)
		return option
	}
	tests := []struct {
		name   string
		option gowalker.Option
		want   string
	}{
		{"nil option", nil, "a nil Option"},
		{"nil resolver", gowalker.WithFieldResolver(nil), "WithFieldResolver: the resolver is nil"},
		{"nil classifier", gowalker.WithAtomicType(nil), "WithAtomicType: the function is nil"},
		{"no interfaces", gowalker.WithAtomicImplementers(), "WithAtomicImplementers: no interface types given"},
		{"nil interface type", gowalker.WithAtomicImplementers(nil), "WithAtomicImplementers: <nil> is not an interface type"},
		{"not an interface", gowalker.WithAtomicImplementers(reflect.TypeFor[error](), secretType), "WithAtomicImplementers: struct { Password string } is not an interface type"},
		{"negative capacity", gowalker.WithCacheCapacity(-1), "WithCacheCapacity: the capacity is -1; it must be at least 0"},
		{"no types", limits(func(l *gowalker.Limits) { l.MaxTypes = 0 }), "WithLimits: MaxTypes is 0; every limit must be at least 1"},
		{"no fields", limits(func(l *gowalker.Limits) { l.MaxFields = -2 }), "WithLimits: MaxFields is -2; every limit must be at least 1"},
		{"no depth", limits(func(l *gowalker.Limits) { l.MaxDepth = 0 }), "WithLimits: MaxDepth is 0; every limit must be at least 1"},
		{"no path steps", limits(func(l *gowalker.Limits) { l.MaxPathSteps = 0 }), "WithLimits: MaxPathSteps is 0; every limit must be at least 1"},
		{"nil untagged name", gowalker.WithTaggedFields("db", gowalker.UntaggedName(nil)), "UntaggedName: the function is nil"},
		{"nil valid name", gowalker.WithJSONFields("json", gowalker.ValidName(nil)), "ValidName: the function is nil"},
		{"nil tag option", gowalker.WithTaggedFields("db", nil), "WithTaggedFields: a nil TagOption"},
		{"nil JSON tag option", gowalker.WithJSONFields("json", nil), "WithJSONFields: a nil TagOption"},
		{"empty tag key", gowalker.WithTaggedFields(""), "WithTaggedFields: the tag key is empty"},
		{"empty JSON tag key", gowalker.WithJSONFields(""), "WithJSONFields: the tag key is empty"},
		{"invalid tag key", gowalker.WithTaggedFields("db:"), `WithTaggedFields: the tag key "db:" holds a space, control character, colon or quote`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The first invalid option is the one reported.
			_, err := gowalker.New(tt.option, gowalker.WithCacheCapacity(-9))
			if !errors.Is(err, gowalker.ErrSchema) {
				t.Fatalf("got %v, want ErrSchema", err)
			}
			want := "gowalker: new: invalid schema: " + tt.want
			text := err.Error()
			if text != want {
				t.Errorf("text %q, want %q", text, want)
			}
		})
	}
}

// Set names the type it refuses, and WithCheckedNumbers when that would accept
// the value, and never the value.
func TestSetNamesTheRefusedType(t *testing.T) {
	type row struct {
		I8  int8
		U8  uint8
		Int int
		Ptr *int
	}
	checked := []gowalker.WriteOption{gowalker.WithCheckedNumbers()}
	tests := []struct {
		name    string
		field   string
		input   any
		options []gowalker.WriteOption
		is      error
		want    string
	}{
		{"a number checked conversion accepts", "I8", 5, nil, gowalker.ErrType, "int8: incompatible type: the input is int; WithCheckedNumbers allows exact numeric conversion"},
		{"a number checked conversion refuses", "I8", 300, nil, gowalker.ErrType, "int8: incompatible type: the input is int"},
		{"text", "Int", secretMarker, nil, gowalker.ErrType, "int: incompatible type: the input is string"},
		{"an unnamed struct with a tag", "Int", reflect.Zero(secretType).Interface(), nil, gowalker.ErrType, "int: incompatible type: the input is struct { Password string }"},
		{"an untyped nil", "Ptr", nil, nil, gowalker.ErrType, "*int: incompatible type: the input is an untyped nil"},
		{"a fraction, checked", "Int", 1.5, checked, gowalker.ErrConversion, "int: lossy or unsupported conversion: the input is float64"},
		{"an overflow, checked", "U8", 300, checked, gowalker.ErrConversion, "uint8: lossy or unsupported conversion: the input is int"},
		{"text, checked", "Int", secretMarker, checked, gowalker.ErrConversion, "int: lossy or unsupported conversion: the input is string"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r row
			err := gowalker.Set(&r, tt.field, tt.input, tt.options...)
			if !errors.Is(err, tt.is) {
				t.Fatalf("got %v, want %v", err, tt.is)
			}
			want := "gowalker: set " + tt.want
			text := err.Error()
			if text != want {
				t.Errorf("text %q, want %q", text, want)
			}
			var zero row
			if r != zero {
				t.Errorf("the refused write left %+v", r)
			}
		})
	}
}

// A call that refuses its root, an option or a callback says which and why, by
// type and never by value.
func TestCallsNameWhatTheyRefuse(t *testing.T) {
	type row struct{ N int }
	type other struct{ Password string }
	schema, err := gowalker.Compile[row]()
	if err != nil {
		t.Fatal(err)
	}
	number, err := gowalker.Compile[int]()
	if err != nil {
		t.Fatal(err)
	}
	stringer, err := gowalker.Compile[fmt.Stringer]()
	if err != nil {
		t.Fatal(err)
	}
	n := accessor(t, schema, "N")
	secret := other{Password: secretMarker}
	settable := reflect.New(reflect.TypeFor[row]()).Elem()
	var nilRow *row
	var nilOption gowalker.WriteOption
	visitValue := func(gowalker.ValueVisit) (gowalker.Control, error) { return gowalker.Continue, nil }
	walkValue := func(root any, options ...gowalker.WalkOption) error {
		walkErr := schema.WalkValue(root, visitValue, options...)
		return walkErr
	}
	limits := func(depth, nodes int) gowalker.WalkOption {
		option := gowalker.WithWalkLimits(gowalker.WalkLimits{MaxDepth: depth, MaxNodes: nodes})
		return option
	}
	const typ = "gowalker_test.row: incompatible type: "
	tests := []struct {
		name string
		call func() error
		is   error
		want string
	}{
		{"Get another type", func() error { _, e := n.Get(secret); return e }, gowalker.ErrType, "get " + typ + "the root is gowalker_test.other; it must be gowalker_test.row or a non-nil *gowalker_test.row"},
		{"Get a nil pointer", func() error { _, e := n.Get(nilRow); return e }, gowalker.ErrType, "get " + typ + "the root is a nil *gowalker_test.row; it must be gowalker_test.row or a non-nil *gowalker_test.row"},
		{"Get an untyped nil", func() error { _, e := n.Get(nil); return e }, gowalker.ErrType, "get " + typ + "the root is an untyped nil; it must be gowalker_test.row or a non-nil *gowalker_test.row"},
		{"Get for an interface schema", func() error { _, e := accessor(t, stringer, "").Get(5); return e }, gowalker.ErrType, "get fmt.Stringer: incompatible type: the root is int; it must be assignable to fmt.Stringer or a non-nil *fmt.Stringer"},
		{"GetValue a pointer", func() error { _, e := n.GetValue(reflect.ValueOf(&row{})); return e }, gowalker.ErrType, "get " + typ + "the root is *gowalker_test.row; it must be gowalker_test.row"},
		{"GetValue an invalid value", func() error { _, e := n.GetValue(reflect.Value{}); return e }, gowalker.ErrType, "get " + typ + "the root is an invalid reflect.Value; it must be gowalker_test.row"},
		{"package Get an untyped nil", func() error { _, e := gowalker.Get(nil, "N"); return e }, gowalker.ErrType, "compile: incompatible type: the type is nil; an untyped nil root has none"},
		{"Set through a struct", func() error { return n.Set(row{}, 1) }, gowalker.ErrType, "set " + typ + "the root is gowalker_test.row; it must be a non-nil *gowalker_test.row"},
		{"Set through a nil pointer", func() error { return n.Set(nilRow, 1) }, gowalker.ErrType, "set " + typ + "the root is a nil *gowalker_test.row; it must be a non-nil *gowalker_test.row"},
		{"package Set through a struct", func() error { return gowalker.Set(secret, "Password", "") }, gowalker.ErrType, "set: incompatible type: the root is gowalker_test.other; it must be a non-nil pointer"},
		{"package Set through nil", func() error { return gowalker.Set(nil, "N", 1) }, gowalker.ErrType, "set: incompatible type: the root is an untyped nil; it must be a non-nil pointer"},
		{"Set a nil option", func() error { return n.Set(&row{}, 1, nilOption) }, gowalker.ErrType, "set " + typ + "a nil WriteOption"},
		{"SetValue another type", func() error { return n.SetValue(reflect.ValueOf(secret), reflect.ValueOf(1)) }, gowalker.ErrType, "set " + typ + "the root is gowalker_test.other; it must be gowalker_test.row"},
		{"Locate a nil option", func() error { _, e := n.Locate(settable, nilOption); return e }, gowalker.ErrType, "locate " + typ + "a nil WriteOption"},
		{"WalkValue another type", func() error { return walkValue(secret) }, gowalker.ErrType, "walkvalue " + typ + "the root is gowalker_test.other; it must be gowalker_test.row or a non-nil *gowalker_test.row"},
		{"WalkValueReflect a pointer", func() error { return schema.WalkValueReflect(reflect.ValueOf(&row{}), visitValue) }, gowalker.ErrType, "walkvalue " + typ + "the root is *gowalker_test.row; it must be gowalker_test.row"},
		{"WalkValue a nil visitor", func() error { return schema.WalkValue(row{}, nil) }, gowalker.ErrType, "walkvalue " + typ + "the visitor is nil"},
		{"WalkType a nil visitor", func() error { return schema.WalkType(nil) }, gowalker.ErrType, "walktype " + typ + "the visitor is nil"},
		{"WalkValue an unknown control", func() error {
			return schema.WalkValue(row{}, func(gowalker.ValueVisit) (gowalker.Control, error) { return 9, nil })
		}, gowalker.ErrType, "walkvalue " + typ + "the visitor returned a Control other than Continue, SkipChildren and Stop"},
		{"WalkType an unknown control", func() error {
			return schema.WalkType(func(gowalker.TypeVisit) (gowalker.Control, error) { return 9, nil })
		}, gowalker.ErrType, "walktype " + typ + "the visitor returned a Control other than Continue, SkipChildren and Stop"},
		{"a nil walk option", func() error { return walkValue(row{}, nil) }, gowalker.ErrType, "walkvalue " + typ + "a nil WalkOption"},
		{"a negative depth", func() error { return walkValue(row{}, limits(-1, 1)) }, gowalker.ErrLimit, "walkvalue gowalker_test.row: limit exceeded: WithWalkLimits: MaxDepth is -1; it must be at least 0"},
		{"no nodes, then a valid limit", func() error { return walkValue(row{}, limits(1, 0), limits(1, 1)) }, gowalker.ErrLimit, "walkvalue gowalker_test.row: limit exceeded: WithWalkLimits: MaxNodes is 0; it must be at least 1"},
		{"a nil comparator", func() error { return walkValue(row{}, gowalker.WithMapKeyOrder(nil)) }, gowalker.ErrKey, "walkvalue gowalker_test.row: unsupported map key: WithMapKeyOrder: the comparator is nil"},
		{"both map orders", func() error {
			return walkValue(row{}, gowalker.WithUnorderedMaps(), gowalker.WithMapKeyOrder(func(a, b reflect.Value) bool { return a.Int() < b.Int() }))
		}, gowalker.ErrKey, "walkvalue gowalker_test.row: unsupported map key: WithUnorderedMaps and WithMapKeyOrder exclude each other"},
		{"AccessName without fields", func() error { _, e := number.AccessName("N"); return e }, gowalker.ErrType, "resolve int: incompatible type: the root is not a struct, so it has no fields to name"},
		{"a zero Engine", func() error { _, e := new(gowalker.Engine).CompileType(reflect.TypeFor[row]()); return e }, gowalker.ErrType, "compile " + typ + "the Engine is nil or was not made by New"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.call()
			if !errors.Is(got, tt.is) {
				t.Fatalf("got %v, want %v", got, tt.is)
			}
			want := "gowalker: " + tt.want
			text := got.Error()
			if text != want {
				t.Errorf("text %q, want %q", text, want)
			}
		})
	}
}

// TypeText prints a type as reflect does, less its struct tags.
func TestTypeText(t *testing.T) {
	tests := []struct {
		name string
		typ  reflect.Type
		want string
	}{
		{"nil", nil, "<nil>"},
		{"named", reflect.TypeFor[secretDuplicateKey](), "gowalker_test.secretDuplicateKey"},
		{"unnamed, escaped quotes in the tag", secretType, "struct { Password string }"},
		{"a pointer to an unnamed struct", reflect.PointerTo(secretType), "*struct { Password string }"},
		{"in a generic type's arguments", reflect.TypeFor[secretBox[struct {
			A int `default:"SECRET-MARKER"`
			B string
		}]](), "gowalker_test.secretBox[struct { A int; B string }]"},
		{"in a map and a slice", reflect.MapOf(reflect.TypeFor[string](), reflect.SliceOf(secretType)), "map[string][]struct { Password string }"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := gowalker.TypeText(tt.typ)
			if got != tt.want {
				t.Errorf("TypeText = %q, want %q", got, tt.want)
			}
		})
	}
}
