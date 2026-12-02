package quarry

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Definition is a resource's declaration apart from any provider: its
// table, the schemas T's struct tags declare and every ResourceOption. A
// declaration needs no database and holds no dependency, so it can live in
// the resource's package and be checked when the program starts, and a tool
// that reads its schema document (Schema), such as a client generator,
// opens none. Bind builds the resource on a provider, with the
// dependencies the application chooses (BindOption). A definition is
// immutable and safe for concurrent use: each resource bound from it, on
// one provider or on several as tests bind them, holds schemas and
// dependencies of its own, so a relation one declares (Relate) reaches no
// other.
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
// with the dependencies opts give it: the key generator GeneratedKeys
// needs (WithKeyGenerator), the function of each GeneratedDefault column
// (WithDefaultFunc) and the clock (WithClock). It refuses an option d needs
// and is not given (ErrBindOptionMissing), one d does not declare
// (ErrBindOptionUndeclared), and one given twice or given nil. It runs the
// checks that need the provider: a computed column's expression (ReadExpr)
// the dialect refuses, a key or facet the dialect cannot compare, a column
// type it stores as text no row scan decodes, and a declaration that needs
// a capability p lacks (ErrUnsupported): stemmed search (SearchLanguage),
// computed columns, and a column the database fills (DatabaseKeys,
// DatabaseDefault). On a provider whose database holds its tables itself
// (the memory provider), it declares the table there.
func (d *Definition[T]) Bind(p *Provider, opts ...BindOption) (*Resource[T], error) {
	given, err := newBindConfig(opts)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", d.decl.table, err)
		return nil, err
	}
	c, err := d.decl.bind(p, given)
	if err != nil {
		return nil, err
	}
	r := &Resource[T]{resourceCore: *c, applier: d.applier}
	err = r.declare(r.desc)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// Table is the table the definition declares.
func (d *Definition[T]) Table() string { return d.decl.table }

// Schema is the schema document of the resource d declares, as
// RegisterResource serves it for a resource bound from d before Relate
// declares any relation, its revision included. Changing it changes
// nothing d declares.
func (d *Definition[T]) Schema() *SchemaResponse {
	e := declarationEntry(d.decl, d.doc)
	doc := e.document()
	return doc
}

// declaration is everything of a resource that neither T nor a provider
// decides at run time: the schemas, the columns and the options, checked by
// define. A Definition holds one and never changes it; bind copies it into
// each resource it builds, schemas cloned, so the resource's relations
// (Relate) change its copy alone.
type declaration struct {
	// cfg is shared by every parser, so limits, codec and clock apply
	// consistently through the resource API; gen generated the schemas. A
	// definition's has no clock: bind gives each resource a copy holding
	// the one WithClock gave it.
	cfg   *core.ParserConfig
	gen   *core.SchemaGenerator
	codec core.Codec

	filterSchema *filter.ResourceSchema
	sortSchema   *filter.SortSchema
	searchSchema *filter.SearchSchema
	patchSchema  *patch.PatchSchema
	// serverPatchSchema admits the server's own writes: patchSchema's
	// paths, the `quarry:"create"` fields and the `quarry:"server"` fields
	// (ParseServerMergePatch).
	serverPatchSchema *patch.PatchSchema
	// createSchema holds a create body's members: the `quarry:"patch"` and
	// `quarry:"create"` fields, the key columns a client sends (ClientKeys)
	// and the memberships of writable relations.
	createSchema *patch.PatchSchema

	// rowType is T, the type Key reads a row of.
	rowType reflect.Type
	table   string
	// pk are the key columns, in key order.
	pk          []string
	tenant      string
	deleted     string
	pageSize    int
	maxPageSize int
	// maxExpand is the most related rows a page expands (MaxExpandRows).
	maxExpand int
	// estimateThreshold is the estimate below which an estimated total is
	// counted (EstimateThreshold).
	estimateThreshold int64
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
	// access is what a request may learn of each column of T (ReadColumns,
	// QueryOnlyColumns).
	access map[string]columnAccess
	// maskable maps the names a list's field mask may name to their
	// fields' JSON members and columns (maskableFields).
	maskable map[string]maskField
	// readExprs are the computed columns (ReadExpr); nil without any.
	readExprs *computedColumns
	// writes are how the resource's rows are written: the lifecycle
	// columns, the key source, the defaults, the unique constraints, the
	// write limits and the operations it serves.
	writes writeDeclaration
}

// schemaGenerator generates the schemas T's struct tags declare, the
// create schema holding the fields of createKeys, the key columns a create
// body carries (ClientKeys).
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
// and generate generates the schemas T's struct tags declare.
func define(table string, rowType reflect.Type, generate schemaGenerator, opts []ResourceOption) (*declaration, error) {
	cfg := newResourceConfig()
	for _, opt := range opts {
		opt(&cfg)
	}
	if !core.IsIdentifier(table) {
		err := fmt.Errorf("quarry: resource table %q is not a SQL identifier", table)
		return nil, err
	}
	if cfg.pageSize <= 0 || cfg.maxPage < cfg.pageSize {
		err := fmt.Errorf("quarry: %s: page size %d must be positive and at most the maximum %d", table, cfg.pageSize, cfg.maxPage)
		return nil, err
	}
	if cfg.maxExpandRows <= 0 {
		err := fmt.Errorf("quarry: %s: MaxExpandRows %d is not positive", table, cfg.maxExpandRows)
		return nil, err
	}
	if cfg.estimateThreshold < 0 {
		err := fmt.Errorf("quarry: %s: EstimateThreshold %d is negative", table, cfg.estimateThreshold)
		return nil, err
	}
	tableOptions := func(pc *core.ParserConfig) {
		types := make(map[string]core.SQLType, len(cfg.sqlTypes))
		for _, declaration := range cfg.sqlTypes {
			types[declaration.column] = declaration.t
		}
		pc.GeneratorOpts = append(pc.GeneratorOpts, core.WithSQLTableName(table), core.WithColumnTypes(types))
	}
	parserOpts := slices.Concat(cfg.parserOpts, []core.Option{tableOptions})
	r := &declaration{
		rowType:           rowType,
		table:             table,
		pk:                cfg.pk,
		tenant:            cfg.tenant,
		deleted:           cfg.deleted,
		pageSize:          cfg.pageSize,
		maxPageSize:       cfg.maxPage,
		maxExpand:         cfg.maxExpandRows,
		estimateThreshold: cfg.estimateThreshold,
		accepted:          slices.Clone(cfg.accepted),
	}
	createKeys := cfg.keys.bodyColumns(cfg.pk, cfg.tenant)
	err := r.generateSchemas(parserOpts, generate, createKeys)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	walk, err := r.gen.StructFields(rowType)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	order, fieldsByColumn, err := resourceColumns(r.gen, walk)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	columns := make(map[string]reflect.Type, len(order))
	for name, f := range fieldsByColumn {
		columns[name] = f.Type()
	}
	err = checkKeyColumns(cfg.pk, columns, rowType)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	for _, c := range []struct{ option, column string }{{"tenant", cfg.tenant}, {"deleted", cfg.deleted}} {
		if c.column == "" {
			continue
		}
		_, ok := columns[c.column]
		if !ok {
			err = fmt.Errorf("quarry: %s: %s column %q is not a column of %s", table, c.option, c.column, gowalker.TypeText(rowType))
			return nil, err
		}
	}
	err = checkDeletedColumn(cfg, columns[cfg.deleted])
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	r.columnOrder = order
	r.columnFields = fieldsByColumn
	err = r.checkWritableColumns(cfg)
	if err != nil {
		return nil, err
	}
	err = r.setSearchMode(cfg.search)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	err = r.customizeSchemas(cfg.customize)
	if err != nil {
		err = fmt.Errorf("quarry: %s: customizing schemas: %w", table, err)
		return nil, err
	}
	err = r.checkSearchLanguage()
	if err != nil {
		return nil, err
	}
	r.enums, err = enumColumns(r.gen, fieldsByColumn)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	r.filterSchema.SystemFields = systemFields(table, cfg, columns, fieldsByColumn, r.enums)
	err = checkSystemFields(r.filterSchema.SystemFields)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	r.filterSchema.PrimaryKey = slices.Clone(cfg.pk)
	r.setSearchParam()
	err = r.checkQueryParams(r.filterSchema)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	if cfg.tenant != "" {
		r.tenantColumn, err = newTenantColumn(table, cfg.tenant, columns[cfg.tenant])
		if err != nil {
			err = fmt.Errorf("quarry: %s: %w", table, err)
			return nil, err
		}
	}
	r.tableColumns = columns
	r.scalars, err = scalarColumns(r.gen, fieldsByColumn)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}

	read, err := readColumns(table, cfg, columns)
	if err != nil {
		return nil, err
	}
	r.readExprs, err = newComputedColumns(table, cfg, columns, read)
	if err != nil {
		return nil, err
	}
	err = r.readExprs.checkDocuments(r.filterSchema, r.sortSchema)
	if err != nil {
		return nil, err
	}
	err = r.checkComputedPatches()
	if err != nil {
		return nil, err
	}
	err = r.checkIdentityPatches()
	if err != nil {
		return nil, err
	}
	err = r.checkRequiredWrites()
	if err != nil {
		return nil, err
	}
	for _, name := range order {
		if read == nil || read[name] {
			r.read = append(r.read, name)
		}
	}
	queryOnly, err := queryOnlyColumns(table, cfg, columns, read)
	if err != nil {
		return nil, err
	}
	r.access = columnAccesses(columns, read, queryOnly)
	r.maskable, err = maskableFields(r.gen, walk, fieldsByColumn, r.access)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	err = checkRowMembers(walk.Type())
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", table, err)
		return nil, err
	}
	r.sqlTypes, err = sqlTypes(table, cfg, columns)
	if err != nil {
		return nil, err
	}
	// A value type owns its SQL representation unless an explicit
	// declaration stores the value as a JSON document instead.
	for name, typ := range columns {
		implied, ok := core.ImpliedSQLType(core.TypeOf(typ))
		if !ok {
			continue
		}
		_, declared := r.sqlTypes[name]
		if declared {
			continue
		}
		if r.sqlTypes == nil {
			r.sqlTypes = make(map[string]core.SQLType)
		}
		r.sqlTypes[name] = implied
	}
	// A database enum's column declares no ColumnType (core.FieldType
	// refuses one), so its field's storage tag is its declaration.
	for name := range r.enums {
		if r.sqlTypes == nil {
			r.sqlTypes = make(map[string]core.SQLType)
		}
		r.sqlTypes[name] = core.SQLEnum
	}
	err = r.checkScannable()
	if err != nil {
		return nil, err
	}

	err = r.checkUnreadColumns(r.filterSchema.Fields, sortKeys(r.sortSchema), searchFields(r.searchSchema))
	if err != nil {
		return nil, err
	}
	for _, f := range r.filterSchema.Fields {
		if f.Relation != nil && f.RelatedBy == nil {
			owner := f.Relation.OwnerColumns()
			for _, c := range owner {
				_, ok := columns[c]
				if !ok {
					err = fmt.Errorf("quarry: %s: relation %q correlates on %q, which is not a column of %s", table, f.ExternalName, c, gowalker.TypeText(rowType))
					return nil, err
				}
				if r.computed(c) {
					err = computedCorrelation(table, f.ExternalName, c)
					return nil, err
				}
			}
			if (f.Includable || f.Facetable) && !slices.Equal(owner, r.pk) {
				err = fmt.Errorf("quarry: %s: relation %q: an include or facet groups related keys by the owner's key (%s), and the relation correlates on %s",
					table, f.ExternalName, strings.Join(r.pk, ", "), strings.Join(owner, ", "))
				return nil, err
			}
			f.RelatedBy = r.correlationFields(owner)
		}
	}
	r.writes, err = r.declareWrites(cfg)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// bind is the resource core of d on provider p (Definition.Bind): d copied
// with schemas of its own, a tenant graph and an expansion set of its own,
// the dependencies given checked against what d declares, and the checks
// that need p.
func (d *declaration) bind(p *Provider, given bindConfig) (*resourceCore, error) {
	if p == nil {
		err := fmt.Errorf("quarry: %s: no provider", d.table)
		return nil, err
	}
	bound, err := d.bindWith(given)
	if err != nil {
		return nil, err
	}
	decl := d.clone()
	if given.clock != nil {
		cfg := *d.cfg
		cfg.Clock = given.clock
		decl.cfg = &cfg
	}
	r := &resourceCore{
		declaration: decl,
		bindings:    bound,
		expansions:  map[string]*expansion{},
		children:    map[string]RelatedResource{},
		tenantNode:  newTenantNode(d.table, d.tenantColumn),
		doc:         newDocumentCache(),
		provider:    p,
		dialect:     p.dialect,
		exec:        p.db,
		reads:       p.reads,
	}
	err = r.checkSearchSupport()
	if err != nil {
		return nil, err
	}
	if r.readExprs != nil {
		err = p.supports(r.table, backend.ComputedColumns)
		if err != nil {
			return nil, err
		}
	}
	r.filterSchema.Computed, err = r.readExprs.resolve(r.dialect)
	if err != nil {
		return nil, err
	}
	r.computedSQL = r.filterSchema.ComputedSQL()
	if r.dialect != nil {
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
	}
	err = r.writes.checkSupport(p, r.table)
	if err != nil {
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

// clone is a copy of d whose schemas are d's cloned: what a bound
// resource changes (Relate, bind's computed columns) and d never does.
// Everything else define fixed is shared, read-only.
func (d *declaration) clone() declaration {
	c := *d
	c.filterSchema = d.filterSchema.Clone()
	c.sortSchema = d.sortSchema.Clone()
	c.searchSchema = d.searchSchema.Clone()
	c.patchSchema = d.patchSchema.Clone()
	c.serverPatchSchema = d.serverPatchSchema.Clone()
	c.createSchema = d.createSchema.Clone()
	return c
}
