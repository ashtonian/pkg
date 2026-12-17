package sqlexec

import (
	"context"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
)

// The sequence below is every SQL provider's: a request is compiled for
// the provider's dialect (internal/sqlplan), its statements are sent in
// the steps below, and their rows go to the request's sink, which scans
// them and builds the result.

// List sends the page, count and facet statements together (a list for no
// rows, the count and facets alone), then, once the
// page's keys are known (backend.ListSink.Keys), the includes and the
// expansions (sqlplan.Expansions) together. An estimated total sends the
// estimate in the count's place, and the count with the includes only
// when the estimate falls below the list's EstimateThreshold. Each
// statement runs in its own snapshot unless the executor runs in a
// transaction that holds one (on PostgreSQL at REPEATABLE READ or
// stricter), or the list asks for one snapshot, which the connection holds
// for every statement (Conn.Snapshot).
func (e Executor) List(ctx context.Context, req backend.ListRequest, sink backend.ListSink) error {
	plan, err := sqlplan.CompileList(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, req.Operation())
	var first []Step
	if !req.NoRows {
		first = append(first, rowsStep(core.StagePage, plan.Page, sink.Page))
	}
	var count Step
	if plan.Count != nil {
		count = countStep(*plan.Count, sink.Count)
	}
	var estimate int64
	switch {
	case plan.Estimate != nil:
		first = append(first, estimateStep(*plan.Estimate, func(n int64) { estimate = n }))
	case plan.Count != nil:
		first = append(first, count)
	}
	if plan.Facets != nil {
		first = append(first, facetStep(*plan.Facets, sink.Facets))
	}
	readsRelations := !req.NoRows && (len(req.Include) > 0 || len(req.Expand) > 0)
	// A list without includes, expansions or an estimate ends with its
	// first send. A one-snapshot list the provider reads again
	// (Conn.Snapshot) starts from an empty sink.
	read := func(s Sender, op backend.Request) ([]Step, error) {
		if op.Attempt > 1 {
			sink.Reset()
		}
		if plan.Estimate == nil && !readsRelations {
			return first, nil
		}
		err := s.Send(ctx, op, first...)
		if err != nil {
			return nil, err
		}
		// A small population is where the planner errs most against the
		// truth, and where a count costs least.
		var then []Step
		if plan.Estimate != nil && estimate < req.EstimateThreshold {
			then = append(then, count)
		}
		if plan.Estimate != nil && estimate >= req.EstimateThreshold {
			sink.Estimate(estimate)
		}
		if !readsRelations {
			return then, nil
		}
		includeSteps, err := e.includeSteps(req, sink)
		if err != nil {
			return nil, err
		}
		then = append(then, includeSteps...)
		return then, nil
	}
	if req.Snapshot {
		snapshotErr := e.conn.Snapshot(ctx, op, e.settle, read)
		return snapshotErr
	}
	readThroughErr := ReadThrough(ctx, e.conn, op, read)
	return readThroughErr
}

// includeSteps are the include statements for the page's keys
// (backend.ListSink.Keys), each handing its related keys to the sink, then
// the expansions' (expand <field>), each handing the sink its related rows
// and then their keys; none for a page without rows.
func (e Executor) includeSteps(req backend.ListRequest, sink backend.ListSink) ([]Step, error) {
	owners, err := sink.Keys()
	if err != nil {
		return nil, err
	}
	includes, err := sqlplan.Includes(e.dialect, req, owners)
	if err != nil {
		return nil, err
	}
	expansions, err := sqlplan.Expansions(e.dialect, req, owners)
	if err != nil {
		return nil, err
	}
	steps := make([]Step, 0, len(includes)+len(expansions))
	for _, q := range includes {
		steps = append(steps, includeStep(q, sink))
	}
	for _, x := range expansions {
		steps = append(steps, expandStep(x, sink))
	}
	return steps, nil
}

// expandStep reads x's related rows into the sink, and then the keys its
// rows' pairs name.
func expandStep(x sqlplan.Expansion, sink backend.ListSink) Step {
	field := x.Query.Field
	step := Step{Name: core.StageExpand, Relation: field, SQL: x.SQL, Args: x.Args, Read: func(rows backend.Rows) error {
		pairs := x.Query.Pairs()
		err := sink.Expanded(field, expandedRows{Rows: rows, pairs: pairs})
		if err != nil {
			return err
		}
		sink.Include(field, pairs.Include())
		return nil
	}}
	return step
}

// expandedRows are an expansion's rows as the sink scans its related rows:
// each row's leading pair into pairs, the rest into the sink's
// destinations.
type expandedRows struct {
	backend.Rows
	pairs *filter.ExpandPairs
}

func (r expandedRows) Scan(dest ...any) error {
	err := r.pairs.Scan(r.Rows, dest...)
	return err
}

// includeStep reads q's related keys and hands them to the sink.
func includeStep(q filter.IncludeQuery, sink backend.ListSink) Step {
	step := Step{Name: core.StageInclude, Relation: q.Field, SQL: q.SQL, Args: q.Args, Read: func(rows backend.Rows) error {
		res, err := q.Scan(rows)
		if err != nil {
			return err
		}
		sink.Include(q.Field, res)
		return nil
	}}
	return step
}

// Facets sends the facet statement the list compiles to; a request naming
// no facets compiles to none and sends nothing.
func (e Executor) Facets(ctx context.Context, req backend.ListRequest) ([]filter.FacetResult, error) {
	plan, err := sqlplan.CompileList(e.dialect, req)
	if err != nil || plan.Facets == nil {
		return nil, err
	}
	var results []filter.FacetResult
	op := e.request(req.Resource.Table, core.OperationFacets)
	err = e.conn.Send(ctx, op, facetStep(*plan.Facets, func(read []filter.FacetResult) { results = read }))
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (e Executor) Query(ctx context.Context, req backend.QueryRequest, sink backend.QuerySink) error {
	op := e.request(req.Resource.Table, core.OperationQuery)
	err := e.conn.Send(ctx, op, rowsStep(core.StageQuery, sqlplan.Statement{SQL: req.SQL, Args: req.Args}, sink.Rows))
	return err
}

// Update runs the update in one transaction, or under a savepoint of the
// one the executor runs in. Its statements run in order. Current goes
// first when the plan has it (SkipUnchanged, a patch of document members,
// a judged update), reading and locking every target; otherwise Lock,
// which takes a multi-row target's rows in key order. Then Conflict, whose
// row fails the update (E2077), and Owner, both reaching the rows the
// first statement locked and no other. A patch that changes relation
// memberships changes them for the keys of the rows Owner returned
// (changed, then unchanged), never the requested keys (relate).
func (e Executor) Update(ctx context.Context, req backend.UpdateRequest, sink backend.UpdateSink) error {
	plan, err := sqlplan.CompileUpdate(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, req.Op())
	violation := e.violation(req.Resource, req.KeyConstraint, -1)
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		// An attempt the provider runs again starts from an empty sink.
		if op.Attempt > 1 {
			sink.Reset()
		}
		attemptErr := updateTargets(ctx, tx, op, plan, sink, violation)
		if attemptErr != nil {
			return attemptErr
		}
		attemptErr = sink.Split()
		if attemptErr != nil || !plan.HasRelations() {
			return attemptErr
		}
		attemptErr = e.relate(ctx, tx, op, req, plan, sink, violation)
		return attemptErr
	})
	return transactErr
}

// updateTargets runs plan's statements up to its owner statement in tx.
// A plan with a first statement, Current or Lock, sends it alone
// (lockTargets): the rows it locks are the update's targets, and Conflict
// and Owner, sent together once they are known, reach no other. No
// locked row writes nothing. A Conflict row fails the update with its
// operation's E2077 whatever Owner did, which the transaction's rollback
// undoes. Without Current, Owner is a SELECT that reads the targets
// itself, counted against the bound, and the sink judges its rows before
// any relation changes. A constraint Owner violates is reported as
// violation reports it.
func updateTargets(ctx context.Context, tx Conn, op backend.Request, plan *sqlplan.Update, sink backend.UpdateSink, violation func(backend.Violation) error) error {
	var locked []core.Key
	var err error
	if plan.Owner.Keyed() {
		locked, err = lockTargets(ctx, tx, op, plan, sink)
		if err != nil || len(locked) == 0 {
			return err
		}
	}
	var steps []Step
	var unmet *int64
	if plan.Conflict != nil {
		var conflict sqlplan.Statement
		conflict, err = plan.Conflict.For(locked)
		if err != nil {
			return err
		}
		steps = append(steps, rowsStep(core.StageConflict, conflict, func(rows backend.Rows) error {
			if rows.Next() {
				var index int64
				scanErr := rows.Scan(&index)
				if scanErr != nil {
					return scanErr
				}
				unmet = &index
			}
			rowsErr := rows.Err()
			return rowsErr
		}))
	}
	var owner sqlplan.Statement
	owner, err = plan.Owner.For(locked)
	if err != nil {
		return err
	}
	// The rows an UPDATE returns are the ones it wrote; a SELECT's are the
	// targets it left.
	read := sink.Unchanged
	if plan.Assigns {
		read = sink.Changed
	}
	bound := &targetBound{max: plan.MaxRows, refusal: plan.TooManyRows}
	ownerStep := rowsStep(core.StageOwner, owner, bound.counted(read))
	ownerStep.Violation = violation
	steps = append(steps, ownerStep)
	err = tx.Send(ctx, op, steps...)
	if unmet != nil {
		err = plan.ConflictError(*unmet)
		return err
	}
	if err != nil {
		return err
	}
	err = bound.check()
	if err != nil || !plan.Judged || plan.Current != nil {
		return err
	}
	err = sink.Judge()
	return err
}

// lockTargets sends plan's first statement, Current or Lock, alone and
// returns the keys of the rows it locked, which the update's later
// statements are bound to. A filter target that reads more rows than its
// bound (sqlplan.Update.MaxRows) is ErrTooManyRows, and a judged update's
// targets are judged (backend.UpdateSink.Judge), before anything is
// written.
func lockTargets(ctx context.Context, tx Conn, op backend.Request, plan *sqlplan.Update, sink backend.UpdateSink) ([]core.Key, error) {
	bound := &targetBound{max: plan.MaxRows, refusal: plan.TooManyRows}
	var first Step
	if plan.Current != nil {
		first = rowsStep(core.StageCurrent, *plan.Current, bound.counted(sink.Targets))
	} else {
		first = rowsStep(core.StageLock, *plan.Lock, bound.counted(sink.Locked))
	}
	err := tx.Send(ctx, op, first)
	if err != nil {
		return nil, err
	}
	err = bound.check()
	if err != nil {
		return nil, err
	}
	if plan.Judged && plan.Current != nil {
		err = sink.Judge()
		if err != nil {
			return nil, err
		}
	}
	locked, err := sink.LockedKeys()
	return locked, err
}

// targetBound counts the rows the statements that read a filter target
// return, against its bound, max; zero bounds nothing. refusal is the
// error of a target past it.
type targetBound struct {
	max     int
	read    int
	refusal func() error
}

// counted is read, a step's, counting the rows it reads.
func (b *targetBound) counted(read func(backend.Rows) error) func(backend.Rows) error {
	if b.max == 0 {
		return read
	}
	countedRead := func(rows backend.Rows) error {
		counter := &countedRows{Rows: rows, n: &b.read}
		err := read(counter)
		return err
	}
	return countedRead
}

// check refuses a target that read more rows than its bound.
func (b *targetBound) check() error {
	if b.max == 0 || b.read <= b.max {
		return nil
	}
	err := b.refusal()
	return err
}

// countedRows counts the rows a read advances to.
type countedRows struct {
	backend.Rows
	n *int
}

func (r *countedRows) Next() bool {
	next := r.Rows.Next()
	if next {
		*r.n++
	}
	return next
}

// relate sends what an update that changes relations sends once its
// targets are split: the membership changes for the keys of the rows the
// owner statement returned, then the touch of the rows whose memberships
// they moved, then, for a resource with computed columns, the rereads of
// the changed and the unchanged rows apart, so each row keeps its side of
// the split and a column over a relation's pairs reads them as the update
// left them. A constraint a statement violates is reported as violation
// reports it.
//
// A membership is part of the row a read answers, so a change of one is a
// write of the row, as a write of its columns is. The changed rows' columns
// were written, so their membership changes go together. Each unchanged
// row's are statements of its own, so the rows each changes say whether
// its memberships moved without reading a pair back: a row whose did is
// changed from then on (backend.UpdateSink.Moved), and the touch writes it
// (sqlplan.Touch), stamping and counting it as Owner stamps and counts the
// rows it writes, in the round trip after the membership changes, the
// first that knows which rows they moved. A row whose memberships none of
// its statements moved stays unchanged and is not written.
func (e Executor) relate(ctx context.Context, tx Conn, op backend.Request, req backend.UpdateRequest, plan *sqlplan.Update, sink backend.UpdateSink, violation func(backend.Violation) error) error {
	changed, unchanged, err := sink.Keys()
	if err != nil {
		return err
	}
	steps, err := e.relationSteps(req, plan, changed, sink.RelationRows, violation)
	if err != nil {
		return err
	}
	moved := make([]bool, len(unchanged))
	for i, owner := range unchanged {
		counted := func(n int64) {
			sink.RelationRows(n)
			if n > 0 {
				moved[i] = true
			}
		}
		var ownerSteps []Step
		ownerSteps, err = e.relationSteps(req, plan, []core.Key{owner}, counted, violation)
		if err != nil {
			return err
		}
		steps = append(steps, ownerSteps...)
	}
	if len(steps) == 0 {
		return nil
	}
	if len(unchanged) == 0 {
		// Every owner is changed already: no row's side of the split waits
		// on its membership changes, so the rereads go with them.
		var rereads []Step
		rereads, err = e.rereadSteps(req, plan, changed, nil, sink)
		if err != nil {
			return err
		}
		steps = append(steps, rereads...)
		err = tx.Send(ctx, op, steps...)
		return err
	}
	err = tx.Send(ctx, op, steps...)
	if err != nil {
		return err
	}
	var touched, left []core.Key
	for i, owner := range unchanged {
		if moved[i] {
			touched = append(touched, owner)
			continue
		}
		left = append(left, owner)
	}
	err = sink.Moved(touched)
	if err != nil {
		return err
	}
	touch, err := sqlplan.Touch(e.dialect, req, plan, touched)
	if err != nil {
		return err
	}
	var after []Step
	if touch != nil {
		touchStep := rowsStep(core.StageTouch, *touch, sink.Touched)
		touchStep.Violation = violation
		after = append(after, touchStep)
	}
	rereads, err := e.rereadSteps(req, plan, slices.Concat(changed, touched), left, sink)
	if err != nil {
		return err
	}
	after = append(after, rereads...)
	if len(after) == 0 {
		return nil
	}
	err = tx.Send(ctx, op, after...)
	return err
}

// relationSteps are the membership changes for owners, each statement's
// rows changed counted by counted.
func (e Executor) relationSteps(req backend.UpdateRequest, plan *sqlplan.Update, owners []core.Key, counted func(int64), violation func(backend.Violation) error) ([]Step, error) {
	relations, err := sqlplan.Relations(e.dialect, req, plan, owners)
	if err != nil {
		return nil, err
	}
	steps := make([]Step, 0, len(relations))
	for _, stmt := range relations {
		steps = append(steps, Step{Name: core.StageRelations, SQL: stmt.SQL, Args: stmt.Args, Changed: counted, Violation: violation})
	}
	return steps, nil
}

// rereadSteps read the changed and the unchanged rows again apart, for a
// resource with computed columns; none for one without.
func (e Executor) rereadSteps(req backend.UpdateRequest, plan *sqlplan.Update, changed, unchanged []core.Key, sink backend.UpdateSink) ([]Step, error) {
	rereadChanged, err := sqlplan.Reread(e.dialect, req, plan, changed)
	if err != nil {
		return nil, err
	}
	rereadUnchanged, err := sqlplan.Reread(e.dialect, req, plan, unchanged)
	if err != nil {
		return nil, err
	}
	var steps []Step
	if rereadChanged != nil {
		steps = append(steps, rowsStep(core.StageReread, *rereadChanged, sink.Changed))
	}
	if rereadUnchanged != nil {
		steps = append(steps, rowsStep(core.StageReread, *rereadUnchanged, sink.Unchanged))
	}
	return steps, nil
}

// UpdateBatch runs the batch in one transaction, held as Update holds its
// own. Every chunk's Current goes first, locking its targets in key order,
// and each chunk's rows must be exactly its keys (backend.BatchSink.Check)
// and pass the sink's judgment (backend.BatchSink.Judge), or nothing is
// written; every Owner then goes. A batch of no rows sends
// nothing.
func (e Executor) UpdateBatch(ctx context.Context, req backend.UpdateBatchRequest, sink backend.BatchSink) error {
	plan, err := sqlplan.CompileBatch(e.dialect, req)
	if err != nil || len(plan.Chunks) == 0 {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationUpdateBatch)
	// A chunk's rows are in key order, not the batch's, so no violation
	// names its row.
	violation := e.violation(req.Resource, req.KeyConstraint, -1)
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		if op.Attempt > 1 {
			sink.Reset()
		}
		steps := make([]Step, len(plan.Chunks))
		for i, chunk := range plan.Chunks {
			keys := chunk.Keys
			steps[i] = rowsStep(core.StageCurrent, chunk.Current, func(rows backend.Rows) error {
				targetsErr := sink.Targets(keys, rows)
				return targetsErr
			})
		}
		err := tx.Send(ctx, op, steps...)
		if err != nil {
			return err
		}
		err = sink.Check()
		if err != nil {
			return err
		}
		err = sink.Judge()
		if err != nil {
			return err
		}
		steps = make([]Step, 0, len(plan.Chunks))
		for i, chunk := range plan.Chunks {
			if chunk.Owner != nil {
				ownerStep := rowsStep(core.StageOwner, *chunk.Owner, func(rows backend.Rows) error {
					changedErr := sink.Changed(i, rows)
					return changedErr
				})
				ownerStep.Violation = violation
				steps = append(steps, ownerStep)
			}
		}
		if len(steps) > 0 {
			err := tx.Send(ctx, op, steps...)
			if err != nil {
				return err
			}
		}
		splitErr := sink.Split()
		return splitErr
	})
	return transactErr
}

// Insert runs the insert in one transaction, or under a savepoint of the
// one the executor runs in, its chunks sent together (sqlplan.Insert): on
// PostgreSQL and CockroachDB one statement of every row, unless the
// database fills the keys and its RETURNING keeps no order, when each row
// is a statement of its own; on SQLite as many rows a statement as its
// parameter budget holds. A violation names the batch row of a statement
// that wrote one, and no row of one that wrote several. The pairs go once
// every row has scanned, for the keys the rows were written with
// (backend.InsertSink.Keys), a statement per relation whose rows name a
// target (sqlplan.InsertRelations), then the reread of the rows
// (sqlplan.RereadInserted): under the scope's policy, when the insert has
// one (backend.InsertRequest.Admit), the insert refused before it commits
// unless every row is read back (backend.InsertSink.Admitted); otherwise
// for a resource whose computed columns may read the pairs. An insert of
// no rows sends nothing.
func (e Executor) Insert(ctx context.Context, req backend.InsertRequest, sink backend.InsertSink) error {
	if len(req.Rows) == 0 {
		return nil
	}
	plan, err := sqlplan.CompileInsert(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationCreate)
	steps := make([]Step, len(plan.Chunks))
	for i, chunk := range plan.Chunks {
		first := chunk.First
		index := -1
		if chunk.Rows == 1 {
			index = first
		}
		steps[i] = rowsStep(core.StageInsert, chunk.Statement, func(rows backend.Rows) error {
			insertedErr := sink.Inserted(first, rows)
			return insertedErr
		})
		steps[i].Violation = e.violation(req.Resource, req.KeyConstraint, index)
	}
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		if op.Attempt > 1 {
			sink.Reset()
		}
		attemptErr := tx.Send(ctx, op, steps...)
		if attemptErr != nil {
			return attemptErr
		}
		after, attemptErr := e.afterInsertSteps(req, sink)
		if attemptErr != nil {
			return attemptErr
		}
		if len(after) > 0 {
			attemptErr = tx.Send(ctx, op, after...)
			if attemptErr != nil {
				return attemptErr
			}
		}
		if req.Admit == nil {
			return nil
		}
		admitErr := sink.Admitted()
		return admitErr
	})
	return transactErr
}

// afterInsertSteps are what an insert sends once its rows have scanned:
// the pairs of the rows' keys, then their reread, of the rows it wrote
// alone when it skips conflicts (backend.InsertRequest.SkipConflicts). An
// insert with neither pairs nor a policy sends nothing more, and asks its
// sink for no key.
func (e Executor) afterInsertSteps(req backend.InsertRequest, sink backend.InsertSink) ([]Step, error) {
	if !req.HasPairs() && req.Admit == nil {
		return nil, nil
	}
	owners, err := sink.Keys()
	if err != nil {
		return nil, err
	}
	relations, err := sqlplan.InsertRelations(e.dialect, req, owners)
	if err != nil {
		return nil, err
	}
	reread, err := sqlplan.RereadInserted(e.dialect, req, owners)
	if err != nil {
		return nil, err
	}
	violation := e.violation(req.Resource, req.KeyConstraint, -1)
	steps := make([]Step, 0, len(relations)+1)
	for _, stmt := range relations {
		steps = append(steps, Step{Name: core.StageRelations, SQL: stmt.SQL, Args: stmt.Args, Changed: sink.RelationRows, Violation: violation})
	}
	if reread != nil {
		steps = append(steps, rowsStep(core.StageReread, *reread, sink.Reread))
	}
	return steps, nil
}

// Atomic runs compose, requests a caller composes from what earlier ones
// returned, as one write of table's: in one transaction, or under one
// savepoint of the transaction the executor runs in (Conn.Transact),
// settled once compose returns. compose runs its requests on exec, the
// transaction joined (join): each sends its statements there directly,
// under no savepoint of its own, so the composition costs one
// transaction's begin and commit whatever its requests. An error compose
// returns, a request's included, means nothing any of them wrote is kept,
// unless errors.Is(err, quarry.ErrCommitUnknown). The begin and the
// settling of the transaction or savepoint are stages of a transaction
// request of table (core.OperationTransaction). A provider that runs its
// own transactions again (CockroachDB) runs compose again from the start,
// exec reporting the attempt (backend.Request.Attempt).
func (e Executor) Atomic(ctx context.Context, table string, compose func(ctx context.Context, exec Executor) error) error {
	op := e.request(table, core.OperationTransaction)
	err := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		exec := e.in(join(tx), op.Attempt)
		composeErr := compose(ctx, exec)
		return composeErr
	})
	return err
}

// Delete runs the delete in one transaction, or under a savepoint of the
// one the executor runs in. Lock goes first when the plan has it, alone:
// it takes a target of several rows in key order, reads a filter target to
// one row past its bound, which fails the delete before anything is
// deleted, and returns the keys of the rows it locked, which the pair
// removals and the DELETE reach and no other row; no locked row deletes
// nothing. The pairs the delete removes go before the DELETE, each counted
// into the sink's relation rows. A foreign key that restricts the delete
// is a violation of the resource's (core.ConstraintReference). The sink
// judges the deleted rows last, and its refusal rolls the delete back.
func (e Executor) Delete(ctx context.Context, req backend.DeleteRequest, sink backend.DeleteSink) error {
	plan, err := sqlplan.CompileDelete(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationDelete)
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		if op.Attempt > 1 {
			sink.Reset()
		}
		var locked []core.Key
		if plan.Lock != nil {
			bound := &targetBound{max: plan.MaxRows, refusal: plan.TooManyRows}
			lockErr := tx.Send(ctx, op, rowsStep(core.StageLock, *plan.Lock, bound.counted(sink.Locked)))
			if lockErr != nil {
				return lockErr
			}
			lockErr = bound.check()
			if lockErr != nil {
				return lockErr
			}
			locked, lockErr = sink.LockedKeys()
			if lockErr != nil {
				return lockErr
			}
			if len(locked) == 0 {
				lockErr = sink.Judge()
				return lockErr
			}
		}
		steps := make([]Step, 0, len(plan.Pairs)+1)
		for _, pairs := range plan.Pairs {
			removal, pairsErr := pairs.For(locked)
			if pairsErr != nil {
				return pairsErr
			}
			steps = append(steps, Step{Name: core.StageRelations, SQL: removal.SQL, Args: removal.Args, Changed: sink.RelationRows})
		}
		owner, attemptErr := plan.Owner.For(locked)
		if attemptErr != nil {
			return attemptErr
		}
		deleteStep := rowsStep(core.StageDelete, owner, sink.Deleted)
		deleteStep.Violation = e.violation(req.Resource, req.KeyConstraint, -1)
		steps = append(steps, deleteStep)
		attemptErr = tx.Send(ctx, op, steps...)
		if attemptErr != nil {
			return attemptErr
		}
		attemptErr = sink.Judge()
		return attemptErr
	})
	return transactErr
}

// rowsStep runs stmt, a statement over the resource's Columns, and hands
// its rows to read, a sink's.
func rowsStep(name core.StageName, stmt sqlplan.Statement, read func(backend.Rows) error) Step {
	step := Step{Name: name, SQL: stmt.SQL, Args: stmt.Args, Read: read}
	return step
}

// countStep runs the count and hands its total to keep.
func countStep(stmt sqlplan.Statement, keep func(int64)) Step {
	step := Step{Name: core.StageCount, SQL: stmt.SQL, Args: stmt.Args, Read: func(rows backend.Rows) error {
		var total int64
		err := ReadOne(rows, &total)
		if err != nil {
			return err
		}
		keep(total)
		return nil
	}}
	return step
}

// estimateStep runs the estimate and hands the planner's rows to keep
// (filter.ScanEstimate).
func estimateStep(stmt sqlplan.Statement, keep func(int64)) Step {
	step := Step{Name: core.StageEstimate, SQL: stmt.SQL, Args: stmt.Args, Read: func(rows backend.Rows) error {
		estimate, err := filter.ScanEstimate(rows)
		if err != nil {
			return err
		}
		keep(estimate)
		return nil
	}}
	return step
}

// facetStep runs q and hands its counts to keep (filter.ScanFacetUnion).
func facetStep(q filter.FacetQuery, keep func([]filter.FacetResult)) Step {
	step := Step{Name: core.StageFacets, SQL: q.SQL, Args: q.Args, Read: func(rows backend.Rows) error {
		results, err := filter.ScanFacetUnion(rows)
		if err != nil {
			return err
		}
		keep(results)
		return nil
	}}
	return step
}
