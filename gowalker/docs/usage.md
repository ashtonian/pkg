# Recipes

[gowalker](../README.md) · [Guides](../README.md#guides) · [API reference](api.md)

Each recipe is a complete program with its exact output; the release check runs
them against the module's release archive. Start with the [quick start](../README.md).
Detailed rules live in the [API reference](api.md).

| Your library needs to… | Recipe |
|---|---|
| Reuse metadata for a type | [Cache per-type metadata](#cache-per-type-metadata) |
| Follow `json`-style naming with embedded structs | [Follow a naming convention](#follow-a-naming-convention) |
| Address nested sections by tag names | [Nested sections and paths](#nested-sections-and-paths) |
| Read a map entry or slice element it already holds | [Fields of an element in hand](#fields-of-an-element-in-hand) |
| Apply a tag on a section to every field inside it | [Tags a section passes down](#tags-a-section-passes-down) |
| Treat `time.Time`-like types as leaves | [Types that decode themselves](#types-that-decode-themselves) |
| Check a document's map keys as `encoding/json` reads them | [Check JSON map keys](#check-json-map-keys) |
| Name fields by its own rules: aliases, `,squash`, refused names | [Write your own field rules](#write-your-own-field-rules) |
| Tell zero, nil and unreachable apart | [Zero, nil and missing](#zero-nil-and-missing) |
| Read what an interface holds | [The value inside an interface](#the-value-inside-an-interface) |
| Write safely | [A failed write changes nothing](#a-failed-write-changes-nothing) |
| Refuse a misspelt tag key instead of ignoring it | [Refuse misspelt tag keys](#refuse-misspelt-tag-keys) |
| Report a bad declaration clearly | [Schema errors name the fields](#schema-errors-name-the-fields) |
| Visit every value, such as to redact secrets | [Walk a whole value](#walk-a-whole-value) |

## Cache per-type metadata

A database helper derives the same things for every row type: its columns, and
how to read the primary key. `NewTypeCache` shares retained results and
errors across calls and goroutines. Concurrent misses can each run the
builder, and types beyond capacity are rebuilt on each call. Keep the
builder deterministic. See [per-type metadata](api.md#per-type-metadata).

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type table struct {
	columns []string
	pk      *gowalker.Accessor
}

var tables = gowalker.NewTypeCache(gowalker.MustNew(gowalker.WithTaggedFields("db")),
	func(s *gowalker.Schema) (table, error) {
		var t table
		for _, field := range s.Root().Fields() {
			t.columns = append(t.columns, field.Name())
			tag, _ := field.Tag("db")
			if tag.Has("pk") {
				pk, err := s.AccessField(field)
				if err != nil {
					return table{}, err
				}
				t.pk = pk
			}
		}
		if t.pk == nil {
			return table{}, fmt.Errorf("%s has no db:\",pk\" column", s.Type())
		}
		return t, nil
	})

type User struct {
	ID    int    `db:"id,pk"`
	Email string `db:"email"`
	Notes string
}

func main() {
	users, err := tables.For[User]()
	if err != nil {
		panic(err)
	}
	fmt.Println(users.columns)
	for _, u := range []User{{ID: 10}, {ID: 20}} {
		id, readErr := users.pk.GetAs[int](u)
		if readErr != nil {
			panic(readErr)
		}
		fmt.Println(id)
	}
}
```

Output:

```text
[id email]
10
20
```

`Notes` has no `db` tag, so it is not a column. `Field.Tag` returns the parsed
`name,options` form; `Has("pk")` matches one option exactly. `AccessField` and
`AccessName` return the same cached accessor for a field, which reads `User` or
`*User` and writes through `*User`. Keep the engine and cache in package variables.

## Follow a naming convention

`WithJSONFields` names fields as `encoding/json` names the members it writes:
untagged fields keep their Go names, an embedded struct's fields are promoted,
and `Index` is the route through the embedded struct.

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Base struct {
	ID int `json:"id"`
}

type Event struct {
	Base
	Kind    string `json:"kind"`
	Payload string `json:",omitempty"`
	Secret  string `json:"-"`
}

var jsonNames = gowalker.MustNew(gowalker.WithJSONFields("json"))

func main() {
	schema, err := jsonNames.Compile[Event]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		tag, _ := field.Tag("json")
		fmt.Println(field.Name(), field.Index(), tag.Has("omitempty"))
	}
}
```

Output:

```text
id [0 0] false
kind [1] false
Payload [2] true
```

A name two fields claim is settled as `encoding/json` settles it: the
shallowest wins, then a field whose tag names it. A tie that remains is a
compilation error, where `encoding/json` drops every tied field; add the engine
option `DropTies` for that behavior.

Each named field is a leaf, as under `WithTaggedFields`: a nested object's
fields are not listed, matched or walked, and a path into one returns
`ErrPath`. Add `NestedFields()`, as in
`WithJSONFields("json", gowalker.NestedFields())`, when your library descends
into nested objects, as a decoder or a document validator does. Only the field
naming follows `encoding/json`; omission, encoding and custom marshalers stay
with the codec. The [API reference](api.md#tags-and-naming-conventions) lists
every rule, the tag-name grammar included.

`WithTaggedFields` with the options below builds other conventions. Its names
are the text before the first comma, and without `ResolveByDepth` every
collision is an error, which suits configuration keys, where a silent choice
hides a mistake.

| Option | Effect |
|---|---|
| none | Exported fields with an explicit tag name, each a leaf |
| `UntaggedName(fn)` | Exported fields without a tag name are named `fn(goName)` |
| `PromoteEmbedded()` | An untagged embedded struct, or pointer to one, contributes its fields |
| `DashCommaName()` | Only a tag of exactly `"-"` excludes; `"-,"` and `"-,omitempty"` name the field `-` |
| `ValidName(fn)` | A tag name `fn` refuses fails compilation, for names the library cannot use |
| `NestedFields()` | Paths and walks descend into selected structs, maps and lists |

A tag named `-` excludes its field: `db:"-"` and, without `DashCommaName`,
`db:"-,omitempty"`. Private fields are always excluded. For aliases,
`,squash`-style inlining or names your library refuses, write a
[field resolver](#write-your-own-field-rules).

## Nested sections and paths

With `NestedFields`, sections stay addressable by tag names. `ResolveText`
returns an accessor for a nested path; keep it, since arbitrary paths are not cached.

```go
package main

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

type Server struct {
	Port int `koanf:"port"`
}

type Config struct {
	Server  Server
	Workers int
}

var keys = gowalker.MustNew(gowalker.WithTaggedFields("koanf",
	gowalker.UntaggedName(strings.ToLower),
	gowalker.NestedFields(),
))

func main() {
	schema, err := keys.Compile[Config]()
	if err != nil {
		panic(err)
	}
	port, err := schema.ResolveText("server.port")
	if err != nil {
		panic(err)
	}
	var cfg Config
	err = port.Set(&cfg, 8080)
	if err != nil {
		panic(err)
	}
	value, err := port.GetAs[int](cfg)
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Server.Port, value)
}
```

Output:

```text
8080 8080
```

Paths use `.` between fields, `["key"]` for string map keys and `[0]` for
indexes. A field name in a text path must be a Go identifier: for a name such
as `log-level` or `id.part`, build the path with
`path.Of(path.Field("log-level"))` and `Resolve` it, or use `AccessName` for a
root field. `Set` follows Go assignment rules and needs a pointer to the root.

## Fields of an element in hand

A path from the root to a map entry or slice element needs its key or index.
When the element is already in hand, `At` gives its node of the compiled graph
a schema of its own, whose accessors take the element itself. Nothing is
compiled again: the engine still holds one schema.

```go
package main

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

type Upstream struct {
	Host string `koanf:"host"`
	Port int    `koanf:"port"`
}

type Config struct {
	Upstreams map[string]Upstream
}

var keys = gowalker.MustNew(gowalker.WithTaggedFields("koanf",
	gowalker.UntaggedName(strings.ToLower),
	gowalker.NestedFields(),
))

func main() {
	schema, err := keys.Compile[Config]()
	if err != nil {
		panic(err)
	}
	upstreams, _ := schema.Root().Lookup("upstreams")
	upstream, err := schema.At(upstreams.Shape().Elem())
	if err != nil {
		panic(err)
	}
	port, err := upstream.AccessName("port")
	if err != nil {
		panic(err)
	}
	cfg := Config{Upstreams: map[string]Upstream{"a": {Port: 80}, "b": {Port: 443}}}
	for _, name := range []string{"a", "b"} {
		value, readErr := port.GetAs[int](cfg.Upstreams[name])
		if readErr != nil {
			panic(readErr)
		}
		fmt.Println(name, value)
	}
	fmt.Println(keys.CacheStats().Entries)
}
```

Output:

```text
a 80
b 443
1
```

Every schema of the compilation returns the same schema for a node, so its
cached accessors are shared. A node of another compilation returns `ErrPath`.

## Tags a section passes down

Some annotations describe a whole section: everything under a field tagged
`reload:"hot"` or `sensitive:"true"` inherits it unless a deeper field says
otherwise. `TypeVisit.Inherited` returns the nearest value on the route.

```go
package main

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

type TLS struct {
	Cert string
	Key  string `reload:"boot"`
}

type Listener struct {
	Port int
	TLS  TLS
}

type Config struct {
	Listener Listener `reload:"hot"`
	DataDir  string
}

func main() {
	schema, err := gowalker.Compile[Config]()
	if err != nil {
		panic(err)
	}
	err = schema.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		if v.Shape.NumFields() > 0 {
			return gowalker.Continue, nil // report leaves only
		}
		var names []string
		for _, edge := range v.Route {
			if edge.Field == nil {
				continue // a pointer, element or key step
			}
			names = append(names, edge.Field.Name())
		}
		class, ok := v.Inherited("reload")
		if !ok {
			class = "boot"
		}
		fmt.Println(strings.Join(names, "."), class)
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
}
```

Output:

```text
Listener.Port hot
Listener.TLS.Cert hot
Listener.TLS.Key boot
DataDir boot
```

The route also includes pointer and collection steps, whose `Field` is nil.
`Inherited` also reads tags on embedded structs a field was promoted through.

## Types that decode themselves

A struct that implements `encoding.TextUnmarshaler`, like `time.Time`, is one
value to its users even though it has fields. `WithAtomicImplementers` makes
every such type a leaf, whether the method is on the value or the pointer.

```go
package main

import (
	"encoding"
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

type Version struct{ Major, Minor int }

func (v *Version) UnmarshalText(text []byte) error {
	_, err := fmt.Sscanf(string(text), "%d.%d", &v.Major, &v.Minor)
	return err
}

type Config struct {
	Name string
	Min  Version
}

func leaves(engine *gowalker.Engine) []string {
	schema, err := engine.Compile[Config]()
	if err != nil {
		panic(err)
	}
	var out []string
	err = schema.WalkType(func(v gowalker.TypeVisit) (gowalker.Control, error) {
		if v.Depth > 0 && (v.Shape.Atomic() || v.Shape.NumFields() == 0) {
			var names []string
			for _, edge := range v.Route {
				if edge.Field == nil {
					continue // a pointer, element or key step
				}
				names = append(names, edge.Field.Name())
			}
			out = append(out, strings.Join(names, "."))
		}
		return gowalker.Continue, nil
	})
	if err != nil {
		panic(err)
	}
	return out
}

func main() {
	fmt.Println(leaves(gowalker.Default()))
	fmt.Println(leaves(gowalker.MustNew(
		gowalker.WithAtomicImplementers(reflect.TypeFor[encoding.TextUnmarshaler]()),
	)))
}
```

Output:

```text
[Name Min.Major Min.Minor]
[Name Min]
```

Leaf rules accumulate: combine `WithAtomicImplementers` with `WithAtomicType`
for types matched another way. Embedding promotes methods, so a struct that
embeds `time.Time` implements `TextUnmarshaler` itself and becomes a leaf;
`encoding/json` has the same behavior.

A struct that embeds two types with `MarshalJSON` inherits neither, the two
colliding, and `encoding/json` writes it by its fields, promoting the embedded
structs' fields although each writes itself elsewhere. `WithJSONFields` names
those members whatever the leaf rules: with `WithAtomicImplementers` the
embedded types stay leaves wherever a field holds one, and their promoted
fields stay paths of the outer struct.

## Check JSON map keys

A library that validates JSON documents against a Go type finds each map's
key rule on its key shape: `Key().JSONKey(name)` reads a member name into a
key as `encoding/json` does and returns the name `encoding/json` writes for
it, `IsCanonicalJSONKey` tells whether a member already spells its key that
way, and `CheckJSONKey` refuses a key type `encoding/json` cannot use, such
as `bool`. A map field is a leaf without `NestedFields()`, and its shape still
has its key. This program reads a `map[uint16]int`'s members and checks a
`map[bool]int`'s key:

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Inventory struct {
	Counts map[uint16]int `json:"counts"`
	Flags  map[bool]int   `json:"flags"`
}

func main() {
	engine := gowalker.MustNew(gowalker.WithJSONFields("json"))
	schema, err := engine.Compile[Inventory]()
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
}
```

```text
"7": key 7, written "7", canonical true
"007": key 7, written "7", canonical false
"+7": no uint16 key
"70000": no uint16 key
"seven": no uint16 key
gowalker: json key bool: unsupported map key: encoding/json reads no member name into it, or writes none for it
```

## Write your own field rules

When a preset is not enough, `WithFieldResolver` receives each
`reflect.StructField` and returns a `FieldRule`: a name, aliases, `Skip`,
`Inline` to expose an embedded struct's fields, `Atomic` to make this one field
a leaf, or `Unnamed` to keep it, nameless, for `Declarations` and `AccessField`
only. The [field views](api.md#field-views) list the rules for embedded structs
and exact member names that `WithJSONFields` uses. This resolver reads a `cfg` tag, aliases from an `alias` tag and
`,squash`, and refuses a name that is not lower case:

```go
package main

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

type Database struct {
	Port int `cfg:"port" alias:"listen_port"`
}

type Config struct {
	Database `cfg:",squash"`
	Debug    bool
	Internal string `cfg:"-"`
}

type Broken struct {
	Port int `cfg:"Port"`
}

// cfgField names a field by its cfg tag, else its lower-cased Go name, reads
// aliases from an alias tag, inlines a ",squash" field and refuses a name
// that is not lower case.
func cfgField(field reflect.StructField) (gowalker.FieldRule, error) {
	name, options, _ := strings.Cut(field.Tag.Get("cfg"), ",")
	explicit := name != ""
	if !explicit {
		name = strings.ToLower(field.Name)
	}
	if name != strings.ToLower(name) {
		err := fmt.Errorf("field %s: cfg name %q is not lower case", field.Name, name)
		return gowalker.FieldRule{}, err
	}
	var aliases []string
	alias, hasAlias := field.Tag.Lookup("alias")
	if hasAlias {
		aliases = strings.Split(alias, ",")
	}
	rule := gowalker.FieldRule{
		Name:     name,
		Aliases:  aliases,
		Skip:     name == "-",
		Inline:   options == "squash",
		Explicit: explicit,
	}
	return rule, nil
}

var configs = gowalker.MustNew(gowalker.WithFieldResolver(cfgField))

func main() {
	schema, err := configs.Compile[Config]()
	if err != nil {
		panic(err)
	}
	for _, field := range schema.Root().Fields() {
		fmt.Println(field.Name(), field.Aliases(), field.Index())
	}
	port, err := schema.AccessName("listen_port")
	if err != nil {
		panic(err)
	}
	var cfg Config
	err = port.Set(&cfg, 5432)
	if err != nil {
		panic(err)
	}
	fmt.Println(cfg.Database.Port)

	_, err = configs.Compile[Broken]()
	fmt.Println(err)
}
```

Output:

```text
port [listen_port] [0 0]
debug [] [1]
5432
gowalker: compile main.Broken: invalid schema: field Port: cfg name "Port" is not lower case
```

A resolver's error fails compilation with `ErrSchema`, and its text is the
resolver's own, so name the field you refuse, as `field Port:` does here. Set
`Explicit` when the name is the field's own, such as a tag name, so
`ResolveByDepth` prefers it over a derived name at equal depth. Aliases share
the names' collision checks.

## Zero, nil and missing

`Get` reports whether it reached the location independently of the Go value.
`Count` exists and holds zero, `Child` exists and is nil, and the other two
locations cannot be reached. All four reads succeed.

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Row struct {
	Count  int
	Child  *Row
	Labels map[string]string
}

func main() {
	row := Row{}
	for _, location := range []string{"Count", "Child", "Child.Count", `Labels["absent"]`} {
		v, err := gowalker.Get(&row, location)
		if err != nil {
			panic(err)
		}
		fmt.Println(location, v.State)
	}
}
```

Output:

```text
Count Present
Child Nil
Child.Count Missing
Labels["absent"] Missing
```

`GetAs[int]` on `Child.Count` returns an error matching `gowalker.ErrMissing`
instead of a zero. An unknown field returns `ErrPath`; an index past the end
returns `ErrIndex`. Match errors with `errors.Is`.

## The value inside an interface

`GetAs` reads what a location declared `any` holds, so a decoded JSON document,
where every value is declared `any`, is read by path like a struct:

```go
package main

import (
	"encoding/json"
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

func main() {
	var doc map[string]any
	err := json.Unmarshal([]byte(`{"user": {"name": "ada", "age": 36}}`), &doc)
	if err != nil {
		panic(err)
	}
	name, err := gowalker.GetAs[string](doc, `["user"]["name"]`)
	if err != nil {
		panic(err)
	}
	fmt.Println(name)
	_, err = gowalker.GetAs[int](doc, `["user"]["age"]`)
	fmt.Println(err)
}
```

Output:

```text
ada
gowalker: get interface {}: incompatible type: the interface holds float64
```

The type must be the one the interface holds, or one it is assignable to:
nothing is converted, and `encoding/json` decodes a number into an `any` as a
float64. A pointer inside an interface is read as the pointer.

`Get` keeps the declared type, and `Set` replaces the interface's whole value.
`path.Deref()` selects what the interface, or a pointer, holds:

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
)

type Row struct{ Value any }

func main() {
	schema, err := gowalker.Compile[Row]()
	if err != nil {
		panic(err)
	}
	for _, location := range []path.Path{
		path.Of(path.Field("Value")),
		path.Of(path.Field("Value"), path.Deref()),
	} {
		accessor, err := schema.Resolve(location)
		if err != nil {
			panic(err)
		}
		value, err := accessor.Get(Row{Value: 42})
		if err != nil {
			panic(err)
		}
		fmt.Println(value.Type)
	}
}
```

Output:

```text
interface {}
int
```

Pointers and interfaces in the middle of a path are followed automatically:
a path `Payload.Name` reaches `Name` inside an interface field `Payload` that
holds a struct. `Deref`
matters only when the pointer or interface is the location you selected.

## A failed write changes nothing

`Set` follows Go assignment rules. Creating missing pointers and lossless
numeric conversion are opt-in. Here 256 does not fit in a `uint8`, so the write
fails with `ErrConversion`, and the pointer it would have allocated stays nil.

```go
package main

import (
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Limits struct{ Count uint8 }

type Config struct{ Limits *Limits }

func main() {
	var cfg Config
	err := gowalker.Set(&cfg, "Limits.Count", 256,
		gowalker.WithPointerAllocation(), gowalker.WithCheckedNumbers(),
	)
	fmt.Println(errors.Is(err, gowalker.ErrConversion), cfg.Limits == nil)
}
```

Output:

```text
true true
```

A successful write returns nil. Writing below an existing pointer, map or slice
changes the shared storage; assigning a pointer, map or slice as the value
replaces it. Map-held structs are copied, changed and stored back. See the
[write contract](api.md#writes).

## Refuse misspelt tag keys

A key a user misspells, such as `defualt:"4"`, is a key no library reads, so
the annotation is silently off. `Shape.MisspeltTagKeys(known)` compares every
declared field's tag keys with the keys your library reads and returns each one
that most likely misspells one of them: equal ignoring case, `-` and `_`, or
one character away. It checks one struct and the structs it inlines; walk the
type to check every struct the settings reach:

```go
package main

import (
	"errors"
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
)

// known are the tag keys this configuration library reads.
var known = []string{"env", "default", "sensitive"}

type Database struct {
	URL      string `env:"DATABASE_URL" sensitve:"true"`
	PoolSize int    `env:"POOL_SIZE" defualt:"4"`
}

type Settings struct {
	Port     int    `env:"PORT" default:"8080"`
	Name     string `Env:"NAME" json:"name"`
	Database Database
}

// checkTags refuses every tag key in the struct graph that misspells one of
// known. MisspeltTagKeys checks one struct, so the walk visits each struct
// the settings reach, once.
func checkTags(schema *gowalker.Schema) error {
	checked := map[*gowalker.Shape]bool{}
	var refused []error
	visit := func(v gowalker.TypeVisit) (gowalker.Control, error) {
		isStruct := v.Kind == gowalker.Enter && v.Shape.Kind() == reflect.Struct
		if !isStruct || checked[v.Shape] {
			return gowalker.Continue, nil
		}
		checked[v.Shape] = true
		for _, m := range v.Shape.MisspeltTagKeys(known) {
			refusal := fmt.Errorf("%s.%s: tag key %q is not read; did you mean %q?",
				m.DeclaringType.Name(), m.GoField.Name, m.Written, m.Meant)
			refused = append(refused, refusal)
		}
		return gowalker.Continue, nil
	}
	err := schema.WalkType(visit)
	if err != nil {
		return err
	}
	joined := errors.Join(refused...)
	return joined
}

func main() {
	schema, err := gowalker.Compile[Settings]()
	if err != nil {
		panic(err)
	}
	fmt.Println(checkTags(schema))
}
```

Output:

```text
Settings.Name: tag key "Env" is not read; did you mean "env"?
Database.URL: tag key "sensitve" is not read; did you mean "sensitive"?
Database.PoolSize: tag key "defualt" is not read; did you mean "default"?
```

`json` passes because it is near none of the keys. A key one character from
yours that another library reads, such as `bson` beside `json`, is yours to
leave alone: filter the result by `Written`, and by `State` to hold only some
fields to your keys. `MisspeltTagKey(key, known)` checks one key, and
`TagKeys(tag)` lists a tag's keys.

Compilation itself refuses a struct tag `reflect.StructTag` cannot read to its
end, such as `default: "8080"` with a space after the colon, or one that
repeats a key: the error matches `ErrSchema`, wraps a `*TagError` and names the
field. `go vet` reports the first kind too, in code it checks.

## Schema errors name the fields

Compilation errors describe the type and fields at fault, because they come
from your users' declarations. Errors about values never include map keys or
values, which can be private data; the location is in `*gowalker.Error` instead.

```go
package main

import (
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
)

type Row struct {
	ID    int `db:"id"`
	Owner int `db:"id"`
}

func main() {
	_, err := gowalker.MustNew(gowalker.WithTaggedFields("db")).Compile[Row]()
	fmt.Println(errors.Is(err, gowalker.ErrSchema))
	fmt.Println(err)
}
```

Output:

```text
true
gowalker: compile main.Row: invalid schema: fields ID and Owner of main.Row both use the name "id"
```

Use `errors.AsType[*gowalker.NameConflict](err)` to build your own message
from the two field handles, and `errors.AsType[*gowalker.Error](err)` for the
operation, path and type.

## Walk a whole value

`schema.WalkType` visits types; `schema.WalkValue` visits the actual values,
with a path for each that can be resolved again later. This program finds every
field tagged `secret:"true"`, in a nested struct and in each entry of a map of
structs, then redacts them:

```go
package main

import (
	"fmt"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
)

type Credentials struct {
	User     string
	Password string `secret:"true"`
}

type Config struct {
	Primary  Credentials
	Replicas map[string]Credentials
}

func main() {
	cfg := Config{
		Primary: Credentials{User: "app", Password: "FAKE_PRIMARY"},
		Replicas: map[string]Credentials{
			"east": {User: "reader", Password: "FAKE_EAST"},
			"west": {User: "reader", Password: "FAKE_WEST"},
		},
	}
	schema, err := gowalker.Compile[Config]()
	if err != nil {
		panic(err)
	}
	var secrets []path.Path
	collect := func(visit gowalker.ValueVisit) (gowalker.Control, error) {
		if visit.Kind != gowalker.Enter || visit.Field == nil {
			return gowalker.Continue, nil
		}
		tag, _ := visit.Field.Tag("secret")
		if tag.Name == "true" {
			secrets = append(secrets, visit.Path)
		}
		return gowalker.Continue, nil
	}
	err = schema.WalkValue(&cfg, collect)
	if err != nil {
		panic(err)
	}
	for _, location := range secrets {
		secret, resolveErr := schema.Resolve(location)
		if resolveErr != nil {
			panic(resolveErr)
		}
		setErr := secret.Set(&cfg, "[REDACTED]")
		if setErr != nil {
			panic(setErr)
		}
		text, textErr := location.MarshalText()
		if textErr != nil {
			panic(textErr)
		}
		fmt.Println(string(text))
	}
	fmt.Println(cfg.Primary, cfg.Replicas)
}
```

Output:

```text
Primary.Password
Replicas["east"].Password
Replicas["west"].Password
{app [REDACTED]} map[east:{reader [REDACTED]} west:{reader [REDACTED]}]
```

Collect paths during the walk and write afterwards, so the walk never sees the
value change under it. Visitors return `Continue`, `SkipChildren` or `Stop`.
String-keyed maps are visited in sorted order. `MarshalText` fails for a path
with a `Deref` step or a key that is not a string, such as one through a map of
pointers; print `Steps()` then. The
[walking contract](api.md#type-and-value-walking) covers ordering and limits.

[API reference](api.md) · [How it works](architecture.md) ·
[Scope](scope.md) · [Performance](performance.md)
