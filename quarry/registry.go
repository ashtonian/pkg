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

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// SchemaRegistry is the schema document's source: the schemas of each
// registered resource, served by SchemaFor, SchemaForContext and the
// accessors. A name is registered once. It is safe for concurrent use.
type SchemaRegistry struct {
	mu      sync.RWMutex
	entries map[string]registryEntry
}

// registryEntry is the schemas of the resource registered as name; sort is nil without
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
	// writes is what the document states of the resource's writes.
	writes *documentWrites
	// mask maps the names the resource's field mask may name to their
	// fields (Resource.maskable).
	mask map[string]maskField
	// list is the resource's list bounds and its totals. A value, so a
	// view's entry, built per request, allocates nothing.
	list    listBounds
	tenancy Tenancy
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
	e := registryEntry{
		name: d.table, filter: d.filterSchema, patch: d.patchSchema, create: d.createSchema, search: d.searchSchema, doc: doc,
		writes: d.writes.document, mask: d.maskable, tenancy: d.tenancy(),
		list: listBounds{pageSize: d.pageSize, maxPageSize: d.maxPageSize, maxExpand: d.maxExpand, deletedRows: d.deleted != "", totals: d.totals},
	}
	if d.sortSchema != nil && len(d.sortSchema.Fields) > 0 {
		e.sort = d.sortSchema
	}
	return e
}

// listBounds is what a registered resource's schema document states of
// its lists (client.ListSchema).
type listBounds struct {
	pageSize, maxPageSize, maxExpand int
	deletedRows                      bool
	totals                           listTotals
}

func (b listBounds) response() *client.ListSchema {
	offered := b.totals.offered()
	totals := make([]client.Total, len(offered))
	for i, total := range offered {
		totals[i] = client.Total(total)
	}
	list := &client.ListSchema{
		DefaultPageSize: b.pageSize, MaxPageSize: b.maxPageSize, MaxExpandRows: b.maxExpand,
		DeletedRows: new(b.deletedRows), Totals: totals, TotalsUpTo: b.totals.upTo,
	}
	return list
}

// documentWrites is what a resource's schema document states of its
// writes, fixed when the resource is defined.
type documentWrites struct {
	operations []Operation
	keySource  KeySource
	// defaults are the constant defaults (Default), by member.
	defaults map[string]memberDefault
	// defaultedColumns are the columns a declared default fills, each with
	// the writes it fills them on (DefaultOn): a replace that leaves their
	// members out resets them to it.
	defaultedColumns map[string]core.WriteOperations
	// members are the rules a typed document path's whole writes hold its
	// members to, by the path and the write (declaration.documentRules).
	members map[documentKey]*patch.DocumentValue
	// maxRows is the most rows one multi-row write names (Limits.MaxRows),
	// and maxPairs the most junction rows its membership changes name
	// (Limits.MaxPairs).
	maxRows, maxPairs int
	// uniques are the declared unique constraints (Unique), and tenant the
	// tenant column, which the document's list of them leaves out.
	uniques []uniqueConstraint
	tenant  string
}

// documentKey is a path of a section's schema and the write the section
// publishes the rules of.
type documentKey struct {
	path string
	op   core.WriteOperations
}

// memberDefault is a member's constant default as JSON, and the writes it
// applies on.
type memberDefault struct {
	document json.RawMessage
	on       core.WriteOperations
}

// NewSchemaRegistry creates an empty registry.
func NewSchemaRegistry() *SchemaRegistry {
	registry := &SchemaRegistry{entries: make(map[string]registryEntry)}
	return registry
}

// RegisterResource registers res's schemas under its table: its filter
// schema (the relations its model declares included), patch, sort and
// search schemas, the resource's own, not copies. A table another resource
// over it registered is ErrRegistered, and the registry is unchanged:
// register the one resource whose grammar discovery describes. A view
// (WithPaths, In), a value for one request, is not registered.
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
	return resourceSchema, ok
}

// PatchSchema returns a copy of the patch schema for the named resource.
func (r *SchemaRegistry) PatchSchema(resource string) (*patch.PatchSchema, bool) {
	e, ok := r.entry(resource)
	patchSchema := e.patch.Clone()
	return patchSchema, ok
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

// SchemaFor builds an independent metadata snapshot for the given resource:
// the registered resource's document, a resource registered with
// RegisterResourceViews included; nil for a name not registered. Changing
// the response does not change the registered schemas. Its revision is
// computed once per resource, not per call.
func (r *SchemaRegistry) SchemaFor(resource string) *client.Schema {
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
func (r *SchemaRegistry) SchemaForContext(ctx context.Context, resource string) (*client.Schema, error) {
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

// Revision is the document's revision (client.Schema.Revision).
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
func (e registryEntry) document() *client.Schema {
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
func (e registryEntry) response() *client.Schema {
	maskFields := slices.Sorted(maps.Keys(e.mask))
	bodies := newBodyWrites(e.patch, e.create)
	facets := servesFacets(e.writes.operations)
	resp := &client.Schema{
		Version:    client.SchemaVersion,
		Resource:   e.name,
		Key:        slices.Clone(e.filter.PrimaryKey),
		Operations: texts(e.writes.operations),
		KeySource:  string(e.writes.keySource),
		Tenancy:    string(e.tenancy),
		Filter:     filterSchemaToResponse(e.filter, bodies, facets),
		Patch:      patchSchemaToResponse(e.patch, e.writes.members),
		Create:     e.createBody(),
		Replace:    e.replaceBody(),
		Mask:       &client.MaskSchema{Fields: maskFields},
		List:       e.list.response(),
		Write:      &client.WriteSchema{MaxRows: e.writes.maxRows, MaxPairs: e.writes.maxPairs},
		Unique:     e.uniqueResponses(),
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
func (e registryEntry) uniqueResponses() []client.UniqueSchema {
	if len(e.writes.uniques) == 0 {
		return nil
	}
	members := make(map[string]string, len(e.mask))
	for _, f := range e.mask {
		if f.member != "" && f.column != "" {
			members[f.column] = f.member
		}
	}
	uniques := make([]client.UniqueSchema, len(e.writes.uniques))
	for i, u := range e.writes.uniques {
		fields := []string{}
		for _, column := range u.columns {
			member, held := members[column]
			if column == e.writes.tenant || !held {
				continue
			}
			fields = append(fields, member)
		}
		uniques[i] = client.UniqueSchema{Name: u.name, Fields: fields, Live: u.live}
	}
	return uniques
}

// texts are values as the document carries them, nil for none.
func texts[S ~string](values []S) []string {
	if values == nil {
		return nil
	}
	carried := make([]string, len(values))
	for i, v := range values {
		carried[i] = string(v)
	}
	return carried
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
func filterSchemaToResponse(s *filter.ResourceSchema, writes bodyWrites, facets bool) *client.FilterSchema {
	fields := make(map[string]client.FilterFieldSchema, len(s.Fields)+1)
	for name, f := range s.RequestFields() {
		field := filterFieldToResponse(f, facets)
		field.Writable = texts(writes.of(f))
		fields[name] = field
	}
	schemaToResponse := &client.FilterSchema{Fields: fields}
	return schemaToResponse
}

func filterFieldsToResponse(in map[string]*filter.FieldSchema, facets bool) map[string]client.FilterFieldSchema {
	fields := make(map[string]client.FilterFieldSchema, len(in))
	for key, f := range in {
		fields[key] = filterFieldToResponse(f, facets)
	}
	return fields
}

// filterFieldToResponse is f as the document lists it; facets reports
// whether its resource serves facets, without which f is not facetable.
func filterFieldToResponse(f *filter.FieldSchema, facets bool) client.FilterFieldSchema {
	facetable := f.Facetable && facets
	resp := client.FilterFieldSchema{
		Name: f.ExternalName, Label: f.Label, Description: f.Description,
		DataType: string(f.DataType), Wire: string(f.Wire), Operators: texts(f.EffectiveOperators()), Indexed: f.Indexed,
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
		resp.GeoConfig = &client.GeoConfigSchema{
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
		resp.Relation = &client.RelationSchema{Kind: kind}
		if f.Related != nil {
			resp.Relation.Target = f.Related.Name
		}
	}
	if f.Elements != nil {
		resp.Elements = filterFieldsToResponse(f.Elements.Fields, facets)
	}
	resp.Elem = string(f.Elem)
	if f.Element != nil {
		element := filterFieldToResponse(f.Element, facets)
		resp.Element = &element
	}
	return resp
}

// patchSchemaToResponse is the patch section of s: each path's operations
// and value, with the rules a patch holds the members of an object it
// writes whole to, from members. A column's path required on patch takes
// no remove, which would clear it; a relation's remove names memberships
// to end, which a patch may.
func patchSchemaToResponse(s *patch.PatchSchema, members map[documentKey]*patch.DocumentValue) *client.PatchSchema {
	paths := map[string]client.PatchPathSchema{}
	for key, p := range s.Paths() {
		required := p.Required.Has(core.WritePatch)
		ops := p.AllowedOps
		if required && p.Relation == nil {
			ops = slices.DeleteFunc(slices.Clone(ops), func(op patch.PatchOp) bool {
				remove := op == patch.PatchOpRemove
				return remove
			})
		}
		value := valueSchemaToResponse(p)
		documentToResponse(&value, members[documentKey{path: key, op: core.WritePatch}])
		paths[key] = client.PatchPathSchema{AllowedOps: texts(ops), Required: required, ValueSchema: value}
	}
	schemaToResponse := &client.PatchSchema{Paths: paths, MaxOperations: s.MaxOperations, MaxRelationValues: s.MaxRelationValues}
	return schemaToResponse
}

// valueSchemaToResponse is what a value of path p must be.
func valueSchemaToResponse(p *patch.PathSchema) client.ValueSchema {
	bounds := p.Bounds.Clone()
	resp := client.ValueSchema{
		DataType: string(p.DataType), Wire: string(p.Wire),
		Nullable: p.Nullable(), EnumValues: slices.Clone(p.EnumValues), Relation: p.Relation != nil,
		MinLength: bounds.MinLen, MaxLength: bounds.MaxLen, Minimum: bounds.Min, Maximum: bounds.Max,
		MinItems: bounds.MinItems, MaxItems: bounds.MaxItems,
	}
	if p.GoType != nil {
		info := core.TypeOf(p.GoType)
		resp.Elem = string(info.Elem)
		if info.NumberKind != reflect.Invalid {
			resp.NumberKind = info.NumberKind.String()
		}
	}
	for _, k := range p.RelationKey {
		info := core.TypeOf(k.Type)
		column := client.RelationKeySchema{DataType: string(info.Type), Wire: string(k.Wire)}
		if info.NumberKind != reflect.Invalid {
			column.NumberKind = info.NumberKind.String()
		}
		resp.Key = append(resp.Key, column)
	}
	return resp
}

// documentToResponse sets v's Members, or its Element or Values, to the
// rules doc publishes of the document v describes; nothing for a nil doc.
func documentToResponse(v *client.ValueSchema, doc *patch.DocumentValue) {
	if doc == nil {
		return
	}
	if doc.Members != nil {
		v.Members = make(map[string]client.BodyFieldSchema, len(doc.Members))
		for name, m := range doc.Members {
			v.Members[name] = memberToResponse(m)
		}
	}
	if doc.Elem == nil {
		return
	}
	elem := documentValueToResponse(*doc.Elem)
	t := doc.Type
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind == reflect.Map {
		v.Values = &elem
		return
	}
	v.Element = &elem
}

// memberToResponse is document member m as a body field: its value, its
// constraints, whether it is required and its default.
func memberToResponse(m patch.DocumentMember) client.BodyFieldSchema {
	bounds := m.Bounds.Clone()
	field := client.BodyFieldSchema{ValueSchema: documentValueToResponse(m.DocumentValue), Required: m.Required, Default: slices.Clone(m.Default)}
	field.Wire = string(m.Wire)
	field.EnumValues = slices.Clone(m.Enum)
	field.MinLength, field.MaxLength, field.Minimum, field.Maximum = bounds.MinLen, bounds.MaxLen, bounds.Min, bounds.Max
	field.MinItems, field.MaxItems = bounds.MinItems, bounds.MaxItems
	return field
}

// documentValueToResponse is document value d's schema: its type, and the
// rules of the members, elements or values below it.
func documentValueToResponse(d patch.DocumentValue) client.ValueSchema {
	v := client.ValueSchema{DataType: string(d.Info.Type), Nullable: d.Nullable, Elem: string(d.Info.Elem)}
	if d.Info.NumberKind != reflect.Invalid {
		v.NumberKind = d.Info.NumberKind.String()
	}
	documentToResponse(&v, &d)
	return v
}

// createBody is the document's create section: the create schema's
// fields a create writes, and the members it refuses: those a response
// carries that it does not write, and the schema's own it does not
// (checkCreateMembers). Nil when it neither writes nor refuses a member: a
// resource whose server fills every column still refuses those a
// response carries.
func (e registryEntry) createBody() *client.BodySchema {
	body := &client.BodySchema{Fields: map[string]client.BodyFieldSchema{}, MaxRelationValues: e.create.MaxRelationValues}
	tagged := func(_ string, p *patch.PathSchema) bool {
		required := p.Required.Has(core.WriteCreate)
		return required
	}
	written := bodySchemaToResponse(e.create, e.writes, core.WriteCreate, tagged)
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
func (e registryEntry) replaceBody() *client.ReplaceSchema {
	carried := memberColumns(e.mask)
	required := func(member string, p *patch.PathSchema) bool {
		_, responds := carried[member]
		defaulted := e.writes.defaultedColumns[p.SQLColumn].Has(core.WriteReplace)
		requires := replaceRequires(p, responds, defaulted)
		return requires
	}
	replace := &client.ReplaceSchema{
		BodySchema: client.BodySchema{Fields: map[string]client.BodyFieldSchema{}, MaxRelationValues: e.patch.MaxRelationValues},
	}
	body := bodySchemaToResponse(e.patch, e.writes, core.WriteReplace, required)
	if body != nil {
		replace.BodySchema = *body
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

// writesMember reports whether a body s validates writes member: a path of
// the member alone that a body writes (writesWhole).
func writesMember(s *patch.PatchSchema, member string) bool {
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

// bodySchemaToResponse is the body of op whose members are s's fields a
// body writes: its paths of one member, each with its constant default
// from writes where it applies on op, required as required reports, and
// the rules op holds a typed document's members to. Nil when s has none.
func bodySchemaToResponse(s *patch.PatchSchema, writes *documentWrites, op core.WriteOperations, required func(member string, p *patch.PathSchema) bool) *client.BodySchema {
	fields := map[string]client.BodyFieldSchema{}
	for key, p := range s.Paths() {
		member, ok := pathMember(key)
		if !ok || !writesWhole(p) {
			continue
		}
		field := client.BodyFieldSchema{ValueSchema: valueSchemaToResponse(p), Required: required(member, p)}
		documentToResponse(&field.ValueSchema, writes.members[documentKey{path: key, op: op}])
		def, declared := writes.defaults[member]
		if declared && def.on.Has(op) {
			field.Default = slices.Clone(def.document)
		}
		fields[member] = field
	}
	if len(fields) == 0 {
		return nil
	}
	body := &client.BodySchema{Fields: fields, MaxRelationValues: s.MaxRelationValues}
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
// createSchema.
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

func sortSchemaToResponse(s *filter.SortSchema) *client.SortSchema {
	fields := make(map[string]client.SortFieldSchema, len(s.Fields))
	for key, f := range s.Fields {
		fields[key] = client.SortFieldSchema{Indexed: f.Indexed}
	}
	schemaToResponse := &client.SortSchema{
		Fields: fields, DefaultField: s.DefaultField, DefaultDir: string(s.DefaultDir), MaxFields: s.MaxFields,
	}
	return schemaToResponse
}

func searchSchemaToResponse(s *filter.SearchSchema) *client.SearchSchema {
	fields := make([]string, len(s.Fields))
	for i, f := range s.Fields {
		fields[i] = f.Name
	}
	param := s.Param
	if param == "" {
		param = filter.ParamSearch // hand-built schema without a Param; the generated default
	}
	resp := &client.SearchSchema{Enabled: true, Fields: fields, Param: param, Member: filter.ParamSearch, Mode: string(s.Mode()), Language: s.Language}
	return resp
}
