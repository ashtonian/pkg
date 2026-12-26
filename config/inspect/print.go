package inspect

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

// Print formats accepted by [WithFormat].
const (
	FormatTable    = "table"
	FormatJSON     = "json"
	FormatYAML     = "yaml"
	FormatEnv      = "env"
	FormatMarkdown = "markdown"
)

// PrintOption configures output of PrintRedacted.
type PrintOption func(*printOptions)

type printOptions struct {
	format              string
	writer              io.Writer
	sortByName          bool
	includeDescriptions bool
	envFallbacks        []string
	usageColumns        []usageColumn
}

func defaultPrintOptions() printOptions {
	p := printOptions{writer: os.Stdout}
	return p
}

// formatOr is the format WithFormat chose, or def.
func (o printOptions) formatOr(def string) string {
	if o.format == "" {
		return def
	}
	return o.format
}

// WithFormat sets the output format. Each printer documents the formats it
// writes and its default; any other value makes it return an error.
func WithFormat(format string) PrintOption {
	printOption := func(o *printOptions) {
		o.format = format
	}
	return printOption
}

// WithWriter sets the output destination. Defaults to os.Stdout.
func WithWriter(w io.Writer) PrintOption {
	printOption := func(o *printOptions) {
		o.writer = w
	}
	return printOption
}

// WithFallbackEnvPrefixes names the prefixes a [config.WithEnvPrefixes] load reads
// beneath the one [PrintUsage], [PrintTemplate] and [PrintEnv] are given, in
// precedence order, so their output follows that load: a load with
// WithEnvPrefixes("APP_WORKER", "APP") is described by
//
//	inspect.PrintUsage[Config]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"))
//
// Every variable is listed in the order the load reads them. Where one
// variable is written for a key, as PrintEnv and FormatEnv write one, it is
// the one under the first prefix, and a name another key reads under any of
// the prefixes is not written. The last call wins.
func WithFallbackEnvPrefixes(prefixes ...string) PrintOption {
	list := slices.Clone(prefixes)
	printOption := func(o *printOptions) {
		o.envFallbacks = list
	}
	return printOption
}

// envPrefixes is the prefix list a printer given envPrefix describes.
func (o printOptions) envPrefixes(envPrefix string) []string {
	envPrefixes := schema.EnvPrefixList(append([]string{envPrefix}, o.envFallbacks...))
	return envPrefixes
}

// WithUsageColumn adds a column to [PrintUsage]'s table and Markdown, after
// the variables, or after the key when there is no prefix: title heads it,
// upper-cased in the table as its headings are, and value gives each entry's
// cell. Columns are added in the order of the calls. JSON and FormatEnv are
// unaffected: [Usage] gives each entry to a program that extends them.
//
//	flags := func(e inspect.UsageEntry) string { return flagOf[e.Key] }
//	inspect.PrintUsage[AppConfig]("APP", inspect.WithFormat(inspect.FormatMarkdown),
//		inspect.WithUsageColumn("Flag", flags))
func WithUsageColumn(title string, value func(UsageEntry) string) PrintOption {
	printOption := func(o *printOptions) {
		o.usageColumns = append(slices.Clone(o.usageColumns), usageColumn{title, value})
	}
	return printOption
}

// WithSortByName sorts the rows by key: PrintRedacted's table and JSON,
// PrintUsage and PrintExplain. Other output keeps declaration order.
func WithSortByName() PrintOption {
	printOption := func(o *printOptions) {
		o.sortByName = true
	}
	return printOption
}

// WithIncludeDescriptions adds each field's desc tag to PrintRedacted's
// table and JSON output. PrintUsage and PrintTemplate always show it; other
// output does not.
func WithIncludeDescriptions() PrintOption {
	printOption := func(o *printOptions) {
		o.includeDescriptions = true
	}
	return printOption
}

type printEntry struct {
	name     string
	value    string
	typeName string
	desc     string
}

// PrintRedacted writes a struct's fields, keyed by config key, redacting
// sensitive values. A value is sensitive when its field, or any struct, slice
// or map field containing it, is tagged sensitive:"true", or when it can
// hold text and a name it sits under has a credential word among its words
// (password, secret, token, key, ...; Keyspace has none):
// the leaf field's name, the name of any map or slice containing it, or any
// map key above it. A field's names are its Go name, its key, the former keys
// its alias tag lists and the variables its env tag lists, and any one of
// them counts. A struct field's name does not cover the struct it holds
// — an Auth block's fields are judged by their own names — but a map key's
// covers everything beneath it. Maps and slices, including dynamic ones held
// in interfaces and nested to any depth, are expanded element by element, so
// no container is printed whole while something inside it is unchecked; a
// sensitive map, list or interface is one redacted value, since the keys it
// holds may themselves be secrets. A key a config:",remain" field collects is
// a key of its struct (plugins.foo), judged as a map entry is, and a
// sensitive remain field is one redacted value at section[*]. A value
// printed whole — a struct decoded from text or by its own decoder, or a
// slice of them — is redacted when its type could hold a sensitive value.
// No option prints a sensitive value.
//
// [WithFormat] selects FormatTable (the default: one row per key), FormatJSON
// (an object of key → value text) or FormatYAML (the config nested as it is
// written in a file, values typed as they decode, keys in declaration
// order); [PrintEnv] writes it as environment variables. It returns the first
// write error, an [config.ErrSchema] error for a structural problem or a misspelt tag
// key, or an error for an unknown format. Schema errors produce no output. It
// never decodes default/example tags.
func PrintRedacted(cfg any, opts ...PrintOption) error {
	po := defaultPrintOptions()
	for _, opt := range opts {
		opt(&po)
	}

	entries, err := collectEntriesChecked(cfg)
	if err != nil {
		return err
	}
	if po.sortByName {
		slices.SortFunc(entries, func(a, b printEntry) int {
			n := cmp.Compare(a.name, b.name)
			return n
		})
	}

	s := po.formatOr(FormatTable)
	switch s {
	case FormatTable:
		err = printTable(po.writer, entries, po.includeDescriptions)
		return err
	case FormatJSON:
		err = printJSON(po.writer, entries, po.includeDescriptions)
		return err
	case FormatYAML:
		y := &yamlWriter{ew: &errWriter{w: po.writer}}
		w := &valueTree{visiting: map[schema.Visit]bool{}}
		n := w.root(cfg)
		if w.err != nil {
			return w.err
		}
		y.mapping(n, 0, false, 0, "")
		return y.ew.err
	default:
		err = fmt.Errorf("config: unknown print format %q (want %q, %q or %q)",
			po.format, FormatTable, FormatJSON, FormatYAML)
		return err
	}
}

// RedactedMap returns a config's leaf values as text keyed by path, every
// sensitive value (as [PrintRedacted] defines it) replaced by "[REDACTED]".
// It is for diagnostics — a status endpoint, a reload response, a log line —
// not serialization: every value is its fmt %v text, a URL and a time zone
// their own, and maps and slices are expanded entry by entry. It returns nil
// on every error [RedactedMapChecked] returns — a reached type with invalid
// or ambiguous keys, or a misspelt tag key; use RedactedMapChecked to receive
// the error.
func RedactedMap(cfg any) map[string]string {
	result, _ := RedactedMapChecked(cfg)
	return result
}

// RedactedMapChecked returns [RedactedMap]'s values, or nil and [config.ErrSchema]
// when a reached type has invalid or ambiguous keys or a misspelt tag key —
// a misspelt sensitive tag would print the value it means to hide. No partial
// map is returned. Like PrintRedacted, it does not decode default or example
// tags.
func RedactedMapChecked(cfg any) (map[string]string, error) {
	entries, err := collectEntriesChecked(cfg)
	if err != nil {
		return nil, err
	}
	result := make(map[string]string, len(entries))
	for _, e := range entries {
		result[e.name] = e.value
	}
	return result, nil
}

// collectEntriesChecked flattens cfg into print entries using the same key rules as
// [config.Fields]. Slices and maps are expanded element by element, including
// dynamic values held in interfaces, so a sensitive-looking map key is judged
// like a sensitive-looking field name.
func collectEntriesChecked(cfg any) ([]printEntry, error) {
	w := &entryWalk{visiting: map[schema.Visit]bool{}}
	val := reflect.ValueOf(cfg)
	// Judged by type first, as in valueTree.root.
	matched := !val.IsValid() || !schema.IsBranch(schema.DerefType(val.Type()))
	if matched {
		return nil, nil
	}
	for val.Kind() == reflect.Pointer {
		if val.IsNil() {
			return nil, nil
		}
		w.visiting[schema.VisitOf(val)] = true
		val = val.Elem()
	}
	w.walkStruct(val, nil, schema.Site{})
	if w.err != nil {
		return nil, w.err
	}
	return w.entries, nil
}

type entryWalk struct {
	entries []printEntry
	err     error
	// visiting holds the struct pointers, maps and slices on the current
	// path, so a cycle in the value graph ends instead of recursing forever.
	visiting map[schema.Visit]bool
}

// walkStruct emits entries for val's fields, val sitting at under:
// under.sensitive is true beneath a field tagged sensitive:"true", so
// tagging a container hides everything in it.
func (w *entryWalk) walkStruct(val reflect.Value, prefix keypath.Path, under schema.Site) {
	if w.err != nil {
		return
	}
	root, err := schema.DeclaredOf(val.Type())
	if err != nil {
		w.err = err
		return
	}
	for m, vals := range root.Members(schema.Side{V: val, Present: true}, schema.Side{}, root.RemainWhole(under.Sensitive)) {
		if vals[0].IsValid() {
			w.walkValue(prefix.Child(m.Seg), vals[0], m.Site(under))
		}
	}
}

// walkValue emits the entries for the value at path.
func (w *entryWalk) walkValue(path keypath.Path, v reflect.Value, s schema.Site) {
	elem := v
	for elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Interface {
		if elem.IsNil() {
			w.leaf(path, v, reflect.Value{}, s)
			return
		}
		kind := elem.Kind()
		if kind == reflect.Interface {
			s.BeneathInterface = true
		}
		kind = elem.Kind() // any pointer: one into an interface can lead back to itself
		if kind == reflect.Pointer {
			if !w.enter(elem) {
				w.cycle(path, v, s)
				return
			}
			defer delete(w.visiting, schema.VisitOf(elem))
		}
		elem = elem.Elem()
	}

	named := s.Named
	switch {
	case schema.IsBranch(elem.Type()):
		w.walkStruct(elem, path, schema.Site{Sensitive: s.Sensitive || s.Keyed && named, BeneathInterface: s.BeneathInterface})
	case (s.Sensitive || named) && expandable(elem.Type()):
		// Its keys and elements may be secrets: one redacted value.
		w.leaf(path, v, elem, s)
	case elem.Kind() == reflect.Map && expandable(elem.Type()) && elem.Len() > 0:
		if !w.enter(elem) {
			w.cycle(path, v, s)
			return
		}
		defer delete(w.visiting, schema.VisitOf(elem))
		for _, e := range schema.SortedEntries(elem) {
			w.walkValue(path.Entry(e.Name, s.BeneathInterface), e.Value, schema.Site{
				Named:            schema.IsSensitiveName(e.Name) && schema.TextCapable(elem.Type().Elem()),
				Desc:             s.Desc,
				Sensitive:        s.Sensitive || named,
				Keyed:            true,
				BeneathInterface: s.BeneathInterface,
			})
		}
	case (elem.Kind() == reflect.Slice || elem.Kind() == reflect.Array) && !schema.Opaque(elem.Type()) && elem.Len() > 0 && holdsContainers(elem.Type().Elem()):
		kind := elem.Kind()
		if kind == reflect.Slice {
			if !w.enter(elem) {
				w.cycle(path, v, s)
				return
			}
			defer delete(w.visiting, schema.VisitOf(elem))
		}
		inner := schema.Site{Named: s.Named, Desc: s.Desc, Sensitive: s.Sensitive || named, Keyed: s.Keyed, BeneathInterface: s.BeneathInterface}
		for i := range elem.Len() {
			w.walkValue(path.Index(i), elem.Index(i), inner)
		}
	default:
		// Scalars, self-decoding structs, maps whose keys have no text, empty
		// containers and slices of scalars. A sensitive leaf is redacted
		// whole — including `APIKeys []string`.
		w.leaf(path, v, elem, s)
	}
}

// enter records a struct pointer, map or slice on the current path; false
// means it is already there.
func (w *entryWalk) enter(v reflect.Value) bool {
	k := schema.VisitOf(v)
	if w.visiting[k] {
		return false
	}
	w.visiting[k] = true
	return true
}

func (w *entryWalk) cycle(path keypath.Path, v reflect.Value, s schema.Site) {
	w.entries = append(w.entries, printEntry{name: path.String(), value: redact.CyclePlaceholder, typeName: gowalker.TypeText(v.Type()), desc: s.Desc})
}

// holdsContainers reports whether slice or array elements of type t may hold
// structs or maps at any depth, and so must be expanded rather than printed
// whole: struct branches, maps, interfaces (whose dynamic value is only known
// per element) and slices or arrays of those. A recursive container type
// (type Tree []Tree) is expanded too; its values end, and the walk's cycle
// guard stops one that does not.
func holdsContainers(t reflect.Type) bool {
	ok := holdsContainersOf(t, map[reflect.Type]bool{})
	return ok
}

func holdsContainersOf(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = schema.DerefType(t)
	switch {
	case seen[t]:
		return true
	case schema.IsBranch(t), t.Kind() == reflect.Map, t.Kind() == reflect.Interface:
		return true
	case t.Kind() == reflect.Slice, t.Kind() == reflect.Array:
		seen[t] = true
		ok := holdsContainersOf(t.Elem(), seen)
		return ok
	}
	return false
}

// leaf emits one entry. declared is the value as found, for its type; value
// is it dereferenced, or invalid when nil.
func (w *entryWalk) leaf(path keypath.Path, declared, value reflect.Value, s schema.Site) {
	typ := declared.Type()
	matched := declared.Kind() == reflect.Interface && value.IsValid()
	if matched {
		typ = value.Type()
	}
	text := "<nil>"
	switch {
	case s.Sensitive || s.Named || value.IsValid() && schema.UncheckedHolder(value):
		text = redact.Placeholder
	case value.IsValid():
		text, _ = schema.RedactedText(value)
	}
	w.entries = append(w.entries, printEntry{name: path.String(), value: text, typeName: gowalker.TypeText(typ), desc: s.Desc})
}

// errWriter keeps the first write error so a run of writes is checked once.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.w, format, args...)
}

func printTable(w io.Writer, entries []printEntry, includeDesc bool) error {
	nameW, valW, typeW := len("FIELD"), len("VALUE"), len("TYPE")
	for _, e := range entries {
		nameW = max(nameW, len(e.name))
		valW = max(valW, len(e.value))
		typeW = max(typeW, len(e.typeName))
	}

	ew := &errWriter{w: w}
	if includeDesc {
		row := fmt.Sprintf("%%-%ds  %%-%ds  %%-%ds  %%s\n", nameW, valW, typeW)
		ew.printf(row, "FIELD", "VALUE", "TYPE", "DESCRIPTION")
		ew.printf("%s\n", strings.Repeat("-", nameW+valW+typeW+30))
		for _, e := range entries {
			ew.printf(row, e.name, e.value, e.typeName, e.desc)
		}
		return ew.err
	}
	row := fmt.Sprintf("%%-%ds  %%-%ds  %%s\n", nameW, valW)
	ew.printf(row, "FIELD", "VALUE", "TYPE")
	ew.printf("%s\n", strings.Repeat("-", nameW+valW+20))
	for _, e := range entries {
		ew.printf(row, e.name, e.value, e.typeName)
	}
	return ew.err
}

func printJSON(w io.Writer, entries []printEntry, includeDesc bool) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if includeDesc {
		type jsonEntry struct {
			Value       string `json:"value"`
			Type        string `json:"type"`
			Description string `json:"description,omitempty"`
		}
		m := make(map[string]jsonEntry, len(entries))
		for _, e := range entries {
			m[e.name] = jsonEntry{Value: e.value, Type: e.typeName, Description: e.desc}
		}
		err := enc.Encode(m)
		return err
	}
	m := make(map[string]string, len(entries))
	for _, e := range entries {
		m[e.name] = e.value
	}
	err := enc.Encode(m)
	return err
}

// shellQuote single-quotes s, closing the quote around each quote it holds.
func shellQuote(s string) string {
	quote := "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	return quote
}
