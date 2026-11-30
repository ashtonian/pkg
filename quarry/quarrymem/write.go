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
// (backend.DatabaseKeys), so a row without one is an error. The rows go
// to the sink as one part, in the request's order. An insert of no rows
// runs nothing.
func (e executor) Insert(ctx context.Context, req backend.InsertRequest, sink backend.InsertSink) error {
	if len(req.Rows) == 0 {
		return nil
	}
	res := req.Resource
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
			span.SetRows(int64(len(records)))
			r, err := newRows(def, res.Columns, records)
			if err != nil {
				return err
			}
			err = sink.Inserted(0, r)
			return err
		})
		return insertErr
	})
	return writeErr
}

// Delete runs the delete under the writer, as the SQL providers run its
// statements (internal/sqlplan.CompileDelete), in one part, delete: the
// targets are selected as an update's are (updater.targets), a filter
// target's bound checked before anything is deleted, and each deleted,
// leaving the table's unique indexes; the rows go to the sink as they
// stood, in key order. The provider holds no foreign key: what a delete
// does to related rows is the resource's to declare.
func (e executor) Delete(ctx context.Context, req backend.DeleteRequest, sink backend.DeleteSink) error {
	res := req.Resource
	op := e.request(res.Table, core.OperationDelete)
	writeErr := e.write(ctx, op, func(w *write) error {
		u, err := e.updater(w, res, req.Relations)
		if err != nil {
			return err
		}
		deleteErr := runStage(ctx, op, core.StageDelete, "", func(ctx context.Context, span backend.StageSpan) error {
			where, err := u.resolve(ctx, req.Where)
			if err != nil {
				return err
			}
			targets, err := u.targets(ctx, where, req.Keys)
			if err != nil {
				return err
			}
			if req.MaxRows > 0 && len(targets) > req.MaxRows {
				err = refuse(backend.TooManyRows(res.Table, req.MaxRows))
				return err
			}
			if len(targets) > 0 {
				t := w.mutable(u.def)
				for _, rec := range targets {
					_, err = w.remove(u.def, t, rec)
					if err != nil {
						return err
					}
				}
			}
			span.SetRows(int64(len(targets)))
			err = u.scan(sink.Deleted, targets)
			return err
		})
		return deleteErr
	})
	return writeErr
}
