package quarry

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
	"github.com/ashtonian/pkg/quarry/patch"
)

// CreateResult is what Create reports: the rows as the create stored them,
// their keys, defaults and stamps included, in the order of its requests,
// and how many pairs it wrote of their many-to-many relations. A create
// with OnConflict also reports, each in the order of its requests, the
// existing rows of the rows that conflicted: in Updated, those its merge
// changed (MergeExisting), a column or a pair, as it left them, and in
// Existing, those it left as they stood. Its Indexes holds the position
// of each row among the requests, and is nil for a create without
// OnConflict; its RelationRows counts the merge's pairs too.
type CreateResult[T any] struct {
	Created      []T
	Updated      []T
	Existing     []T
	Indexes      *CreateIndexes
	RelationRows int64
}

// Create composes rows under scope s, as BuildCreate does, and inserts them
// in one transaction, or under a savepoint of the one the resource is
// scoped to (In): an error means nothing it wrote is kept, unless
// errors.Is(err, ErrCommitUnknown).
//
// Each row is composed before anything runs: the members its request
// names, then each member it leaves out that has a default (Default, or
// GeneratedDefault's DefaultFunc called with ctx), then the key (the
// request's under ClientKeys, KeyGenerator.NewKey(ctx)'s under
// GeneratedKeys, under ClientOrGeneratedKeys the request's or, for a
// request that names none, KeyGenerator.NewKey(ctx)'s, the database's
// under DatabaseKeys), the tenant from
// s.Tenant, the CreatedAt and UpdatedAt columns at the resource clock's
// time (or a call's Stamp), and NULL for every other column, the
// soft-delete column included. The clock is read once for every row, and
// the DefaultFuncs and the KeyGenerator read that instant from their
// context (WriteTime). A tenant-scoped resource needs s.Tenant
// (ErrTenantRequired), which its tenant column must hold
// (ErrTenantInvalid), and one that declares neither TenantColumn nor
// Global refuses it (ErrTenantUnbound); Governance or IncludeDeleted is
// ErrWriteScope, since
// a create writes its tenant's live rows. A request another resource
// parsed is ErrForeign.
//
// Refused before any statement: more rows than MaxRows (Limits) is E2096,
// which also matches ErrTooManyRows; two rows with one key, or with the
// values of one declared Unique (NULLs distinct), are E2097, its details
// naming both rows. A key or a unique value the table already holds is a
// *ConstraintError matching ErrConflict.
//
// Under a policy (s.Policy), the rows are read back once their pairs are
// written, in the create's transaction, under the floor and the policy a
// list in s reads: a row that read does not return is E2085, naming the
// first, and nothing is kept. A create therefore makes only rows its scope
// then lists, whatever the policy reaches: memberships, raw SQL, relation
// predicates over the pairs the create wrote, columns the database fills.
//
// On a SQL provider the rows go in chunks of at most MaxParameters
// parameters (Limits), each one INSERT … RETURNING: one statement for
// every row on PostgreSQL and CockroachDB, whose chunk binds one document.
// Then each Writable many-to-many relation the rows name targets of
// writes their pairs, one statement for every row's, a target the scope
// may not relate skipped as a membership add skips it, and a resource with
// computed columns (ReadExpr) reads its rows again.
func (r *Resource[T]) Create(ctx context.Context, rows []*CreateRequest, s Scope, opts ...CreateOption) (CreateResult[T], error) {
	created, err := r.core.create(ctx, rows, s, opts)
	if err != nil {
		return CreateResult[T]{}, err
	}
	res := typedCreate[T](created)
	return res, nil
}

// create is Create's result.
func (r *resourceCore) create(ctx context.Context, rows []*CreateRequest, s Scope, opts []CreateOption) (rowsCreate, error) {
	err := r.ready(ctx, s)
	if err != nil {
		return rowsCreate{}, err
	}
	composed, err := r.composeCreate(ctx, rows, s, opts)
	if err != nil {
		return rowsCreate{}, err
	}
	if composed.upsert != nil {
		upserted, upsertErr := r.upsert(ctx, composed, s)
		return upserted, upsertErr
	}
	sink := newCreateSink(r, composed)
	err = r.exec.Insert(ctx, composed.req, sink)
	if err != nil {
		return rowsCreate{}, err
	}
	created, err := sink.result()
	return created, err
}

// rowsCreate is a CreateResult as the core builds it, its rows untyped
// (typedCreate).
type rowsCreate struct {
	created      rowSlice
	updated      rowSlice
	existing     rowSlice
	indexes      *CreateIndexes
	relationRows int64
}

// typedCreate is c as the CreateResult of T its typed entry point
// returns.
func typedCreate[T any](c rowsCreate) CreateResult[T] {
	res := CreateResult[T]{
		Created:      typedRows[T](c.created),
		Updated:      typedRows[T](c.updated),
		Existing:     typedRows[T](c.existing),
		Indexes:      c.indexes,
		RelationRows: c.relationRows,
	}
	return res
}

// CreatePlan is a create compiled for its resource's provider
// (BuildCreate): the statements Create runs, in one transaction.
type CreatePlan struct {
	// Inserts are the INSERT … RETURNING statements of the rows, in the
	// create's order, each returning the resource's Columns of the rows
	// from First, Rows of them. Run them in order.
	Inserts []CreateChunk

	req     backend.InsertRequest
	dialect filter.Dialect
	table   string
}

// CreateChunk is one INSERT of a create's rows: the rows from First, Rows
// of them.
type CreateChunk struct {
	First, Rows int
	Statement
}

// HasRelations reports whether the plan writes pairs of a many-to-many
// relation once its rows are inserted (Relations).
func (p *CreatePlan) HasRelations() bool {
	hasPairs := p.req.HasPairs()
	return hasPairs
}

// Admits reports whether the plan's scope holds a policy, which every row
// must pass: Reread then reads the rows back under it, and a row it does
// not return must refuse the create (E2085) and roll it back.
func (p *CreatePlan) Admits() bool {
	admits := p.req.Admit != nil
	return admits
}

// Relations are the statements that write the pairs of the plan's rows,
// run after Inserts in their transaction: owners are the inserted rows'
// keys, in the create's order, as Inserts returned them, which a
// database-filled key (DatabaseKeys) is known by only then. One statement
// per relation whose rows name a target.
func (p *CreatePlan) Relations(owners []Key) ([]Statement, error) {
	stmts, err := sqlplan.InsertRelations(p.dialect, p.req, owners)
	if err != nil {
		return nil, err
	}
	out := make([]Statement, len(stmts))
	for i, st := range stmts {
		out[i] = Statement{SQL: st.SQL, Args: st.Args}
	}
	return out, nil
}

// Reread is the statement that reads the rows with keys owners again once
// Relations has run. When the plan Admits, it selects the rows the scope's
// floor and policy pass, and a row it does not return is one the policy
// refuses. Otherwise it reads them for a resource whose computed columns
// (ReadExpr) may read the pairs, and is nil when the plan writes no pairs
// or the resource computes no column.
func (p *CreatePlan) Reread(owners []Key) (*Statement, error) {
	stmt, err := sqlplan.RereadInserted(p.dialect, p.req, owners)
	if err != nil || stmt == nil {
		return nil, err
	}
	reread := new(Statement(*stmt))
	return reread, nil
}

// BuildCreate compiles a create of rows under scope s for the resource's
// provider, composed as Create composes it, ctx passed to the resource's
// KeyGenerator and DefaultFuncs: Inserts, then Relations for the inserted
// rows' keys, then Reread, which under a policy (Admits) must return
// every row. The SQL is the provider's dialect's, typed as
// BuildList's is by the catalog the provider's checks have read.
func (a *resourceAPI) BuildCreate(ctx context.Context, rows []*CreateRequest, s Scope, opts ...CreateOption) (*CreatePlan, error) {
	r := a.core
	composed, err := r.composeCreate(ctx, rows, s, opts)
	if err != nil {
		return nil, err
	}
	if composed.upsert != nil {
		err = fmt.Errorf("quarry: %s: BuildCreate: OnConflict composes an insert, a locked read and an update batch, each from the last's rows, which no plan of statements holds: %w", r.table, ErrUnsupported)
		return nil, err
	}
	compiled, err := sqlplan.CompileInsert(r.dialect, composed.req)
	if err != nil {
		return nil, err
	}
	plan := &CreatePlan{req: composed.req, dialect: r.dialect, table: r.table}
	for _, chunk := range compiled.Chunks {
		plan.Inserts = append(plan.Inserts, CreateChunk{First: chunk.First, Rows: chunk.Rows, Statement: Statement(chunk.Statement)})
	}
	return plan, nil
}

// composedCreate is a create composed for the provider's executor: the
// insert, and each row's key identity as the database holds it
// (keyColumns.identity), by which its returned row is told; nil when the
// database fills the keys, whose rows come back in the request's order.
// upsert is the conflict handling of a create with OnConflict, nil for
// none.
type composedCreate struct {
	req    backend.InsertRequest
	ids    []string
	upsert *composedUpsert
}

// subset is the create of the rows at positions alone, in their order:
// an insert of those rows, their pairs and their identities.
func (c composedCreate) subset(positions []int) composedCreate {
	part := c
	part.req.Rows = pick(c.req.Rows, positions)
	part.req.Relations = make([]backend.InsertRelation, len(c.req.Relations))
	for i, rel := range c.req.Relations {
		rel.Targets = pick(rel.Targets, positions)
		part.req.Relations[i] = rel
	}
	if c.ids != nil {
		part.ids = pick(c.ids, positions)
	}
	if c.upsert != nil {
		upsert := *c.upsert
		upsert.identities = pick(c.upsert.identities, positions)
		upsert.values = pick(c.upsert.values, positions)
		if c.upsert.merges != nil {
			upsert.merges = pick(c.upsert.merges, positions)
		}
		part.upsert = &upsert
	}
	return part
}

// pick is the elements of s at positions, in their order.
func pick[E any](s []E, positions []int) []E {
	picked := make([]E, len(positions))
	for i, at := range positions {
		picked[i] = s[at]
	}
	return picked
}

// composeCreate composes rows under s (Create).
func (r *resourceCore) composeCreate(ctx context.Context, rows []*CreateRequest, s Scope, opts []CreateOption) (composedCreate, error) {
	cfg := newCreateConfig(opts)
	limits, err := r.limits(cfg.limits)
	if err != nil {
		return composedCreate{}, err
	}
	if len(rows) > limits.MaxRows {
		err = core.NewError(ECodeTooManyCreateRows, fmt.Sprintf("a create batch holds at most %d rows", limits.MaxRows),
			core.WithIndex(limits.MaxRows), core.WithCause(ErrTooManyRows))
		return composedCreate{}, err
	}
	for i, row := range rows {
		err = r.ownsCreate(row, i)
		if err != nil {
			return composedCreate{}, err
		}
	}
	var target conflictTarget
	if cfg.conflict != nil {
		target, err = r.checkConflict(*cfg.conflict, rows)
		if err != nil {
			return composedCreate{}, err
		}
	}
	now := r.cfg.Now()
	scope, err := r.bindUpdateScope(s, now)
	if err != nil {
		return composedCreate{}, err
	}
	stamps, err := r.createStamps(cfg.stamps, now)
	if err != nil {
		return composedCreate{}, err
	}
	inWrite := withWriteTime(ctx, now)
	columns := r.insertColumns(stamps)
	req := backend.InsertRequest{
		Resource:      r.desc,
		Columns:       columns,
		Rows:          make([][]any, len(rows)),
		RelationScope: scope.relations(),
		MaxParameters: limits.MaxParameters,
		Catalog:       r.provider.typing(),
		KeyConstraint: r.provider.keyConstraint(r.table),
	}
	written := make([]map[string]any, len(rows))
	generated := make([]bool, len(rows))
	relations := newCreateRelations(len(rows))
	for i, row := range rows {
		var values createRow
		values, err = r.createValues(inWrite, row, scope.tenant, stamps)
		if err != nil {
			err = fmt.Errorf("quarry: %s: create row %d: %w", r.table, i, err)
			return composedCreate{}, err
		}
		written[i] = values.columns
		generated[i] = values.generatedKey
		relations.add(i, values)
		req.Rows[i] = make([]any, len(columns))
		for j, column := range columns {
			req.Rows[i][j] = values.columns[column]
		}
	}
	for _, stamp := range stamps {
		if stamp.SQL != "" {
			req.Stamps = append(req.Stamps, stamp)
		}
	}
	err = relations.checkPairs(r.table, limits.MaxPairs)
	if err != nil {
		return composedCreate{}, err
	}
	req.Relations = relations.list
	if !scope.policy.IsEmpty() {
		// A create reads its rows back under the floor and the policy an
		// update selects its targets by, with no target.
		req.Admit, err = r.updateFilter(nil, nil, scope)
		if err != nil {
			return composedCreate{}, err
		}
	}
	ids, err := r.createIdentities(written, generated)
	if err != nil {
		return composedCreate{}, err
	}
	err = r.checkBatchUniques(written)
	if err != nil {
		return composedCreate{}, err
	}
	composed := composedCreate{req: req, ids: ids}
	if cfg.conflict == nil {
		return composed, nil
	}
	composed.upsert, err = r.composeUpsert(target, rows, written, ids, generated, cfg)
	if err != nil {
		return composedCreate{}, err
	}
	composed.req.SkipConflicts = composed.upsert.target.columns
	return composed, nil
}

// newCreateConfig is opts applied in order.
func newCreateConfig(opts []CreateOption) createConfig {
	var cfg createConfig
	for _, opt := range opts {
		opt.applyCreate(&cfg)
	}
	return cfg
}

// ownsCreate refuses row i of a create unless the resource's own parsers
// made it: its body validated by the create schema, its server members by
// the server patch schema.
func (r *resourceCore) ownsCreate(row *CreateRequest, i int) error {
	owned := row != nil && row.body.ParsedFor(r.createSchema)
	if owned && row.server != nil {
		owned = row.server.ParsedFor(r.serverPatchSchema)
	}
	if owned {
		return nil
	}
	err := fmt.Errorf("quarry: %s: create row %d: %w", r.table, i, ErrForeign)
	return err
}

// createStamps are the stamps of a create at now: the declared CreatedAt
// column at now, then the declared UpdatedAt column, at now unless the call
// stamps it, then the call's other stamps (stamps).
func (r *resourceCore) createStamps(calls []callStamp, now time.Time) ([]backend.Stamp, error) {
	var created []backend.Stamp
	createdAt := r.writes.createdAt
	if createdAt != "" {
		created = append(created, backend.Stamp{Column: createdAt, At: now})
	}
	stamps, err := r.stamps(calls, now)
	if err != nil {
		return nil, err
	}
	created = append(created, stamps...)
	return created, nil
}

// insertColumns are the columns a create writes a value of for every row,
// in field order: every column of T but a computed one, one the database
// fills (DatabaseKeys' key columns but the tenant's, DatabaseDefault's),
// and one stamped by an expression the database evaluates (StampSQL).
func (r *resourceCore) insertColumns(stamps []backend.Stamp) []string {
	databaseKeys := r.writes.keys.kind() == KeySourceDatabase
	var columns []string
	for _, column := range r.columnOrder {
		if r.computed(column) {
			continue
		}
		if databaseKeys && column != r.tenant && slices.Contains(r.pk, column) {
			continue
		}
		def, defaulted := r.writes.defaults[column]
		if defaulted && def.kind == defaultDatabase {
			continue
		}
		stamped := slices.ContainsFunc(stamps, func(s backend.Stamp) bool {
			bySQL := s.Column == column && s.SQL != ""
			return bySQL
		})
		if stamped {
			continue
		}
		columns = append(columns, column)
	}
	return columns
}

// createRow is what one row of a create writes: the stored value of each
// column it sets, a column it leaves out NULL, and the targets of each
// relation it names, by field.
type createRow struct {
	columns   map[string]any
	relations map[string]patch.RelationPatchOp
	// named are the relation fields in the order the row's requests name
	// them.
	named []string
	// generatedKey marks a key the KeyGenerator made, not the request.
	generatedKey bool
}

// nullRow is a row that holds NULL in every column, which a create's
// members are applied to.
func nullRow(string) (any, bool) { return nil, true }

// createValues composes row: its members (the body's, then the server's),
// each written whole into a row of NULLs, then the defaults of the columns
// they leave out, then the key, the tenant and the stamps at a time. A
// create writes each member as a replace writes it, so the values are
// stored as an update stores them (patch.ComposedPatch.Apply).
func (r *resourceCore) createValues(ctx context.Context, row *CreateRequest, tenant any, stamps []backend.Stamp) (createRow, error) {
	values := createRow{columns: map[string]any{}, relations: map[string]patch.RelationPatchOp{}}
	for _, p := range []*patch.ParsedPatch{row.body, row.server} {
		if p == nil {
			continue
		}
		err := values.apply(p, r.catalogColumns())
		if err != nil {
			return createRow{}, err
		}
	}
	err := r.applyDefaults(ctx, &values)
	if err != nil {
		return createRow{}, err
	}
	err = r.applyGeneratedKey(ctx, &values)
	if err != nil {
		return createRow{}, err
	}
	if r.tenant != "" {
		var stored driver.Value
		stored, err = core.StorageValue(r.columnTypeInfo(r.tenant), tenant)
		if err != nil {
			err = fmt.Errorf("tenant column %s: %w", r.tenant, err)
			return createRow{}, err
		}
		values.columns[r.tenant] = stored
	}
	for _, stamp := range stamps {
		if stamp.SQL == "" {
			values.columns[stamp.Column] = core.FormatTimestamp(stamp.At)
		}
	}
	version := r.writes.version
	if version != "" {
		var first driver.Value
		first, err = core.StorageValue(r.columnTypeInfo(version), int64(1))
		if err != nil {
			err = fmt.Errorf("version column %s: %w", version, err)
			return createRow{}, err
		}
		values.columns[version] = first
	}
	return values, nil
}

// apply writes p's columns into the row, as the catalog declares them, and
// keeps its relation members' targets.
func (c *createRow) apply(p *patch.ParsedPatch, catalog map[string]core.CatalogColumn) error {
	composed, err := patch.ComposePatch(p, patch.WithCatalogColumns(catalog))
	if err != nil {
		return err
	}
	write, err := composed.Apply(nullRow)
	if err != nil {
		return err
	}
	for i, column := range composed.Columns() {
		c.columns[column] = write.Values[i]
	}
	for _, op := range composed.RelationOps() {
		_, seen := c.relations[op.Field]
		if !seen {
			c.named = append(c.named, op.Field)
		}
		c.relations[op.Field] = op
	}
	return nil
}

// applyDefaults writes the default of each column the row leaves out that
// declares one on create (Default, or GeneratedDefault's DefaultFunc called
// with ctx; DefaultOn), written whole as a server's create member is, so a document is
// stored as its type writes it, as a replace that resets the column stores
// it. A DefaultFunc that fails, or returns a value its field does not take,
// is the server's error, never a request's.
func (r *resourceCore) applyDefaults(ctx context.Context, row *createRow) error {
	members := map[string]any{}
	for _, column := range r.columnOrder {
		def, ok := r.writes.defaults[column]
		if !ok || !def.appliesOn(core.WriteCreate) {
			continue
		}
		_, set := row.columns[column]
		if set {
			continue
		}
		value := def.value
		if def.kind == defaultGenerated {
			var err error
			fn := r.bindings.defaultFuncs[column]
			value, err = fn(ctx)
			if err != nil {
				err = fmt.Errorf("DefaultFunc of column %s: %w", column, err)
				return err
			}
		}
		members[def.member] = value
	}
	if len(members) == 0 {
		return nil
	}
	parsed, err := patch.ParseCreateMembers(members, r.serverPatchSchema, r.cfg)
	if err != nil {
		err = fmt.Errorf("a default is not a value its field takes: %s", err.Error())
		return err
	}
	err = row.apply(parsed, r.catalogColumns())
	return err
}

// applyGeneratedKey writes the row's key the KeyGenerator makes, under
// GeneratedKeys, and under ClientOrGeneratedKeys for a row whose request
// names no key column: the generator's values for the key columns but the
// tenant's, in key order, each held to its column's type
// (core.NormalizeKey).
func (r *resourceCore) applyGeneratedKey(ctx context.Context, row *createRow) error {
	if !r.writes.keys.generates() {
		return nil
	}
	columns := scopedKeyColumns(r.pk, r.tenant)
	named := slices.ContainsFunc(columns, func(column string) bool {
		_, set := row.columns[column]
		return set
	})
	if named {
		return nil
	}
	key, err := r.bindings.keys.NewKey(ctx)
	if err != nil {
		err = fmt.Errorf("KeyGenerator: %w", err)
		return err
	}
	if len(key) != len(columns) {
		err = fmt.Errorf("KeyGenerator returned %d values for the key columns %v", len(key), columns)
		return err
	}
	for i, column := range columns {
		info := r.columnTypeInfo(column)
		var normalized Key
		normalized, err = core.NormalizeKey([]core.TypeInfo{info}, Key{key[i]})
		if err != nil {
			err = fmt.Errorf("KeyGenerator: key column %s: %w", column, err)
			return err
		}
		var stored driver.Value
		stored, err = core.StorageValue(info, normalized[0])
		if err != nil {
			err = fmt.Errorf("KeyGenerator: key column %s: %w", column, err)
			return err
		}
		row.columns[column] = stored
	}
	row.generatedKey = true
	return nil
}

// createRelations are the relations a create's rows name targets of, in
// the order the rows first name them, each with every row's targets.
type createRelations struct {
	rows  int
	list  []backend.InsertRelation
	index map[string]int
}

func newCreateRelations(rows int) *createRelations {
	relations := &createRelations{rows: rows, index: map[string]int{}}
	return relations
}

// checkPairs refuses rows whose relation members name more than max pairs,
// over every row and relation: backend.TooManyPairs, indexed at the row
// and naming the relation whose members pass max.
func (c *createRelations) checkPairs(table string, max int) error {
	pairs := 0
	past := -1
	relation := ""
	for i := range c.rows {
		for _, rel := range c.list {
			pairs += len(rel.Targets[i])
			if past < 0 && pairs > max {
				past, relation = i, rel.Field
			}
		}
	}
	if past < 0 {
		return nil
	}
	err := backend.TooManyPairs(table, relation, pairs, max, core.WithIndex(past))
	return err
}

// add keeps row i's targets of each relation row names.
func (c *createRelations) add(i int, row createRow) {
	for _, field := range row.named {
		op := row.relations[field]
		at, ok := c.index[field]
		if !ok {
			at = len(c.list)
			c.index[field] = at
			c.list = append(c.list, backend.InsertRelation{Field: field, Schema: op.Schema, Targets: make([][]any, c.rows)})
		}
		c.list[at].Targets[i] = op.Values
	}
}

// createIdentities are the rows' key identities as the database holds the
// keys (keyColumns.stored), refusing two rows of one key: E2097 for keys
// the requests name, the server's error when its KeyGenerator gave one of
// them (generated); nil when the database fills the keys.
func (r *resourceCore) createIdentities(rows []map[string]any, generated []bool) ([]string, error) {
	source := r.writes.keys.kind()
	if source == KeySourceDatabase {
		return nil, nil
	}
	kc := r.keyColumns()
	ids := make([]string, len(rows))
	first := make(map[string]int, len(rows))
	for i, row := range rows {
		key := make(Key, len(r.pk))
		for j, column := range r.pk {
			key[j] = row[column]
		}
		normalized, err := kc.requested(key)
		if err == nil {
			normalized, err = kc.stored(r.dialect, normalized)
		}
		if err != nil {
			err = fmt.Errorf("quarry: %s: create row %d key: %w", r.table, i, err)
			return nil, err
		}
		id, err := kc.identity(normalized)
		if err != nil {
			err = fmt.Errorf("quarry: %s: create row %d key: %w", r.table, i, err)
			return nil, err
		}
		earlier, dup := first[id]
		if dup {
			err = r.duplicateKey(earlier, i, generated)
			return nil, err
		}
		first[id] = i
		ids[i] = id
	}
	return ids, nil
}

// duplicateKey is the error of create rows earlier and later sharing a
// key: E2097 when both requests name it, the server's error when its
// KeyGenerator gave either key (generated).
func (r *resourceCore) duplicateKey(earlier, later int, generated []bool) error {
	switch {
	case generated[earlier] && generated[later]:
		err := fmt.Errorf("quarry: %s: KeyGenerator gave create rows %d and %d one key", r.table, earlier, later)
		return err
	case generated[earlier]:
		err := fmt.Errorf("quarry: %s: KeyGenerator gave create row %d the key create row %d names", r.table, earlier, later)
		return err
	case generated[later]:
		err := fmt.Errorf("quarry: %s: KeyGenerator gave create row %d the key create row %d names", r.table, later, earlier)
		return err
	}
	err := duplicateRows(earlier, later, "")
	return err
}

// checkBatchUniques refuses two rows holding the values of one declared
// unique constraint (Unique) with E2097, each value compared in its
// canonical stored form (core.StoredScalarOf); a row holding NULL in one
// of its columns holds none, as NULLs are distinct.
func (r *resourceCore) checkBatchUniques(rows []map[string]any) error {
	for _, u := range r.writes.uniques {
		first := make(map[string]int, len(rows))
		for i, row := range rows {
			id, held, err := r.uniqueIdentity(u, row)
			if err != nil {
				err = fmt.Errorf("quarry: %s: create row %d: %w", r.table, i, err)
				return err
			}
			if !held {
				continue
			}
			earlier, dup := first[id]
			if dup {
				err = duplicateRows(earlier, i, u.name)
				return err
			}
			first[id] = i
		}
	}
	return nil
}

// uniqueIdentity is the identity of row's values of u's columns: their
// canonical texts, encoded as one JSON array; false when one is NULL.
func (r *resourceCore) uniqueIdentity(u uniqueConstraint, row map[string]any) (string, bool, error) {
	texts := make([]string, len(u.columns))
	for i, column := range u.columns {
		info := r.columnTypeInfo(column)
		scalar, present, err := core.StoredScalarOf(info, row[column])
		if err != nil {
			err = fmt.Errorf("unique constraint %s: column %s: %w", u.name, column, err)
			return "", false, err
		}
		if !present {
			return "", false, nil
		}
		texts[i], err = scalar.CanonicalText(info)
		if err != nil {
			err = fmt.Errorf("unique constraint %s: column %s: %w", u.name, column, err)
			return "", false, err
		}
	}
	encoded, err := json.Marshal(texts)
	if err != nil {
		return "", false, err
	}
	identity := string(encoded)
	return identity, true, nil
}

// duplicateRows is E2097 for rows earlier and later of one batch sharing a
// key, or the values of the unique constraint named constraint: its index
// the later row, and its details both rows and the constraint.
func duplicateRows(earlier, later int, constraint string) error {
	shared := "a key"
	opts := []core.ErrorOption{core.WithIndex(later), core.WithDetail(core.DetailRows, []int{earlier, later})}
	if constraint != "" {
		shared = fmt.Sprintf("the values of unique constraint %s", constraint)
		opts = append(opts, core.WithDetail(core.DetailConstraint, constraint))
	}
	err := core.NewError(ECodeDuplicateBatchRows, fmt.Sprintf("rows %d and %d of the batch share %s", earlier, later, shared), opts...)
	return err
}

// createSink keeps a create's rows (backend.InsertSink), each in the
// position of its request: by the order of the parts under DatabaseKeys,
// whose rows the executor hands in the request's order, and by the key
// identity composeCreate gave its request otherwise. An insert that skips
// conflicts (OnConflict) leaves rows out of its parts, so under
// DatabaseKeys its rows are told by their values of the conflict target
// (byTarget), or, for a row holding NULL in one of them, which conflicts
// with none and is never skipped, as the next such row (unheld): a
// database that returns its rows in order returns these in it, and one
// that does not inserts each row by a statement of its own.
type createSink struct {
	r       *resourceCore
	byID    map[string]int
	created rowSlice
	filled  []bool
	reread  []bool
	// skips marks an insert that skips conflicts: a row it did not return
	// is one it skipped, which owns no pairs (backend.InsertSink.Keys).
	skips     bool
	target    conflictTarget
	byTarget  map[string]int
	unheld    []int
	relations int64
}

func newCreateSink(r *resourceCore, c composedCreate) *createSink {
	n := len(c.req.Rows)
	s := &createSink{r: r, created: newRowSlice(r.rowsType, n, n), filled: make([]bool, n), reread: make([]bool, n), skips: c.upsert != nil}
	if c.ids != nil {
		s.byID = make(map[string]int, len(c.ids))
		for i, id := range c.ids {
			s.byID[id] = i
		}
		return s
	}
	if c.upsert == nil {
		return s
	}
	s.target = c.upsert.target
	s.byTarget = make(map[string]int, n)
	for i, id := range c.upsert.identities {
		if id == "" {
			s.unheld = append(s.unheld, i)
			continue
		}
		s.byTarget[id] = i
	}
	return s
}

func (s *createSink) Inserted(first int, rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.created.len()-first)
	if err != nil {
		return err
	}
	for j := range items.len() {
		item := items.at(j)
		at := first + j
		switch {
		case s.byID != nil:
			at, err = s.position(item)
		case s.byTarget != nil:
			at, err = s.targetPosition(item)
		}
		if err != nil {
			return err
		}
		requested := s.created.len()
		if at >= requested || s.filled[at] {
			err = fmt.Errorf("quarry: %s: the insert returned row %d twice or past its %d rows", s.r.table, at, requested)
			return err
		}
		s.created.at(at).Set(item)
		s.filled[at] = true
	}
	return nil
}

// targetPosition is the request item's values of the conflict target
// name (byTarget), or the next request holding NULL in one of them
// (unheld).
func (s *createSink) targetPosition(item reflect.Value) (int, error) {
	id, err := s.r.targetIdentity(s.target, item)
	if err != nil {
		return 0, err
	}
	if id != "" {
		at, ok := s.byTarget[id]
		if !ok {
			err = fmt.Errorf("quarry: %s: the insert returned a row of conflict target values no request names", s.r.table)
			return 0, err
		}
		return at, nil
	}
	if len(s.unheld) == 0 {
		err = fmt.Errorf("quarry: %s: the insert returned more rows holding NULL in conflict target %s than it was asked to write", s.r.table, s.target.name)
		return 0, err
	}
	at := s.unheld[0]
	s.unheld = s.unheld[1:]
	return at, nil
}

// position is the request item's key names (byID).
func (s *createSink) position(item reflect.Value) (int, error) {
	id, err := s.r.rowKey(item)
	if err != nil {
		return 0, err
	}
	at, ok := s.byID[id]
	if !ok {
		err = fmt.Errorf("quarry: %s: the insert returned a row of a key no request names", s.r.table)
		return 0, err
	}
	return at, nil
}

// Keys are the inserted rows' owner keys in the request's order, nil for
// a row an insert that skips conflicts skipped.
func (s *createSink) Keys() ([]core.Key, error) {
	if !s.skips {
		err := s.complete()
		if err != nil {
			return nil, err
		}
	}
	positions := make([]int, 0, s.created.len())
	keys := make([]Key, 0, s.created.len())
	for i, filled := range s.filled {
		if !filled {
			continue
		}
		k, err := s.r.keyOf(s.created.at(i))
		if err != nil {
			return nil, err
		}
		positions = append(positions, i)
		keys = append(keys, k)
	}
	owners, err := s.r.ownerKeys(keys)
	if err != nil {
		return nil, err
	}
	aligned := make([]core.Key, s.created.len())
	for j, at := range positions {
		aligned[at] = owners[j]
	}
	return aligned, nil
}

func (s *createSink) RelationRows(n int64) { s.relations += n }

// Reread replaces each inserted row by its key with the row read again.
func (s *createSink) Reread(rows backend.Rows) error {
	items, err := s.r.scanRowsOver(rows, nil, s.created.len())
	if err != nil {
		return err
	}
	byID := make(map[string]int, s.created.len())
	for i := range s.created.len() {
		if !s.filled[i] {
			continue
		}
		var id string
		id, err = s.r.rowKey(s.created.at(i))
		if err != nil {
			return err
		}
		byID[id] = i
	}
	for j := range items.len() {
		item := items.at(j)
		var id string
		id, err = s.r.rowKey(item)
		if err != nil {
			return err
		}
		at, ok := byID[id]
		if !ok {
			err = fmt.Errorf("quarry: %s: the reread returned a row the insert did not", s.r.table)
			return err
		}
		s.created.at(at).Set(item)
		s.reread[at] = true
	}
	return nil
}

// Admitted refuses a create under a policy unless Reread returned every
// row it inserted: the first it did not is E2085.
func (s *createSink) Admitted() error {
	for i, filled := range s.filled {
		if !filled || s.reread[i] {
			continue
		}
		err := core.NewError(patch.ECodePatchPolicyValue, "the scope's policy does not admit the created row", core.WithIndex(i))
		return err
	}
	return nil
}

func (s *createSink) Reset() {
	s.created.v.Clear()
	clear(s.filled)
	clear(s.reread)
	s.relations = 0
}

// complete refuses an insert that returned fewer rows than it was asked
// to write.
func (s *createSink) complete() error {
	missing := slices.Index(s.filled, false)
	if missing < 0 {
		return nil
	}
	err := fmt.Errorf("quarry: %s: the insert returned no row for create row %d", s.r.table, missing)
	return err
}

func (s *createSink) result() (rowsCreate, error) {
	err := s.complete()
	if err != nil {
		return rowsCreate{}, err
	}
	created := rowsCreate{created: s.created, relationRows: s.relations}
	return created, nil
}
