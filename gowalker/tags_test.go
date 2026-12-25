package gowalker_test

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

func TestTaggedFieldsSelectionAndLiteralAccess(t *testing.T) {
	type embedded struct {
		Promoted int `db:"promoted"`
	}
	type payload struct {
		A int `db:"same"`
		B int `db:"same"`
	}
	type row struct {
		embedded
		ID      int     `db:"id.part,option" default:""`
		Data    payload `db:"payload"`
		Pointer *int    `db:"pointer"`
		Spaced  int     `db:" spaced "`
		Empty   int     `db:",option"`
		Skip    int     `db:"-,option"`
		Absent  int
		private int `db:"id.part"`
	}
	e := engine(t, gowalker.WithTaggedFields("db"))
	s := schemaFor[**row](t, e)
	owner := s.Root().Elem().Elem()
	got := len(owner.Fields())
	if got != 4 {
		t.Fatalf("selected %d fields", got)
	}
	f, _ := owner.Lookup("id.part")
	text, present := f.Tags().Lookup("default")
	if text != "" || !present {
		t.Fatal("lost explicit empty tag")
	}
	_, present = f.Tags().Lookup("env")
	if present {
		t.Fatal("invented absent tag")
	}
	a, err := s.AccessName("id.part")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.AccessField(f)
	if err != nil || a != again {
		t.Fatal("name and field did not share accessor", err)
	}
	r := &row{ID: 42, private: 99}
	got, err = a.GetAs[int](&r)
	if err != nil || got != 42 {
		t.Fatal(got, err)
	}
	r = nil
	gotA, err := a.Get(&r)
	if err != nil || gotA.State != gowalker.Missing {
		t.Fatal(gotA, err)
	}
	for _, name := range []string{"id", "ID", "promoted", "Empty", "Skip", "Absent", "spaced", "payload.same"} {
		_, accessNameErr := s.AccessName(name)
		if !errors.Is(accessNameErr, gowalker.ErrPath) {
			t.Fatalf("%q: %v", name, accessNameErr)
		}
	}
	_, err = s.AccessName(" spaced ")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.AccessName("pointer")
	if err != nil {
		t.Fatal(err)
	}
	r = &row{}
	gotP, err := p.GetAs[*int](&r)
	if err != nil || gotP != nil {
		t.Fatal(gotP, err)
	}
	_, err = s.ResolveText("payload.same")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
	_, err = e.Compile[payload]()
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Fatal("duplicate root names accepted", err)
	}
}

func TestAccessNameAliasesAndInvalidRoots(t *testing.T) {
	e := engine(t, gowalker.WithFieldResolver(func(sf reflect.StructField) (gowalker.FieldRule, error) {
		resolver := gowalker.FieldRule{Name: sf.Name, Aliases: []string{"alias"}}
		return resolver, nil
	}), gowalker.WithCaseFoldNames())
	s := schemaFor[struct{ ID int }](t, e)
	a, err := s.AccessName("ALIAS")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.AccessName("id")
	if err != nil || a != b {
		t.Fatal("aliases did not reuse accessor", err)
	}
	_, err = schemaFor[int](t, e).AccessName("N")
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	type pointer *pointer
	_, err = schemaFor[pointer](t, e).AccessName("N")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
	atomic := engine(t, gowalker.WithAtomicType(func(reflect.Type) bool { return true }))
	_, err = schemaFor[struct{ N int }](t, atomic).AccessName("N")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestTaggedFieldsRejectInvalidTagKeys(t *testing.T) {
	for _, tag := range []string{"", "db:", "has space", "has\"quote", "db\x7f", "db\n"} {
		_, err := gowalker.New(gowalker.WithTaggedFields(tag))
		if !errors.Is(err, gowalker.ErrSchema) {
			t.Fatalf("%q: %v", tag, err)
		}
	}
}

// TagKeys lists the keys reflect.StructTag reads, and refuses a tag it
// stops reading early or a key it reads only once.
func TestTagKeys(t *testing.T) {
	for _, tc := range []struct {
		tag    reflect.StructTag
		keys   []string
		offset int
		key    string
	}{
		{tag: ``, keys: nil, offset: -1},
		{tag: `json:"a"`, keys: []string{"json"}, offset: -1},
		{tag: `json:"a" db:"b"  query:"filter,sort" `, keys: []string{"json", "db", "query"}, offset: -1},
		{tag: `json:"a"db:"b"`, keys: []string{"json", "db"}, offset: -1},
		{tag: `x:"a\"b"`, keys: []string{"x"}, offset: -1},
		{tag: `json:"a" query: "filter"`, offset: 9},
		{tag: `json:"a" query`, offset: 9},
		{tag: `json:"a`, offset: 5},
		{tag: `json:a`, offset: 0},
		{tag: "json:\"a\"\tdb:\"b\"", offset: 8},
		{tag: `json:"\q"`, offset: 5},
		{tag: `json:"a" db:"b" json:"c"`, offset: 16, key: "json"},
	} {
		keys, err := gowalker.TagKeys(tc.tag)
		if tc.offset < 0 {
			if err != nil || !slices.Equal(keys, tc.keys) {
				t.Errorf("%q: keys %q, err %v; want %q", tc.tag, keys, err, tc.keys)
			}
			for _, key := range keys {
				_, ok := tc.tag.Lookup(key)
				if !ok {
					t.Errorf("%q: reflect cannot read %q", tc.tag, key)
				}
			}
			continue
		}
		tagErr, ok := errors.AsType[*gowalker.TagError](err)
		if !ok || tagErr.Offset != tc.offset || tagErr.Key != tc.key || tagErr.Tag != tc.tag {
			t.Errorf("%q: %#v, want offset %d key %q", tc.tag, err, tc.offset, tc.key)
		}
	}
}

type tagKeysInner struct {
	Deep string `env:"DEEP" default:""`
}

// Every declaration, and every field handle, yields its tag's keys in order,
// including keys with empty values: named, unnamed, inline owner, promoted,
// shadowed and skipped fields alike.
func TestTagKeys_OnDeclarationsAndFields(t *testing.T) {
	type row struct {
		ID           int    `json:"id" db:"id,pk" query:"filter"`
		Hidden       string `json:"-" db:"hidden"`
		Plain        int
		tagKeysInner `json:",inline" note:""`
		Deep         string `json:"Deep" env:""`
		_            int    `db:"private" check:""`
	}
	schema := schemaFor[row](t, engine(t, gowalker.WithJSONFields("json", gowalker.KeepHidden())))
	want := map[string][]string{
		"ID": {"json", "db", "query"}, "Hidden": {"json", "db"}, "Plain": nil, "tagKeysInner": {"json", "note"},
		"row.Deep": {"json", "env"}, "tagKeysInner.Deep": {"env", "default"}, "_": {"db", "check"},
	}
	states := map[string]gowalker.DeclarationState{}
	for _, d := range schema.Root().Declarations() {
		name := d.GoField.Name
		if name == "Deep" {
			name = d.DeclaringType.Name() + ".Deep"
		}
		states[name] = d.State
		got := slices.Collect(d.TagKeys())
		if !slices.Equal(got, want[name]) {
			t.Errorf("%s declaration: keys %q, want %q", name, got, want[name])
		}
		if d.Field == nil {
			continue
		}
		got = slices.Collect(d.Field.TagKeys())
		if !slices.Equal(got, want[name]) {
			t.Errorf("%s field: keys %q, want %q", name, got, want[name])
		}
	}
	wantStates := map[string]gowalker.DeclarationState{
		"ID": gowalker.Named, "Hidden": gowalker.Unnamed, "Plain": gowalker.Named, "tagKeysInner": gowalker.InlineOwner,
		"row.Deep": gowalker.Named, "tagKeysInner.Deep": gowalker.Shadowed, "_": gowalker.Skipped,
	}
	if !maps.Equal(states, wantStates) {
		t.Errorf("states %v, want %v", states, wantStates)
	}
	for _, f := range schema.Root().DeclaredView() {
		got := slices.Collect(f.TagKeys())
		unexpected := !slices.Equal(got, want[f.GoField().Name]) && f.GoField().Name != "Deep"
		if unexpected {
			t.Errorf("%s declared view: keys %q", f.GoField().Name, got)
		}
	}
	// A copied declaration yields the same keys; one the caller builds, none.
	first := schema.Root().Declarations()[0]
	copied := first
	got := slices.Collect(copied.TagKeys())
	if !slices.Equal(got, want["ID"]) {
		t.Errorf("copied declaration: keys %q", got)
	}
	got = slices.Collect(gowalker.Declaration{GoField: first.GoField}.TagKeys())
	if got != nil {
		t.Errorf("built declaration: keys %q", got)
	}
	// What a caller does with a collected slice leaves the schema's keys alone.
	collected := slices.Collect(first.TagKeys())
	collected[0] = "changed"
	got = slices.Collect(schema.Root().Declarations()[0].TagKeys())
	if !slices.Equal(got, want["ID"]) {
		t.Errorf("keys changed through a collected slice: %q", got)
	}
}

// Compilation refuses a malformed or repeated tag on any field the engine
// reads, a skipped one included, naming the type and the field.
func TestCompileRefusesUnreadableTags(t *testing.T) {
	for _, field := range []reflect.StructField{
		{Name: "A", Type: reflect.TypeFor[string](), Tag: `json:"a" query: "filter,sort"`},
		{Name: "B", Type: reflect.TypeFor[string](), Tag: `json:"b" json:"c"`},
		{Name: "C", Type: reflect.TypeFor[string](), Tag: `json:"-" default:"x`},
		{Name: "d", Type: reflect.TypeFor[string](), PkgPath: "example.com/p", Tag: `db: "d"`},
	} {
		typ := reflect.StructOf([]reflect.StructField{{Name: "OK", Type: reflect.TypeFor[int](), Tag: `json:"ok"`}, field})
		for _, e := range []*gowalker.Engine{gowalker.Default(), engine(t, gowalker.WithJSONFields("json"))} {
			_, err := e.CompileType(typ)
			_, ok := errors.AsType[*gowalker.TagError](err)
			if !ok || !errors.Is(err, gowalker.ErrSchema) {
				t.Fatalf("%s: compiled: %v", field.Name, err)
			}
			unexpected := !strings.Contains(err.Error(), "field "+field.Name+":") || !strings.Contains(err.Error(), "struct { OK int; "+field.Name+" string }")
			if unexpected {
				t.Errorf("%s: %v does not name the field and type", field.Name, err)
			}
		}
	}
	// A leaf's own fields are not read, so their tags are not checked.
	opaque := reflect.StructOf([]reflect.StructField{{Name: "X", Type: reflect.TypeFor[int](), Tag: `bad tag`}})
	holder := reflect.StructOf([]reflect.StructField{{Name: "Leaf", Type: opaque, Tag: `json:"leaf"`}})
	_, err := engine(t, gowalker.WithJSONFields("json")).CompileType(holder)
	if err != nil {
		t.Errorf("a leaf's own tags were checked: %v", err)
	}
}

func TestMisspeltTagKey(t *testing.T) {
	known := []string{"default", "validate", "env", "envref", "filter_ops", "minitems", "maxitems"}
	for _, tc := range []struct {
		written string
		known   []string
		meant   string
	}{
		{"defualt", known, "default"},  // swapped
		{"defaul", known, "default"},   // deleted
		{"defaults", known, "default"}, // inserted
		{"dafault", known, "default"},  // replaced
		{"vaildate", known, "validate"},
		{"Default", known, "default"},
		{"DEFAULT", known, "default"},
		{"env_ref", known, "envref"},
		{"env-Ref", known, "envref"},
		{"filterOps", known, "filter_ops"},
		{"filter-ops", known, "filter_ops"},
		{"filter_op", known, "filter_ops"},
		{"minItems", known, "minitems"},
		// Equal under folding beats one edit, wherever the keys are listed.
		{"ABC", []string{"abd", "abc_"}, "abc_"},
		{"default", known, ""},
		{"filter_ops", known, ""},
		{"json", known, ""},
		{"yaml", known, ""},
		{"dfeualt", known, ""}, // two edits
		{"cba", []string{"abc"}, ""},
		{"badc", []string{"abcd"}, ""},
		{"a", []string{"abc"}, ""},
		{"x", nil, ""},
	} {
		meant, ok := gowalker.MisspeltTagKey(tc.written, tc.known)
		if meant != tc.meant || ok != (tc.meant != "") {
			t.Errorf("MisspeltTagKey(%q, %q) = %q, %v; want %q", tc.written, tc.known, meant, ok, tc.meant)
		}
	}
}

type spellEmbedded struct {
	Port int `defualt:"80"`
}

type spellRow struct {
	spellEmbedded
	Name  string `json:"name" defualt:"x" validte:"required"`
	Notes string `json:"-" defaults:"y"`
	//lint:ignore U1000 reflection fixture for a private field
	secret string `defualt:"z"`
	Clean  string `default:"ok" bson:"ok"`
}

type spellClean struct {
	Name string `json:"name" default:"x" validate:"required"`
}

// The sweep holds every declaration to the known keys, inlined, skipped and
// private ones included, and leaves choosing among them to the caller.
func TestShapeMisspeltTagKeys(t *testing.T) {
	known := []string{"default", "validate"}
	e := engine(t, gowalker.WithJSONFields("json"))
	type found struct {
		field     string
		state     gowalker.DeclarationState
		declaring reflect.Type
		written   string
		meant     string
	}
	var got []found
	for _, m := range schemaFor[spellRow](t, e).Root().MisspeltTagKeys(known) {
		got = append(got, found{m.GoField.Name, m.State, m.DeclaringType, m.Written, m.Meant})
	}
	embedded, row := reflect.TypeFor[spellEmbedded](), reflect.TypeFor[spellRow]()
	assert.Equal(t, []found{
		{"Port", gowalker.Named, embedded, "defualt", "default"},
		{"Name", gowalker.Named, row, "defualt", "default"},
		{"Name", gowalker.Named, row, "validte", "validate"},
		{"Notes", gowalker.Skipped, row, "defaults", "default"},
		{"secret", gowalker.Skipped, row, "defualt", "default"},
	}, got)

	assert.Equal(t, []gowalker.TagMisspelling(nil), schemaFor[spellClean](t, e).Root().MisspeltTagKeys(known))
}

// A returned declaration is the caller's copy, as Declarations returns it.
func TestShapeMisspeltTagKeysCopies(t *testing.T) {
	s := schemaFor[spellRow](t, engine(t, gowalker.WithJSONFields("json")))
	first := s.Root().MisspeltTagKeys([]string{"default"})
	first[0].Index[0] = 99
	first[0].InlineParents[0].Name = "changed"
	again := s.Root().MisspeltTagKeys([]string{"default"})
	assert.Equal(t, []int{0, 0}, again[0].Index)
	assert.Equal(t, "spellEmbedded", again[0].InlineParents[0].Name)
	assert.Equal(t, []string{"defualt"}, slices.Collect(again[0].TagKeys()))
}

// One edit is symmetric, at either end and in the middle.
func TestMisspeltTagKey_OneEdit(t *testing.T) {
	for _, pair := range [][2]string{
		{"abc", "abd"}, {"abc", "xbc"}, {"abc", "ab"}, {"abc", "bc"}, {"abc", "abcd"},
		{"abc", "bac"}, {"abc", "acb"}, {"ab", "ba"}, {"", "a"},
	} {
		for _, p := range [][2]string{pair, {pair[1], pair[0]}} {
			meant, ok := gowalker.MisspeltTagKey(p[0], []string{p[1]})
			if !ok || meant != p[1] {
				t.Errorf("%q is not one edit from %q", p[0], p[1])
			}
		}
	}
}
