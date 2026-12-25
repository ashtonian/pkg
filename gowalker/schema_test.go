package gowalker_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

type AtDeep struct{ Deep int }

type atChild struct {
	Value int
	*AtDeep
}

type atRoot struct {
	Items []atChild
	Named atChild
}

// At gives a node of a compiled graph its own schema, whose accessors read a
// value already in hand, such as a collection element, without compiling its
// type again.
func TestSchemaAt_ReadsRelativeToANode(t *testing.T) {
	e := engine(t, gowalker.WithJSONFields("json", gowalker.NestedFields()))
	root := schemaFor[atRoot](t, e)
	items, _ := root.Root().Lookup("Items")
	child, err := root.At(items.Shape().Elem())
	if err != nil {
		t.Fatal(err)
	}
	unexpected := child.Type() != reflect.TypeFor[atChild]() || child.Root() != items.Shape().Elem()
	if unexpected {
		t.Fatalf("At rooted %v", child.Type())
	}
	value, _ := child.Root().Lookup("Value")
	_, err = root.AccessField(value)
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("the root accessed a field of its element: %v", err)
	}
	access, err := child.AccessField(value)
	if err != nil {
		t.Fatal(err)
	}
	v := atRoot{Items: []atChild{{Value: 7}}}
	got, err := access.Get(v.Items[0])
	unexpected = err != nil || got.Interface() != 7
	if unexpected {
		t.Errorf("Value reads %v, %v", got.Interface(), err)
	}

	// Every schema of the graph returns one schema per node, so the accessor
	// it caches is shared, and nothing else is compiled.
	again, err := child.At(items.Shape().Elem())
	if err != nil || again != child {
		t.Errorf("At returned another schema: %v", err)
	}
	repeat, _ := again.AccessField(value)
	if repeat != access {
		t.Error("At's schema did not reuse its accessor")
	}
	self, err := child.At(root.Root())
	if err != nil || self != root {
		t.Errorf("At(root) = %v, %v", self, err)
	}
	stats := e.CacheStats()
	if stats.Entries != 1 {
		t.Errorf("cache holds %d types", stats.Entries)
	}

	// Two fields of one type share its node.
	named, _ := root.Root().Lookup("Named")
	at, _ := root.At(named.Shape())
	if at != child {
		t.Error("two fields of one type have two schemas")
	}

	// A promoted field through a nil embedded pointer is missing, and a write
	// that may allocate it does.
	deep, err := child.AccessName("Deep")
	if err != nil {
		t.Fatal(err)
	}
	got, err = deep.Get(atChild{})
	if err != nil || got.State != gowalker.Missing {
		t.Errorf("Deep through a nil pointer: %v, %v", got.State, err)
	}
	err = deep.Set(&v.Items[0], 3, gowalker.WithPointerAllocation())
	if err != nil || v.Items[0].AtDeep == nil || v.Items[0].Deep != 3 {
		t.Errorf("Deep wrote %+v, %v", v.Items[0], err)
	}

	// Its walks start at the node too.
	var walked []string
	err = child.WalkType(func(visit gowalker.TypeVisit) (gowalker.Control, error) {
		walked = append(walked, typeRoute(visit))
		return gowalker.Continue, nil
	})
	want := []string{"", "Value", "Deep"}
	if err != nil || !slices.Equal(walked, want) {
		t.Errorf("walked %q, want %q: %v", walked, want, err)
	}
}

// At accepts only nodes its graph gives a view: not a node of another
// compilation, or a map key's.
func TestSchemaAt_RefusesShapesOutsideTheGraph(t *testing.T) {
	e := engine(t)
	root := schemaFor[atRoot](t, e)
	alone := schemaFor[atChild](t, engine(t))
	_, err := root.At(alone.Root())
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At took another compilation's node: %v", err)
	}
	_, err = root.At(nil)
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At(nil): %v", err)
	}
	items, _ := root.Root().Lookup("Items")
	child, err := root.At(items.Shape().Elem())
	if err != nil {
		t.Fatal(err)
	}
	foreign, _ := alone.Root().Lookup("Value")
	_, err = child.AccessField(foreign)
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At's schema accessed another compilation's field: %v", err)
	}

	type keyed struct {
		ByPoint map[AtDeep]int
	}
	keyedSchema := schemaFor[keyed](t, e)
	byPoint, _ := keyedSchema.Root().Lookup("ByPoint")
	_, err = keyedSchema.At(byPoint.Shape().Key())
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At took a map key: %v", err)
	}
	_, err = keyedSchema.At(byPoint.Shape().Elem())
	if err != nil {
		t.Errorf("At refused a map element: %v", err)
	}
}

type atNode struct {
	V    int
	Next *atNode
}

// A field-specific leaf keeps its own node, a leaf for At as everywhere; a
// recursive type's node is the root's; access rules for shadowed, unnamed and
// private fields are the same through At.
func TestSchemaAt_KeepsLeavesRecursionAndAccessRules(t *testing.T) {
	type pair struct {
		Open  atChild `db:"open"`
		Fixed atChild `db:"fixed,leaf"`
	}
	leafy := engine(t, gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		tag := sf.Tag.Get("db")
		resolver := gowalker.FieldRule{Atomic: tag == "fixed,leaf"}
		return resolver, nil
	}))
	schema := schemaFor[pair](t, leafy)
	open, _ := schema.Root().Lookup("Open")
	fixed, _ := schema.Root().Lookup("Fixed")
	openAt, err := schema.At(open.Shape())
	if err != nil {
		t.Fatal(err)
	}
	fixedAt, err := schema.At(fixed.Shape())
	if err != nil {
		t.Fatal(err)
	}
	unexpected := openAt == fixedAt || !fixedAt.Root().Atomic()
	if unexpected {
		t.Fatal("a leaf field shares its type's node")
	}
	_, err = openAt.AccessName("Value")
	if err != nil {
		t.Errorf("Open.Value: %v", err)
	}
	_, err = fixedAt.AccessName("Value")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("a leaf's field was accessed: %v", err)
	}

	nodes := schemaFor[atNode](t, engine(t))
	next, _ := nodes.Root().Lookup("Next")
	pointer, err := nodes.At(next.Shape())
	if err != nil {
		t.Fatal(err)
	}
	self, _ := nodes.At(next.Shape().Elem())
	if self != nodes {
		t.Error("the recursive node has a second schema")
	}
	v, err := pointer.AccessName("V")
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Get(&atNode{V: 3})
	unexpected = err != nil || got.Interface() != 3
	if unexpected {
		t.Errorf("V through the pointer node: %v, %v", got.Interface(), err)
	}

	type section struct {
		atChild `json:",inline"`
		Value   int    `json:"Value"`
		Hidden  string `json:"-"`
		_       int
	}
	type document struct {
		Sections []section
	}
	hidden := engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden(), gowalker.NestedFields()))
	doc := schemaFor[document](t, hidden)
	sections, _ := doc.Root().Lookup("Sections")
	at, err := doc.At(sections.Shape().Elem())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range at.Root().Declarations() {
		_, err := at.AccessField(d.Field)
		switch d.State {
		case gowalker.Named, gowalker.Unnamed:
			if err != nil {
				t.Errorf("%s (%v): %v", d.GoField.Name, d.State, err)
			}
		default:
			if !errors.Is(err, gowalker.ErrPath) {
				t.Errorf("%s (%v) was accessed: %v", d.GoField.Name, d.State, err)
			}
		}
	}
}

// Concurrent first requests for a node return one schema.
func TestSchemaAt_Concurrent(t *testing.T) {
	root := schemaFor[atRoot](t, engine(t))
	items, _ := root.Root().Lookup("Items")
	got := make([]*gowalker.Schema, 16)
	var wg sync.WaitGroup
	for i := range got {
		wg.Go(func() {
			at, err := root.At(items.Shape().Elem())
			if err != nil {
				t.Error(err)
			}
			got[i] = at
		})
	}
	wg.Wait()
	for _, at := range got {
		if at != got[0] {
			t.Fatal("concurrent At calls returned different schemas")
		}
	}
}

type atTieHolder struct {
	Fixed TieOwner `w:"fixed,leaf"`
}

type atTieRoot struct {
	First  TieOwnerRow `w:"first"`
	Second atTieHolder `w:"second"`
}

// A field-specific leaf of a type whose own names conflict is a leaf, even
// when the compilation met the conflict before it made the leaf.
func TestSchemaAt_LeafOfAConflictedType(t *testing.T) {
	e := engine(t, gowalker.ResolveByDepth(), gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		name, option, _ := strings.Cut(sf.Tag.Get("w"), ",")
		resolver := gowalker.FieldRule{Name: name, Inline: sf.Anonymous, Atomic: option == "leaf", Explicit: name != ""}
		return resolver, nil
	}))
	schema := schemaFor[atTieRoot](t, e)
	second, _ := schema.Root().Lookup("second")
	holder, err := schema.At(second.Shape())
	if err != nil {
		t.Fatal(err)
	}
	fixed, _ := holder.Root().Lookup("fixed")
	leaf, err := schema.At(fixed.Shape())
	unexpected := err != nil || !leaf.Root().Atomic()
	if unexpected {
		t.Errorf("At(the leaf) = %v", err)
	}
	_, err = e.Compile[TieOwner]()
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Errorf("TieOwner compiled alone: %v", err)
	}
}

type atTieLeaf struct{ X int }

type atTieOverLeaf struct {
	TieOwnerA
	TieOwnerB
	L atTieLeaf
}

type atTieHolderOfLeaf struct {
	Config atTieOverLeaf
}

// atTieShadowsLeaf's Config shadows the conflicted struct above atTieLeaf.
type atTieShadowsLeaf struct {
	atTieHolderOfLeaf
	Config string
}

// A node from which a path reaches a struct keeping its conflict in place of
// a view, such as a pointer to it or a struct with a field of its type,
// returns the error compiling its type alone returns; a node below the
// conflict has a view of its own.
func TestSchemaAt_PathsToAConflict(t *testing.T) {
	strict := engine(t, gowalker.WithJSONFields("json"))
	pointerRow := reflect.StructOf([]reflect.StructField{
		{Name: "TieOwner", Type: reflect.TypeFor[*TieOwner](), Anonymous: true},
		{Name: "ID", Type: reflect.TypeFor[string]()},
	})
	schema, err := strict.CompileType(pointerRow)
	if err != nil {
		t.Fatal(err)
	}
	owner := schema.Root().Declarations()[0].Field.Shape()
	_, alone := strict.CompileType(owner.Type())
	for range 2 {
		_, schemaAtErr := schema.At(owner)
		unexpected := !errors.Is(schemaAtErr, gowalker.ErrSchema) || alone == nil || schemaAtErr.Error() != alone.Error()
		if unexpected {
			t.Errorf("At(*TieOwner) = %v, want %v", schemaAtErr, alone)
		}
	}

	nested := engine(t, gowalker.WithJSONFields("json", gowalker.NestedFields()))
	shadows := schemaFor[atTieShadowsLeaf](t, nested)
	holder := shadows.Root().Declarations()[0].Field.Shape()
	_, alone = nested.CompileType(holder.Type())
	if alone == nil {
		t.Fatal("the holder compiled alone")
	} else {
		_, shadowsAtErr := shadows.At(holder)
		unexpected := shadowsAtErr == nil || shadowsAtErr.Error() != alone.Error()
		if unexpected {
			t.Errorf("At(holder) = %v, want %v", shadowsAtErr, alone)
		}
	}

	// Below the conflict the leaf struct has a view, which a declared-view
	// walk reaches.
	var leaf *gowalker.Shape
	var routes []string
	err = shadows.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		routes = append(routes, typeRoute(v))
		shape := v.Shape.Type()
		typeFor := reflect.TypeFor[atTieLeaf]()
		if shape == typeFor {
			leaf = v.Shape
		}
		return gowalker.Continue, nil
	}, gowalker.WithDeclaredView())
	if err != nil || !slices.Contains(routes, "(atTieHolderOfLeaf).Config.L.X") || leaf == nil {
		t.Fatalf("declared walk %q: %v", routes, err)
	}
	at, err := shadows.At(leaf)
	if err != nil {
		t.Fatal(err)
	}
	x, err := at.AccessName("X")
	if err != nil {
		t.Fatal(err)
	}
	got, err := x.Get(atTieLeaf{X: 4})
	unexpected := err != nil || got.Interface() != 4
	if unexpected {
		t.Errorf("X reads %v, %v", got.Interface(), err)
	}
	self, err := shadows.At(shadows.Root())
	if err != nil || self != shadows {
		t.Errorf("At(root) in a graph with a conflict = %v", err)
	}
}

// A leaf a field reaches is a node; a type only map keys or a leaf's contents
// reach, which no view reads, is not, while a key type the view reaches
// elsewhere is that node.
func TestSchemaAt_LeavesAndMapKeys(t *testing.T) {
	e := engine(t, gowalker.WithAtomicType(func(t reflect.Type) bool {
		classify := t == reflect.TypeFor[AtDeep]()
		return classify
	}))
	fielded := schemaFor[struct{ Point AtDeep }](t, e)
	point, _ := fielded.Root().Lookup("Point")
	at, err := fielded.At(point.Shape())
	unexpected := err != nil || !at.Root().Atomic()
	if unexpected {
		t.Errorf("At(a leaf field) = %v", err)
	}
	keyed := schemaFor[struct{ ByPoint map[AtDeep]int }](t, e)
	byPoint, _ := keyed.Root().Lookup("ByPoint")
	_, err = keyed.At(byPoint.Shape().Key())
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At took a leaf map key: %v", err)
	}

	leafList := engine(t, gowalker.WithAtomicType(func(t reflect.Type) bool {
		classify := t == reflect.TypeFor[[]atChild]()
		return classify
	}))
	listed := schemaFor[struct{ L []atChild }](t, leafList)
	l, _ := listed.Root().Lookup("L")
	_, err = listed.At(l.Shape().Elem())
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("At took a leaf's element: %v", err)
	}

	both := schemaFor[struct {
		P AtDeep
		M map[AtDeep]int
	}](t, engine(t))
	p, _ := both.Root().Lookup("P")
	m, _ := both.Root().Lookup("M")
	fromKey, err := both.At(m.Shape().Key())
	fromField, _ := both.At(p.Shape())
	if err != nil || fromKey != fromField {
		t.Errorf("At(a key type a field reaches) = %v", err)
	}
}
