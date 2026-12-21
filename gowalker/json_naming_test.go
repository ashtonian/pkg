package gowalker_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

// jsonNaming is encoding/json's field naming: Go names for untagged fields,
// promoted embedded structs, "-," as a name, collisions settled by depth.
func jsonNaming(t testing.TB) *gowalker.Engine {
	t.Helper()
	naming := engine(t, gowalker.WithJSONFields("json"))
	return naming
}

// The four options WithJSONFields fixes still compose to the same names for
// tags without reserved characters.
func TestJSONNaming_ComposedOptions(t *testing.T) {
	composed := engine(t, gowalker.WithTaggedFields("json",
		gowalker.UntaggedName(func(goName string) string { return goName }),
		gowalker.PromoteEmbedded(),
		gowalker.DashCommaName(),
	), gowalker.ResolveByDepth())
	for _, typ := range []reflect.Type{
		reflect.TypeFor[jsonShadow](), reflect.TypeFor[jsonRenamed](), reflect.TypeFor[jsonDeep](),
		reflect.TypeFor[jsonPointer](), reflect.TypeFor[jsonUnexported](), reflect.TypeFor[jsonTaggedWins](),
		reflect.TypeFor[jsonDash](), reflect.TypeFor[jsonDashOptions](),
	} {
		got, want := fieldNames(t, composed, typ), fieldNames(t, jsonNaming(t), typ)
		if !slices.Equal(got, want) {
			t.Errorf("%v: composed options name %q, WithJSONFields %q", typ, got, want)
		}
	}
}

type jsonBase struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

// jsonShadow's Name is shallower than jsonBase.Name.
type jsonShadow struct {
	jsonBase
	Name string `json:"name"`
}

// jsonRenamed's Label takes "name" from a different Go field.
type jsonRenamed struct {
	jsonBase
	Label string `json:"name"`
}

type jsonMiddle struct{ jsonBase }

// jsonDeep shadows a field promoted from depth 2.
type jsonDeep struct {
	jsonMiddle
	Enabled bool `json:"enabled"`
}

type jsonPointer struct {
	*jsonBase
	Name string `json:"name"`
}

type jsonInner struct {
	ID   int `json:"id"`
	Note string
}

// jsonUnexported promotes an unexported struct type's fields.
type jsonUnexported struct {
	jsonInner
	Note string
}

type jsonUntagged struct{ Kind string }

type jsonTaggedKind struct {
	Other string `json:"Kind"`
}

// jsonTaggedWins: at equal depth the tagged "Kind" beats the untagged one.
type jsonTaggedWins struct {
	jsonUntagged
	jsonTaggedKind
}

type jsonDash struct {
	//lint:ignore SA5008 the "-" name is what this test is about
	Comma     int `json:"-,"`
	Excluded  int `json:"-"`
	Untouched int
}

type jsonDashOptions struct {
	//lint:ignore SA5008 the "-" name is what this test is about
	Options int `json:"-,omitempty"`
}

// jsonSelf embeds itself.
type jsonSelf struct {
	*jsonSelf
	Name string `json:"name"`
}

// jsonRecA and jsonRecB embed each other; jsonRecB.A is shadowed in
// jsonRecA.
type jsonRecA struct {
	*jsonRecB
	A int `json:"a"`
}

type jsonRecB struct {
	*jsonRecA
	B int `json:"b"`
	A int `json:"a"`
}

// The fields are the members json.Marshal writes, and each reads the value
// written under its name.
func TestJSONNaming_TheMembersJSONWrites(t *testing.T) {
	e := jsonNaming(t)
	for _, value := range []any{
		jsonShadow{jsonBase{"inner", true}, "outer"},
		jsonRenamed{jsonBase{"inner", true}, "label"},
		jsonDeep{jsonMiddle{jsonBase{"deep", true}}, false},
		jsonPointer{&jsonBase{"inner", true}, "outer"},
		jsonUnexported{jsonInner{1, "inner"}, "outer"},
		jsonTaggedWins{jsonUntagged{"untagged"}, jsonTaggedKind{"tagged"}},
		jsonDash{Comma: 1, Excluded: 3, Untouched: 4},
		jsonDashOptions{Options: 2},
		jsonSelf{&jsonSelf{Name: "inner"}, "outer"},
		jsonRecA{&jsonRecB{B: 2, A: 9}, 1},
	} {
		t.Run(fmt.Sprintf("%T", value), func(t *testing.T) {
			data, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			var members map[string]json.RawMessage
			err = json.Unmarshal(data, &members)
			if err != nil {
				t.Fatal(err)
			}
			schema, err := e.CompileType(reflect.TypeOf(value))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, f := range schema.Root().Fields() {
				names = append(names, f.Name())
				accessor, err := schema.AccessName(f.Name())
				if err != nil {
					t.Fatal(err)
				}
				got, err := accessor.Get(value)
				if err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(got.Interface())
				if err != nil {
					t.Fatal(err)
				}
				name := f.Name()
				if string(encoded) != string(members[name]) {
					t.Errorf("%s reads %s; encoding/json writes %s", f.Name(), encoded, members[f.Name()])
				}
			}
			slices.Sort(names)
			want := slices.Sorted(maps.Keys(members))
			if !slices.Equal(names, want) {
				t.Errorf("fields %v; encoding/json writes %v", names, want)
			}
		})
	}
}

// TieA and TieB tie at depth 1 in tieType, which reflect builds: go vet
// refuses a struct declaring two fields one json name.
type TieA struct {
	X int `json:"x"`
}

type TieB struct {
	X int `json:"x"`
}

var tieType = reflect.StructOf([]reflect.StructField{
	{Name: "TieA", Type: reflect.TypeFor[TieA](), Anonymous: true},
	{Name: "TieB", Type: reflect.TypeFor[TieB](), Anonymous: true},
})

type jsonUntaggedA struct{ Y int }
type jsonUntaggedB struct{ Y int }

type jsonUntaggedTie struct {
	jsonUntaggedA
	jsonUntaggedB
}

// A tie encoding/json resolves by dropping both fields fails compilation,
// naming both.
func TestJSONNaming_TiesFail(t *testing.T) {
	e := jsonNaming(t)
	for _, tc := range []struct {
		typ           reflect.Type
		name          string
		first, second string
	}{
		{tieType, "x", "TieA.X", "TieB.X"},
		{reflect.TypeFor[jsonUntaggedTie](), "Y", "jsonUntaggedA.Y", "jsonUntaggedB.Y"},
	} {
		_, err := e.CompileType(tc.typ)
		if !errors.Is(err, gowalker.ErrSchema) {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		conflict, ok := errors.AsType[*gowalker.NameConflict](err)
		if !ok || conflict.Name != tc.name {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		want := fmt.Sprintf("fields %s and %s of %s both use the name %q", tc.first, tc.second, tc.typ, tc.name)
		got := conflict.Error()
		if got != want {
			t.Errorf("%s: %q, want %q", tc.typ, conflict.Error(), want)
		}
	}
}

// Under depth resolution a struct inlined inside itself contributes no
// fields the second time; its owner is still declared. Without it, the
// repeat's fields would claim their names again, which compilation refuses,
// naming the field.
func TestJSONNaming_InlinedInsideItself(t *testing.T) {
	var got []string
	for _, d := range schemaFor[jsonRecA](t, jsonNaming(t)).Root().Declarations() {
		got = append(got, fmt.Sprintf("%s %s.%s", d.State, d.DeclaringType.Name(), d.GoField.Name))
	}
	want := []string{
		"InlineOwner jsonRecA.jsonRecB",
		"InlineOwner jsonRecB.jsonRecA",
		"Named jsonRecB.B",
		"Shadowed jsonRecB.A",
		"Named jsonRecA.A",
	}
	if !slices.Equal(got, want) {
		t.Errorf("declarations\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	strict := engine(t, gowalker.WithTaggedFields("json", gowalker.PromoteEmbedded()))
	_, err := strict.Compile[jsonSelf]()
	unexpected := !errors.Is(err, gowalker.ErrSchema) || !strings.Contains(err.Error(), "field jsonSelf: gowalker_test.jsonSelf is inlined inside itself")
	if unexpected {
		t.Errorf("strict naming: %v", err)
	}
	byDepth := engine(t, gowalker.WithTaggedFields("json", gowalker.PromoteEmbedded()), gowalker.ResolveByDepth())
	got = fieldNames(t, byDepth, reflect.TypeFor[jsonSelf]())
	if !slices.Equal(got, []string{"name"}) {
		t.Errorf("ResolveByDepth names %q", got)
	}
}

// A shadowed field stays in its declaring struct's declared view.
func TestJSONNaming_ShadowedFieldStaysDeclared(t *testing.T) {
	schema := schemaFor[jsonShadow](t, jsonNaming(t))
	name, _ := schema.Root().Lookup("name")
	unexpected := name == nil || name.GoField().Name != "Name" || len(name.Index()) != 1
	if unexpected {
		t.Fatalf("name is %v", name)
	}
	var inner bool
	for _, f := range schema.Root().DeclaredView() {
		if f.Inline() {
			for _, g := range f.Shape().DeclaredView() {
				inner = inner || g.Name() == "name"
			}
		}
	}
	if !inner {
		t.Error("jsonBase.Name left the declared view")
	}
}

// Without the options, the default convention is unchanged: "-," excludes
// and a promoted collision fails.
func TestJSONNaming_OptionsAreOptIn(t *testing.T) {
	plain := engine(t, gowalker.WithTaggedFields("json",
		gowalker.UntaggedName(func(goName string) string { return goName }),
		gowalker.PromoteEmbedded(),
	))
	dash := schemaFor[jsonDash](t, plain)
	got := len(dash.Root().Fields())
	if got != 1 {
		t.Errorf("%d fields; only Untouched is selected", got)
	}
	_, err := plain.CompileType(reflect.TypeFor[jsonShadow]())
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Errorf("a promoted collision compiled: %v", err)
	}
}

func TestJSONNaming_InvalidOptions(t *testing.T) {
	for name, options := range map[string][]gowalker.TagOption{
		"nil name check": {gowalker.ValidName(nil)},
	} {
		_, err := gowalker.New(gowalker.WithTaggedFields("json", options...))
		if !errors.Is(err, gowalker.ErrSchema) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type jsonQuoted struct {
	Name string `json:"'name'"`
}

// ValidName refuses a tag name before the field is selected.
func TestValidName_RefusesATagName(t *testing.T) {
	errQuoted := errors.New("quoted")
	e := engine(t, gowalker.WithTaggedFields("json",
		gowalker.UntaggedName(func(goName string) string { return goName }),
		gowalker.ValidName(func(name string) error {
			if strings.ContainsAny(name, `\'"`+"`") {
				return errQuoted
			}
			return nil
		}),
	))
	_, err := e.CompileType(reflect.TypeFor[jsonQuoted]())
	if !errors.Is(err, gowalker.ErrSchema) || !errors.Is(err, errQuoted) {
		t.Fatalf("compiled with a refused name: %v", err)
	}
	_, err = e.CompileType(reflect.TypeFor[jsonBase]())
	if err != nil {
		t.Fatal(err)
	}
}

// resolverField names fields by a "name" tag, marking tag names explicit,
// and promotes untagged embedded structs, as a hand-written rule might.
func resolverField(sf reflect.StructField) (gowalker.FieldRule, error) {
	name, tagged := sf.Tag.Lookup("name")
	if !tagged && sf.Anonymous {
		field := gowalker.FieldRule{Inline: true}
		return field, nil
	}
	var aliases []string
	alias, ok := sf.Tag.Lookup("alias")
	if ok {
		aliases = []string{alias}
	}
	field := gowalker.FieldRule{Name: name, Aliases: aliases, Explicit: tagged, Atomic: true}
	return field, nil
}

type ResolverBase struct {
	ID    int `name:"id" alias:"key"`
	Label string
}

type resolverShadow struct {
	ResolverBase
	ID    string `name:"id"`
	Label string `name:"Label"`
}

type resolverAliasClash struct {
	ResolverBase
	Key string `name:"key"`
}

// ResolveByDepth applies to a field resolver: the shallower field wins, an
// explicit name beats a derived one, and a shadowed field loses its aliases.
func TestResolveByDepth_FieldResolver(t *testing.T) {
	e := engine(t, gowalker.WithFieldResolver(resolverField), gowalker.ResolveByDepth())
	schema := schemaFor[resolverShadow](t, e)
	id, _ := schema.Root().Lookup("id")
	unexpected := id == nil || len(id.Index()) != 1
	if unexpected {
		t.Fatalf("id is %v", id)
	}
	_, err := schema.AccessName("key")
	if !errors.Is(err, gowalker.ErrPath) {
		t.Errorf("the shadowed field's alias still resolves: %v", err)
	}
	label, _ := schema.Root().Lookup("Label")
	unexpected = label == nil || len(label.Index()) != 1
	if unexpected {
		t.Fatalf("Label is %v", label)
	}

	// The kept field's alias meets a shallower field's name: aliases stay unique.
	_, err = e.CompileType(reflect.TypeFor[resolverAliasClash]())
	conflict, ok := errors.AsType[*gowalker.NameConflict](err)
	if !ok || conflict.Name != "key" {
		t.Fatalf("an alias claimed twice compiled: %v", err)
	}
}

type ExplicitA struct {
	V int `name:"v"`
}

type DerivedB struct{ V int }

type explicitBeatsDerived struct {
	ExplicitA
	DerivedB
}

// At equal depth an explicit name beats one the rule derives from the Go
// name; without the option the two collide.
func TestResolveByDepth_ExplicitBeatsDerived(t *testing.T) {
	derived := func(sf reflect.StructField) (gowalker.FieldRule, error) {
		rule, err := resolverField(sf)
		if rule.Name == "" && !rule.Inline {
			rule.Name = strings.ToLower(sf.Name)
		}
		return rule, err
	}
	schema := schemaFor[explicitBeatsDerived](t, engine(t, gowalker.WithFieldResolver(derived), gowalker.ResolveByDepth()))
	v, _ := schema.Root().Lookup("v")
	unexpected := v == nil || v.Index()[0] != 0
	if unexpected {
		t.Errorf("v is %v, want ExplicitA.V", v)
	}
	strict := engine(t, gowalker.WithFieldResolver(derived))
	_, err := strict.CompileType(reflect.TypeFor[explicitBeatsDerived]())
	if !errors.Is(err, gowalker.ErrSchema) {
		t.Errorf("without ResolveByDepth the collision compiled: %v", err)
	}
}

// LeafCodedA and LeafCodedB each write themselves. A struct embedding both
// inherits neither MarshalJSON, the two colliding, so encoding/json writes
// it by its fields and promotes theirs.
type LeafCodedA struct{ X int }

func (LeafCodedA) MarshalJSON() ([]byte, error) {
	data := []byte(`"a"`)
	return data, nil
}

type LeafCodedB struct {
	Y int `json:"y"`
}

func (LeafCodedB) MarshalJSON() ([]byte, error) {
	data := []byte(`"b"`)
	return data, nil
}

type jsonLeafEmbeds struct {
	LeafCodedA
	LeafCodedB
	Z int `json:"z"`
}

type jsonLeafPointers struct {
	*LeafCodedA
	*LeafCodedB
	Z int `json:"z"`
}

// jsonMoney has no methods; the engine's WithAtomicType makes it a leaf.
type jsonMoney struct {
	Amount   int    `json:"amount"`
	Currency string `json:"currency"`
}

type jsonPriced struct {
	jsonMoney
	N int `json:"n"`
}

// jsonPriceTagged's tag names the unexported embedded leaf, which
// encoding/json writes as one member.
type jsonPriceTagged struct {
	jsonMoney `json:"price"`
	N         int `json:"n"`
}

// leafStampA and leafStampB write themselves; textStampA and textStampB
// append their text. A struct embedding both of a pair under tag names
// inherits neither method, the two colliding, and encoding/json, which
// cannot call a method through an unexported field, drops both members.
type leafStampA struct{ At int }

func (leafStampA) MarshalJSON() ([]byte, error) {
	data := []byte(`"a"`)
	return data, nil
}

type leafStampB struct{ At int }

func (leafStampB) MarshalJSON() ([]byte, error) {
	data := []byte(`"b"`)
	return data, nil
}

type textStampA struct{ At int }

func (textStampA) AppendText(b []byte) ([]byte, error) {
	b = append(b, 'a')
	return b, nil
}

type textStampB struct{ At int }

func (textStampB) AppendText(b []byte) ([]byte, error) {
	b = append(b, 'b')
	return b, nil
}

type jsonStampedPrivately struct {
	leafStampA `json:"a"`
	leafStampB `json:"b"`
	N          int `json:"n"`
}

type jsonTextStampedPrivately struct {
	*textStampA `json:"a"`
	textStampB  `json:"b"`
	N           int `json:"n"`
}

// decodeStamp decodes itself through its pointer, which a struct embedding
// it by value does not lend its own value: encoding/json writes that struct
// by its fields and drops the member.
type decodeStamp struct{ At int }

func (*decodeStamp) UnmarshalJSON([]byte) error { return nil }

type jsonDecodedPrivately struct {
	decodeStamp `json:"d"`
	N           int `json:"n"`
}

// zeroStampA and zeroStampB report their own zero value. encoding/json drops
// the member it would call IsZero on for omitzero, and keeps the other.
type zeroStampA struct{ At int }

func (zeroStampA) IsZero() bool { return true }

type zeroStampB struct{ At int }

func (zeroStampB) IsZero() bool { return true }

type jsonZeroedPrivately struct {
	zeroStampA `json:"z,omitzero"`
	zeroStampB `json:"kept"`
	N          int `json:"n"`
}

// misnamedStamp's MarshalJSONTo lacks encoding/json/v2's signature, so
// encoding/json does not call it and writes the member a tag names.
type misnamedStamp struct{ At int }

func (misnamedStamp) MarshalJSONTo() error { return nil }

type jsonMisnamedPrivately struct {
	misnamedStamp `json:"m"`
	N             int `json:"n"`
}

// leafJSONNaming is encoding/json's naming beside leaf rules: types that
// write themselves, and jsonMoney, are leaves.
func leafJSONNaming(t testing.TB, options ...gowalker.TagOption) *gowalker.Engine {
	t.Helper()
	naming := engine(t,
		gowalker.WithJSONFields("json", options...),
		gowalker.WithAtomicImplementers(reflect.TypeFor[json.Marshaler]()),
		gowalker.WithAtomicType(func(t reflect.Type) bool {
			classify := t == reflect.TypeFor[jsonMoney]()
			return classify
		}),
	)
	return naming
}

// Leaf rules decide where paths and walks stop, not which members
// encoding/json writes: an embedded leaf struct without a tag name
// contributes its fields, one a tag names is a member unless it is
// unexported and codes itself, and each promoted field reads the value
// written under its name. Engines with and without leaf rules agree.
func TestJSONNaming_LeafRulesKeepTheMembersJSONWrites(t *testing.T) {
	for _, nested := range []bool{false, true} {
		var options []gowalker.TagOption
		if nested {
			options = append(options, gowalker.NestedFields())
		}
		values := []any{
			jsonLeafEmbeds{LeafCodedA{1}, LeafCodedB{2}, 3},
			jsonLeafPointers{&LeafCodedA{1}, &LeafCodedB{2}, 3},
			jsonPriced{jsonMoney{5, "EUR"}, 6},
			jsonPriceTagged{jsonMoney{5, "EUR"}, 6},
			jsonStampedPrivately{N: 7},
			jsonTextStampedPrivately{textStampA: &textStampA{}, N: 7},
			jsonDecodedPrivately{N: 7},
			jsonZeroedPrivately{N: 7},
			jsonMisnamedPrivately{N: 7},
		}
		checkJSONMembers(t, leafJSONNaming(t, options...), fmt.Sprintf("leaves nested=%t", nested), values...)
		checkJSONMembers(t, engine(t, gowalker.WithJSONFields("json", options...)), fmt.Sprintf("nested=%t", nested), values...)
	}
}

// checkJSONMembers compares e's view of each value's type with the members
// json.Marshal writes for the value, and each exported field's read with
// the member's value.
func checkJSONMembers(t *testing.T, e *gowalker.Engine, label string, values ...any) {
	t.Helper()
	for _, value := range values {
		t.Run(fmt.Sprintf("%T %s", value, label), func(t *testing.T) {
			members := map[string]json.RawMessage{}
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			err = json.Unmarshal(raw, &members)
			if err != nil {
				t.Fatal(err)
			}
			schema, err := e.CompileType(reflect.TypeOf(value))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, f := range schema.Root().Fields() {
				names = append(names, f.Name())
				goField := f.GoField()
				if !goField.IsExported() {
					continue // reflection reads no unexported value whole
				}
				accessor, err := schema.AccessName(f.Name())
				if err != nil {
					t.Fatal(err)
				}
				got, err := accessor.Get(value)
				if err != nil {
					t.Fatalf("%s: %v", f.Name(), err)
				}
				encoded, err := json.Marshal(got.Interface())
				if err != nil {
					t.Fatal(err)
				}
				name := f.Name()
				if string(encoded) != string(members[name]) {
					t.Errorf("%s reads %s; encoding/json writes %s", f.Name(), encoded, members[f.Name()])
				}
			}
			slices.Sort(names)
			want := slices.Sorted(maps.Keys(members))
			if !slices.Equal(names, want) {
				t.Errorf("fields %v; encoding/json writes %v", names, want)
			}
		})
	}
}

// A write reaches a field promoted through an embedded pointer to a leaf,
// allocating the pointer, by name and by path; a value walk and a
// declared-view type walk reach it too.
func TestJSONNaming_LeafInlineParentsAreTraversed(t *testing.T) {
	schema := schemaFor[jsonLeafPointers](t, leafJSONNaming(t, gowalker.NestedFields()))
	byName, err := schema.AccessName("X")
	if err != nil {
		t.Fatal(err)
	}
	byPath, err := schema.ResolveText("y")
	if err != nil {
		t.Fatal(err)
	}
	var v jsonLeafPointers
	err = byName.Set(&v, 7, gowalker.WithPointerAllocation())
	if err != nil {
		t.Fatal(err)
	}
	err = byPath.Set(&v, 8, gowalker.WithPointerAllocation())
	if err != nil {
		t.Fatal(err)
	}
	if v.LeafCodedA == nil || v.X != 7 || v.LeafCodedB == nil || v.Y != 8 {
		t.Fatalf("writes left %+v", v)
	}

	var walked []string
	err = schema.WalkValue(&v, func(visit gowalker.ValueVisit) (gowalker.Control, error) {
		text, marshalErr := visit.Path.MarshalText()
		walked = append(walked, string(text))
		return gowalker.Continue, marshalErr
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"X", "y", "z"} {
		if !slices.Contains(walked, want) {
			t.Errorf("the value walk visits %q, not %q", walked, want)
		}
	}

	var declared []string
	err = schema.WalkType(func(visit gowalker.TypeVisit) (gowalker.Control, error) {
		n := len(visit.Route)
		if n > 0 && visit.Route[n-1].Field != nil {
			declared = append(declared, visit.Route[n-1].Field.GoSelector())
		}
		return gowalker.Continue, nil
	}, gowalker.WithDeclaredView())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"LeafCodedA", "X", "LeafCodedB", "Y", "Z"} {
		if !slices.Contains(declared, want) {
			t.Errorf("the declared-view walk visits %q, not %q", declared, want)
		}
	}
}
