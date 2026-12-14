package sqlplan

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Update is a composed update compiled for a dialect: the statements that
// read, judge, lock and write its targets (quarry.UpdatePlan describes
// each), and what decides the statements that follow once its owners' keys
// are known (Relations, Reread).
//
// Current or Lock, whichever the plan has, is its first statement and
// decides its targets: it locks them in key order, and Conflict and Owner
// are Keyed to the rows it locked (Bound), so a row that comes to match
// after it ran is not the update's.
type Update struct {
	Owner    Bound
	Current  *Statement
	Lock     *Statement
	Conflict *Bound
	// Writes reports whether the update changes anything: a column Owner
	// assigns, or a relation membership.
	Writes bool
	// Assigns reports whether Owner is an UPDATE: the patch assigns a
	// column, so the rows it returns are the ones it wrote.
	Assigns bool
	// Judged reports an update whose sink judges its targets before it
	// writes (backend.UpdateRequest.Judged): Current, which an Owner that
	// assigns always has then, or else Owner, reads them.
	Judged bool
	// MaxRows is the most rows a filter target may hold
	// (backend.UpdateRequest.PairBound: its MaxRows, or fewer where its
	// MaxPairs admits fewer), zero for a key target: Current or Lock,
	// whichever the plan has, reads at most one more, and so does an Owner
	// that is a SELECT, so an executor that reads more refuses the update
	// (TooManyRows) before Owner writes. An UPDATE Owner writes no row its
	// first statement did not lock, so it returns no more.
	MaxRows int

	// preconditions are the operations Conflict judges (ConflictError).
	preconditions []patch.Precondition
	relations     []patch.RelationPatchOp
	// pastPairs are the junction rows the relations name for a row past
	// MaxRows, pastRelation the relation whose changes take them past
	// maxPairs, and maxPairs the junction rows the update may name, when
	// they rather than the request's MaxRows set MaxRows; zero otherwise.
	pastPairs, maxPairs int
	pastRelation        string
	// touch writes a row whose memberships the relations move and whose
	// columns Owner did not write (Touch); nil when it assigns nothing.
	touch *patch.ComposedPatch
	table string
}

// ConflictError is the failure of an update whose Conflict statement
// returned op: that operation's E2077, as patch.ApplyValidatedPatch reports
// an operation that does not apply.
func (u *Update) ConflictError(op int64) error {
	for _, pre := range u.preconditions {
		if int64(pre.Op) == op {
			err := pre.Err()
			return err
		}
	}
	err := fmt.Errorf("quarry: %s: the conflict statement returned operation %d, which it does not judge", u.table, op)
	return err
}

// TooManyRows is the refusal of a filter target that holds more rows than
// MaxRows: backend.TooManyPairs, counting the row past it, where the
// request's MaxPairs set the bound, and backend.TooManyRows otherwise.
func (u *Update) TooManyRows() error {
	if u.pastRelation != "" {
		err := backend.TooManyPairs(u.table, u.pastRelation, u.pastPairs, u.maxPairs)
		return err
	}
	err := backend.TooManyRows(u.table, u.MaxRows)
	return err
}

// HasRelations reports whether the patch changes relation memberships,
// which an update changes after Owner, in the same transaction.
func (u *Update) HasRelations() bool {
	hasRelations := len(u.relations) > 0
	return hasRelations
}

// Touches reports whether a row whose memberships the update moves, and
// whose columns Owner did not write, takes a statement of its own (Touch):
// the patch changes relations, and the update stamps or counts the rows
// it writes.
func (u *Update) Touches() bool {
	touches := u.touch != nil
	return touches
}

// CompileUpdate compiles req for d: the patch's SET clause, then a WHERE of
// req.Where, then RETURNING the resource's Columns; SkipUnchanged also ANDs
// the patch's change predicate into the WHERE. A patch that writes members
// of a JSON document ANDs in the precondition RFC 6902 sets those
// operations as well, and is compiled with Current and Conflict, so a
// target row it does not apply to fails the update rather than being
// skipped.
func CompileUpdate(untyped filter.Dialect, req backend.UpdateRequest) (*Update, error) {
	res := req.Resource
	d, err := Typed(untyped, req.Catalog, res)
	if err != nil {
		return nil, err
	}
	sql, err := sqlOf(res)
	if err != nil {
		return nil, err
	}
	update, err := req.Options.Compose(req.Patch)
	if err != nil {
		return nil, err
	}
	err = res.CheckUpdate(update)
	if err != nil {
		return nil, err
	}
	set, err := update.SQL(d, renderOptions(res, req.Options)...)
	if err != nil {
		return nil, err
	}

	where, args, err := compileWhere(d, res, req.Where, req.Relations, set.ParamCount)
	if err != nil {
		return nil, err
	}
	columns := sql.Projection
	table := d.QuoteIdent(res.Table)
	// A statement that locks rows of a target that can hold several takes
	// them in key order, as a batch's Current does, so two updates over
	// overlapping rows lock in one order and neither holds a row the other
	// waits for while it waits for one the other holds. A dialect without
	// row locks serializes writers in their transaction instead.
	lock := d.RowLock()
	var order string
	if lock != "" && len(req.Keys) != 1 {
		order = " ORDER BY " + keyOrder(d, res)
	}
	// A filter target's reads stop one row past its bound: that row tells
	// the executor the filter matches too many.
	maxRows, byPairs, err := req.PairBound(set.RelationOps)
	if err != nil {
		return nil, err
	}
	var bound string
	if maxRows > 0 {
		bound = " LIMIT " + strconv.Itoa(maxRows+1)
	}
	locked := order + bound + lock
	plan := &Update{relations: set.RelationOps, table: res.Table, MaxRows: maxRows, Judged: req.Judged}
	if byPairs {
		plan.pastPairs, plan.pastRelation = backend.RelationPairs(set.RelationOps, maxRows+1, req.MaxPairs)
		plan.maxPairs = req.MaxPairs
	}
	touch := update.Touch()
	if len(set.RelationOps) > 0 && touch.Assigns() {
		plan.touch = touch
	}
	switch {
	case set.SetClause != "":
		// where's root is a group, which renders parenthesized, or one
		// condition, so each guard ANDs onto all of it.
		guarded := where
		if set.Precondition != "" {
			guarded += " AND " + set.Precondition
		}
		if req.Options.SkipUnchanged {
			guarded += " AND " + set.ChangePredicate
		}
		guardedByCurrent := req.Options.SkipUnchanged || set.Precondition != "" || req.Judged
		// Without Current, the UPDATE would take its own locks in the order
		// its plan reads the rows, so Lock takes them in key order first,
		// and counts a filter target's rows before the UPDATE writes them.
		ordersLocks := lock != "" && len(req.Keys) != 1
		if guardedByCurrent || ordersLocks || maxRows > 0 {
			bare, bareArgs, err := compileWhere(d, res, req.Where, req.Relations, 0)
			if err != nil {
				return nil, err
			}
			if guardedByCurrent {
				plan.Current = &Statement{SQL: "SELECT " + columns + " FROM " + table + " WHERE " + bare + locked, Args: bareArgs}
			} else {
				var keys string
				keys, err = keyProjection(res, sql)
				if err != nil {
					return nil, err
				}
				plan.Lock = &Statement{SQL: "SELECT " + keys + " FROM " + table + " WHERE " + bare + locked, Args: bareArgs}
			}
		}
		// The first statement decides the targets; what follows it reaches
		// the rows it locked and no other.
		first := plan.Current != nil || plan.Lock != nil
		if set.Precondition != "" {
			plan.Conflict, err = conflictStatement(d, req, set.Preconditions, first)
			if err != nil {
				return nil, err
			}
			plan.preconditions = set.Preconditions
		}
		plan.Owner = keyedTo(d, res, first, "UPDATE "+table+" SET "+set.SetClause+" WHERE "+guarded, " RETURNING "+columns, append(set.Args, args...))
		plan.Writes, plan.Assigns = true, true
	case len(set.RelationOps) > 0:
		// No column changes: lock the owners so concurrent replacements of
		// one relation cannot interleave their DELETE and INSERT.
		plan.Owner = unbound(res.Table, "SELECT "+columns+" FROM "+table+" WHERE "+where+locked, "", args)
		plan.Writes = true
	default:
		plan.Owner = unbound(res.Table, "SELECT "+columns+" FROM "+table+" WHERE "+where+bound, "", args)
	}
	return plan, nil
}

// conflictStatement selects, from one target row the patch's preconditions
// do not all hold for, the index of the first operation that fails there:
// a row of those the update's first statement locked when first holds.
func conflictStatement(d filter.Dialect, req backend.UpdateRequest, pre []patch.Precondition, first bool) (*Bound, error) {
	where, args, err := compileWhere(d, req.Resource, req.Where, req.Relations, 0)
	if err != nil {
		return nil, err
	}
	bind := func(v any) string {
		args = append(args, v)
		bind := d.Placeholder(len(args))
		return bind
	}
	all, firstUnmet, err := patch.RenderPreconditions(d, pre, bind)
	if err != nil {
		return nil, err
	}
	conflict := new(keyedTo(d, req.Resource, first, "SELECT "+firstUnmet+" FROM "+d.QuoteIdent(req.Resource.Table)+" WHERE "+where+" AND NOT "+all, " LIMIT 1", args))
	return conflict, nil
}

// compileWhere is the WHERE an update statement carries: where, the floor a
// list in the update's scope reads ANDed with the target, compiled for d
// with its placeholders after offset ones, reaching related rows under
// scope.
func compileWhere(d filter.Dialect, res *backend.Resource, where *filter.FilterAST, scope filter.RelationScope, offset int) (string, []any, error) {
	built, err := filter.NewSQLBuilder(res.Schema, d, filter.WithStartParam(offset), filter.WithRelationScope(scope)).Build(where)
	if err != nil {
		return "", nil, err
	}
	return built.Where, built.Args, nil
}

// Relations renders the update's relation changes for owners: the keys of
// the rows plan's Owner, and Current when it has it, returned, changed then
// unchanged, normalized (backend.UpdateSink.Keys), never the requested
// keys, tenant-scoped as the update was. An update runs them after those
// statements, in their transaction. No owners need no statements.
//
// A replace or an add writes one junction row per owner and value, so a
// filter-targeted update that matches many rows writes as many pairs as its
// rows times the patch's values: bound the target as the batch it is.
func Relations(untyped filter.Dialect, req backend.UpdateRequest, plan *Update, owners []core.Key) ([]patch.RenderedRelationStatement, error) {
	if len(plan.relations) == 0 || len(owners) == 0 {
		return nil, nil
	}
	res := req.Resource
	d, err := Typed(untyped, req.Catalog, res)
	if err != nil {
		return nil, err
	}
	var out []patch.RenderedRelationStatement
	for _, op := range plan.relations {
		opts := relationOptions(d, res, req.Relations, op.Field, op.Schema)
		var stmts []patch.RenderedRelationStatement
		stmts, err = patch.RenderRelationOp(op, d, owners, opts)
		if err != nil {
			err = fmt.Errorf("quarry: %s: relation %q: %w", res.Table, op.Field, err)
			return nil, err
		}
		out = append(out, stmts...)
	}
	return out, nil
}

// relationOptions are what the pair statements of res's relation field,
// of schema rel, are rendered with under scope: res's rows as the owners,
// scope's tenant, and, through a target table, the targets scope may
// relate (filter.VisibleRelated).
func relationOptions(d filter.Dialect, res *backend.Resource, scope filter.RelationScope, field string, rel *core.RelationSchema) patch.RenderRelationOpOptions {
	opts := patch.RenderRelationOpOptions{Owner: patch.RelationOwner{Table: res.Table, Key: slices.Clone(res.Key), Tenant: res.Tenant}}
	opts.TenantValue = scope.Tenant
	if rel.TargetTable != "" {
		schema := res.Schema.Fields[field]
		opts.TargetVisible = func(alias string, bind func(any) string) (string, error) {
			visibleRelated, err := filter.VisibleRelated(schema, d, alias, scope, bind)
			return visibleRelated, err
		}
	}
	return opts
}

// Reread is the statement that reads the rows with keys owners, keys
// Relations was given, as the resource's Columns again: an update runs it
// after the relation statements, in their transaction, and its rows
// replace the ones Owner and Current returned, in no particular order. A
// computed column (quarry.ReadExpr) may read a relation's pairs, which Owner
// and Current read before the statements changed them. Nil when plan
// changes no relation, the resource has no computed column or there are no
// keys: the rows already read are current.
//
// The rows are held to the update's tenant and nothing else: the keys are
// the rows the update wrote, which RETURNING reports whatever their deleted
// column or the policy now say.
func Reread(untyped filter.Dialect, req backend.UpdateRequest, plan *Update, owners []core.Key) (*Statement, error) {
	if len(plan.relations) == 0 {
		return nil, nil
	}
	stmt, err := reread(untyped, req.Resource, req.Catalog, req.Relations.Tenant, owners)
	return stmt, err
}

// reread is the statement that reads res's rows of tenant with keys owners
// as its Columns, for a write whose relation statements a computed column
// may read; nil without computed columns or keys.
func reread(untyped filter.Dialect, res *backend.Resource, catalog core.Catalog, tenant any, owners []core.Key) (*Statement, error) {
	if !res.Computed || len(owners) == 0 {
		return nil, nil
	}
	d, err := Typed(untyped, catalog, res)
	if err != nil {
		return nil, err
	}
	sql, err := sqlOf(res)
	if err != nil {
		return nil, err
	}
	where, args, err := ownersWhere(d, res, tenant, owners, 0)
	if err != nil {
		err = fmt.Errorf("quarry: %s: reread: %w", res.Table, err)
		return nil, err
	}
	stmt := &Statement{
		SQL:  "SELECT " + sql.Projection + " FROM " + d.QuoteIdent(res.Table) + " WHERE " + where,
		Args: args,
	}
	return stmt, nil
}

// Touch is the statement that writes the rows of the update's tenant with
// keys owners, rows whose memberships the relation statements moved and
// whose columns Owner did not write: the patch's touch
// (patch.ComposedPatch.Touch), its stamps and counters alone, RETURNING
// the resource's Columns. An update runs it after its relation statements,
// in their transaction, so a membership change writes its row as a column
// write does: the UpdatedAt stamp past the row's own, by the rule Owner
// stamps it by, and the version one up. Nil when the update stamps and
// counts nothing (Touches) or there are no owners: the rows are written
// all the same, and nothing of them changes.
func Touch(untyped filter.Dialect, req backend.UpdateRequest, plan *Update, owners []core.Key) (*Statement, error) {
	if plan.touch == nil || len(owners) == 0 {
		return nil, nil
	}
	res := req.Resource
	d, err := Typed(untyped, req.Catalog, res)
	if err != nil {
		return nil, err
	}
	sql, err := sqlOf(res)
	if err != nil {
		return nil, err
	}
	set, err := plan.touch.SQL(d, patch.WithTable(res.Table))
	if err != nil {
		err = fmt.Errorf("quarry: %s: touch: %w", res.Table, err)
		return nil, err
	}
	where, args, err := ownersWhere(d, res, req.Relations.Tenant, owners, set.ParamCount)
	if err != nil {
		err = fmt.Errorf("quarry: %s: touch: %w", res.Table, err)
		return nil, err
	}
	// The SET clause's placeholders come first, then the WHERE's.
	bound := slices.Concat(set.Args, args)
	stmt := &Statement{
		SQL:  "UPDATE " + d.QuoteIdent(res.Table) + " SET " + set.SetClause + " WHERE " + where + " RETURNING " + sql.Projection,
		Args: bound,
	}
	return stmt, nil
}

// ownersWhere is the WHERE that holds res's rows to tenant's with keys
// owners, compiled for d with its placeholders after offset ones. It reads
// no deleted column or policy: the owners are rows the write already
// reached.
func ownersWhere(d filter.Dialect, res *backend.Resource, tenant any, owners []core.Key, offset int) (string, []any, error) {
	base := filter.BuildBaseConstraints(res.Tenant, tenant, "", false)
	where, args, err := keysWhere(d, res, base, owners, offset)
	return where, args, err
}

// renderOptions are the options an update of res's SQL is rendered with
// beyond its placeholders' offset: the table it writes, whose columns the
// dialect types the values it binds by, and the change predicate, for an
// update that skips the rows it leaves unchanged.
func renderOptions(res *backend.Resource, o backend.UpdateOptions) []patch.PatchSQLOption {
	opts := []patch.PatchSQLOption{patch.WithTable(res.Table)}
	if o.SkipUnchanged {
		opts = append(opts, patch.WithChangePredicate())
	}
	return opts
}
