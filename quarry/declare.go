package quarry

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/jsonkeys"
	"github.com/ashtonian/pkg/quarry/patch"
)

// CreatedAt names the column that holds when a row was created: a create
// sets it to the resource clock's time (WithClock, given to Bind), and no
// write changes it after. Its field is a timestamp, or a pointer to or
// nullable wrapper of one.
//
// A lifecycle column (CreatedAt, UpdatedAt) is quarry's to write:
// Define refuses one that is not a column of T, that is the key, tenant,
// soft-delete or a computed column, that two lifecycle options name, or
// whose field a client or the server writes (`quarry:"patch"`, `"create"`
// or `"server"`), and a patch path a customized schema adds over one
// (CustomizeSchemas).
func CreatedAt(column string) ResourceOption {
	createdAt := func(c *resourceConfig) {
		c.set("the creation stamp's column", fmt.Sprintf("CreatedAt(%q)", column))
		c.createdAt = column
	}
	return createdAt
}

// UpdatedAt names the column that holds when a row last changed: a create
// sets it, and so does every update that writes a row's columns, to the
// resource clock's time, read once for every row and stamp of the write. An
// update SkipUnchanged leaves a row unchanged keeps its stamp, and one that
// writes no column stamps nothing. A per-call Stamp or StampSQL naming the
// column stamps it instead, for that call: StampSQL("updated_at", "now()")
// stamps the database's clock. Its field is a timestamp, or a pointer to or
// nullable wrapper of one; Define holds it to CreatedAt's rules.
func UpdatedAt(column string) ResourceOption {
	updatedAt := func(c *resourceConfig) {
		c.set("the update stamp's column", fmt.Sprintf("UpdatedAt(%q)", column))
		c.updatedAt = column
	}
	return updatedAt
}

// VersionColumn names the column that counts a row's writes: a create sets
// it to 1, and every write that changes the row, its memberships of
// Writable relations included, moves it one up. An update that writes a
// row's columns moves it as it stamps UpdatedAt (SkipUnchanged leaves an
// unchanged row's), and a membership change that inserts or deletes a pair
// of the row moves it once for the write; a write that does both moves it
// once. A read-modify-write compares it to know the row is as it read it.
// Its field is an integer, never NULL; Define holds it to CreatedAt's
// rules, and an Increment or Stamp naming it is refused.
func VersionColumn(column string) ResourceOption {
	versionColumn := func(c *resourceConfig) {
		c.set("the version column", fmt.Sprintf("VersionColumn(%q)", column))
		c.version = column
	}
	return versionColumn
}

// Tenancy is whose rows a resource holds, as the schema document names it
// (client.Schema.Tenancy), and so what a scope's tenant does to them.
type Tenancy string

const (
	// TenancyTenant: each row is one tenant's, and a request reaches its
	// scope's tenant's rows alone (TenantColumn).
	TenancyTenant Tenancy = "tenant"
	// TenancyGlobal: the rows belong to no tenant, and a request reaches
	// every row; its scope's tenant binds where relations reach tenant
	// columns (Global).
	TenancyGlobal Tenancy = "global"
	// TenancyNone: the resource declares neither, and refuses a scope that
	// names a tenant (ErrTenantUnbound).
	TenancyNone Tenancy = "none"
)

// tenancy is d's Tenancy.
func (d *declaration) tenancy() Tenancy {
	if d.tenant != "" {
		return TenancyTenant
	}
	if d.global {
		return TenancyGlobal
	}
	return TenancyNone
}

// KeySource is where a created row's key comes from, as the schema
// document names it (client.Schema.KeySource).
type KeySource string

const (
	// KeySourceClient: the create body names the key (ClientKeys).
	KeySourceClient KeySource = "client"
	// KeySourceGenerated: quarry asks the resource's KeyGenerator for one
	// (GeneratedKeys).
	KeySourceGenerated KeySource = "generated"
	// KeySourceClientOrGenerated: the create body names the key, or quarry
	// asks the resource's KeyGenerator for the key of a body that names
	// none (ClientOrGeneratedKeys).
	KeySourceClientOrGenerated KeySource = "client_or_generated"
	// KeySourceDatabase: the key columns' database defaults fill it
	// (DatabaseKeys).
	KeySourceDatabase KeySource = "database"
)

// KeyGenerator makes the keys of created rows (GeneratedKeys, and
// ClientOrGeneratedKeys for a body that names none), given to Bind
// (WithKeyGenerator). The application implements it, with the clock
// and entropy it injects, so a test's keys are deterministic: UUIDv7 from
// an injected clock, for example. quarry ships none.
type KeyGenerator interface {
	// NewKey returns a new row's key: a value for each key column but the
	// tenant column, which the scope fills, in key order.
	NewKey(ctx context.Context) (Key, error)
}

// ClientKeys makes a create body carry the row's key, the default: every
// key column but the tenant column, which the scope fills, is a required
// member of the body.
func ClientKeys() ResourceOption {
	clientKeys := func(c *resourceConfig) { c.setKeySource(KeySourceClient) }
	return clientKeys
}

// GeneratedKeys makes the server make each created row's key, and a create
// body naming a key column refused. The KeyGenerator that makes them is a
// dependency, not a fact of the declaration, so Bind takes it
// (WithKeyGenerator) and refuses the definition without one
// (ErrBindOptionMissing).
func GeneratedKeys() ResourceOption {
	generatedKeys := func(c *resourceConfig) { c.setKeySource(KeySourceGenerated) }
	return generatedKeys
}

// ClientOrGeneratedKeys lets a create body name the row's key, as under
// ClientKeys, or leave it to the server, as under GeneratedKeys: every key
// column but the tenant column, which the scope fills, is an optional
// member of the body, which names all of them or none (E2090 naming the
// first it leaves out), and Bind takes the KeyGenerator that makes the key
// of each row whose body names none (WithKeyGenerator), refusing the
// definition without one (ErrBindOptionMissing). A named key a stored row
// holds conflicts as under ClientKeys (ErrConflict), so a client that names
// its key may retry a create (OnConflict on a target that holds the key:
// KeyConflict, or, on a tenant-scoped resource whose key does not hold the
// tenant column, a Unique over the tenant column and the key), and a batch
// may mix rows that name their key with rows that do not.
func ClientOrGeneratedKeys() ResourceOption {
	clientOrGeneratedKeys := func(c *resourceConfig) { c.setKeySource(KeySourceClientOrGenerated) }
	return clientOrGeneratedKeys
}

// DatabaseKeys makes the key columns' database defaults (an identity
// column, gen_random_uuid()) fill each created row's key, read back with
// the row, and a create body naming a key column refused. The catalog check
// (Provider.Check) refuses a key column but the tenant's that the database
// does not fill, as DatabaseDefault's.
func DatabaseKeys() ResourceOption {
	databaseKeys := func(c *resourceConfig) { c.setKeySource(KeySourceDatabase) }
	return databaseKeys
}

// keySource is the key source an option chose; the zero value is
// ClientKeys.
type keySource struct {
	source KeySource
}

// setKeySource declares source, the one key source a resource has.
func (c *resourceConfig) setKeySource(source KeySource) {
	keys := keySource{source: source}
	c.set(valueKeySource, keys.option()+"()")
	c.keys = keys
}

// kind is the source, the zero value's KeySourceClient.
func (k keySource) kind() KeySource {
	if k.source == "" {
		return KeySourceClient
	}
	return k.source
}

// option is the ResourceOption that declares the source.
func (k keySource) option() string {
	source := k.kind()
	switch source {
	case KeySourceGenerated:
		return "GeneratedKeys"
	case KeySourceClientOrGenerated:
		return "ClientOrGeneratedKeys"
	case KeySourceDatabase:
		return "DatabaseKeys"
	}
	return "ClientKeys"
}

// bodyNames reports whether a create body may name the key: under
// ClientKeys, and ClientOrGeneratedKeys.
func (k keySource) bodyNames() bool {
	source := k.kind()
	names := source == KeySourceClient || source == KeySourceClientOrGenerated
	return names
}

// generates reports whether the KeyGenerator makes keys: under
// GeneratedKeys, and ClientOrGeneratedKeys for a body that names none.
func (k keySource) generates() bool {
	source := k.kind()
	generates := source == KeySourceGenerated || source == KeySourceClientOrGenerated
	return generates
}

// bodyColumns are the key columns a create body carries: every key column
// but the tenant column under ClientKeys and ClientOrGeneratedKeys, none
// otherwise.
func (k keySource) bodyColumns(pk []string, tenant string) []string {
	if !k.bodyNames() {
		return nil
	}
	columns := scopedKeyColumns(pk, tenant)
	return columns
}

// optionalKeyMembers makes the key's members optional in the create
// schema under ClientOrGeneratedKeys, where the KeyGenerator makes the key
// of a body that names none, and keeps them (optionalKey). No key field
// is tagged required: a key column takes no writability tag
// (checkWritableColumns), and the required tag needs one.
func (r *declaration) optionalKeyMembers(keys keySource) error {
	source := keys.kind()
	if source != KeySourceClientOrGenerated {
		return nil
	}
	paths := map[string]string{}
	for path, ps := range r.createSchema.Paths() {
		if ps.SQLColumn != "" {
			paths[ps.SQLColumn] = path
		}
	}
	for _, column := range scopedKeyColumns(r.pk, r.tenant) {
		path := paths[column]
		member, ok := pathMember(path)
		if !ok {
			err := fmt.Errorf("ClientOrGeneratedKeys: key column %q is no member of a create body", column)
			return err
		}
		err := r.createSchema.UpdatePath(path, func(p *patch.PathSchema) { p.Required &^= core.WriteCreate })
		if err != nil {
			return err
		}
		r.optionalKey = append(r.optionalKey, member)
	}
	return nil
}

// scopedKeyColumns are the key columns pk but tenant, which the scope
// fills: those a create body or a KeyGenerator gives.
func scopedKeyColumns(pk []string, tenant string) []string {
	var columns []string
	for _, column := range pk {
		if column != tenant {
			columns = append(columns, column)
		}
	}
	return columns
}

// Default fills column with value when a create leaves its member out, on
// every provider alike, and a replace resets an absent optional member to
// it. DefaultOn scopes it to one of the two. value is held to what a server
// patch of the column takes, its type, enum, bounds and document schema
// included (ServerMergePatchMap), and the schema document gives it as the
// member's default in the create and the replace section it applies on.
// The column is a field a client or the server writes (`quarry:"patch"`,
// `"create"` or `"server"`), not required on a write the default applies
// on (its required tag), and has one default (Default, GeneratedDefault or
// DatabaseDefault); Define refuses any other.
func Default(column string, value any, opts ...DefaultOption) ResourceOption {
	def := func(c *resourceConfig) {
		d := columnDefault{column: column, value: value, kind: defaultValue}
		d.scope(opts)
		c.defaults = append(c.defaults, d)
	}
	return def
}

// GeneratedDefault is Default with a value the server computes for each
// row a create fills or a replace resets, such as one derived from the
// request's context. The function that computes it is Bind's
// (WithDefaultFunc), which refuses the definition without one
// (ErrBindOptionMissing). Its value is checked when the write runs, and the
// schema document gives the member no default. Define holds the column to
// Default's rules, DefaultOn's included.
func GeneratedDefault(column string, opts ...DefaultOption) ResourceOption {
	def := func(c *resourceConfig) {
		d := columnDefault{column: column, kind: defaultGenerated}
		d.scope(opts)
		c.defaults = append(c.defaults, d)
	}
	return def
}

// DefaultOption shapes a column's Default or GeneratedDefault.
type DefaultOption func(*columnDefault)

// DefaultOn scopes a column's default to the writes ops lists, as a typed
// document member's default_on tag scopes its default: core.WriteCreate
// fills the column where a create leaves its member out (a create body, a
// batch create, ServerCreateMap, an upsert's insert), and
// core.WriteReplace resets it to the default where a replace body leaves
// its member out. Without DefaultOn the default applies on both. A patch
// writes no row whole, so it leaves no column out for a default to fill:
// Define refuses core.WritePatch, as it refuses a list of no write and a
// second DefaultOn on one default.
func DefaultOn(ops ...core.WriteOperations) DefaultOption {
	on := func(d *columnDefault) {
		var listed core.WriteOperations
		for _, op := range ops {
			listed |= op
		}
		d.on |= listed
		d.scopes++
	}
	return on
}

// scope applies opts to d.
func (d *columnDefault) scope(opts []DefaultOption) {
	for _, opt := range opts {
		opt(d)
	}
}

// DatabaseDefault leaves column, which the resource never writes, to the
// database's default on create, and reads the value back with the row.
// Define refuses a column a client or the server writes, the key (see
// DatabaseKeys), the tenant, soft-delete or a lifecycle column, a computed
// column, and a column with another default. A database default on a column
// the resource writes is never consulted: quarry always sends that column,
// so every provider stores the same row. The catalog check (Provider.Check,
// or the resource's first request) refuses, with a *DeclarationError, a
// column the database does not fill: one with no default of its own or of
// its domain that is no identity, no generated column and not SQLite's
// rowid, where an insert would store NULL or fail on NOT NULL.
func DatabaseDefault(column string) ResourceOption {
	def := func(c *resourceConfig) {
		c.defaults = append(c.defaults, columnDefault{column: column, kind: defaultDatabase})
	}
	return def
}

// filledColumns are the columns of the table a create leaves to the
// database, in field order, each with the option that declares it so: under
// DatabaseKeys the key columns but the tenant's, which the scope fills, and
// each DatabaseDefault column.
func (r *declaration) filledColumns() []backend.FilledColumn {
	databaseKeys := r.writes.keys.kind() == KeySourceDatabase
	var filled []backend.FilledColumn
	for _, column := range r.columnOrder {
		if databaseKeys && column != r.tenant && slices.Contains(r.pk, column) {
			option := r.writes.keys.option() + "()"
			filled = append(filled, backend.FilledColumn{Column: column, Option: option})
			continue
		}
		def, defaulted := r.writes.defaults[column]
		if defaulted && def.kind == defaultDatabase {
			option := fmt.Sprintf("%s(%q)", def.kind.option(), column)
			filled = append(filled, backend.FilledColumn{Column: column, Option: option})
		}
	}
	return filled
}

// defaultKind is which option declared a column's default.
type defaultKind uint8

const (
	defaultValue defaultKind = iota + 1
	defaultGenerated
	defaultDatabase
)

func (k defaultKind) option() string {
	switch k {
	case defaultValue:
		return "Default"
	case defaultGenerated:
		return "GeneratedDefault"
	}
	return "DatabaseDefault"
}

// columnDefault is a column's default: value, the value of the function
// Bind gives the column (bindings.defaultFuncs), or the database's. on are
// the writes a value's or a function's applies on (DefaultOn), and scopes
// how many DefaultOn options listed them. member is the member a body
// names the column by, and document the value as the schema document gives
// it, for a value.
type columnDefault struct {
	column   string
	value    any
	kind     defaultKind
	on       core.WriteOperations
	scopes   int
	member   string
	document json.RawMessage
}

// appliesOn reports whether the default fills its column where op leaves
// its member out: a value's or a function's on the writes DefaultOn
// lists, never the database's, which only an insert consults.
func (d columnDefault) appliesOn(op core.WriteOperations) bool {
	applies := d.kind != defaultDatabase && d.on.Has(op)
	return applies
}

// Unique declares a unique constraint the table holds under name over
// columns, which the application's migrations create: quarry creates no
// constraint. Define refuses a name that is no SQL identifier or that two
// declarations share, no column, a column named twice, and a column that is
// not one of T's or is computed (ReadExpr).
func Unique(name string, columns ...string) ResourceOption {
	unique := func(c *resourceConfig) {
		c.uniques = append(c.uniques, uniqueConstraint{name: name, columns: slices.Clone(columns)})
	}
	return unique
}

// LiveUnique declares a unique constraint, as Unique does, that holds among
// the live rows alone: a soft-deleted row's values of columns are free for
// another row to take, and restoring a row whose values a live row has
// taken since is a conflict. The table holds it as a unique index partial
// on the deleted column being NULL:
//
//	CREATE UNIQUE INDEX widgets_name ON widgets (tenant_id, name) WHERE deleted_at IS NULL;
//
// Define refuses it on a resource without a deleted column (DeletedColumn),
// whose every row is live, and refuses what it refuses of Unique. A foreign
// key cannot reference a partial index, so no relation references it.
func LiveUnique(name string, columns ...string) ResourceOption {
	unique := func(c *resourceConfig) {
		c.uniques = append(c.uniques, uniqueConstraint{name: name, columns: slices.Clone(columns), live: true})
	}
	return unique
}

// uniqueConstraint is a declared unique constraint (Unique, LiveUnique).
type uniqueConstraint struct {
	name    string
	columns []string
	// live is a constraint among the live rows alone (LiveUnique).
	live bool
}

// option is the option that declares u, as an error names it.
func (u uniqueConstraint) option() string {
	if u.live {
		return "LiveUnique"
	}
	return "Unique"
}

// uniqueConstraints are w's unique constraints as a resource's descriptor
// declares them (backend.Resource.Unique), deleted being the resource's
// deleted column, which a live constraint's index is partial on.
func (w writeDeclaration) uniqueConstraints(deleted string) []backend.Unique {
	if len(w.uniques) == 0 {
		return nil
	}
	uniques := make([]backend.Unique, len(w.uniques))
	for i, u := range w.uniques {
		uniques[i] = backend.Unique{Name: u.name, Columns: slices.Clone(u.columns)}
		if u.live {
			uniques[i].LiveOn = deleted
		}
	}
	return uniques
}

// DefaultMaxRows is the most rows a multi-row write reaches when neither
// the resource (WriteLimits) nor the call (WithLimits) bounds it.
const DefaultMaxRows = 500

// DefaultMaxPairs is the most junction rows one write's membership changes
// name when neither the resource (WriteLimits) nor the call (WithLimits)
// bounds them: ten owners at patch.DefaultMaxRelationValues keys each, or
// every row of a DefaultMaxRows batch at 20.
const DefaultMaxPairs = 10000

// Limits bound a multi-row write: a create batch, an update by a filter or
// by keys, and an update batch. Zero takes the default; a negative limit
// is refused.
type Limits struct {
	// MaxRows is the most rows the write reaches: a batch of more, a key
	// target naming more, or a filter matching more is refused with
	// ErrTooManyRows, and nothing is written. Zero is DefaultMaxRows.
	MaxRows int
	// MaxParameters is the most parameters one statement of a batch binds,
	// which chunks it. Zero is the dialect's parameter budget.
	MaxParameters int
	// MaxPairs is the most junction rows the write's relation membership
	// changes name: the rows it writes times the keys its relation
	// operations name, summed over the operations and the relations (a
	// create row's members, an update's patch for each target row). A
	// create or a key target past it is E2098, matching ErrTooManyRows,
	// naming the relation whose changes pass it (details.field), before
	// any statement runs; a filter target holds at most MaxPairs
	// over its patch's keys rows, and one that matches more is refused as
	// one past MaxRows is, before anything is written. A replace's removal
	// of the members it leaves out is not counted: the pairs stored bound
	// it, not the request. Zero is DefaultMaxPairs.
	MaxPairs int
}

// WriteLimits sets the resource's Limits for every multi-row write; a
// call's WithLimits overrides them limit by limit, and a limit neither sets
// takes its default. Define refuses a negative limit.
func WriteLimits(l Limits) ResourceOption {
	writeLimits := func(c *resourceConfig) {
		written := fmt.Sprintf("WriteLimits(Limits{MaxRows: %d, MaxParameters: %d, MaxPairs: %d})", l.MaxRows, l.MaxParameters, l.MaxPairs)
		c.set("the write limits", written)
		c.limits = l
	}
	return writeLimits
}

// check refuses a negative limit, naming what set it.
func (l Limits) check(what string) error {
	if l.MaxRows < 0 || l.MaxParameters < 0 || l.MaxPairs < 0 {
		err := fmt.Errorf("%s: MaxRows %d, MaxParameters %d and MaxPairs %d must not be negative", what, l.MaxRows, l.MaxParameters, l.MaxPairs)
		return err
	}
	return nil
}

// over is l with each limit l leaves zero taken from base.
func (l Limits) over(base Limits) Limits {
	if l.MaxRows == 0 {
		l.MaxRows = base.MaxRows
	}
	if l.MaxParameters == 0 {
		l.MaxParameters = base.MaxParameters
	}
	if l.MaxPairs == 0 {
		l.MaxPairs = base.MaxPairs
	}
	return l
}

// Operations names the verbs the resource serves a client: the schema
// document's operations (client.Schema.Operations), which clients and
// admin interfaces offer. A resource without the option serves every verb
// it can, listed in servedOperations' order. Operations() names none: a
// resource registered for its schema document alone, such as a relation's
// target that no route serves, offers no verb. Define refuses an
// operation the resource does not serve, a write of one declared
// UnverifiedKey among them, and one named twice. Code of the
// application's own is not held to it: the server calls every verb, but
// for a write under UnverifiedKey.
func Operations(ops ...Operation) ResourceOption {
	operations := func(c *resourceConfig) {
		names := make([]string, len(ops))
		for i, op := range ops {
			names[i] = string(op)
		}
		c.set("the served operations", "Operations("+quotedList(names)+")")
		c.operations = slices.Clone(ops)
		c.operationsNamed = true
	}
	return operations
}

// servedOperations are the verbs a resource serves a client, in the order
// the schema document lists them: the reads alone under UnverifiedKey
// (keyUnverified), and restore only for one with a deleted column
// (DeletedColumn), whose rows a delete leaves to restore.
func servedOperations(softDeletes, keyUnverified bool) []Operation {
	ops := []Operation{OperationList, OperationFacets, OperationGet}
	if keyUnverified {
		return ops
	}
	ops = append(ops, OperationCreate, OperationReplace, OperationUpdate, OperationDelete)
	if softDeletes {
		ops = append(ops, OperationRestore)
	}
	return ops
}

// writeDeclaration is how a resource's rows are written: what declareWrites
// checked of the options.
type writeDeclaration struct {
	createdAt, updatedAt, version string
	keys                          keySource
	// defaults are the declared defaults, by column.
	defaults map[string]columnDefault
	uniques  []uniqueConstraint
	// limits are the resource's (WriteLimits), each defaulted where it
	// left one zero: MaxParameters zero is the executor's own budget.
	limits Limits
	// operations are the verbs the resource serves a client.
	operations []Operation
	// document is what the schema document states of the writes.
	document *documentWrites
}

// lifecycleColumns are the lifecycle columns w declares, by column, each
// with the option that named it.
func (w writeDeclaration) lifecycleColumns() map[string]string {
	columns := map[string]string{}
	for _, l := range []struct{ option, column string }{{"CreatedAt", w.createdAt}, {"UpdatedAt", w.updatedAt}, {"VersionColumn", w.version}} {
		if l.column != "" {
			columns[l.column] = l.option
		}
	}
	return columns
}

// declareWrites checks the write declarations of cfg against r: the
// lifecycle columns, the key source, the defaults, the unique constraints,
// the limits and the operations.
func (r *declaration) declareWrites(cfg resourceConfig) (writeDeclaration, error) {
	w := writeDeclaration{createdAt: cfg.createdAt, updatedAt: cfg.updatedAt, version: cfg.version, keys: cfg.keys}
	err := r.checkLifecycleColumns(w)
	if err != nil {
		return writeDeclaration{}, err
	}
	w.defaults, err = r.checkDefaults(cfg.defaults, w)
	if err != nil {
		return writeDeclaration{}, err
	}
	w.uniques, err = r.checkUniques(cfg.uniques)
	if err != nil {
		return writeDeclaration{}, err
	}
	err = cfg.limits.check("WriteLimits")
	if err != nil {
		return writeDeclaration{}, err
	}
	w.limits = cfg.limits.over(Limits{MaxRows: DefaultMaxRows, MaxPairs: DefaultMaxPairs})
	w.operations, err = checkOperations(cfg.operations, cfg.operationsNamed, r.deleted != "", r.keyUnverified)
	if err != nil {
		return writeDeclaration{}, err
	}
	w.document = r.documentWrites(w)
	w.document.members, err = r.documentRules()
	if err != nil {
		return writeDeclaration{}, err
	}
	return w, nil
}

// documentRules are the rules each typed document path's whole writes hold
// its members to, as the schema document publishes them
// (patch.DocumentRulesOf): a create schema path's on create, a patch
// schema path's on replace and on patch. A path whose document holds no
// rule on a write has none for it.
func (r *declaration) documentRules() (map[documentKey]*patch.DocumentValue, error) {
	rules := map[documentKey]*patch.DocumentValue{}
	for _, section := range []struct {
		schema *patch.PatchSchema
		ops    []core.WriteOperations
	}{{r.createSchema, []core.WriteOperations{core.WriteCreate}}, {r.patchSchema, []core.WriteOperations{core.WriteReplace, core.WritePatch}}} {
		for path, ps := range section.schema.Paths() {
			if ps.GoType == nil || ps.Relation != nil {
				continue
			}
			for _, op := range section.ops {
				value, err := patch.DocumentRulesOf(ps.GoType, op)
				if err != nil {
					err = fmt.Errorf("patch path %s: %w", path, err)
					return nil, err
				}
				if value != nil {
					rules[documentKey{path: path, op: op}] = value
				}
			}
		}
	}
	return rules, nil
}

// documentWrites is what the schema document states of w.
func (r *declaration) documentWrites(w writeDeclaration) *documentWrites {
	doc := &documentWrites{
		operations: w.operations, keySource: w.keys.kind(), defaultedColumns: map[string]core.WriteOperations{}, maxRows: w.limits.MaxRows, maxPairs: w.limits.MaxPairs,
		uniques: slices.Clone(w.uniques), tenant: r.tenant,
	}
	for _, d := range w.defaults {
		if d.kind == defaultDatabase {
			continue
		}
		doc.defaultedColumns[d.column] = d.on
		if d.document == nil {
			continue
		}
		if doc.defaults == nil {
			doc.defaults = map[string]memberDefault{}
		}
		doc.defaults[d.member] = memberDefault{document: d.document, on: d.on}
	}
	return doc
}

// checkWritableColumns refuses a writability tag on a column quarry writes
// itself: a key column, whose writability is its key source, the tenant
// column, which the scope fills, the soft-delete column and a lifecycle
// column.
func (r *declaration) checkWritableColumns(cfg resourceConfig) error {
	owners := map[string]string{}
	for _, column := range cfg.pk {
		owners[column] = "key column %q is tagged %s: its key source writes it (ClientKeys, GeneratedKeys, ClientOrGeneratedKeys, DatabaseKeys)"
	}
	if cfg.tenant != "" {
		owners[cfg.tenant] = "tenant column %q is tagged %s: Scope.Tenant writes it"
	}
	if cfg.deleted != "" {
		owners[cfg.deleted] = "deleted column %q is tagged %s: quarry writes it"
	}
	for _, l := range []struct{ option, column string }{{"CreatedAt", cfg.createdAt}, {"UpdatedAt", cfg.updatedAt}, {"VersionColumn", cfg.version}} {
		if l.column != "" {
			owners[l.column] = l.option + " column %q is tagged %s: quarry writes it"
		}
	}
	for _, column := range r.columnOrder {
		format, owned := owners[column]
		if !owned {
			continue
		}
		way := writability(r.columnFields[column].Tags().Quarry)
		if way == "" {
			continue
		}
		err := fmt.Errorf(format, column, way)
		return err
	}
	return nil
}

// writability is the one writability capability caps names, "" for none.
func writability(caps core.Capabilities) core.Capability {
	switch {
	case caps.Patch:
		return core.CapabilityPatch
	case caps.Create:
		return core.CapabilityCreate
	case caps.Server:
		return core.CapabilityServer
	}
	return ""
}

// checkLifecycleColumns refuses lifecycle columns that are not T's, are an
// identity, soft-delete or computed column, share a column or hold the
// wrong type, and a patch path, a customized schema's included, that
// writes one or the soft-delete column.
func (r *declaration) checkLifecycleColumns(w writeDeclaration) error {
	seen := map[string]string{}
	for _, l := range []struct {
		option, column string
		want           core.FieldType
	}{{"CreatedAt", w.createdAt, core.FieldTypeTimestamp}, {"UpdatedAt", w.updatedAt, core.FieldTypeTimestamp}, {"VersionColumn", w.version, core.FieldTypeInt}} {
		if l.column == "" {
			continue
		}
		t, ok := r.tableColumns[l.column]
		if !ok || !core.IsIdentifier(l.column) {
			err := fmt.Errorf("%s column %q is not a column of the resource", l.option, l.column)
			return err
		}
		other, shared := seen[l.column]
		if shared {
			err := fmt.Errorf("%s and %s both name column %q", other, l.option, l.column)
			return err
		}
		seen[l.column] = l.option
		switch {
		case slices.Contains(r.pk, l.column), l.column == r.tenant, l.column == r.deleted:
			err := fmt.Errorf("%s column %q is the key, tenant or deleted column", l.option, l.column)
			return err
		case r.computed(l.column):
			err := fmt.Errorf("%s column %q is computed (ReadExpr): there is no stored column to write", l.option, l.column)
			return err
		}
		info := core.TypeOf(t)
		if info.Type != l.want {
			err := fmt.Errorf("%s column %q is %s, not %s", l.option, l.column, info.Type, l.want)
			return err
		}
		if l.column == w.version && core.IsNullableType(t) {
			err := fmt.Errorf("VersionColumn column %q holds NULL: a version is an integer every row has", l.column)
			return err
		}
	}
	if r.deleted != "" {
		seen[r.deleted] = "DeletedColumn"
	}
	for _, schema := range []*patch.PatchSchema{r.patchSchema, r.serverPatchSchema, r.createSchema} {
		for path, ps := range schema.Paths() {
			option, lifecycle := seen[ps.SQLColumn]
			if lifecycle {
				err := fmt.Errorf("patch path %s writes the %s column %q, which quarry writes", path, option, ps.SQLColumn)
				return err
			}
		}
	}
	return nil
}

// checkDefaults checks each declared default against r and w, and gives a
// value its member and its document form.
func (r *declaration) checkDefaults(decls []columnDefault, w writeDeclaration) (map[string]columnDefault, error) {
	if len(decls) == 0 {
		return nil, nil
	}
	lifecycle := w.lifecycleColumns()
	members := r.serverMembers()
	defaults := make(map[string]columnDefault, len(decls))
	for _, d := range decls {
		option := d.kind.option()
		_, ok := r.tableColumns[d.column]
		if !ok {
			err := fmt.Errorf("%s column %q is not a column of the resource", option, d.column)
			return nil, err
		}
		prev, twice := defaults[d.column]
		if twice {
			err := fmt.Errorf("%s and %s both default column %q", prev.kind.option(), option, d.column)
			return nil, err
		}
		_, lifecycleColumn := lifecycle[d.column]
		switch {
		case slices.Contains(r.pk, d.column), d.column == r.tenant, d.column == r.deleted, lifecycleColumn:
			err := fmt.Errorf("%s column %q is the key, tenant, deleted or a lifecycle column, which quarry writes", option, d.column)
			return nil, err
		case r.computed(d.column):
			err := fmt.Errorf("%s column %q is computed (ReadExpr): there is no stored column to write", option, d.column)
			return nil, err
		}
		member, written := members[d.column]
		var err error
		switch d.kind {
		case defaultDatabase:
			if written {
				err = fmt.Errorf("DatabaseDefault column %q is a field the resource writes, so the database's default is never consulted", d.column)
			}
		default:
			d.on, err = r.checkWrittenDefault(d, written)
			if err == nil && d.kind == defaultValue {
				d.document, err = r.defaultDocument(member, d)
			}
		}
		if err != nil {
			return nil, err
		}
		d.member = member
		defaults[d.column] = d
	}
	return defaults, nil
}

// scoped are the writes d applies on: those its one DefaultOn lists, a
// create's or a replace's, or both without one. A second DefaultOn, a list
// of no write or of one no default fills, and a patch, which writes no row
// whole, are errors.
func (d columnDefault) scoped() (core.WriteOperations, error) {
	option := d.kind.option()
	switch {
	case d.scopes == 0:
		return core.WriteCreate | core.WriteReplace, nil
	case d.scopes > 1:
		err := fmt.Errorf("%s column %q is given DefaultOn %d times; list its writes in one", option, d.column, d.scopes)
		return 0, err
	case d.on == 0:
		err := fmt.Errorf("%s column %q: DefaultOn lists no write; list core.WriteCreate, core.WriteReplace or both", option, d.column)
		return 0, err
	case d.on&^core.AllWriteOperations != 0:
		err := fmt.Errorf("%s column %q: DefaultOn lists %#x, which is no write; list core.WriteCreate, core.WriteReplace or both", option, d.column, uint8(d.on&^core.AllWriteOperations))
		return 0, err
	case d.on.Has(core.WritePatch):
		err := fmt.Errorf("%s column %q: DefaultOn lists patch, but a patch writes no row whole, so it leaves no column out for a default to fill; list core.WriteCreate, core.WriteReplace or both", option, d.column)
		return 0, err
	}
	return d.on, nil
}

// checkWrittenDefault returns the writes d, a Default or a
// GeneratedDefault, applies on (scoped), refusing one on a column no write
// sets from a body or the server (written false), and one a body must
// name on a write the default applies on.
func (r *declaration) checkWrittenDefault(d columnDefault, written bool) (core.WriteOperations, error) {
	option := d.kind.option()
	if !written {
		err := fmt.Errorf("%s column %q is a field no write sets: tag it patch, create or server, or declare DatabaseDefault", option, d.column)
		return 0, err
	}
	on, err := d.scoped()
	if err != nil {
		return 0, err
	}
	f := r.columnFields[d.column]
	both := f.MemberRules().Required & on
	if both != 0 {
		writes := strings.Join(both.Names(), " and ")
		err = fmt.Errorf("%s column %q is required on %s, where a body always names it, so the default never applies there; scope the default to other writes with DefaultOn, or leave %s out of the field's required tag", option, d.column, writes, writes)
		return 0, err
	}
	return on, nil
}

// defaultDocument holds d's value to what a server's create of its column,
// member, takes, written whole as a create writes the default, and returns
// its JSON.
func (r *declaration) defaultDocument(member string, d columnDefault) (json.RawMessage, error) {
	_, err := patch.ParseCreateMembers(map[string]any{member: d.value}, r.serverPatchSchema, r.cfg)
	if err != nil {
		err = fmt.Errorf("Default column %q: %w", d.column, err)
		return nil, err
	}
	doc, err := json.Marshal(d.value)
	if err != nil {
		err = fmt.Errorf("Default column %q: encoding the value: %w", d.column, err)
		return nil, err
	}
	// The schema publishes the original document. A patch may normalize
	// keys that the row scanner would reject in that document.
	if r.sqlTypes[d.column].IsJSON() {
		field := r.columnFields[d.column]
		keys, checkErr := jsonkeys.ValidatorFor(field.Type())
		if checkErr == nil {
			checkErr = keys.Validate(doc)
		}
		if checkErr != nil {
			err = fmt.Errorf("Default column %q: %w", d.column, checkErr)
			return nil, err
		}
	}
	raw := json.RawMessage(doc)
	return raw, nil
}

// serverMembers are the columns the server patch schema writes, each with
// the member a body names it by: every field a client or the server
// writes.
func (r *declaration) serverMembers() map[string]string {
	members := map[string]string{}
	for path, ps := range r.serverPatchSchema.Paths() {
		member, ok := pathMember(path)
		if !ok || ps.SQLColumn == "" {
			continue
		}
		members[ps.SQLColumn] = member
	}
	return members
}

// checkUniques checks the declared unique constraints against r's columns,
// and a live one (LiveUnique) against its deleted column. A violation is
// named by its constraint's columns where the database reports no name
// (SQLite), so no two constraints, the key included, name the same
// columns, live or not.
func (r *declaration) checkUniques(decls []uniqueConstraint) ([]uniqueConstraint, error) {
	names := map[string]bool{}
	covered := map[string]string{}
	keyColumns := slices.Sorted(slices.Values(r.pk))
	covered[strings.Join(keyColumns, ",")] = ""
	for _, u := range decls {
		if !core.IsIdentifier(u.name) {
			err := fmt.Errorf("%s constraint name %q is not a SQL identifier", u.option(), u.name)
			return nil, err
		}
		if names[u.name] {
			err := fmt.Errorf("%s constraint %q is declared twice", u.option(), u.name)
			return nil, err
		}
		names[u.name] = true
		if u.live && r.deleted == "" {
			err := fmt.Errorf("LiveUnique constraint %q: the resource declares no deleted column (DeletedColumn), so every row is live: declare it with Unique", u.name)
			return nil, err
		}
		if len(u.columns) == 0 {
			err := fmt.Errorf("%s constraint %q names no column", u.option(), u.name)
			return nil, err
		}
		seen := map[string]bool{}
		for _, column := range u.columns {
			_, ok := r.tableColumns[column]
			switch {
			case !ok:
				err := fmt.Errorf("%s constraint %q: column %q is not a column of the resource", u.option(), u.name, column)
				return nil, err
			case seen[column]:
				err := fmt.Errorf("%s constraint %q names column %q twice", u.option(), u.name, column)
				return nil, err
			case r.computed(column):
				err := fmt.Errorf("%s constraint %q: column %q is computed (ReadExpr)", u.option(), u.name, column)
				return nil, err
			}
			t := r.storedTypeInfo(column)
			if !core.IsKeyType(t.Type) {
				err := fmt.Errorf("%s constraint %q: column %q holds %s values; a unique constraint's columns hold scalars, which every provider compares alike", u.option(), u.name, column, t.Type)
				return nil, err
			}
			seen[column] = true
		}
		sorted := slices.Sorted(slices.Values(u.columns))
		signature := strings.Join(sorted, ",")
		other, taken := covered[signature]
		switch {
		case taken && other == "":
			err := fmt.Errorf("%s constraint %q names the key's columns, which the key holds unique already", u.option(), u.name)
			return nil, err
		case taken:
			err := fmt.Errorf("Unique constraints %q and %q name the same columns", other, u.name)
			return nil, err
		}
		covered[signature] = u.name
	}
	uniques := slices.Clone(decls)
	return uniques, nil
}

// checkOperations is ops, the verbs Operations named, checked as verbs the
// resource serves (servedOperations), each once; without the option
// (named false) it is every verb the resource serves.
func checkOperations(ops []Operation, named, softDeletes, keyUnverified bool) ([]Operation, error) {
	served := servedOperations(softDeletes, keyUnverified)
	if !named {
		return served, nil
	}
	seen := map[Operation]bool{}
	for _, op := range ops {
		writes := keyUnverified && slices.Contains(servedOperations(softDeletes, false), op) && !slices.Contains(served, op)
		if writes {
			err := fmt.Errorf("Operations: %q writes rows, and UnverifiedKey declares a resource that only reads", op)
			return nil, err
		}
		if !slices.Contains(served, op) {
			err := fmt.Errorf("Operations: the resource serves no %q operation", op)
			return nil, err
		}
		if seen[op] {
			err := fmt.Errorf("Operations: %q is named twice", op)
			return nil, err
		}
		seen[op] = true
	}
	// The document lists them in one order, whatever order they were named.
	listed := slices.DeleteFunc(served, func(op Operation) bool {
		unnamed := !seen[op]
		return unnamed
	})
	return listed, nil
}
