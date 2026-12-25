package gowalker_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
)

func accessor(t testing.TB, s *gowalker.Schema, text string) *gowalker.Accessor {
	t.Helper()
	a, err := s.ResolveText(text)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type child struct{ N int }
type accessRoot struct {
	Child   *child
	Rows    map[string]child
	Items   []child
	Dynamic any
	False   bool
	Empty   string
	//lint:ignore U1000 reflection fixture for inaccessible fields
	hidden *int
}

func TestReadStatesAndPointers(t *testing.T) {
	row := accessRoot{Rows: map[string]child{"one": {N: 0}}, Items: []child{{N: 4}}}
	s := schemaFor[accessRoot](t, engine(t))
	for _, test := range []struct {
		text    string
		state   gowalker.State
		value   any
		reached string
	}{
		{"Child", gowalker.Nil, (*child)(nil), "Child"},
		{"Child.N", gowalker.Missing, nil, "Child"},
		{"Rows[\"absent\"].N", gowalker.Missing, nil, "Rows"},
		{"Rows[\"one\"].N", gowalker.Present, 0, "Rows[\"one\"].N"},
		{"Items[0].N", gowalker.Present, 4, "Items[0].N"},
		{"Dynamic", gowalker.Nil, nil, "Dynamic"},
		{"False", gowalker.Present, false, "False"},
		{"Empty", gowalker.Present, "", "Empty"},
	} {
		t.Run(test.text, func(t *testing.T) {
			v, err := accessor(t, s, test.text).Get(&row)
			unexpected := err != nil || v.State != test.state || !reflect.DeepEqual(v.Interface(), test.value)
			if unexpected {
				t.Fatalf("got %#v (%#v), %v", v, v.Interface(), err)
			}
			reached, _ := v.Reached.MarshalText()
			if string(reached) != test.reached {
				t.Fatalf("reached %q", reached)
			}
		})
	}
	if row.Child != nil {
		t.Fatal("read allocated nil ancestor")
	}
	row.Child = &child{N: 9}
	v, err := accessor(t, s, "Child").Get(row)
	unexpected := err != nil || v.Interface() != row.Child || v.Type != reflect.TypeFor[*child]()
	if unexpected {
		t.Fatalf("pointer terminal changed: %v, %v", v, err)
	}
	deref, err := s.Resolve(path.Of(path.Field("Child"), path.Deref()))
	if err != nil {
		t.Fatal(err)
	}
	v, err = deref.Get(row)
	unexpected = err != nil || v.Interface() != *row.Child || v.Type != reflect.TypeFor[child]()
	if unexpected {
		t.Fatalf("pointee: %v, %v", v, err)
	}
}

func TestRootBinding(t *testing.T) {
	e := engine(t)
	row := child{N: 5}
	ptr := &row
	for _, root := range []any{row, &row} {
		v, err := accessor(t, schemaFor[child](t, e), "N").Get(root)
		unexpected := err != nil || v.Interface() != 5
		if unexpected {
			t.Fatalf("value binding: %v, %v", v, err)
		}
	}
	p := schemaFor[*child](t, e)
	for _, root := range []any{ptr, &ptr} {
		v, err := accessor(t, p, "").Get(root)
		unexpected := err != nil || v.Interface() != ptr
		if unexpected {
			t.Fatalf("pointer binding: %v, %v", v, err)
		}
	}
	var nilPointer *child
	v, err := accessor(t, p, "").Get(nilPointer)
	if err != nil || v.State != gowalker.Nil {
		t.Fatal(v, err)
	}
	_, err = accessor(t, schemaFor[child](t, e), "N").Get(nilPointer)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	for _, root := range []any{nil, 1, new(int)} {
		_, err = accessor(t, p, "N").Get(root)
		if !errors.Is(err, gowalker.ErrType) {
			t.Fatal(err)
		}
	}
	a := accessor(t, schemaFor[child](t, e), "N")
	_, err = a.GetValue(reflect.ValueOf(&row))
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	_, err = a.GetValue(reflect.Value{})
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	v, err = a.GetValue(reflect.ValueOf(row))
	unexpected := err != nil || v.Interface() != 5
	if unexpected {
		t.Fatal(v, err)
	}

	iface := schemaFor[any](t, e)
	boxed := any(row)
	for _, root := range []any{row, &boxed} {
		value, getErr := accessor(t, iface, "").Get(root)
		unexpected = getErr != nil || value.Type != reflect.TypeFor[any]() || value.DynamicType != reflect.TypeFor[child]()
		if unexpected {
			t.Fatal(value, getErr)
		}
		value, getErr = accessor(t, iface, "N").Get(root)
		unexpected = getErr != nil || value.Interface() != 5
		if unexpected {
			t.Fatal(value, getErr)
		}
	}
	v, err = accessor(t, iface, "").Get(nil)
	if err != nil || v.State != gowalker.Nil || v.DynamicType != nil {
		t.Fatal(v, err)
	}
}

func TestDynamicInterfacesAndCycles(t *testing.T) {
	s := schemaFor[accessRoot](t, engine(t))
	a := accessor(t, s, "Dynamic.N")
	aType := a.Type()
	if aType != nil {
		t.Fatal("dynamic type invented")
	}
	for _, dynamic := range []any{child{N: 6}, &child{N: 6}} {
		v, err := a.Get(accessRoot{Dynamic: dynamic})
		unexpected := err != nil || v.Interface() != 6
		if unexpected {
			t.Fatal(v, err)
		}
	}
	_, err := a.Get(accessRoot{Dynamic: 6})
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
	v, err := a.Get(accessRoot{})
	if err != nil || v.State != gowalker.Missing {
		t.Fatal(v, err)
	}
	var cycle any
	cycle = &cycle
	_, err = a.Get(accessRoot{Dynamic: cycle})
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatalf("dynamic cycle: %v", err)
	}
	deref, err := s.Resolve(path.Of(path.Field("Dynamic"), path.Deref()))
	if err != nil {
		t.Fatal(err)
	}
	v, err = deref.Get(accessRoot{Dynamic: child{N: 6}})
	unexpected := err != nil || v.Interface() != (child{N: 6})
	if unexpected {
		t.Fatal(v, err)
	}
}

func TestTypedKeysAndBounds(t *testing.T) {
	type named string
	s := schemaFor[map[named]int](t, engine(t))
	a, err := s.Resolve(path.Of(path.Key(named("key"))))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := a.Get(map[named]int{"key": 7})
	if err != nil {
		t.Fatal(err)
	}
	value := resolved.Interface()
	if value != 7 {
		t.Fatal(value)
	}
	_, resolveTextErr := s.ResolveText("[\"key\"]")
	if !errors.Is(resolveTextErr, gowalker.ErrKey) {
		t.Fatal(resolveTextErr)
	}
	for _, key := range []any{math.NaN(), struct{ F float64 }{math.NaN()}, []int{1}, map[string]int{"key": 1}} {
		_, resolveErr := schemaFor[map[any]int](t, engine(t)).Resolve(path.Of(path.Key(key)))
		if !errors.Is(resolveErr, gowalker.ErrKey) {
			t.Fatalf("key %T: %v", key, resolveErr)
		}
	}
	keys := schemaFor[map[any]int](t, engine(t))
	for _, key := range []any{nil, (*int)(nil), 3} {
		keyed, resolveErr := keys.Resolve(path.Of(path.Key(key)))
		if resolveErr != nil {
			t.Fatal(resolveErr)
		}
		v, getErr := keyed.Get(map[any]int{key: 9})
		unexpected := getErr != nil || v.Interface() != 9
		if unexpected {
			t.Fatal(v, getErr)
		}
	}
	array := schemaFor[[2]int](t, engine(t))
	_, e := array.ResolveText("[2]")
	if !errors.Is(e, gowalker.ErrIndex) {
		t.Fatal(e)
	}
	slice := schemaFor[[]int](t, engine(t))
	_, getErr := accessor(t, slice, "[1]").Get([]int{0})
	if !errors.Is(getErr, gowalker.ErrIndex) {
		t.Fatal(getErr)
	}
	_, resolveErr := slice.Resolve(path.Of(path.Index(-1)))
	if !errors.Is(resolveErr, gowalker.ErrIndex) {
		t.Fatal(resolveErr)
	}
	_, err = slice.Resolve(path.Of(path.Step{}))
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestPrivateFieldsAndSafeDiagnostics(t *testing.T) {
	s := schemaFor[accessRoot](t, engine(t))
	_, err := s.ResolveText("hidden")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
	private := reflect.ValueOf(accessRoot{}).FieldByName("hidden")
	a := accessor(t, schemaFor[*int](t, engine(t)), "")
	_, err = a.GetValue(private)
	if !errors.Is(err, gowalker.ErrAccess) {
		t.Fatal(err)
	}
	secret := "secret-api-token"
	_, err = schemaFor[map[string]child](t, engine(t)).Resolve(path.Of(path.Key(secret), path.Field("Password")))
	unexpected := !errors.Is(err, gowalker.ErrPath) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "Password")
	if unexpected {
		t.Fatal(err)
	}
	var operation *gowalker.Error
	unexpected = !errors.As(err, &operation) || operation.Step != 1 || operation.Path.Steps()[0].Key() != secret
	if unexpected {
		t.Fatal("structured error lost location")
	}
}

func TestGetAsPreservesTypes(t *testing.T) {
	row := accessRoot{Child: &child{N: 7}}
	n, err := gowalker.GetAs[int](row, "Child.N")
	if err != nil || n != 7 {
		t.Fatal(n, err)
	}
	_, err = gowalker.GetAs[int64](row, "Child.N")
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	_, err = gowalker.GetAs[int](accessRoot{}, "Child.N")
	if !errors.Is(err, gowalker.ErrMissing) {
		t.Fatal(err)
	}
	_, missing := gowalker.GetAs[int](accessRoot{}, "Child.N")
	var detail *gowalker.Error
	unexpected := !errors.As(missing, &detail) || detail.Path.Len() != 2 || detail.Step != 1
	if unexpected {
		t.Fatal(missing)
	}
	p, err := gowalker.GetAs[*child](accessRoot{}, "Child")
	if err != nil || p != nil {
		t.Fatal(p, err)
	}
	_, err = gowalker.Get(nil, "")
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
}

func TestAccessorGetAs(t *testing.T) {
	type count int
	type row struct {
		Count    count
		Optional *int
		Dynamic  any
	}
	schema, err := engine(t).Compile[row]()
	if err != nil {
		t.Fatal(err)
	}
	a := accessor(t, schema, "Count")
	var readCount func(any) (count, error) = a.GetAs
	got, err := readCount(row{Count: 7})
	if err != nil || got != 7 {
		t.Fatal(got, err)
	}
	_, err = a.GetAs[int](row{})
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	gotA, err := a.GetAs[any](row{Count: 7})
	if err != nil || gotA != count(7) {
		t.Fatal(gotA, err)
	}
	gotAccessor, err := accessor(t, schema, "Optional").GetAs[*int](row{})
	if err != nil || gotAccessor != nil {
		t.Fatal(gotAccessor, err)
	}
	v, err := accessor(t, schema, "Dynamic").GetAs[any](row{})
	if err != nil || v != nil {
		t.Fatal(v, err)
	}
	dynamic, err := accessor(t, schema, "Dynamic").GetAs[int](row{Dynamic: 7})
	if err != nil || dynamic != 7 {
		t.Fatal(dynamic, err)
	}
	missing := accessor(t, schemaFor[accessRoot](t, engine(t)), "Child.N")
	_, err = missing.GetAs[int](accessRoot{})
	if !errors.Is(err, gowalker.ErrMissing) {
		t.Fatal(err)
	}
	_, err = a.GetAs[count](struct{}{})
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
}

// GetAs reads what an interface holds, by its exact type: it converts nothing
// and follows no pointer.
func TestGetAsReadsInsideAnInterface(t *testing.T) {
	type names []string
	type row struct {
		Value  any
		Reader fmt.Stringer
	}
	n := 5
	tests := []struct {
		name string
		read func() (any, error)
		want any
		text string // the error's, when the read is refused
	}{
		{name: "the type it holds", read: readAs[int](row{Value: 5}, "Value"), want: 5},
		{name: "another number type", read: readAs[int](row{Value: int64(5)}, "Value"), text: "interface {}: incompatible type: the interface holds int64"},
		{name: "text", read: readAs[int](row{Value: secretMarker}, "Value"), text: "interface {}: incompatible type: the interface holds string"},
		{name: "an interface it implements", read: readAs[fmt.Stringer](row{Value: gowalker.Nil}, "Value"), want: gowalker.Nil},
		{name: "an interface it does not implement", read: readAs[fmt.Stringer](row{Value: 5}, "Value"), text: "interface {}: incompatible type: the interface holds int"},
		{name: "a type it is assignable to", read: readAs[names](row{Value: []string{"a"}}, "Value"), want: names{"a"}},
		{name: "as declared", read: readAs[any](row{Value: 5}, "Value"), want: 5},
		{name: "a named interface", read: readAs[gowalker.State](row{Reader: gowalker.Present}, "Reader"), want: gowalker.Present},
		{name: "a pointer", read: readAs[*int](row{Value: &n}, "Value"), want: &n},
		{name: "a pointer, as its pointee", read: readAs[int](row{Value: &n}, "Value"), text: "interface {}: incompatible type: the interface holds *int"},
		{name: "a typed nil", read: readAs[*int](row{Value: (*int)(nil)}, "Value"), want: (*int)(nil)},
		{name: "nil", read: readAs[int](row{}, "Value"), text: "interface {}: incompatible type: the interface is nil"},
		{name: "nil, as declared", read: readAs[any](row{}, "Value"), want: nil},
		{name: "nil, as another interface", read: readAs[fmt.Stringer](row{}, "Value"), text: "interface {}: incompatible type: the interface is nil"},
		{name: "a type with a tag", read: readAs[int](row{Value: reflect.Zero(secretType).Interface()}, "Value"), text: "interface {}: incompatible type: the interface holds struct { Password string }"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.read()
			if tt.text != "" {
				if !errors.Is(err, gowalker.ErrType) {
					t.Fatalf("got %v, %v, want ErrType", got, err)
				}
				want := "gowalker: get " + tt.text
				text := err.Error()
				if text != want {
					t.Errorf("text %q, want %q", text, want)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %#v, %v, want %#v", got, err, tt.want)
			}
		})
	}
}

func readAs[T any](root any, text string) func() (any, error) {
	read := func() (any, error) {
		v, err := gowalker.GetAs[T](root, text)
		return v, err
	}
	return read
}

// Every value of a decoded JSON document is declared any.
func TestGetAsReadsADecodedJSONTree(t *testing.T) {
	doc := map[string]any{"user": map[string]any{"name": "ada", "age": 36.0, "tags": []any{"x", "y"}, "manager": nil}}
	name, err := gowalker.GetAs[string](&doc, `["user"]["name"]`)
	if err != nil || name != "ada" {
		t.Errorf("name %q, %v", name, err)
	}
	age, err := gowalker.GetAs[float64](doc, `["user"]["age"]`)
	if err != nil || age != 36 {
		t.Errorf("age %v, %v", age, err)
	}
	tag, err := gowalker.GetAs[string](&doc, `["user"]["tags"][1]`)
	if err != nil || tag != "y" {
		t.Errorf("tag %q, %v", tag, err)
	}
	tags, err := gowalker.GetAs[[]any](&doc, `["user"]["tags"]`)
	if err != nil || len(tags) != 2 {
		t.Errorf("tags %v, %v", tags, err)
	}
	_, err = gowalker.GetAs[string](&doc, `["user"]["manager"]`)
	if !errors.Is(err, gowalker.ErrType) {
		t.Errorf("null: %v, want ErrType", err)
	}
	_, err = gowalker.GetAs[string](&doc, `["user"]["email"]`)
	if !errors.Is(err, gowalker.ErrMissing) {
		t.Errorf("absent: %v, want ErrMissing", err)
	}
}

func TestReadLimitsAndConcurrency(t *testing.T) {
	limits := gowalker.DefaultLimits()
	limits.MaxPathSteps = 1
	s := schemaFor[accessRoot](t, engine(t, gowalker.WithLimits(limits)))
	_, resolveTextErr := s.ResolveText("Child.N")
	if !errors.Is(resolveTextErr, gowalker.ErrLimit) {
		t.Fatal(resolveTextErr)
	}
	_, e := s.ResolveText(strings.Repeat("x", path.MaxTextBytes+1))
	if !errors.Is(e, gowalker.ErrLimit) || !errors.Is(e, path.ErrLimit) {
		t.Fatal(e)
	}
	a := accessor(t, schemaFor[accessRoot](t, engine(t)), "Dynamic.N")
	var group sync.WaitGroup
	for i := range 32 {
		group.Go(func() {
			v, err := a.Get(accessRoot{Dynamic: &child{N: i}})
			unexpected := err != nil || v.Interface() != i
			if unexpected {
				t.Errorf("got %v, %v", v, err)
			}
		})
	}
	group.Wait()
}

func TestDynamicFailureCausesAndMissingType(t *testing.T) {
	cause := errors.New("consumer schema failure")
	e := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) { return gowalker.FieldRule{}, cause }))
	a := accessor(t, schemaFor[any](t, e), "N")
	_, err := a.Get(child{})
	if !errors.Is(err, gowalker.ErrSchema) || !errors.Is(err, cause) {
		t.Fatalf("dynamic schema cause lost: %v", err)
	}
	s := schemaFor[any](t, engine(t))
	v, err := accessor(t, s, "[\"absent\"]").Get(map[string]int{})
	unexpected := err != nil || v.State != gowalker.Missing || v.Type != reflect.TypeFor[int]()
	if unexpected {
		t.Fatal(v, err)
	}
	limits := gowalker.DefaultLimits()
	limits.MaxDepth = 2
	a = accessor(t, schemaFor[any](t, engine(t, gowalker.WithLimits(limits))), "N")
	x := any(child{N: 1})
	y := any(&x)
	z := any(&y)
	_, err = a.Get(z)
	if !errors.Is(err, gowalker.ErrLimit) {
		t.Fatalf("indirection limit: %v", err)
	}
	e = engine(t, gowalker.WithAtomicType(func(typ reflect.Type) bool {
		classify := typ == reflect.TypeFor[child]()
		return classify
	}))
	_, err = accessor(t, schemaFor[any](t, e), "N").Get(child{})
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestInlineNilAndMultiplePointers(t *testing.T) {
	type row struct {
		*EmbeddedPointer `db:",inline"`
	}
	s := schemaFor[row](t, engine(t, gowalker.WithFieldResolver(tagged("db"))))
	a := accessor(t, s, "Value")
	input := row{}
	v, err := a.Get(&input)
	if err != nil || v.State != gowalker.Missing || input.EmbeddedPointer != nil {
		t.Fatal(v, err)
	}
	input.EmbeddedPointer = &EmbeddedPointer{Value: 3}
	v, err = a.Get(input)
	unexpected := err != nil || v.Interface() != 3
	if unexpected {
		t.Fatal(v, err)
	}
	p := &input
	pp := &p
	n, err := gowalker.GetAs[int](&pp, "EmbeddedPointer.Value")
	if err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

func TestGetAsAssignableDistinctTypes(t *testing.T) {
	type named struct{ N int }
	row := struct{ Value struct{ N int } }{}
	row.Value.N = 7
	a := accessor(t, schemaFor[struct{ Value struct{ N int } }](t, engine(t)), "Value")
	got, err := a.GetAs[named](&row)
	if err != nil || got.N != 7 {
		t.Fatal(got, err)
	}
}

func TestMissingLongPrefix(t *testing.T) {
	root := map[string]any{}
	current := root
	var steps []path.Step
	for range 10 {
		next := map[string]any{}
		current["child"] = next
		current = next
		steps = append(steps, path.Key("child"))
	}
	steps = append(steps, path.Key("missing"))
	s := schemaFor[map[string]any](t, engine(t))
	a, err := s.Resolve(path.Of(steps...))
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(&root)
	unexpected := err != nil || got.State != gowalker.Missing || got.Reached.Len() != 10
	if unexpected {
		t.Fatal(got, err)
	}
}

func TestFieldAtomicKeepsColumnContentsOpaque(t *testing.T) {
	type payload struct {
		A int `db:"duplicate"`
		B int `db:"duplicate"`
	}
	type row struct {
		ID      int     `db:"id"`
		Payload payload `db:"payload"`
	}
	e := engine(t, gowalker.WithFieldResolver(func(f reflect.StructField) (gowalker.FieldRule, error) {
		name, _, _ := strings.Cut(f.Tag.Get("db"), ",")
		resolver := gowalker.FieldRule{Name: name, Skip: name == "" || name == "-", Atomic: true}
		return resolver, nil
	}))
	s := schemaFor[row](t, e)
	f, _ := s.Root().Lookup("id")
	a, err := s.AccessField(f)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.GetAs[int](&row{ID: 7})
	if err != nil || got != 7 {
		t.Fatal(got, err)
	}
	p, _ := s.Root().Lookup("payload")
	unexpected := !p.Shape().Atomic() || len(p.Shape().DeclaredFields()) != 2
	if unexpected {
		t.Fatal("leaf lost raw structure")
	}
	_, err = s.ResolveText("payload.duplicate")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
	_, err = e.Compile[payload]()
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Fatalf("root collision not rejected: %v", err)
	}
}

func TestFieldAtomicDoesNotChangeOtherUsesOfType(t *testing.T) {
	type child struct{ N int }
	type root struct {
		Leaf    child `leaf:"true"`
		Open    child
		Pointer *child `leaf:"true"`
		Dynamic any    `leaf:"true"`
	}
	e := engine(t, gowalker.WithFieldResolver(func(f reflect.StructField) (gowalker.FieldRule, error) {
		resolver := gowalker.FieldRule{Atomic: f.Tag.Get("leaf") == "true"}
		return resolver, nil
	}))
	s := schemaFor[root](t, e)
	value := root{Leaf: child{1}, Open: child{2}, Pointer: &child{3}, Dynamic: child{4}}
	for _, name := range []string{"Leaf", "Pointer", "Dynamic"} {
		_, err := s.ResolveText(name + ".N")
		if !errors.Is(err, gowalker.ErrPath) {
			t.Fatal(name, err)
		}
	}
	err := accessor(t, s, "Leaf").Set(&value, child{5})
	if err != nil || value.Leaf.N != 5 {
		t.Fatal(value, err)
	}
	err = accessor(t, s, "Open.N").Set(&value, 6)
	if err != nil || value.Open.N != 6 {
		t.Fatal(value, err)
	}
	leaves, descendants := 0, 0
	err = s.WalkValue(&value, func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Shape.Atomic() {
			leaves++
		}
		shape := v.Shape.Type()
		typeFor := reflect.TypeFor[int]()
		if shape == typeFor {
			descendants++
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if leaves != 3 || descendants != 1 {
		t.Fatal(leaves, descendants)
	}
	_, err = e.Compile[child]()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAtomicFieldIsLeafEvenWhenItReferencesAncestor(t *testing.T) {
	type node struct{ Next *node }
	e := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) {
		resolver := gowalker.FieldRule{Atomic: true}
		return resolver, nil
	}))
	s := schemaFor[*node](t, e)
	n := &node{}
	n.Next = n
	types, values := 0, 0
	err := s.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		if v.Kind != gowalker.Enter {
			t.Fatalf("leaf emitted %v", v.Kind)
		}
		types++
		return gowalker.Continue, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.WalkValue(n, func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Kind != gowalker.Enter {
			t.Fatalf("leaf emitted %v", v.Kind)
		}
		values++
		return gowalker.Continue, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if types != 3 || values != 3 {
		t.Fatal(types, values)
	}
}

func TestAtomicInlineRuleRejected(t *testing.T) {
	type child struct{ N int }
	type root struct{ child }
	for _, skip := range []bool{false, true} {
		e := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) {
			resolver := gowalker.FieldRule{Atomic: true, Inline: true, Skip: skip}
			return resolver, nil
		}))
		_, err := e.Compile[root]()
		if skip && err != nil || !skip && !errors.Is(err, gowalker.ErrSchema) {
			t.Fatal(skip, err)
		}
	}
}

func TestAccessFieldHandlesAliasesInlineRootsAndForeignFields(t *testing.T) {
	type inner struct {
		Port int `db:"PORT"`
	}
	type root struct {
		*inner `db:",inline"`
		Nested inner
	}
	e := engine(t, gowalker.WithFieldResolver(tagged("db")), gowalker.WithCaseFoldNames())
	s := schemaFor[*root](t, e)
	owner := s.Root().Elem()
	f, ok := owner.Lookup("port")
	if !ok {
		t.Fatal("missing port")
	}
	a, err := s.AccessField(f)
	if err != nil {
		t.Fatal(err)
	}
	value := &root{inner: &inner{Port: 80}}
	got, err := a.GetAs[int](value)
	if err != nil || got != 80 {
		t.Fatal(got, err)
	}
	err = a.Set(&value, 81)
	if err != nil || value.Port != 81 {
		t.Fatal(value, err)
	}
	var group sync.WaitGroup
	for range 24 {
		group.Go(func() {
			next, err := s.AccessField(f)
			if err != nil || next != a {
				t.Error(next, err)
			}
		})
	}
	group.Wait()
	nested, _ := owner.Lookup("Nested")
	foreign := schemaFor[root](t, e).Root().Fields()[0]
	for _, invalid := range []*gowalker.Field{nil, owner.DeclaredView()[0], nested.Shape().Fields()[0], foreign} {
		_, accessFieldErr := s.AccessField(invalid)
		if !errors.Is(accessFieldErr, gowalker.ErrPath) {
			t.Fatal(accessFieldErr)
		}
	}
}

// Goroutines resolving every root field at once each get the one accessor
// kept for it.
func TestAccessField_ConcurrentCallsShareOneAccessor(t *testing.T) {
	s := schemaFor[accessRoot](t, engine(t))
	fields := s.Root().Fields()
	const workers = 16
	got := make([]map[*gowalker.Field]*gowalker.Accessor, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			got[w] = map[*gowalker.Field]*gowalker.Accessor{}
			for i := range fields {
				// Each worker starts at its own field, so first calls race.
				f := fields[(i+w)%len(fields)]
				a, err := s.AccessField(f)
				assert.NoError(t, err)
				got[w][f] = a
			}
		})
	}
	wg.Wait()
	for _, f := range fields {
		want, err := s.AccessField(f)
		assert.NoError(t, err)
		for w := range workers {
			assert.Same(t, want, got[w][f], f.Name())
		}
	}
}
