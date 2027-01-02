package config

import (
	"fmt"
	"reflect"

	"github.com/ashtonian/pkg/config/internal/decode"
	"github.com/ashtonian/pkg/config/internal/defaults"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
)

const (
	// ReloadRestart, "restart", is the default reload class: a process restart
	// is required.
	ReloadRestart = schema.ReloadRestart
	// ReloadLive, "live", declares that an applier applies changes in place.
	ReloadLive = schema.ReloadLive
)

// Field is one leaf key of a configuration struct: the unit a default tag, an
// environment variable or a CLI flag sets.
type Field struct {
	// Path is the key's dot-path, e.g. "db.max_conns".
	Path string
	// Tag is the leaf's struct tag; read default, flag, desc and the rest from
	// it. It holds a sensitive leaf's default as declared, so it is for code to
	// read: JSON leaves it out, and [Field.Format] withholds it where it must.
	Tag reflect.StructTag `json:"-"`
	// Type is the leaf's declared Go type.
	Type reflect.Type
	// Sensitive reports that inspect.PrintRedacted redacts the leaf's value: it, or
	// a struct above it, is tagged sensitive:"true", or one of its names has
	// a credential word among its words (password, secret, token, key, ...:
	// APIKey and DBPassword do, Keyspace does not) and its type can contain
	// text, without sensitive:"false". Its names are its Go field name, its
	// key, the former keys its alias tag lists and the variables its env tag
	// lists. Plain numbers, booleans and durations are not inferred
	// sensitive. A struct field's name does not cover the struct it holds.
	Sensitive bool
	// EnvRef marks a string or []string whose decoded values name environment variables.
	EnvRef bool
	// Reload is the inherited reload class: restart by default, live or a custom label.
	Reload string
	// Index is the leaf's index sequence in the config struct, for
	// reflect.Value.FieldByIndex (or FieldByIndexErr, when a pointer on the
	// way may be nil).
	Index []int
}

// EnvVar is the environment variable the environment layer reads for f under
// prefix — a prefix [WithEnvPrefix] or [WithEnvPrefixes] was given, with or
// without its trailing "_". It is empty when prefix is.
func (f Field) EnvVar(prefix string) string {
	envVar := schema.Field(f).EnvVar(prefix)
	return envVar
}

// EnvVars returns every variable the environment layer reads for f under
// prefixes, as [WithEnvPrefixes] takes them, the first winning when several
// are set: [Field.EnvVar] under each prefix, most specific first, then the
// names its env tag lists, read as written. With no prefix the environment
// is not read, and there are none.
func (f Field) EnvVars(prefixes ...string) []string {
	names := schema.Field(f).EnvVars(prefixes...)
	return names
}

// PrintableExample returns f's `example` tag and true when diagnostics may
// print it: under the rule [Field.PrintableDefault] applies to a default.
func (f Field) PrintableExample() (string, bool) {
	example, ok := schema.Field(f).PrintableExample()
	return example, ok
}

// PrintableDefault returns f's `default` tag and true when diagnostics may
// print it, and false when f has no default or it must be withheld: f is
// Sensitive, or its type could hold a sensitive value beneath it — a map or
// interface, whose entries only a decoded value reveals, or a struct, slice
// or array holding a sensitive field or one of those.
func (f Field) PrintableDefault() (string, bool) {
	def, ok := schema.Field(f).PrintableDefault()
	return def, ok
}

// printedField is a Field that fmt prints as it does any struct.
type printedField Field

// Format prints f as fmt prints a struct, under every verb, with [REDACTED]
// for a Tag that diagnostics may not print: f is Sensitive, or it has a
// default or an example that [Field.PrintableDefault] or
// [Field.PrintableExample] withholds. A [Change] or an inspect.UsageEntry
// prints its Field the same way. fmt calls no method on what a struct holds
// in an unexported field, so a Field kept in one prints with its Tag.
func (f Field) Format(s fmt.State, verb rune) {
	printed := printedField(f)
	if !f.printableTag() {
		printed.Tag = redact.Placeholder
	}
	format := fmt.FormatString(s, verb)
	_, _ = fmt.Fprintf(s, format, printed)
}

func (f Field) printableTag() bool {
	if f.Sensitive {
		return false
	}
	_, hasDefault := f.Tag.Lookup("default")
	_, printableDefault := f.PrintableDefault()
	if hasDefault && !printableDefault {
		return false
	}
	_, hasExample := f.Tag.Lookup("example")
	_, printableExample := f.PrintableExample()
	ok := !hasExample || printableExample
	return ok
}

// Fields reports every leaf key of T in declaration order. It is the single
// definition of how a config struct maps to keys, shared by struct-tag
// defaults, environment-variable mapping, redacted printing and the
// kongprovider flag bridge:
//
//   - A key segment is the config tag's name, or the lowercased field name when
//     the tag has none. Options after a comma are not part of the name.
//   - Unexported fields, config:"-" and config:",remain" are skipped. A load
//     refuses an unexported field with a tag config reads.
//     config:",squash" merges a struct's keys into its parent, as mapstructure
//     decodes it — an unexported embedded struct's exported fields too, as
//     encoding/json promotes them. An embedded pointer to an unexported
//     struct cannot be allocated, and a schema squashing one is refused with
//     ErrSchema.
//   - Pointers are followed. A struct is descended into unless it decodes
//     itself — encoding.TextUnmarshaler (time.Time, netip.Addr, ...) or
//     mapstructure's Unmarshaler — or is a url.URL or a time.Location: such
//     a struct is one leaf decoded whole, exactly as decoding treats it.
//   - Maps, slices, arrays and interfaces are leaves.
//   - A struct type is never re-entered while it is being walked, so a
//     recursive type yields the keys above the recursion rather than
//     recursing forever. Values for the recursive part still decode from
//     files; they just have no default, environment or flag key.
//
// A T that is not a struct, a pointer to one included, or whose keys are
// invalid or ambiguous, has no fields. Use [FieldsChecked] to distinguish an
// empty catalog from an invalid schema.
func Fields[T any]() []Field {
	fields := schema.FieldsAs[Field](reflect.TypeFor[T]())
	return fields
}

// FieldsChecked returns the same catalog as [Fields], or ErrSchema for a
// non-struct root, invalid key or ambiguous name. It reads tags as metadata;
// it does not decode defaults or examples. Load validates those separately.
// The returned slice and field indexes are caller-owned copies of cached metadata.
func FieldsChecked[T any]() ([]Field, error) {
	fields, err := schema.FieldsCheckedAs[Field](reflect.TypeFor[T]())
	return fields, err
}

// FieldFor returns the declared field a key of T names. A struct field's key
// returns its Field, Index included. A key inside a map or list —
// items[0].port, limits["/upload"] — returns a Field synthesized for every
// element or entry: Path is the pattern (items[*].port), Tag and Type the
// element's, Sensitive inherited from what holds it, and Index nil. A key
// beneath an interface returns the interface's field, which owns whatever
// the value holds. A key a config:",remain" field collects — one no other
// field of its struct reads, by any spelling — returns the remain field,
// which owns it the same way: Path is the pattern of every key it collects
// (plugins[*]), Tag, Type, Reload and Index the field's own, and Sensitive
// set when the field or what holds it is sensitive, or the key is named like
// a credential. A key beneath one walks into the remain map's element type,
// as beneath any map entry. The map keys and indexes in key need not exist
// in any config. Inspection does not decode default/example tags. A field T
// does not have, a selector of the wrong kind, an index past a fixed array's
// end, or a key that does not parse is an ErrKey error.
func FieldFor[T any](key string) (Field, error) {
	f, err := schema.FieldFor(reflect.TypeFor[T](), key)
	if err != nil {
		return Field{}, err
	}
	field := Field(f)
	return field, nil
}

// FieldName returns the config key segment struct field f is known by: its
// config tag name, or its lower-cased Go name when the tag names none — the
// rule [Fields] applies. Register it on a go-playground validator
// (RegisterTagNameFunc) so validation errors read db.max_conns, the key the
// operator wrote, rather than DB.MaxConns. A field tagged config:"-" keeps its
// Go name, because "-" tells the validator to skip the field.
func FieldName(f reflect.StructField) string {
	name := schema.FieldName(f)
	return name
}

// DefaultsFromTags returns T's `default:"value"` struct tags keyed by
// dot-path, ready for [WithDefaults] or a confmap provider: each the tag's
// text (split into a list when sep is set), but a map field's key=value
// entries as a map, so a source that sets one entry merges with the others.
// Load reads them as its lowest-precedence source, and applies a map's or
// slice's element defaults to each entry the sources create; koanf and
// mapstructure do not read the tag themselves.
//
//	type ServerConfig struct {
//	    Host string `config:"host" default:"localhost"`
//	    Port int    `config:"port" default:"8080"`
//	}
//	type AppConfig struct {
//	    Server ServerConfig `config:"server"`
//	    Debug  bool         `config:"debug" default:"false"`
//	}
//	config.DefaultsFromTags[AppConfig]()
//	// {"server.host": "localhost", "server.port": "8080", "debug": "false"}
func DefaultsFromTags[T any]() map[string]any {
	defaults := schema.DefaultsFrom(schema.FieldsAs[schema.Field](reflect.TypeFor[T]()))
	return defaults
}

// ListElements returns the elements a list keeps of parts, the pieces a
// separator split one string into: each trimmed of surrounding white space,
// and the empty ones dropped, so "a, b," gives [a b]. Every list set from a
// string goes through it — a variable, a tag default, a file's string, an
// element default — so "a,b" and "a, b" set the same list. A command-line
// integration that splits a list flag itself, as Kong does, passes the
// elements through it for the flag to set the list the variable would.
func ListElements(parts []string) []string {
	elements := decode.ListElements(parts)
	return elements
}

// ForeignTagDeclarer is implemented by a struct type whose fields carry a
// tag key another library reads that sits close to one config reads: one
// character inserted, deleted, replaced or swapped away, or equal ignoring
// case, '-' and '_'. Config refuses such a key as a misspelling of its own,
// which it would otherwise ignore without a word, unless the struct
// declaring the field lists it. The list covers the fields of the struct
// that declares the method, whatever reaches them, and no others: a struct
// that embeds a declarer, and so is promoted its method, lists its own
// fields' keys by declaring a ForeignTagKeys method of its own. A type
// another package owns is covered by a defined type over it (type Section
// lib.Section) that lists its keys.
//
// ForeignTagKeys is called on a zero value, and may be called more than
// once for one type: it must be pure and return the same keys every time.
type ForeignTagDeclarer interface {
	ForeignTagKeys() []string
}

// The schema calls a ForeignTagDeclarer through a method set of its own.
var (
	_ schema.ForeignTagDeclarer = ForeignTagDeclarer(nil)
	_ ForeignTagDeclarer        = schema.ForeignTagDeclarer(nil)
)

// Defaulter is a config type that sets defaults in code, for what a default
// tag cannot say: a shared section that each program embedding it sets
// differently, or one type at several paths with different defaults.
//
//	type Brokers struct {
//	    Primary   Broker `config:"primary"`
//	    Secondary Broker `config:"secondary"`
//	}
//
//	// Only the primary broker has a default host.
//	func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }
//
// A load fills a fresh value with the default tags, then calls SetDefaults
// on every Defaulter in it — the root, its sections and pointer sections,
// and fields of named types — innermost first, so an enclosing struct's
// SetDefaults overrides a section's. What the calls change is the code
// defaults layer: above the tags, below [WithDefaults] and every source. A
// field SetDefaults leaves alone keeps its tag. A map's or list's element
// type that is a Defaulter runs for each entry a source creates, after its
// tags, as element tags apply. A nil pointer section whose type sets defaults
// is allocated for its SetDefaults and kept only if it then holds anything.
//
// An embedded struct's SetDefaults is promoted as Go promotes it: it runs as
// the enclosing struct's, unless the enclosing struct declares its own,
// which calls the embedded one when it should run. Two embedded Defaulters
// whose methods collide promote neither, which fails with [ErrSchema], as
// does SetDefaults with a value receiver, which could change nothing.
//
// SetDefaults is deterministic and does no I/O: it runs at every load and
// reload, for [CheckKey] and [DecodeKey], and wherever package
// [github.com/ashtonian/pkg/config/inspect] shows a type's defaults.
type Defaulter interface {
	SetDefaults()
}

// The defaults layer calls a Defaulter through a method set of its own.
var (
	_ defaults.Setter = Defaulter(nil)
	_ Defaulter       = defaults.Setter(nil)
)
