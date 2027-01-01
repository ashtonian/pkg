package gowalker_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/gowalker"
)

func engine(t testing.TB, options ...gowalker.Option) *gowalker.Engine {
	t.Helper()
	e, err := gowalker.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func schemaFor[T any](t testing.TB, e *gowalker.Engine) *gowalker.Schema {
	t.Helper()
	s, err := e.Compile[T]()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func tagged(namespace string) gowalker.FieldResolver {
	fieldResolver := func(sf reflect.StructField) (gowalker.FieldRule, error) {
		name, options, _ := strings.Cut(sf.Tag.Get(namespace), ",")
		fieldResolver := gowalker.FieldRule{Name: name, Skip: name == "-", Inline: options == "inline"}
		return fieldResolver, nil
	}
	return fieldResolver
}

type recursive struct {
	Next     *recursive
	Children map[string][]*recursive
}

type recursivePointer *recursivePointer

func TestFiniteRecursiveGraph(t *testing.T) {
	e := engine(t)
	s := schemaFor[recursive](t, e)
	next, ok := s.Root().Lookup("Next")
	unexpected := !ok || next.Shape().Elem() != s.Root()
	if unexpected {
		t.Fatal("recursive field did not reference root")
	}
	children, _ := s.Root().Lookup("Children")
	elem := children.Shape().Elem().Elem().Elem()
	root := s.Root()
	if elem != root {
		t.Fatal("recursive collection did not reference root")
	}
	p := schemaFor[recursivePointer](t, e)
	rootElem := p.Root().Elem()
	pRoot := p.Root()
	if rootElem != pRoot {
		t.Fatal("defined pointer recursion was expanded")
	}
	_, err := p.ResolveText("NoField")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestIndependentPoliciesAndTags(t *testing.T) {
	type row struct {
		ID int `db:"id" json:"identifier" empty:"" escaped:"a\"b\\c"`
		//lint:ignore U1000 reflection fixture for hidden metadata
		hidden int
	}
	db := schemaFor[row](t, engine(t, gowalker.WithFieldResolver(tagged("db"))))
	json := schemaFor[row](t, engine(t, gowalker.WithFieldResolver(tagged("json"))))
	_, ok := db.Root().Lookup("identifier")
	if ok {
		t.Fatal("policy leaked")
	}
	_, ok = json.Root().Lookup("identifier")
	if !ok {
		t.Fatal("JSON policy missing")
	}
	fields := db.Root().Fields()
	unexpected := len(fields) != 1 || fields[0].Name() != "id"
	if unexpected {
		t.Fatal(fields)
	}
	tag := fields[0].GoField().Tag
	value, ok := tag.Lookup("empty")
	if !ok || value != "" {
		t.Fatal("lost present empty tag")
	}
	_, ok = tag.Lookup("absent")
	if ok {
		t.Fatal("invented tag")
	}
	escaped := tag.Get("escaped")
	if escaped != "a\"b\\c" {
		t.Fatal(tag.Get("escaped"))
	}
	declaredFields := db.Root().DeclaredFields()
	if len(declaredFields) != 2 {
		t.Fatal("private metadata omitted")
	}
}

type embedded struct {
	Value int `db:"value"`
}
type EmbeddedPointer struct{ Value int }

func TestInlineRoutesAndMetadataImmutability(t *testing.T) {
	type row struct {
		embedded `db:",inline" sensitive:"true"`
		ID       int `db:"id"`
	}
	aliases := []string{"identifier"}
	e := engine(t, gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		rule, err := tagged("db")(sf)
		if sf.Name == "ID" {
			rule.Aliases = aliases
		}
		return rule, err
	}))
	s := schemaFor[row](t, e)
	aliases[0] = "corrupted"
	f, _ := s.Root().Lookup("value")
	index := f.Index()
	if !reflect.DeepEqual(index, []int{0, 0}) {
		t.Fatal(f.Index())
	}
	sensitive := f.InlineParents()[0].Tag.Get("sensitive")
	if sensitive != "true" {
		t.Fatal("inline tag lost")
	}
	id, ok := s.Root().Lookup("identifier")
	if !ok {
		t.Fatal("alias not copied")
	}
	f.Index()[0] = 42
	f.GoField().Index[0] = 42
	f.InlineParents()[0].Index[0] = 42
	id.Aliases()[0] = "corrupted"
	s.Root().DeclaredFields()[0].Index[0] = 42
	s.Root().Fields()[0] = nil
	unexpected := f.Index()[0] != 0 || f.GoField().Index[0] != 0 || f.InlineParents()[0].Index[0] != 0 || id.Aliases()[0] != "identifier" || s.Root().DeclaredFields()[0].Index[0] != 0 || s.Root().Fields()[0] == nil
	if unexpected {
		t.Fatal("metadata backing storage exposed")
	}
	a, err := s.ResolveText("value")
	if err != nil {
		t.Fatal(err)
	}
	v, err := a.Get(row{embedded: embedded{Value: 7}})
	unexpected = err != nil || v.Interface() != 7
	if unexpected {
		t.Fatalf("exported embedded descendant: %v, %v", v, err)
	}
}

func TestInlinePointersAndCycles(t *testing.T) {
	type row struct {
		*EmbeddedPointer `db:",inline"`
	}
	e := engine(t, gowalker.WithFieldResolver(tagged("db")))
	s := schemaFor[row](t, e)
	fields := s.Root().Fields()
	unexpected := len(fields) != 1 || fields[0].Name() != "Value"
	if unexpected {
		t.Fatal(fields)
	}
	type cycle struct {
		//lint:ignore U1000 reflection fixture for recursive inline fields
		*cycle `db:",inline"`
	}
	_, err := e.Compile[cycle]()
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Fatal(err)
	}
	type bad struct {
		N int `db:",inline"`
	}
	_, err = e.Compile[bad]()
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Fatal(err)
	}
	type ignored struct {
		Hidden cycle `db:"-"`
	}
	schemaFor[ignored](t, e)
}

func TestSelectedDeclarationsRetainInlineOwners(t *testing.T) {
	type empty struct{}
	type row struct {
		embedded `db:",inline"`
		Empty    empty `db:",inline" sensitive:"invalid"`
		ID       int   `db:"id"`
		Skipped  int   `db:"-"`
		//lint:ignore U1000 reflection fixture for excluded fields
		private int
	}
	s := schemaFor[row](t, engine(t, gowalker.WithFieldResolver(tagged("db"))))
	declared := s.Root().DeclaredView()
	if len(declared) != 3 || !declared[0].Inline() || !declared[1].Inline() || declared[2].Inline() {
		t.Fatalf("selected declarations: %v", declared)
	}
	unexpected := declared[1].GoField().Tag.Get("sensitive") != "invalid" || len(declared[1].Shape().Fields()) != 0
	if unexpected {
		t.Fatal("empty inline owner lost its annotations")
	}
	fields := s.Root().Fields()
	unexpected = len(fields) != 2 || fields[1] != declared[2] || fields[0].DeclaringType() != reflect.TypeFor[embedded]() || declared[0].DeclaringType() != reflect.TypeFor[row]()
	if unexpected {
		t.Fatal("field identity or original declaring type lost")
	}
	children := declared[0].Shape().Fields()
	unexpected = len(children) != 1 || children[0].Name() != "value"
	if unexpected {
		t.Fatal("inline owner's own view unavailable")
	}
	declared[0] = nil
	s.Root().DeclaredView()[1].GoField().Index[0] = 99
	unexpected = s.Root().DeclaredView()[0] == nil || s.Root().DeclaredView()[1].GoField().Index[0] != 1
	if unexpected {
		t.Fatal("selected declarations expose mutable storage")
	}
	atomic := schemaFor[row](t, engine(t, gowalker.WithAtomicType(func(typ reflect.Type) bool {
		classify := typ == reflect.TypeFor[row]()
		return classify
	})))
	unexpected = len(atomic.Root().DeclaredView()) != 0 || len(atomic.Root().DeclaredFields()) != 5
	if unexpected {
		t.Fatal("atomic view should retain raw structure without selected fields")
	}
}

func TestNameConflictStructuredDiagnostics(t *testing.T) {
	type row struct{ A, B int }
	e := engine(t, gowalker.WithCaseFoldNames(), gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		if sf.Name == "A" {
			resolver := gowalker.FieldRule{Name: "first", Aliases: []string{"s"}}
			return resolver, nil
		}
		resolver := gowalker.FieldRule{Name: "ſ"}
		return resolver, nil
	}))
	_, err := e.Compile[row]()
	var conflict *gowalker.NameConflict
	if !errors.Is(err, gowalker.ErrSchema) || !errors.As(err, &conflict) {
		t.Fatal(err)
	}
	unexpected := conflict.Owner != reflect.TypeFor[row]() || conflict.Name != "ſ" || conflict.First.Name() != "first" || conflict.Second.GoField().Name != "B"
	if unexpected {
		t.Fatalf("incorrect conflict: %+v", conflict)
	}
	want := `field B of gowalker_test.row uses the name "ſ", which is an alias of field A`
	unexpected = conflict.Error() != want || !strings.Contains(err.Error(), want)
	if unexpected {
		t.Fatalf("diagnostic = %q, want it to contain %q", err.Error(), want)
	}
}

func TestCollisionsUseLookupEquivalence(t *testing.T) {
	for _, names := range [][2]string{{"Port", "PORT"}, {"K", "K"}, {"S", "ſ"}, {"σ", "ς"}, {"same", "same"}} {
		t.Run(strings.Join(names[:], "/"), func(t *testing.T) {
			type row struct{ A, B int }
			resolver := func(sf reflect.StructField) (gowalker.FieldRule, error) {
				if sf.Name == "A" {
					resolver := gowalker.FieldRule{Name: names[0]}
					return resolver, nil
				}
				resolver := gowalker.FieldRule{Name: "Other", Aliases: []string{names[1]}}
				return resolver, nil
			}
			_, err := engine(t, gowalker.WithFieldResolver(resolver), gowalker.WithCaseFoldNames()).Compile[row]()
			if !errors.Is(err, gowalker.ErrSchema) {
				t.Fatal(err)
			}
			if names[0] != names[1] {
				schemaFor[row](t, engine(t, gowalker.WithFieldResolver(resolver)))
			}
		})
	}
	s := schemaFor[struct{ S int }](t, engine(t, gowalker.WithCaseFoldNames()))
	_, ok := s.Root().Lookup("ſ")
	if !ok {
		t.Fatal("lookup differs from collision checking")
	}
}

func TestAtomicPolicyStopsNamedTraversal(t *testing.T) {
	e := engine(t, gowalker.WithAtomicType(func(typ reflect.Type) bool {
		classify := typ == reflect.TypeFor[time.Time]()
		return classify
	}), gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		if sf.PkgPath == "time" {
			t.Fatal("resolver called inside atomic type")
		}
		return gowalker.FieldRule{}, nil
	}))
	s := schemaFor[struct{ When *time.Time }](t, e)
	f, _ := s.Root().Lookup("When")
	unexpected := !f.Shape().Elem().Atomic() || len(f.Shape().Elem().Fields()) != 0 || len(f.Shape().Elem().DeclaredFields()) == 0
	if unexpected {
		t.Fatal("atomic/raw metadata contract")
	}
	_, err := s.ResolveText("When.wall")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestCacheAndConcurrentPublication(t *testing.T) {
	e := engine(t, gowalker.WithCacheCapacity(1))
	const workers = 32
	results := make(chan *gowalker.Schema, workers)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			s, err := e.Compile[recursive]()
			if err != nil {
				t.Error(err)
				return
			}
			f, ok := s.Root().Lookup("Next")
			unexpected := !ok || f.Shape().Elem() != s.Root()
			if unexpected {
				t.Error("partially published graph")
			}
			results <- s
		})
	}
	group.Wait()
	close(results)
	first := schemaFor[recursive](t, e)
	for s := range results {
		if s != first {
			t.Fatal("cache failed to converge")
		}
	}
	fullFirst, fullSecond := schemaFor[int](t, e), schemaFor[int](t, e)
	if fullFirst == fullSecond {
		t.Fatal("capacity exceeded")
	}
	uncached := engine(t, gowalker.WithCacheCapacity(0))
	uncachedFirst, uncachedSecond := schemaFor[int](t, uncached), schemaFor[int](t, uncached)
	if uncachedFirst == uncachedSecond {
		t.Fatal("zero capacity cached")
	}
}

func TestCompileErrorsAndBudgets(t *testing.T) {
	for _, options := range [][]gowalker.Option{{nil}, {gowalker.WithFieldResolver(nil)}, {gowalker.WithAtomicType(nil)}, {gowalker.WithCacheCapacity(-1)}, {gowalker.WithLimits(gowalker.Limits{})}} {
		_, err := gowalker.New(options...)
		if !errors.Is(err, gowalker.ErrSchema) {
			t.Fatal(err)
		}
	}
	_, compileTypeErr := (*gowalker.Engine)(nil).CompileType(reflect.TypeFor[int]())
	if !errors.Is(compileTypeErr, gowalker.ErrType) {
		t.Fatal(compileTypeErr)
	}
	_, e := new(gowalker.Engine).CompileType(reflect.TypeFor[int]())
	if !errors.Is(e, gowalker.ErrType) {
		t.Fatal(e)
	}
	_, nilTypeErr := engine(t).CompileType(nil)
	if !errors.Is(nilTypeErr, gowalker.ErrType) {
		t.Fatal(nilTypeErr)
	}
	for _, limits := range []gowalker.Limits{
		{MaxTypes: 1, MaxFields: 100, MaxDepth: 10, MaxPathSteps: 10},
		{MaxTypes: 100, MaxFields: 1, MaxDepth: 10, MaxPathSteps: 10},
		{MaxTypes: 100, MaxFields: 100, MaxDepth: 1, MaxPathSteps: 10},
	} {
		_, err := engine(t, gowalker.WithLimits(limits)).Compile[struct{ P **int }]()
		if !errors.Is(err, gowalker.ErrLimit) {
			t.Fatal(err)
		}
	}
	cause := errors.New("consumer policy failed")
	_, err := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) { return gowalker.FieldRule{}, cause })).Compile[struct{ N int }]()
	if !errors.Is(err, cause) || !errors.Is(err, gowalker.ErrSchema) {
		t.Fatal(err)
	}
}

func TestBudgetBoundaries(t *testing.T) {
	limits := gowalker.DefaultLimits()
	limits.MaxTypes, limits.MaxFields = 2, 4
	schemaFor[struct{ A, B int }](t, engine(t, gowalker.WithLimits(limits)))
	limits.MaxFields = 3
	_, err := engine(t, gowalker.WithLimits(limits)).Compile[struct{ A, B int }]()
	if !errors.Is(err, gowalker.ErrLimit) {
		t.Fatal(err)
	}
	limits = gowalker.DefaultLimits()
	typ := reflect.TypeFor[int]()
	for range limits.MaxDepth {
		typ = reflect.PointerTo(typ)
	}
	_, err = engine(t).CompileType(typ)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine(t).CompileType(reflect.PointerTo(typ))
	if !errors.Is(err, gowalker.ErrLimit) {
		t.Fatal(err)
	}
}

type declBase struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	//lint:ignore U1000 reflection fixture for a private field
	secret string
	Notes  string `json:"-"`
}

type declRow struct {
	declBase
	Name     string `json:"name"`
	Password string `json:"-" db:"password_hash"`
	Skipped  int    `json:"-"`
	//lint:ignore U1000 reflection fixture for a private field
	internal int
}

type listed struct {
	state  gowalker.DeclarationState
	goName string
	index  []int
}

func listing(t *testing.T, shape *gowalker.Shape) []listed {
	t.Helper()
	var got []listed
	for _, d := range shape.Declarations() {
		if (d.Field == nil) != (d.State == gowalker.Skipped) {
			t.Errorf("%s: state %v with field %v", d.GoField.Name, d.State, d.Field)
		}
		got = append(got, listed{d.State, d.GoField.Name, d.Index})
	}
	return got
}

// Declarations lists the owner's fields and, after each inlined struct, its
// fields, with what the view made of each and the route from the owner.
func TestDeclarations(t *testing.T) {
	schema := schemaFor[declRow](t, engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden())))
	got := listing(t, schema.Root())
	want := []listed{
		{gowalker.InlineOwner, "declBase", []int{0}},
		{gowalker.Named, "ID", []int{0, 0}},
		{gowalker.Shadowed, "Name", []int{0, 1}},
		{gowalker.Skipped, "secret", []int{0, 2}},
		{gowalker.Unnamed, "Notes", []int{0, 3}},
		{gowalker.Named, "Name", []int{1}},
		{gowalker.Unnamed, "Password", []int{2}},
		{gowalker.Unnamed, "Skipped", []int{3}},
		{gowalker.Skipped, "internal", []int{4}},
	}
	if !slices.EqualFunc(got, want, func(a, b listed) bool {
		eq := a.state == b.state && a.goName == b.goName && slices.Equal(a.index, b.index)
		return eq
	}) {
		t.Fatalf("declarations\n got %v\nwant %v", got, want)
	}
	for _, d := range schema.Root().Declarations() {
		unexpected := d.GoField.Name == "Notes" && (d.DeclaringType != reflect.TypeFor[declBase]() || len(d.InlineParents) != 1 || d.InlineParents[0].Name != "declBase")
		if unexpected {
			t.Errorf("Notes: declared by %v through %v", d.DeclaringType, d.InlineParents)
		}
	}
	// Without KeepHidden the hidden fields are skipped.
	plain := schemaFor[declRow](t, engine(t, gowalker.WithJSONFields("json")))
	for _, d := range plain.Root().Declarations() {
		if d.State == gowalker.Unnamed {
			t.Errorf("%s kept without KeepHidden", d.GoField.Name)
		}
	}
}

// A field kept without a name claims no name and is reached by no path or
// walk; AccessField reads and writes it.
func TestUnnamedFields(t *testing.T) {
	schema := schemaFor[declRow](t, engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden())))
	var names []string
	for _, f := range schema.Root().Fields() {
		names = append(names, f.Name())
	}
	want := []string{"id", "name"}
	if !slices.Equal(names, want) {
		t.Fatalf("Fields %q, want %q", names, want)
	}
	var password *gowalker.Field
	for _, d := range schema.Root().Declarations() {
		if d.GoField.Name == "Password" {
			password = d.Field
		}
	}
	passwordName := password.Name()
	if passwordName != "" {
		t.Fatalf("an unnamed field is named %q", password.Name())
	}
	for _, name := range []string{"", "Password", "password_hash"} {
		_, ok := schema.Root().Lookup(name)
		if ok {
			t.Errorf("Lookup(%q) found an unnamed field", name)
		}
	}
	a, err := schema.AccessField(password)
	if err != nil {
		t.Fatal(err)
	}
	row := declRow{Password: "hash"}
	got, err := a.GetAs[string](&row)
	if err != nil || got != "hash" {
		t.Fatalf("read %q, %v", got, err)
	}
	err = a.Set(&row, "next")
	if err != nil || row.Password != "next" {
		t.Fatalf("wrote %q, %v", row.Password, err)
	}
	again, err := schema.AccessField(password)
	if err != nil || again != a {
		t.Errorf("accessor not reused: %v", err)
	}
	var visited []string
	err = schema.WalkValue(row, func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Field != nil {
			visited = append(visited, v.Field.GoField().Name)
		}
		return gowalker.Continue, nil
	})
	if err != nil || slices.Contains(visited, "Password") {
		t.Errorf("walk visited %q, %v", visited, err)
	}
	// An unnamed field of an inlined struct is reached by its whole route.
	var notes *gowalker.Field
	for _, d := range schema.Root().Declarations() {
		if d.GoField.Name == "Notes" {
			notes = d.Field
		}
	}
	na, err := schema.AccessField(notes)
	if err != nil {
		t.Fatal(err)
	}
	err = na.Set(&row, "kept")
	if err != nil || row.Notes != "kept" {
		t.Fatalf("wrote %q, %v", row.Notes, err)
	}
	// A nested section lists its own declarations; an unnamed field is a
	// leaf even where sections nest.
	type holder struct {
		Row  declRow `json:"row"`
		Blob declRow `json:"-"`
	}
	nested := schemaFor[holder](t, engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden(), gowalker.NestedFields())))
	ds := nested.Root().Declarations()
	unexpected := len(ds) != 2 || ds[1].State != gowalker.Unnamed || len(ds[1].Field.Shape().Declarations()) != 0
	if unexpected {
		t.Fatalf("holder declarations %v", ds)
	}
	gotLen := len(ds[0].Field.Shape().Declarations())
	if gotLen != 9 {
		t.Errorf("row lists %d declarations, want 9", gotLen)
	}
	// A shadowed field's handle reaches no accessor.
	for _, d := range schema.Root().Declarations() {
		if d.State == gowalker.Shadowed {
			_, err = schema.AccessField(d.Field)
			if !errors.Is(err, gowalker.ErrPath) {
				t.Errorf("shadowed %s: %v", d.GoField.Name, err)
			}
		}
	}
}

// DropTies marks the fields at the tie's rank Tied and deeper rivals Shadowed.
func TestDeclarations_Tied(t *testing.T) {
	schema, err := engine(t, gowalker.WithJSONFields("json"), gowalker.DropTies()).CompileType(deepTieType)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]gowalker.DeclarationState{}
	for _, d := range schema.Root().Declarations() {
		if d.GoField.Name == "X" {
			states[d.DeclaringType.Name()] = d.State
		}
	}
	want := map[string]gowalker.DeclarationState{"TieA": gowalker.Tied, "TieB": gowalker.Tied, "DeepX": gowalker.Shadowed}
	if !reflect.DeepEqual(states, want) {
		t.Errorf("states %v, want %v", states, want)
	}
}

// An unnamed rule takes no name, alias or inlining.
func TestFieldRule_UnnamedRefusesNames(t *testing.T) {
	for name, rule := range map[string]gowalker.FieldRule{
		"name":   {Unnamed: true, Name: "x"},
		"alias":  {Unnamed: true, Aliases: []string{"x"}},
		"inline": {Unnamed: true, Inline: true},
	} {
		e := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) { return rule, nil }))
		_, err := e.Compile[struct{ declBase }]()
		if !errors.Is(err, gowalker.ErrSchema) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Skip still takes precedence.
	e := engine(t, gowalker.WithFieldResolver(func(reflect.StructField) (gowalker.FieldRule, error) {
		resolver := gowalker.FieldRule{Unnamed: true, Name: "x", Skip: true}
		return resolver, nil
	}))
	_, err := e.Compile[declBase]()
	if err != nil {
		t.Error(err)
	}
}

type selectorInner struct {
	ID int
}

type selectorMid struct {
	selectorInner
}

type selectorSection struct {
	Port int `col:"port"`
}

type selectorRow struct {
	selectorMid
	Name    string
	Section selectorSection `col:"section,inline"`
}

// lookup is the root field of s named name, failing the test without one.
func lookup(t *testing.T, s *gowalker.Schema, name string) *gowalker.Field {
	t.Helper()
	f, ok := s.Root().Lookup(name)
	if !ok {
		t.Fatalf("%s has no field %q", s.Type(), name)
	}
	return f
}

func TestFieldGoSelectorNamesTheInlineParents(t *testing.T) {
	json := schemaFor[selectorRow](t, engine(t, gowalker.WithJSONFields("json")))
	assert.Equal(t, "selectorMid.selectorInner.ID", lookup(t, json, "ID").GoSelector())
	assert.Equal(t, "Name", lookup(t, json, "Name").GoSelector())

	// A resolver may inline a named field: its name is a selector step too.
	inlined := schemaFor[selectorRow](t, engine(t, gowalker.WithFieldResolver(tagged("col"))))
	assert.Equal(t, "Section.Port", lookup(t, inlined, "port").GoSelector())
}

type allocHidden struct {
	Hidden int
}

type allocValue struct {
	ByValue int
}

type AllocExported struct {
	Exported int
}

type AllocOuter struct {
	*allocDeep
}

type allocDeep struct {
	Deep int
}

type allocRow struct {
	*allocHidden
	allocValue
	*AllocExported
	*AllocOuter
}

func TestUnallocatableParentIsTheFirstUnexportedPointer(t *testing.T) {
	s := schemaFor[allocRow](t, engine(t, gowalker.WithJSONFields("json")))
	for _, tc := range []struct {
		field  string
		parent string
	}{
		{"Hidden", "allocHidden"},
		{"ByValue", ""},
		{"Exported", ""},
		// AllocOuter can be allocated; the pointer inside it cannot.
		{"Deep", "allocDeep"},
	} {
		parent, ok := lookup(t, s, tc.field).UnallocatableParent()
		assert.Equal(t, tc.parent != "", ok, tc.field)
		assert.Equal(t, tc.parent, parent.Name, tc.field)
	}

	declared := map[string]string{}
	for _, d := range s.Root().Declarations() {
		parent, ok := d.UnallocatableParent()
		if ok {
			declared[d.GoField.Name] = parent.Name
		}
	}
	assert.Equal(t, map[string]string{"Hidden": "allocHidden", "Deep": "allocDeep"}, declared)
}

// The rule is what a write meets: a nil unexported pointer cannot be
// allocated while an exported one can, and a field below a non-nil
// unexported pointer is settable.
func TestUnallocatableParentMatchesWrites(t *testing.T) {
	s := schemaFor[allocRow](t, engine(t, gowalker.WithJSONFields("json")))
	set := func(row *allocRow, name string) error {
		t.Helper()
		a, err := s.AccessName(name)
		if err != nil {
			t.Fatal(err)
		}
		err = a.Set(row, 1, gowalker.WithPointerAllocation())
		return err
	}

	var fresh allocRow
	assert.ErrorIs(t, set(&fresh, "Hidden"), gowalker.ErrAccess)
	assert.ErrorIs(t, set(&fresh, "Deep"), gowalker.ErrAccess)
	assert.NoError(t, set(&fresh, "Exported"))
	assert.Equal(t, 1, fresh.Exported)

	present := allocRow{allocHidden: &allocHidden{}}
	assert.NoError(t, set(&present, "Hidden"))
	assert.Equal(t, 1, present.Hidden)
}

type matchUpperFirst struct {
	Upper int `json:"K"`
	Lower int `json:"k"`
}

type matchLowerFirst struct {
	Lower int `json:"k"`
	Upper int `json:"K"`
}

// matchOrbits names fields by runes whose simple-fold orbits hold more than
// two runes, or none beside the rune itself.
type matchOrbits struct {
	S      int `json:"s"`
	Sigma  int `json:"σ"`
	Dz     int `json:"ǆ"`
	Dotted int `json:"İ"`
	Sharp  int `json:"ß"`
}

type matchInner struct {
	Alpha int `json:"alpha"`
	Beta  int `json:"beta"`
	Delta int `json:"delta"`
	Zeta  int `json:"zeta"`
}

type MatchPointerInner struct {
	Gamma int `json:"gamma"`
	Zeta  int `json:"ZETA"`
}

// matchPromoted has promoted names that fold like shallower fields' declared
// after them, a promoted field its own field shadows, and two promoted names
// at one depth that fold alike.
type matchPromoted struct {
	matchInner
	*MatchPointerInner
	ALPHA int `json:"ALPHA"`
	Beta  int `json:"beta"`
	GAMMA int `json:"GAMMA"`
}

type matchPromotedLast struct {
	ALPHA int `json:"ALPHA"`
	matchInner
}

type matchTieA struct{ ID int }

type matchTieB struct{ ID int }

// matchTied drops the tied ID fields, so a member spelled ID folds to id.
type matchTied struct {
	matchTieA
	matchTieB
	Lower int `json:"id"`
}

type matchStrict struct {
	Name  int `json:"name,case:strict"`
	Upper int `json:"NAME"`
	Other int `json:"other,case:ignore"`
	Last  int `json:"last,omitempty,case:strict"`
}

// decodedField is the field of shape, typ's, that encoding/json decodes a
// member named name into, or nil.
func decodedField(t testing.TB, shape *gowalker.Shape, typ reflect.Type, name string) *gowalker.Field {
	t.Helper()
	doc, err := json.Marshal(map[string]int{name: 1})
	if err != nil {
		t.Fatal(err)
	}
	v := reflect.New(typ).Elem()
	err = json.Unmarshal(doc, v.Addr().Interface())
	if err != nil {
		t.Fatalf("%s: %v", doc, err)
	}
	for _, f := range shape.Fields() {
		fv, fieldByIndexErrErr := v.FieldByIndexErr(f.Index())
		matched := fieldByIndexErrErr == nil && fv.Int() == 1
		if matched {
			return f
		}
	}
	return nil
}

// checkMatch compares shape's Match of name, and MatchBytes, with the field
// encoding/json decodes the member into.
func checkMatch(t testing.TB, shape *gowalker.Shape, typ reflect.Type, name string) {
	t.Helper()
	want, wantMatch := decodedField(t, shape, typ, name), gowalker.NoMatch
	switch {
	case want != nil && want.Name() == name:
		wantMatch = gowalker.ExactMatch
	case want != nil:
		wantMatch = gowalker.FoldedMatch
	}
	got, match := shape.Match(name)
	if got != want || match != wantMatch {
		t.Errorf("%v: Match(%q) = %s %s, want %s %s", typ, name, goName(got), match, goName(want), wantMatch)
	}
	got, match = shape.MatchBytes([]byte(name))
	if got != want || match != wantMatch {
		t.Errorf("%v: MatchBytes(%q) = %s %s, want %s %s", typ, name, goName(got), match, goName(want), wantMatch)
	}
}

// goName is the route of f's Go field names, or "" for nil.
func goName(f *gowalker.Field) string {
	if f == nil {
		return ""
	}
	var route []string
	for _, parent := range f.InlineParents() {
		route = append(route, parent.Name)
	}
	name := strings.Join(append(route, f.GoField().Name), ".")
	return name
}

var matchTypes = []reflect.Type{ //nolint:gochecknoglobals // immutable fixture
	reflect.TypeFor[matchUpperFirst](),
	reflect.TypeFor[matchLowerFirst](),
	reflect.TypeFor[matchOrbits](),
	reflect.TypeFor[matchPromoted](),
	reflect.TypeFor[matchPromotedLast](),
	reflect.TypeFor[matchTied](),
	reflect.TypeFor[matchStrict](),
}

// matchProbes are names whose folds relate them to the fixtures' names in
// ways lowercasing does not: the Kelvin sign, long s, final sigma, a
// titlecase digraph, dotted and dotless i, capital sharp s.
var matchProbes = []string{ //nolint:gochecknoglobals // immutable fixture
	"K", "k", "\u212a", "s", "S", "\u017f", "Σ", "σ", "ς", "Ǆ", "ǅ", "ǆ",
	"İ", "i", "I", "ı", "ß", "ẞ", "SS", "alpha", "Alpha", "ALPHA", "aLPHA",
	"beta", "BETA", "gamma", "Gamma", "GAMMA", "Delta", "Zeta", "id", "Id", "ID",
	"Name", "NAME", "OTHER", "LAST", "unknown", "",
}

func TestShapeMatch_AgreesWithEncodingJSON(t *testing.T) {
	e := engine(t, gowalker.WithJSONFields("json"), gowalker.DropTies())
	for _, typ := range matchTypes {
		schema, err := e.CompileType(typ)
		if err != nil {
			t.Fatalf("%v: %v", typ, err)
		}
		names := append([]string(nil), matchProbes...)
		for _, f := range schema.Root().Fields() {
			names = append(names, f.Name(), strings.ToUpper(f.Name()), strings.ToLower(f.Name()))
		}
		for _, name := range names {
			checkMatch(t, schema.Root(), typ, name)
		}
	}
}

func TestShapeMatch_SpellingsOfOneName(t *testing.T) {
	for _, tt := range []struct {
		name  string
		typ   reflect.Type
		probe string
		field string
		match gowalker.NameMatch
	}{
		{"upper exact", reflect.TypeFor[matchUpperFirst](), "K", "Upper", gowalker.ExactMatch},
		{"lower exact", reflect.TypeFor[matchUpperFirst](), "k", "Lower", gowalker.ExactMatch},
		{"kelvin folds to the first declared", reflect.TypeFor[matchUpperFirst](), "\u212a", "Upper", gowalker.FoldedMatch},
		{"kelvin folds to the first declared, lower first", reflect.TypeFor[matchLowerFirst](), "\u212a", "Lower", gowalker.FoldedMatch},
		{"long s", reflect.TypeFor[matchOrbits](), "\u017f", "S", gowalker.FoldedMatch},
		{"final sigma", reflect.TypeFor[matchOrbits](), "ς", "Sigma", gowalker.FoldedMatch},
		{"titlecase digraph", reflect.TypeFor[matchOrbits](), "ǅ", "Dz", gowalker.FoldedMatch},
		{"capital sharp s", reflect.TypeFor[matchOrbits](), "ẞ", "Sharp", gowalker.FoldedMatch},
		{"sharp s is not ss", reflect.TypeFor[matchOrbits](), "SS", "", gowalker.NoMatch},
		{"dotted capital i is not i", reflect.TypeFor[matchOrbits](), "i", "", gowalker.NoMatch},
		{"a shallower field declared after a promoted one", reflect.TypeFor[matchPromoted](), "Alpha", "ALPHA", gowalker.FoldedMatch},
		{"a shallower field declared first", reflect.TypeFor[matchPromotedLast](), "Alpha", "ALPHA", gowalker.FoldedMatch},
		{"through a pointer embed, below a shallower field", reflect.TypeFor[matchPromoted](), "Gamma", "GAMMA", gowalker.FoldedMatch},
		{"a promoted field nothing shallower folds like", reflect.TypeFor[matchPromoted](), "DELTA", "matchInner.Delta", gowalker.FoldedMatch},
		{"promoted at one depth, the first declared", reflect.TypeFor[matchPromoted](), "Zeta", "matchInner.Zeta", gowalker.FoldedMatch},
		{"shadowing field", reflect.TypeFor[matchPromoted](), "BETA", "Beta", gowalker.FoldedMatch},
		{"tied fields fold nothing", reflect.TypeFor[matchTied](), "ID", "Lower", gowalker.FoldedMatch},
		{"case:strict exact", reflect.TypeFor[matchStrict](), "name", "Name", gowalker.ExactMatch},
		{"case:strict passes its fold on", reflect.TypeFor[matchStrict](), "Name", "Upper", gowalker.FoldedMatch},
		{"case:strict alone folds nothing", reflect.TypeFor[matchStrict](), "LAST", "", gowalker.NoMatch},
		{"case:ignore folds", reflect.TypeFor[matchStrict](), "OTHER", "Other", gowalker.FoldedMatch},
		{"unknown", reflect.TypeFor[matchPromoted](), "epsilon", "", gowalker.NoMatch},
		{"longer than any fold", reflect.TypeFor[matchPromoted](), strings.Repeat("alpha", 200), "", gowalker.NoMatch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			schema, err := engine(t, gowalker.WithJSONFields("json"), gowalker.DropTies()).CompileType(tt.typ)
			if err != nil {
				t.Fatal(err)
			}
			f, match := schema.Root().Match(tt.probe)
			got := goName(f)
			if got != tt.field || match != tt.match {
				t.Errorf("Match(%q) = %q %s, want %q %s", tt.probe, got, match, tt.field, tt.match)
			}
		})
	}
}

type matchProbe struct {
	probe string
	field string
	match gowalker.NameMatch
}

func checkProbes(t *testing.T, shape *gowalker.Shape, probes []matchProbe) {
	t.Helper()
	for _, tt := range probes {
		f, match := shape.Match(tt.probe)
		got := goName(f)
		if got != tt.field || match != tt.match {
			t.Errorf("Match(%q) = %q %s, want %q %s", tt.probe, got, match, tt.field, tt.match)
		}
	}
}

type matchAliased struct {
	A int `db:"a"`
	B int `db:"k"`
}

// aliasK gives the field named a the alias K, which folds like k.
func aliasK(sf reflect.StructField) (gowalker.FieldRule, error) {
	rule := gowalker.FieldRule{Name: sf.Tag.Get("db")}
	if rule.Name == "a" {
		rule.Aliases = []string{"K"}
	}
	return rule, nil
}

func TestShapeMatch_Aliases(t *testing.T) {
	root := schemaFor[matchAliased](t, engine(t, gowalker.WithFieldResolver(aliasK))).Root()
	checkProbes(t, root, []matchProbe{
		{"K", "A", gowalker.ExactMatch},
		{"k", "B", gowalker.ExactMatch},
		{"A", "A", gowalker.FoldedMatch},
		// A is declared first, so its alias takes the fold B's name shares.
		{"\u212a", "A", gowalker.FoldedMatch},
		{"x", "", gowalker.NoMatch},
	})
}

type matchFolding struct {
	Port int `db:"port"`
	Host int `db:"Host"`
}

func TestShapeMatch_CaseFoldNames(t *testing.T) {
	resolver := func(sf reflect.StructField) (gowalker.FieldRule, error) {
		rule := gowalker.FieldRule{Name: sf.Tag.Get("db")}
		if rule.Name == "port" {
			rule.Aliases = []string{"listen_port"}
		}
		return rule, nil
	}
	root := schemaFor[matchFolding](t, engine(t, gowalker.WithFieldResolver(resolver), gowalker.WithCaseFoldNames())).Root()
	probes := []matchProbe{
		{"port", "Port", gowalker.ExactMatch},
		{"PORT", "Port", gowalker.FoldedMatch},
		{"listen_port", "Port", gowalker.ExactMatch},
		{"LISTEN_PORT", "Port", gowalker.FoldedMatch},
		{"Host", "Host", gowalker.ExactMatch},
		{"host", "Host", gowalker.FoldedMatch},
		{"user", "", gowalker.NoMatch},
		{strings.Repeat("port", 100), "", gowalker.NoMatch},
	}
	checkProbes(t, root, probes)
	for _, tt := range probes {
		f, _ := root.Match(tt.probe)
		rootLookup, ok := root.Lookup(tt.probe)
		if rootLookup != f || ok != (f != nil) {
			t.Errorf("Lookup(%q) = %q, want Match's %q", tt.probe, goName(rootLookup), goName(f))
		}
	}
}

type matchStrictFolding struct {
	Name int `json:"name,case:strict"`
	Port int `json:"port"`
}

// Under WithCaseFoldNames, Lookup folds every name; Match still matches a
// case:strict field only exactly, as encoding/json does.
func TestShapeMatch_CaseStrictUnderCaseFoldNames(t *testing.T) {
	root := schemaFor[matchStrictFolding](t, engine(t, gowalker.WithJSONFields("json"), gowalker.WithCaseFoldNames())).Root()
	checkProbes(t, root, []matchProbe{
		{"name", "Name", gowalker.ExactMatch},
		{"NAME", "", gowalker.NoMatch},
		{"PORT", "Port", gowalker.FoldedMatch},
	})
	f, ok := root.Lookup("NAME")
	unexpected := !ok || goName(f) != "Name"
	if unexpected {
		t.Errorf("Lookup(NAME) = %q, want Name", goName(f))
	}
}

type matchHolder struct {
	Items   []matchInner
	Started time.Time
}

func TestShapeMatch_NonStructShapesMatchNothing(t *testing.T) {
	isTime := func(t reflect.Type) bool {
		isTime := t == reflect.TypeFor[time.Time]()
		return isTime
	}
	schema := schemaFor[*matchHolder](t, engine(t, gowalker.WithJSONFields("json", gowalker.NestedFields()), gowalker.WithAtomicType(isTime)))
	items, _ := schema.Root().Elem().Lookup("Items")
	started, _ := schema.Root().Elem().Lookup("Started")
	for _, shape := range []*gowalker.Shape{schema.Root(), items.Shape(), started.Shape()} {
		f, match := shape.Match("Items")
		if f != nil || match != gowalker.NoMatch {
			t.Errorf("%v: Match = %q %s, want nothing", shape.Type(), goName(f), match)
		}
	}
	checkProbes(t, items.Shape().Elem(), []matchProbe{{"ALPHA", "Alpha", gowalker.FoldedMatch}})
}

func TestShapeMatch_AllocatesNothing(t *testing.T) {
	if raceEnabled {
		t.Skip("the race detector's instrumentation allocates")
	}
	// Long folds to exactly 128 bytes. A miss can cross that limit by a whole rune.
	type longNamed struct {
		Long  int `json:"ǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆǆ"`
		Short int `json:"short"`
	}
	exact := schemaFor[longNamed](t, engine(t, gowalker.WithJSONFields("json"))).Root()
	folding := schemaFor[longNamed](t, engine(t, gowalker.WithJSONFields("json"), gowalker.WithCaseFoldNames())).Root()
	probes := []string{
		strings.Repeat("ǆ", 64), strings.Repeat("Ǆ", 64), strings.Repeat("x", 100),
		strings.Repeat("x", 127) + "ǆ", strings.Repeat("x", 125) + "\U00010400",
		strings.Repeat("x", 10000), "short", "SHORT", "nope",
	}
	for _, shape := range []*gowalker.Shape{exact, folding} {
		for _, probe := range probes {
			bytes := []byte(probe)
			allocs := testing.AllocsPerRun(20, func() { shape.Match(probe) })
			if allocs != 0 {
				t.Errorf("Match(%.20q) allocates %v", probe, allocs)
			}
			allocs = testing.AllocsPerRun(20, func() { shape.MatchBytes(bytes) })
			if allocs != 0 {
				t.Errorf("MatchBytes(%.20q) allocates %v", probe, allocs)
			}
			allocs = testing.AllocsPerRun(20, func() { shape.Lookup(probe) })
			if allocs != 0 {
				t.Errorf("Lookup(%.20q) allocates %v", probe, allocs)
			}
		}
	}
}

func TestNameMatch_String(t *testing.T) {
	for match, want := range map[gowalker.NameMatch]string{
		gowalker.NoMatch: "NoMatch", gowalker.ExactMatch: "ExactMatch", gowalker.FoldedMatch: "FoldedMatch", 9: "NameMatch(9)",
	} {
		got := match.String()
		if got != want {
			t.Errorf("%d: %q, want %q", match, got, want)
		}
	}
}

type OrdinalBase struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type ordinalDoc struct {
	OrdinalBase
	Name  string      `json:"name"`
	Note  string      `json:"-"`
	Inner OrdinalBase `json:"inner"`
	Z     int         `json:"z"`
}

// A field's Ordinal is its place in Fields, so a decoder keeps per-field
// state, such as which members it has met, in a slice of NumFields; a
// handle no view lists has none.
func TestFieldOrdinal(t *testing.T) {
	schema := schemaFor[ordinalDoc](t, engine(t, gowalker.WithJSONFields("json", gowalker.NestedFields(), gowalker.KeepHidden())))
	for _, shape := range []*gowalker.Shape{schema.Root(), schema.Root().Fields()[2].Shape()} {
		fields := shape.Fields()
		numFields := shape.NumFields()
		if numFields != len(fields) {
			t.Errorf("%v: NumFields %d, Fields %d", shape.Type(), shape.NumFields(), len(fields))
		}
		for i, f := range fields {
			ordinal := f.Ordinal()
			if ordinal != i {
				t.Errorf("%v: %s has ordinal %d, at %d in Fields", shape.Type(), f.GoSelector(), f.Ordinal(), i)
			}
		}
		for _, d := range shape.Declarations() {
			unexpected := d.Field != nil && d.State != gowalker.Named && d.Field.Ordinal() != -1
			if unexpected {
				t.Errorf("%v: the %s %s has ordinal %d", shape.Type(), d.State, d.GoField.Name, d.Field.Ordinal())
			}
		}
	}
	field, _ := schema.Root().Match("z")
	ordinal := field.Ordinal()
	if ordinal != 3 {
		t.Errorf("z has ordinal %d, want 3", field.Ordinal())
	}
	n := schema.Root().Fields()[0].Shape().NumFields()
	if n != 0 {
		t.Errorf("an int has %d fields", n)
	}
}
