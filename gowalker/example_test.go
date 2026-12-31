package gowalker_test

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
)

func ExampleGetAs() {
	type Database struct{ Port int }
	cfg := struct{ Database *Database }{Database: &Database{Port: 5432}}
	port, err := gowalker.GetAs[int](cfg, "Database.Port")
	if err != nil {
		panic(err)
	}
	fmt.Println(port)
	cfg.Database = nil
	value, err := gowalker.Get(cfg, "Database.Port")
	if err != nil {
		panic(err)
	}
	fmt.Println(value.State == gowalker.Missing, cfg.Database == nil)
	err = gowalker.Set(&cfg, "Database.Port", 8080, gowalker.WithPointerAllocation())
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Database.Port)
	// Output:
	// 5432
	// true true
	// 8080
}

func ExampleAccessor_Get() {
	type Row struct {
		ID int `db:"id"`
	}
	e, err := gowalker.New(gowalker.WithTaggedFields("db"))
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[Row]()
	if err != nil {
		panic(err)
	}
	id, err := schema.AccessName("id")
	if err != nil {
		panic(err)
	}
	for _, row := range []Row{{ID: 10}, {ID: 20}} {
		value, readErr := id.Get(row)
		if readErr != nil {
			panic(readErr)
		}
		fmt.Println(value.Interface())
	}
	// Output:
	// 10
	// 20
}

func ExampleEngine_Compile() {
	type Database struct{ Port int }
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[Database]()
	if err != nil {
		panic(err)
	}
	port, err := schema.ResolveText("Port")
	if err != nil {
		panic(err)
	}
	value, err := port.Get(Database{Port: 5432})
	if err != nil {
		panic(err)
	}
	fmt.Println(value.Interface())
	// Output: 5432
}

func ExampleAccessor_GetAs() {
	type Database struct{ Port int }
	schema, err := gowalker.Compile[Database]()
	if err != nil {
		panic(err)
	}
	port, err := schema.ResolveText("Port")
	if err != nil {
		panic(err)
	}
	value, err := port.GetAs[int](Database{Port: 5432})
	if err != nil {
		panic(err)
	}
	fmt.Println(value)
	// Output: 5432
}

func ExampleSchema_Resolve() {
	type Row struct{ Name string }
	input := map[string]any{"primary.eu": Row{Name: "primary"}}
	schema, err := gowalker.Compile[map[string]any]()
	if err != nil {
		panic(err)
	}
	name, err := schema.Resolve(path.Of(path.Key("primary.eu"), path.Field("Name")))
	if err != nil {
		panic(err)
	}
	value, err := name.Get(input)
	if err != nil {
		panic(err)
	}
	fmt.Println(value.Interface())
	err = name.Set(&input, "updated")
	if err != nil {
		panic(err)
	}
	fmt.Println(input["primary.eu"].(Row).Name)
	// Output:
	// primary
	// updated
}

// This example is a consumer-owned naming policy, not a complete config decoder.
func ExampleWithFieldResolver() {
	type Database struct {
		Port    int       `koanf:"port" alias:"old_port,listen_port"`
		Started time.Time `koanf:"started"`
	}
	type Config struct {
		Database `koanf:",squash" sensitive:"true"`
		Ignored  string `koanf:"-"`
	}
	rule := func(field reflect.StructField) (gowalker.FieldRule, error) {
		name, options, _ := strings.Cut(field.Tag.Get("koanf"), ",")
		flags := strings.Split(options, ",")
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		var aliases []string
		value, ok := field.Tag.Lookup("alias")
		if ok {
			aliases = strings.Split(value, ",")
		}
		rule := gowalker.FieldRule{
			Name:    name,
			Aliases: aliases,
			Skip:    name == "-" || slices.Contains(flags, "remain"),
			Inline:  slices.Contains(flags, "squash"),
		}
		return rule, nil
	}
	e, err := gowalker.New(
		gowalker.WithFieldResolver(rule),
		gowalker.WithCaseFoldNames(),
		gowalker.WithAtomicImplementers(reflect.TypeFor[encoding.TextUnmarshaler]()),
	)
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[Config]()
	if err != nil {
		panic(err)
	}
	port, err := schema.ResolveText("OLD_PORT")
	if err != nil {
		panic(err)
	}
	cfg := Config{}
	err = port.Set(&cfg, 5432)
	if err != nil {
		panic(err)
	}
	value, err := port.Get(cfg)
	if err != nil {
		panic(err)
	}
	field, _ := schema.Root().Lookup("port")
	fmt.Println(value.Interface(), field.Index())
	fmt.Println(field.InlineParents()[0].Tag.Get("sensitive"))
	started, _ := schema.Root().Lookup("started")
	fmt.Println(started.Shape().Atomic())
	// Output:
	// 5432 [0 0]
	// true
	// true
}

func ExampleSet() {
	type Database struct{ Port int }
	var cfg struct{ Database *Database }
	err := gowalker.Set(&cfg, "Database.Port", 5432, gowalker.WithPointerAllocation())
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Database.Port)
	// Output: 5432
}

func ExampleSchema_WalkValue() {
	cfg := struct{ Ports map[string]int }{Ports: map[string]int{"api": 8080, "metrics": 9090}}
	schema, err := gowalker.Compile[struct{ Ports map[string]int }]()
	if err != nil {
		panic(err)
	}
	var locations []path.Path
	err = schema.WalkValue(&cfg, func(visit gowalker.ValueVisit) (gowalker.Control, error) {
		matched := visit.Kind == gowalker.Enter && visit.Shape.Kind() == reflect.Int
		if matched {
			locations = append(locations, visit.Path)
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
	for _, location := range locations {
		port, resolveErr := schema.Resolve(location)
		if resolveErr != nil {
			panic(resolveErr)
		}
		current, readErr := port.GetAs[int](&cfg)
		if readErr != nil {
			panic(readErr)
		}
		setErr := port.Set(&cfg, current+1)
		if setErr != nil {
			panic(setErr)
		}
	}
	fmt.Println(cfg.Ports["api"], cfg.Ports["metrics"])
	// Output: 8081 9091
}

func ExampleSchema_WalkType() {
	type Node struct{ Next *Node }
	schema, err := gowalker.Compile[Node]()
	if err != nil {
		panic(err)
	}
	err = schema.WalkType(func(visit gowalker.TypeVisit) (gowalker.Control, error) {
		if visit.Kind == gowalker.Reference {
			fmt.Println(visit.Shape.Type() == reflect.TypeFor[Node]())
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
	// Output: true
}

func ExampleSet_failure() {
	type Row struct{ Count uint8 }
	var cfg struct{ Row *Row }
	err := gowalker.Set(&cfg, "Row.Count", 256,
		gowalker.WithPointerAllocation(), gowalker.WithCheckedNumbers(),
	)
	fmt.Println(errors.Is(err, gowalker.ErrConversion), cfg.Row == nil)
	// Output: true true
}

func ExampleAccessor_SetValue() {
	var boxed any = 7
	schema, err := gowalker.Compile[any]()
	if err != nil {
		panic(err)
	}
	root, err := schema.Resolve(path.Path{})
	if err != nil {
		panic(err)
	}
	err = root.SetValue(reflect.ValueOf(&boxed).Elem(), reflect.Zero(reflect.TypeFor[any]()))
	if err != nil {
		panic(err)
	}
	fmt.Println(boxed == nil)
	// Output: true
}

func ExampleShape_DeclaredView() {
	type Config struct {
		Metadata struct{} `inline:"true" desc:"validate this empty owner"`
		Port     int
	}
	e, err := gowalker.New(gowalker.WithFieldResolver(func(field reflect.StructField) (gowalker.FieldRule, error) {
		resolver := gowalker.FieldRule{Inline: field.Tag.Get("inline") == "true"}
		return resolver, nil
	}))
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[Config]()
	if err != nil {
		panic(err)
	}
	for _, declaration := range schema.Root().DeclaredView() {
		if declaration.Inline() {
			fmt.Println(declaration.GoField().Tag.Get("desc"))
		}
	}
	fmt.Println(len(schema.Root().Fields()))
	// Output:
	// validate this empty owner
	// 1
}

func ExampleSchema_AccessField() {
	type Row struct{ ID int }
	s, err := gowalker.Compile[Row]()
	if err != nil {
		panic(err)
	}
	field, ok := s.Root().Lookup("ID")
	if !ok {
		panic("missing ID")
	}
	id, err := s.AccessField(field)
	if err != nil {
		panic(err)
	}
	again, err := s.AccessField(field)
	if err != nil {
		panic(err)
	}
	value, err := id.GetAs[int](&Row{ID: 42})
	if err != nil {
		panic(err)
	}
	fmt.Println(value, id == again)
	// Output: 42 true
}

func ExampleGet_states() {
	type Row struct {
		Count  int
		Child  *Row
		Labels map[string]string
	}
	row := Row{}
	for _, location := range []string{"Count", "Child", "Child.Count", `Labels["absent"]`} {
		v, err := gowalker.Get(&row, location)
		if err != nil {
			panic(err)
		}
		fmt.Println(location, v.State == gowalker.Present, v.State == gowalker.Nil, v.State == gowalker.Missing)
	}
	// Output:
	// Count true false false
	// Child false true false
	// Child.Count false false true
	// Labels["absent"] false false true
}

// GetAs reads what an interface holds, by its exact type. Get keeps the
// declared type; a path.Deref step selects the contents for it.
func ExampleAccessor_GetAs_interface() {
	row := struct{ Value any }{Value: 42}
	s, err := gowalker.Compile[struct{ Value any }]()
	if err != nil {
		panic(err)
	}
	declared, err := s.ResolveText("Value")
	if err != nil {
		panic(err)
	}
	value, err := declared.GetAs[int](&row)
	if err != nil {
		panic(err)
	}
	fmt.Println(value)
	_, err = declared.GetAs[int64](&row)
	fmt.Println(err)
	concrete, err := s.Resolve(path.Of(path.Field("Value"), path.Deref()))
	if err != nil {
		panic(err)
	}
	for _, accessor := range []*gowalker.Accessor{declared, concrete} {
		v, getErr := accessor.Get(&row)
		if getErr != nil {
			panic(getErr)
		}
		fmt.Println(v.Type)
	}
	// Output:
	// 42
	// gowalker: get interface {}: incompatible type: the interface holds int
	// interface {}
	// int
}

func ExampleField_Tags() {
	type Settings struct {
		Port  int    `env:"PORT" default:"8080"`
		Label string `env:"LABEL" default:""`
		Debug bool   `env:"DEBUG"`
	}
	schema, err := gowalker.Compile[Settings]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		text, present := field.Tags().Lookup("default")
		fmt.Printf("%s: type=%s env=%q default=%q hasDefault=%t\n",
			field.Name(), field.Type(), field.Tags().Get("env"), text, present)
	}
	// Output:
	// Port: type=int env="PORT" default="8080" hasDefault=true
	// Label: type=string env="LABEL" default="" hasDefault=true
	// Debug: type=bool env="DEBUG" default="" hasDefault=false
}

func ExampleSchema_AccessName() {
	type Row struct {
		ID int `db:"id.part"`
	}
	engine, err := gowalker.New(gowalker.WithTaggedFields("db"))
	if err != nil {
		panic(err)
	}
	schema, err := engine.Compile[Row]()
	if err != nil {
		panic(err)
	}
	id, err := schema.AccessName("id.part")
	if err != nil {
		panic(err)
	}
	value, err := id.GetAs[int](&Row{ID: 42})
	if err != nil {
		panic(err)
	}
	fmt.Println(value)
	// Output: 42
}

func ExampleCompile() {
	type Settings struct {
		Port int `env:"PORT" default:"8080"`
	}
	schema, err := gowalker.Compile[Settings]()
	if err != nil {
		panic(err)
	}
	field, _ := schema.Root().Lookup("Port")
	env, _ := field.Tag("env")
	fmt.Println(field.Name(), env.Name, field.Tags().Get("default"))
	// Output: Port PORT 8080
}

func ExampleParseTag() {
	tag := gowalker.ParseTag("id,pk,omitempty")
	fmt.Println(tag.Name, tag.Has("pk"), tag.Has("unique"))
	// Output: id true false
}

// A library refuses a tag key it does not read that misspells one it does,
// rather than ignore it; another library's key, such as json, is left alone.
func ExampleMisspeltTagKey() {
	type Server struct {
		Port int `json:"port" env:"PORT" defualt:"8080"`
	}
	known := []string{"env", "default"}
	schema, err := gowalker.Compile[Server]()
	if err != nil {
		panic(err)
	}
	for _, f := range schema.Root().Fields() {
		for key := range f.TagKeys() {
			meant, ok := gowalker.MisspeltTagKey(key, known)
			if ok {
				fmt.Printf("field %s: tag key %q; did you mean %q?\n", f.Name(), key, meant)
			}
		}
	}
	// Output: field Port: tag key "defualt"; did you mean "default"?
}

func ExampleWithTaggedFields_conventions() {
	type Base struct {
		ID int `json:"id"`
	}
	type Event struct {
		Base
		Kind string
	}
	engine := gowalker.MustNew(gowalker.WithTaggedFields("json",
		gowalker.UntaggedName(strings.ToLower),
		gowalker.PromoteEmbedded(),
	))
	schema, err := engine.Compile[Event]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		fmt.Println(field.Name(), field.Index())
	}
	// Output:
	// id [0 0]
	// kind [1]
}

func ExampleWithJSONFields() {
	type Base struct {
		ID int `json:"id"`
	}
	type Event struct {
		Base
		Kind   string `json:"kind,omitempty"`
		Quoted string `json:"'q'"` // a quoted name names nothing: keeps its Go name
		Secret string `json:"-"`
	}
	engine := gowalker.MustNew(gowalker.WithJSONFields("json"))
	schema, err := engine.Compile[Event]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		fmt.Println(field.Name(), field.Index())
	}
	// Output:
	// id [0 0]
	// kind [1]
	// Quoted [2]
}

func ExampleNewTypeCache() {
	type Row struct {
		ID    int    `db:"id,pk"`
		Email string `db:"email"`
	}
	columns := gowalker.NewTypeCache(gowalker.MustNew(gowalker.WithTaggedFields("db")),
		func(s *gowalker.Schema) ([]string, error) {
			var names []string
			for _, field := range s.Root().Fields() {
				names = append(names, field.Name())
			}
			return names, nil
		})
	names, err := columns.For[Row]()
	if err != nil {
		panic(err)
	}
	fmt.Println(names)
	// Output: [id email]
}

func ExampleTypeVisit_Inherited() {
	type Auth struct{ Token string }
	type Config struct {
		Auth Auth `sensitive:"true"`
		Host string
	}
	schema, err := gowalker.Compile[Config]()
	if err != nil {
		panic(err)
	}
	err = schema.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		kind := v.Shape.Kind()
		if kind == reflect.String {
			_, sensitive := v.Inherited("sensitive")
			fmt.Println(v.Route[len(v.Route)-1].Field.Name(), sensitive)
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
	// Output:
	// Token true
	// Host false
}

func ExampleWithAtomicImplementers() {
	type Config struct {
		Started time.Time
		Name    string
	}
	engine := gowalker.MustNew(gowalker.WithAtomicImplementers(reflect.TypeFor[encoding.TextUnmarshaler]()))
	schema, err := engine.Compile[Config]()
	if err != nil {
		panic(err)
	}
	started, _ := schema.Root().Lookup("Started")
	fmt.Println(started.Shape().Atomic())
	// Output: true
}

func ExampleShape_Declarations() {
	type User struct {
		ID       int    `json:"id" db:"id"`
		Password string `json:"-" db:"password_hash"`
		//lint:ignore U1000 the example lists a private field
		session string
	}
	engine := gowalker.MustNew(gowalker.WithJSONFields("json", gowalker.KeepHidden()))
	schema, err := engine.Compile[User]()
	if err != nil {
		panic(err)
	}
	// The columns include the field the json view hides.
	for _, d := range schema.Root().Declarations() {
		column, ok := d.GoField.Tag.Lookup("db")
		if d.State == gowalker.Skipped || !ok {
			fmt.Println(d.GoField.Name, d.State)
			continue
		}
		fmt.Printf("%s %v json=%q db=%q\n", d.GoField.Name, d.State, d.Field.Name(), column)
	}
	// Output:
	// ID Named json="id" db="id"
	// Password Unnamed json="" db="password_hash"
	// session Skipped
}

func ExampleAccessor_Locate() {
	type Audit struct {
		Count int `json:"count"`
	}
	type Row struct {
		*Audit
		Name string `json:"name"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Row]()
	if err != nil {
		panic(err)
	}
	count, err := schema.AccessName("count")
	if err != nil {
		panic(err)
	}
	var row Row
	// The nil *Audit is allocated and attached; the decoder writes the field.
	location, err := count.Locate(reflect.ValueOf(&row).Elem(), gowalker.WithPointerAllocation())
	if err != nil {
		panic(err)
	}
	err = json.Unmarshal([]byte("42"), location.Addr().Interface())
	if err != nil {
		panic(err)
	}
	fmt.Println(row.Count)
	// Output: 42
}

// Match tells a member spelled in another case from an unknown one, as
// encoding/json decodes them: json:"K" and json:"k" each match exactly, and
// the Kelvin sign folds to the first declared.
func ExampleShape_Match() {
	type Reading struct {
		Kelvin int `json:"K"`
		Count  int `json:"k"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Reading]()
	if err != nil {
		panic(err)
	}
	for _, member := range []string{"K", "k", "\u212a", "unit"} {
		field, match := schema.Root().Match(member)
		if field == nil {
			fmt.Printf("%+q: %s\n", member, match)
			continue
		}
		fmt.Printf("%+q: %s %s\n", member, match, field.GoField().Name)
	}
	// Output:
	// "K": ExactMatch Kelvin
	// "k": ExactMatch Count
	// "\u212a": FoldedMatch Kelvin
	// "unit": NoMatch
}

// A map field is a leaf without NestedFields, and its shape still has its key.
func ExampleShape_JSONKey() {
	type Inventory struct {
		Counts map[uint16]int `json:"counts"`
		Flags  map[bool]int   `json:"flags"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Inventory]()
	if err != nil {
		panic(err)
	}
	counts, _ := schema.Root().Lookup("counts")
	key := counts.Shape().Key()
	for _, member := range []string{"7", "007", "+7", "70000", "seven"} {
		k, canonical, ok := key.JSONKey(member)
		if !ok {
			fmt.Printf("%q: no uint16 key\n", member)
			continue
		}
		fmt.Printf("%q: key %v, written %q, canonical %t\n", member, k.Interface(), canonical, key.IsCanonicalJSONKey([]byte(member)))
	}
	flags, _ := schema.Root().Lookup("flags")
	fmt.Println(flags.Shape().Key().CheckJSONKey())
	// Output:
	// "7": key 7, written "7", canonical true
	// "007": key 7, written "7", canonical false
	// "+7": no uint16 key
	// "70000": no uint16 key
	// "seven": no uint16 key
	// gowalker: json key bool: unsupported map key: encoding/json reads no member name into it, or writes none for it
}

// A collection element in hand is read relative to itself: At gives the
// element's node its own schema, compiling nothing.
func ExampleSchema_At() {
	type Upstream struct {
		Port int `koanf:"port"`
	}
	type Config struct {
		Upstreams []Upstream `koanf:"upstreams"`
	}
	keys := gowalker.MustNew(gowalker.WithTaggedFields("koanf", gowalker.NestedFields()))
	schema, err := keys.Compile[Config]()
	if err != nil {
		panic(err)
	}
	upstreams, _ := schema.Root().Lookup("upstreams")
	element, err := schema.At(upstreams.Shape().Elem())
	if err != nil {
		panic(err)
	}
	port, err := element.AccessName("port")
	if err != nil {
		panic(err)
	}
	cfg := Config{Upstreams: []Upstream{{Port: 80}, {Port: 443}}}
	for _, upstream := range cfg.Upstreams {
		var value int
		value, err = port.GetAs[int](upstream)
		if err != nil {
			panic(err)
		}
		fmt.Println(value)
	}
	// Output:
	// 80
	// 443
}

// A declared-view walk visits the inline owner as well as the field it
// promotes, so a library can check the tags on both; Inherited reads the
// owner's.
func ExampleWithDeclaredView() {
	type Audit struct {
		CreatedBy string `json:"created_by"`
	}
	type Row struct {
		Audit `audit:"required"`
		ID    int `json:"id"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Row]()
	if err != nil {
		panic(err)
	}
	edges := map[gowalker.EdgeKind]string{gowalker.FieldEdge: "field", gowalker.InlineEdge: "inline"}
	err = schema.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		if v.Depth == 0 {
			return gowalker.Continue, nil
		}
		edge := v.Route[len(v.Route)-1]
		audit, _ := v.Inherited("audit")
		fmt.Printf("%s %s audit=%q\n", edges[edge.Kind], edge.Field.GoField().Name, audit)
		return gowalker.Continue, nil
	}, gowalker.WithDeclaredView())
	if err != nil {
		panic(err)
	}
	// Output:
	// inline Audit audit="required"
	// field CreatedBy audit="required"
	// field ID audit=""
}

// A field declared on the outer struct shadows one promoted from an embedded
// struct, as encoding/json writes it. Without ResolveByDepth the two claims
// on "id" fail compilation.
func ExampleResolveByDepth() {
	type Audit struct {
		ID int `db:"id"`
	}
	type Row struct {
		Audit
		ID int `db:"id"`
	}
	naming := gowalker.WithTaggedFields("db", gowalker.PromoteEmbedded())
	_, err := gowalker.MustNew(naming).Compile[Row]()
	fmt.Println(errors.Is(err, gowalker.ErrSchema))
	schema, err := gowalker.MustNew(naming, gowalker.ResolveByDepth()).Compile[Row]()
	if err != nil {
		panic(err)
	}
	for _, d := range schema.Root().Declarations() {
		fmt.Println(d.Field.GoSelector(), d.State)
	}
	// Output:
	// true
	// Audit InlineOwner
	// Audit.ID Shadowed
	// ID Named
}

// Two embedded structs at one depth both promote ID. encoding/json writes
// neither; DropTies drops both instead of failing compilation.
func ExampleDropTies() {
	type A struct{ ID int }
	type B struct{ ID int }
	type Row struct {
		A
		B
		Name string `json:"name"`
	}
	_, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Row]()
	fmt.Println(errors.Is(err, gowalker.ErrSchema))
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json"), gowalker.DropTies()).Compile[Row]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		fmt.Println(field.Name())
	}
	// Output:
	// true
	// name
}

func ExampleWithCaseFoldNames() {
	type Config struct {
		LogLevel string `koanf:"loglevel"`
	}
	keys := gowalker.MustNew(gowalker.WithTaggedFields("koanf"), gowalker.WithCaseFoldNames())
	schema, err := keys.Compile[Config]()
	if err != nil {
		panic(err)
	}
	field, ok := schema.Root().Lookup("LOGLEVEL")
	fmt.Println(field.Name(), ok)
	// Output: loglevel true
}

// A library checks every declared field of a struct against the tag keys it
// reads, and words its own refusal; json, which another library reads, is
// near none of them.
func ExampleShape_MisspeltTagKeys() {
	type Server struct {
		Port int    `env:"PORT" defualt:"8080"`
		Host string `Env:"HOST" json:"host"`
	}
	schema, err := gowalker.Compile[Server]()
	if err != nil {
		panic(err)
	}
	for _, m := range schema.Root().MisspeltTagKeys([]string{"env", "default"}) {
		fmt.Printf("%s.%s: tag key %q; did you mean %q?\n", m.DeclaringType.Name(), m.GoField.Name, m.Written, m.Meant)
	}
	// Output:
	// Server.Port: tag key "defualt"; did you mean "default"?
	// Server.Host: tag key "Env"; did you mean "env"?
}

// TagKeys refuses a tag reflect.StructTag stops reading early: here the
// space after "default:" hides that key from Lookup.
func ExampleTagKeys() {
	keys, err := gowalker.TagKeys(`env:"PORT" default:"8080"`)
	fmt.Println(keys, err)
	_, err = gowalker.TagKeys(`env:"PORT" default: "8080"`)
	var tagErr *gowalker.TagError
	fmt.Println(errors.As(err, &tagErr), err)
	// Output:
	// [env default] <nil>
	// true struct tag is malformed at byte 11: want key:"value" pairs separated by spaces
}

func ExampleLookupTag() {
	tag := reflect.StructTag(`db:"" json:"id,omitempty"`)
	db, ok := gowalker.LookupTag(tag, "db")
	fmt.Printf("%q %t\n", db.Name, ok)
	jsonTag, ok := gowalker.LookupTag(tag, "json")
	fmt.Printf("%q %t %t\n", jsonTag.Name, ok, jsonTag.Has("omitempty"))
	_, ok = gowalker.LookupTag(tag, "env")
	fmt.Println(ok)
	// Output:
	// "" true
	// "id" true true
	// false
}

// Past its capacity an engine compiles a new type on every call and counts
// it in Uncached.
func ExampleEngine_CacheStats() {
	type A struct{ N int }
	type B struct{ N int }
	engine := gowalker.MustNew(gowalker.WithCacheCapacity(1))
	_, err := engine.Compile[A]()
	if err != nil {
		panic(err)
	}
	for range 2 {
		_, err = engine.Compile[B]()
		if err != nil {
			panic(err)
		}
	}
	stats := engine.CacheStats()
	fmt.Println(stats.Entries, stats.Capacity, stats.Uncached)
	// Output: 1 1 2
}

// A service logs the types its cache is too small for.
func ExampleWithOnUncached() {
	type A struct{ N int }
	type B struct{ N int }
	engine := gowalker.MustNew(
		gowalker.WithCacheCapacity(1),
		gowalker.WithOnUncached(func(t reflect.Type) { fmt.Println("compiled again:", t.Name()) }),
	)
	for range 2 {
		_, err := engine.Compile[A]()
		if err != nil {
			panic(err)
		}
		_, err = engine.Compile[B]()
		if err != nil {
			panic(err)
		}
	}
	// Output:
	// compiled again: B
	// compiled again: B
}

func ExampleShape_AllFields() {
	type Row struct {
		ID   int    `db:"id"`
		Name string `db:"name"`
	}
	schema, err := gowalker.MustNew(gowalker.WithTaggedFields("db")).Compile[Row]()
	if err != nil {
		panic(err)
	}
	for ordinal, field := range schema.Root().AllFields() {
		fmt.Println(ordinal, field.Name())
	}
	// Output:
	// 0 id
	// 1 name
}

func ExampleTypeCache_CacheStats() {
	type Row struct{ ID int }
	columns := gowalker.NewTypeCache(gowalker.MustNew(gowalker.WithUnboundedCache()),
		func(s *gowalker.Schema) (int, error) {
			n := s.Root().NumFields()
			return n, nil
		})
	for range 3 {
		_, err := columns.For[Row]()
		if err != nil {
			panic(err)
		}
	}
	stats := columns.CacheStats()
	fmt.Println(stats.Entries, stats.Unbounded, stats.Uncached)
	// Output: 1 true 0
}

// A library builds its own message from the two fields of a conflict.
func ExampleNameConflict() {
	type Row struct {
		ID    int `db:"id"`
		Owner int `db:"id"`
	}
	_, err := gowalker.MustNew(gowalker.WithTaggedFields("db")).Compile[Row]()
	conflict, isConflict := errors.AsType[*gowalker.NameConflict](err)
	if isConflict {
		fmt.Printf("column %q: %s and %s\n", conflict.Name, conflict.First.GoSelector(), conflict.Second.GoSelector())
	}
	// Output: column "id": ID and Owner
}

// The error text leaves out the path, whose map keys can be caller data; a
// caller that may show it reads Path.
func ExampleError() {
	type Config struct {
		Ports map[string]int
	}
	cfg := Config{Ports: map[string]int{"api": 8080}}
	_, err := gowalker.GetAs[string](cfg, `Ports["api"]`)
	fmt.Println(errors.Is(err, gowalker.ErrType))
	fmt.Println(err)
	failure, isFailure := errors.AsType[*gowalker.Error](err)
	if isFailure {
		location, _ := failure.Path.MarshalText()
		fmt.Println(failure.Op, string(location))
	}
	// Output:
	// true
	// gowalker: get int: incompatible type
	// get Ports["api"]
}

func ExampleTypeText() {
	t := reflect.TypeFor[struct {
		Password string `default:"hunter2"`
	}]()
	fmt.Println(gowalker.TypeText(t))
	// Output: struct { Password string }
}

// A decoder marks the members it has met in a slice indexed by Ordinal, and
// refuses a member met twice, whatever its case.
func ExampleField_Ordinal() {
	type Point struct {
		X int `json:"x"`
		Y int `json:"y"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Point]()
	if err != nil {
		panic(err)
	}
	root := schema.Root()
	met := make([]bool, root.NumFields())
	for _, member := range []string{"x", "y", "X"} {
		field, match := root.Match(member)
		if match == gowalker.NoMatch {
			fmt.Println(member, "unknown")
			continue
		}
		ordinal := field.Ordinal()
		if met[ordinal] {
			fmt.Println(member, "repeats", field.Name())
			continue
		}
		met[ordinal] = true
		fmt.Println(member, "sets", field.Name())
	}
	// Output:
	// x sets x
	// y sets y
	// X repeats x
}

func ExampleField_GoSelector() {
	type Audit struct {
		ID int `json:"audit_id"`
	}
	type Row struct {
		Audit
		Name string `json:"name"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Row]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		fmt.Println(field.Name(), field.GoSelector())
	}
	// Output:
	// audit_id Audit.ID
	// name Name
}

// A field promoted through an unexported embedded pointer cannot be written
// where the pointer is nil, so a decoder refuses it up front.
func ExampleField_UnallocatableParent() {
	type audit struct {
		By string `json:"by"`
	}
	type Row struct {
		//lint:ignore U1000 the example reads the embedded field through reflection
		*audit
		Name string `json:"name"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json")).Compile[Row]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		parent, ok := field.UnallocatableParent()
		if ok {
			fmt.Printf("%s: refused, behind %s\n", field.Name(), parent.Name)
			continue
		}
		fmt.Printf("%s: writable\n", field.Name())
	}
	// Output:
	// by: refused, behind audit
	// name: writable
}

func ExampleSchema_WalkValueReflect() {
	type Config struct {
		Host string
		Port int
	}
	schema, err := gowalker.Compile[Config]()
	if err != nil {
		panic(err)
	}
	cfg := Config{Host: "example.com", Port: 8080}
	err = schema.WalkValueReflect(reflect.ValueOf(cfg), func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Field != nil {
			fmt.Println(v.Field.Name(), v.Value.Interface())
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
	// Output:
	// Host example.com
	// Port 8080
}

func ExampleWithMapAllocation() {
	type Config struct {
		Labels map[string]string
	}
	var cfg Config
	err := gowalker.Set(&cfg, `Labels["team"]`, "core")
	fmt.Println(errors.Is(err, gowalker.ErrNil))
	err = gowalker.Set(&cfg, `Labels["team"]`, "core", gowalker.WithMapAllocation())
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Labels)
	// Output:
	// true
	// map[team:core]
}

// A value walk sorts string keys itself; other keys need an order.
func ExampleWithMapKeyOrder() {
	ports := map[int]string{443: "https", 80: "http"}
	schema, err := gowalker.Compile[map[int]string]()
	if err != nil {
		panic(err)
	}
	visit := func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Depth == 1 {
			fmt.Println(v.Path.Steps()[0].Key(), v.Value.Interface())
		}
		return gowalker.Continue, nil
	}
	err = schema.WalkValue(ports, visit)
	fmt.Println(errors.Is(err, gowalker.ErrKey))
	byPort := gowalker.WithMapKeyOrder(func(a, b reflect.Value) bool {
		less := a.Int() < b.Int()
		return less
	})
	err = schema.WalkValue(ports, visit, byPort)
	if err != nil {
		panic(err)
	}
	// Output:
	// true
	// 80 http
	// 443 https
}

// Without an order, entries of a map whose keys are not strings come in Go's
// map order, which suits a visitor that does not depend on it.
func ExampleWithUnorderedMaps() {
	weights := map[int]int{1: 10, 2: 20, 3: 30}
	schema, err := gowalker.Compile[map[int]int]()
	if err != nil {
		panic(err)
	}
	total := 0
	err = schema.WalkValue(weights, func(v gowalker.ValueVisit) (gowalker.Control, error) {
		if v.Depth == 1 {
			total += int(v.Value.Reflect().Int())
		}
		return gowalker.Continue, nil
	}, gowalker.WithUnorderedMaps())
	if err != nil {
		panic(err)
	}
	fmt.Println(total)
	// Output: 60
}

func ExampleWithLeaveEvents() {
	type Server struct{ Port int }
	type Config struct{ Server Server }
	schema, err := gowalker.Compile[Config]()
	if err != nil {
		panic(err)
	}
	events := map[gowalker.VisitKind]string{gowalker.Enter: "enter", gowalker.Leave: "leave"}
	err = schema.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		fmt.Println(v.Depth, events[v.Kind], v.Shape.Type().Name())
		return gowalker.Continue, nil
	}, gowalker.WithLeaveEvents())
	if err != nil {
		panic(err)
	}
	// Output:
	// 0 enter Config
	// 1 enter Server
	// 2 enter int
	// 2 leave int
	// 1 leave Server
	// 0 leave Config
}
