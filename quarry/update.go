package quarry

import (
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

// Target names the rows an update changes: keys or a filter. The zero
// Target names none, and an update refuses it rather than change every row.
type Target struct {
	err    error
	keys   []Key
	filter *filter.ParsedFilter
}

// ByID targets the row with key id, on a resource whose key is one column
// (ByKey names a key of several).
func ByID(id any) Target {
	target := Target{keys: []Key{{id}}}
	return target
}

// ByIDs targets the rows with these keys, on a resource whose key is one
// column (ByKeys names keys of several).
func ByIDs(ids ...any) Target {
	keys := make([]Key, len(ids))
	for i, id := range ids {
		keys[i] = Key{id}
	}
	target := Target{keys: keys}
	return target
}

// ByKey targets the row with key k, a value per key column in key order.
func ByKey(k Key) Target {
	target := Target{keys: []Key{slices.Clone(k)}}
	return target
}

// ByKeys targets the rows with these keys, each a value per key column in
// key order.
func ByKeys(ks ...Key) Target {
	keys := make([]Key, len(ks))
	for i, k := range ks {
		keys[i] = slices.Clone(k)
	}
	target := Target{keys: keys}
	return target
}

// ByFilter targets the rows a filter matches.
func ByFilter(f *filter.ParsedFilter) Target {
	target := Target{filter: f}
	return target
}

func (t Target) empty() bool {
	if len(t.keys) > 0 {
		return false
	}
	ast := t.filter.AST()
	empty := ast == nil || ast.Root == nil
	return empty
}

// bound is the filter a target of no keys selects its rows by, and limits'
// MaxRows, the most of them it may hold; neither for a target of keys,
// which writeTarget bounds itself.
func (t Target) bound(limits Limits) (*filter.FilterAST, int) {
	if len(t.keys) > 0 {
		return nil, 0
	}
	ast := t.filter.AST()
	return ast, limits.MaxRows
}

// UpdatePlan is a patch compiled for its resource's provider
// (BuildUpdate): the statements Update runs, in one transaction.
//
// Current or Lock, whichever the plan has, is its first statement: it
// locks the targets, and its rows decide them. Conflict and Owner are
// rendered for the keys of the rows it returned (Conflict, Owner) and
// reach no other row. Under READ COMMITTED each statement reads its own
// snapshot, so a row another transaction restores, or writes to match the
// target, after the first statement ran is not the update's: the
// statements that follow would otherwise lock it after rows of higher
// keys, outside the key order that keeps two updates from deadlocking,
// and write a row a judge (ReplacePlan.Judge) never saw.
type UpdatePlan struct {
	// Current, set when SkipUnchanged, a patch's precondition or a judged
	// replace guards Owner's UPDATE, selects every target row the scope
	// admits, as it stands, and locks it (filter.Dialect.RowLock): Owner's
	// WHERE without the change predicate and the patch's precondition. It
	// runs first, then Conflict, then Owner, in one transaction: its lock
	// holds every target while the others judge them, so Owner and Current
	// split one set of rows. The rows it returns whose keys Owner's do not
	// include are the ones the patch left unchanged
	// (UpdateResult.Unchanged); neither returning a row means the target
	// is not found. Nil when Owner returns every target row.
	Current *Statement
	// Lock, set when Owner's UPDATE can write several target rows, or a
	// filter target is bounded (MaxRows), and no Current reads them first,
	// locks every target row the scope admits, in key order on a dialect
	// with row locks, and returns its key columns in key order: the keys
	// Owner is rendered for. It runs before Owner, in one transaction: an
	// UPDATE locks rows in the order its plan reads them, and two updates of
	// overlapping rows whose plans read them in opposite orders would each
	// hold a row the other waits for (40P01).
	Lock *Statement
	// Writes reports whether the plan changes anything: a column Owner
	// assigns, or a relation membership. False for an empty patch, whose
	// Owner is a scoped read.
	Writes bool
	// Assigns reports an Owner that is an UPDATE: the rows it returns are
	// the ones the update wrote (UpdateResult.Changed). An Owner that is a
	// SELECT, of a patch that changes relations alone or nothing, returns
	// the targets as they stand, unchanged unless Relations moves their
	// memberships (Touch).
	Assigns bool
	// MaxRows is the most rows a ByFilter target may hold (Limits), zero
	// for a target of keys, which BuildUpdate bounds itself. Current or
	// Lock, whichever the plan has, and an Owner that is a SELECT read at
	// most one row more: a caller that runs the plan refuses the update
	// when one reads more than MaxRows, before Owner writes, and rolls
	// back.
	MaxRows int

	// compiled is the plan as internal/sqlplan compiled it, which judges
	// Conflict's operations and holds the relation changes.
	compiled *sqlplan.Update
	table    string
	// operation is the operation the update's stages are reported under
	// (backend.UpdateRequest.Op): a soft delete's is OperationDelete.
	operation Operation
	// computed reports a resource with computed columns, whose rows an
	// update of relations reads again (Describe).
	computed bool
	// touches reports a patch of relations whose touch writes a stamp or a
	// counter of the rows whose memberships it moves (Describe).
	touches bool
	// req and dialect are what the statements rendered once Owner's rows
	// are known (Relations, Touch, Reread) are compiled from, and
	// ownerKeys normalizes their keys as the executor's sink does.
	req       backend.UpdateRequest
	dialect   filter.Dialect
	ownerKeys func([]Key) ([]core.Key, error)
}

// Owner is the statement that returns the target rows' Columns as the
// update leaves them: an UPDATE … RETURNING when the patch writes a
// column; a SELECT that locks the rows (filter.Dialect.RowLock) when it
// changes relations alone; a plain SELECT — a scoped read — when it
// changes nothing. It matches only rows the scope admits. Under
// SkipUnchanged the UPDATE returns only the rows it changed. It runs before
// the relation statements, so a computed column (ReadExpr) over a
// relation's pairs reads them as they were; Update reads the rows again
// once the pairs have changed.
//
// locked are the keys (Key) of the rows the plan's first statement
// returned, Current's or Lock's, and Owner reaches those rows alone; nil
// when none returned a row, as the update then writes nothing. A plan with
// neither takes no keys and refuses them.
func (p *UpdatePlan) Owner(locked []Key) (*Statement, error) {
	stmt, err := p.bound(p.compiled.Owner, locked)
	return stmt, err
}

// Conflict, set when the patch writes members of a JSON document (an add,
// replace or remove below a field), selects the index of the first
// operation RFC 6902 cannot apply to a row of locked, Current's rows: a
// member a replace or a remove names that is missing, or an object an add
// sets a member of that is not there (patch.Precondition). It returns at
// most one row; a row is the update's failure, that operation's E2077,
// whatever Owner, whose WHERE holds the same precondition, did, so the
// caller rolls back. Nil without such a member or without locked rows.
func (p *UpdatePlan) Conflict(locked []Key) (*Statement, error) {
	if p.compiled.Conflict == nil {
		return nil, nil
	}
	stmt, err := p.bound(*p.compiled.Conflict, locked)
	return stmt, err
}

// HasConflict reports whether the plan judges a patch of document members
// (Conflict).
func (p *UpdatePlan) HasConflict() bool {
	hasConflict := p.compiled.Conflict != nil
	return hasConflict
}

// bound is b rendered for the plan's locked keys (sqlplan.Bound.For):
// nil for a Keyed statement without them, which writes nothing.
func (p *UpdatePlan) bound(b sqlplan.Bound, locked []Key) (*Statement, error) {
	stmt, err := boundStatement(b, locked, p.ownerKeys)
	return stmt, err
}

// boundStatement is b rendered for locked, normalized by normalize: nil for
// a statement Keyed to locked rows when there are none. Both name the
// write's table in their refusals.
func boundStatement(b sqlplan.Bound, locked []Key, normalize func([]Key) ([]core.Key, error)) (*Statement, error) {
	if b.Keyed() && len(locked) == 0 {
		return nil, nil
	}
	keys, err := normalize(locked)
	if err != nil {
		return nil, err
	}
	rendered, err := b.For(keys)
	if err != nil {
		return nil, err
	}
	stmt := new(Statement(rendered))
	return stmt, nil
}

// conflictError is the failure of an update whose Conflict statement
// returned op: that operation's E2077, as ApplyValidatedPatch reports an
// operation that does not apply.
func (p *UpdatePlan) conflictError(op int64) error {
	err := p.compiled.ConflictError(op)
	return err
}

// HasRelations reports whether the patch changes relation memberships,
// which Update changes after Owner, in the same transaction (Relations).
func (p *UpdatePlan) HasRelations() bool {
	hasRelations := p.compiled != nil && p.compiled.HasRelations()
	return hasRelations
}

// Relations are the statements that change the patch's relation
// memberships of owners, run after Owner in its transaction. owners are
// the keys (Key) of the rows Owner returned and, when the plan has
// Current, of the rows Current returned that Owner did not, changed then
// unchanged: never the requested keys, which may name a row the scope
// does not admit. Each statement's affected rows are the junction rows it
// deleted or inserted (UpdateResult.RelationRows). None when the patch
// changes no relation (HasRelations) or there are no owners. Render each
// unchanged row's statements apart from the others', so their affected
// rows say whether its memberships moved: a row whose did was written
// after all (UpdateResult.Changed), and Touch writes it.
func (p *UpdatePlan) Relations(owners []Key) ([]Statement, error) {
	if !p.HasRelations() || len(owners) == 0 {
		return nil, nil
	}
	keys, err := p.ownerKeys(owners)
	if err != nil {
		return nil, err
	}
	rendered, err := sqlplan.Relations(p.dialect, p.req, p.compiled, keys)
	if err != nil {
		return nil, err
	}
	stmts := make([]Statement, len(rendered))
	for i, st := range rendered {
		stmts[i] = Statement{SQL: st.SQL, Args: st.Args}
	}
	return stmts, nil
}

// Touch is the statement that writes owners, RETURNING Columns, run once
// Relations has: owners are the keys of the unchanged rows whose
// memberships Relations moved, which the update changed after all
// (UpdateResult.Changed). A membership is part of the row a read answers,
// so its change writes the row as a write of its columns does: the
// UpdatedAt stamp past the row's own (update stamps), the version one up,
// and the call's stamps and increments. Nil when the update stamps and
// counts nothing, or there are no owners: the rows are changed all the
// same, as Owner or Current returned them.
func (p *UpdatePlan) Touch(owners []Key) (*Statement, error) {
	if !p.touches || len(owners) == 0 {
		return nil, nil
	}
	keys, err := p.ownerKeys(owners)
	if err != nil {
		return nil, err
	}
	touch, err := sqlplan.Touch(p.dialect, p.req, p.compiled, keys)
	if err != nil || touch == nil {
		return nil, err
	}
	stmt := new(Statement(*touch))
	return stmt, nil
}

// Reread is the statement that reads the rows of owners again once
// Relations and Touch have run, as Columns, its rows replacing the ones
// Owner, Current and Touch returned, in no particular order: a computed
// column (ReadExpr) may read the pairs Relations changed, which Owner read
// before. Read the changed rows and the unchanged apart, to keep them
// apart. The rows are held to the update's tenant alone: Owner has
// decided which rows the update writes. Nil when the patch changes no
// relation, the resource computes no column, or there are no owners.
func (p *UpdatePlan) Reread(owners []Key) (*Statement, error) {
	if !p.HasRelations() || len(owners) == 0 {
		return nil, nil
	}
	keys, err := p.ownerKeys(owners)
	if err != nil {
		return nil, err
	}
	reread, err := sqlplan.Reread(p.dialect, p.req, p.compiled, keys)
	if err != nil || reread == nil {
		return nil, err
	}
	stmt := new(Statement(*reread))
	return stmt, nil
}

// BuildUpdate compiles a patch into the statement that applies it to target
// under scope s: the patch's SET clause, then a WHERE of the floor a list in
// s reads (the tenant, live rows only, s.Policy) and the target, then
// RETURNING the resource's Columns; SkipUnchanged also ANDs the patch's
// change predicate into the WHERE. A patch that writes members of a JSON document ANDs in the
// precondition RFC 6902 sets those operations as well, and is planned with
// Current and Conflict, so a target row it does not apply to fails the
// update, as ApplyValidatedPatch fails it, rather than being skipped. A
// tenant-scoped resource needs s.Tenant (ErrTenantRequired), which
// every tenant column it reaches must hold (ErrTenantInvalid), and one
// that declares neither TenantColumn nor Global refuses it
// (ErrTenantUnbound); a patch or a
// ByFilter filter the resource did not parse is ErrForeign; a zero Target
// is ErrNoTarget, and a key the key columns cannot hold ErrKeyInvalid;
// Governance or IncludeDeleted is ErrWriteScope. Update runs the plan;
// the SQL is the provider's dialect's, typed as BuildList's is by the
// catalog the provider's checks have read, and refused as BuildList is
// with ErrCatalogUnchecked on CockroachDB before Provider.Check has read
// the resource's tables; a provider that compiles no SQL refuses it
// (ErrUnsupported).
func (a *resourceAPI) BuildUpdate(p patch.Input, target Target, s Scope, opts ...UpdateOption) (*UpdatePlan, error) {
	r := a.core
	err := r.provider.supports(r.table, backend.SQLBuilders)
	if err != nil {
		return nil, err
	}
	now := r.cfg.Now()
	req, err := r.composeUpdate(p, target, s, opts, now)
	if err != nil {
		return nil, err
	}
	compiled, err := sqlplan.CompileUpdate(r.dialect, req)
	if err != nil {
		return nil, err
	}
	plan := r.updatePlan(compiled, req)
	return plan, nil
}

// updatePlan is compiled, req compiled, as BuildUpdate describes it.
func (r *resourceCore) updatePlan(compiled *sqlplan.Update, req backend.UpdateRequest) *UpdatePlan {
	plan := &UpdatePlan{
		Current:   (*Statement)(compiled.Current),
		Lock:      (*Statement)(compiled.Lock),
		Writes:    compiled.Writes,
		Assigns:   compiled.Assigns,
		MaxRows:   compiled.MaxRows,
		compiled:  compiled,
		table:     r.table,
		operation: req.Op(),
		computed:  req.Resource.Computed,
		touches:   compiled.Touches(),
		req:       req,
		dialect:   r.dialect,
		ownerKeys: r.ownerKeys,
	}
	return plan
}

// composeUpdate composes p for target under scope s at now, the write's
// reading of the resource clock (BuildUpdate), as the provider's executor
// runs it: the target's keys as the key columns hold them, the WHERE's
// filter (updateFilter), the scope its relations are reached under, the
// options, and the catalog its statements are typed by (composeList).
func (r *resourceCore) composeUpdate(body patch.Input, target Target, s Scope, opts []UpdateOption, now time.Time) (backend.UpdateRequest, error) {
	p, err := patch.Prepare(body, r.patchSchema, r.cfg)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	err = r.ownsPatch(p, "patch")
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	cfg := newUpdateConfig(opts)
	limits, err := r.writeTarget(target, cfg.limits)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	keys, err := r.targetKeys(target.keys)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	scope, err := r.bindUpdateScope(s, now)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	options, err := r.updateOptions(cfg, scope.now)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	targetFilter, maxRows := target.bound(limits)
	req, err := r.composeUpdateOf(p, keys, targetFilter, maxRows, scope, options)
	return req, err
}

// writeTarget is the limits of a write of target under the call's call
// limits (WithLimits, over the resource's WriteLimits), refusing a filter
// the resource did not parse (ErrForeign), the zero Target (ErrNoTarget)
// and a target naming more keys than MaxRows (ErrTooManyRows).
func (r *resourceCore) writeTarget(target Target, call Limits) (Limits, error) {
	if target.err != nil {
		return Limits{}, target.err
	}
	if target.filter != nil && !target.filter.ParsedFor(r.filterSchema) {
		err := fmt.Errorf("quarry: %s: target filter: %w", r.table, ErrForeign)
		return Limits{}, err
	}
	if target.empty() {
		err := fmt.Errorf("quarry: %s: %w", r.table, ErrNoTarget)
		return Limits{}, err
	}
	limits, err := r.limits(call)
	if err != nil {
		return Limits{}, err
	}
	if len(target.keys) > limits.MaxRows {
		err = fmt.Errorf("quarry: %s: the target names %d keys, more than %d: %w", r.table, len(target.keys), limits.MaxRows, ErrTooManyRows)
		return Limits{}, err
	}
	return limits, nil
}

// composeUpdateOf is the update of p, with options, over the rows of keys,
// or of targetFilter bounded at maxRows, under scope: the WHERE's filter
// (updateFilter), the scope its relations are reached under, and the
// catalog its statements are typed by (composeList).
func (r *resourceCore) composeUpdateOf(p *patch.ParsedPatch, keys []Key, targetFilter *filter.FilterAST, maxRows int, scope updateScope, options backend.UpdateOptions) (backend.UpdateRequest, error) {
	where, err := r.updateFilter(keys, targetFilter, scope)
	if err != nil {
		return backend.UpdateRequest{}, err
	}
	req := backend.UpdateRequest{Resource: r.desc, Where: where, Keys: keys, Relations: scope.relations(), Patch: p, Options: options, MaxRows: maxRows, Catalog: r.provider.typing()}
	return req, nil
}

// UpdateResult is what Update and UpdateBatch report: the target rows the
// scope admits, as the update left them, split by whether it wrote them,
// and how many junction rows its membership changes touched. No row in
// either means the target is not found.
type UpdateResult[T any] struct {
	// Changed are the rows the update wrote, stamped and counted: those
	// whose columns it wrote, and those whose relation memberships it
	// moved, a membership being part of the row a read answers. Emit a
	// per-row event for these.
	Changed []T
	// Unchanged are the target rows it left as they were: the rows a
	// SkipUnchanged update matched and left, and every row of an update that
	// assigns no column whose memberships it moved none of (an empty patch,
	// or relation operations that add held memberships and remove absent
	// ones).
	Unchanged []T
	// RelationRows is how many junction rows the relation statements
	// deleted and inserted: zero when no membership changed.
	RelationRows int64
}

// unchangedRows returns the rows of current (an update's targets as they
// stood) whose keys are not among those of changed (the rows it wrote), in
// current's order: the target rows a SkipUnchanged update matched and left
// as they were.
func (r *resourceCore) unchangedRows(changed, current rowSlice) (rowSlice, error) {
	written := make(map[string]struct{}, changed.len())
	for i := range changed.len() {
		k, err := r.rowKey(changed.at(i))
		if err != nil {
			return rowSlice{}, err
		}
		written[k] = struct{}{}
	}
	var out rowSlice
	for i := range current.len() {
		row := current.at(i)
		k, err := r.rowKey(row)
		if err != nil {
			return rowSlice{}, err
		}
		_, ok := written[k]
		if !ok {
			out.push(row)
		}
	}
	return out, nil
}

// targetKeys are keys, a target's, as the key columns hold them: the values
// every statement binds. A key the columns cannot hold is ErrKeyInvalid,
// refused as the key it is before any constraint binds it.
func (r *resourceCore) targetKeys(keys []Key) ([]Key, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	out := make([]Key, len(keys))
	for i, key := range keys {
		v, err := r.keyColumns().requested(key)
		if err != nil {
			if len(keys) == 1 {
				err = fmt.Errorf("quarry: %s: target key: %w", r.table, err)
				return nil, err
			}
			err = fmt.Errorf("quarry: %s: target key %d: %w", r.table, i, err)
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// storedKey is row's key (Key), refusing a key column the database holds
// as NULL (core.StoredValue: a nil pointer, a Valuer of nil): a row
// without a key, which no statement can reach by its key.
func (r *resourceCore) storedKey(row reflect.Value) (Key, error) {
	k, err := r.keyOf(row)
	if err != nil {
		return nil, err
	}
	for i, v := range k {
		var null bool
		_, null, err = core.StoredValue(v)
		if err != nil {
			err = fmt.Errorf("quarry: %s: row key: key column %s: %w", r.table, r.pk[i], err)
			return nil, err
		}
		if null {
			err = fmt.Errorf("quarry: %s: a row has no key: key column %s holds no value", r.table, r.pk[i])
			return nil, err
		}
	}
	return k, nil
}

// rowKey is row's key as a map key (keyColumns.identity), so rows scanned
// apart that hold equal keys, through pointers or not, share one; a row
// without a key is refused (storedKey).
func (r *resourceCore) rowKey(row reflect.Value) (string, error) {
	k, err := r.storedKey(row)
	if err != nil {
		return "", err
	}
	id, err := r.keyColumns().identity(k)
	if err != nil {
		err = fmt.Errorf("quarry: %s: row key: %w", r.table, err)
		return "", err
	}
	return id, nil
}

// updateScope is what an update's filter binds: the scope's tenant as
// bindTenant returned it, its policies, and the instant their relative-time
// tokens resolve against (the resource clock, read once per update).
// includeDeleted reaches soft-deleted rows too: a hard delete's under
// IncludeDeleted, and a restore's.
type updateScope struct {
	tenant         any
	policy         *filter.PolicyConstraints
	related        map[string]*filter.PolicyConstraints
	now            time.Time
	includeDeleted bool
}

// relations is the scope an update's filter and relation changes reach
// related rows under: its tenant and policies, at its instant.
func (s updateScope) relations() filter.RelationScope {
	scope := filter.RelationScope{Tenant: s.tenant, Related: s.related, Now: s.now}
	return scope
}

// bindUpdateScope is the updateScope every statement of one update binds,
// Update's and UpdateBatch's alike, at now. An update writes live rows of
// one tenant, so IncludeDeleted is ErrWriteScope, as Governance is
// (bindWriteScope).
func (r *resourceCore) bindUpdateScope(s Scope, now time.Time) (updateScope, error) {
	if s.IncludeDeleted {
		err := fmt.Errorf("quarry: %s: %w", r.table, ErrWriteScope)
		return updateScope{}, err
	}
	scope, err := r.bindWriteScope(s, now)
	return scope, err
}

// bindWriteScope is the updateScope of a write that reaches one tenant's
// rows, live ones unless the caller sets includeDeleted: Governance is
// ErrWriteScope; the tenant is bound as bindTenant binds it, so a tenant
// on a resource that declares no tenancy is ErrTenantUnbound. now is the
// write's one reading of the resource clock: Owner and Current split one
// set of rows, so a policy token (`now-1h`) must admit the same rows in
// each, and what the write computes from the instant before it composes
// its statements (WriteTime) must be what they stamp.
func (r *resourceCore) bindWriteScope(s Scope, now time.Time) (updateScope, error) {
	if s.Governance != nil {
		err := fmt.Errorf("quarry: %s: %w", r.table, ErrWriteScope)
		return updateScope{}, err
	}
	tenant, err := r.bindTenant(s)
	if err != nil {
		return updateScope{}, err
	}
	scope := updateScope{tenant: tenant, policy: s.Policy, related: s.Related, now: now}
	return scope, nil
}

// updateFilter is the filter every statement of an update selects its
// targets by: the floor a list in the same scope reads
// (filter.ComposeConstraints: the tenant, live rows unless
// s.includeDeleted, the policy), ANDed with the target, keys (normalized,
// targetKeys) or, without keys, targetFilter.
func (r *resourceCore) updateFilter(keys []Key, targetFilter *filter.FilterAST, s updateScope) (*filter.FilterAST, error) {
	deleted := r.deleted
	if s.includeDeleted {
		deleted = ""
	}
	pc := filter.ComposeConstraints(filter.RepositoryScope{TenantColumn: r.tenant, TenantID: s.tenant, DeleteColumn: deleted}, nil, s.policy)
	var key *filter.PolicyConstraint
	switch {
	case len(keys) == 1:
		key = &filter.PolicyConstraint{Fields: r.pk, Operator: filter.OpEq, Value: keys[0]}
	case len(keys) > 1:
		key = &filter.PolicyConstraint{Fields: r.pk, Operator: filter.OpIn, Value: keys}
	}
	if key != nil {
		// ComposeConstraints returns a new root, so the target extends no
		// caller's policy tree.
		pc.And = append(pc.And, &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{key}})
	}
	updateFilter, err := filter.ApplyPolicyConstraintsAt(r.filterSchema, targetFilter, pc, s.now)
	return updateFilter, err
}

// newUpdateConfig is opts applied in order.
func newUpdateConfig(opts []UpdateOption) updateConfig {
	var cfg updateConfig
	for _, opt := range opts {
		opt.applyUpdate(&cfg)
	}
	return cfg
}

// updateOptions are cfg's options as an update at now carries them: the
// declared lifecycle columns' stamp and increment beside the call's, each
// column checked against the resource.
func (r *resourceCore) updateOptions(cfg updateConfig, now time.Time) (backend.UpdateOptions, error) {
	stamps, err := r.stamps(cfg.stamps, now)
	if err != nil {
		return backend.UpdateOptions{}, err
	}
	increments, err := r.increments(cfg.increments)
	if err != nil {
		return backend.UpdateOptions{}, err
	}
	version := r.writes.version
	if version != "" {
		increments = slices.Insert(increments, 0, version)
	}
	options := backend.UpdateOptions{SkipUnchanged: cfg.skipUnchanged, Stamps: stamps, Increments: increments}
	return options, nil
}

// RowUpdate narrows one row's key, a value per key column in key order, to
// its policy and applies its column patch.
type RowUpdate struct {
	Key    Key
	Patch  *patch.ParsedPatch
	Policy *filter.PolicyConstraints
}

// UpdateBatchPlan is a batch of row updates compiled for its resource's
// provider (BuildUpdateBatch): the statements UpdateBatch runs, in one
// transaction, every chunk's Current read and checked before any Owner.
type UpdateBatchPlan struct {
	Chunks []UpdateBatchChunk

	table string
}

// UpdateBatchChunk contains one bounded preimage read and its optional update.
// Owner returns changed rows; absent changed keys retain their Current images.
type UpdateBatchChunk struct {
	Keys    []Key
	Current Statement
	Owner   *Statement

	key keyColumns
}

// checkCurrent verifies the keys of the rows Current returned (Key) against
// the chunk's Keys (keyColumns.checkTargets).
func (c UpdateBatchChunk) checkCurrent(keys []Key) error {
	err := c.key.checkTargets(c.Keys, keys)
	return err
}

// checkTargets verifies keys, those of the rows a batch part read as its
// targets (Key): each is one of want, the part's keys, and each of those is
// read once. ErrUpdateBatchTargets otherwise.
func (kc keyColumns) checkTargets(want, keys []Key) error {
	if len(keys) != len(want) || len(want) == 0 {
		return ErrUpdateBatchTargets
	}
	wanted := make(map[string]bool, len(want))
	for _, key := range want {
		id, err := kc.identity(key)
		if err != nil || wanted[id] {
			return ErrUpdateBatchTargets
		}
		wanted[id] = true
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		id, err := kc.identity(key)
		if err != nil || !wanted[id] || seen[id] {
			return ErrUpdateBatchTargets
		}
		seen[id] = true
	}
	return nil
}

// BuildUpdateBatch compiles distinct column patches through the same typed
// expressions, tenant/live floors, options and catalog as BuildUpdate. A
// batch of more rows than its MaxRows (Limits) is ErrTooManyRows; a row's
// patch the resource did not parse is ErrForeign, and a row key the key
// column cannot hold ErrKeyInvalid; relation changes and identity-column
// writes fail before a plan is returned. Each statement binds at most the
// batch's MaxParameters, the dialect's budget when zero. UpdateBatch runs
// the plan; a provider that compiles no SQL refuses it (ErrUnsupported).
func (a *resourceAPI) BuildUpdateBatch(rows []RowUpdate, scope Scope, opts ...UpdateOption) (*UpdateBatchPlan, error) {
	r := a.core
	err := r.provider.supports(r.table, backend.SQLBuilders)
	if err != nil {
		return nil, err
	}
	req, err := r.composeBatch(rows, scope, opts)
	if err != nil {
		return nil, err
	}
	compiled, err := sqlplan.CompileBatch(r.dialect, req)
	if err != nil {
		return nil, err
	}
	key := r.keyColumns()
	plan := &UpdateBatchPlan{Chunks: make([]UpdateBatchChunk, len(compiled.Chunks)), table: r.table}
	for i, chunk := range compiled.Chunks {
		plan.Chunks[i] = UpdateBatchChunk{Keys: chunk.Keys, Current: Statement(chunk.Current), Owner: (*Statement)(chunk.Owner), key: key}
	}
	return plan, nil
}

// composeBatch composes rows under scope within the call's limits
// (BuildUpdateBatch) as the provider's executor runs them: one scope and
// one instant for every row, each row's key as the database holds it, the
// rows in key order, each row's filter, the floor and policy ANDed with its
// own policy and its key, and the catalog its statements are typed by
// (composeList).
func (r *resourceCore) composeBatch(rows []RowUpdate, scope Scope, opts []UpdateOption) (backend.UpdateBatchRequest, error) {
	cfg := newUpdateConfig(opts)
	limits, err := r.limits(cfg.limits)
	if err != nil {
		return backend.UpdateBatchRequest{}, err
	}
	if len(rows) > limits.MaxRows {
		err = fmt.Errorf("quarry: %s: the update batch holds %d rows, more than %d: %w", r.table, len(rows), limits.MaxRows, ErrTooManyRows)
		return backend.UpdateBatchRequest{}, err
	}
	now := r.cfg.Now()
	common, err := r.bindUpdateScope(scope, now)
	if err != nil {
		return backend.UpdateBatchRequest{}, err
	}
	options, err := r.updateOptions(cfg, common.now)
	if err != nil {
		return backend.UpdateBatchRequest{}, err
	}
	key := r.keyColumns()
	ordered := make([]RowUpdate, len(rows))
	seen := make(map[string]bool, len(rows))
	for i, row := range rows {
		err := r.ownsPatch(row.Patch, fmt.Sprintf("update batch row %d patch", i))
		if err != nil {
			return backend.UpdateBatchRequest{}, err
		}
		// As the database holds the key, so the rows Current returns check
		// against it and two keys it holds equal are one row's.
		normalized, err := key.requested(row.Key)
		if err == nil && r.dialect != nil {
			normalized, err = key.stored(r.dialect, normalized)
		}
		if err != nil {
			err = fmt.Errorf("quarry: %s: update batch row %d key: %w", r.table, i, err)
			return backend.UpdateBatchRequest{}, err
		}
		id, err := key.identity(normalized)
		if err != nil {
			err = fmt.Errorf("quarry: %s: update batch row %d key: %w", r.table, i, err)
			return backend.UpdateBatchRequest{}, err
		}
		if seen[id] {
			err = fmt.Errorf("quarry: %s: update batch row %d key: duplicate key", r.table, i)
			return backend.UpdateBatchRequest{}, err
		}
		seen[id], row.Key = true, normalized
		ordered[i] = row
	}
	// Rows lock in key order, as Current's ORDER BY reads them, so two
	// batches over the same rows cannot each hold a lock the other waits on.
	// The keys are normalized, which their columns' types always order; the
	// first refusal is kept and returned all the same.
	var orderErr error
	slices.SortFunc(ordered, func(a, b RowUpdate) int {
		c, err := key.compare(a.Key, b.Key)
		if err != nil && orderErr == nil {
			orderErr = err
		}
		return c
	})
	if orderErr != nil {
		parseErr := fmt.Errorf("quarry: %s: update batch: %w", r.table, orderErr)
		return backend.UpdateBatchRequest{}, parseErr
	}
	batch := make([]backend.BatchRow, len(ordered))
	for i, row := range ordered {
		rowScope := common
		rowScope.policy = updateRowPolicy(common.policy, row.Policy)
		where, err := r.updateFilter([]Key{row.Key}, nil, rowScope)
		if err != nil {
			return backend.UpdateBatchRequest{}, err
		}
		batch[i] = backend.BatchRow{Key: row.Key, Patch: row.Patch, Where: where}
	}
	req := backend.UpdateBatchRequest{Resource: r.desc, Rows: batch, Relations: common.relations(), MaxParameters: limits.MaxParameters, Options: options, Catalog: r.provider.typing()}
	return req, nil
}

func updateRowPolicy(common, row *filter.PolicyConstraints) *filter.PolicyConstraints {
	if common == nil {
		return row
	}
	if row == nil {
		return common
	}
	both := &filter.PolicyConstraints{And: []*filter.PolicyConstraints{common, row}}
	return both
}
