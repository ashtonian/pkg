package gowalker_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
)

func TestSetPointersAndRootBinding(t *testing.T) {
	row := accessRoot{}
	err := gowalker.Set(&row, "Child.N", 7)
	if !errors.Is(err, gowalker.ErrNil) {
		t.Fatal(err)
	}
	if row.Child != nil {
		t.Fatal("implicit allocation")
	}
	err = gowalker.Set(&row, "Child.N", 7, gowalker.WithPointerAllocation())
	if err != nil {
		t.Fatal(err)
	}
	alias := row.Child
	err = gowalker.Set(&row, "Child.N", 8)
	if err != nil || row.Child != alias || alias.N != 8 {
		t.Fatal(row, err)
	}
	replacement := &child{N: 9}
	err = gowalker.Set(&row, "Child", replacement)
	if err != nil || row.Child != replacement || alias.N != 8 {
		t.Fatal(row, err)
	}
	err = gowalker.Set(&row, "Child", (*child)(nil))
	if err != nil || row.Child != nil {
		t.Fatal(row, err)
	}
	s := schemaFor[*child](t, engine(t))
	a := accessor(t, s, "N")
	var ptr *child
	err = a.Set(&ptr, 3, gowalker.WithPointerAllocation())
	if err != nil || ptr.N != 3 {
		t.Fatal(ptr, err)
	}
	err = a.Set(ptr, 4)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	for _, root := range []any{nil, row, (*accessRoot)(nil), new(int)} {
		err = accessor(t, schemaFor[accessRoot](t, engine(t)), "Child.N").Set(root, 5)
		if !errors.Is(err, gowalker.ErrType) {
			t.Fatal(err)
		}
	}
	type namedPointer *child
	var defined namedPointer
	err = gowalker.Set(&defined, "N", 10, gowalker.WithPointerAllocation())
	if err != nil || defined.N != 10 {
		t.Fatal(defined, err)
	}
}

func TestSetMapAndInterfaceOwners(t *testing.T) {
	type row struct {
		N    int
		Pair [2]child
	}
	input := map[string]row{"one": {N: 1}}
	mapAlias := input
	err := gowalker.Set(&input, "[\"one\"].N", 2)
	if err != nil || input["one"].N != 2 || mapAlias["one"].N != 2 {
		t.Fatal(input, err)
	}
	err = gowalker.Set(&input, "[\"new\"]", row{N: 3})
	if err != nil || input["new"].N != 3 {
		t.Fatal(input, err)
	}
	err = gowalker.Set(&input, "[\"missing\"].N", 4)
	if !errors.Is(err, gowalker.ErrMissing) {
		t.Fatal(err)
	}
	err = gowalker.Set(&input, "[\"missing\"].N", 4, gowalker.WithMapAllocation())
	if err != nil || input["missing"].N != 4 {
		t.Fatal(input, err)
	}
	err = gowalker.Set(&input, "[\"one\"].Pair[1].N", 5)
	if err != nil || input["one"].Pair[1].N != 5 {
		t.Fatal(input, err)
	}
	boxed := any(row{N: 1})
	a := accessor(t, schemaFor[any](t, engine(t)), "N")
	err = a.Set(&boxed, 6)
	if err != nil || boxed.(row).N != 6 {
		t.Fatal(boxed, err)
	}
	nested := map[string]any{"box": row{N: 1}}
	err = gowalker.Set(&nested, "[\"box\"].N", 7)
	if err != nil || nested["box"].(row).N != 7 {
		t.Fatal(nested, err)
	}
	boxed = [2]row{}
	err = accessor(t, schemaFor[any](t, engine(t)), "[1].N").Set(&boxed, 8)
	if err != nil || boxed.([2]row)[1].N != 8 {
		t.Fatal(boxed, err)
	}
	nested["box"] = []row{{N: 1}}
	sliceAlias := nested["box"].([]row)
	err = gowalker.Set(&nested, "[\"box\"][0].N", 9)
	if err != nil || sliceAlias[0].N != 9 {
		t.Fatal(nested, err)
	}
}

func TestSetOptionalContainersAndFailedWrites(t *testing.T) {
	type leaf struct{ N uint8 }
	type root struct{ Values map[string]*leaf }
	var input *root
	options := []gowalker.WriteOption{gowalker.WithPointerAllocation(), gowalker.WithMapAllocation()}
	err := gowalker.Set(&input, "Values[\"new\"].N", 256, append(options, gowalker.WithCheckedNumbers())...)
	if !errors.Is(err, gowalker.ErrConversion) {
		t.Fatal(err)
	}
	if input != nil {
		t.Fatal("failed conversion attached allocations")
	}
	err = gowalker.Set(&input, "Values[\"new\"].N", uint8(7), options...)
	if err != nil || input.Values["new"].N != 7 {
		t.Fatal(input, err)
	}
	owner := input
	entry := input.Values["new"]
	err = gowalker.Set(&input, "Values[\"new\"].N", "invalid", options...)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	if input != owner || input.Values["new"] != entry || entry.N != 7 {
		t.Fatal("failed write changed existing values")
	}
	err = gowalker.Set(&input, "Values[\"absent\"].N", "invalid", options...)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	if len(input.Values) != 1 {
		t.Fatal("failed write inserted intermediate")
	}
	var maps map[string]map[string]int
	err = gowalker.Set(&maps, "[\"one\"][\"two\"]", 9, gowalker.WithMapAllocation())
	if err != nil || maps["one"]["two"] != 9 {
		t.Fatal(maps, err)
	}
	var empty map[string]int
	err = gowalker.Set(&empty, "[\"key\"]", 1)
	if !errors.Is(err, gowalker.ErrNil) || empty != nil {
		t.Fatal(empty, err)
	}
	var dynamic any
	err = accessor(t, schemaFor[any](t, engine(t)), "N").Set(&dynamic, 1, options...)
	if !errors.Is(err, gowalker.ErrNil) || dynamic != nil {
		t.Fatal(dynamic, err)
	}
	err = gowalker.Set(&input, "Values[\"nil\"]", (*leaf)(nil))
	if err != nil {
		t.Fatal(err)
	}
	value, exists := input.Values["nil"]
	if !exists || value != nil {
		t.Fatal("typed nil deleted entry")
	}
}

func TestSetReferenceCyclesAndAliases(t *testing.T) {
	type node struct {
		N    int
		Self *node
		Map  map[string]node
	}
	n := node{N: 1}
	n.Self = &n
	err := gowalker.Set(&n, "Self.N", 2)
	if err != nil || n.N != 2 || n.Self != &n {
		t.Fatal(n, err)
	}
	n.Map = map[string]node{"copy": {N: 10, Self: &n}}
	err = gowalker.Set(&n, "Map[\"copy\"].Self.N", 3)
	if err != nil || n.N != 3 || n.Map["copy"].N != 10 {
		t.Fatal(n, err)
	}
	m := map[string]any{}
	m["self"] = m
	err = gowalker.Set(&m, "[\"self\"][\"new\"]", 4)
	if err != nil || m["new"] != 4 {
		t.Fatal(err)
	}
	var cycle any
	cycle = &cycle
	err = accessor(t, schemaFor[any](t, engine(t)), "N").Set(&cycle, 1)
	if !errors.Is(err, gowalker.ErrPath) {
		t.Fatal(err)
	}
}

func TestSetReflectAccessAndExplicitDeref(t *testing.T) {
	input := &child{N: 1}
	s := schemaFor[*child](t, engine(t))
	a, err := s.Resolve(path.Of(path.Deref()))
	if err != nil {
		t.Fatal(err)
	}
	err = a.Set(&input, child{N: 2})
	if err != nil || input.N != 2 {
		t.Fatal(input, err)
	}
	var nilPointer *child
	err = a.Set(&nilPointer, child{N: 3}, gowalker.WithPointerAllocation())
	if err != nil || nilPointer.N != 3 {
		t.Fatal(nilPointer, err)
	}
	plain := child{}
	n := accessor(t, schemaFor[child](t, engine(t)), "N")
	err = n.SetValue(reflect.ValueOf(plain), reflect.ValueOf(4))
	if !errors.Is(err, gowalker.ErrAccess) {
		t.Fatal(err)
	}
	err = n.SetValue(reflect.Value{}, reflect.ValueOf(4))
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	err = n.SetValue(reflect.ValueOf(&plain).Elem(), reflect.Value{})
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	private := reflect.ValueOf(accessRoot{}).FieldByName("hidden")
	err = n.SetValue(reflect.ValueOf(&plain).Elem(), private)
	if !errors.Is(err, gowalker.ErrAccess) {
		t.Fatal(err)
	}
	err = n.Set(&plain, nil)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	err = n.Set(&plain, 5, nil)
	if !errors.Is(err, gowalker.ErrType) {
		t.Fatal(err)
	}
	var boxed any = 7
	root := accessor(t, schemaFor[any](t, engine(t)), "")
	err = root.SetValue(reflect.ValueOf(&boxed).Elem(), reflect.Zero(reflect.TypeFor[any]()))
	if err != nil || boxed != nil {
		t.Fatal(boxed, err)
	}
	inline := struct {
		embedded `db:",inline"`
	}{}
	field := accessor(t, schemaFor[struct {
		embedded `db:",inline"`
	}](t, engine(t, gowalker.WithFieldResolver(tagged("db")))), "value")
	err = field.Set(&inline, 8)
	if err != nil || inline.Value != 8 {
		t.Fatal(inline, err)
	}
	list := []int{1}
	err = gowalker.Set(&list, "[1]", 2)
	if !errors.Is(err, gowalker.ErrIndex) || len(list) != 1 || list[0] != 1 {
		t.Fatal(list, err)
	}
	for _, root := range []any{nil, 1, (*int)(nil)} {
		err = gowalker.Set(root, "", 1)
		if !errors.Is(err, gowalker.ErrType) {
			t.Fatal(err)
		}
	}
}

// tally is assignable from a plain map[string]int, which has no String method.
type tally map[string]int

func (c tally) String() string {
	text := fmt.Sprint(map[string]int(c))
	return text
}

type interfaceOwners struct {
	Named      fmt.Stringer
	Any        any
	NamedMap   map[string]fmt.Stringer
	AnyMap     map[string]any
	NamedSlice []fmt.Stringer
	AnySlice   []any
}

// held is what each interface in o holds, by the name of its location.
func (o *interfaceOwners) held() map[string]any {
	held := map[string]any{
		"Named":         o.Named,
		"Any":           o.Any,
		"NamedMap[k]":   o.NamedMap["k"],
		"AnyMap[k]":     o.AnyMap["k"],
		"NamedSlice[0]": o.NamedSlice[0],
		"AnySlice[0]":   o.AnySlice[0],
	}
	return held
}

// A write through Deref on an interface is a write of the value it holds: an
// input of another type assignable to that value's leaves the held type.
func TestSetThroughInterfaceKeepsTheHeldType(t *testing.T) {
	tests := []struct {
		name string
		path path.Path
	}{
		{"Named", path.Of(path.Field("Named"), path.Deref())},
		{"Any", path.Of(path.Field("Any"), path.Deref())},
		{"NamedMap[k]", path.Of(path.Field("NamedMap"), path.Key("k"), path.Deref())},
		{"AnyMap[k]", path.Of(path.Field("AnyMap"), path.Key("k"), path.Deref())},
		{"NamedSlice[0]", path.Of(path.Field("NamedSlice"), path.Index(0), path.Deref())},
		{"AnySlice[0]", path.Of(path.Field("AnySlice"), path.Index(0), path.Deref())},
	}
	schema := schemaFor[interfaceOwners](t, engine(t))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			owners := interfaceOwners{
				Named:      tally{"a": 1},
				Any:        tally{"a": 1},
				NamedMap:   map[string]fmt.Stringer{"k": tally{"a": 1}},
				AnyMap:     map[string]any{"k": tally{"a": 1}},
				NamedSlice: []fmt.Stringer{tally{"a": 1}},
				AnySlice:   []any{tally{"a": 1}},
			}
			a, err := schema.Resolve(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			err = a.Set(&owners, map[string]int{"b": 2})
			if err != nil {
				t.Fatal(err)
			}
			held := owners.held()[tt.name]
			want := tally{"b": 2}
			if !reflect.DeepEqual(held, want) {
				t.Fatalf("the interface holds %T %v, want %T %v", held, held, want, want)
			}
			err = a.Set(&owners, map[string]string{"c": "3"})
			held = owners.held()[tt.name]
			if !errors.Is(err, gowalker.ErrType) || !reflect.DeepEqual(held, want) {
				t.Fatalf("err = %v, the interface holds %T %v; want ErrType and %T %v", err, held, held, want, want)
			}
		})
	}
}

// Without the Deref step the interface itself is the location.
func TestSetInterfaceReplacesWhatItHolds(t *testing.T) {
	owners := interfaceOwners{Named: tally{"a": 1}, Any: tally{"a": 1}}
	err := gowalker.Set(&owners, "Named", map[string]int{"b": 2})
	if !errors.Is(err, gowalker.ErrType) || !reflect.DeepEqual(owners.Named, tally{"a": 1}) {
		t.Fatal(owners.Named, err)
	}
	plain := map[string]int{"b": 2}
	err = gowalker.Set(&owners, "Any", plain)
	if err != nil || !reflect.DeepEqual(owners.Any, plain) {
		t.Fatalf("the interface holds %T, err %v", owners.Any, err)
	}
}

type privateEmbeddedPointer struct{ Value int }

func TestSetPrivateEmbeddedPointer(t *testing.T) {
	type row struct {
		*privateEmbeddedPointer `db:",inline"`
	}
	s := schemaFor[row](t, engine(t, gowalker.WithFieldResolver(tagged("db"))))
	a := accessor(t, s, "Value")
	input := row{}
	err := a.Set(&input, 2, gowalker.WithPointerAllocation())
	if !errors.Is(err, gowalker.ErrAccess) || input.privateEmbeddedPointer != nil {
		t.Fatal(input, err)
	}
	input.privateEmbeddedPointer = &privateEmbeddedPointer{Value: 1}
	err = a.Set(&input, 2)
	if err != nil || input.Value != 2 {
		t.Fatal(input, err)
	}
}

func TestCheckedNumbers(t *testing.T) {
	type small uint8
	for _, test := range []struct {
		input  any
		target reflect.Type
		want   any
		valid  bool
	}{
		{int(255), reflect.TypeFor[small](), small(255), true},
		{int(256), reflect.TypeFor[small](), nil, false},
		{int(-1), reflect.TypeFor[uint64](), nil, false},
		{uint64(math.MaxUint64), reflect.TypeFor[int64](), nil, false},
		{float64(7), reflect.TypeFor[int8](), int8(7), true},
		{float64(7.5), reflect.TypeFor[int8](), nil, false},
		{float64(1.5), reflect.TypeFor[float32](), float32(1.5), true},
		{float64(0.1), reflect.TypeFor[float32](), nil, false},
		{uint64(1 << 53), reflect.TypeFor[float64](), float64(1 << 53), true},
		{uint64(1<<53 + 1), reflect.TypeFor[float64](), nil, false},
		{math.NaN(), reflect.TypeFor[float32](), nil, false},
		{math.Inf(1), reflect.TypeFor[float32](), nil, false},
		{math.MaxFloat64, reflect.TypeFor[float32](), nil, false},
		{math.SmallestNonzeroFloat64, reflect.TypeFor[float32](), nil, false},
		{math.Copysign(0, -1), reflect.TypeFor[int](), nil, false},
		{math.Copysign(0, -1), reflect.TypeFor[float32](), float32(math.Copysign(0, -1)), true},
		{complex128(1.5 + 2.5i), reflect.TypeFor[complex64](), complex64(1.5 + 2.5i), true},
		{complex128(1.5 + 0.1i), reflect.TypeFor[complex64](), nil, false},
		{complex128(1 + 0i), reflect.TypeFor[float64](), nil, false},
		{"7", reflect.TypeFor[int](), nil, false},
	} {
		t.Run(reflect.TypeOf(test.input).String()+"/"+test.target.String(), func(t *testing.T) {
			destination := reflect.New(test.target)
			s, err := engine(t).CompileType(test.target)
			if err != nil {
				t.Fatal(err)
			}
			a := accessor(t, s, "")
			err = a.SetValue(destination.Elem(), reflect.ValueOf(test.input), gowalker.WithCheckedNumbers())
			if test.valid {
				unexpected := err != nil || !reflect.DeepEqual(destination.Elem().Interface(), test.want)
				if unexpected {
					t.Fatal(destination.Elem(), err)
				}
			} else {
				unexpected := !errors.Is(err, gowalker.ErrConversion) || !destination.Elem().IsZero()
				if unexpected {
					t.Fatal(destination.Elem(), err)
				}
			}
		})
	}
	var f float64
	err := gowalker.Set(&f, "", math.NaN(), gowalker.WithCheckedNumbers())
	if err != nil || !math.IsNaN(f) {
		t.Fatal(f, err)
	}
	var smallFloat float32
	err = gowalker.Set(&smallFloat, "", math.Copysign(0, -1), gowalker.WithCheckedNumbers())
	if err != nil || !math.Signbit(float64(smallFloat)) {
		t.Fatal(smallFloat, err)
	}
}

func TestSetConcurrentAccessorReuse(t *testing.T) {
	a := accessor(t, schemaFor[accessRoot](t, engine(t)), "Child.N")
	var group sync.WaitGroup
	for i := range 32 {
		group.Go(func() {
			row := accessRoot{}
			err := a.Set(&row, i, gowalker.WithPointerAllocation())
			if err != nil || row.Child.N != i {
				t.Error(row, err)
			}
		})
	}
	group.Wait()
}

// A write either lands or leaves the input as it was: no allocation, map
// entry or replaced container survives a failed write.
func TestSetLandsOrLeavesInputUnchanged(t *testing.T) {
	s := schemaFor[accessRoot](t, engine(t))
	populated := func() accessRoot {
		populated := accessRoot{Child: &child{N: 11}, Rows: map[string]child{"one": {N: 12}}, Items: []child{{N: 13}}, Dynamic: &child{N: 14}, False: true, Empty: "old"}
		return populated
	}
	tests := []struct {
		path      string
		populated bool
		allocate  bool
		want      error
	}{
		{path: "", populated: true, want: gowalker.ErrConversion},
		{path: "Child", populated: true, want: gowalker.ErrConversion},
		{path: "Child.N", want: gowalker.ErrNil},
		{path: "Child.N", allocate: true},
		{path: "Child.N", populated: true},
		{path: `Rows["one"].N`, want: gowalker.ErrNil},
		{path: `Rows["one"].N`, allocate: true},
		{path: `Rows["one"].N`, populated: true},
		{path: `Rows["new"].N`, populated: true, want: gowalker.ErrMissing},
		{path: `Rows["new"].N`, populated: true, allocate: true},
		{path: "Items[0].N", allocate: true, want: gowalker.ErrIndex},
		{path: "Items[0].N", populated: true},
		{path: "Dynamic.N", allocate: true, want: gowalker.ErrNil},
		{path: "Dynamic.N", populated: true},
		{path: "False", populated: true, want: gowalker.ErrConversion},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q populated=%t allocate=%t", tt.path, tt.populated, tt.allocate), func(t *testing.T) {
			var input, before accessRoot
			if tt.populated {
				input, before = populated(), populated()
			}
			childIdentity := input.Child
			mapIdentity := reflect.ValueOf(input.Rows).Pointer()
			sliceIdentity := reflect.ValueOf(input.Items).Pointer()
			options := []gowalker.WriteOption{gowalker.WithCheckedNumbers()}
			if tt.allocate {
				options = append(options, gowalker.WithPointerAllocation(), gowalker.WithMapAllocation())
			}
			err := accessor(t, s, tt.path).Set(&input, int64(42), options...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Set = %v, want %v", err, tt.want)
			}
			if tt.want == nil {
				got, getAsErr := gowalker.GetAs[int](&input, tt.path)
				if getAsErr != nil || got != 42 {
					t.Fatal("write did not land", got, getAsErr)
				}
				return
			}
			unexpected := !reflect.DeepEqual(input, before) || input.Child != childIdentity || reflect.ValueOf(input.Rows).Pointer() != mapIdentity || reflect.ValueOf(input.Items).Pointer() != sliceIdentity
			if unexpected {
				t.Fatal("failed write changed input", input)
			}
		})
	}
}

type locateInner struct {
	X int `json:"x"`
}

type locateRow struct {
	*locateInner
	Inner *locateInner            `json:"inner"`
	Byval map[string]locateInner  `json:"byval"`
	Byref map[string]*locateInner `json:"byref"`
	Any   any                     `json:"any"`
	Y     int                     `json:"y"`
}

type LocateInnerExported struct {
	X int `json:"x"`
}

func locator(t *testing.T, typ reflect.Type, steps ...path.Step) *gowalker.Accessor {
	t.Helper()
	schema, err := engine(t, gowalker.WithJSONFields("json", gowalker.NestedFields())).CompileType(typ)
	if err != nil {
		t.Fatal(err)
	}
	a, err := schema.Resolve(path.Of(steps...))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// Locate returns the field's own storage, allocating a nil embedded pointer
// only when asked, and a write through it reaches the root.
func TestLocate(t *testing.T) {
	type Outer struct {
		*LocateInnerExported
		Y int `json:"y"`
	}
	x := locator(t, reflect.TypeFor[Outer](), path.Field("x"))
	var row Outer
	root := reflect.ValueOf(&row).Elem()
	_, err := x.Locate(root)
	if !errors.Is(err, gowalker.ErrNil) || row.LocateInnerExported != nil {
		t.Fatalf("without allocation: %v, %+v", err, row)
	}
	location, err := x.Locate(root, gowalker.WithPointerAllocation())
	if err != nil {
		t.Fatal(err)
	}
	unexpected := row.LocateInnerExported == nil || location.Addr().Interface() != &row.X
	if unexpected {
		t.Fatalf("location %v is not row.X", location)
	}
	location.SetInt(7)
	if row.X != 7 {
		t.Fatalf("row.X = %d", row.X)
	}
	y := locator(t, reflect.TypeFor[Outer](), path.Field("y"))
	location, err = y.Locate(root)
	unexpected = err != nil || location.Addr().Interface() != &row.Y
	if unexpected {
		t.Fatalf("y: %v, %v", location, err)
	}
	_, err = y.Locate(reflect.ValueOf(row))
	if !errors.Is(err, gowalker.ErrAccess) {
		t.Errorf("an unsettable root: %v", err)
	}
	_, err = y.Locate(reflect.ValueOf(&row))
	if !errors.Is(err, gowalker.ErrType) {
		t.Errorf("a pointer root: %v", err)
	}
}

// A location a write would not reach is refused and the graph is unchanged,
// allocations included.
func TestLocate_Refusals(t *testing.T) {
	typ := reflect.TypeFor[locateRow]()
	allocate := []gowalker.WriteOption{gowalker.WithPointerAllocation(), gowalker.WithMapAllocation()}
	for _, tc := range []struct {
		name  string
		steps []path.Step
		row   locateRow
		want  error
	}{
		{"unexported embedded pointer", []path.Step{path.Field("x")}, locateRow{}, gowalker.ErrAccess},
		{"struct held in a map", []path.Step{path.Field("byval"), path.Key("a"), path.Field("x")}, locateRow{}, gowalker.ErrAccess},
		{"map entry", []path.Step{path.Field("byref"), path.Key("a")}, locateRow{}, gowalker.ErrAccess},
		{"interface value", []path.Step{path.Field("any"), path.Deref()}, locateRow{Any: 1}, gowalker.ErrAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tc.row
			before := row
			_, err := locator(t, typ, tc.steps...).Locate(reflect.ValueOf(&row).Elem(), allocate...)
			if !errors.Is(err, tc.want) {
				t.Fatalf("%v, want %v", err, tc.want)
			}
			if !reflect.DeepEqual(row, before) {
				t.Errorf("graph changed: %+v", row)
			}
		})
	}
	// SetValue still writes the struct held in a map back.
	row := locateRow{}
	byval := locator(t, typ, path.Field("byval"), path.Key("a"), path.Field("x"))
	err := byval.SetValue(reflect.ValueOf(&row).Elem(), reflect.ValueOf(3), allocate...)
	if err != nil || row.Byval["a"].X != 3 {
		t.Fatalf("SetValue: %v, %+v", err, row)
	}
}

// Missing map entries and nil pointers below a map are allocated, attached
// and reached by a write through the result.
func TestLocate_AllocatesThroughMaps(t *testing.T) {
	var row locateRow
	x := locator(t, reflect.TypeFor[locateRow](), path.Field("byref"), path.Key("a"), path.Field("x"))
	_, err := x.Locate(reflect.ValueOf(&row).Elem(), gowalker.WithPointerAllocation())
	if !errors.Is(err, gowalker.ErrNil) || row.Byref != nil {
		t.Fatalf("without map allocation: %v, %+v", err, row)
	}
	location, err := x.Locate(reflect.ValueOf(&row).Elem(), gowalker.WithPointerAllocation(), gowalker.WithMapAllocation())
	if err != nil {
		t.Fatal(err)
	}
	location.SetInt(5)
	if row.Byref["a"] == nil || row.Byref["a"].X != 5 {
		t.Fatalf("row.Byref = %+v", row.Byref)
	}
	// A pointer below an interface reaches shared storage.
	inner := &locateInner{}
	row.Any = inner
	viaAny := locator(t, reflect.TypeFor[locateRow](), path.Field("any"), path.Deref(), path.Deref(), path.Field("x"))
	location, err = viaAny.Locate(reflect.ValueOf(&row).Elem())
	unexpected := err != nil || location.Addr().Interface() != &inner.X
	if unexpected {
		t.Fatalf("through an interface: %v, %v", location, err)
	}
}
