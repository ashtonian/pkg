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

// List sends the page, count and facet statements together, then, once the
// page's keys are known (backend.ListSink.Keys), the includes and the
// expansions (sqlplan.Expansions) together. Each
// statement runs in its own snapshot unless the executor runs in a
// transaction that holds one (on PostgreSQL at REPEATABLE READ or
// stricter), or the list asks for one snapshot, which the connection holds
// for every statement (Conn.Snapshot).
func (e executor) List(ctx context.Context, req backend.ListRequest, sink backend.ListSink) error {
	plan, err := sqlplan.CompileList(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, req.Operation())
	first := []Step{rowsStep(core.StagePage, plan.Page, sink.Page)}
	if plan.Count != nil {
		first = append(first, Step{Name: core.StageCount, SQL: plan.Count.SQL, Args: plan.Count.Args, Read: func(rows backend.Rows) error {
			var total int64
			err := ReadOne(rows, &total)
			if err != nil {
				return err
			}
			sink.Count(total)
			return nil
		}})
	}
	if plan.Facets != nil {
		first = append(first, facetStep(*plan.Facets, sink.Facets))
	}
	// A list without includes or expansions ends with its first send. A
	// one-snapshot list the provider reads again (Conn.Snapshot) starts
	// from an empty sink.
	read := func(s Sender, op backend.Request) ([]Step, error) {
		if op.Attempt > 1 {
			sink.Reset()
		}
		if len(req.Include) == 0 && len(req.Expand) == 0 {
			return first, nil
		}
		err := s.Send(ctx, op, first...)
		if err != nil {
			return nil, err
		}
		includeSteps, err := e.includeSteps(req, sink)
		return includeSteps, err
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
func (e executor) includeSteps(req backend.ListRequest, sink backend.ListSink) ([]Step, error) {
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
func (e executor) Facets(ctx context.Context, req backend.ListRequest) ([]filter.FacetResult, error) {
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

func (e executor) Query(ctx context.Context, req backend.QueryRequest, sink backend.QuerySink) error {
	op := e.request(req.Resource.Table, core.OperationQuery)
	err := e.conn.Send(ctx, op, rowsStep(core.StageQuery, sqlplan.Statement{SQL: req.SQL, Args: req.Args}, sink.Rows))
	return err
}

// Update runs the update in one transaction, or under a savepoint of the
// one the executor runs in. Its statements run in order. Current goes
// first when the plan has it (SkipUnchanged, or a patch of document
// members), locking every target; then Conflict, whose row fails the update
// before anything is written (E2077); then Lock, which takes a multi-row
// target's rows in key order; then Owner. A patch that changes relation
// memberships changes them for the keys of the rows Owner returned
// (changed, then unchanged), never the requested keys, then, for a
// resource with computed columns, reads those rows again, so a column over
// a relation's pairs reads them as the update left them.
func (e executor) Update(ctx context.Context, req backend.UpdateRequest, sink backend.UpdateSink) error {
	plan, err := sqlplan.CompileUpdate(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationUpdate)
	violation := e.violation(req.Resource, -1)
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		// An attempt the provider runs again starts from an empty sink.
		if op.Attempt > 1 {
			sink.Reset()
		}
		err := updateTargets(ctx, tx, op, plan, sink, violation)
		if err != nil {
			return err
		}
		err = sink.Split()
		if err != nil || !plan.HasRelations() {
			return err
		}
		steps, err := e.relationSteps(req, plan, sink, violation)
		if err != nil || len(steps) == 0 {
			return err
		}
		err = tx.Send(ctx, op, steps...)
		return err
	})
	return transactErr
}

// updateTargets runs plan's statements up to its owner statement in tx.
// Current goes first, in the same send as Owner unless a Conflict or a
// bound comes between: its lock holds every target while the guarded
// update compares them, so the rows it read and the update did not return
// are exactly the unchanged ones. A Conflict row fails the update before
// Owner is sent, and so does a filter target that reads more rows than its
// bound (sqlplan.Update.MaxRows); an UPDATE that returns more, a row
// committed between the two, fails it after. A constraint Owner violates
// is reported as violation reports it.
func updateTargets(ctx context.Context, tx Conn, op backend.Request, plan *sqlplan.Update, sink backend.UpdateSink, violation func(backend.Violation) error) error {
	bound := &targetBound{table: op.Table, max: plan.MaxRows}
	var steps []Step
	if plan.Current != nil {
		steps = append(steps, rowsStep(core.StageCurrent, *plan.Current, bound.counted(sink.Targets)))
	}
	if plan.Conflict != nil {
		var unmet *int64
		steps = append(steps, Step{Name: core.StageConflict, SQL: plan.Conflict.SQL, Args: plan.Conflict.Args, Read: func(rows backend.Rows) error {
			if rows.Next() {
				var op int64
				err := rows.Scan(&op)
				if err != nil {
					return err
				}
				unmet = &op
			}
			err := rows.Err()
			return err
		}})
		err := tx.Send(ctx, op, steps...)
		if err != nil {
			return err
		}
		if unmet != nil {
			err = plan.ConflictError(*unmet)
			return err
		}
		steps = nil
	}
	if plan.Lock != nil {
		steps = append(steps, Step{Name: core.StageLock, SQL: plan.Lock.SQL, Args: plan.Lock.Args, Read: bound.counted(drain)})
	}
	if bound.max > 0 && len(steps) > 0 {
		err := tx.Send(ctx, op, steps...)
		if err != nil {
			return err
		}
		err = bound.check()
		if err != nil {
			return err
		}
		steps = nil
		bound.read = 0
	}
	// The rows an UPDATE returns are the ones it wrote; a SELECT's are the
	// targets it left.
	owner := sink.Unchanged
	if plan.Assigns {
		owner = sink.Changed
	}
	ownerStep := rowsStep(core.StageOwner, plan.Owner, bound.counted(owner))
	ownerStep.Violation = violation
	steps = append(steps, ownerStep)
	err := tx.Send(ctx, op, steps...)
	if err != nil {
		return err
	}
	err = bound.check()
	return err
}

// targetBound counts the rows the statements that read a filter target
// return, against its bound, max; zero bounds nothing.
type targetBound struct {
	table string
	max   int
	read  int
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
	err := backend.TooManyRows(b.table, b.max)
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

// relationSteps are what an update that changes relations sends once its
// targets are split: the membership changes for the keys of the rows the
// owner statement returned, then the rereads of the changed and the
// unchanged rows apart, so each row keeps its side of the split. No
// membership change sends nothing, rereads included. A constraint a
// membership change violates is reported as violation reports it.
func (e executor) relationSteps(req backend.UpdateRequest, plan *sqlplan.Update, sink backend.UpdateSink, violation func(backend.Violation) error) ([]Step, error) {
	changed, unchanged, err := sink.Keys()
	if err != nil {
		return nil, err
	}
	relations, err := sqlplan.Relations(e.dialect, req, plan, slices.Concat(changed, unchanged))
	if err != nil {
		return nil, err
	}
	rereadChanged, err := sqlplan.Reread(e.dialect, req, plan, changed)
	if err != nil {
		return nil, err
	}
	rereadUnchanged, err := sqlplan.Reread(e.dialect, req, plan, unchanged)
	if err != nil {
		return nil, err
	}
	if len(relations) == 0 {
		return nil, nil
	}
	steps := make([]Step, 0, len(relations)+2)
	for _, stmt := range relations {
		steps = append(steps, Step{Name: core.StageRelations, SQL: stmt.SQL, Args: stmt.Args, Changed: sink.RelationRows, Violation: violation})
	}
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
// and each chunk's rows must be exactly its keys (backend.BatchSink.Check),
// or nothing is written; every Owner then goes. A batch of no rows sends
// nothing.
func (e executor) UpdateBatch(ctx context.Context, req backend.UpdateBatchRequest, sink backend.BatchSink) error {
	plan, err := sqlplan.CompileBatch(e.dialect, req)
	if err != nil || len(plan.Chunks) == 0 {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationUpdateBatch)
	// A chunk's rows are in key order, not the batch's, so no violation
	// names its row.
	violation := e.violation(req.Resource, -1)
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
func (e executor) Insert(ctx context.Context, req backend.InsertRequest, sink backend.InsertSink) error {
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
		steps[i].Violation = e.violation(req.Resource, index)
	}
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		if op.Attempt > 1 {
			sink.Reset()
		}
		err := tx.Send(ctx, op, steps...)
		if err != nil {
			return err
		}
		after, err := e.afterInsertSteps(req, sink)
		if err != nil {
			return err
		}
		if len(after) > 0 {
			err = tx.Send(ctx, op, after...)
			if err != nil {
				return err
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
// the pairs of the rows' keys, then their reread. An insert with neither
// pairs nor a policy sends nothing more, and asks its sink for no key.
func (e executor) afterInsertSteps(req backend.InsertRequest, sink backend.InsertSink) ([]Step, error) {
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
	violation := e.violation(req.Resource, -1)
	steps := make([]Step, 0, len(relations)+1)
	for _, stmt := range relations {
		steps = append(steps, Step{Name: core.StageRelations, SQL: stmt.SQL, Args: stmt.Args, Changed: sink.RelationRows, Violation: violation})
	}
	if reread != nil {
		steps = append(steps, rowsStep(core.StageReread, *reread, sink.Reread))
	}
	return steps, nil
}

// Delete runs the delete in one transaction, or under a savepoint of the
// one the executor runs in. Lock goes first when the plan has it, taking a
// target of several rows in key order, and reading a filter target to one
// row past its bound, which fails the delete before the DELETE is sent;
// a DELETE that returns more, a row committed between the two, fails it
// after. A foreign key that restricts the delete is a violation of the
// resource's (core.ConstraintReference).
func (e executor) Delete(ctx context.Context, req backend.DeleteRequest, sink backend.DeleteSink) error {
	plan, err := sqlplan.CompileDelete(e.dialect, req)
	if err != nil {
		return err
	}
	op := e.request(req.Resource.Table, core.OperationDelete)
	transactErr := e.conn.Transact(ctx, op, e.settle, func(tx Conn, op backend.Request) error {
		if op.Attempt > 1 {
			sink.Reset()
		}
		bound := &targetBound{table: op.Table, max: plan.MaxRows}
		var steps []Step
		if plan.Lock != nil {
			steps = append(steps, Step{Name: core.StageLock, SQL: plan.Lock.SQL, Args: plan.Lock.Args, Read: bound.counted(drain)})
		}
		if bound.max > 0 && len(steps) > 0 {
			err := tx.Send(ctx, op, steps...)
			if err != nil {
				return err
			}
			err = bound.check()
			if err != nil {
				return err
			}
			steps = nil
			bound.read = 0
		}
		deleteStep := rowsStep(core.StageDelete, plan.Owner, bound.counted(sink.Deleted))
		deleteStep.Violation = e.violation(req.Resource, -1)
		steps = append(steps, deleteStep)
		err := tx.Send(ctx, op, steps...)
		if err != nil {
			return err
		}
		err = bound.check()
		return err
	})
	return transactErr
}

// drain reads a lock's rows through, keeping none: the rows are locked as
// they are read.
func drain(rows backend.Rows) error {
	for rows.Next() {
	}
	err := rows.Err()
	return err
}

// rowsStep runs stmt, a statement over the resource's Columns, and hands
// its rows to read, a sink's.
func rowsStep(name core.StageName, stmt sqlplan.Statement, read func(backend.Rows) error) Step {
	step := Step{Name: name, SQL: stmt.SQL, Args: stmt.Args, Read: read}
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
