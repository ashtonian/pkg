//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The cases of Resource.Delete and Resource.Restore: rows soft-deleted and
// brought back, rows deleted with their pairs, the keys a delete reaches
// no row of, the bound a filter target is held to, and what a hard delete
// does to a has-many's rows.

// deleteFixture is a fresh database of cr_items holding i0 (tagged red
// and blue), i1 (tagged red) and i2 (closed) of t1, d0 of t1 deleted and
// tagged red, and o0 of t2, each written an hour before createClock, the
// resource clock a delete or a restore stamps; and cr_tags: t1's red and
// blue, t2's other.
type deleteFixture struct {
	p     *quarry.Provider
	db    *sql.DB
	items *quarry.Resource[createdItem]
}

// deleteWritten is when a delete fixture's rows were written.
var deleteWritten = createClock.Add(-time.Hour) //nolint:gochecknoglobals // a constant instant; time.Time has no constant form

// openDeletes opens a delete fixture on b.
func openDeletes(t *testing.T, b sqlBackend) deleteFixture {
	t.Helper()
	p, db := b.open(t)
	at := deleteWritten
	b.load(t, db, createdItemTable(), [][]any{
		{"i0", "t1", "zero", "s0", "open", 1, nil, nil, at, at, nil},
		{"i1", "t1", "one", "s1", "open", 1, nil, nil, at, at, nil},
		{"i2", "t1", "two", nil, "closed", 1, nil, nil, at, at, nil},
		{"d0", "t1", "deleted", nil, "open", 1, nil, nil, at, at, at},
		{"o0", "t2", "other", nil, "open", 1, nil, nil, at, at, nil},
	})
	b.load(t, db, createdTagTable(), [][]any{{"red", "t1", nil}, {"blue", "t1", nil}, {"other", "t2", nil}})
	b.load(t, db, createdItemTagTable(), [][]any{{"i0", "red", "t1"}, {"i0", "blue", "t1"}, {"i1", "red", "t1"}, {"d0", "red", "t1"}})
	items := bindCreatedItems[createdItem](t, p, nil, quarry.Writable())
	require.NoError(t, p.Check(t.Context()))
	f := deleteFixture{p: p, db: db, items: items}
	return f
}

// states are cr_items' rows, each its id, and " deleted" after it for a
// soft-deleted row, sorted.
func (f deleteFixture) states(t *testing.T, b sqlBackend) []string {
	t.Helper()
	var states []string
	for _, row := range b.tableRows(t, f.db, "cr_items", "id", "deleted_at") {
		state := columnText(t, row[0])
		if row[1] != nil {
			state += " deleted"
		}
		states = append(states, state)
	}
	slices.Sort(states)
	return states
}

// pairs are cr_item_tags' pairs as "item:tag@tenant", sorted.
func (f deleteFixture) pairs(t *testing.T, b sqlBackend) []string {
	t.Helper()
	pairs := createFixture{db: f.db}.pairs(t, b)
	return pairs
}

// parsedFilter is f, a filter map, parsed by r.
func parsedFilter[T any](t *testing.T, r *quarry.Resource[T], f map[string]any) *filter.ParsedFilter {
	t.Helper()
	parsed, err := r.ParseFilterMap(f)
	require.NoError(t, err)
	return parsed
}

// keyTexts are keys, each of one text column, as their text.
func keyTexts(t *testing.T, keys []quarry.Key) []string {
	t.Helper()
	texts := make([]string, len(keys))
	for i, k := range keys {
		require.Len(t, k, 1)
		texts[i] = columnText(t, k[0])
	}
	return texts
}

// deleteSoftDeletes: on a resource with a deleted column, a delete stamps
// the deleted column and UpdatedAt of the live rows of its tenant it
// targets with the resource clock's instant, and leaves their pairs. The
// keys it reaches no row of are missing, each once, in the order given:
// another tenant's, one deleted already, none. RequireAll refuses a delete
// one of whose keys is missing, deleting nothing; a filter target deletes
// the rows it matches. A widening scope or no target is refused.
func deleteSoftDeletes(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}

		res, err := f.items.Delete(ctx, quarry.ByKeys(quarry.Key{"i0"}, quarry.Key{"nope"}, quarry.Key{"o0"}, quarry.Key{"d0"}, quarry.Key{"i0"}), t1)
		require.NoError(t, err)
		require.Len(t, res.Deleted, 1)
		deleted := res.Deleted[0]
		assert.Equal(t, "i0", deleted.ID)
		require.NotNil(t, deleted.DeletedAt)
		assert.True(t, createClock.Equal(*deleted.DeletedAt), "the deleted column holds the resource clock's instant: %v", deleted.DeletedAt)
		assert.True(t, createClock.Equal(deleted.UpdatedAt), "UpdatedAt is stamped at the same instant: %v", deleted.UpdatedAt)
		assert.Equal(t, []string{"nope", "o0", "d0"}, keyTexts(t, res.Missing))
		assert.Zero(t, res.RelationRows)
		assert.Equal(t, []string{"d0 deleted", "i0 deleted", "i1", "i2", "o0"}, f.states(t, b))
		assert.Equal(t, []string{"d0:red@t1", "i0:blue@t1", "i0:red@t1", "i1:red@t1"}, f.pairs(t, b), "a soft delete leaves the pairs")

		res, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"i0"}), t1)
		require.NoError(t, err)
		assert.Empty(t, res.Deleted)
		assert.Equal(t, []string{"i0"}, keyTexts(t, res.Missing), "a row deleted already is missing")

		_, err = f.items.Delete(ctx, quarry.ByKeys(quarry.Key{"i1"}, quarry.Key{"nope"}), t1, quarry.RequireAll())
		require.ErrorIs(t, err, quarry.ErrNotFound)
		assert.Contains(t, f.states(t, b), "i1", "a refused delete deletes nothing")
		res, err = f.items.Delete(ctx, quarry.ByKeys(quarry.Key{"i1"}), t1, quarry.RequireAll())
		require.NoError(t, err)
		assert.Len(t, res.Deleted, 1)

		res, err = f.items.Delete(ctx, quarry.ByFilter(parsedFilter(t, f.items, map[string]any{"state": "closed"})), t1)
		require.NoError(t, err)
		require.Len(t, res.Deleted, 1)
		assert.Equal(t, "i2", res.Deleted[0].ID)
		assert.Empty(t, res.Missing, "a filter target names no key")
		assert.Equal(t, []string{"d0 deleted", "i0 deleted", "i1 deleted", "i2 deleted", "o0"}, f.states(t, b))

		for _, tc := range []struct {
			name   string
			target quarry.Target
			scope  quarry.Scope
			want   error
		}{
			{"deleted rows", quarry.ByKey(quarry.Key{"o0"}), quarry.Scope{Tenant: "t2", IncludeDeleted: true}, quarry.ErrWriteScope},
			{"governance", quarry.ByKey(quarry.Key{"o0"}), quarry.Scope{Tenant: "t2", Governance: &filter.PolicyConstraints{}}, quarry.ErrWriteScope},
			{"no target", quarry.Target{}, quarry.Scope{Tenant: "t2"}, quarry.ErrNoTarget},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.items.Delete(ctx, tc.target, tc.scope)
				require.ErrorIs(t, err, tc.want)
			})
		}
		assert.Contains(t, f.states(t, b), "o0")
	})
}

// deleteHardRemovesThePairs: Hard deletes the rows of its tenant it
// targets and their pairs, counted, leaving the other rows' pairs. A
// soft-deleted row is missing unless the scope includes deleted rows,
// under which Hard purges it. A hard delete writes no column, so it takes
// no stamp, and Governance is refused.
func deleteHardRemovesThePairs(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}

		res, err := f.items.Delete(ctx, quarry.ByKeys(quarry.Key{"i0"}, quarry.Key{"o0"}), t1, quarry.Hard())
		require.NoError(t, err)
		require.Len(t, res.Deleted, 1)
		assert.Equal(t, "i0", res.Deleted[0].ID)
		assert.Nil(t, res.Deleted[0].DeletedAt, "the row as it stood")
		assert.True(t, deleteWritten.Equal(res.Deleted[0].UpdatedAt), "the row as it stood: %v", res.Deleted[0].UpdatedAt)
		assert.Equal(t, []string{"o0"}, keyTexts(t, res.Missing))
		assert.Equal(t, int64(2), res.RelationRows)
		assert.Equal(t, []string{"d0 deleted", "i1", "i2", "o0"}, f.states(t, b))
		assert.Equal(t, []string{"d0:red@t1", "i1:red@t1"}, f.pairs(t, b))

		res, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"d0"}), t1, quarry.Hard())
		require.NoError(t, err)
		assert.Empty(t, res.Deleted)
		assert.Equal(t, []string{"d0"}, keyTexts(t, res.Missing), "a soft-deleted row is out of a live scope")
		res, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"d0"}), quarry.Scope{Tenant: "t1", IncludeDeleted: true}, quarry.Hard())
		require.NoError(t, err)
		require.Len(t, res.Deleted, 1, "IncludeDeleted purges it")
		assert.Equal(t, int64(1), res.RelationRows)
		assert.Equal(t, []string{"i1", "i2", "o0"}, f.states(t, b))
		assert.Equal(t, []string{"i1:red@t1"}, f.pairs(t, b))

		_, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"i1"}), t1, quarry.Hard(), quarry.Stamp("updated_at", createClock))
		require.ErrorContains(t, err, "a hard delete writes no column")
		_, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"i1"}), quarry.Scope{Tenant: "t1", Governance: &filter.PolicyConstraints{}}, quarry.Hard())
		require.ErrorIs(t, err, quarry.ErrWriteScope)
		assert.Equal(t, []string{"i1", "i2", "o0"}, f.states(t, b))
	})
}

// deleteHoldsItsBound: a filter target matching more rows than the call's
// MaxRows fails the delete, soft or hard, with ErrTooManyRows, deleting
// none; a target naming more keys is refused before anything runs.
func deleteHoldsItsBound(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		open := quarry.ByFilter(parsedFilter(t, f.items, map[string]any{"state": "open"}))
		bound := quarry.WithLimits(quarry.Limits{MaxRows: 1})
		for _, tc := range []struct {
			name   string
			target quarry.Target
			opts   []quarry.DeleteOption
		}{
			{"a soft delete", open, []quarry.DeleteOption{bound}},
			{"a hard delete", open, []quarry.DeleteOption{bound, quarry.Hard()}},
			{"more keys", quarry.ByKeys(quarry.Key{"i0"}, quarry.Key{"i1"}), []quarry.DeleteOption{bound}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := f.items.Delete(ctx, tc.target, t1, tc.opts...)
				require.ErrorIs(t, err, quarry.ErrTooManyRows)
			})
		}
		assert.Equal(t, []string{"d0 deleted", "i0", "i1", "i2", "o0"}, f.states(t, b))
		assert.Len(t, f.pairs(t, b), 4)

		res, err := f.items.Delete(ctx, open, t1, quarry.WithLimits(quarry.Limits{MaxRows: 2}))
		require.NoError(t, err)
		assert.Len(t, res.Deleted, 2, "a filter within its bound")
	})
}

// restoreBringsRowsBack: a restore clears the deleted column of the rows of
// its tenant it targets and stamps their UpdatedAt; a live target row is
// unchanged and keeps its stamp; another tenant's row is in neither split.
// A filter target is held to its bound. IncludeDeleted is implied;
// Governance is refused.
func restoreBringsRowsBack(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}

		res, err := f.items.Restore(ctx, quarry.ByKeys(quarry.Key{"d0"}, quarry.Key{"i0"}, quarry.Key{"o0"}), t1)
		require.NoError(t, err)
		require.Len(t, res.Changed, 1)
		restored := res.Changed[0]
		assert.Equal(t, "d0", restored.ID)
		assert.Nil(t, restored.DeletedAt)
		assert.True(t, createClock.Equal(restored.UpdatedAt), "UpdatedAt is stamped: %v", restored.UpdatedAt)
		require.Len(t, res.Unchanged, 1)
		assert.Equal(t, "i0", res.Unchanged[0].ID)
		assert.True(t, deleteWritten.Equal(res.Unchanged[0].UpdatedAt), "a live row keeps its stamp: %v", res.Unchanged[0].UpdatedAt)
		assert.Equal(t, []string{"d0", "i0", "i1", "i2", "o0"}, f.states(t, b))
		assert.Contains(t, f.pairs(t, b), "d0:red@t1", "its pairs were never removed")

		_, err = f.items.Delete(ctx, quarry.ByKeys(quarry.Key{"i0"}, quarry.Key{"i1"}), t1)
		require.NoError(t, err)
		deleted := quarry.ByFilter(parsedFilter(t, f.items, map[string]any{"name": map[string]any{"$in": []string{"zero", "one"}}}))
		_, err = f.items.Restore(ctx, deleted, t1, quarry.WithLimits(quarry.Limits{MaxRows: 1}))
		require.ErrorIs(t, err, quarry.ErrTooManyRows)
		assert.Equal(t, []string{"d0", "i0 deleted", "i1 deleted", "i2", "o0"}, f.states(t, b), "a refused restore restores nothing")
		res, err = f.items.Restore(ctx, deleted, quarry.Scope{Tenant: "t1", IncludeDeleted: true})
		require.NoError(t, err)
		assert.Len(t, res.Changed, 2)

		_, err = f.items.Restore(ctx, quarry.ByKey(quarry.Key{"i0"}), quarry.Scope{Tenant: "t1", Governance: &filter.PolicyConstraints{}})
		require.ErrorIs(t, err, quarry.ErrWriteScope)
	})
}

// deleteStagesUnderItsOperation: a soft delete's stages, an update's, are
// reported as OperationDelete; a hard delete's as OperationDelete, its
// pairs' removal a relations stage; a restore's as OperationRestore.
func deleteStagesUnderItsOperation(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		recorder.take(t)
		only := func(op quarry.Operation, stages []observedStage) {
			t.Helper()
			require.NotEmpty(t, stages)
			for _, stage := range stages {
				assert.Contains(t, []quarry.Operation{op, quarry.OperationTransaction}, stage.Operation, "stage %s", stage.Name)
				assert.Equal(t, "cr_items", stage.Table, "stage %s", stage.Name)
			}
		}

		_, err := f.items.Delete(ctx, quarry.ByKey(quarry.Key{"i0"}), t1)
		require.NoError(t, err)
		only(quarry.OperationDelete, recorder.take(t))

		_, err = f.items.Restore(ctx, quarry.ByKey(quarry.Key{"i0"}), t1)
		require.NoError(t, err)
		only(quarry.OperationRestore, recorder.take(t))

		_, err = f.items.Delete(ctx, quarry.ByKey(quarry.Key{"i0"}), t1, quarry.Hard())
		require.NoError(t, err)
		stages := recorder.take(t)
		only(quarry.OperationDelete, stages)
		deletes := stagesNamed(stages, quarry.OperationDelete, quarry.StageDelete)
		require.Len(t, deletes, 1)
		assert.Equal(t, int64(1), deletes[0].Rows)
		relations := stagesNamed(stages, quarry.OperationDelete, quarry.StageRelations)
		require.Len(t, relations, 1)
		assert.Equal(t, int64(2), relations[0].Rows, "the pairs removed")
	}, observing(recorder))
}

// buildDeleteAndRestoreDescribeWhatRuns: BuildDelete and BuildRestore
// compile the statements Delete and Restore run, so each plan describes
// the stages the verb reports: a soft delete's as the update it runs,
// under OperationDelete; a hard delete's as its lock, where the dialect
// takes row locks, its pairs' removal and its DELETE; a restore's as its
// guarded update, under OperationRestore. A provider that compiles no SQL
// refuses both.
func buildDeleteAndRestoreDescribeWhatRuns(t *testing.T, engine Engine) {
	recorder := &stageRecorder{}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeletes(t, b)
		ctx := t.Context()
		t1 := quarry.Scope{Tenant: "t1"}
		i0 := quarry.ByKey(quarry.Key{"i0"})
		recorder.take(t)
		if !b.supports(SQLBuilders) {
			_, err := f.items.BuildDelete(i0, t1)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			_, err = f.items.BuildRestore(i0, t1)
			require.ErrorIs(t, err, quarry.ErrUnsupported)
			return
		}

		soft, err := f.items.BuildDelete(i0, t1)
		require.NoError(t, err)
		require.NotNil(t, soft.Soft)
		_, err = f.items.Delete(ctx, i0, t1)
		require.NoError(t, err)
		describesWhatRan(t, soft.Describe(), quarry.OperationDelete, recorder.take(t))

		restore, err := f.items.BuildRestore(i0, t1)
		require.NoError(t, err)
		require.NotNil(t, restore.Current, "a restore reads its targets, so a live row is left unchanged")
		_, err = f.items.Restore(ctx, i0, t1)
		require.NoError(t, err)
		describesWhatRan(t, restore.Describe(), quarry.OperationRestore, recorder.take(t))

		hard, err := f.items.BuildDelete(i0, t1, quarry.Hard())
		require.NoError(t, err)
		assert.Nil(t, hard.Soft)
		var locked []quarry.Key
		if hard.Lock != nil {
			locked = []quarry.Key{{"i0"}}
		}
		pairs, err := hard.Pairs(locked)
		require.NoError(t, err)
		assert.Len(t, pairs, 1)
		_, err = f.items.Delete(ctx, i0, t1, quarry.Hard())
		require.NoError(t, err)
		described := hard.Describe()
		describesWhatRan(t, described, quarry.OperationDelete, recorder.take(t))
		var names []quarry.StageName
		for _, stage := range described.Stages {
			names = append(names, stage.Name)
		}
		want := []quarry.StageName{quarry.StageLock, quarry.StageRelations, quarry.StageDelete}
		if b.engine == SQLite {
			want = want[1:]
		}
		assert.Equal(t, want, names)
	}, observing(recorder))
}

// describesWhatRan holds described to the stages a verb reported: its
// operation, and its statements in the order they ran, each binding the
// parameter types its plan describes; the provider's own stages, the wait
// for a connection and the transaction's statements, are no plan's. A
// stage compiled once the rows before it are known (an include, an
// update's relations, version and reread) is described once and without
// parameters, and stands for every statement of it that ran in a row; a
// write's statement bound to the rows its first statement (current, lock)
// locked is described without parameters too. The description carries none
// of the request's values, the tenant's or the key's.
func describesWhatRan(t *testing.T, described quarry.PlanDescription, op quarry.Operation, stages []observedStage) {
	t.Helper()
	assert.Equal(t, op, described.Operation)
	providers := []quarry.StageName{
		quarry.StageAcquire, quarry.StageBegin, quarry.StageSnapshot, quarry.StageSavepoint,
		quarry.StageReleaseSavepoint, quarry.StageRollbackToSavepoint, quarry.StageRollback, quarry.StageCommit,
	}
	statements := slices.DeleteFunc(slices.Clone(stages), func(s observedStage) bool {
		providerOwn := slices.Contains(providers, s.Name)
		return providerOwn
	})
	compiledLate := []quarry.StageName{quarry.StageInclude, quarry.StageRelations, quarry.StageVersion, quarry.StageReread}
	boundToLocked := []quarry.StageName{quarry.StageConflict, quarry.StageOwner, quarry.StageDelete}
	locks := false
	ran := 0
	for _, s := range described.Stages {
		inPlan := assert.Less(t, ran, len(statements), "the plan's stages %v, the verb's %v", described.Stages, stageNames(statements))
		if !inPlan {
			return
		}
		observed := statements[ran]
		assert.Equal(t, op, observed.Operation, "stage %q", s.Name)
		assert.Equal(t, observed.Name, s.Name, "the plan's stages %v, the verb's %v", described.Stages, stageNames(statements))
		assert.Equal(t, observed.Relation, s.Relation, "stage %q", s.Name)
		ran++
		if s.Name == quarry.StageCurrent || s.Name == quarry.StageLock {
			locks = true
		}
		if s.Params == nil && locks && slices.Contains(boundToLocked, s.Name) {
			continue
		}
		if s.Params == nil && slices.Contains(compiledLate, s.Name) {
			for ran < len(statements) && statements[ran].Name == s.Name && statements[ran].Relation == s.Relation {
				ran++
			}
			continue
		}
		assert.Equal(t, observed.Params, s.Params, "stage %q binds what its plan describes", s.Name)
	}
	assert.Equal(t, len(statements), ran, "the plan's stages %v, the verb's %v", described.Stages, stageNames(statements))
	raw, err := json.Marshal(described)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "t1", "a parameter is described by its type, never its value")
	assert.NotContains(t, string(raw), "i0", "a parameter is described by its type, never its value")
}

// The has-many fixture: dl_owners, whose rows dl_restricted's restrict
// the delete of (the default), dl_cascaded's go with (Cascade), with
// dl_grand's in turn, and dl_nulled's are set to NULL (SetNull); and
// dl_nodes, a tree whose children go with their parent.

type deleteOwner struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type deleteChild struct {
	ID      string `json:"id"       db:"id"       quarry:"filter,sort"`
	OwnerID string `json:"owner_id" db:"owner_id" quarry:"filter"`
}

type deleteGrandchild struct {
	ID      string `json:"id"       db:"id"       quarry:"filter,sort"`
	ChildID string `json:"child_id" db:"child_id" quarry:"filter"`
}

type deleteNullable struct {
	ID      string  `json:"id"       db:"id"       quarry:"filter,sort"`
	OwnerID *string `json:"owner_id" db:"owner_id" quarry:"filter"`
}

type deleteNode struct {
	ID       string  `json:"id"        db:"id"        quarry:"filter,sort"`
	ParentID *string `json:"parent_id" db:"parent_id" quarry:"filter"`
}

// childTable is a table of id and a foreign key, foreignKey, NOT NULL
// unless nullable, referencing references (id) ON DELETE onDelete; none
// for an empty onDelete.
func childTable(name, foreignKey string, nullable bool, references, onDelete string) sqlTable {
	fk := column[string](foreignKey)
	if !nullable {
		fk = fk.required()
	}
	table := sqlTable{name: name, key: []string{"id"}, columns: []sqlColumn{column[string]("id"), fk}}
	if onDelete != "" {
		table.foreign = []sqlForeign{{name: name + "_" + foreignKey, columns: []string{foreignKey}, references: references, referenced: []string{"id"}, onDelete: onDelete}}
	}
	return table
}

// ownerTable is a table of id alone.
func ownerTable(name string) sqlTable {
	table := sqlTable{name: name, key: []string{"id"}, columns: []sqlColumn{column[string]("id")}}
	return table
}

// deleteRules is a fresh has-many fixture: dl_owners a, whose r1
// restricts its delete; b, the owner of cascaded c1 (whose grandchild is
// g1) and c2, of nulled n1 and of orphaned o1, which no foreign key
// references; and c, the owner of cascaded c3 (whose grandchild is g2) and
// of nulled n2. dl_nodes: root, its child mid, mid's child leaf, and
// other.
type deleteRules struct {
	db     *sql.DB
	owners *quarry.Resource[deleteOwner]
	nodes  *quarry.Resource[deleteNode]
}

func openDeleteRules(t *testing.T, b sqlBackend) deleteRules {
	t.Helper()
	p, db := b.open(t)
	b.load(t, db, ownerTable("dl_owners"), [][]any{{"a"}, {"b"}, {"c"}})
	b.load(t, db, childTable("dl_restricted", "owner_id", false, "dl_owners", "NO ACTION"), [][]any{{"r1", "a"}})
	b.load(t, db, childTable("dl_cascaded", "owner_id", false, "dl_owners", "CASCADE"), [][]any{{"c1", "b"}, {"c2", "b"}, {"c3", "c"}})
	b.load(t, db, childTable("dl_grand", "child_id", false, "dl_cascaded", "CASCADE"), [][]any{{"g1", "c1"}, {"g2", "c3"}})
	b.load(t, db, childTable("dl_nulled", "owner_id", true, "dl_owners", "SET NULL"), [][]any{{"n1", "b"}, {"n2", "c"}})
	b.load(t, db, childTable("dl_orphaned", "owner_id", false, "", ""), [][]any{{"o1", "b"}})
	b.load(t, db, childTable("dl_nodes", "parent_id", true, "dl_nodes", "CASCADE"), [][]any{{"root", nil}, {"mid", "root"}, {"leaf", "mid"}, {"other", nil}})
	owners := quarry.MustDefine[deleteOwner]("dl_owners")
	restricted := quarry.MustDefine[deleteChild]("dl_restricted")
	cascaded := quarry.MustDefine[deleteChild]("dl_cascaded")
	grand := quarry.MustDefine[deleteGrandchild]("dl_grand")
	nulled := quarry.MustDefine[deleteNullable]("dl_nulled")
	orphaned := quarry.MustDefine[deleteChild]("dl_orphaned")
	nodes := quarry.MustDefine[deleteNode]("dl_nodes")
	model, err := quarry.NewModel(
		quarry.Related(owners, "restricted", quarry.HasMany(restricted, "owner_id")),
		quarry.Related(owners, "cascaded", quarry.HasMany(cascaded, "owner_id", quarry.OnDelete(quarry.Cascade))),
		quarry.Related(owners, "nulled", quarry.HasMany(nulled, "owner_id", quarry.OnDelete(quarry.SetNull))),
		quarry.Related(owners, "orphaned", quarry.HasMany(orphaned, "owner_id", quarry.OnDelete(quarry.Orphan))),
		quarry.Related(cascaded, "grandchildren", quarry.HasMany(grand, "child_id", quarry.OnDelete(quarry.Cascade))),
		quarry.Related(nodes, "children", quarry.HasMany(nodes, "parent_id", quarry.OnDelete(quarry.Cascade))),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	require.NoError(t, p.Check(t.Context()))
	f := deleteRules{db: db, owners: quarry.Of(bound, owners), nodes: quarry.Of(bound, nodes)}
	return f
}

// ids are the ids of table's rows, sorted.
func (f deleteRules) ids(t *testing.T, b sqlBackend, table string) []string {
	t.Helper()
	var ids []string
	for _, row := range b.tableRows(t, f.db, table, "id") {
		ids = append(ids, columnText(t, row[0]))
	}
	slices.Sort(ids)
	return ids
}

// links are table's rows as "id:fk", fk the text of its column foreignKey,
// empty for NULL, sorted.
func (f deleteRules) links(t *testing.T, b sqlBackend, table, foreignKey string) []string {
	t.Helper()
	var links []string
	for _, row := range b.tableRows(t, f.db, table, "id", foreignKey) {
		link := columnText(t, row[0]) + ":"
		if row[1] != nil {
			link += columnText(t, row[1])
		}
		links = append(links, link)
	}
	slices.Sort(links)
	return links
}

// deleteCarriesOutTheRules: a hard delete of an owner whose has-many rows
// restrict it fails with a *ConstraintError of kind ConstraintReference,
// deleting nothing; one whose rows cascade deletes them, and their own
// cascading rows in turn, to any depth of a tree; one whose rows are set
// to NULL leaves them without an owner; and one whose rows are orphaned
// leaves them naming it. The SQL providers leave each rule to the schema;
// the memory provider carries it out.
func deleteCarriesOutTheRules(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		f := openDeleteRules(t, b)
		ctx := t.Context()

		_, err := f.owners.Delete(ctx, quarry.ByKey(quarry.Key{"a"}), quarry.Scope{})
		violation, ok := errors.AsType[*quarry.ConstraintError](err)
		require.True(t, ok, "a restricted delete is a constraint violation: %v", err)
		assert.Equal(t, quarry.ConstraintReference, violation.Kind)
		assert.Equal(t, "dl_owners", violation.Table)
		assert.Equal(t, []string{"a", "b", "c"}, f.ids(t, b, "dl_owners"), "nothing is deleted")
		assert.Equal(t, []string{"r1:a"}, f.links(t, b, "dl_restricted", "owner_id"))

		res, err := f.owners.Delete(ctx, quarry.ByKeys(quarry.Key{"b"}, quarry.Key{"c"}), quarry.Scope{})
		require.NoError(t, err)
		assert.Len(t, res.Deleted, 2)
		assert.Equal(t, []string{"a"}, f.ids(t, b, "dl_owners"))
		assert.Empty(t, f.links(t, b, "dl_cascaded", "owner_id"))
		assert.Empty(t, f.links(t, b, "dl_grand", "child_id"), "a cascade carries on through its rows' own rules")
		assert.Equal(t, []string{"n1:", "n2:"}, f.links(t, b, "dl_nulled", "owner_id"))
		assert.Equal(t, []string{"o1:b"}, f.links(t, b, "dl_orphaned", "owner_id"), "an orphaned row keeps the key of the owner it named")

		_, err = f.nodes.Delete(ctx, quarry.ByKey(quarry.Key{"root"}), quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []string{"other:"}, f.links(t, b, "dl_nodes", "parent_id"), "a cascade reaches every depth of a tree")
	})
}

// catalogHoldsTheDeleteRules: the catalog check holds a has-many's
// OnDelete, declared or the default, to the schema's foreign key from the
// related table to the owner: Restrict, Cascade and SetNull need one whose
// ON DELETE carries the rule out, and Orphan none. A refusal names the
// foreign key where the database keeps its name (not SQLite).
func catalogHoldsTheDeleteRules(t *testing.T, engine Engine) {
	for _, tc := range []struct {
		name     string
		onDelete string
		rule     []quarry.RelationOption
		// want is the refusal, %s where it names the foreign key; empty
		// for none.
		want string
	}{
		{"a declared rule the foreign key carries out", "CASCADE", []quarry.RelationOption{quarry.OnDelete(quarry.Cascade)}, ""},
		{"the default, a foreign key that restricts", "RESTRICT", nil, ""},
		{"the default, no foreign key", "", nil, `declares OnDelete(Restrict) of relation "kids" (the default), which table dl_kids does not hold: no foreign key of its references dl_parents (id) from (owner_id); OnDelete(Orphan) declares a relation the schema enforces none of`},
		{"Orphan, no foreign key", "", []quarry.RelationOption{quarry.OnDelete(quarry.Orphan)}, ""},
		{"Orphan, a foreign key that restricts", "NO ACTION", []quarry.RelationOption{quarry.OnDelete(quarry.Orphan)}, `declares OnDelete(Orphan) of relation "kids", which table dl_kids does not hold: its foreign key %s(owner_id) REFERENCES dl_parents (id) ON DELETE NO ACTION`},
		{"the default, a foreign key that cascades", "CASCADE", nil, `declares OnDelete(Restrict) of relation "kids" (the default), which table dl_kids does not hold: its foreign key %s(owner_id) REFERENCES dl_parents (id) ON DELETE CASCADE`},
		{"a declared rule the foreign key does not carry out", "NO ACTION", []quarry.RelationOption{quarry.OnDelete(quarry.SetNull)}, `declares OnDelete(SetNull) of relation "kids", which table dl_kids does not hold: its foreign key %s(owner_id) REFERENCES dl_parents (id) ON DELETE NO ACTION`},
		{"a declared rule and no foreign key", "", []quarry.RelationOption{quarry.OnDelete(quarry.Cascade)}, `declares OnDelete(Cascade) of relation "kids", which table dl_kids does not hold: no foreign key of its references dl_parents (id) from (owner_id); OnDelete(Orphan) declares a relation the schema enforces none of`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runOn(t, engine, func(t *testing.T, b sqlBackend) {
				p, db := b.open(t)
				b.load(t, db, ownerTable("dl_parents"), nil)
				b.load(t, db, childTable("dl_kids", "owner_id", true, "dl_parents", tc.onDelete), nil)
				parents := quarry.MustDefine[deleteOwner]("dl_parents")
				kids := quarry.MustDefine[deleteNullable]("dl_kids")
				model, err := quarry.NewModel(quarry.Related(parents, "kids", quarry.HasMany(kids, "owner_id", tc.rule...)))
				require.NoError(t, err)
				quarrytest.BindModel(t, model, p)
				err = p.Check(t.Context())
				if tc.want == "" {
					require.NoError(t, err)
					return
				}
				refusal, ok := errors.AsType[*quarry.DeclarationError](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, "dl_kids", refusal.Table)
				named := "dl_kids_owner_id "
				if b.engine == SQLite {
					named = ""
				}
				want := strings.ReplaceAll(tc.want, "%s", named)
				assert.ErrorContains(t, err, want)
			})
		})
	}
}
