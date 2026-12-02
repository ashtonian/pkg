package quarrymem

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Update runs the update under the writer (executor.write), deciding what
// the SQL providers' statements decide (internal/sqlplan.CompileUpdate),
// in the order they decide it:
//
//  1. the patch is composed (backend.UpdateOptions.Compose) and refused if
//     it assigns a key or the tenant (backend.Resource.CheckUpdate), before
//     the writer is waited for;
//  2. the targets are selected: by key, each found in O(log n), or by a
//     scan of the table for a filter, held to req.Where with its relations
//     and memberships resolved once under req.Relations;
//  3. the composed patch is applied to each target's stored values
//     (patch.ComposedPatch.Apply), in key order: the first target that
//     does not hold what a member operation needs fails the update with
//     that operation's error, before anything is written;
//  4. with SkipUnchanged, a target the patch's columns leave as they are is
//     not written;
//  5. the rows written go to the sink as changed and the others as
//     unchanged (backend.UpdateSink), then the relation changes are made
//     for the keys of both, as patch.RenderRelationOp's statements make
//     them (relate).
//
// A failure names its part as the SQL providers name their statements:
// owner for the targets and their writes, relations for the membership
// changes. A target a member operation does not apply to fails with the
// operation's own error, as the SQL providers' conflict statement does.
func (e executor) Update(ctx context.Context, req backend.UpdateRequest, sink backend.UpdateSink) error {
	res := req.Resource
	update, err := req.Options.Compose(req.Patch)
	if err != nil {
		return err
	}
	err = res.CheckUpdate(update)
	if err != nil {
		return err
	}
	op := e.request(res.Table, req.Op())
	writeErr := e.write(ctx, op, func(w *write) error {
		u, err := e.updater(w, res, req.Relations)
		if err != nil {
			return err
		}
		err = runStage(ctx, op, core.StageOwner, "", func(ctx context.Context, span backend.StageSpan) error {
			where, err := u.resolve(ctx, req.Where)
			if err != nil {
				return err
			}
			targets, err := u.targets(ctx, where, req.Keys)
			if err != nil {
				return err
			}
			// The writer is the only one, so the targets read are the ones
			// written: the bound is checked once, before anything is.
			if req.MaxRows > 0 && len(targets) > req.MaxRows {
				err = refuse(backend.TooManyRows(res.Table, req.MaxRows))
				return err
			}
			if req.Judged {
				// The sink keeps the targets and splits off the rows
				// the update leaves (backend.UpdateSink.Split), as a SQL
				// provider's Current lets it.
				err = u.scan(sink.Targets, targets)
				if err != nil {
					return err
				}
				err = sink.Judge()
				if err != nil {
					refused := refuse(err)
					return refused
				}
			}
			changed, unchanged, err := u.apply(ctx, update, targets, req.Options.SkipUnchanged, -1)
			if err != nil {
				return err
			}
			span.SetRows(int64(len(changed) + len(unchanged)))
			err = u.scan(sink.Changed, changed)
			if err != nil || req.Judged {
				return err
			}
			err = u.scan(sink.Unchanged, unchanged)
			return err
		})
		if err != nil {
			return err
		}
		err = sink.Split()
		relationOps := update.RelationOps()
		if err != nil || len(relationOps) == 0 {
			return err
		}
		changedKeys, unchangedKeys, err := sink.Keys()
		if err != nil {
			return err
		}
		if res.Version == "" {
			owners := slices.Concat(changedKeys, unchangedKeys)
			for _, rel := range relationOps {
				err = runStage(ctx, op, core.StageRelations, "", func(ctx context.Context, span backend.StageSpan) error {
					n, relateErr := u.relate(ctx, rel, owners)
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
		err = u.relateVersioned(ctx, op, relationOps, changedKeys, unchangedKeys, sink)
		return err
	})
	return writeErr
}

// relateVersioned changes the memberships of a resource with a version
// column, as the SQL providers do: each owner's changes apart, so the pairs
// each changes say whose memberships changed, then the version of each such
// owner whose columns the update did not write moves one up (bump), and
// the sink takes it as a changed row (backend.UpdateSink.Bumped).
func (u *updater) relateVersioned(ctx context.Context, op backend.Request, relationOps []patch.RelationPatchOp, changed, unchanged []core.Key, sink backend.UpdateSink) error {
	moved := make([]bool, len(unchanged))
	for _, rel := range relationOps {
		err := runStage(ctx, op, core.StageRelations, "", func(ctx context.Context, span backend.StageSpan) error {
			var total int64
			for _, owner := range changed {
				n, err := u.relate(ctx, rel, []core.Key{owner})
				if err != nil {
					return err
				}
				total += n
			}
			for i, owner := range unchanged {
				n, err := u.relate(ctx, rel, []core.Key{owner})
				if err != nil {
					return err
				}
				total += n
				moved[i] = moved[i] || n > 0
			}
			span.SetRows(total)
			sink.RelationRows(total)
			return nil
		})
		if err != nil {
			return err
		}
	}
	var bumped []core.Key
	for i, owner := range unchanged {
		if moved[i] {
			bumped = append(bumped, owner)
		}
	}
	if len(bumped) == 0 {
		return nil
	}
	err := runStage(ctx, op, core.StageVersion, "", func(ctx context.Context, span backend.StageSpan) error {
		rows, err := u.bump(bumped)
		if err != nil {
			return err
		}
		span.SetRows(int64(len(rows)))
		err = u.scan(sink.Bumped, rows)
		return err
	})
	return err
}

// bump moves the version column of the rows with keys owners one up, as
// sqlplan.Bump does on a SQL provider, and returns them as it left them.
// The owners are rows the update reached, so a key with no row is the
// writer's defect.
func (u *updater) bump(owners []core.Key) ([]*record, error) {
	pos, ok := u.def.index[u.res.Version]
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: no resource declares the version column %s", u.def.name, u.res.Version)
		return nil, err
	}
	versionColumn := u.def.columns[pos]
	t := u.w.rows(u.def.name)
	current := make([]*record, 0, len(owners))
	next := make([]*record, 0, len(owners))
	for _, owner := range owners {
		probe, err := u.def.probe(owner)
		if err != nil {
			return nil, err
		}
		var rec *record
		if t != nil {
			rec, ok = t.Get(probe)
		}
		if rec == nil || !ok {
			err = fmt.Errorf("quarrymem: table %q: the update's owner %v has no row", u.def.name, owner)
			return nil, err
		}
		stored := reflect.ValueOf(rec.value(pos))
		if !stored.CanInt() {
			err = fmt.Errorf("quarrymem: table %q: version column %s holds %T, not an integer", u.def.name, versionColumn.name, rec.value(pos))
			return nil, err
		}
		version, err := core.StorageValue(versionColumn.typ, stored.Int()+1)
		if err != nil {
			err = fmt.Errorf("quarrymem: table %q: version column %s: %w", u.def.name, versionColumn.name, err)
			return nil, err
		}
		moved, err := u.def.rewritten(rec, []int{pos}, []any{version})
		if err != nil {
			return nil, err
		}
		current = append(current, rec)
		next = append(next, moved)
	}
	for i, rec := range next {
		err := u.w.unindex(u.def, current[i:i+1])
		if err != nil {
			return nil, err
		}
		err = u.w.index(u.def, rec, -1)
		if err != nil {
			return nil, err
		}
	}
	mt := u.w.mutable(u.def)
	for _, rec := range next {
		mt.Set(rec)
	}
	return next, nil
}

// UpdateBatch runs the batch under the writer, as the SQL providers run
// its statements (internal/sqlplan.CompileBatch): every row's patch is
// composed and admitted (backend.Resource.CheckBatchRow) before the writer
// is waited for; every row's target is then found by its key, in O(log n),
// and held to the row's filter, and the targets go to the sink as one part
// (backend.BatchSink.Targets), which refuses the batch unless every key
// found its row (Check) before anything is written. Each row's patch is
// then applied to its target, a row the patch's columns leave as they are
// skipped with SkipUnchanged, and the rows written go to the sink. A batch
// of no rows reads nothing.
func (e executor) UpdateBatch(ctx context.Context, req backend.UpdateBatchRequest, sink backend.BatchSink) error {
	if len(req.Rows) == 0 {
		return nil
	}
	res := req.Resource
	updates := make([]*patch.ComposedPatch, len(req.Rows))
	keys := make([]core.Key, len(req.Rows))
	for i, row := range req.Rows {
		update, err := req.Options.Compose(row.Patch)
		if err != nil {
			return err
		}
		err = res.CheckBatchRow(row.Key, update)
		if err != nil {
			return err
		}
		updates[i], keys[i] = update, row.Key
	}
	op := e.request(res.Table, core.OperationUpdateBatch)
	err := e.write(ctx, op, func(w *write) error {
		u, err := e.updater(w, res, req.Relations)
		if err != nil {
			return err
		}
		found := make([]*record, len(req.Rows))
		err = runStage(ctx, op, core.StageCurrent, "", func(ctx context.Context, span backend.StageSpan) error {
			var targets []*record
			for i, row := range req.Rows {
				where, err := u.resolve(ctx, row.Where)
				if err != nil {
					return err
				}
				rec, err := u.target(where, row.Key)
				if err != nil {
					return err
				}
				if rec != nil {
					found[i] = rec
					targets = append(targets, rec)
				}
			}
			span.SetRows(int64(len(targets)))
			scanErr := u.scan(func(rows backend.Rows) error {
				err := sink.Targets(keys, rows)
				return err
			}, targets)
			return scanErr
		})
		if err != nil {
			return err
		}
		err = sink.Check()
		if err != nil {
			return err
		}
		err = runStage(ctx, op, core.StageOwner, "", func(ctx context.Context, span backend.StageSpan) error {
			var changed []*record
			for i, rec := range found {
				if rec == nil {
					continue
				}
				written, _, applyErr := u.apply(ctx, updates[i], []*record{rec}, req.Options.SkipUnchanged, i)
				if applyErr != nil {
					return applyErr
				}
				changed = append(changed, written...)
			}
			span.SetRows(int64(len(changed)))
			scanErr := u.scan(func(rows backend.Rows) error {
				err := sink.Changed(0, rows)
				return err
			}, changed)
			return scanErr
		})
		if err != nil {
			return err
		}
		err = sink.Split()
		return err
	})
	return err
}

// updater is one update or batch of a resource's table, in a write: its
// reads, relation lookups included, see what the write has written.
type updater struct {
	db     *Database
	w      *write
	res    *backend.Resource
	def    *tableDef
	reader *rowReader
	scope  filter.RelationScope
	lookup lookup
}

func (e executor) updater(w *write, res *backend.Resource, scope filter.RelationScope) (*updater, error) {
	def, ok := e.db.catalog.table(res.Table)
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: no resource declares it", res.Table)
		return nil, err
	}
	u := &updater{db: e.db, w: w, res: res, def: def, reader: newRowReader(def), scope: scope, lookup: lookup{catalog: e.db.catalog, view: w}}
	return u, nil
}

// resolve is where, a filter over the resource's table, with its relations
// and memberships resolved under the update's scope and compiled, so each
// row is evaluated without a lookup. A filter holding raw SQL is refused
// (refuse).
func (u *updater) resolve(ctx context.Context, where *filter.FilterAST) (filter.CompiledFilter, error) {
	if where == nil {
		return filter.CompiledFilter{}, nil
	}
	err := checkEvaluable(u.res.Table, where.Root)
	if err != nil {
		err = refuse(err)
		return filter.CompiledFilter{}, err
	}
	resolved, err := filter.ResolveMemberships(ctx, filter.NewParsedFilterFor(u.res.Schema, where), u.lookup, filter.ResolveRelationScope(u.scope))
	if err != nil {
		return filter.CompiledFilter{}, err
	}
	compiledFilter, err := compiled(u.def, resolved.AST())
	return compiledFilter, err
}

// targets are the rows where selects, in key order: those of keys, each
// looked up by key, or, for no keys, those a scan of the table finds.
func (u *updater) targets(ctx context.Context, where filter.CompiledFilter, keys []core.Key) ([]*record, error) {
	t := u.w.rows(u.def.name)
	if t == nil {
		return nil, nil
	}
	if len(keys) > 0 {
		var out []*record
		for _, k := range keys {
			rec, err := u.target(where, k)
			if err != nil {
				return nil, err
			}
			if rec != nil {
				out = append(out, rec)
			}
		}
		cmp := func(a, b *record) int {
			cmp := compareKeys(a.keys, b.keys)
			return cmp
		}
		slices.SortFunc(out, cmp)
		targets := slices.CompactFunc(out, func(a, b *record) bool {
			eq := cmp(a, b) == 0
			return eq
		})
		return targets, nil
	}
	var out []*record
	var err error
	n := 0
	t.Scan(func(rec *record) bool {
		n++
		if n%checkEvery == 0 {
			err = ctx.Err()
			if err != nil {
				return false
			}
		}
		var ok bool
		ok, err = u.reader.evaluate(where, rec)
		if err != nil {
			return false
		}
		if ok {
			out = append(out, rec)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// target is the row of key that where selects, nil for none.
func (u *updater) target(where filter.CompiledFilter, key core.Key) (*record, error) {
	t := u.w.rows(u.def.name)
	if t == nil {
		return nil, nil
	}
	probe, err := u.def.probe(key)
	if err != nil {
		return nil, err
	}
	rec, ok := t.Get(probe)
	if !ok {
		return nil, nil
	}
	ok, err = u.reader.evaluate(where, rec)
	if err != nil || !ok {
		return nil, err
	}
	return rec, nil
}

// apply applies update to each target's stored values and writes the rows
// it changes, all or none: the targets it wrote, as it left them, and
// those it left, which are every target when it assigns no column. A
// target the patch does not apply to is the patch's refusal (refuse), a
// *core.Error; a stored value the patch cannot read fails the owner
// part. Once every row is written, a row naming no row through an
// enforced reference is refused (holdReferences), and so is a row others
// name by unique columns the update rewrote (restrictRewritten), by row,
// the write's index of the batch row, -1 for none.
func (u *updater) apply(ctx context.Context, update *patch.ComposedPatch, targets []*record, skipUnchanged bool, row int) (changed, unchanged []*record, err error) {
	if !update.Assigns() || len(targets) == 0 {
		return nil, targets, nil
	}
	columns := update.Columns()
	at := make([]int, len(columns))
	for i, c := range columns {
		pos, ok := u.def.index[c]
		if !ok {
			err = fmt.Errorf("quarrymem: table %q: no resource declares the column %s the update assigns", u.def.name, c)
			return nil, nil, err
		}
		at[i] = pos
	}
	var replaced []*record
	for _, rec := range targets {
		write, err := update.Apply(u.reader.bareOf(rec))
		if err != nil {
			_, refused := errors.AsType[*core.Error](err)
			if refused {
				err = refuse(err)
				return nil, nil, err
			}
			return nil, nil, err
		}
		if skipUnchanged && !write.Changed {
			unchanged = append(unchanged, rec)
			continue
		}
		next, err := u.def.rewritten(rec, at, write.Values)
		if err != nil {
			return nil, nil, err
		}
		changed = append(changed, next)
		replaced = append(replaced, rec)
	}
	if len(changed) == 0 {
		return changed, unchanged, nil
	}
	// Each target leaves the unique indexes and its rewritten row joins
	// them in turn, in key order, so a row taking a value another target
	// holds until its own turn is refused: SQLite, PostgreSQL and
	// CockroachDB check a constraint that is not deferred row by row.
	for i, rec := range changed {
		err = u.w.unindex(u.def, replaced[i:i+1])
		if err != nil {
			return nil, nil, err
		}
		err = u.w.index(u.def, rec, row)
		if err != nil {
			return nil, nil, err
		}
	}
	t := u.w.mutable(u.def)
	for _, rec := range changed {
		t.Set(rec)
	}
	err = u.w.holdReferences(u.db.catalog, u.res, u.def, changed, replaced, func(int) int { return row })
	if err != nil {
		return nil, nil, err
	}
	err = u.restrictRewritten(ctx, replaced, changed)
	if err != nil {
		return nil, nil, err
	}
	return changed, unchanged, nil
}

// rewritten is rec with values at the positions at, each a value in its
// column's storage form that the column can hold (checkHolds).
func (def *tableDef) rewritten(rec *record, at []int, values []any) (*record, error) {
	next := &record{values: make([]any, len(def.columns)), keys: rec.keys}
	copy(next.values, rec.values)
	rekeyed := false
	for i, pos := range at {
		c := def.columns[pos]
		err := checkHolds(c.typ, values[i])
		if err != nil {
			err = fmt.Errorf("column %s: %w", c.name, err)
			return nil, err
		}
		next.values[pos] = holding(c.typ, values[i])
		rekeyed = rekeyed || slices.Contains(def.key, pos)
	}
	if rekeyed {
		keys, err := def.keyOf(next)
		if err != nil {
			return nil, err
		}
		next.keys = keys
	}
	return next, nil
}

// scan hands records to read, a sink's scan, over the resource's Columns.
func (u *updater) scan(read func(backend.Rows) error, records []*record) error {
	r, err := newRows(u.def, u.res.Columns, records)
	if err != nil {
		return err
	}
	err = read(r)
	return err
}
