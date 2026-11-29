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
		value, err := id.Get(row)
		if err != nil {
			panic(err)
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
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[map[string]any]()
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
	textDecoder := reflect.TypeFor[encoding.TextUnmarshaler]()
	e, err := gowalker.New(
		gowalker.WithFieldResolver(rule),
		gowalker.WithCaseFoldNames(),
		gowalker.WithAtomicType(func(t reflect.Type) bool {
			classify := t.Kind() == reflect.Struct && (t.Implements(textDecoder) || reflect.PointerTo(t).Implements(textDecoder))
			return classify
		}),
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
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[struct{ Ports map[string]int }]()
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
		port, err := schema.Resolve(location)
		if err != nil {
			panic(err)
		}
		current, err := port.GetAs[int](&cfg)
		if err != nil {
			panic(err)
		}
		err = port.Set(&cfg, current+1)
		if err != nil {
			panic(err)
		}
	}
	fmt.Println(cfg.Ports["api"], cfg.Ports["metrics"])
	// Output: 8081 9091
}

func ExampleSchema_WalkType() {
	type Node struct{ Next *Node }
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[Node]()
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

func ExampleAccessor_Set_failure() {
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
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := e.Compile[any]()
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
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	s, err := e.Compile[Row]()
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

func ExampleAccessor_GetAs_interface() {
	row := struct{ Value any }{Value: 42}
	e, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	s, err := e.Compile[struct{ Value any }]()
	if err != nil {
		panic(err)
	}
	declared, err := s.ResolveText("Value")
	if err != nil {
		panic(err)
	}
	_, err = declared.GetAs[int](&row)
	fmt.Println(errors.Is(err, gowalker.ErrType))
	concrete, err := s.Resolve(path.Of(path.Field("Value"), path.Deref()))
	if err != nil {
		panic(err)
	}
	value, err := concrete.GetAs[int](&row)
	if err != nil {
		panic(err)
	}
	fmt.Println(value)
	// Output:
	// true
	// 42
}

func ExampleField_Tags() {
	type Settings struct {
		Port  int    `env:"PORT" default:"8080"`
		Label string `env:"LABEL" default:""`
		Debug bool   `env:"DEBUG"`
	}
	engine, err := gowalker.New()
	if err != nil {
		panic(err)
	}
	schema, err := engine.Compile[Settings]()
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
		Quoted string `json:"'q'"` // no leading identifier: keeps its Go name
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

func ExampleShape_JSONKey() {
	type Inventory struct {
		Counts map[uint16]int `json:"counts"`
		Flags  map[bool]int   `json:"flags"`
	}
	schema, err := gowalker.MustNew(gowalker.WithJSONFields("json", gowalker.NestedFields())).Compile[Inventory]()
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
