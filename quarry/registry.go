package quarry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"sync"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// SchemaRegistry is the schema document's source: the schemas of each
// registered name, served by SchemaFor, SchemaForContext and the
// accessors. A name is registered once. It is safe for concurrent use.
type SchemaRegistry struct {
	mu        sync.RWMutex
	entries   map[string]registryEntry
	generator *core.SchemaGenerator
}

// registryEntry is the schemas registered as name; sort is nil without
// sort fields and search nil without search fields. doc holds their
// document, and view, set by RegisterResourceViews, is the schemas a
// request sees.
type registryEntry struct {
	name   string
	filter *filter.ResourceSchema
	patch  *patch.PatchSchema
	sort   *filter.SortSchema
	search *filter.SearchSchema
	doc    *documentCache
	view   func(context.Context) (registryEntry, error)
	// mask maps the names a registered resource's field mask may name to
	// their fields (Resource.maskable); nil for a schema registered without
	// one (Register).
	mask map[string]maskField
	// list is a registered resource's list bounds, which are positive; zero
	// for a schema registered without one (Register). A value, so a view's
	// entry, built per request, allocates nothing.
	list ListSchemaResponse
}

func newEntry(name string, fs *filter.ResourceSchema, ps *patch.PatchSchema, ss *filter.SortSchema, search *filter.SearchSchema, doc *documentCache) registryEntry {
	if ss != nil && len(ss.Fields) == 0 {
		ss = nil
	}
	e := registryEntry{name: name, filter: fs, patch: ps, sort: ss, search: search, doc: doc}
	return e
}

// resourceEntry is the entry of a resource's schemas under its table, as
// live as the resource: the registry holds its schemas, not copies, and
// shares its document.
func resourceEntry(r *resourceCore) registryEntry {
	e := newEntry(r.table, r.filterSchema, r.patchSchema, r.sortSchema, r.searchSchema, r.doc)
	e.mask = r.maskable
	e.list = ListSchemaResponse{DefaultPageSize: r.pageSize, MaxPageSize: r.maxPageSize, MaxExpandRows: r.maxExpand}
	return e
}

// NewSchemaRegistry creates a registry; opts configure the generator
// Register[T] builds schemas with.
func NewSchemaRegistry(opts ...core.GeneratorOption) *SchemaRegistry {
	schemaRegistry := &SchemaRegistry{
		entries:   make(map[string]registryEntry),
		generator: core.NewSchemaGenerator(opts...),
	}
	return schemaRegistry
}

// Register generates T's filter, patch, sort and search schemas with the
// registry's generator and registers them under T's table name, for a type
// no Resource serves: schema-only discovery. It never mirrors a Resource:
// the schemas have no relations, read set, computed columns or the
// resource's options, so they can describe a grammar the resource does not
// parse. Register a Resource with RegisterResource. A name already
// registered is ErrRegistered, and the registry is unchanged.
func Register[T any](r *SchemaRegistry) error {
	// TypeFor, not TypeOf of a zero T: an interface T's zero value is nil,
	// which has no type.
	t := reflect.TypeFor[T]()
	kind := t.Kind()
	if kind == reflect.Pointer {
		t = t.Elem()
	}

	filterSchema, err := filter.GenerateFilterSchema[T](r.generator)
	if err != nil {
		err = fmt.Errorf("quarry: registering %s: filter schema: %w", gowalker.TypeText(t), err)
		return err
	}
	patchSchema, err := patch.GeneratePatchSchema[T](r.generator)
	if err != nil {
		err = fmt.Errorf("quarry: registering %s: patch schema: %w", gowalker.TypeText(t), err)
		return err
	}
	sortSchema, err := filter.GenerateSortSchema[T](r.generator)
	if err != nil {
		err = fmt.Errorf("quarry: registering %s: sort schema: %w", gowalker.TypeText(t), err)
		return err
	}
	searchSchema, err := filter.GenerateSearchSchema[T](r.generator)
	if err != nil {
		err = fmt.Errorf("quarry: registering %s: search schema: %w", gowalker.TypeText(t), err)
		return err
	}
	err = r.add(newEntry(filterSchema.Name, filterSchema, patchSchema, sortSchema, searchSchema, newDocumentCache()))
	return err
}

// RegisterResource registers res's schemas under its table: its filter
// schema (declared relations included), patch, sort and search schemas, as
// live as the resource — relations declared after registering are served
// too. A table already registered, by another resource over it or by
// Register, is ErrRegistered, and the registry is unchanged: register the
// one resource whose grammar discovery describes. A view (WithPaths, In),
// a value for one request, is not registered.
func RegisterResource[T any](r *SchemaRegistry, res *Resource[T]) error {
	err := registrable(res)
	if err != nil {
		return err
	}
	err = r.add(resourceEntry(&res.resourceCore))
	return err
}

// RegisterResourceViews registers res as RegisterResource does, with view,
// the function that picks the view of res a request sees: res itself, or
// one of its views (WithPaths) declaring the paths the request may name,
// such as its tenant's custom fields. SchemaForContext, and so the schema
// routes, serve the document of the resource view returns for the
// request's context; SchemaFor serves res's. Parse the request's lists and
// patches with the resource the same function returns, so that discovery
// and parsing agree on what a request may name.
//
// view runs on every discovery request, concurrently, so it must be safe
// for concurrent use. A resource caches its document, so a view built per
// request builds its document per request; return a view held per set of
// declarations to serve its cached one. view's error fails the request: a
// parse error is answered as it is (quarryhttp.WriteError), so an unknown
// tenant can be E2078, and any other 500/E2121. A resource it returns that
// is neither res nor a view of it fails the request too.
func RegisterResourceViews[T any](r *SchemaRegistry, res *Resource[T], view func(context.Context) (*Resource[T], error)) error {
	err := registrable(res)
	if err != nil {
		return err
	}
	if view == nil {
		err = fmt.Errorf("quarry: %s: registering views without the function that picks a request's view", res.table)
		return err
	}
	entry := resourceEntry(&res.resourceCore)
	entry.view = func(ctx context.Context) (registryEntry, error) {
		v, err := view(ctx)
		if err != nil {
			return registryEntry{}, err
		}
		// A view shares its base's patch schemas (WithPaths, In), so the
		// pointer tells res's views from another resource over its table.
		if v == nil || v.table != res.table || v.patchSchema != res.patchSchema {
			err = fmt.Errorf("the view function returned a resource that is neither %s nor a view of it", res.table)
			return registryEntry{}, err
		}
		viewEntry := resourceEntry(&v.resourceCore)
		return viewEntry, nil
	}
	addErr := r.add(entry)
	return addErr
}

// registrable refuses a resource the registry cannot register.
func registrable[T any](res *Resource[T]) error {
	if res == nil {
		err := errors.New("quarry: registering a nil resource")
		return err
	}
	if res.view {
		err := fmt.Errorf("quarry: %s: a view (WithPaths, In) is a value for one request and is not registered", res.table)
		return err
	}
	return nil
}

func (r *SchemaRegistry) add(e registryEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, taken := r.entries[e.name]
	if taken {
		err := fmt.Errorf("quarry: %s: %w", e.name, ErrRegistered)
		return err
	}
	r.entries[e.name] = e
	return nil
}

// MustRegister is like Register but panics with its error.
func MustRegister[T any](r *SchemaRegistry) {
	err := Register[T](r)
	if err != nil {
		panic(err)
	}
}

// MustRegisterResource is like RegisterResource but panics with its error.
func MustRegisterResource[T any](r *SchemaRegistry, res *Resource[T]) {
	err := RegisterResource(r, res)
	if err != nil {
		panic(err)
	}
}

// MustRegisterResourceViews is like RegisterResourceViews but panics with
// its error.
func MustRegisterResourceViews[T any](r *SchemaRegistry, res *Resource[T], view func(context.Context) (*Resource[T], error)) {
	err := RegisterResourceViews(r, res, view)
	if err != nil {
		panic(err)
	}
}

func (r *SchemaRegistry) entry(resource string) (registryEntry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[resource]
	return e, ok
}

// FilterSchema returns a copy of the filter schema for the named resource:
// changing it changes nothing a registered resource parses.
func (r *SchemaRegistry) FilterSchema(resource string) (*filter.ResourceSchema, bool) {
	e, ok := r.entry(resource)
	resourceSchema := e.filter.Clone()
	matched := ok && e.filter != nil
	return resourceSchema, matched
}

// PatchSchema returns a copy of the patch schema for the named resource.
func (r *SchemaRegistry) PatchSchema(resource string) (*patch.PatchSchema, bool) {
	e, ok := r.entry(resource)
	patchSchema := e.patch.Clone()
	matched := ok && e.patch != nil
	return patchSchema, matched
}

// SortSchema returns a copy of the sort schema for the named resource;
// false for one without sort fields.
func (r *SchemaRegistry) SortSchema(resource string) (*filter.SortSchema, bool) {
	e, ok := r.entry(resource)
	sort := e.sort.Clone()
	matched := ok && e.sort != nil
	return sort, matched
}

// SearchSchema returns a copy of the search schema for the named resource;
// false for one without search fields.
func (r *SchemaRegistry) SearchSchema(resource string) (*filter.SearchSchema, bool) {
	e, ok := r.entry(resource)
	search := e.search.Clone()
	matched := ok && e.search != nil
	return search, matched
}

// HasViews reports whether resource is registered with
// RegisterResourceViews: the document a request sees, and a view
// function's error, depend on the request, so neither may be served to
// another. It is false for a name not registered.
func (r *SchemaRegistry) HasViews(resource string) bool {
	e, ok := r.entry(resource)
	hasViews := ok && e.view != nil
	return hasViews
}

// ResourceNames returns all registered resource names, sorted.
func (r *SchemaRegistry) ResourceNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	resourceNames := slices.Sorted(maps.Keys(r.entries))
	return resourceNames
}

// --- Schema Response Types ---
//
// These *Response structs are the schema document: the JSON a
// schema-introspection endpoint serves (GET /api/{resource}/schema, see
// examples/server). Clients validate requests against it and generators read
// filter parameters from it, so it is a versioned format, pinned by a golden
// snapshot (testdata/schema_document.json). quarry builds it with SchemaFor;
// the consumer's HTTP layer serializes it.

// SchemaVersion is the schema document's format version. It changes when a
// member is removed or renamed or its meaning changes; adding a member does
// not change it. A client refuses a version it does not know.
const SchemaVersion = 1

// SchemaResponse is the schema document of one resource.
type SchemaResponse struct {
	// Version is SchemaVersion.
	Version  int    `json:"version"`
	Resource string `json:"resource"`
	// Revision identifies the document's content: the first 128 bits of
	// the SHA-256 of its JSON with Revision empty, in hex. Resource and
	// Revision are the document's identity: a client caches the document
	// by them, and a view (RegisterResourceViews) has the revision of the
	// paths it declares, so two requests whose views declare the same
	// paths share it, on any server that runs the same code. SchemaHandler
	// sends it as the document's ETag.
	Revision string `json:"revision"`
	// Key are the key columns, in key order: together they name one row, and
	// every list ends its keyset with them. Absent for a schema registered
	// without a key.
	Key    []string              `json:"key,omitempty"`
	Filter *FilterSchemaResponse `json:"filter,omitempty"`
	Patch  *PatchSchemaResponse  `json:"patch,omitempty"`
	Sort   *SortSchemaResponse   `json:"sort,omitempty"`
	Search *SearchSchemaResponse `json:"search,omitempty"`
	// Mask is what a list's field mask may name. Absent for a schema
	// registered without a resource (Register), whose mask it does not
	// know.
	Mask *MaskSchemaResponse `json:"mask,omitempty"`
	// List is a list's page bounds. Absent for a schema registered without
	// a resource (Register), whose lists it does not bound.
	List *ListSchemaResponse `json:"list,omitempty"`
}

// ListSchemaResponse is the JSON representation of a resource's list
// bounds: what a client needs to tell the page a request gets and the rows
// each of its expansions carries per item.
type ListSchemaResponse struct {
	// DefaultPageSize is the rows of a page whose request names no page size
	// (PageSize).
	DefaultPageSize int `json:"default_page_size"`
	// MaxPageSize is the most rows of a page; a larger page_size is clamped
	// to it (PageSize).
	MaxPageSize int `json:"max_page_size"`
	// MaxExpandRows is the most related rows one page's expansions carry,
	// shared evenly among them (MaxExpandRows). An item carries at most
	// its share over the page's rows, at most the relation's ExpandLimit; a
	// page too large to carry one row of each expansion per item is E2067 on
	// page_size.
	MaxExpandRows int `json:"max_expand_rows"`
}

// MaskSchemaResponse is the JSON representation of a resource's field
// mask.
type MaskSchemaResponse struct {
	// Fields are the names a list's field mask (fields) may name, sorted:
	// the fields a response carries (ListRequest.Fields).
	Fields []string `json:"fields"`
}

// FilterSchemaResponse is the JSON representation of a filter schema.
type FilterSchemaResponse struct {
	// Fields are the names a request filter may name
	// (filter.ResourceSchema.RequestFields): the filter fields and the key.
	Fields map[string]*FilterFieldResponse `json:"fields"`
}

// FilterFieldResponse is the JSON representation of a filter field.
type FilterFieldResponse struct {
	Name        string         `json:"name"`
	Label       string         `json:"label,omitempty"`
	Description string         `json:"description,omitempty"`
	DataType    core.FieldType `json:"data_type"`
	// Wire is "string" for a bool, integer or float field whose comparison
	// and set operands are JSON strings holding the value ("42"), as the
	// field reads in responses (json:",string"); absent, operands take the
	// data type's own JSON form.
	Wire core.Wire `json:"wire,omitempty"`
	// Operators are the operators the parser takes on the field
	// (filter.FieldSchema.EffectiveOperators): those it declares, then the
	// NULL tests a declared one implies.
	Operators  []filter.FilterOperator `json:"operators"`
	Indexed    bool                    `json:"indexed,omitempty"`
	Immutable  bool                    `json:"immutable,omitempty"`
	EnumValues []string                `json:"enum_values,omitempty"`
	Facetable  bool                    `json:"facetable,omitempty"`
	Searchable bool                    `json:"searchable,omitempty"`
	Includable bool                    `json:"includable,omitempty"`
	// Expandable reports a relation whose related rows a list may carry
	// beside their keys (`expand`), each the row of the relation's target
	// resource (Relation.Target), whose schema lists the names the
	// relation's field mask (`fields[name]`) may hold.
	Expandable bool `json:"expandable,omitempty"`
	// ExpandLimit is the most related rows an expansion of an Expandable
	// relation carries per item (ExpandLimit); fewer where the page's share
	// of ListSchemaResponse.MaxExpandRows is smaller.
	ExpandLimit int                     `json:"expand_limit,omitempty"`
	Group       string                  `json:"group,omitempty"`
	Order       int                     `json:"order,omitempty"`
	GeoConfig   *GeoFieldConfigResponse `json:"geo_config,omitempty"`
	// Relation describes a relation field: its kind and, for a declared
	// relation, the target resource whose schema its `$some` / `$none` /
	// `$is` / `$is_not` filters use.
	Relation *RelationResponse `json:"relation,omitempty"`
	// Elements are a JSON array's element paths, which `$some` / `$none`
	// filter on one element.
	Elements map[string]*FilterFieldResponse `json:"elements,omitempty"`
	// Elem is an array's element type.
	Elem core.FieldType `json:"elem,omitempty"`
	// Element is a scalar array's element (an array column's, or an array
	// path's), which `$some` / `$none` conditions compare with its
	// operators.
	Element *FilterFieldResponse `json:"element,omitempty"`
}

// RelationResponse is the JSON representation of a relation field.
type RelationResponse struct {
	// Kind is many_to_many, has_many or belongs_to.
	Kind string `json:"kind"`
	// Target is the target resource's name; empty for a pair table
	// compared by key alone.
	Target string `json:"target,omitempty"`
}

// GeoFieldConfigResponse is the JSON representation of geo field metadata.
type GeoFieldConfigResponse struct {
	StorageType string `json:"storage_type"`
	SRID        int    `json:"srid"`
}

// PatchSchemaResponse is the JSON representation of a patch schema.
type PatchSchemaResponse struct {
	Paths         map[string]*PatchPathResponse `json:"paths"`
	MaxOperations int                           `json:"max_operations"`
	// MaxRelationValues is the most keys one operation on a relation path
	// names, repeats counted once (E2119); 0 is unlimited.
	MaxRelationValues int `json:"max_relation_values"`
}

// PatchPathResponse is the JSON representation of a patchable path: what a
// client needs to judge a value as the server will.
type PatchPathResponse struct {
	AllowedOps []patch.PatchOp `json:"allowed_ops"`
	DataType   core.FieldType  `json:"data_type"`
	// Wire is "string" for a path whose value is a JSON string holding a
	// bool, integer or float ("42"), as the field reads in responses
	// (json:",string"); absent, values take the data type's own JSON form.
	Wire core.Wire `json:"wire,omitempty"`
	// Nullable reports that the path accepts null (remove, or clear).
	Nullable bool `json:"nullable,omitempty"`
	// EnumValues is the path's allowlist.
	EnumValues []string `json:"enum_values,omitempty"`
	// MinLength and MaxLength are the fewest and most characters (Unicode
	// code points) of a string path, or of each element of an array path.
	MinLength *int `json:"min_length,omitempty"`
	MaxLength *int `json:"max_length,omitempty"`
	// Minimum and Maximum are the inclusive bounds of a number path, or of
	// each element of an array path, as exact decimal text.
	Minimum string `json:"minimum,omitempty"`
	Maximum string `json:"maximum,omitempty"`
	// MinItems and MaxItems are the fewest and most elements of an array
	// path.
	MinItems *int `json:"min_items,omitempty"`
	MaxItems *int `json:"max_items,omitempty"`
	// Elem is an array path's element type.
	Elem core.FieldType `json:"elem,omitempty"`
	// NumberKind is the Go numeric kind of a number path, or of an array
	// path's elements (int8 … int64, uint8 … uint64, float32, float64).
	NumberKind string `json:"number_kind,omitempty"`
	// Relation reports a relation's membership path: its value is a list
	// of target keys.
	Relation bool `json:"relation,omitempty"`
	// Key are the target key's columns, in key order, of a membership
	// path whose target key has several: each key is a JSON array of a
	// value per column. A one-column key's type is Elem's.
	Key []*RelationKeyResponse `json:"key,omitempty"`
}

// RelationKeyResponse is a target key column of a membership path: the
// type and wire form of its value in each key.
type RelationKeyResponse struct {
	DataType core.FieldType `json:"data_type"`
	// Wire is "string" for an integer column whose value is a JSON string
	// holding it, as the target's field reads in responses
	// (json:",string").
	Wire       core.Wire `json:"wire,omitempty"`
	NumberKind string    `json:"number_kind,omitempty"`
}

// SortSchemaResponse is the JSON representation of a sort schema.
type SortSchemaResponse struct {
	Fields       map[string]*SortFieldResponse `json:"fields"`
	DefaultField string                        `json:"default_field,omitempty"`
	DefaultDir   filter.SortDirection          `json:"default_dir,omitempty"`
	MaxFields    int                           `json:"max_fields"`
}

// SortFieldResponse is the JSON representation of a sortable field.
type SortFieldResponse struct {
	Indexed bool `json:"indexed,omitempty"`
}

// SearchSchemaResponse is the JSON representation of a search schema.
type SearchSchemaResponse struct {
	Enabled bool     `json:"enabled"`
	Fields  []string `json:"fields"`
	// Param is the query parameter a GET list takes the search in
	// (core.WithSearchParam). Resource.ParseList reads it, and reads
	// filter.ParamSearch as well, the name every bundled client sends.
	Param string `json:"param"`
	// Member is the member a list body takes the search in
	// (Resource.ParseListBody): filter.ParamSearch, whatever Param is.
	Member string `json:"member"`
	// Mode is how the search matches (filter.SearchMode): "substring", a
	// field holding the query as one string, case folded; or "language",
	// stemmed words under Language, every query word required.
	Mode filter.SearchMode `json:"mode"`
	// Language is the text search configuration of a "language" search,
	// such as "english"; absent for "substring".
	Language string `json:"language,omitempty"`
}

// SchemaFor builds an independent metadata snapshot for the given resource:
// the registered resource's document, a resource registered with
// RegisterResourceViews included; nil for a name not registered. Changing
// the response does not change the registered schemas. Its revision is
// computed once per resource and change of its schemas (Relate), not per
// call.
func (r *SchemaRegistry) SchemaFor(resource string) *SchemaResponse {
	e, ok := r.entry(resource)
	if !ok {
		return nil
	}
	schemaFor := e.document()
	return schemaFor
}

// SchemaForContext is the schema document a request with ctx sees: for a
// resource registered with RegisterResourceViews, the document of the view
// its view function returns for ctx; for any other, SchemaFor's. A name not
// registered is a parse error matching ECodeSchemaNotFound, and a view
// function's error is returned wrapped.
func (r *SchemaRegistry) SchemaForContext(ctx context.Context, resource string) (*SchemaResponse, error) {
	e, err := r.entryForContext(ctx, resource)
	if err != nil {
		return nil, err
	}
	schemaForContext := e.document()
	return schemaForContext, nil
}

// EncodedSchema is a schema document as the schema routes serve it,
// encoded once and shared by every request that sees it: its revision and
// its compact JSON. It is read-only; SchemaForContext builds the document
// as a value to change.
type EncodedSchema struct {
	revision, etag string
	json           []byte
}

// Revision is the document's revision (SchemaResponse.Revision).
func (s EncodedSchema) Revision() string { return s.revision }

// ETag is the revision as the strong entity tag a schema route sends in
// its ETag header (RFC 9110 §8.8.3): the revision in double quotes.
func (s EncodedSchema) ETag() string { return s.etag }

// Len is the length of the document's JSON in bytes.
func (s EncodedSchema) Len() int {
	n := len(s.json)
	return n
}

// WriteTo writes the document's JSON to w, without the newline
// json.Encoder writes after a value.
func (s EncodedSchema) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(s.json)
	writeTo := int64(n)
	return writeTo, err
}

// EncodedSchemaForContext is SchemaForContext's document encoded, for a
// handler that writes it without building or encoding it per request
// (quarryhttp.SchemaHandler): the JSON json.Marshal gives for the document
// SchemaForContext returns. A resource's document, and a view's, is built
// and encoded on its first request and again only after Relate changes the
// resource; a view function that builds a view per request
// (Resource.WithPaths) builds its document per request, so hold one view
// per set of declarations it returns. Its errors are SchemaForContext's,
// and an error matching ECodeSchemaEncodingFailed for a document that does
// not encode.
func (r *SchemaRegistry) EncodedSchemaForContext(ctx context.Context, resource string) (EncodedSchema, error) {
	e, err := r.entryForContext(ctx, resource)
	if err != nil {
		return EncodedSchema{}, err
	}
	d := e.encoded()
	if d.err != nil {
		err = fmt.Errorf("quarry: %s: encoding the schema document: %w: %w", resource, ECodeSchemaEncodingFailed, d.err)
		return EncodedSchema{}, err
	}
	enc := EncodedSchema{revision: d.revision, etag: d.etag, json: d.json}
	return enc, nil
}

// entryForContext is the entry of the schemas a request with ctx sees as
// resource (SchemaForContext).
func (r *SchemaRegistry) entryForContext(ctx context.Context, resource string) (registryEntry, error) {
	e, ok := r.entry(resource)
	if !ok {
		err := core.NewError(ECodeSchemaNotFound, "no schema registered for resource "+resource, core.WithDetail("resource", resource))
		return registryEntry{}, err
	}
	if e.view == nil {
		return e, nil
	}
	v, err := e.view(ctx)
	if err != nil {
		err = fmt.Errorf("quarry: %s: view: %w", resource, err)
		return registryEntry{}, err
	}
	return v, nil
}

// document is a fresh copy of the entry's schema document, with the
// revision its cache holds.
func (e registryEntry) document() *SchemaResponse {
	resp := e.response()
	resp.Revision = e.encoded().revision
	return resp
}

// encoded is the entry's document as its cache holds it.
func (e registryEntry) encoded() *builtDocument {
	encoded := e.doc.get(e.response)
	return encoded
}

// response builds the entry's schema document without its revision.
func (e registryEntry) response() *SchemaResponse {
	resp := &SchemaResponse{Version: SchemaVersion, Resource: e.name}
	fields := slices.Sorted(maps.Keys(e.mask))
	if fields != nil {
		resp.Mask = &MaskSchemaResponse{Fields: fields}
	}
	if e.list != (ListSchemaResponse{}) {
		list := e.list
		resp.List = &list
	}
	if e.filter != nil {
		resp.Filter = filterSchemaToResponse(e.filter)
		resp.Key = slices.Clone(e.filter.PrimaryKey)
	}
	if e.patch != nil {
		resp.Patch = patchSchemaToResponse(e.patch)
	}
	if e.sort != nil {
		resp.Sort = sortSchemaToResponse(e.sort)
	}
	if e.search != nil {
		resp.Search = searchSchemaToResponse(e.search)
	}
	return resp
}

// filterSchemaToResponse lists the fields a request filter may name
// (RequestFields): its filter fields and the key, so a client validating
// against the document accepts what the parser accepts.
func filterSchemaToResponse(s *filter.ResourceSchema) *FilterSchemaResponse {
	fields := make(map[string]*FilterFieldResponse, len(s.Fields)+1)
	for name, f := range s.RequestFields() {
		fields[name] = filterFieldToResponse(f)
	}
	schemaToResponse := &FilterSchemaResponse{Fields: fields}
	return schemaToResponse
}

func filterFieldsToResponse(in map[string]*filter.FieldSchema) map[string]*FilterFieldResponse {
	fields := make(map[string]*FilterFieldResponse, len(in))
	for key, f := range in {
		fields[key] = filterFieldToResponse(f)
	}
	return fields
}

func filterFieldToResponse(f *filter.FieldSchema) *FilterFieldResponse {
	resp := &FilterFieldResponse{
		Name: f.ExternalName, Label: f.Label, Description: f.Description,
		DataType: f.DataType, Wire: f.Wire, Operators: f.EffectiveOperators(), Indexed: f.Indexed,
		Immutable: f.Immutable, EnumValues: slices.Clone(f.EnumValues), Facetable: f.Facetable,
		Searchable: f.Searchable, Includable: f.Includable, Expandable: f.Expandable, ExpandLimit: f.ExpandLimit,
		Group: f.Group, Order: f.Order,
	}
	if f.GeoConfig != nil {
		resp.GeoConfig = &GeoFieldConfigResponse{
			StorageType: string(f.GeoConfig.StorageType),
			SRID:        f.GeoConfig.SRID,
		}
	}
	rel := f.Relation
	if rel != nil {
		kind := string(rel.Kind)
		if kind == "" {
			kind = "many_to_many"
		}
		resp.Relation = &RelationResponse{Kind: kind}
		if f.Related != nil {
			resp.Relation.Target = f.Related.Name
		}
	}
	if f.Elements != nil {
		resp.Elements = filterFieldsToResponse(f.Elements.Fields)
	}
	resp.Elem = f.Elem
	if f.Element != nil {
		resp.Element = filterFieldToResponse(f.Element)
	}
	return resp
}

func patchSchemaToResponse(s *patch.PatchSchema) *PatchSchemaResponse {
	paths := map[string]*PatchPathResponse{}
	for key, p := range s.Paths() {
		bounds := p.Bounds.Clone()
		resp := &PatchPathResponse{
			AllowedOps: slices.Clone(p.AllowedOps), DataType: p.DataType, Wire: p.Wire,
			Nullable: p.Nullable(), EnumValues: slices.Clone(p.EnumValues), Relation: p.Relation != nil,
			MinLength: bounds.MinLen, MaxLength: bounds.MaxLen, Minimum: bounds.Min, Maximum: bounds.Max,
			MinItems: bounds.MinItems, MaxItems: bounds.MaxItems,
		}
		if p.GoType != nil {
			info := core.TypeOf(p.GoType)
			resp.Elem = info.Elem
			if info.NumberKind != reflect.Invalid {
				resp.NumberKind = info.NumberKind.String()
			}
		}
		for _, k := range p.RelationKey {
			info := core.TypeOf(k.Type)
			column := &RelationKeyResponse{DataType: info.Type, Wire: k.Wire}
			if info.NumberKind != reflect.Invalid {
				column.NumberKind = info.NumberKind.String()
			}
			resp.Key = append(resp.Key, column)
		}
		paths[key] = resp
	}
	schemaToResponse := &PatchSchemaResponse{Paths: paths, MaxOperations: s.MaxOperations, MaxRelationValues: s.MaxRelationValues}
	return schemaToResponse
}

func sortSchemaToResponse(s *filter.SortSchema) *SortSchemaResponse {
	fields := make(map[string]*SortFieldResponse, len(s.Fields))
	for key, f := range s.Fields {
		fields[key] = &SortFieldResponse{Indexed: f.Indexed}
	}
	schemaToResponse := &SortSchemaResponse{
		Fields: fields, DefaultField: s.DefaultField, DefaultDir: s.DefaultDir, MaxFields: s.MaxFields,
	}
	return schemaToResponse
}

func searchSchemaToResponse(s *filter.SearchSchema) *SearchSchemaResponse {
	fields := make([]string, len(s.Fields))
	for i, f := range s.Fields {
		fields[i] = f.Name
	}
	param := s.Param
	if param == "" {
		param = filter.ParamSearch // hand-built schema without a Param; the generated default
	}
	resp := &SearchSchemaResponse{Enabled: true, Fields: fields, Param: param, Member: filter.ParamSearch, Mode: s.Mode(), Language: s.Language}
	return resp
}
