package quarry

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Resource is one table's request grammar and identity on the provider it
// runs on: its key, tenant and soft-delete columns, its page bounds, and
// the filter, sort, search and patch schemas T's struct tags declare. It
// parses list requests (ParseList) and patches (ParsePatch), and runs them
// under a server-decided Scope on its provider's database: a page (List),
// facet counts (Facets) and updates (Update, UpdateBatch). Its builds
// (BuildList, BuildUpdate) compile the same statements for a caller who
// wants the SQL. Build one per type at startup, on the application's
// provider (Definition.Bind, or New); it is safe for concurrent use.
type Resource[T any] struct {
	resourceAPI
	// applier applies either patch schema's patches to a T.
	applier *patch.Applier[T]
}

// resourceAPI is Resource's methods that need no T: its parsers, builders
// and descriptions, each running on the resource's core. Go compiles every
// method in a generic type's method set once for each type argument,
// promoted ones included, so Resource embeds this, whose methods are those
// alone, and holds its core in a field it does not promote: each row type
// compiles a jump to each method here and nothing of the core's own
// methods, which compile once (#545).
type resourceAPI struct {
	core *resourceCore
}

// resourceCore is all of a Resource that does not depend on T, with every
// method that parses, builds, checks, reads or writes without a T in hand:
// it holds a result's rows as a rowSlice, which only Resource's typed
// methods convert to T's. Its declaration is its own copy of the
// definition's (declaration.clone); the rest is what the provider and the
// resource's relations decide. A view (WithPaths, In) is a copy of it.
type resourceCore struct {
	declaration

	// expansions are the Expandable relations, by field name.
	expansions map[string]*expansion
	// tenantNode holds the tenant key, read from every tenant column the
	// resource's relations reach (bindTenant).
	tenantNode *tenantNode
	// bindings are the dependencies Bind gave the resource.
	bindings bindings
	// view marks a WithPaths view or a resource scoped to a transaction
	// (In): a value for one request that shares its base's patch schemas
	// and tenant graph, so it declares no relation and is no relation's
	// target.
	view bool
	// inTx marks a resource scoped to a transaction (In), whose locks last
	// until the transaction ends (ForUpdate).
	inTx bool
	// doc caches the schema document of the resource's schemas
	// (SchemaRegistry.EncodedSchemaForContext).
	doc *documentCache
	// check is the resource's check against its database's catalog
	// (Provider.Check), shared by its views; nil on a provider without
	// one.
	check *resourceCheck

	// provider is the provider the resource was built on, and dialect its
	// dialect; exec runs the resource's requests: the provider's database,
	// or a transaction it joined (In).
	// reads runs its lists, facets and gets: the provider's reader handle,
	// or its database, outside a transaction; exec in one.
	provider *Provider
	dialect  filter.Dialect
	exec     sqlexec.Executor
	reads    sqlexec.Executor
	// desc is the descriptor every request carries (backend.Resource),
	// fixed at construction; a view's holds the view's filter schema.
	desc *backend.Resource
	// computedSQL is each computed column's parenthesized SQL for dialect,
	// by column, fixed at construction.
	computedSQL map[string]string
	// scanRules scan the rows the executor hands back; a provider that
	// reports a result's document columns gets rules built for them
	// (rulesFor).
	scanRules rowRules
}

// setSearchMode sets the search schema's Language to the mode
// SearchSubstring or SearchLanguage chose; nil keeps the generated one.
func (r *declaration) setSearchMode(mode *searchMode) error {
	if mode == nil {
		return nil
	}
	if r.searchSchema == nil {
		err := errors.New("a search mode is set, but no field is searchable")
		return err
	}
	r.searchSchema.Language = mode.language
	return nil
}

// checkSearchLanguage refuses a Language that is no text search
// configuration name.
func (r *declaration) checkSearchLanguage() error {
	if r.searchSchema == nil {
		return nil
	}
	mode := r.searchSchema.Mode()
	if mode != filter.SearchModeLanguage {
		return nil
	}
	err := filter.CheckSearchLanguage(r.searchSchema.Language)
	return err
}

// checkSearchSupport refuses a search the provider cannot run: stemmed full
// text where it has none, refused here rather than approximated by
// substring search.
func (r *resourceCore) checkSearchSupport() error {
	if r.searchSchema == nil {
		return nil
	}
	mode := r.searchSchema.Mode()
	if mode != filter.SearchModeLanguage {
		return nil
	}
	if filter.SearchesLanguage(r.dialect) {
		return nil
	}
	unsupported := &UnsupportedError{Provider: r.provider.name, Capability: "language search"}
	err := fmt.Errorf("quarry: %s: %w", r.table, unsupported)
	return err
}

// customizeSchemas runs fns over the generated schemas and keeps copies of
// the result.
func (r *declaration) customizeSchemas(fns []func(Schemas) error) error {
	if len(fns) == 0 {
		return nil
	}
	s := Schemas{Filter: r.filterSchema, Sort: r.sortSchema, Search: r.searchSchema, Patch: r.patchSchema, ServerPatch: r.serverPatchSchema, Create: r.createSchema}
	for _, fn := range fns {
		if fn == nil {
			err := errors.New("nil schema customization")
			return err
		}
		err := fn(s)
		if err != nil {
			return err
		}
	}
	if len(s.Filter.Computed) > 0 {
		err := errors.New("computed columns are declared with ReadExpr, not on the filter schema")
		return err
	}
	r.filterSchema, r.sortSchema, r.searchSchema = s.Filter.Clone(), s.Sort.Clone(), s.Search.Clone()
	r.patchSchema, r.serverPatchSchema, r.createSchema = s.Patch.Clone(), s.ServerPatch.Clone(), s.Create.Clone()
	return nil
}

// New builds the resource for T stored in table on provider p, for p's
// whole life: Define with the ResourceOptions among opts, then Bind with
// the BindOptions. Identifiers are declared here, never taken from a
// request: table and every column option must be SQL identifiers, and the
// columns must be T's (a `db` tag, or the snake-case field name). What the
// provider's dialect decides is decided here too: a computed column's
// expression (ReadExpr) the dialect refuses, or a column type the dialect
// stores as text no row scan decodes, fails construction.
func New[T any](p *Provider, table string, opts ...Option) (*Resource[T], error) {
	split := splitOptions(opts)
	def, err := Define[T](table, split.declare...)
	if err != nil {
		return nil, err
	}
	r, err := def.Bind(p, split.bind...)
	return r, err
}

// declare hands desc to the provider's database (sqlexec.Database.Bound),
// and makes its tables what the resource's check reads when the provider
// has a catalog (Provider.Check): the last step of building or relating a
// resource, so a refusal leaves nothing declared that the resource does
// not hold.
func (r *resourceCore) declare(desc *backend.Resource) {
	r.provider.db.Bound(desc)
	c := r.provider.catalog
	if c == nil {
		return
	}
	if r.check == nil {
		r.check = &resourceCheck{catalog: c, table: r.table}
	}
	c.declare(r.check, checkSubjectOf(desc))
}

// readColumns is the ReadColumns set, checked to be distinct columns of T
// that include every key column; nil reads every column.
func readColumns(cfg resourceConfig, columns map[string]reflect.Type) (map[string]bool, error) {
	if cfg.read == nil {
		return nil, nil
	}
	read := make(map[string]bool, len(cfg.read))
	for _, name := range cfg.read {
		_, ok := columns[name]
		if !ok {
			err := fmt.Errorf("read column %q is not a column of the resource", name)
			return nil, err
		}
		if read[name] {
			err := fmt.Errorf("read column %q is listed twice", name)
			return nil, err
		}
		read[name] = true
	}
	for _, column := range cfg.pk {
		if !read[column] {
			err := fmt.Errorf("the read columns omit the key column %q", column)
			return nil, err
		}
	}
	return read, nil
}

// queryOnlyColumns is the QueryOnlyColumns set, checked to be distinct
// columns of T that the resource does not read; read nil reads every column.
func queryOnlyColumns(cfg resourceConfig, columns map[string]reflect.Type, read map[string]bool) (map[string]bool, error) {
	if len(cfg.queryOnly) == 0 {
		return nil, nil
	}
	out := make(map[string]bool, len(cfg.queryOnly))
	for _, name := range cfg.queryOnly {
		_, ok := columns[name]
		if !ok {
			err := fmt.Errorf("query-only column %q is not a column of the resource", name)
			return nil, err
		}
		if out[name] {
			err := fmt.Errorf("query-only column %q is listed twice", name)
			return nil, err
		}
		if read == nil || read[name] {
			err := fmt.Errorf("query-only column %q is read; QueryOnlyColumns names columns ReadColumns leaves out", name)
			return nil, err
		}
		out[name] = true
	}
	return out, nil
}

// sortKeys is ss's keys; a nil schema has none.
func sortKeys(ss *filter.SortSchema) map[string]*filter.SortFieldSchema {
	if ss == nil {
		return nil
	}
	return ss.Fields
}

// searchFields is ss's fields; a nil schema has none.
func searchFields(ss *filter.SearchSchema) []filter.SearchField {
	if ss == nil {
		return nil
	}
	return ss.Fields
}

// sqlTypes are the database types the columns are stored as: each one a
// column declares (ColumnType), checked by declaredSQLTypes; the one a
// value type implies where none is declared, since a value type owns its
// SQL representation unless a declaration stores it as a JSON document;
// and the one the storage tag of a column's field declares where the
// column declares none, which g reads (core.SchemaGenerator.FieldType): a
// database enum's (storage:"enum"), whose column declares no ColumnType
// (core.FieldType refuses one), and the JSON type of a document that
// writes itself tagged storage:"jsonb", "json" or "text".
func sqlTypes(cfg resourceConfig, columns map[string]reflect.Type, g *core.SchemaGenerator, fields map[string]*core.Field) (map[string]core.SQLType, error) {
	types, err := declaredSQLTypes(cfg, columns)
	if err != nil {
		return nil, err
	}
	for name, typ := range columns {
		implied, ok := core.ImpliedSQLType(core.TypeOf(typ))
		if !ok {
			continue
		}
		_, declared := types[name]
		if declared {
			continue
		}
		types[name] = implied
	}
	for name, f := range fields {
		_, declared := types[name]
		if declared {
			continue
		}
		info, fieldErr := g.FieldType(f)
		if fieldErr != nil {
			fieldErr = fmt.Errorf("column %s: %w", name, fieldErr)
			return nil, fieldErr
		}
		if info.SQLType != "" {
			types[name] = info.SQLType
		}
	}
	return types, nil
}

// declaredSQLTypes are the types the columns declare (ColumnType), each
// checked against its column's Go representation.
func declaredSQLTypes(cfg resourceConfig, columns map[string]reflect.Type) (map[string]core.SQLType, error) {
	out := make(map[string]core.SQLType, len(cfg.sqlTypes))
	for _, decl := range cfg.sqlTypes {
		name, t := decl.column, decl.t
		ft, ok := columns[name]
		if !ok {
			err := fmt.Errorf("column type for %q, which is not a column of the resource", name)
			return nil, err
		}
		_, dup := out[name]
		if dup {
			err := fmt.Errorf("column %q has its type declared twice", name)
			return nil, err
		}
		if !t.Valid() {
			err := fmt.Errorf("column %q declares type %q, which has no read rule", name, t)
			return nil, err
		}
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		info := core.TypeOf(ft)
		if core.IsValueType(info) && !t.IsJSON() {
			// A value type scans the text its declaration reads.
			err := core.CheckValueStorage(name, info, t)
			if err != nil {
				return nil, err
			}
			out[name] = t
			continue
		}
		switch {
		case t.IsJSON():
			if !jsonRepresentableType(ft) {
				err := fmt.Errorf("column %q declares %s with unsupported JSON type %s", name, t, gowalker.TypeText(ft))
				return nil, err
			}
		case t == core.SQLInt32Array:
			matched := ft.Kind() != reflect.Slice || ft.Elem().Kind() != reflect.Int32
			if matched {
				err := fmt.Errorf("column %q is %s, read into a slice of int32, not %s", name, t, gowalker.TypeText(ft))
				return nil, err
			}
		case t == core.SQLUUIDArray:
			matched := ft.Kind() != reflect.Slice || !core.IsUUIDType(ft.Elem())
			if matched {
				err := fmt.Errorf("column %q is %s, read into a slice of UUIDs, not %s", name, t, gowalker.TypeText(ft))
				return nil, err
			}
		case t.IsArray():
			matched := ft.Kind() != reflect.Slice || ft.Elem().Kind() != reflect.String
			if matched {
				err := fmt.Errorf("column %q is %s, read into a slice of strings, not %s", name, t, gowalker.TypeText(ft))
				return nil, err
			}
		default:
			kind := ft.Kind()
			if kind != reflect.String {
				err := fmt.Errorf("column %q is %s, read into a string, not %s", name, t, gowalker.TypeText(ft))
				return nil, err
			}
		}
		out[name] = t
	}
	return out, nil
}

// Values such as interfaces and nested structs are checked by the JSON encoder
// at the write boundary; construction must not invoke user encoding hooks.
func jsonRepresentableType(t reflect.Type) bool {
	if core.MarshalsJSON(t) {
		return true
	}
	kind := t.Kind()
	switch kind {
	case reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Complex64, reflect.Complex128:
		return false
	default:
		return true
	}
}

// columnAccess is what a request may learn of a column of T. The order
// matters: a capability that needs some access is served by any lower one.
type columnAccess int

const (
	// columnRead is a column the resource reads: responses carry its values.
	columnRead columnAccess = iota
	// columnQueryOnly is an unread column QueryOnlyColumns names: a request
	// learns its values only from which rows match.
	columnQueryOnly
	// columnWithheld is any other unread column.
	columnWithheld
)

// columnAccesses records each column's access, from the read set (nil reads
// every column) and the query-only set.
func columnAccesses(columns map[string]reflect.Type, read, queryOnly map[string]bool) map[string]columnAccess {
	out := make(map[string]columnAccess, len(columns))
	for name := range columns {
		switch {
		case read == nil || read[name]:
			out[name] = columnRead
		case queryOnly[name]:
			out[name] = columnQueryOnly
		default:
			out[name] = columnWithheld
		}
	}
	return out
}

// maskField is a field a list's field mask may name: the JSON member it
// encodes as, and the column it reads, "" for a field with no column.
type maskField struct {
	member string
	column string
}

// maskableFields maps the names a list's field mask may name to their
// fields. The names are T's fields under the field-name tag whose values a
// response can carry: a field whose column the resource reads, or a field
// with no column, which only the service fills (a relation's keys, a
// derived value). A field whose column the resource does not read is zero
// in every response. Under a field-name tag other than json, the member is
// the name encoding/json gives the same struct field, and "" for a field it
// writes no member for.
func maskableFields(gen *core.SchemaGenerator, walk *core.StructFields, byColumn map[string]*core.Field, access map[string]columnAccess) (map[string]maskField, error) {
	member, err := jsonMembers(gen, walk)
	if err != nil {
		return nil, err
	}
	columnOf := make(map[*core.Field]string, len(byColumn))
	for column, f := range byColumn {
		columnOf[f] = column
	}
	out := make(map[string]maskField, walk.Len())
	for f := range walk.Fields() {
		column, isColumn := columnOf[f]
		if f.Hidden() || (isColumn && access[column] != columnRead) {
			continue
		}
		out[f.External()] = maskField{member: member(f), column: column}
	}
	return out, nil
}

// jsonMembers returns the JSON member encoding/json writes a field of walk
// under, "" for none: the field's own name when the field-name tag is json.
func jsonMembers(gen *core.SchemaGenerator, walk *core.StructFields) (func(*core.Field) string, error) {
	fieldNameTag := gen.FieldNameTag()
	if fieldNameTag == core.JSONTagKey {
		external := func(f *core.Field) string {
			external := f.External()
			return external
		}
		return external, nil
	}
	encoded, err := core.JSONFieldsOf(walk.Type())
	if err != nil {
		err = fmt.Errorf("reading the JSON member names of %s: %w", gowalker.TypeText(walk.Type()), err)
		return nil, err
	}
	byRoute := make(map[string]string, encoded.Len())
	for f := range encoded.Fields() {
		byRoute[fmt.Sprint(f.Route())] = f.External()
	}
	member := func(f *core.Field) string {
		member := byRoute[fmt.Sprint(f.Route())]
		return member
	}
	return member, nil
}

// admits refuses a capability over column that needs at least need. A
// computed expression names no column ("") and passes: its SQL is the
// application's own. Any other name must be a column of T, so a field whose
// SQL reads a column T does not declare (`db:"-"`) cannot bypass the read set.
func (r *declaration) admits(column string, need columnAccess) error {
	if column == "" {
		return nil
	}
	got, ok := r.access[column]
	switch {
	case !ok:
		err := fmt.Errorf("%q is not a column of %s", column, r.table)
		return err
	case got <= need:
		return nil
	case need == columnQueryOnly:
		err := fmt.Errorf("%s does not read column %q; QueryOnlyColumns admits a filter or search on it", r.table, column)
		return err
	default:
		err := fmt.Errorf("%s does not read column %q", r.table, column)
		return err
	}
}

// checkUnreadColumns refuses a request capability over a column a request
// may not learn (ReadColumns, QueryOnlyColumns). A cursor carries its sort
// keys' values and a facet's buckets are keyed by its field's values, so
// their columns must be read. A filter or search discloses its column's
// values by inference, which a query-only column admits. Relations are
// checked as NewModel checks them (checkRelation).
func (r *declaration) checkUnreadColumns(fields map[string]*filter.FieldSchema, keys map[string]*filter.SortFieldSchema, search []filter.SearchField) error {
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		err := r.admits(keys[name].RowColumn(), columnRead)
		if err != nil {
			err = fmt.Errorf("sort key %q: %w", name, err)
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		f := fields[name]
		if f.Relation != nil {
			err := r.checkRelation(name, f.Relation, nil, f.Includable || f.Facetable)
			if err != nil {
				return err
			}
			err = r.checkRelationKeys(name, f.Relation, nil)
			if err != nil {
				return err
			}
			continue
		}
		capability, need := "filter field", columnQueryOnly
		if f.Facetable {
			capability, need = "facet", columnRead
		}
		err := r.admits(f.RowColumn(), need)
		if err != nil {
			err = fmt.Errorf("%s %q: %w", capability, name, err)
			return err
		}
	}
	for _, f := range search {
		err := r.admits(f.RowColumn(), columnQueryOnly)
		if err != nil {
			err = fmt.Errorf("search field %q: %w", f.Name, err)
			return err
		}
	}
	return nil
}

// checkRelation refuses a relation over a column a request may not learn: the
// owner's correlation columns and, for a has-many or belongs-to, the
// target's (target is nil for a pair table declared by tag). Includes and
// facets carry the correlation's values, so those columns must be read; a
// filter by the relation discloses them by inference, which a query-only
// column admits.
func (r *declaration) checkRelation(name string, rs *core.RelationSchema, target *declaration, returnsValues bool) error {
	need := columnQueryOnly
	if returnsValues {
		need = columnRead
	}
	for _, c := range rs.OwnerColumns() {
		err := r.admits(c, need)
		if err != nil {
			err = fmt.Errorf("relation %q: %w", name, err)
			return err
		}
	}
	if target != nil && (rs.Kind == core.HasMany || rs.Kind == core.BelongsTo) {
		for _, c := range rs.SourceColumns {
			err := target.admits(c, need)
			if err != nil {
				err = fmt.Errorf("relation %q: %w", name, err)
				return err
			}
		}
	}
	return nil
}

// MustNew is New for declarations that cannot fail but for a
// programming error; it panics on a declaration error.
func MustNew[T any](p *Provider, table string, opts ...Option) *Resource[T] {
	r, err := New[T](p, table, opts...)
	if err != nil {
		panic(err)
	}
	return r
}

// Table is the table the resource reads.
func (a *resourceAPI) Table() string { return a.core.table }

// PrimaryKeyColumns are the key columns, in key order.
func (a *resourceAPI) PrimaryKeyColumns() []string {
	r := a.core
	primaryKeyColumns := slices.Clone(r.pk)
	return primaryKeyColumns
}

// TenantColumnName is the column TenantColumn named, which holds each
// row's tenant; "" for a resource without one (Global, or no tenancy).
func (r *declaration) TenantColumnName() string { return r.tenant }

// DeletedColumnName is the column DeletedColumn named, which a soft delete
// stamps; "" for a resource whose deletes remove rows.
func (r *declaration) DeletedColumnName() string { return r.deleted }

// CreatedAtColumnName is the column CreatedAt named, which a create stamps;
// "" for a resource that keeps no creation stamp.
func (r *declaration) CreatedAtColumnName() string { return r.writes.createdAt }

// UpdatedAtColumnName is the column UpdatedAt named, which every write of a
// row stamps; "" for a resource that keeps no update stamp.
func (r *declaration) UpdatedAtColumnName() string { return r.writes.updatedAt }

// VersionColumnName is the column VersionColumn named, which counts a
// row's writes; "" for a resource that keeps no version.
func (r *declaration) VersionColumnName() string { return r.writes.version }

// TenantColumnName is the column TenantColumn named; "" for a resource
// without one (Definition.TenantColumnName).
func (a *resourceAPI) TenantColumnName() string {
	column := a.core.TenantColumnName()
	return column
}

// DeletedColumnName is the column DeletedColumn named; "" for a resource
// whose deletes remove rows.
func (a *resourceAPI) DeletedColumnName() string {
	column := a.core.DeletedColumnName()
	return column
}

// CreatedAtColumnName is the column CreatedAt named; "" for a resource
// that keeps no creation stamp.
func (a *resourceAPI) CreatedAtColumnName() string {
	column := a.core.CreatedAtColumnName()
	return column
}

// UpdatedAtColumnName is the column UpdatedAt named; "" for a resource
// that keeps no update stamp.
func (a *resourceAPI) UpdatedAtColumnName() string {
	column := a.core.UpdatedAtColumnName()
	return column
}

// VersionColumnName is the column VersionColumn named; "" for a resource
// that keeps no version.
func (a *resourceAPI) VersionColumnName() string {
	column := a.core.VersionColumnName()
	return column
}

// ColumnSQLType returns the SQL type a column is read and written as: its
// declaration (ColumnType); for a value type that declares none, the type
// its Go type implies (core.ImpliedSQLType: a civil date, an interval, an
// array of intervals); or the one its field's storage tag declares
// (core.SQLEnum for storage:"enum", and, for a document that writes
// itself, core.SQLJSONB for storage:"jsonb" and core.SQLJSON for
// storage:"json" or "text"). false means none: the column holds its Go
// type's own representation. The returned value cannot mutate the
// resource's metadata.
func (a *resourceAPI) ColumnSQLType(column string) (core.SQLType, bool) {
	r := a.core
	t, ok := r.sqlTypes[column]
	return t, ok
}

// Columns is the projection every statement over the resource reads: a
// list's page, an update's RETURNING, and a repository's own reads of the
// table (Query). It is T's columns in field order, or the ReadColumns among
// them, table-qualified and quoted for the provider's dialect; a computed
// column (ReadExpr) is read through its expression and a column with a
// declared ColumnType as the dialect reads that type, each under the
// column's own name, so rows scan by name.
func (a *resourceAPI) Columns() []string {
	columns := a.core.columnTerms()
	return columns
}

// columnTerms is the projection (Columns).
func (r *resourceCore) columnTerms() []string {
	d := r.dialect
	out := make([]string, len(r.read))
	for i, name := range r.read {
		stored := d.QuoteIdent(r.table) + "." + d.QuoteIdent(name)
		col := stored
		expr, computed := r.computedSQL[name]
		if computed {
			col = expr
		}
		t, ok := r.sqlTypes[name]
		if ok {
			col = d.ReadColumn(col, t)
		}
		if col != stored {
			col += " AS " + d.QuoteIdent(name)
		}
		out[i] = col
	}
	return out
}

// scalarColumns are the scalar types the storage of each document column
// of fields declares (filter.ScalarStorage).
func scalarColumns(g *core.SchemaGenerator, fields map[string]*core.Field) (map[string]core.TypeInfo, error) {
	scalars := map[string]core.TypeInfo{}
	for name, f := range fields {
		info, err := g.FieldType(f)
		if err != nil {
			err = fmt.Errorf("column %s: %w", name, err)
			return nil, err
		}
		if !core.IsDocument(info.Type) {
			continue
		}
		scalar, err := filter.ScalarStorage(g, f)
		if err != nil {
			err = fmt.Errorf("column %s: %w", name, err)
			return nil, err
		}
		if scalar.Type != "" {
			scalars[name] = scalar
		}
	}
	return scalars, nil
}

// enumColumns are the database enums of the columns of fields, by column:
// those whose fields declare one (core.StorageEnum), each the labels its
// enum tag lists (core.SQLEnum).
func enumColumns(g *core.SchemaGenerator, fields map[string]*core.Field) (map[string]*core.Enum, error) {
	enums := map[string]*core.Enum{}
	for name, f := range fields {
		info, err := g.FieldType(f)
		if err != nil {
			err = fmt.Errorf("column %s: %w", name, err)
			return nil, err
		}
		if info.Enum != nil {
			enums[name] = info.Enum
		}
	}
	return enums, nil
}

// storedTypeInfo is the type of the values column holds: its field's
// (columnTypeInfo), or the scalar its storage declares a document field's
// column holds.
func (r *declaration) storedTypeInfo(column string) core.TypeInfo {
	info := r.columnTypeInfo(column)
	scalar, ok := r.scalars[column]
	if ok {
		scalar.SQLType = info.SQLType
		return scalar
	}
	return info
}

// descriptor is the resource's descriptor (backend.Resource), with its
// projection rendered for the provider's dialect.
func (r *resourceCore) descriptor() *backend.Resource {
	table := make([]backend.Column, len(r.columnOrder))
	for i, name := range r.columnOrder {
		table[i] = backend.Column{Name: name, Type: r.storedTypeInfo(name)}
	}
	terms := r.columnTerms()
	desc := &backend.Resource{
		Table:          r.table,
		Columns:        slices.Clone(r.read),
		Key:            slices.Clone(r.pk),
		KeyOption:      r.keyOption,
		KeyUnverified:  r.keyUnverified,
		KeyTypes:       r.keyColumns().types,
		TableColumns:   table,
		Tenant:         r.tenant,
		Deleted:        r.deleted,
		Schema:         r.filterSchema,
		PatchRelations: r.patchRelations(),
		Computed:       r.readExprs != nil,
		Unique:         r.writes.uniqueConstraints(r.deleted),
		References:     r.references(),
		Filled:         r.filledColumns(),
		SQL:            backend.SQLResource{Projection: strings.Join(terms, ", "), Terms: terms},
	}
	return desc
}

// references are the resource's belongs-to relations, by field name, as
// its descriptor declares them (backend.Reference). A reference holds the
// tenant when both tables are tenant-scoped and the relation's target
// rows are the tenant's (TenantColumn, empty where the server's policy
// decides them).
func (r *resourceCore) references() []backend.Reference {
	var references []backend.Reference
	for _, name := range slices.Sorted(maps.Keys(r.filterSchema.Fields)) {
		rel := r.filterSchema.Fields[name].Relation
		if rel == nil || rel.Kind != core.BelongsTo {
			continue
		}
		reference := backend.Reference{
			Relation: name, Columns: slices.Clone(rel.OwnerKey), Table: rel.JoinTable, Referenced: slices.Clone(rel.SourceColumns),
			Enforced: !rel.Unenforced, Inverse: rel.Inverse,
		}
		if r.tenant != "" {
			reference.Tenant = rel.TenantColumn
		}
		references = append(references, reference)
	}
	return references
}

// patchRelations are the many-to-many relations the resource's patch
// schemas write that its filter schema does not hold, by field name
// (backend.Resource.PatchRelations).
func (r *resourceCore) patchRelations() map[string]*core.RelationSchema {
	var relations map[string]*core.RelationSchema
	for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema} {
		for key, path := range schema.Paths() {
			rel := path.Relation
			if rel == nil || rel.Kind != core.ManyToMany {
				continue
			}
			name := strings.TrimPrefix(key, "/")
			field, filtered := r.filterSchema.Fields[name]
			if filtered && field.Relation != nil {
				continue
			}
			if relations == nil {
				relations = map[string]*core.RelationSchema{}
			}
			relations[name] = rel
		}
	}
	return relations
}

// ColumnNames is the unqualified name of each Columns entry, in the same
// order: the name every row's value scans under.
func (a *resourceAPI) ColumnNames() []string {
	r := a.core
	names := slices.Clone(r.read)
	return names
}

// Key reads the row's key from a model value or a pointer to one.
func (a *resourceAPI) Key(item any) (Key, error) {
	rv := reflect.ValueOf(item)
	key, err := a.core.keyOf(rv)
	return key, err
}

// keyOf is row's key, row being a model value or a pointer to one (Key).
func (r *declaration) keyOf(row reflect.Value) (Key, error) {
	key := make(Key, len(r.pk))
	for i, column := range r.pk {
		v, err := r.columnValue(row, column)
		if err != nil {
			return nil, err
		}
		key[i] = v
	}
	return key, nil
}

// columnValue resolves row pointers before reading the field's struct route.
func (r *declaration) columnValue(rv reflect.Value, column string) (any, error) {
	f, ok := r.columnFields[column]
	if !ok {
		err := fmt.Errorf("quarry: %s has no column %q", r.table, column)
		return nil, err
	}
	if !rv.IsValid() {
		err := fmt.Errorf("quarry: %s: column %s: nil row", r.table, column)
		return nil, err
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			err := fmt.Errorf("quarry: %s: column %s: nil row", r.table, column)
			return nil, err
		}
		rv = rv.Elem()
	}
	model := r.rowType
	for model.Kind() == reflect.Pointer {
		model = model.Elem()
	}
	rvType := rv.Type()
	if rvType != model {
		err := fmt.Errorf("quarry: %s: %s is not %s", r.table, gowalker.TypeText(rv.Type()), gowalker.TypeText(r.rowType))
		return nil, err
	}
	fv, err := f.Value(rv)
	if err != nil {
		err = fmt.Errorf("quarry: %s: column %s: %w", r.table, column, err)
		return nil, err
	}
	columnValue := fv.Interface()
	return columnValue, nil
}

// checkDeletedColumn refuses a deleted column no row can be live under: a
// key column or the tenant column, which a live row always holds, or a
// field that cannot hold NULL, such as a bool soft-delete flag, under which
// every row would be live; and one that is no timestamp, which a delete
// cannot stamp.
func checkDeletedColumn(cfg resourceConfig, t reflect.Type) error {
	switch {
	case cfg.deleted == "":
		return nil
	case slices.Contains(cfg.pk, cfg.deleted):
		err := fmt.Errorf("deleted column %q is a key column", cfg.deleted)
		return err
	case cfg.deleted == cfg.tenant:
		err := fmt.Errorf("deleted column %q is the tenant column", cfg.deleted)
		return err
	case !core.IsNullableType(t):
		err := fmt.Errorf("deleted column %q is %s, which cannot hold NULL: a row is live while the column is NULL, so declare a pointer or a nullable type such as sql.NullTime", cfg.deleted, gowalker.TypeText(t))
		return err
	case core.TypeOf(t).Type != core.FieldTypeTimestamp:
		err := fmt.Errorf("deleted column %q is %s, not a timestamp: a delete stamps it with the instant it deletes the row, so declare *time.Time or sql.NullTime", cfg.deleted, gowalker.TypeText(t))
		return err
	}
	return nil
}

// checkIdentityPatches refuses a patch path, request or server, that writes
// the key or the tenant column. An update's WHERE holds the scope's tenant
// and the row's key, so such a write would move the row out of its tenant
// or away from every relation correlated on its key; a tenant transfer is
// not a patch.
func (r *declaration) checkIdentityPatches() error {
	for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema} {
		if schema == nil {
			continue
		}
		for path, ps := range schema.Paths() {
			err := r.checkIdentityWrite(ps.SQLColumn)
			if err != nil {
				err = fmt.Errorf("patch path %s: %w", path, err)
				return err
			}
		}
	}
	return nil
}

// checkTaggedPairs refuses a relation tag a request patches whose pair
// table holds two of a pair's parts in one column
// (core.RelationSchema.CheckPairs).
func (r *declaration) checkTaggedPairs() error {
	for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema, r.createSchema} {
		if schema == nil {
			continue
		}
		paths := maps.Collect(schema.Paths())
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			rel := paths[path].Relation
			if rel == nil {
				continue
			}
			err := rel.CheckPairs(r.tenant)
			if err != nil {
				err = fmt.Errorf("patch path %s: %w", path, err)
				return err
			}
		}
	}
	return nil
}

// checkRequiredWrites refuses a path of the create schema required on
// create, or of the patch schema required on replace, that no body writes
// (writesWhole): a body must name its member, and naming it is E2091, so
// no create or replace could be written.
func (r *declaration) checkRequiredWrites() error {
	for _, bodies := range []struct {
		schema *patch.PatchSchema
		op     core.WriteOperations
	}{{r.createSchema, core.WriteCreate}, {r.patchSchema, core.WriteReplace}} {
		if bodies.schema == nil {
			continue
		}
		for path, ps := range bodies.schema.Paths() {
			if !ps.Required.Has(bodies.op) || writesWhole(ps) {
				continue
			}
			err := fmt.Errorf("path %s is required on %s, but its operations %v allow no replace, so no %s body can write it", path, bodies.op, ps.AllowedOps, bodies.op)
			return err
		}
	}
	return nil
}

// checkIdentityWrite refuses a write of column when it is the key or the
// tenant column.
func (r *declaration) checkIdentityWrite(column string) error {
	switch {
	case column == "":
		return nil
	case slices.Contains(r.pk, column):
		err := fmt.Errorf("writes the key column %q", column)
		return err
	case column == r.tenant:
		err := fmt.Errorf("writes the tenant column %q", column)
		return err
	}
	return nil
}

// systemFields are the columns policies constrain without the request
// filtering on them: the key, the tenant and the soft-delete column, typed
// from T's fields, in the wire form their fields travel in (a json:",string"
// key's filter operands are JSON strings). A key column takes the operators
// its type orders and compares by (filter.KeyOperators), and is Indexed,
// since a primary key is an index by construction, so a filter on it costs
// as one.
func systemFields(table string, cfg resourceConfig, columns map[string]reflect.Type, byColumn map[string]*core.Field, enums map[string]*core.Enum) map[string]*filter.FieldSchema {
	columnType := func(column string) core.TypeInfo {
		info := core.TypeOf(columns[column])
		info.Enum = enums[column]
		return info
	}
	field := func(column string, ops ...filter.FilterOperator) *filter.FieldSchema {
		info := columnType(column)
		var wire core.Wire
		f, ok := byColumn[column]
		if ok {
			wire = f.Wire()
		}
		field := &filter.FieldSchema{
			ExternalName: column, Table: table, Column: column,
			DataType: info.Type, NumberKind: info.NumberKind, Enum: info.Enum, Wire: wire, AllowedOperators: ops,
		}
		if info.Enum != nil {
			field.EnumValues = info.Enum.Labels()
		}
		return field
	}
	fields := make(map[string]*filter.FieldSchema, len(cfg.pk)+2)
	for _, column := range cfg.pk {
		key := field(column, filter.KeyOperators(columnType(column))...)
		key.Indexed = true
		fields[column] = key
	}
	if cfg.tenant != "" && !slices.Contains(cfg.pk, cfg.tenant) {
		fields[cfg.tenant] = field(cfg.tenant, filter.OpEq, filter.OpIn)
	}
	if cfg.deleted != "" {
		fields[cfg.deleted] = field(cfg.deleted, filter.OpNull, filter.OpNotNull)
	}
	return fields
}

// checkSystemFields holds every system field to its type's operators, as
// schema generation holds a declared field (filter.CheckOperators).
func checkSystemFields(fields map[string]*filter.FieldSchema) error {
	for _, column := range slices.Sorted(maps.Keys(fields)) {
		err := filter.CheckOperators(fields[column])
		if err != nil {
			err = fmt.Errorf("system field %q: %w", column, err)
			return err
		}
	}
	return nil
}

// resourceColumns lists T's columns in field order with the field holding
// each, from the parser's field walk: a field's column tag name, else the
// generator's convention on its name; a column tag of "-" has none. Two
// fields with one column are an error, and so is a column beginning with
// filter.ComputedColumnPrefix in any case: SQLite folds case, and an
// expansion's statement names its computed columns beside the table's.
func resourceColumns(gen *core.SchemaGenerator, walk *core.StructFields) ([]string, map[string]*core.Field, error) {
	var order []string
	byColumn := make(map[string]*core.Field, walk.Len())
	for f := range walk.Fields() {
		col, ok, err := gen.FieldColumn(f)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.GoName(), err)
			return nil, nil, err
		}
		if !ok {
			continue
		}
		prefix := filter.ComputedColumnPrefix
		if len(col) >= len(prefix) && strings.EqualFold(col[:len(prefix)], prefix) {
			err = fmt.Errorf("field %s: column %q begins with %q, which names the columns quarry's statements compute", f.GoName(), col, prefix)
			return nil, nil, err
		}
		prev, dup := byColumn[col]
		if dup {
			err = fmt.Errorf("fields %s and %s are both column %q", prev.GoName(), f.GoName(), col)
			return nil, nil, err
		}
		byColumn[col] = f
		order = append(order, col)
	}
	return order, byColumn, nil
}

// WithPaths returns a view of r for one request with decls declared as JSON
// paths — filterable, and sortable or facetable as each declares — leaving
// r and its other requests unchanged. A tenant's custom fields are declared
// this way; the view parses, lists and updates like r, with r's relations.
// A path into a computed column (ReadExpr) is refused: it reads a stored
// document.
func (r *Resource[T]) WithPaths(decls ...filter.PathDecl) (*Resource[T], error) {
	view, err := r.core.withPaths(decls)
	if err != nil {
		return nil, err
	}
	resource := &Resource[T]{resourceAPI: resourceAPI{core: view}, applier: r.applier}
	return resource, nil
}

// withPaths is the view of r WithPaths returns.
func (r *resourceCore) withPaths(decls []filter.PathDecl) (*resourceCore, error) {
	fs, ss, err := r.pathSchemas(decls)
	if err != nil {
		return nil, err
	}
	view := new(resourceCore)
	*view = *r
	view.filterSchema, view.sortSchema, view.view = fs, ss, true
	view.doc = newDocumentCache()
	desc := *r.desc
	desc.Schema = fs
	view.desc = &desc
	return view, nil
}

// IsViewOf reports whether r is base or a view of it (WithPaths, In): the
// one declaration base was built with, seen as one request sees it.
func (r *Resource[T]) IsViewOf(base *Resource[T]) bool {
	if r == nil || base == nil {
		return false
	}
	// A view shares its base's patch schemas, so the pointer tells base's
	// views from another resource over its table.
	same := r.core.table == base.core.table && r.core.patchSchema == base.core.patchSchema
	return same
}

// pathSchemas are r's filter and sort schemas with decls declared
// (WithPaths).
func (r *resourceCore) pathSchemas(decls []filter.PathDecl) (*filter.ResourceSchema, *filter.SortSchema, error) {
	// A struct document's quoted member (json:",string") is stored as text
	// its path reads as NULL; the bare schema has no Go types to tell.
	for _, d := range decls {
		name, members, _ := strings.Cut(d.Path, ".")
		doc, ok := r.filterSchema.Fields[name]
		if !ok || members == "" {
			continue // filter.ResourceSchema.WithPaths refuses these
		}
		f, ok := r.columnFields[doc.Column]
		if !ok {
			continue
		}
		w, err := r.gen.MemberWire(f.Type(), strings.Split(members, "."))
		if err != nil {
			err = fmt.Errorf("quarry: %s: path %q: %w", r.table, d.Path, err)
			return nil, nil, err
		}
		if w != "" {
			err = fmt.Errorf("quarry: %s: path %q: json:\",string\" stores the member as text, which its path cannot compare; drop the option, or declare the member a string", r.table, d.Path)
			return nil, nil, err
		}
	}
	fs, err := r.filterSchema.WithPaths(decls...)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, nil, err
	}
	err = r.checkQueryParams(fs)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, nil, err
	}
	ss, err := r.sortSchema.WithPaths(r.filterSchema, decls...)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, nil, err
	}
	err = r.readExprs.checkDocuments(fs, ss)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, nil, err
	}
	// The resource's own fields were checked when it was built.
	added := make(map[string]*filter.FieldSchema, len(decls))
	addedKeys := make(map[string]*filter.SortFieldSchema, len(decls))
	for _, d := range decls {
		f, ok := fs.Fields[d.Path]
		if ok {
			added[d.Path] = f
		}
		k, ok := sortKeys(ss)[d.Path]
		if ok {
			addedKeys[d.Path] = k
		}
	}
	err = r.checkUnreadColumns(added, addedKeys, nil)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.table, err)
		return nil, nil, err
	}
	return fs, ss, nil
}

// generateSchemas builds the parser configuration from the resource's
// parser options, its table and the column types it declares, and from it
// the schemas T's struct tags declare (generate), the create schema
// holding the key columns a create body carries.
func (r *declaration) generateSchemas(rc resourceConfig, generate schemaGenerator) error {
	tableOptions := func(pc *core.ParserConfig) {
		types := make(map[string]core.SQLType, len(rc.sqlTypes))
		for _, declaration := range rc.sqlTypes {
			types[declaration.column] = declaration.t
		}
		pc.GeneratorOpts = append(pc.GeneratorOpts, core.WithSQLTableName(r.table), core.WithColumnTypes(types))
	}
	opts := slices.Concat(rc.parserOpts, []core.Option{tableOptions})
	cfg := core.DefaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}
	err := cfg.Validate()
	if err != nil {
		err = fmt.Errorf("parser options: %w", err)
		return err
	}
	if cfg.Clock != nil {
		err = errors.New("parser options set the clock, which is the resource's: give it to Bind (WithClock)")
		return err
	}
	cfg = cfg.Effective()
	gen := core.NewSchemaGenerator(cfg.GeneratorOpts...)
	createKeys := rc.keys.bodyColumns(rc.pk, rc.tenant)
	s, err := generate(gen, createKeys)
	if err != nil {
		return err
	}
	r.filterSchema, r.sortSchema, r.searchSchema = s.Filter, s.Sort, s.Search
	r.patchSchema, r.serverPatchSchema, r.createSchema = s.Patch, s.ServerPatch, s.Create
	r.cfg, r.gen, r.decoder = cfg, gen, cfg.Decoder()
	return nil
}

// generateSchemas generates the filter, sort, search, patch and create
// schemas T's struct tags declare, the create schema holding the fields of
// createKeys too.
func generateSchemas[T any](gen *core.SchemaGenerator, createKeys []string) (Schemas, error) {
	var (
		s   Schemas
		err error
	)
	s.Filter, err = filter.GenerateFilterSchema[T](gen)
	if err != nil {
		err = fmt.Errorf("creating filter schema: %w", err)
		return Schemas{}, err
	}
	s.Patch, err = patch.GeneratePatchSchema[T](gen)
	if err != nil {
		err = fmt.Errorf("creating patch schema: %w", err)
		return Schemas{}, err
	}
	s.ServerPatch, err = patch.GenerateServerPatchSchema[T](gen)
	if err != nil {
		err = fmt.Errorf("creating server patch schema: %w", err)
		return Schemas{}, err
	}
	s.Create, err = patch.GenerateCreateSchema[T](gen, createKeys...)
	if err != nil {
		err = fmt.Errorf("creating create schema: %w", err)
		return Schemas{}, err
	}
	s.Sort, err = filter.GenerateSortSchema[T](gen)
	if err != nil {
		err = fmt.Errorf("generating sort schema: %w", err)
		return Schemas{}, err
	}
	s.Search, err = filter.GenerateSearchSchema[T](gen)
	if err != nil {
		err = fmt.Errorf("creating search schema: %w", err)
		return Schemas{}, err
	}
	return s, nil
}

// FilterSchema returns a copy of the filter schema: changing it changes
// nothing the resource parses. Customize the schemas when the resource is
// built (CustomizeSchemas).
func (a *resourceAPI) FilterSchema() *filter.ResourceSchema {
	r := a.core
	filterSchema := r.filterSchema.Clone()
	return filterSchema
}

// PatchSchema returns a copy of the patch schema; see FilterSchema.
func (a *resourceAPI) PatchSchema() *patch.PatchSchema {
	r := a.core
	patchSchema := r.patchSchema.Clone()
	return patchSchema
}

// ServerPatchSchema returns a copy of the schema of the server's own writes:
// the patch schema's paths and the `quarry:"server"` fields. Build a patch
// against it only for a write the server makes, never from a request.
func (a *resourceAPI) ServerPatchSchema() *patch.PatchSchema {
	r := a.core
	serverPatchSchema := r.serverPatchSchema.Clone()
	return serverPatchSchema
}

// SortSchema returns a copy of the sort schema; see FilterSchema.
func (a *resourceAPI) SortSchema() *filter.SortSchema {
	r := a.core
	sortSchema := r.sortSchema.Clone()
	return sortSchema
}

// SearchSchema returns a copy of the search schema, nil when T has no
// search fields; see FilterSchema.
func (a *resourceAPI) SearchSchema() *filter.SearchSchema {
	r := a.core
	searchSchema := r.searchSchema.Clone()
	return searchSchema
}
