package quarry

import (
	"bytes"
	"context"
	"encoding/json"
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
	// create is the create body's schema: the replace body's is patch's.
	create *patch.PatchSchema
	doc    *documentCache
	view   func(context.Context) (registryEntry, error)
	// writes is what a registered resource's document states of its
	// writes; nil for a schema registered without a resource (Register).
	writes *documentWrites
	// mask maps the names a registered resource's field mask may name to
	// their fields (Resource.maskable); nil for a schema registered without
	// one (Register).
	mask map[string]maskField
	// list is a registered resource's list bounds, which are positive, and
	// its totals; zero for a schema registered without one (Register). A
	// value, so a view's entry, built per request, allocates nothing.
	list listBounds
	// tenancy is a registered resource's Tenancy; empty for a schema
	// registered without one (Register).
	tenancy Tenancy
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
	e := declarationEntry(&r.declaration, r.doc)
	return e
}

// declarationEntry is the entry of d's schemas under its table, its
// document cached in doc.
func declarationEntry(d *declaration, doc *documentCache) registryEntry {
	e := newEntry(d.table, d.filterSchema, d.patchSchema, d.sortSchema, d.searchSchema, doc)
	e.create = d.createSchema
	e.writes = d.writes.document
	e.mask = d.maskable
	e.list = listBounds{pageSize: d.pageSize, maxPageSize: d.maxPageSize, maxExpand: d.maxExpand, deletedRows: d.deleted != "", totals: d.totals}
	e.tenancy = d.tenancy()
	return e
}

// listBounds is what a registered resource's schema document states of
// its lists (ListSchemaResponse).
type listBounds struct {
	pageSize, maxPageSize, maxExpand int
	deletedRows                      bool
	totals                           listTotals
}

func (b listBounds) response() *ListSchemaResponse {
	list := &ListSchemaResponse{
		DefaultPageSize: b.pageSize, MaxPageSize: b.maxPageSize, MaxExpandRows: b.maxExpand,
		DeletedRows: b.deletedRows, Totals: b.totals.offered(), TotalsUpTo: b.totals.upTo,
	}
	return list
}

// documentWrites is what a resource's schema document states of its
// writes, fixed when the resource is defined.
type documentWrites struct {
	operations []Operation
	keySource  KeySource
	// defaults are the constant defaults (Default) as JSON, by member.
	defaults map[string]json.RawMessage
	// defaultedColumns are the columns a declared default fills, which a
	// replace that leaves their members out resets them to.
	defaultedColumns map[string]bool
	// maxRows is the most rows one multi-row write names (Limits.MaxRows),
	// and maxPairs the most junction rows its membership changes name
	// (Limits.MaxPairs).
	maxRows, maxPairs int
	// uniques are the declared unique constraints (Unique), and tenant the
	// tenant column, which the document's list of them leaves out.
	uniques []uniqueConstraint
	tenant  string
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

// Register generates T's filter, patch, create, sort and search schemas
// with the registry's generator and registers them under T's table name,
// for a type no Resource serves: schema-only discovery. It never mirrors a Resource:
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
	createSchema, err := patch.GenerateCreateSchema[T](r.generator)
	if err != nil {
		err = fmt.Errorf("quarry: registering %s: create schema: %w", gowalker.TypeText(t), err)
		return err
	}
	e := newEntry(filterSchema.Name, filterSchema, patchSchema, sortSchema, searchSchema, newDocumentCache())
	e.create = createSchema
	err = r.add(e)
	return err
}

// RegisterResource registers res's schemas under its table: its filter
// schema (the relations its model declares included), patch, sort and
// search schemas, the resource's own, not copies. A table already
// registered, by another resource over it or by
// Register, is ErrRegistered, and the registry is unchanged: register the
// one resource whose grammar discovery describes. A view (WithPaths, In),
// a value for one request, is not registered.
func RegisterResource[T any](r *SchemaRegistry, res *Resource[T]) error {
	err := registrable(res)
	if err != nil {
		return err
	}
	err = r.add(resourceEntry(res.core))
	return err
}

// RegisterResources registers every resource of rs, the resources a Model
// bound, as RegisterResource registers one, in the model's member order.
// It registers all or none: a table already registered, or two members
// over one table, is ErrRegistered, and the registry is unchanged.
func RegisterResources(r *SchemaRegistry, rs *Resources) error {
	if rs == nil {
		err := errors.New("quarry: registering nil resources")
		return err
	}
	entries := make([]registryEntry, len(rs.members))
	for i, member := range rs.members {
		entries[i] = resourceEntry(member)
	}
	err := r.add(entries...)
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
// parse error is answered as its problem (exchange.SchemaRoutes), so an
// unknown tenant can be E2078, and any other 500/E2121. A resource it returns that
// is neither res nor a view of it fails the request too.
func RegisterResourceViews[T any](r *SchemaRegistry, res *Resource[T], view func(context.Context) (*Resource[T], error)) error {
	err := registrable(res)
	if err != nil {
		return err
	}
	if view == nil {
		err = fmt.Errorf("quarry: %s: registering views without the function that picks a request's view", res.core.table)
		return err
	}
	entry := resourceEntry(res.core)
	entry.view = func(ctx context.Context) (registryEntry, error) {
		v, viewErr := view(ctx)
		if viewErr != nil {
			return registryEntry{}, viewErr
		}
		if !v.IsViewOf(res) {
			viewErr = fmt.Errorf("the view function returned a resource that is neither %s nor a view of it", res.core.table)
			return registryEntry{}, viewErr
		}
		viewEntry := resourceEntry(v.core)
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
	if res.core.view {
		err := fmt.Errorf("quarry: %s: a view (WithPaths, In) is a value for one request and is not registered", res.core.table)
		return err
	}
	return nil
}

// add registers entries, all or none: a name already registered, or one
// entries holds twice, is ErrRegistered and adds nothing.
func (r *SchemaRegistry) add(entries ...registryEntry) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make(map[string]bool, len(entries))
	for _, e := range entries {
		_, taken := r.entries[e.name]
		if taken || names[e.name] {
			err := fmt.Errorf("quarry: %s: %w", e.name, ErrRegistered)
			return err
		}
		names[e.name] = true
	}
	for _, e := range entries {
		r.entries[e.name] = e
	}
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

// MustRegisterResources is like RegisterResources but panics with its
// error.
func MustRegisterResources(r *SchemaRegistry, rs *Resources) {
	err := RegisterResources(r, rs)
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
// schema-introspection endpoint serves (GET schemas/{resource},
// exchange.SchemaRoutes). Clients validate requests against it and generators read
// filter parameters from it, so it is a versioned format, pinned by a golden
// snapshot (testdata/schema_document.json). quarry builds it with SchemaFor;
// the consumer's HTTP layer serializes it.

// SchemaVersion is the schema document's format version. It changes when a
// member is removed or renamed or its meaning changes; adding a member does
// not change it. A client refuses a version it does not know.
const SchemaVersion = 2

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
	Key []string `json:"key,omitempty"`
	// Operations are the verbs the server serves a client for the
	// resource (Operations), so a client or admin interface offers only
	// those. Absent for a schema registered without a resource (Register),
	// and for a resource that serves none (Operations()).
	Operations []Operation `json:"operations,omitempty"`
	// KeySource is where a created row's key comes from: "client" (the
	// create body names it), "generated" (the KeyGenerator makes it),
	// "client_or_generated" (the create body names it, or the KeyGenerator
	// makes it for a body that names none) or "database". Absent for a
	// schema registered without a resource (Register).
	KeySource KeySource `json:"key_source,omitempty"`
	// Tenancy is whose rows the resource holds: "tenant" (each row is one
	// tenant's, and a request reaches its scope's tenant's rows alone),
	// "global" (no tenant's: a request reaches every row) or "none" (it
	// declares neither, and a scope naming a tenant is refused, E2122).
	// Absent for a schema registered without a resource (Register).
	Tenancy Tenancy               `json:"tenancy,omitempty"`
	Filter  *FilterSchemaResponse `json:"filter,omitempty"`
	Patch   *PatchSchemaResponse  `json:"patch,omitempty"`
	// Create is a create body's members, those it writes and those it
	// refuses; absent when it neither writes nor refuses one.
	Create *BodySchemaResponse `json:"create,omitempty"`
	// Replace is a replace body's members: the patch paths' fields, and
	// the members it holds. Absent when it neither writes nor holds one.
	Replace *ReplaceSchemaResponse `json:"replace,omitempty"`
	Sort    *SortSchemaResponse    `json:"sort,omitempty"`
	Search  *SearchSchemaResponse  `json:"search,omitempty"`
	// Mask is what a list's field mask may name. Absent for a schema
	// registered without a resource (Register), whose mask it does not
	// know.
	Mask *MaskSchemaResponse `json:"mask,omitempty"`
	// List is a list's page bounds, whether it may ask for deleted rows and
	// the totals it may ask for. Absent for a schema registered without a
	// resource (Register), whose lists it does not bound.
	List *ListSchemaResponse `json:"list,omitempty"`
	// Write is the bounds of a multi-row write. Absent for a schema
	// registered without a resource (Register), whose writes it does not
	// bound.
	Write *WriteSchemaResponse `json:"write,omitempty"`
	// Unique are the unique constraints the resource declares (Unique),
	// in their declaration order: the conflict targets a create may name
	// (OnConflict, on_conflict) beside the key ("$key"). Absent when it
	// declares none.
	Unique []UniqueSchemaResponse `json:"unique,omitempty"`
}

// UniqueSchemaResponse is the JSON representation of a unique constraint
// (Unique, LiveUnique): its name, and the members a row holds its values
// in, in its column order. The tenant column, which the scope fills, is
// none.
type UniqueSchemaResponse struct {
	Name   string   `json:"name"`
	Fields []string `json:"fields"`
	// Live marks a constraint among the live rows alone (LiveUnique): a
	// soft-deleted row's values are free for another row to take.
	Live bool `json:"live,omitempty"`
}

// WriteSchemaResponse is the JSON representation of a resource's
// multi-row write bounds (WriteLimits).
type WriteSchemaResponse struct {
	// MaxRows is the most rows one write names: a create batch's rows
	// (E2096, naming the row past it), and the keys a batch patch or
	// delete names (E2098).
	MaxRows int `json:"max_rows"`
	// MaxPairs is the most junction rows one write's membership changes
	// name: a create batch's relation members, counted over its rows, and
	// a patch's relation operations' keys times the rows it targets
	// (E2098).
	MaxPairs int `json:"max_pairs"`
}

// ListSchemaResponse is the JSON representation of a resource's list
// bounds: what a client needs to tell the page a request gets and the rows
// each of its expansions carries per item, whether a list may ask for
// deleted rows, and the totals it may ask for.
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
	// DeletedRows reports a resource that keeps soft-deleted rows
	// (DeletedColumn), which a list's include_deleted takes; a list of one
	// that keeps none is E2067 on include_deleted. Always sent, so a client
	// tells a resource without deleted rows from a document that predates
	// the member.
	DeletedRows bool `json:"deleted_rows"`
	// Totals are the include_total values a list request may give: exact
	// and estimated, or estimated alone (EstimatedTotalsOnly), where exact
	// is E2067 on include_total.
	Totals []filter.Total `json:"totals"`
	// TotalsUpTo is the most rows a total's count reads (TotalsUpTo): a
	// counted total_count of TotalsUpTo means that many or more. An
	// estimate is the planner's and unbounded. Absent when counts read
	// every row.
	TotalsUpTo int64 `json:"totals_up_to,omitempty"`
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
	Operators []filter.FilterOperator `json:"operators"`
	Indexed   bool                    `json:"indexed,omitempty"`
	// Writable are the verbs that take the field from a client: create,
	// replace and update for a `quarry:"patch"` field or a writable
	// relation, update alone for one whose operations allow no replace,
	// which no body writes whole, create alone for a `quarry:"create"`
	// field and for a key a create body names (ClientKeys,
	// ClientOrGeneratedKeys). Absent for a field no client writes, and on
	// an element's fields, which are written with their field.
	Writable   []Operation `json:"writable,omitempty"`
	EnumValues []string    `json:"enum_values,omitempty"`
	// RangeFacet reports that a Facetable field's bucket keys are declared
	// range labels.
	RangeFacet bool `json:"range_facet,omitempty"`
	// NumberKind is a numeric field's Go kind, or its array element's.
	NumberKind string `json:"number_kind,omitempty"`
	// Facetable reports a field a list may count its rows by (`facets`):
	// declared facetable on a resource whose operations include facets, or
	// list none (SchemaResponse.Operations), so a client offers only facets
	// the list route takes.
	Facetable  bool `json:"facetable,omitempty"`
	Searchable bool `json:"searchable,omitempty"`
	Includable bool `json:"includable,omitempty"`
	// Expandable reports a relation whose related rows a list may carry
	// beside their keys (`expand`), each the row of the relation's target
	// resource (Relation.Target), whose schema lists the names the
	// relation's field mask (`fields[name]`) may hold.
	Expandable bool `json:"expandable,omitempty"`
	// ExpandLimit is the most related rows an expansion of an Expandable
	// relation carries per item (ExpandLimit); fewer where the page's share
	// of ListSchemaResponse.MaxExpandRows is smaller.
	ExpandLimit int                     `json:"expand_limit,omitempty"`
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

// PatchPathResponse is the JSON representation of a patchable path: the
// operations it takes and what its value must be.
type PatchPathResponse struct {
	AllowedOps []patch.PatchOp `json:"allowed_ops"`
	ValueSchemaResponse
}

// BodySchemaResponse is the JSON representation of a create or a replace
// body: the members it writes, and those it does not take. A member it names that is neither, and no member a replace
// holds (ReplaceSchemaResponse.Held), is no field of the resource (E2076).
type BodySchemaResponse struct {
	// Fields are the members the body writes, by JSON name.
	Fields map[string]*BodyFieldResponse `json:"fields"`
	// Refused are the members the body may not name, sorted: E2091, judged
	// before any member's value. A create refuses each a response carries
	// that it does not write (a `quarry:"server"`, read-only or computed
	// field, the tenant, a lifecycle column, a key it does not take); a
	// replace, each the resource stores no column of, a field the service
	// fills. Both refuse a field whose operations allow no replace that the
	// replace does not hold.
	Refused []string `json:"refused,omitempty"`
	// MaxRelationValues is the most keys one relation member names,
	// repeats counted once (E2119); 0 is unlimited.
	MaxRelationValues int `json:"max_relation_values"`
}

// ReplaceSchemaResponse is the JSON representation of a replace body:
// a body's members, and those it holds rather than writes.
type ReplaceSchemaResponse struct {
	BodySchemaResponse
	// Held are the members a response carries from a column that a replace
	// does not write, sorted: the key, the tenant, a lifecycle column, a
	// `quarry:"create"`, `"server"` or read-only field, a field whose
	// operations allow no replace. A body may leave
	// each out or carry its stored value, which the replace compares
	// under the row's lock (E2092 otherwise).
	Held []string `json:"held,omitempty"`
}

// BodyFieldResponse is a member of a create or a replace body: what its
// value must be, whether the body must name it, and the value it takes
// when absent.
type BodyFieldResponse struct {
	ValueSchemaResponse
	// Required reports a member the body must name (E2090): a field tagged
	// `quarry:"required"`; in a create body a key it names under
	// ClientKeys, not under ClientOrGeneratedKeys, whose body may leave the
	// key to the server;
	// in a replace body a member a response carries that declares no
	// default and whose field holds no NULL or allows no remove, which the
	// replace could not reset to NULL.
	Required bool `json:"required,omitempty"`
	// Default is the value an absent member takes when the resource
	// declares a constant one (Default); absent otherwise, as for a value
	// computed per row (GeneratedDefault).
	Default json.RawMessage `json:"default,omitempty"`
}

// ValueSchemaResponse is what a value of a patch path or a body member
// must be: what a client needs to judge it as the server will.
type ValueSchemaResponse struct {
	DataType core.FieldType `json:"data_type"`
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
// computed once per resource, not per call.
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

// MarshalJSON is the document's JSON, a copy the caller owns.
func (s EncodedSchema) MarshalJSON() ([]byte, error) {
	text := bytes.Clone(s.json)
	return text, nil
}

// EncodedSchemaForContext is SchemaForContext's document encoded, for a
// handler that writes it without building or encoding it per request
// (exchange.SchemaRoutes): the JSON json.Marshal gives for the document
// SchemaForContext returns. A resource's document, and a view's, is built
// and encoded on its first request only; a view function that builds a
// view per request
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
	if e.list != (listBounds{}) {
		resp.List = e.list.response()
	}
	if e.writes != nil {
		resp.Operations = slices.Clone(e.writes.operations)
		resp.KeySource = e.writes.keySource
	}
	resp.Tenancy = e.tenancy
	if e.filter != nil {
		writes := newBodyWrites(e.patch, e.create)
		facets := servesFacets(resp.Operations)
		resp.Filter = filterSchemaToResponse(e.filter, writes, facets)
		resp.Key = slices.Clone(e.filter.PrimaryKey)
	}
	if e.patch != nil {
		resp.Patch = patchSchemaToResponse(e.patch)
	}
	resp.Create = e.createBody()
	resp.Replace = e.replaceBody()
	if e.writes != nil {
		resp.Write = &WriteSchemaResponse{MaxRows: e.writes.maxRows, MaxPairs: e.writes.maxPairs}
		resp.Unique = e.uniqueResponses()
	}
	if e.sort != nil {
		resp.Sort = sortSchemaToResponse(e.sort)
	}
	if e.search != nil {
		resp.Search = searchSchemaToResponse(e.search)
	}
	return resp
}

// uniqueResponses are the entry's unique constraints as the schema
// document lists them, each column by the member that holds it; nil for
// none.
func (e registryEntry) uniqueResponses() []UniqueSchemaResponse {
	if len(e.writes.uniques) == 0 {
		return nil
	}
	members := make(map[string]string, len(e.mask))
	for _, f := range e.mask {
		if f.member != "" && f.column != "" {
			members[f.column] = f.member
		}
	}
	uniques := make([]UniqueSchemaResponse, len(e.writes.uniques))
	for i, u := range e.writes.uniques {
		fields := []string{}
		for _, column := range u.columns {
			member, held := members[column]
			if column == e.writes.tenant || !held {
				continue
			}
			fields = append(fields, member)
		}
		uniques[i] = UniqueSchemaResponse{Name: u.name, Fields: fields, Live: u.live}
	}
	return uniques
}

// servesFacets reports whether a document listing operations serves a
// list's facets, as a client reads it: a document that lists none is
// served by the application's own code, which quarry's routes leave every
// verb to.
func servesFacets(operations []Operation) bool {
	served := len(operations) == 0 || slices.Contains(operations, OperationFacets)
	return served
}

// filterSchemaToResponse lists the fields a request filter may name
// (RequestFields): its filter fields and the key, so a client validating
// against the document accepts what the parser accepts, each with the
// verbs that take it from a client (writes). A field is facetable only
// where the resource serves facets (facets), as the list route refuses
// them elsewhere.
func filterSchemaToResponse(s *filter.ResourceSchema, writes bodyWrites, facets bool) *FilterSchemaResponse {
	fields := make(map[string]*FilterFieldResponse, len(s.Fields)+1)
	for name, f := range s.RequestFields() {
		field := filterFieldToResponse(f, facets)
		field.Writable = writes.of(f)
		fields[name] = field
	}
	schemaToResponse := &FilterSchemaResponse{Fields: fields}
	return schemaToResponse
}

func filterFieldsToResponse(in map[string]*filter.FieldSchema, facets bool) map[string]*FilterFieldResponse {
	fields := make(map[string]*FilterFieldResponse, len(in))
	for key, f := range in {
		fields[key] = filterFieldToResponse(f, facets)
	}
	return fields
}

// filterFieldToResponse is f as the document lists it; facets reports
// whether its resource serves facets, without which f is not facetable.
func filterFieldToResponse(f *filter.FieldSchema, facets bool) *FilterFieldResponse {
	facetable := f.Facetable && facets
	resp := &FilterFieldResponse{
		Name: f.ExternalName, Label: f.Label, Description: f.Description,
		DataType: f.DataType, Wire: f.Wire, Operators: f.EffectiveOperators(), Indexed: f.Indexed,
		EnumValues: slices.Clone(f.EnumValues), Facetable: facetable,
		Searchable: f.Searchable, Includable: f.Includable, Expandable: f.Expandable, ExpandLimit: f.ExpandLimit,
	}
	if facetable && f.FacetSchema != nil && f.FacetSchema.Type == filter.FacetTypeRange {
		resp.RangeFacet = true
	}
	if f.NumberKind != reflect.Invalid {
		resp.NumberKind = f.NumberKind.String()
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
		resp.Elements = filterFieldsToResponse(f.Elements.Fields, facets)
	}
	resp.Elem = f.Elem
	if f.Element != nil {
		resp.Element = filterFieldToResponse(f.Element, facets)
	}
	return resp
}

func patchSchemaToResponse(s *patch.PatchSchema) *PatchSchemaResponse {
	paths := map[string]*PatchPathResponse{}
	for key, p := range s.Paths() {
		resp := &PatchPathResponse{AllowedOps: slices.Clone(p.AllowedOps), ValueSchemaResponse: valueSchemaToResponse(p)}
		paths[key] = resp
	}
	schemaToResponse := &PatchSchemaResponse{Paths: paths, MaxOperations: s.MaxOperations, MaxRelationValues: s.MaxRelationValues}
	return schemaToResponse
}

// valueSchemaToResponse is what a value of path p must be.
func valueSchemaToResponse(p *patch.PathSchema) ValueSchemaResponse {
	bounds := p.Bounds.Clone()
	resp := ValueSchemaResponse{
		DataType: p.DataType, Wire: p.Wire,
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
	return resp
}

// createBody is the document's create section: the create schema's
// fields a create writes, and the members it refuses: those a response
// carries that it does not write, and the schema's own it does not
// (checkCreateMembers). Nil when it neither writes nor refuses a member: a
// resource whose server fills every column still refuses those a
// response carries.
func (e registryEntry) createBody() *BodySchemaResponse {
	if e.create == nil {
		return nil
	}
	body := &BodySchemaResponse{Fields: map[string]*BodyFieldResponse{}, MaxRelationValues: e.create.MaxRelationValues}
	tagged := func(_ string, p *patch.PathSchema) bool { return p.Required }
	written := bodySchemaToResponse(e.create, e.constantDefaults(), tagged)
	if written != nil {
		body = written
	}
	refused := unwrittenMembers(e.create)
	for member := range memberColumns(e.mask) {
		if !writesMember(e.create, member) {
			refused[member] = true
		}
	}
	if len(body.Fields) == 0 && len(refused) == 0 {
		return nil
	}
	body.Refused = slices.Sorted(maps.Keys(refused))
	return body
}

// replaceBody is the document's replace section: the patch schema's
// fields a replace writes, each required as replaceResets requires it;
// the members a response carries that it does not write, held from a
// column and refused from none; and the schema's own no response carries
// that it does not write, refused (clientReplace). Nil when it neither
// writes nor holds a member: a resource that writes no member still holds
// those a response carries, which a replace compares.
func (e registryEntry) replaceBody() *ReplaceSchemaResponse {
	if e.patch == nil {
		return nil
	}
	carried := memberColumns(e.mask)
	var defaulted map[string]bool
	if e.writes != nil {
		defaulted = e.writes.defaultedColumns
	}
	required := func(member string, p *patch.PathSchema) bool {
		_, responds := carried[member]
		requires := replaceRequires(p, responds, defaulted[p.SQLColumn])
		return requires
	}
	replace := &ReplaceSchemaResponse{
		BodySchemaResponse: BodySchemaResponse{Fields: map[string]*BodyFieldResponse{}, MaxRelationValues: e.patch.MaxRelationValues},
	}
	body := bodySchemaToResponse(e.patch, e.constantDefaults(), required)
	if body != nil {
		replace.BodySchemaResponse = *body
	}
	refused := unwrittenMembers(e.patch)
	for member, column := range carried {
		if writesMember(e.patch, member) {
			continue
		}
		delete(refused, member)
		if column == "" {
			refused[member] = true
			continue
		}
		replace.Held = append(replace.Held, member)
	}
	if len(replace.Fields) == 0 && len(replace.Held) == 0 {
		return nil
	}
	slices.Sort(replace.Held)
	replace.Refused = slices.Sorted(maps.Keys(refused))
	return replace
}

// constantDefaults are the constant defaults of a registered resource, by
// member; nil for a schema registered without one.
func (e registryEntry) constantDefaults() map[string]json.RawMessage {
	if e.writes == nil {
		return nil
	}
	return e.writes.defaults
}

// writesMember reports whether a body s validates writes member: a path of
// the member alone that a body writes (writesWhole).
func writesMember(s *patch.PatchSchema, member string) bool {
	if s == nil {
		return false
	}
	p, inSchema := s.Path(core.FormatPointer(member))
	writes := inSchema && writesWhole(p)
	return writes
}

// unwrittenMembers are the members of s's paths of one member that no
// body writes (writesWhole), as a set.
func unwrittenMembers(s *patch.PatchSchema) map[string]bool {
	unwritten := map[string]bool{}
	for key, p := range s.Paths() {
		member, ok := pathMember(key)
		if ok && !writesWhole(p) {
			unwritten[member] = true
		}
	}
	return unwritten
}

// bodySchemaToResponse is the body whose members are s's fields a body
// writes: its paths of one member, each with its constant default from
// defaults and required as required reports. Nil when s has none.
func bodySchemaToResponse(s *patch.PatchSchema, defaults map[string]json.RawMessage, required func(member string, p *patch.PathSchema) bool) *BodySchemaResponse {
	if s == nil {
		return nil
	}
	fields := map[string]*BodyFieldResponse{}
	for key, p := range s.Paths() {
		member, ok := pathMember(key)
		if !ok || !writesWhole(p) {
			continue
		}
		field := &BodyFieldResponse{ValueSchemaResponse: valueSchemaToResponse(p), Required: required(member, p)}
		def, declared := defaults[member]
		if declared {
			field.Default = slices.Clone(def)
		}
		fields[member] = field
	}
	if len(fields) == 0 {
		return nil
	}
	body := &BodySchemaResponse{Fields: fields, MaxRelationValues: s.MaxRelationValues}
	return body
}

// pathMember is the member a patch path of one token names: a body's
// member, as opposed to a path below one.
func pathMember(path string) (string, bool) {
	tokens, err := core.ParsePointer(path)
	if err != nil || len(tokens) != 1 {
		return "", false
	}
	member := tokens[0]
	return member, true
}

// bodyWrites are the verbs whose bodies take each column and relation
// member from a client: create, replace and update the patch schema's,
// create alone the create schema's others.
type bodyWrites struct {
	columns, relations map[string][]Operation
}

// newBodyWrites reads which verbs take what from patchSchema and
// createSchema, either of which may be nil.
func newBodyWrites(patchSchema, createSchema *patch.PatchSchema) bodyWrites {
	w := bodyWrites{columns: map[string][]Operation{}, relations: map[string][]Operation{}}
	w.add(createSchema, []Operation{OperationCreate})
	w.add(patchSchema, []Operation{OperationCreate, OperationReplace, OperationUpdate})
	return w
}

// add records ops for each member path of s, replacing what a schema added
// before: those of ops a body is, OperationCreate and OperationReplace, only
// for a path a body writes (writesWhole).
func (w bodyWrites) add(s *patch.PatchSchema, ops []Operation) {
	if s == nil {
		return
	}
	for key, p := range s.Paths() {
		member, ok := pathMember(key)
		if !ok {
			continue
		}
		pathOps := ops
		if !writesWhole(p) {
			pathOps = slices.DeleteFunc(slices.Clone(ops), isBodyOperation)
		}
		if p.Relation != nil {
			w.relations[member] = pathOps
			continue
		}
		if p.SQLColumn != "" {
			w.columns[p.SQLColumn] = pathOps
		}
	}
}

// isBodyOperation reports whether op writes a row from a body that holds
// each member whole: a create or a replace.
func isBodyOperation(op Operation) bool {
	body := op == OperationCreate || op == OperationReplace
	return body
}

// of is the verbs that take filter field f from a client: a relation's by
// its membership path, any other field's by its column.
func (w bodyWrites) of(f *filter.FieldSchema) []Operation {
	ops := w.columns[f.Column]
	if f.Relation != nil {
		ops = w.relations[f.ExternalName]
	}
	writable := slices.Clone(ops)
	return writable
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
