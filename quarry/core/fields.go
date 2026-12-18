package core

import (
	"cmp"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/internal/shapes"
)

// StructFields is a struct type's fields, walked once and
// shared by every view quarry builds: columns, the filter, sort, search and
// patch schemas, keyset cursor values, server-only patch paths and document
// members. The fields are the ones encoding/json writes under the
// generator's field-name tag — embedded structs promoted as encoding/json
// promotes them — plus the fields that tag hides, which columns, server-only
// paths and relations still read.
//
// A walk is read-only, and so is each *Field it holds: one walk serves every
// generator, resource and stored document of its type, so its methods return
// either a shared read-only handle or a value the caller owns, and nothing a
// caller does with either changes what another reads. Lookups and iteration
// allocate nothing.
type StructFields struct {
	typ          reflect.Type
	fields       []*Field
	external     map[string]*Field
	columnTagged map[string]*Field
	// refusedKeys are the walked fields' misspelt and retired tag keys,
	// which each generator refuses but for the ones it names as another
	// library's.
	refusedKeys []refusedTagKey
	// view is the walked struct's compiled view, which matches a name the
	// way encoding/json decodes it.
	view *gowalker.Shape
}

// Type returns the walked struct type.
func (s *StructFields) Type() reflect.Type { return s.typ }

// Len returns the number of fields.
func (s *StructFields) Len() int {
	n := len(s.fields)
	return n
}

// Fields yields the fields in declaration order, an embedded struct's
// promoted fields in place of it. slices.Collect gives the caller a slice of
// its own, to reorder or keep.
func (s *StructFields) Fields() iter.Seq[*Field] {
	fields := slices.Values(s.fields)
	return fields
}

// External returns the field named name under the field-name tag.
func (s *StructFields) External(name string) (*Field, bool) {
	f, ok := s.external[name]
	return f, ok
}

// FoldedMatch returns the field encoding/json decodes a member named name
// into when no field has that exact name but one matches it under Unicode
// simple case folding: the shallowest, then the first in declaration order
// (gowalker's Shape.Match). A field whose tag sets case:strict never matches
// this way. It allocates nothing and keeps no reference to name.
func (s *StructFields) FoldedMatch(name []byte) (*Field, bool) {
	f, match := s.view.MatchBytes(name)
	if match != gowalker.FoldedMatch {
		return nil, false
	}
	field, ok := s.external[f.Name()]
	return field, ok
}

// ColumnTagged returns the field whose column tag names column exactly.
func (s *StructFields) ColumnTagged(column string) (*Field, bool) {
	f, ok := s.columnTagged[column]
	return f, ok
}

// Field is one field of a StructFields walk: a read-only handle every reader
// of the walk shares. Its accessors return values the caller owns.
type Field struct {
	goName   string
	typ      reflect.Type
	route    []int
	external string
	tags     Tags
	enum     []string
	// dbEnum is the database enum the field's column holds, when its
	// storage tag declares one (databaseEnum); nil otherwise.
	dbEnum *Enum
	bounds Bounds
	// rules are what the field's rule tags declare (MemberRules), and
	// rulesErr why they cannot be read (CheckMemberRules).
	rules    MemberRules
	rulesErr error
	// unwritable is CheckWritable's answer, decided when the walk is built
	// (shapes.CheckWritable).
	unwritable error
}

// GoName returns the Go field name.
func (f *Field) GoName() string { return f.goName }

// Type returns the field's declared type.
func (f *Field) Type() reflect.Type { return f.typ }

// Route returns the index path from the walked type to the field, through
// the embedded structs it is promoted from, as reflect.Value.FieldByIndex
// takes it. Each call allocates the caller a copy; Value and Settable follow
// the route without one.
func (f *Field) Route() []int {
	route := slices.Clone(f.route)
	return route
}

// External returns the field's name under the field-name tag, by
// encoding/json's rule (the tag's name, else the Go name). It is empty
// when the tag hides the field (`json:"-"`).
func (f *Field) External() string { return f.external }

// Tags returns the field's annotations, parsed once. Tags holds no
// reference, so the value returned shares nothing with the walk, and
// returning it allocates nothing.
func (f *Field) Tags() Tags { return f.tags }

// Enum returns the values the field's enum tag allows, nil when it has
// none. Each call allocates the caller a copy.
func (f *Field) Enum() []string {
	enum := slices.Clone(f.enum)
	return enum
}

// Bounds returns the field's minlen, maxlen, min, max, minitems and maxitems
// tags. Each call allocates the caller a copy of each length it declares.
func (f *Field) Bounds() Bounds {
	bounds := f.bounds.Clone()
	return bounds
}

// MemberRules returns what the field's rule tags declare. JSONFieldsOf
// reads a typed document member's default, default_on and required tags;
// StructFieldsOf reads a row field's required tag alone, a column's default
// being the resource's Default option.
func (f *Field) MemberRules() MemberRules { return f.rules }

// CheckMemberRules returns why the walk could not read the field's rule
// tags: as JSONFieldsOf reads a document member's, its default, default_on
// and required tags or its constraint tags; as StructFieldsOf reads a row
// field's, its required tag, a write it names that no body of it carries,
// or a default or default_on tag, which a row field does not take. nil
// when it could.
func (f *Field) CheckMemberRules() error { return f.rulesErr }

// Hidden reports a field the field-name tag hides: it has columns, but no
// name a request can use (relations and server fields name themselves).
func (f *Field) Hidden() bool {
	hidden := f.external == ""
	return hidden
}

// RelationName returns the name filters and patches address a relation
// field by: its External name, or, when the field-name tag hides it (a
// virtual relation conventionally carries `json:"-"` to stay out of
// response payloads), its relation_name tag, else its Go name in
// snake_case. It is empty for a field with no relation tag.
func (f *Field) RelationName() string {
	if f.tags.Relation == "" {
		return ""
	}
	relationName := cmp.Or(f.external, f.tags.RelationName, SnakeCase(f.goName))
	return relationName
}

// CheckWritable refuses a field promoted through an unexported embedded
// pointer. Reflection can neither allocate that pointer nor point it at a
// copy of its parent, so neither a reader filling a fresh value, where the
// pointer is nil, nor a writer that must not write the parent it shares with
// the caller, as a patch must not, can set the field.
func (f *Field) CheckWritable() error { return f.unwritable }

// Value reads the field from v, a value of the walked struct type. A nil
// embedded pointer on the route is an error: the field is not there.
func (f *Field) Value(v reflect.Value) (reflect.Value, error) {
	if len(f.route) == 1 {
		field := v.Field(f.route[0])
		return field, nil
	}
	fv, err := v.FieldByIndexErr(f.route)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.goName, err)
		return reflect.Value{}, err
	}
	return fv, nil
}

// Settable returns the field of v, an addressable value of the walked
// struct type, for writing: nil embedded pointers on the route are
// allocated, as encoding/json allocates them when decoding.
func (f *Field) Settable(v reflect.Value) (reflect.Value, error) {
	settable, err := f.SettableThrough(v, allocateEmbedded)
	return settable, err
}

// SettableThrough is Settable with the caller deciding what each embedded
// pointer on the route points at: parent receives the pointer before the
// route follows it and must leave it non-nil. The pointer is settable
// unless it is unexported. A writer that must not write through a parent
// it shares points the pointer at a copy.
func (f *Field) SettableThrough(v reflect.Value, parent func(embedded reflect.Value) error) (reflect.Value, error) {
	for i, x := range f.route {
		matched := i > 0 && v.Kind() == reflect.Pointer
		if matched {
			err := parent(v)
			if err != nil {
				err = fmt.Errorf("field %s: %w", f.goName, err)
				return reflect.Value{}, err
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v, nil
}

func allocateEmbedded(p reflect.Value) error {
	if !p.IsNil() {
		return nil
	}
	if !p.CanSet() {
		err := fmt.Errorf("allocating the unexported embedded %s it is promoted from: reflection cannot set it", gowalker.TypeText(p.Type().Elem()))
		return err
	}
	p.Set(reflect.New(p.Type().Elem()))
	return nil
}

// Tags are the struct tags quarry reads on a field, but for the enum and
// bounds tags (Field.Enum, Field.Bounds). Option-bearing tags hold their raw
// text for the view that interprets them. Tags holds no reference: a copy
// shares nothing with the walk it came from.
type Tags struct {
	// Quarry is the field's `quarry` tag.
	Quarry Capabilities
	// Column is the column tag's text: empty when absent, "-" for a field
	// that is not a column.
	Column string
	// FieldNameOptions are the field-name tag's options (omitempty, ...).
	FieldNameOptions string

	Relation, RelationName string
	FilterOps, PatchOps    string
	Facet                  string
	Paths, Elements        string
	Storage                string
	Geo, GeoSRID           string
	GeoLat, GeoLon         string
	Indexed                bool
	Label, Description     string
	SortDefault            string
}

// Capability is a value of a field's `quarry` tag. A document's `paths`
// tag grants its members the same filter, sort and facet capabilities.
//
// Three values say how a field is written, at most one per field: patch (a
// client writes it on every write), create (a client writes it when it
// creates the row, and never changes it after) and server (only the
// server's own writes set it). A field with none is read-only to a client.
// The writes that must give a field a value are its required tag's
// (Field.MemberRules), not a capability.
type Capability string

const (
	CapabilityFilter  Capability = "filter"
	CapabilitySort    Capability = "sort"
	CapabilityPatch   Capability = "patch"
	CapabilityCreate  Capability = "create"
	CapabilitySearch  Capability = "search"
	CapabilityFacet   Capability = "facet"
	CapabilityInclude Capability = "include"
	CapabilityServer  Capability = "server"
)

// Capabilities are the values of a field's `quarry` tag. Excluded is
// `quarry:"-"`, which also keeps a document's declared paths out of sorts.
type Capabilities struct {
	Filter, Sort, Patch, Create, Search, Facet, Include, Server bool
	Excluded                                                    bool
}

// Has reports whether c grants capability.
func (c Capabilities) Has(capability Capability) bool {
	switch capability {
	case CapabilityFilter:
		return c.Filter
	case CapabilitySort:
		return c.Sort
	case CapabilityPatch:
		return c.Patch
	case CapabilityCreate:
		return c.Create
	case CapabilitySearch:
		return c.Search
	case CapabilityFacet:
		return c.Facet
	case CapabilityInclude:
		return c.Include
	case CapabilityServer:
		return c.Server
	}
	return false
}

// parseCapabilities reads a `quarry` tag. "-" or an empty tag grants
// nothing; any other value must be a list of known capabilities, so a
// misspelt one fails schema generation instead of silently turning a
// capability off. A field is written one way (Capability): two of patch,
// create and server fail it too, and so do facet and include without
// filter, which would turn themselves off. required, which the required
// tag declares, fails it naming the tag that says the same.
func parseCapabilities(tag string) (Capabilities, error) {
	var c Capabilities
	if tag == "-" {
		capabilities := Capabilities{Excluded: true}
		return capabilities, nil
	}
	if tag == "" {
		return c, nil
	}
	required := false
	for part := range strings.SplitSeq(tag, ",") {
		trimmed := strings.TrimSpace(part)
		switch Capability(trimmed) {
		case "":
		case CapabilityFilter:
			c.Filter = true
		case CapabilitySort:
			c.Sort = true
		case CapabilityPatch:
			c.Patch = true
		case CapabilityCreate:
			c.Create = true
		case requiredCapability:
			required = true
		case CapabilitySearch:
			c.Search = true
		case CapabilityFacet:
			c.Facet = true
		case CapabilityInclude:
			c.Include = true
		case CapabilityServer:
			c.Server = true
		default:
			err := fmt.Errorf("unknown quarry tag capability %q", strings.TrimSpace(part))
			return Capabilities{}, err
		}
	}
	if required {
		err := c.requiredTagError()
		return Capabilities{}, err
	}
	err := c.checkWritability()
	if err != nil {
		return Capabilities{}, err
	}
	err = c.checkFilterDependents()
	if err != nil {
		return Capabilities{}, err
	}
	return c, nil
}

// checkFilterDependents refuses facet or include without filter: a field
// is faceted and included through the entry filter gives it in the filter
// schema, so either alone would do nothing.
func (c Capabilities) checkFilterDependents() error {
	if c.Filter {
		return nil
	}
	for _, dependent := range []struct {
		capability Capability
		set        bool
	}{{CapabilityFacet, c.Facet}, {CapabilityInclude, c.Include}} {
		if dependent.set {
			err := fmt.Errorf("quarry tag capability %s needs filter: a field is faceted and included through its filter schema", dependent.capability)
			return err
		}
	}
	return nil
}

// requiredCapability is the quarry tag value the required tag replaced.
const requiredCapability Capability = "required"

// requiredTagError is the refusal of required in a quarry tag that grants
// c otherwise: it names the required tag that requires the field on the
// writes c's tag did, every body that writes it.
func (c Capabilities) requiredTagError() error {
	replacement := `required:"create,replace" for a patch field, required:"create" for a create field`
	switch {
	case c.Patch:
		replacement = `required:"create,replace"`
	case c.Create:
		replacement = `required:"create"`
	}
	err := fmt.Errorf("quarry tag capability required is the %s tag: write %s, which lists the writes that must name the field", TagRequired, replacement)
	return err
}

// checkWritability refuses a tag that writes a field two ways.
func (c Capabilities) checkWritability() error {
	var ways []string
	for _, way := range []struct {
		capability Capability
		set        bool
	}{{CapabilityPatch, c.Patch}, {CapabilityCreate, c.Create}, {CapabilityServer, c.Server}} {
		if way.set {
			ways = append(ways, string(way.capability))
		}
	}
	if len(ways) > 1 {
		err := fmt.Errorf("quarry tag names %s: a field is written one way, so name one of patch, create and server", strings.Join(ways, " and "))
		return err
	}
	return nil
}

// writableOperations are the writes whose bodies carry a field of
// capabilities c, which its required tag may name: every one for a patch
// field, a create for a create field, none for any other.
func (c Capabilities) writableOperations() WriteOperations {
	switch {
	case c.Patch:
		return AllWriteOperations
	case c.Create:
		return WriteCreate
	}
	return 0
}

type fieldsKey struct{ name, column string }

// fieldEngines holds one engine per field-name tag: naming reads no other
// tag. Each keeps every type it compiles, as views key maps by *Field and a
// walk must be the same *StructFields every time.
var fieldEngines sync.Map // field-name tag -> *gowalker.Engine

var fieldCaches sync.Map // fieldsKey -> *gowalker.TypeCache[*StructFields]

// StructFields walks t (a struct, or a pointer to one) under the
// generator's field-name and column tags. The walk is cached per type and
// tag pair. A name two fields claim goes to the field encoding/json writes
// under it: the shallower one, then at one depth the one the tag names.
// Two fields that claim a name at one depth, both tagged or both untagged,
// are an error naming both, since encoding/json writes neither and quarry
// must see exactly the fields it writes. A stored document's members are
// named by JSONFieldsOf, which drops such a tie as encoding/json does.
//
// A walked field's tag key quarry does not read that misspells one it does
// (gowalker.MisspeltTagKey) is an error naming the field, the key written
// and the key meant, and one quarry no longer reads is an error naming what
// replaced it, unless GeneratorOptions.ForeignTagKeys names it.
func (g *SchemaGenerator) StructFields(t reflect.Type) (*StructFields, error) {
	s, err := StructFieldsOf(t, g.FieldNameTag(), g.ColumnTagKey())
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, m := range s.refusedKeys {
		if !slices.Contains(g.opts.ForeignTagKeys, m.written) {
			errs = append(errs, m.err())
		}
	}
	if len(errs) > 0 {
		err = errors.Join(errs...)
		return nil, err
	}
	return s, nil
}

// StructFieldsOf is SchemaGenerator.StructFields for explicit tag keys.
func StructFieldsOf(t reflect.Type, nameTag, columnTag string) (*StructFields, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind != reflect.Struct {
		err := fmt.Errorf("expected struct type, got %s", t.Kind())
		return nil, err
	}
	c, err := fieldsCache(fieldsKey{nameTag, columnTag})
	if err != nil {
		return nil, err
	}
	s, err := c.Get(t)
	if err != nil {
		err = shapes.WalkError(t, err)
		return nil, err
	}
	return s, nil
}

func fieldsCache(k fieldsKey) (*gowalker.TypeCache[*StructFields], error) {
	c, ok := fieldCaches.Load(k)
	if ok {
		cache, _ := c.(*gowalker.TypeCache[*StructFields]) // the only type stored
		return cache, nil
	}
	engine, err := fieldEngine(k.name)
	if err != nil {
		return nil, err
	}
	cache := gowalker.NewTypeCache(engine, func(s *gowalker.Schema) (*StructFields, error) {
		structFields, buildStructFieldsErr := buildStructFields(s, k)
		return structFields, buildStructFieldsErr
	})
	actual, _ := fieldCaches.LoadOrStore(k, cache)
	stored, _ := actual.(*gowalker.TypeCache[*StructFields])
	return stored, nil
}

// fieldEngine names fields as encoding/json does under the field-name tag,
// every named field a leaf (views that read inside one, documents and
// elements, walk its type themselves). A field the tag hides is kept without
// a name, so its column survives.
func fieldEngine(nameTag string) (*gowalker.Engine, error) {
	e, ok := fieldEngines.Load(nameTag)
	if ok {
		engine, _ := e.(*gowalker.Engine) // the only type stored
		return engine, nil
	}
	engine, err := gowalker.New(
		gowalker.WithJSONFields(nameTag, gowalker.KeepHidden()),
		gowalker.WithUnboundedCache(),
	)
	if err != nil {
		err = fmt.Errorf("field walk engine: %w", err)
		return nil, err
	}
	actual, _ := fieldEngines.LoadOrStore(nameTag, engine)
	stored, _ := actual.(*gowalker.Engine)
	return stored, nil
}

func isStructType(t reflect.Type) bool {
	matched := t.Kind() == reflect.Pointer && t.Name() == ""
	if matched {
		t = t.Elem()
	}
	ok := t.Kind() == reflect.Struct
	return ok
}

// buildStructFields lists the named fields and the ones the field-name tag
// hides, in declaration order, an embedded struct's in place of it.
func buildStructFields(s *gowalker.Schema, k fieldsKey) (*StructFields, error) {
	out := &StructFields{typ: s.Type(), external: map[string]*Field{}, columnTagged: map[string]*Field{}, view: s.Root()}
	for _, d := range s.Root().Declarations() {
		sf := d.GoField
		matched := sf.Anonymous && isStructType(sf.Type) && sf.Tag.Get(k.name) == "-"
		if matched {
			err := fmt.Errorf("field %s: an embedded struct hidden by %s:\"-\" has no fields encoding/json writes; hide its fields one by one", sf.Name, k.name)
			return nil, err
		}
		if d.State != gowalker.Named && d.State != gowalker.Unnamed {
			continue
		}
		// gowalker names it, as encoding/json writes it; a row reads every
		// field's value.
		if d.State == gowalker.Named && !sf.IsExported() {
			err := fmt.Errorf("field %s: %s:%q names the unexported embedded %s, which reflection cannot read; export the type or remove the name", sf.Name, k.name, sf.Tag.Get(k.name), gowalker.TypeText(sf.Type))
			return nil, err
		}
		tags, err := readTags(sf, k)
		if err != nil {
			err = fmt.Errorf("field %s: %w", sf.Name, err)
			return nil, err
		}
		enum, bounds, err := readConstraints(sf)
		if err != nil {
			err = fmt.Errorf("field %s: %w", sf.Name, err)
			return nil, err
		}
		dbEnum, err := databaseEnum(sf, tags, enum)
		if err != nil {
			err = fmt.Errorf("field %s: %w", sf.Name, err)
			return nil, err
		}
		out.refusedKeys = append(out.refusedKeys, refusedTagKeys(d, k)...)
		rules, rulesErr := readRowRules(sf, tags.Quarry)
		f := &Field{
			goName: sf.Name, typ: sf.Type, route: d.Index, tags: tags, enum: enum, dbEnum: dbEnum, bounds: bounds,
			rules: rules, rulesErr: rulesErr, unwritable: shapes.CheckWritable(d.Field),
		}
		if d.State == gowalker.Named {
			f.external = d.Field.Name()
			out.external[f.external] = f
		}
		col, _, _ := strings.Cut(tags.Column, ",")
		if col != "" && col != "-" {
			prev, dup := out.columnTagged[col]
			if dup {
				err = fmt.Errorf("fields %s and %s both have column %q", prev.goName, f.goName, col)
				return nil, err
			}
			out.columnTagged[col] = f
		}
		out.fields = append(out.fields, f)
	}
	return out, nil
}

// A taggedText is a tag key readTags reads as text, with the field of Tags
// it reads into; a taggedBool one it reads as true or false.
type (
	taggedText struct {
		key  string
		into *string
	}
	taggedBool struct {
		key  string
		into *bool
	}
)

// textTags and boolTags pair each key readTags reads with its field of t.
// quarryTagKeys lists their keys, so a key is listed as quarry's exactly when
// it is read.
func textTags(t *Tags) []taggedText {
	tags := []taggedText{
		{"relation", &t.Relation},
		{"relation_name", &t.RelationName},
		{"filter_ops", &t.FilterOps},
		{"patch_ops", &t.PatchOps},
		{"facet", &t.Facet},
		{"paths", &t.Paths},
		{"elements", &t.Elements},
		{"storage", &t.Storage},
		{"geo", &t.Geo},
		{"geo_srid", &t.GeoSRID},
		{"geo_lat", &t.GeoLat},
		{"geo_lon", &t.GeoLon},
		{"label", &t.Label},
		{"description", &t.Description},
		{"sort_default", &t.SortDefault},
	}
	return tags
}

func boolTags(t *Tags) []taggedBool {
	tags := []taggedBool{
		{"indexed", &t.Indexed},
	}
	return tags
}

func readTags(sf reflect.StructField, k fieldsKey) (Tags, error) {
	tag := sf.Tag
	caps, err := parseCapabilities(tag.Get("quarry"))
	if err != nil {
		return Tags{}, err
	}
	_, opts, _ := strings.Cut(tag.Get(k.name), ",")
	t := Tags{Quarry: caps, Column: tag.Get(k.column), FieldNameOptions: opts}
	for _, b := range boolTags(&t) {
		*b.into, err = boolTag(tag, b.key)
		if err != nil {
			return Tags{}, err
		}
	}
	for _, s := range textTags(&t) {
		*s.into = tag.Get(s.key)
	}
	return t, nil
}

// readConstraints reads the enum and bounds tags of sf.
func readConstraints(sf reflect.StructField) (enum []string, bounds Bounds, err error) {
	text := sf.Tag.Get(ConstraintEnum)
	if text != "" {
		enum, err = ParseEnumTag(text)
		if err != nil {
			err = fmt.Errorf("%s:%q: %w", ConstraintEnum, text, err)
			return nil, Bounds{}, err
		}
	}
	bounds, err = readBounds(sf.Tag)
	if err != nil {
		return nil, Bounds{}, err
	}
	return enum, bounds, nil
}

// databaseEnum is the database enum sf's storage tag declares its column
// (StorageEnum), of labels, its enum tag's values in their order; nil when
// the tag declares none. On a relation field, a slice of target keys, it
// declares the target key's one column. The column holds a string, and the
// enum tag lists every label, so a value is one exactly when the enum
// holds it.
func databaseEnum(sf reflect.StructField, tags Tags, labels []string) (*Enum, error) {
	if tags.Storage != StorageEnum {
		return nil, nil
	}
	if tags.Relation != "" {
		keys := sf.Type
		for keys.Kind() == reflect.Pointer {
			keys = keys.Elem()
		}
		kind := keys.Kind()
		if kind == reflect.Slice {
			keys = keys.Elem()
		}
		key := TypeOf(keys)
		if key.Type != FieldTypeString {
			err := fmt.Errorf("storage:%q on a relation declares its target key's one column a database enum, which holds a string, not %s; a key of several columns declares each column's on the field holding it", StorageEnum, key.Type)
			return nil, err
		}
	}
	info := TypeOf(sf.Type)
	if tags.Relation == "" && info.Type != FieldTypeString {
		err := fmt.Errorf("storage:%q declares a database enum column, which holds a string, not %s", StorageEnum, info.Type)
		return nil, err
	}
	if len(labels) == 0 {
		err := fmt.Errorf("storage:%q declares a database enum column: list its labels in the %s tag, in the order its type declares them", StorageEnum, ConstraintEnum)
		return nil, err
	}
	e, err := NewEnum(labels)
	if err != nil {
		err = fmt.Errorf("%s:%q: %w", ConstraintEnum, sf.Tag.Get(ConstraintEnum), err)
		return nil, err
	}
	return e, nil
}

// ParseEnumTag reads an enum tag's comma-separated values. A plain value
// is trimmed; a value in single quotes is kept as written, commas and edge
// spaces included, a doubled quote inside it standing for one quote. The
// forms mix by value:
//
//	enum:"a, b"                             a | b
//	enum:"'net 30, eom',' padded','it''s'"  net 30, eom |  padded | it's
//	enum:"'',a"                             (empty) | a
//
// An empty plain value, an unterminated quote and text after a closing
// quote are errors.
func ParseEnumTag(tag string) ([]string, error) {
	var values []string
	rest := tag
	for {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		var v string
		if strings.HasPrefix(rest, "'") {
			var b strings.Builder
			i := 1
			for {
				j := strings.IndexByte(rest[i:], '\'')
				if j < 0 {
					err := fmt.Errorf("value %d: unterminated quote", len(values)+1)
					return nil, err
				}
				b.WriteString(rest[i : i+j])
				i += j + 1
				if !strings.HasPrefix(rest[i:], "'") {
					break
				}
				b.WriteByte('\'')
				i++
			}
			v, rest = b.String(), strings.TrimLeftFunc(rest[i:], unicode.IsSpace)
			if rest != "" && rest[0] != ',' {
				err := fmt.Errorf("value %d: text after its closing quote", len(values)+1)
				return nil, err
			}
		} else {
			end := strings.IndexByte(rest, ',')
			if end < 0 {
				end = len(rest)
			}
			v, rest = strings.TrimSpace(rest[:end]), rest[end:]
			if v == "" {
				err := fmt.Errorf("value %d is empty; '' declares the empty string", len(values)+1)
				return nil, err
			}
		}
		values = append(values, v)
		if rest == "" {
			return values, nil
		}
		rest = rest[1:] // the comma
	}
}

// FormatEnumTag is the enum tag that lists values, which ParseEnumTag reads
// back as values: a value is quoted when it is empty, holds a comma,
// begins with a quote or has a space at either edge, and written plain
// otherwise.
func FormatEnumTag(values []string) string {
	written := make([]string, len(values))
	for i, v := range values {
		trimmed := strings.TrimSpace(v)
		plain := v != "" && trimmed == v && !strings.Contains(v, ",") && !strings.HasPrefix(v, "'")
		if plain {
			written[i] = v
			continue
		}
		written[i] = "'" + strings.ReplaceAll(v, "'", "''") + "'"
	}
	list := strings.Join(written, ",")
	return list
}

// EnumAllows reports whether value is one of values, an enum tag's values
// as ParseEnumTag gives them, compared exactly: nothing is trimmed or
// folded, so a quoted value keeps its edge spaces. The filter and patch
// grammars decide membership by it, so each accepts what the other does
// and what the schema document lists.
func EnumAllows(values []string, value string) bool {
	enumAllows := slices.Contains(values, value)
	return enumAllows
}

// boolTag reads a tag that is "true", "false" or absent, so a misspelt
// value fails schema generation instead of reading as false.
func boolTag(tag reflect.StructTag, key string) (bool, error) {
	v, ok := tag.Lookup(key)
	switch {
	case !ok || v == "false":
		return false, nil
	case v == "true":
		return true, nil
	default:
		err := fmt.Errorf("%s: %q is neither true nor false", key, v)
		return false, err
	}
}

// HasFieldNameOption reports whether the field-name tag carries option
// (omitempty, omitzero, ...).
func (f *Field) HasFieldNameOption(option string) bool {
	hasFieldNameOption := slices.Contains(strings.Split(f.tags.FieldNameOptions, ","), option)
	return hasFieldNameOption
}

// FieldColumn is the field's column: the column tag's name, else the
// generator's convention applied to its external name (its Go name when the
// field-name tag hides it). ok is false for a field that is not a column
// (column tag "-").
func (g *SchemaGenerator) FieldColumn(f *Field) (column string, ok bool, err error) {
	name, _, _ := strings.Cut(f.tags.Column, ",")
	if name == "-" {
		return "", false, nil
	}
	base := f.external
	if base == "" {
		base = f.goName
	}
	col, err := g.ColumnName(base, f.tags.Column)
	if err != nil {
		return "", false, err
	}
	return col, true, nil
}
