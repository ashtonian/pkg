package quarryopenapi

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The components a document holds once, whatever its resources.
const (
	componentProblem        = "Problem"
	componentCode           = "Code"
	componentFailure        = "Failure"
	componentPageInfo       = "PageInfo"
	componentFacetBucket    = "FacetBucket"
	componentCreateIndexes  = "CreateIndexes"
	componentSchemaDocument = "SchemaDocument"
	componentSchemaList     = "SchemaList"
)

// The suffixes of a resource's components after its name: the read shape
// is the name alone.
const (
	suffixRow         = "Row"
	suffixPage        = "Page"
	suffixFilter      = "Filter"
	suffixListBody    = "ListBody"
	suffixCreate      = "Create"
	suffixCreateBatch = "CreateBatch"
	suffixReplace     = "Replace"
	suffixMergePatch  = "MergePatch"
	suffixJSONPatch   = "JSONPatch"
	suffixCreated     = "Created"
	suffixUpdated     = "Updated"
	suffixDeleted     = "Deleted"
)

// resourceSuffixes are every suffix a resource's components take.
var resourceSuffixes = []string{ //nolint:gochecknoglobals // read-only
	"", suffixRow, suffixPage, suffixFilter, suffixListBody, suffixCreate, suffixCreateBatch, suffixReplace,
	suffixMergePatch, suffixJSONPatch, suffixCreated, suffixUpdated, suffixDeleted,
}

// sharedComponents are the components every document holds.
var sharedComponents = []string{ //nolint:gochecknoglobals // read-only
	componentProblem, componentCode, componentFailure, componentPageInfo, componentFacetBucket,
	componentCreateIndexes, componentSchemaDocument, componentSchemaList,
}

// The members of quarry's answers (client.CreateAnswer, PatchAnswer,
// DeleteAnswer, client.Failure, client.Error, filter.Page, quarry.Row).
const (
	memberItems     = "items"
	memberPageInfo  = "page_info"
	memberRelations = "_relations"
	memberTruncated = "_truncated"
	memberExpanded  = "_expanded"
	memberFacets    = "facets"
	memberCreated   = "created"
	memberUpdated   = "updated"
	memberExisting  = "existing"
	memberIndexes   = "indexes"
	memberDeleted   = "deleted"
	memberFailed    = "failed"
)

// extensionQuarry is the extension a resource's read shape carries: what
// OpenAPI has no keyword for (quarryExtension).
const extensionQuarry = "x-quarry"

// quarryExtension is what the native schema document states of a resource
// that no OpenAPI keyword does. The native document, at Schema, stays the
// richer source.
type quarryExtension struct {
	Resource string `json:"resource"`
	// Schema is the path the schema routes serve the resource's native
	// document at, when the document describes them.
	Schema string `json:"schema,omitempty"`
	// Key are the key's columns, in the order an item path names them.
	Key        []string                     `json:"key,omitempty"`
	Facetable  []string                     `json:"facetable,omitempty"`
	Searchable []string                     `json:"searchable,omitempty"`
	Relations  map[string]relationExtension `json:"relations,omitempty"`
}

// relationExtension is one relation of a resource.
type relationExtension struct {
	Kind string `json:"kind"`
	// Target is the related resource; empty for a relation that pairs keys
	// alone.
	Target      string `json:"target,omitempty"`
	Includable  bool   `json:"includable,omitempty"`
	Expandable  bool   `json:"expandable,omitempty"`
	ExpandLimit int    `json:"expand_limit,omitempty"`
}

// addShared adds the components every document holds.
func (b *builder) addShared() error {
	codes := quarry.Codes()
	enum := make([]any, len(codes))
	var listed strings.Builder
	for i, code := range codes {
		enum[i] = code.String()
		fmt.Fprintf(&listed, "\n- %s: %s", code.String(), code.ErrorMessage())
	}
	code := &Schema{Type: Types{"string"}, Enum: enum, Description: "The codes quarry answers:" + listed.String()}

	problem := &Schema{
		Type:        Types{"object"},
		Description: "A refused request: its code, a message for people, and where in the request the problem is.",
		Required:    []string{"code", "message"},
		Properties: map[string]*Schema{
			"code":    {Type: Types{"string"}, Pattern: problemCodes.String(), Description: "What went wrong: one of Code's for quarry's own refusals, or the application's own code."},
			"message": {Type: Types{"string"}},
			"path":    {Type: Types{"string"}, Description: "The member, field or JSON Pointer the problem is at."},
			"index":   {Type: Types{"integer"}, Minimum: number("0"), Description: "The patch operation or batch row the problem is at."},
			"details": {Type: Types{"object"}},
		},
		AdditionalProperties: Boolean(false),
	}
	failure := &Schema{
		Type:        Types{"object"},
		Description: "A key of a batch that matched no row the scope reaches.",
		Required:    []string{"id", "code", "error"},
		Properties: map[string]*Schema{
			"id":    {Type: Types{"string"}},
			"code":  {Type: Types{"string"}},
			"error": {Type: Types{"string"}},
		},
		AdditionalProperties: Boolean(false),
	}
	count := &Schema{Type: Types{"integer"}, Format: "int64", Minimum: number("0")}
	pageInfo := &Schema{
		Type:     Types{"object"},
		Required: []string{"has_next_page", "has_prev_page"},
		Properties: map[string]*Schema{
			"has_next_page":         {Type: Types{"boolean"}},
			"has_prev_page":         {Type: Types{"boolean"}},
			"start_cursor":          {Type: Types{"string"}, Description: "The cursor of the page before, for a cursor parameter."},
			"end_cursor":            {Type: Types{"string"}, Description: "The cursor of the page after, for a cursor parameter."},
			"total_count":           {Type: Types{"integer"}, Format: "int64", Minimum: number("0"), Description: "The rows the list matches, under include_total."},
			"total_count_estimated": {Type: Types{"boolean"}, Description: "Present, true, when total_count is an estimate."},
			"total_count_at_least":  {Type: Types{"boolean"}, Description: "Present, true, when the resource's bound on a count (list.totals_up_to) stopped total_count: the list matches total_count rows or more."},
		},
		AdditionalProperties: Boolean(false),
	}
	bucket := &Schema{
		Type:                 Types{"object"},
		Required:             []string{"key", "count"},
		Properties:           map[string]*Schema{"key": {Type: Types{"string"}}, "count": count},
		AdditionalProperties: Boolean(false),
	}
	positions := &Schema{Type: Types{"array", "null"}, Items: &Schema{Type: Types{"integer"}, Minimum: number("0")}}
	indexes := &Schema{
		Type:                 Types{"object"},
		Description:          "The position in the create's body of each row the create made, merged into or left.",
		Required:             []string{memberCreated, memberUpdated, memberExisting},
		Properties:           map[string]*Schema{memberCreated: positions, memberUpdated: positions, memberExisting: positions},
		AdditionalProperties: Boolean(false),
	}
	documents := newComponentShapes(false, documentComponent, b.component)
	document, err := documents.of(reflect.TypeFor[client.Schema](), false)
	if err != nil {
		return err
	}
	document.Description = "A resource's native schema document: its filter, sort, search, patch, create and replace grammars and bounds."
	list := &Schema{
		Type:       Types{"object"},
		Required:   []string{"schemas"},
		Properties: map[string]*Schema{"schemas": {Type: Types{"array"}, Items: RefTo(componentSchemaDocument)}},
	}
	for name, schema := range map[string]*Schema{
		componentCode: code, componentProblem: problem, componentFailure: failure, componentPageInfo: pageInfo,
		componentFacetBucket: bucket, componentCreateIndexes: indexes, componentSchemaDocument: document, componentSchemaList: list,
	} {
		_, err = b.component(name, schema)
		if err != nil {
			return err
		}
	}
	return nil
}

// documentComponent is the component a struct type the schema document
// holds is described as, once however many places hold it: its name in
// package client below SchemaDocument (client.ValueSchema is
// SchemaDocument.ValueSchema), which no resource's component takes. False
// for the document itself, which is SchemaDocument, and for any other type.
func documentComponent(t reflect.Type) (string, bool) {
	document := reflect.TypeFor[client.Schema]()
	held := t.PkgPath() == document.PkgPath() && t != document
	if !held {
		return "", false
	}
	name := componentSchemaDocument + "." + t.Name()
	return name, true
}

// readShape is the reference to r's read shape, its component added on
// first use: a row as an answer writes it, from r's row type, or any
// object for a relation's target no part mounts.
func (b *builder) readShape(r *resource) (*Schema, error) {
	ref := RefTo(r.name)
	if b.doc.Components.Schemas[r.name] != nil {
		return ref, nil
	}
	shape := &Schema{Type: Types{"object"}}
	if r.row != nil {
		row, err := b.shapes.row(r.row)
		if err != nil {
			return nil, err
		}
		shape = row
	}
	shape.Description = fmt.Sprintf("A row of %s as an answer writes it. Every member is optional: a field mask leaves members out.", r.table)
	shape.Extensions = map[string]any{extensionQuarry: b.extension(r)}
	_, err := b.component(r.name, shape)
	if err != nil {
		return nil, err
	}
	return ref, nil
}

// extension is r's x-quarry extension.
func (b *builder) extension(r *resource) quarryExtension {
	ext := quarryExtension{Resource: r.table, Key: r.doc.Key}
	if b.schemaRoutes {
		ext.Schema = joinPath(b.schemasPath, "schemas/"+r.table)
	}
	if r.doc.Search != nil && r.doc.Search.Enabled {
		ext.Searchable = r.doc.Search.Fields
	}
	for _, name := range r.filterFields() {
		field := r.doc.Filter.Fields[name]
		if field.Facetable {
			ext.Facetable = append(ext.Facetable, name)
		}
		if field.Relation == nil {
			continue
		}
		if ext.Relations == nil {
			ext.Relations = make(map[string]relationExtension)
		}
		ext.Relations[name] = relationExtension{
			Kind: field.Relation.Kind, Target: field.Relation.Target,
			Includable: field.Includable, Expandable: field.Expandable, ExpandLimit: field.ExpandLimit,
		}
	}
	return ext
}

// filterFields are r's filter fields' names, in order.
func (r *resource) filterFields() []string {
	if r.doc.Filter == nil {
		return nil
	}
	names := slices.Sorted(maps.Keys(r.doc.Filter.Fields))
	return names
}

// relations are r's relation fields a list or a get may include or
// expand, in order: include names those includable or expandable, expand
// those expandable.
func (r *resource) relations(expandable bool) []string {
	var names []string
	for _, name := range r.filterFields() {
		field := r.doc.Filter.Fields[name]
		if field.Relation == nil {
			continue
		}
		takes := field.Expandable || !expandable && field.Includable
		if takes {
			names = append(names, name)
		}
	}
	return names
}

// open reports that a view of r may declare fields r's document does not
// (quarry.RegisterResourceViews): the names a request may give are then
// not all known.
func (b *builder) open(r *resource) bool {
	open := b.reg.HasViews(r.table)
	return open
}

// names is a map's object schema: the members names, each holding value,
// and others only when open.
func names(members []string, value func(name string) (*Schema, error), open bool) (*Schema, error) {
	object := &Schema{Type: Types{"object"}, Properties: make(map[string]*Schema, len(members)), AdditionalProperties: Boolean(open)}
	for _, name := range members {
		member, err := value(name)
		if err != nil {
			return nil, err
		}
		object.Properties[name] = member
	}
	return object, nil
}

// texts is an array of strings.
func texts() *Schema {
	array := &Schema{Type: Types{"array"}, Items: &Schema{Type: Types{"string"}}}
	return array
}

// relatedMembers are the members a page (owners) or a row (!owners)
// carries beside its items for what the request includes and expands:
// _relations, each relation's keys, by owner on a page; _truncated, the
// relations, or each relation's owners, cut at the per-owner cap; and
// _expanded, each expanded relation's rows by key.
func (b *builder) relatedMembers(r *resource, owners bool) (map[string]*Schema, error) {
	open := b.open(r)
	keys := func(string) (*Schema, error) {
		if !owners {
			keyTexts := texts()
			return keyTexts, nil
		}
		byOwner := &Schema{Type: Types{"object"}, AdditionalProperties: texts()}
		return byOwner, nil
	}
	relations, err := names(r.relations(false), keys, open)
	if err != nil {
		return nil, err
	}
	var truncated *Schema
	if owners {
		ownerTexts := func(string) (*Schema, error) {
			owned := texts()
			return owned, nil
		}
		truncated, err = names(r.relations(false), ownerTexts, open)
		if err != nil {
			return nil, err
		}
	} else {
		named := make([]any, 0)
		for _, name := range r.relations(false) {
			named = append(named, name)
		}
		element := &Schema{Type: Types{"string"}}
		if !open {
			element.Enum = named
		}
		truncated = &Schema{Type: Types{"array"}, Items: element}
	}
	rows := func(name string) (*Schema, error) {
		target := r.doc.Filter.Fields[name].Relation.Target
		targetResource, err := b.resource(target)
		if err != nil {
			return nil, err
		}
		shape, err := b.readShape(targetResource)
		if err != nil {
			return nil, err
		}
		byKey := &Schema{Type: Types{"object"}, AdditionalProperties: shape}
		return byKey, nil
	}
	expanded, err := names(r.relations(true), rows, open)
	if err != nil {
		return nil, err
	}
	members := map[string]*Schema{memberRelations: relations, memberTruncated: truncated, memberExpanded: expanded}
	return members, nil
}

// rowSchema is a get's answer: r's read shape, with the related keys and
// rows the request includes and expands.
func (b *builder) rowSchema(r *resource) (*Schema, error) {
	ref, err := b.readShape(r)
	if err != nil {
		return nil, err
	}
	members, err := b.relatedMembers(r, false)
	if err != nil {
		return nil, err
	}
	row := &Schema{
		Description: fmt.Sprintf("A row of %s, with the related keys and rows the request includes and expands.", r.table),
		AllOf:       []*Schema{ref},
		Type:        Types{"object"},
		Properties:  members,
	}
	named, err := b.component(r.name+suffixRow, row)
	return named, err
}

// pageSchema is a list's answer: a page of r's rows (filter.Page).
func (b *builder) pageSchema(r *resource) (*Schema, error) {
	ref, err := b.readShape(r)
	if err != nil {
		return nil, err
	}
	members, err := b.relatedMembers(r, true)
	if err != nil {
		return nil, err
	}
	members[memberItems] = &Schema{Type: Types{"array"}, Items: ref}
	members[memberPageInfo] = RefTo(componentPageInfo)
	if slices.Contains(r.doc.Operations, string(quarry.OperationFacets)) {
		buckets := func(string) (*Schema, error) {
			array := &Schema{Type: Types{"array"}, Items: RefTo(componentFacetBucket)}
			return array, nil
		}
		members[memberFacets], err = names(r.facetable(), buckets, b.open(r))
		if err != nil {
			return nil, err
		}
	}
	page := &Schema{
		Description:          fmt.Sprintf("A page of %s: its rows, the cursors either side, and what the request includes, expands and facets.", r.table),
		Type:                 Types{"object"},
		Required:             []string{memberItems, memberPageInfo},
		Properties:           members,
		AdditionalProperties: Boolean(false),
	}
	named, err := b.component(r.name+suffixPage, page)
	return named, err
}

// answerSchema is a write's answer, an object of rows under members, the
// first required (client.CreateAnswer, PatchAnswer, DeleteAnswer), with
// extra's members beside them.
func (b *builder) answerSchema(r *resource, suffix, description string, rows []string, extra map[string]*Schema) (*Schema, error) {
	ref, err := b.readShape(r)
	if err != nil {
		return nil, err
	}
	properties := make(map[string]*Schema, len(rows)+len(extra))
	for _, member := range rows {
		properties[member] = &Schema{Type: Types{"array"}, Items: ref}
	}
	maps.Copy(properties, extra)
	answer := &Schema{
		Description:          description,
		Type:                 Types{"object"},
		Required:             rows[:1],
		Properties:           properties,
		AdditionalProperties: Boolean(false),
	}
	named, err := b.component(r.name+suffix, answer)
	return named, err
}

// member is the schema of a body member's value, as the document states
// it; a document member of a row type b knows is described by its Go type,
// and the rules the body's write holds its members to are stated on it
// (withMemberRules).
func (b *builder) member(r *resource, name string, v client.ValueSchema) (*Schema, error) {
	val := bodyValue(v)
	document := val.dataType == core.FieldTypeObject || val.dataType == core.FieldTypeJSON
	if document {
		shape, err := r.memberShape(b.bodyShapes, name)
		if err != nil {
			return nil, err
		}
		val.object = shape
	}
	schema := val.schema()
	schema = withMemberRules(schema, v)
	return schema, nil
}

// withMemberRules is s, the schema of a value v describes, with the rules v
// states of the members below it, as the schema document states them for
// the body's write: each member's constraints and default, and each it
// requires among its object's required, at any depth, through a list's
// items and a map's values. A member s does not describe, where no Go type
// is known, is described by the document alone. s is the caller's own:
// shapes builds each schema anew.
func withMemberRules(s *Schema, v client.ValueSchema) *Schema {
	if len(v.Members) > 0 && s.Properties == nil {
		s.Properties = make(map[string]*Schema, len(v.Members))
	}
	for _, name := range slices.Sorted(maps.Keys(v.Members)) {
		member := v.Members[name]
		s.Properties[name] = memberWithRules(s.Properties[name], member)
		if member.Required && !slices.Contains(s.Required, name) {
			s.Required = append(s.Required, name)
		}
	}
	if v.Element != nil {
		s.Items = withMemberRules(orAnything(s.Items), *v.Element)
	}
	if v.Values != nil {
		s.AdditionalProperties = withMemberRules(orAnything(s.AdditionalProperties), *v.Values)
	}
	return s
}

// memberWithRules is the schema of document member m, whose Go type
// describes it as shape (nil where none is known), with m's rules: a
// document keeps its shape, its element counts and the rules below it
// stated on it, and any other value is the one the document states, its
// enum and bounds included. Its default is m's.
func memberWithRules(shape *Schema, m client.BodyFieldSchema) *Schema {
	val := bodyValue(m.ValueSchema)
	document := val.dataType == core.FieldTypeObject || val.dataType == core.FieldTypeJSON
	var s *Schema
	switch {
	case document && shape != nil:
		s = shape
		if m.MinItems != nil {
			s.MinItems = m.MinItems
		}
		if m.MaxItems != nil {
			s.MaxItems = m.MaxItems
		}
	default:
		val.object = shape
		s = val.schema()
	}
	s = withMemberRules(s, m.ValueSchema)
	if len(m.Default) > 0 {
		s.Default = m.Default
	}
	return s
}

// orAnything is s, or the schema of any value where there is none.
func orAnything(s *Schema) *Schema {
	if s != nil && s.boolean == nil {
		return s
	}
	anything := &Schema{}
	return anything
}

// memberShape is the schema of r's row member name, by its Go type; nil
// when b knows no row type of r, or the row has no such member.
func (r *resource) memberShape(s *shapes, name string) (*Schema, error) {
	if r.row == nil {
		return nil, nil
	}
	row := r.row
	for row.Kind() == reflect.Pointer {
		row = row.Elem()
	}
	fields, err := core.JSONFieldsOf(row)
	if err != nil {
		return nil, err
	}
	for f := range fields.Fields() {
		external := f.External()
		if f.Hidden() || external != name {
			continue
		}
		quoted := f.HasFieldNameOption("string")
		shape, err := s.of(f.Type(), quoted)
		return shape, err
	}
	return nil, nil
}

// createSchema is one row of a create's body (client.BodySchema): the
// members it writes, those it must name required. A document with no
// create section writes no member: the body is an empty object.
func (b *builder) createSchema(r *resource) (*Schema, error) {
	body := r.doc.Create
	if body == nil {
		body = &client.BodySchema{}
	}
	object, err := b.bodyObject(r, body.Fields, nil)
	if err != nil {
		return nil, err
	}
	object.Description = fmt.Sprintf("A row a create of %s writes.", r.table)
	if len(body.Refused) > 0 {
		object.Description += " It may not name " + strings.Join(body.Refused, ", ") + "."
	}
	named, err := b.component(r.name+suffixCreate, object)
	return named, err
}

// replaceSchema is a replace's body (client.ReplaceSchema): the members it
// writes, and those it holds, which it may carry as stored. A document
// with no replace section neither writes nor holds a member: the body is
// an empty object.
func (b *builder) replaceSchema(r *resource) (*Schema, error) {
	body := r.doc.Replace
	if body == nil {
		body = &client.ReplaceSchema{}
	}
	object, err := b.bodyObject(r, body.Fields, body.Held)
	if err != nil {
		return nil, err
	}
	object.Description = fmt.Sprintf("A row of %s whole, as a replace writes it: a writable member left out resets.", r.table)
	if len(body.Held) > 0 {
		object.Description += " " + strings.Join(body.Held, ", ") + " are held: each may be left out or carry its stored value."
	}
	named, err := b.component(r.name+suffixReplace, object)
	return named, err
}

// bodyObject is a create or replace body's object: fields, each required
// as the document states, and held, any value of its member.
func (b *builder) bodyObject(r *resource, fields map[string]client.BodyFieldSchema, held []string) (*Schema, error) {
	object := &Schema{Type: Types{"object"}, Properties: make(map[string]*Schema, len(fields)+len(held)), AdditionalProperties: Boolean(false)}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		field := fields[name]
		value, err := b.member(r, name, field.ValueSchema)
		if err != nil {
			err = fmt.Errorf("member %s: %w", name, err)
			return nil, err
		}
		if len(field.Default) > 0 {
			value.Default = field.Default
		}
		object.Properties[name] = value
		if field.Required {
			object.Required = append(object.Required, name)
		}
	}
	for _, name := range held {
		shape, err := r.memberShape(b.bodyShapes, name)
		if err != nil {
			return nil, err
		}
		if shape == nil {
			shape = &Schema{}
		}
		object.Properties[name] = shape
	}
	return object, nil
}

// patchMembers are the top-level members a patch writes, by member name:
// each patch path's, unescaped from its JSON Pointer.
func patchMembers(paths map[string]client.PatchPathSchema) (map[string]client.PatchPathSchema, error) {
	members := make(map[string]client.PatchPathSchema, len(paths))
	for pointer, path := range paths {
		name, ok := strings.CutPrefix(pointer, "/")
		if !ok || strings.Contains(name, "/") {
			err := fmt.Errorf("patch path %q is no member's JSON Pointer", pointer)
			return nil, err
		}
		name = strings.ReplaceAll(strings.ReplaceAll(name, "~1", "/"), "~0", "~")
		members[name] = path
	}
	return members, nil
}

// mergePatchSchema is a JSON Merge Patch of r (RFC 7396): a member of each
// path whose operations replace or add, null where they remove, and a
// document member any JSON, since a merge reaches into it.
func (b *builder) mergePatchSchema(r *resource) (*Schema, error) {
	members, err := patchMembers(r.doc.Patch.Paths)
	if err != nil {
		return nil, err
	}
	object := &Schema{
		Description:          fmt.Sprintf("A JSON Merge Patch of a row of %s: each member written, null clearing one that takes a remove.", r.table),
		Type:                 Types{"object"},
		Properties:           make(map[string]*Schema, len(members)),
		AdditionalProperties: Boolean(false),
	}
	for _, name := range slices.Sorted(maps.Keys(members)) {
		path := members[name]
		writes := slices.Contains(path.AllowedOps, string(patch.PatchOpReplace)) || slices.Contains(path.AllowedOps, string(patch.PatchOpAdd))
		if !writes {
			continue
		}
		v := bodyValue(path.ValueSchema)
		v.nullable = path.Nullable && slices.Contains(path.AllowedOps, string(patch.PatchOpRemove)) && !path.Required
		document := v.dataType == core.FieldTypeObject || v.dataType == core.FieldTypeJSON
		if !document {
			object.Properties[name] = v.schema()
			continue
		}
		merged := &Schema{}
		if !v.nullable {
			merged.Not = &Schema{Type: Types{"null"}}
		}
		object.Properties[name] = merged
	}
	named, err := b.component(r.name+suffixMergePatch, object)
	return named, err
}

// jsonPatchSchema is a JSON Patch of r (RFC 6902): its operations, each
// naming an operation some path takes on a patchable path.
func (b *builder) jsonPatchSchema(r *resource) (*Schema, error) {
	pointers := slices.Sorted(maps.Keys(r.doc.Patch.Paths))
	paths := make([]any, len(pointers))
	var ops []string
	for i, pointer := range pointers {
		paths[i] = pointer
		for _, op := range r.doc.Patch.Paths[pointer].AllowedOps {
			if !slices.Contains(ops, op) {
				ops = append(ops, op)
			}
		}
	}
	slices.Sort(ops)
	opEnum := make([]any, len(ops))
	for i, op := range ops {
		opEnum[i] = op
	}
	properties := map[string]*Schema{
		"op":    {Type: Types{"string"}, Enum: opEnum},
		"path":  {Type: Types{"string"}, Enum: paths},
		"value": {Description: "The value the path takes, of the path's type; a relation's keys for its add and remove."},
	}
	transfers := slices.Contains(ops, string(patch.PatchOpMove)) || slices.Contains(ops, string(patch.PatchOpCopy))
	if transfers {
		properties["from"] = &Schema{Type: Types{"string"}, Enum: paths}
	}
	operation := &Schema{Type: Types{"object"}, Required: []string{"op", "path"}, Properties: properties}
	array := &Schema{
		Description: fmt.Sprintf("A JSON Patch of a row of %s: each operation on a path that takes it.", r.table),
		Type:        Types{"array"},
		Items:       operation,
	}
	if r.doc.Patch.MaxOperations > 0 {
		array.MaxItems = &r.doc.Patch.MaxOperations
	}
	named, err := b.component(r.name+suffixJSONPatch, array)
	return named, err
}

// nameEnum is an array of the names given, or of any names when open.
func nameEnum(given []string, open bool) *Schema {
	element := &Schema{Type: Types{"string"}}
	if !open {
		enum := make([]any, len(given))
		for i, name := range given {
			enum[i] = name
		}
		element.Enum = enum
	}
	array := &Schema{Type: Types{"array"}, Items: element}
	return array
}

// listBodySchema is a list's body, the POST of its query (quarry's
// ParseListBody): the list parameters as members.
func (b *builder) listBodySchema(r *resource) (*Schema, error) {
	filterName, err := b.filterName(r.table)
	if err != nil {
		return nil, err
	}
	open := b.open(r)
	includeTotal := totalsSchema(r)
	includeTotal.Description = totalsDescription(r)
	properties := map[string]*Schema{
		filter.ParamFilter:       RefTo(filterName),
		filter.ParamSort:         {Type: Types{"string"}, Description: "The sort fields, comma-separated, each descending after a \"-\"."},
		filter.ParamCursor:       {Type: Types{"string"}},
		filter.ParamPageSize:     {Type: Types{"integer"}, Minimum: number("0"), Description: "Rows per page, at most the resource's maximum; 0 for the facets or the total alone."},
		filter.ParamIncludeTotal: includeTotal,
		filter.ParamInclude:      nameEnum(r.relations(false), open),
		filter.ParamExpand:       nameEnum(r.relations(true), open),
	}
	if r.keepsDeletedRows() {
		properties[filter.ParamIncludeDeleted] = &Schema{Type: Types{"boolean"}}
	}
	search := r.doc.Search
	if search != nil && search.Enabled {
		properties[filter.ParamSearch] = &Schema{Type: Types{"string"}}
	}
	if r.doc.Mask != nil {
		properties[filter.ParamFields] = nameEnum(r.doc.Mask.Fields, open)
	}
	if slices.Contains(r.doc.Operations, string(quarry.OperationFacets)) {
		properties[filter.ParamFacets] = nameEnum(r.facetable(), open)
	}
	expandFields, err := b.expandFields(r)
	if err != nil {
		return nil, err
	}
	maps.Copy(properties, expandFields)
	body := &Schema{
		Description:          fmt.Sprintf("A list of %s as one JSON document, the list parameters as its members.", r.table),
		Type:                 Types{"object"},
		Properties:           properties,
		AdditionalProperties: Boolean(false),
	}
	named, err := b.component(r.name+suffixListBody, body)
	return named, err
}

// facetable are r's facetable fields, in order.
func (r *resource) facetable() []string {
	var facetable []string
	for _, name := range r.filterFields() {
		if r.doc.Filter.Fields[name].Facetable {
			facetable = append(facetable, name)
		}
	}
	return facetable
}

// expandFields are the field masks of r's expandable relations, by their
// parameter (filter.ExpandFieldsParam): each an array of the target's
// mask fields.
func (b *builder) expandFields(r *resource) (map[string]*Schema, error) {
	masks := make(map[string]*Schema)
	for _, name := range r.relations(true) {
		target, err := b.resource(r.doc.Filter.Fields[name].Relation.Target)
		if err != nil {
			return nil, err
		}
		var fields []string
		if target.doc.Mask != nil {
			fields = target.doc.Mask.Fields
		}
		masks[filter.ExpandFieldsParam(name)] = nameEnum(fields, b.open(target))
	}
	return masks, nil
}
