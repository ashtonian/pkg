package config

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
)

const (
	redactedValue = "[REDACTED]"
	// cycleValue stands in for a struct pointer, map or slice that leads
	// back to one already being printed. Printing it with %v instead would
	// bypass redaction, or recurse forever.
	cycleValue = "[CYCLE]"
)

// Print formats accepted by [WithFormat].
const (
	FormatTable    = "table"
	FormatJSON     = "json"
	FormatYAML     = "yaml"
	FormatEnv      = "env"
	FormatMarkdown = "markdown"
)

// sensitivePatterns are the substrings that make a key in free text a
// credential's for [RedactText]: text is not split into words, so the
// patterns match anywhere in a key. Field names and map keys are judged by
// whole words instead (see credentialWords). This is a fixed-size array (not
// a slice) so it cannot be appended to or reassigned — safe for concurrent
// reads without synchronisation.
var sensitivePatterns = [...]string{
	"password", "secret", "token", "key", "credential",
	"auth", "private", "apikey", "api_key", "dsn",
}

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

// WithFallbackEnvPrefixes names the prefixes a [WithEnvPrefixes] load reads
// beneath the one [PrintUsage], [PrintTemplate] and [PrintEnv] are given, in
// precedence order, so their output follows that load: a load with
// WithEnvPrefixes("APP_WORKER", "APP") is described by
//
//	config.PrintUsage[Config]("APP_WORKER", config.WithFallbackEnvPrefixes("APP"))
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
	envPrefixes := envPrefixList(append([]string{envPrefix}, o.envFallbacks...))
	return envPrefixes
}

// WithUsageColumn adds a column to [PrintUsage]'s table and Markdown, after
// the variables, or after the key when there is no prefix: title heads it,
// upper-cased in the table as its headings are, and value gives each entry's
// cell. Columns are added in the order of the calls. JSON and FormatEnv are
// unaffected: [Usage] gives each entry to a program that extends them.
//
//	flags := func(e config.UsageEntry) string { return flagOf[e.Key] }
//	config.PrintUsage[AppConfig]("APP", config.WithFormat(config.FormatMarkdown),
//		config.WithUsageColumn("Flag", flags))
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

// PrintRedacted writes a struct's fields, keyed by koanf path, redacting
// sensitive values. A value is sensitive when its field, or any struct, slice
// or map field containing it, is tagged sensitive:"true", or when it can
// hold text and a name it sits under has a credential word among its words
// (password, secret, token, key, ...; Keyspace has none):
// the leaf field's name, the name of any map or slice containing it, or any
// map key above it. A struct field's name does not cover the struct it holds
// — an Auth block's fields are judged by their own names — but a map key's
// covers everything beneath it. Maps and slices, including dynamic ones held
// in interfaces and nested to any depth, are expanded element by element, so
// no container is printed whole while something inside it is unchecked; a
// sensitive map, list or interface is one redacted value, since the keys it
// holds may themselves be secrets. A key a koanf:",remain" field collects is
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
// write error, an ErrSchema error for a structural problem or a misspelt tag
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
		w := &valueTree{visiting: map[visit]bool{}}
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
// not serialization: every value is its fmt %v text, and maps and slices are
// expanded entry by entry. It returns nil on every error
// [RedactedMapChecked] returns — a reached type with invalid or ambiguous
// keys, or a misspelt tag key; use RedactedMapChecked to receive the error.
func RedactedMap(cfg any) map[string]string {
	result, _ := RedactedMapChecked(cfg)
	return result
}

// RedactedMapChecked returns [RedactedMap]'s values, or nil and ErrSchema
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

// collectEntries flattens cfg into print entries using the same key rules as
// [Fields]. Slices and maps are expanded element by element, including
// dynamic values held in interfaces, so a sensitive-looking map key is judged
// like a sensitive-looking field name.
func collectEntriesChecked(cfg any) ([]printEntry, error) {
	w := &entryWalk{visiting: map[visit]bool{}}
	val := reflect.ValueOf(cfg)
	// Judged by type first, as in valueTree.root.
	matched := !val.IsValid() || !isBranch(derefType(val.Type()))
	if matched {
		return nil, nil
	}
	for val.Kind() == reflect.Pointer {
		if val.IsNil() {
			return nil, nil
		}
		w.visiting[visitOf(val)] = true
		val = val.Elem()
	}
	w.walkStruct(val, nil, site{})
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
	visiting map[visit]bool
}

// visit identifies a struct pointer, map or slice by its address and type; a
// struct and its first field share an address, so the type is part of it.
type visit struct {
	ptr uintptr
	typ reflect.Type
}

func visitOf(v reflect.Value) visit {
	mapped := visit{ptr: v.Pointer(), typ: v.Type()}
	return mapped
}

// site is where a value sits: the field name or map key a sensitive-name
// check reads, the description to print, and whether an enclosing tag or
// sensitive name already covers it.
type site struct {
	named     bool // its field name or map key looks like a credential's
	desc      string
	sensitive bool
	// keyed marks a map key: a dynamic name whose sensitivity covers
	// everything beneath it, structs included.
	keyed bool
	// beneathInterface marks a value an interface holds, or one beneath
	// it: its map entries are members (keyPath.member), as CanonicalKey
	// spells them.
	beneathInterface bool
}

// walkStruct emits entries for val's fields, val sitting at under:
// under.sensitive is true beneath a field tagged sensitive:"true", so
// tagging a container hides everything in it.
func (w *entryWalk) walkStruct(val reflect.Value, prefix keyPath, under site) {
	if w.err != nil {
		return
	}
	schema, err := declaredOf(val.Type())
	if err != nil {
		w.err = err
		return
	}
	for m, vals := range schema.members(side{v: val, present: true}, side{}, schema.remainWhole(under.sensitive)) {
		if vals[0].IsValid() {
			w.walkValue(prefix.child(m.seg), vals[0], m.site(under))
		}
	}
}

// walkValue emits the entries for the value at path.
func (w *entryWalk) walkValue(path keyPath, v reflect.Value, s site) {
	elem := v
	for elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Interface {
		if elem.IsNil() {
			w.leaf(path, v, reflect.Value{}, s)
			return
		}
		kind := elem.Kind()
		if kind == reflect.Interface {
			s.beneathInterface = true
		}
		kind = elem.Kind() // any pointer: one into an interface can lead back to itself
		if kind == reflect.Pointer {
			if !w.enter(elem) {
				w.cycle(path, v, s)
				return
			}
			defer delete(w.visiting, visitOf(elem))
		}
		elem = elem.Elem()
	}

	named := s.named
	switch {
	case isBranch(elem.Type()):
		w.walkStruct(elem, path, site{sensitive: s.sensitive || s.keyed && named, beneathInterface: s.beneathInterface})
	case (s.sensitive || named) && expandable(elem.Type()):
		// Its keys and elements may be secrets: one redacted value.
		w.leaf(path, v, elem, s)
	case elem.Kind() == reflect.Map && expandable(elem.Type()) && elem.Len() > 0:
		if !w.enter(elem) {
			w.cycle(path, v, s)
			return
		}
		defer delete(w.visiting, visitOf(elem))
		for _, e := range sortedEntries(elem) {
			w.walkValue(path.entry(e.name, s.beneathInterface), e.value, site{
				named:            isSensitiveName(e.name) && textCapable(elem.Type().Elem()),
				desc:             s.desc,
				sensitive:        s.sensitive || named,
				keyed:            true,
				beneathInterface: s.beneathInterface,
			})
		}
	case (elem.Kind() == reflect.Slice || elem.Kind() == reflect.Array) && !opaque(elem.Type()) && elem.Len() > 0 && holdsContainers(elem.Type().Elem()):
		kind := elem.Kind()
		if kind == reflect.Slice {
			if !w.enter(elem) {
				w.cycle(path, v, s)
				return
			}
			defer delete(w.visiting, visitOf(elem))
		}
		inner := site{named: s.named, desc: s.desc, sensitive: s.sensitive || named, keyed: s.keyed, beneathInterface: s.beneathInterface}
		for i := range elem.Len() {
			w.walkValue(path.index(i), elem.Index(i), inner)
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
	k := visitOf(v)
	if w.visiting[k] {
		return false
	}
	w.visiting[k] = true
	return true
}

func (w *entryWalk) cycle(path keyPath, v reflect.Value, s site) {
	w.entries = append(w.entries, printEntry{name: path.String(), value: cycleValue, typeName: gowalker.TypeText(v.Type()), desc: s.desc})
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
	t = derefType(t)
	switch {
	case seen[t]:
		return true
	case isBranch(t), t.Kind() == reflect.Map, t.Kind() == reflect.Interface:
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
func (w *entryWalk) leaf(path keyPath, declared, value reflect.Value, s site) {
	text := "<nil>"
	typ := declared.Type()
	if value.IsValid() {
		text = fmt.Sprintf("%v", value.Interface())
		kind := declared.Kind()
		if kind == reflect.Interface {
			typ = value.Type()
		}
	}
	if s.sensitive || s.named || value.IsValid() && uncheckedHolder(value) {
		text = redactedValue
	} else {
		masked, changed := redactByteText(value)
		if changed {
			text = masked
		} else {
			text = RedactText(text)
		}
	}
	w.entries = append(w.entries, printEntry{name: path.String(), value: text, typeName: gowalker.TypeText(typ), desc: s.desc})
}

// uncheckedHolder reports a value printed whole that could hold a sensitive
// value the walk did not inspect: a struct decoded from text or by its own
// decoder, or a slice of them, whose %v text would show every field. An
// empty container shows nothing.
func uncheckedHolder(v reflect.Value) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Map, reflect.Slice, reflect.Array:
		vLen := v.Len()
		if vLen == 0 {
			return false
		}
	}
	ok := mayHoldSensitive(v.Type(), map[reflect.Type]bool{})
	return ok
}

// taggedSensitive reports a field its tag makes sensitive: sensitive:"true",
// or a secret:"<ref>" tag naming where its value comes from. Any sensitive
// value but "false" counts, so a misspelled one still redacts; loading
// refuses it (see checkTags).
func taggedSensitive(tag reflect.StructTag) bool {
	secret := tag.Get("secret")
	v, ok := tag.Lookup("sensitive")
	matched := ok && v != "false" || secret != "" && secret != "-"
	return matched
}

// nameSensitive reports a field its name makes sensitive: one named like a
// credential that does not opt out with sensitive:"false".
func nameSensitive(f reflect.StructField) bool {
	ok := f.Tag.Get("sensitive") != "false" && isSensitiveName(f.Name) && textCapable(f.Type)
	return ok
}

// textCapable limits credential-name inference to types that can contain text.
func textCapable(t reflect.Type) bool {
	ok := textCapableType(t, map[reflect.Type]bool{})
	return ok
}

func textCapableType(t reflect.Type, seen map[reflect.Type]bool) bool {
	t = derefType(t)
	if seen[t] {
		return false
	}
	seen[t] = true
	pointerTo := reflect.PointerTo(t)
	if pointerTo.Implements(textUnmarshaler) {
		return true
	}
	kind := t.Kind()
	switch kind {
	case reflect.String, reflect.Map, reflect.Interface:
		return true
	case reflect.Slice, reflect.Array:
		ok := t.Elem().Kind() == reflect.Uint8 || textCapableType(t.Elem(), seen)
		return ok
	case reflect.Struct:
		for f := range t.Fields() {
			if f.IsExported() && textCapableType(f.Type, seen) {
				return true
			}
		}
	}
	return false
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
