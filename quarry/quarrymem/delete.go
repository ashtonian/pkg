package quarrymem

import (
	"context"
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Delete runs the delete under the writer, as the SQL providers run its
// statements (internal/sqlplan.CompileDelete) with the schema's foreign
// keys, in parts. Delete selects the targets as an update does
// (updater.targets), checks a filter target's bound before anything is
// deleted, deletes each, leaving the table's unique indexes, and does to
// the rows that reference them what the resource's has-many relations
// declare (references); the rows go to the sink as they stood, in key
// order. Then relations removes the deleted rows' pairs of each relation
// of req.Pairs, a part per relation, each counted into the sink's
// relation rows. The sink judges the deleted rows last, and its refusal,
// as any failure, leaves the store as it was.
func (e executor) Delete(ctx context.Context, req backend.DeleteRequest, sink backend.DeleteSink) error {
	res := req.Resource
	op := e.request(res.Table, core.OperationDelete)
	writeErr := e.write(ctx, op, func(w *write) error {
		u, err := e.updater(w, res, req.Relations)
		if err != nil {
			return err
		}
		var deleted []*record
		err = runStage(ctx, op, core.StageDelete, "", func(ctx context.Context, span backend.StageSpan) error {
			where, deleteErr := u.resolve(ctx, req.Where)
			if deleteErr != nil {
				return deleteErr
			}
			targets, deleteErr := u.targets(ctx, where, req.Keys)
			if deleteErr != nil {
				return deleteErr
			}
			if req.MaxRows > 0 && len(targets) > req.MaxRows {
				deleteErr = refuse(backend.TooManyRows(res.Table, req.MaxRows))
				return deleteErr
			}
			deleteErr = w.removeAll(u.def, targets)
			if deleteErr != nil {
				return deleteErr
			}
			removed := []removal{{def: u.def, rows: targets}}
			deleteErr = u.references(ctx, u.def, targets, req.Tables, &removed)
			if deleteErr != nil {
				return deleteErr
			}
			deleteErr = u.restrictDeleted(ctx, removed, req.Tables)
			if deleteErr != nil {
				return deleteErr
			}
			span.SetRows(int64(len(targets)))
			deleted = targets
			deleteErr = u.scan(sink.Deleted, targets)
			return deleteErr
		})
		if err != nil {
			return err
		}
		for _, rel := range req.Pairs() {
			err = runStage(ctx, op, core.StageRelations, "", func(ctx context.Context, span backend.StageSpan) error {
				n, unpairErr := u.unpairDeleted(ctx, u.def, deleted, rel)
				if unpairErr != nil {
					return unpairErr
				}
				span.SetRows(n)
				sink.RelationRows(n)
				return nil
			})
			if err != nil {
				return err
			}
		}
		err = sink.Judge()
		return err
	})
	return writeErr
}

// references does to the rows that reference rows, rows of def's table a
// delete removed, what each of the table's has-many relations declares
// (backend.TableDelete.Children), as the foreign key a SQL provider leaves
// it to does, whatever the referencing row's tenant or deleted column:
// Restrict fails the delete (core.ConstraintReference); Cascade deletes
// them, their pairs with them, and does the same to the rows that
// reference them in turn, until a cascade reaches no row; SetNull sets
// their foreign key to NULL. Each table's rows a cascade removes join
// removed, which restrictDeleted holds the enforced references to.
func (u *updater) references(ctx context.Context, def *tableDef, rows []*record, tables map[string]backend.TableDelete, removed *[]removal) error {
	if len(rows) == 0 {
		return nil
	}
	for _, rel := range tables[def.name].Children {
		child, ok := u.db.catalog.table(rel.JoinTable)
		if !ok {
			err := fmt.Errorf("quarrymem: table %q: no resource declares it", rel.JoinTable)
			return err
		}
		referencing, err := u.referencing(ctx, def, rows, child, rel)
		if err != nil {
			return err
		}
		if len(referencing) == 0 {
			continue
		}
		switch rel.OnDelete {
		case core.DeleteCascade:
			*removed = append(*removed, removal{def: child, rows: referencing})
			err = u.cascade(ctx, child, referencing, tables, removed)
		case core.DeleteSetNull:
			err = u.setNull(child, referencing, rel.SourceColumns)
		default:
			err = &core.ConstraintError{Table: u.res.Table, Kind: core.ConstraintReference, Columns: slices.Clone(rel.SourceColumns), Index: -1}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cascade deletes rows of def's table a cascade reaches, then their pairs
// of each relation of its backend.TableDelete.Pairs, then does to the rows
// that reference them what the table declares (references).
func (u *updater) cascade(ctx context.Context, def *tableDef, rows []*record, tables map[string]backend.TableDelete, removed *[]removal) error {
	err := u.w.removeAll(def, rows)
	if err != nil {
		return err
	}
	for _, rel := range tables[def.name].Pairs {
		_, err = u.unpairDeleted(ctx, def, rows, rel)
		if err != nil {
			return err
		}
	}
	err = u.references(ctx, def, rows, tables, removed)
	return err
}

// referencing are the rows of child, rel's JoinTable, whose foreign key,
// rel's SourceColumns, holds what one of rows, def's, holds in rel's
// OwnerColumns, compared as the referenced columns hold values. A foreign
// key holding NULL references no row.
func (u *updater) referencing(ctx context.Context, def *tableDef, rows []*record, child *tableDef, rel *core.RelationSchema) ([]*record, error) {
	t := u.w.rows(child.name)
	if t == nil {
		return nil, nil
	}
	referenced, err := def.positions(rel.OwnerColumns())
	if err != nil {
		return nil, err
	}
	foreign, err := child.positions(rel.SourceColumns)
	if err != nil {
		return nil, err
	}
	types := make([]core.TypeInfo, len(referenced))
	for i, pos := range referenced {
		types[i] = def.columns[pos].typ
	}
	owners := make([]core.Key, len(rows))
	for i, rec := range rows {
		owners[i] = valuesAt(rec, referenced)
	}
	deleted, err := keyTexts(types, owners)
	if err != nil {
		err = fmt.Errorf("quarrymem: table %q: deleted keys: %w", def.name, err)
		return nil, err
	}
	var out []*record
	var scanErr error
	n := 0
	t.Scan(func(rec *record) bool {
		n++
		if n%checkEvery == 0 {
			scanErr = ctx.Err()
			if scanErr != nil {
				return false
			}
		}
		key := valuesAt(rec, foreign)
		if slices.ContainsFunc(key, isNull) {
			return true
		}
		text, keyErr := core.KeyTextOf(types, key)
		if keyErr != nil {
			scanErr = fmt.Errorf("quarrymem: table %q: foreign key (%s): %w", child.name, rel.SourceColumns, keyErr)
			return false
		}
		if deleted[text] {
			out = append(out, rec)
		}
		return true
	})
	if scanErr != nil {
		return nil, scanErr
	}
	return out, nil
}

// setNull sets columns, each of which holds NULL (OnDelete(SetNull)), to
// NULL in rows of def's table, keeping its unique indexes.
func (u *updater) setNull(def *tableDef, rows []*record, columns []string) error {
	at, err := def.positions(columns)
	if err != nil {
		return err
	}
	nulls := make([]any, len(at))
	t := u.w.mutable(def)
	for _, rec := range rows {
		var next *record
		next, err = def.rewritten(rec, at, nulls)
		if err != nil {
			err = fmt.Errorf("quarrymem: table %q: %w", def.name, err)
			return err
		}
		err = u.w.replace(def, t, next, -1)
		if err != nil {
			return err
		}
	}
	return nil
}

// unpairDeleted removes every pair of rel of rows, rows of def's table a
// delete removed (unpairAll).
func (u *updater) unpairDeleted(ctx context.Context, def *tableDef, rows []*record, rel *core.RelationSchema) (int64, error) {
	pt, err := u.pairTable(rel)
	if err != nil {
		err = fmt.Errorf("quarrymem: %s: pairs of %s: %w", def.name, rel.JoinTable, err)
		return 0, err
	}
	at, err := def.positions(rel.OwnerColumns())
	if err != nil {
		return 0, err
	}
	owners := make([]core.Key, len(rows))
	for i, rec := range rows {
		owners[i] = valuesAt(rec, at)
	}
	n, err := u.unpairAll(ctx, pt, owners)
	return n, err
}
