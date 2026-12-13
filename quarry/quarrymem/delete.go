package quarrymem

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
// it to does, whatever the referencing row's deleted column, and within
// the deleted row's tenant when the relation pairs the tenants:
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
		pair := tenantPair{referenced: tables[def.name].Tenant, referencing: rel.TenantColumn}
		if rel.OnDelete != core.DeleteCascade && rel.OnDelete != core.DeleteSetNull {
			named, err := u.referenced(ctx, def, rows, child, rel, pair)
			if err != nil {
				return err
			}
			if named {
				err = &core.ConstraintError{Table: u.res.Table, Kind: core.ConstraintReference, Columns: slices.Clone(rel.SourceColumns), Index: -1}
				return err
			}
			continue
		}
		referencing, err := u.referencing(ctx, def, rows, child, rel, pair)
		if err != nil {
			return err
		}
		if len(referencing) == 0 {
			continue
		}
		if rel.OnDelete == core.DeleteSetNull {
			err = u.setNull(child, referencing, rel.SourceColumns)
			if err != nil {
				return err
			}
			continue
		}
		*removed = append(*removed, removal{def: child, rows: referencing})
		err = u.cascade(ctx, child, referencing, tables, removed)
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
// OwnerColumns (eachReferencing), in key order.
func (u *updater) referencing(ctx context.Context, def *tableDef, rows []*record, child *tableDef, rel *core.RelationSchema, pair tenantPair) ([]*record, error) {
	var out []*record
	err := u.eachReferencing(ctx, def, rows, child, rel, pair, func(rec *record) bool {
		out = append(out, rec)
		return true
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b *record) int {
		order := compareKeys(a.keys, b.keys)
		return order
	})
	return out, nil
}

// referenced reports whether a row of child, rel's JoinTable, names one of
// rows, def's (eachReferencing): a restrict needs one, not every one.
func (u *updater) referenced(ctx context.Context, def *tableDef, rows []*record, child *tableDef, rel *core.RelationSchema, pair tenantPair) (bool, error) {
	named := false
	err := u.eachReferencing(ctx, def, rows, child, rel, pair, func(*record) bool {
		named = true
		return false
	})
	return named, err
}

// eachReferencing calls fn with each row of child, rel's JoinTable, whose
// foreign key, rel's SourceColumns, holds what one of rows, def's, holds
// in rel's OwnerColumns, and in its tenant column one of rows' tenant
// when pair pairs the tenants, until fn returns false. It finds them
// through child's index of the foreign key (tableDef.foreignKeys), in
// O(log n) a row of rows, comparing values as the foreign key's columns
// hold them. A foreign key holding NULL names no row, nor does one of rows
// holding a value the foreign key's column cannot hold.
func (u *updater) eachReferencing(ctx context.Context, def *tableDef, rows []*record, child *tableDef, rel *core.RelationSchema, pair tenantPair, fn func(rec *record) bool) error {
	t := u.w.rows(child.name)
	if t == nil {
		return nil
	}
	tenants, err := pair.positions(def, child)
	if err != nil {
		return err
	}
	ix, indexed := child.foreignKey(rel.SourceColumns)
	if !indexed {
		err := fmt.Errorf("quarrymem: table %q: no index of its foreign key (%s): no declared relation finds its rows by it", child.name, strings.Join(rel.SourceColumns, ", "))
		return err
	}
	index, err := u.w.indexTree(child, ix)
	if err != nil {
		return err
	}
	// referenced are the positions in def of the columns each indexed
	// column of the foreign key references, in the index's order.
	ownerColumns := rel.OwnerColumns()
	names := make([]string, len(ix.names))
	for i, name := range ix.names {
		names[i] = ownerColumns[slices.Index(rel.SourceColumns, name)]
	}
	referenced, err := def.positions(names)
	if err != nil {
		return err
	}
	more := true
	for n, rec := range rows {
		if n%checkEvery == 0 {
			err = ctx.Err()
			if err != nil {
				return err
			}
		}
		values, held := ix.scalarsOf(child, valuesAt(rec, referenced))
		if !held {
			continue
		}
		var tenantErr error
		ix.eachRow(index, values, func(key []core.Scalar) bool {
			row, found := t.Get(&record{keys: key})
			if !found {
				return more
			}
			held, sameErr := tenants.same(rec, row)
			if sameErr != nil {
				tenantErr = sameErr
				return false
			}
			if held {
				more = fn(row)
			}
			return more
		})
		if tenantErr != nil {
			return tenantErr
		}
		if !more {
			return nil
		}
	}
	return nil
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
