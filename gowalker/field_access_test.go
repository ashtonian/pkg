package gowalker_test

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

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
