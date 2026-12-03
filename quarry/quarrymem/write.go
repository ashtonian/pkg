package quarrymem

import (
	"context"
	"fmt"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Insert runs the insert under the writer (executor.write), as the SQL
// providers run its statements (internal/sqlplan.CompileInsert): every
// row is made as the table holds it (tableDef.recordOf) before the writer
// is waited for, so a value its column cannot hold fails the insert before
// anything runs; then, in one part, insert, each row is written in the
// request's order, refused with a *core.ConstraintError of its batch row
// when a row holds its key already, the request's earlier rows included,
// or a unique constraint of the table holds its values (write.index).
// Nothing is written unless every row is. The provider fills no key
// (backend.DatabaseKeys), so a row without one is an error, and evaluates
// no SQL, so a stamp of an expression is too. The rows go to the sink as
// one part, in the request's order. Then each relation whose rows name a
// target writes its pairs in a part of its own, relations, as the SQL
// providers' statement per relation writes them (updater.relatePairs).
// Last, an insert under the scope's policy (backend.InsertRequest.Admit)
// reads its rows back in a part of its own, reread (admit), and is
// refused, writing nothing, unless every row passes. An insert of no rows
// runs nothing.
func (e executor) Insert(ctx context.Context, req backend.InsertRequest, sink backend.InsertSink) error {
	if len(req.Rows) == 0 {
		return nil
	}
	res := req.Resource
	if len(req.Stamps) > 0 {
		err := fmt.Errorf("quarrymem: %s: stamp of column %s: the memory provider evaluates no SQL", res.Table, req.Stamps[0].Column)
		return err
	}
	def, ok := e.db.catalog.table(res.Table)
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: no resource declares it", res.Table)
		return err
	}
	records := make([]*record, len(req.Rows))
	for i, values := range req.Rows {
		rec, err := def.recordOf(req.Columns, values)
		if err != nil {
			err = fmt.Errorf("quarry: %s: insert row %d: %w", res.Table, i, err)
			return err
		}
		records[i] = rec
	}
	op := e.request(res.Table, core.OperationCreate)
	writeErr := e.write(ctx, op, func(w *write) error {
		insertErr := runStage(ctx, op, core.StageInsert, "", func(_ context.Context, span backend.StageSpan) error {
			t := w.mutable(def)
			for i, rec := range records {
				_, held := t.Get(rec)
				if held {
					err := def.keyViolation(i)
					return err
				}
				err := w.index(def, rec, i)
				if err != nil {
					return err
				}
				err = w.put(def, t, rec)
				if err != nil {
					return err
				}
			}
			err := w.holdReferences(e.db.catalog, res, def, records, nil, func(i int) int { return i })
			if err != nil {
				return err
			}
			span.SetRows(int64(len(records)))
			r, err := newRows(def, res.Columns, records)
			if err != nil {
				return err
			}
			err = sink.Inserted(0, r)
			return err
		})
		if insertErr != nil {
			return insertErr
		}
		if req.HasPairs() {
			relateErr := e.insertPairs(ctx, op, w, req, sink)
			if relateErr != nil {
				return relateErr
			}
		}
		if req.Admit == nil {
			return nil
		}
		admitErr := e.admit(ctx, op, w, req, sink)
		return admitErr
	})
	return writeErr
}

// admit reads the inserted rows back under req.Admit, its relations and
// memberships resolved against the write, the pairs it just wrote among
// them, as the SQL providers' reread selects them: the rows it selects go
// to the sink, which refuses the insert unless every row is among them
// (backend.InsertSink.Admitted).
func (e executor) admit(ctx context.Context, op backend.Request, w *write, req backend.InsertRequest, sink backend.InsertSink) error {
	owners, err := sink.Keys()
	if err != nil {
		return err
	}
	u, err := e.updater(w, req.Resource, req.RelationScope)
	if err != nil {
		return err
	}
	err = runStage(ctx, op, core.StageReread, "", func(ctx context.Context, span backend.StageSpan) error {
		where, rereadErr := u.resolve(ctx, req.Admit)
		if rereadErr != nil {
			return rereadErr
		}
		admitted, rereadErr := u.targets(ctx, where, owners)
		if rereadErr != nil {
			return rereadErr
		}
		span.SetRows(int64(len(admitted)))
		rows, rereadErr := newRows(u.def, req.Resource.Columns, admitted)
		if rereadErr != nil {
			return rereadErr
		}
		rereadErr = sink.Reread(rows)
		return rereadErr
	})
	if err != nil {
		return err
	}
	admittedErr := sink.Admitted()
	return admittedErr
}

// insertPairs writes the pairs of req's relations for the rows the sink
// scanned, each relation whose rows name a target in a part of its own.
func (e executor) insertPairs(ctx context.Context, op backend.Request, w *write, req backend.InsertRequest, sink backend.InsertSink) error {
	owners, err := sink.Keys()
	if err != nil {
		return err
	}
	u, err := e.updater(w, req.Resource, req.RelationScope)
	if err != nil {
		return err
	}
	for _, rel := range req.Relations {
		if !rel.HasPairs() {
			continue
		}
		err = runStage(ctx, op, core.StageRelations, "", func(ctx context.Context, span backend.StageSpan) error {
			n, relateErr := u.relatePairs(ctx, rel, owners)
			if relateErr != nil {
				return relateErr
			}
			span.SetRows(n)
			sink.RelationRows(n)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
