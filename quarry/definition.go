package quarry

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Definition is a resource's declaration apart from any provider: its
// table, the schemas T's struct tags declare and every ResourceOption. A
// declaration needs no database and holds no dependency, so it can live in
// the resource's package and be checked when the program starts, and a tool
// that reads its schema document (Schema), such as a client generator,
// opens none. Bind builds the resource on a provider, with the
// dependencies the application chooses (BindOption). A definition declares
// no relation: a Model declares relations over definitions, and binds them
// together. A definition is immutable and safe for concurrent use: each
// resource bound from it, on one provider or on several as tests bind
// them, holds schemas and dependencies of its own.
type Definition[T any] struct {
	decl *declaration
	// applier applies either patch schema's patches to a T; it reads only
	// what Define fixed, so every resource bound from d shares it.
	applier *patch.Applier[T]
	// doc caches the definition's schema document (Schema).
	doc *documentCache
}

// Define declares the resource for T stored in table: New without a
// provider. It runs every check New runs that needs none: table and every
// column option are SQL identifiers and the columns T's (a `db` tag, or the
// snake-case field name); T's struct tags and the schemas they generate;
// the options, each against the others; and the read set and what it must
// hold (ReadColumns). What a provider decides is Bind's, and so are the
// dependencies with effects (BindOption): Define refuses parser options
// that set the clock, which is WithClock's.
func Define[T any](table string, opts ...ResourceOption) (*Definition[T], error) {
	decl, err := define(table, reflect.TypeFor[T](), generateSchemas[T], opts)
	if err != nil {
		return nil, err
	}
	decl.partialRow = partialRowOf[T]
	applier, err := patch.NewApplier[T](decl.gen, decl.cfg)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	for _, schema := range []*patch.PatchSchema{decl.patchSchema, decl.serverPatchSchema} {
		err = applier.CheckSchema(schema)
		if err != nil {
			err = fmt.Errorf("quarry: %s: %w", table, err)
			return nil, err
		}
	}
	decl.rowApplier = applier.Rows()
	def := &Definition[T]{decl: decl, applier: applier, doc: newDocumentCache()}
	return def, nil
}

// MustDefine is Define for a declaration that cannot fail but for a
// programming error, such as one in a package-level variable; it panics
// with Define's error.
func MustDefine[T any](table string, opts ...ResourceOption) *Definition[T] {
	def, err := Define[T](table, opts...)
	if err != nil {
		panic(err)
	}
	return def
}

// Bind builds the resource d declares on provider p, for p's whole life,
// with the dependencies opts give it: the key generator GeneratedKeys and
// ClientOrGeneratedKeys need (WithKeyGenerator), the function of each
// GeneratedDefault column (WithDefaultFunc) and the clock (WithClock). It
// refuses an option d needs and is not given (ErrBindOptionMissing), one d
// does not declare (ErrBindOptionUndeclared), and one given twice or given
// nil. It runs the checks that need the provider: a computed column's
// expression (ReadExpr) the dialect refuses, a key or facet the dialect
// cannot compare, a column type it stores as text no row scan decodes, and
// stemmed search (SearchLanguage) on SQLite (ErrUnsupported).
func (d *Definition[T]) Bind(p *Provider, opts ...BindOption) (*Resource[T], error) {
	given, err := newBindConfig(opts)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", d.decl.table, err)
		return nil, err
	}
	c, err := d.decl.bind(p, given, d.decl.filterSchema.Clone(), newTenantNode(d.decl.table, d.decl.tenantColumn))
	if err != nil {
		return nil, err
	}
	c.declare(c.desc)
	r := d.typed(c)
	return r, nil
}

// RowType identifies the Go row on handles generated from Schema.
func (d *Definition[T]) RowType() reflect.Type {
	row := reflect.TypeFor[T]()
	return row
}

// StructFields describes a row or document struct using the definition's field tags.
func (d *Definition[T]) StructFields(t reflect.Type) (*core.StructFields, error) {
	fields, err := d.decl.gen.StructFields(t)
	return fields, err
}

// Table is the table the definition declares.
func (d *Definition[T]) Table() string { return d.decl.table }

// TenantColumnName is the column TenantColumn named; "" for a definition
// without one. A resource bound from d reports the same
// (Resource.TenantColumnName).
func (d *Definition[T]) TenantColumnName() string {
	column := d.decl.TenantColumnName()
	return column
}

// DeletedColumnName is the column DeletedColumn named; "" for a definition
// whose deletes remove rows.
func (d *Definition[T]) DeletedColumnName() string {
	column := d.decl.DeletedColumnName()
	return column
}

// CreatedAtColumnName is the column CreatedAt named; "" for a definition
// that keeps no creation stamp.
func (d *Definition[T]) CreatedAtColumnName() string {
	column := d.decl.CreatedAtColumnName()
	return column
}

// UpdatedAtColumnName is the column UpdatedAt named; "" for a definition
// that keeps no update stamp.
func (d *Definition[T]) UpdatedAtColumnName() string {
	column := d.decl.UpdatedAtColumnName()
	return column
}

// VersionColumnName is the column VersionColumn named; "" for a definition
// that keeps no version.
func (d *Definition[T]) VersionColumnName() string {
	column := d.decl.VersionColumnName()
	return column
}

// AnyDefinition is a *Definition[T] of any row type T: a relation's
// target, a Model's member, and what For names. It is sealed: only a
// Definition is one.
type AnyDefinition interface {
	// RowType identifies the row a model member describes.
	RowType() reflect.Type
	// Table is the table the definition declares.
	Table() string
	definition() *declaration
	// resourceOf is c, a core bound from the definition, as its
	// *Resource[T].
	resourceOf(c *resourceCore) any
}

// definition is d's declaration, nil for a nil d, which a model refuses
// as an owner or a target.
func (d *Definition[T]) definition() *declaration {
	if d == nil {
		return nil
	}
	return d.decl
}

func (d *Definition[T]) resourceOf(c *resourceCore) any {
	r := d.typed(c)
	return r
}

// typed is c, a core bound from d, as its *Resource[T].
func (d *Definition[T]) typed(c *resourceCore) *Resource[T] {
	r := &Resource[T]{resourceAPI: resourceAPI{core: c}, applier: d.applier}
	return r
}

// Schema is the schema document of the resource d declares, as
// RegisterResource serves it for a resource bound from d alone, its
// revision included: it has no relation fields, which a Model declares
// (Model.Schema). Changing it changes nothing d declares.
func (d *Definition[T]) Schema() *client.Schema {
	e := declarationEntry(d.decl, d.doc)
	doc := e.document()
	return doc
}

// FilterSchema is a copy of the filter schema a resource bound from d
// alone parses requests by, with no provider: it has no relation fields,
// which a Model declares (Model.FilterSchema). Changing it changes nothing
// d declares.
func (d *Definition[T]) FilterSchema() *filter.ResourceSchema {
	schema := d.decl.filterSchema.Clone()
	return schema
}

// declaration is everything of a resource that neither T nor a provider
// decides at run time: the schemas, the columns and the options, checked by
// define. A Definition holds one and never changes it; a Model holds a copy
// of each member's, its relations added; bind copies one into each
// resource it builds, schemas cloned, so what binding resolves per
// provider (computed columns) changes its copy alone.
type declaration struct {
	// cfg is shared by every parser, so limits, codec and clock apply
	// consistently through the resource API; gen generated the schemas. A
	// definition's has no clock: bind gives each resource a copy holding
	// the one WithClock gave it.
	cfg     *core.ParserConfig
	gen     *core.SchemaGenerator
	decoder core.JSONDecoder

	filterSchema *filter.ResourceSchema
	sortSchema   *filter.SortSchema
	searchSchema *filter.SearchSchema
	patchSchema  *patch.PatchSchema
	// serverPatchSchema admits the server's own writes: patchSchema's
	// paths, the `quarry:"create"` fields and the `quarry:"server"` fields
	// (ParseServerMergePatch).
	serverPatchSchema *patch.PatchSchema
	// createSchema holds a create body's members: the `quarry:"patch"` and
	// `quarry:"create"` fields, the key columns a client sends (ClientKeys,
	// ClientOrGeneratedKeys) and the memberships of writable relations.
	createSchema *patch.PatchSchema

	// rowType is T, the type Key reads a row of, and rowsType []T, the
	// type a result's rows are scanned into (rowSlice).
	rowType  reflect.Type
	rowsType reflect.Type
	// partialRow wraps a row of T as the *Partial[T] an expansion of the
	// resource reads (partialRowOf): the one function of T the core
	// calls.
	partialRow func(row reflect.Value, mask *fieldMask) any
	// rowApplier applies an update's patch to a row of T (judgedRows).
	rowApplier patch.RowApplier
	table      string
	// pk are the key columns, in key order, keyOption the option that
	// declared them, as a refusal names it, and keyUnverified reports
	// UnverifiedKey.
	pk            []string
	keyOption     string
	keyUnverified bool
	tenant        string
	// global is Global: a resource with no tenant column whose scope's
	// tenant reaches every row (tenancy).
	global      bool
	deleted     string
	pageSize    int
	maxPageSize int
	// maxExpand is the most related rows a page expands (MaxExpandRows).
	maxExpand int
	// estimateThreshold is the estimate below which an estimated total is
	// counted (EstimateThreshold).
	estimateThreshold int64
	// totals are the totals a list request may ask for and the rows their
	// counts read (EstimatedTotalsOnly, TotalsUpTo).
	totals listTotals
	// tenantColumn is the tenant column's type, nil without one: each
	// resource bound from the declaration roots a tenant graph of its own
	// at it (newTenantNode).
	tenantColumn *tenantColumn
	// accepted are the query parameters the endpoint reads itself
	// (AcceptParams).
	accepted []string
	// searchParam is the query parameter the search schema advertises when
	// it is not filter.ParamSearch; ParseList reads the search from either.
	searchParam string
	// read are the columns the resource reads, in field order, and
	// sqlTypes the declared database types among them (ColumnType);
	// tableColumns is every column of T, columnOrder the same in field
	// order, and columnFields the field holding each.
	read         []string
	sqlTypes     map[string]core.SQLType
	tableColumns map[string]reflect.Type
	columnOrder  []string
	columnFields map[string]*core.Field
	// scalars are the scalar types of the document columns their storage
	// declares one for (filter.ScalarStorage): the type the column holds.
	scalars map[string]core.TypeInfo
	// enums are the database enums of the columns their fields declare
	// one (storage:"enum"), by column: the labels that order its values.
	enums map[string]*core.Enum
	// undecodable holds why a read column's type, an sql.Scanner the
	// resource does not declare JSON, cannot be decoded as a stored
	// document (jsonkeys.CheckDecodable): RowScanner refuses ScanJSON on it.
	undecodable map[string]error
	// textDocuments are the read columns whose fields hold a document no
	// driver reads from text (heldAsText), which a scan decodes where the
	// result reports the column one of text (backend.Rows.Documents).
	textDocuments []string
	// scannedLists are the read columns declared no type whose fields hold
	// a list that scans itself, which a result reads otherwise where the
	// catalog declares the column a native array (rulesFor).
	scannedLists []string
	// access is what a request may learn of each column of T (ReadColumns,
	// QueryOnlyColumns).
	access map[string]columnAccess
	// maskable maps the names a list's field mask may name to their
	// fields' JSON members and columns (maskableFields).
	maskable map[string]maskField
	// readExprs are the computed columns (ReadExpr); nil without any.
	readExprs *computedColumns
	// optionalKey are the create body members of the key columns a body
	// names under ClientOrGeneratedKeys, all or none of them, in key
	// order; nil under any other key source.
	optionalKey []string
	// writes are how the resource's rows are written: the lifecycle
	// columns, the key source, the defaults, the unique constraints, the
	// write limits and the operations it serves.
	writes writeDeclaration
}

// schemaGenerator generates the schemas T's struct tags declare, the
// create schema holding the fields of createKeys, the key columns a create
// body carries (ClientKeys, ClientOrGeneratedKeys).
type schemaGenerator func(gen *core.SchemaGenerator, createKeys []string) (Schemas, error)

// newResourceConfig is the configuration of a resource no option changes.
func newResourceConfig() resourceConfig {
	cfg := resourceConfig{
		pk: []string{core.DefaultPrimaryKey}, pageSize: filter.DefaultListLimit, maxPage: filter.MaxListLimit,
		maxExpandRows: DefaultMaxExpandRows, estimateThreshold: DefaultEstimateThreshold,
	}
	return cfg
}

// define is Define's declaration without what depends on T: rowType is T,
// and generate generates the schemas T's struct tags declare. A refusal
// names the resource's table once, here; the phases name what they
// refuse within it.
func define(table string, rowType reflect.Type, generate schemaGenerator, opts []ResourceOption) (*declaration, error) {
	cfg := newResourceConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	if !core.IsIdentifier(table) {
		err := fmt.Errorf("quarry: resource table %q is not a SQL identifier", table)
		return nil, err
	}
	r, err := declareResource(table, rowType, generate, cfg)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	return r, nil
}

// declareResource runs define's phases in order, each over what the ones
// before it resolved, and stops at the first refusal: the options, the
// schemas T's struct tags generate, T's columns, the schemas as the
// options shape them, the columns a request reads, how each column is
// stored, what a request's fields name, and the writes.
func declareResource(table string, rowType reflect.Type, generate schemaGenerator, cfg resourceConfig) (*declaration, error) {
	err := checkResourceConfig(cfg)
	if err != nil {
		return nil, err
	}
	r := newDeclaration(table, rowType, cfg)
	err = r.generateSchemas(cfg, generate)
	if err != nil {
		return nil, err
	}
	walk, err := r.resolveColumns(cfg)
	if err != nil {
		return nil, err
	}
	err = r.resolveSchemas(cfg)
	if err != nil {
		return nil, err
	}
	err = r.resolveReads(cfg, walk)
	if err != nil {
		return nil, err
	}
	err = r.resolveStorage(cfg)
	if err != nil {
		return nil, err
	}
	err = r.resolveQueryFields()
	if err != nil {
		return nil, err
	}
	r.writes, err = r.declareWrites(cfg)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// checkResourceConfig refuses a value two options set, options that
// contradict each other and a limit out of its range.
func checkResourceConfig(cfg resourceConfig) error {
	if cfg.repeated != nil {
		return cfg.repeated
	}
	if cfg.pageSize <= 0 || cfg.maxPage < cfg.pageSize {
		err := fmt.Errorf("page size %d must be positive and at most the maximum %d", cfg.pageSize, cfg.maxPage)
		return err
	}
	if cfg.maxExpandRows <= 0 {
		err := fmt.Errorf("MaxExpandRows %d is not positive", cfg.maxExpandRows)
		return err
	}
	if cfg.estimateThreshold < 0 {
		err := fmt.Errorf("EstimateThreshold %d is negative", cfg.estimateThreshold)
		return err
	}
	if cfg.totalsUpTo != nil && *cfg.totalsUpTo < 1 {
		err := fmt.Errorf("TotalsUpTo(%d): a total's bound is at least 1", *cfg.totalsUpTo)
		return err
	}
	if cfg.global && cfg.tenant != "" {
		err := fmt.Errorf("Global and TenantColumn(%q) exclude each other: a global resource's rows belong to no tenant", cfg.tenant)
		return err
	}
	return nil
}

// newDeclaration is the declaration of what cfg states outright, before
// any phase resolves the rest.
func newDeclaration(table string, rowType reflect.Type, cfg resourceConfig) *declaration {
	totals := listTotals{estimatedOnly: cfg.estimatedTotalsOnly}
	if cfg.totalsUpTo != nil {
		totals.upTo = *cfg.totalsUpTo
	}
	keyOption, declared := cfg.setBy[valueKey]
	if !declared {
		keyOption = "PrimaryKey(" + quotedList(cfg.pk) + ") (the default)"
	}
	r := &declaration{
		rowType:           rowType,
		rowsType:          reflect.SliceOf(rowType),
		table:             table,
		pk:                cfg.pk,
		keyOption:         keyOption,
		keyUnverified:     cfg.keyUnverified,
		tenant:            cfg.tenant,
		global:            cfg.global,
		deleted:           cfg.deleted,
		pageSize:          cfg.pageSize,
		maxPageSize:       cfg.maxPage,
		maxExpand:         cfg.maxExpandRows,
		estimateThreshold: cfg.estimateThreshold,
		totals:            totals,
		accepted:          slices.Clone(cfg.accepted),
	}
	return r
}

// resolveColumns resolves T's columns from the fields the generator walks,
// and refuses an option naming a column T lacks or a writability tag on a
// column quarry writes itself. It returns the walk, whose fields a list's
// mask names (resolveReads).
func (r *declaration) resolveColumns(cfg resourceConfig) (*core.StructFields, error) {
	walk, err := r.gen.StructFields(r.rowType)
	if err != nil {
		return nil, err
	}
	order, fieldsByColumn, err := resourceColumns(r.gen, walk)
	if err != nil {
		return nil, err
	}
	columns := make(map[string]reflect.Type, len(order))
	for name, f := range fieldsByColumn {
		columns[name] = f.Type()
	}
	err = checkKeyColumns(cfg.pk, columns, r.rowType)
	if err != nil {
		return nil, err
	}
	for _, c := range []struct{ option, column string }{{"tenant", cfg.tenant}, {"deleted", cfg.deleted}} {
		if c.column == "" {
			continue
		}
		_, ok := columns[c.column]
		if !ok {
			err = fmt.Errorf("%s column %q is not a column of %s", c.option, c.column, gowalker.TypeText(r.rowType))
			return nil, err
		}
	}
	err = checkDeletedColumn(cfg, columns[cfg.deleted])
	if err != nil {
		return nil, err
	}
	r.columnOrder = order
	r.columnFields = fieldsByColumn
	r.tableColumns = columns
	err = r.checkWritableColumns(cfg)
	if err != nil {
		return nil, err
	}
	err = r.optionalKeyMembers(cfg.keys)
	if err != nil {
		return nil, err
	}
	return walk, nil
}

// resolveSchemas shapes the generated schemas as the options declare them
// (search mode, CustomizeSchemas), adds the system fields and the key, and
// resolves the column facts the schemas carry: the enums, the tenant
// column's type and the documents' scalars.
func (r *declaration) resolveSchemas(cfg resourceConfig) error {
	err := r.setSearchMode(cfg.search)
	if err != nil {
		return err
	}
	err = r.customizeSchemas(cfg.customize)
	if err != nil {
		err = fmt.Errorf("customizing schemas: %w", err)
		return err
	}
	err = r.checkSearchLanguage()
	if err != nil {
		return err
	}
	r.enums, err = enumColumns(r.gen, r.columnFields)
	if err != nil {
		return err
	}
	r.filterSchema.SystemFields = systemFields(r.table, cfg, r.tableColumns, r.columnFields, r.enums)
	err = checkSystemFields(r.filterSchema.SystemFields)
	if err != nil {
		return err
	}
	r.filterSchema.PrimaryKey = slices.Clone(cfg.pk)
	r.filterSchema.TenantColumn = cfg.tenant
	r.setSearchParam()
	err = r.checkQueryParams(r.filterSchema)
	if err != nil {
		return err
	}
	if cfg.tenant != "" {
		r.tenantColumn, err = newTenantColumn(r.table, cfg.tenant, r.tableColumns[cfg.tenant])
		if err != nil {
			return err
		}
	}
	r.scalars, err = scalarColumns(r.gen, r.columnFields)
	return err
}

// resolveReads resolves the columns a request reads (ReadColumns), those
// it reads through an expression (ReadExpr) and those it may only query by
// (QueryOnlyColumns), what a request may learn of each, and the fields a
// list's mask may name; walk is T's walk (resolveColumns).
func (r *declaration) resolveReads(cfg resourceConfig, walk *core.StructFields) error {
	read, err := readColumns(cfg, r.tableColumns)
	if err != nil {
		return err
	}
	r.readExprs, err = newComputedColumns(r.table, cfg, r.tableColumns, read)
	if err != nil {
		return err
	}
	err = r.readExprs.checkDocuments(r.filterSchema, r.sortSchema)
	if err != nil {
		return err
	}
	err = r.checkComputedPatches()
	if err != nil {
		return err
	}
	err = r.checkIdentityPatches()
	if err != nil {
		return err
	}
	err = r.checkTaggedPairs()
	if err != nil {
		return err
	}
	err = r.checkRequiredWrites()
	if err != nil {
		return err
	}
	for _, name := range r.columnOrder {
		if read == nil || read[name] {
			r.read = append(r.read, name)
		}
	}
	queryOnly, err := queryOnlyColumns(cfg, r.tableColumns, read)
	if err != nil {
		return err
	}
	r.access = columnAccesses(r.tableColumns, read, queryOnly)
	r.maskable, err = maskableFields(r.gen, walk, r.columnFields, r.access)
	if err != nil {
		return err
	}
	err = checkRowMembers(walk.Type())
	return err
}

// resolveStorage resolves the database type each column is stored as
// (sqlTypes) and refuses a read column no row scan can fill.
func (r *declaration) resolveStorage(cfg resourceConfig) error {
	var err error
	r.sqlTypes, err = sqlTypes(cfg, r.tableColumns, r.gen, r.columnFields)
	if err != nil {
		return err
	}
	err = r.checkScannable()
	if err != nil {
		return err
	}
	for _, name := range r.read {
		if r.heldAsText(name) {
			r.textDocuments = append(r.textDocuments, name)
		}
		scans := scansList(r.columnFields[name].Type())
		if scans && r.sqlTypes[name] == "" {
			r.scannedLists = append(r.scannedLists, name)
		}
	}
	return nil
}

// resolveQueryFields refuses a field a request sorts, filters, facets or
// searches by over a column it may not learn (checkUnreadColumns), and a
// relation of a relation tag that correlates on a column the resource
// does not store, or groups related keys by other columns than its key;
// then it gives each relation the fields it correlates by.
func (r *declaration) resolveQueryFields() error {
	err := r.checkUnreadColumns(r.filterSchema.Fields, sortKeys(r.sortSchema), searchFields(r.searchSchema))
	if err != nil {
		return err
	}
	for _, f := range r.filterSchema.Fields {
		if f.Relation == nil || f.RelatedBy != nil {
			continue
		}
		owner := f.Relation.OwnerColumns()
		for _, c := range owner {
			_, ok := r.tableColumns[c]
			if !ok {
				err = fmt.Errorf("relation %q correlates on %q, which is not a column of %s", f.ExternalName, c, gowalker.TypeText(r.rowType))
				return err
			}
			if r.computed(c) {
				err = computedCorrelation(f.ExternalName, c)
				return err
			}
		}
		if (f.Includable || f.Facetable) && !slices.Equal(owner, r.pk) {
			err = fmt.Errorf("relation %q: an include or facet groups related keys by the owner's key (%s), and the relation correlates on %s",
				f.ExternalName, strings.Join(r.pk, ", "), strings.Join(owner, ", "))
			return err
		}
		f.RelatedBy = r.correlationFields(owner)
	}
	return nil
}

// bind is the resource core of d on provider p (Definition.Bind,
// Model.Bind): d copied with schemas of its own, filterSchema among them,
// its node in the tenant graph, the dependencies given checked against
// what d declares, and the checks that need p. A model's relations reach
// across its members' filter schemas, so a model clones them together and
// hands each member its own (filter.CloneSchemas).
func (d *declaration) bind(p *Provider, given bindConfig, filterSchema *filter.ResourceSchema, node *tenantNode) (*resourceCore, error) {
	if p == nil {
		err := fmt.Errorf("quarry: %s: no provider", d.table)
		return nil, err
	}
	tenancy := d.tenancy()
	if p.requireTenancy && tenancy == TenancyNone {
		err := fmt.Errorf("quarry: %s: %w", d.table, ErrTenancyUndeclared)
		return nil, err
	}
	bound, err := d.bindWith(given)
	if err != nil {
		return nil, err
	}
	decl := d.clone(filterSchema)
	if given.clock != nil {
		cfg := *d.cfg
		cfg.Clock = given.clock
		decl.cfg = &cfg
	}
	r := &resourceCore{
		declaration: decl,
		bindings:    bound,
		expansions:  map[string]*expansion{},
		tenantNode:  node,
		doc:         newDocumentCache(),
		provider:    p,
		dialect:     p.dialect,
		exec:        p.db.Writer(),
		reads:       p.db.Reader(),
	}
	err = r.checkSearchSupport()
	if err != nil {
		return nil, err
	}
	r.filterSchema.Computed, err = r.readExprs.resolve(r.dialect)
	if err != nil {
		return nil, err
	}
	r.computedSQL = r.filterSchema.ComputedSQL()
	err = filter.CheckKeys(r.filterSchema, r.dialect)
	if err != nil {
		unsupported := &UnsupportedError{Provider: p.name, Capability: "the key the schema declares"}
		err = fmt.Errorf("quarry: %s: %w: %w", r.table, unsupported, err)
		return nil, err
	}
	err = filter.CheckFacets(r.filterSchema, r.dialect)
	if err != nil {
		unsupported := &UnsupportedError{Provider: p.name, Capability: "the facets the schema declares"}
		err = fmt.Errorf("quarry: %s: %w: %w", r.table, unsupported, err)
		return nil, err
	}
	r.desc = r.descriptor()
	r.scanRules, err = r.rowRules()
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, err
	}
	return r, nil
}

// clone is a copy of d whose schemas are d's cloned, filterSchema the
// filter schema's clone: what a model (its relations) or a bound resource
// (bind's computed columns) changes and d never does. Everything else
// define fixed is shared, read-only.
func (d *declaration) clone(filterSchema *filter.ResourceSchema) declaration {
	c := *d
	c.filterSchema = filterSchema
	c.sortSchema = d.sortSchema.Clone()
	c.searchSchema = d.searchSchema.Clone()
	c.patchSchema = d.patchSchema.Clone()
	c.serverPatchSchema = d.serverPatchSchema.Clone()
	c.createSchema = d.createSchema.Clone()
	return c
}
