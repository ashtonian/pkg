//go:build integration

package corpus

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// The write seam's cases: inserts and deletes run through a provider's
// executor (seam) against the descriptor the root package built for a
// resource, as the verbs that send them will, and the conflicts every
// write reports alike.

// writeItem is a row of write_items: a key, a SKU the table holds unique
// under writeSKU, and a name.
type writeItem struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	SKU  string `json:"sku"  db:"sku"  quarry:"filter,patch"`
	Name string `json:"name" db:"name" quarry:"filter,patch"`
}

func writeItemID(item writeItem) string { return item.ID }

// rankedItem is a row of write_ranks, whose rank is unique.
type rankedItem struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Rank int64  `json:"rank" db:"rank"`
	Name string `json:"name" db:"name" quarry:"filter,patch"`
}

// writeRank is the name of write_ranks' unique constraint of its rank.
const writeRank = "write_ranks_rank"

// writeSKU is write_items' unique constraint over sku.
const writeSKU = "write_items_sku"

// writeItemsTable is write_items as a fixture declares it.
func writeItemsTable() sqlTable {
	table := sqlTable{name: "write_items", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[string]("sku").required(), column[string]("name").required(),
	}, unique: []sqlUnique{{name: writeSKU, columns: []string{"sku"}}}}
	return table
}

// openWrites opens a fresh database on b whose write_items holds w1 (SKU
// a, "one") and w2 (SKU b, "two"), with the resource over it checked, as
// main checks it before serving: the seam, the resource, and what the
// requests it hands the executor are typed by.
func openWrites(t *testing.T, b sqlBackend) (*seam, *quarry.Resource[writeItem], core.Catalog) {
	t.Helper()
	s := b.openSeam(t, quarry.DefaultSettleTimeout)
	r := quarry.MustNew[writeItem](s.p, "write_items", quarry.Unique(writeSKU, "sku"))
	b.load(t, s.db, writeItemsTable(), [][]any{{"w1", "a", "one"}, {"w2", "b", "two"}})
	require.NoError(t, s.p.Check(t.Context()))
	catalog := b.catalog(t, s.db)
	return s, r, catalog
}

// insertRequest is an insert of rows into the resource declared on
// write_items, each a key, a SKU and a name.
func insertRequest(t *testing.T, s *seam, catalog core.Catalog, rows ...[]any) backend.InsertRequest {
	t.Helper()
	req := backend.InsertRequest{Resource: s.descriptor(t, "write_items"), Columns: []string{"id", "sku", "name"}, Rows: rows, Catalog: catalog}
	return req
}

// writtenRows are the rows an executor handed a write's sink, each the
// text of the resource's Columns, by column, in the parts' order; first
// and sizes hold each part's first request row and its rows.
type writtenRows struct {
	columns []string
	rows    []map[string]string
	first   []int
	sizes   []int
	resets  int
	// locked are the keys of the rows a delete's Lock returned: write_items'
	// key is its text id.
	locked []core.Key
}

func newWrittenRows(desc *backend.Resource) *writtenRows {
	written := &writtenRows{columns: desc.Columns}
	return written
}

func (w *writtenRows) Inserted(first int, rows backend.Rows) error {
	before := len(w.rows)
	err := w.scan(rows)
	w.first = append(w.first, first)
	w.sizes = append(w.sizes, len(w.rows)-before)
	return err
}

// Keys refuses: the sink keeps its rows as text, and the executor cases
// that drive it write no pairs, which a resource's create writes.
func (w *writtenRows) Keys() ([]core.Key, error) {
	err := errors.New("corpus: the executor cases write no pairs")
	return nil, err
}

func (w *writtenRows) RelationRows(int64) {}

// Reread refuses, as Keys does.
func (w *writtenRows) Reread(backend.Rows) error {
	err := errors.New("corpus: the executor cases write no pairs")
	return err
}

// Admitted refuses, as Keys does: the executor cases insert under no
// policy.
func (w *writtenRows) Admitted() error {
	err := errors.New("corpus: the executor cases insert under no policy")
	return err
}

func (w *writtenRows) Deleted(rows backend.Rows) error {
	w.rows = nil
	err := w.scan(rows)
	return err
}

func (w *writtenRows) Judge() error { return nil }

// Locked keeps the ids of the rows a delete's Lock returned, each row its
// key column alone.
func (w *writtenRows) Locked(rows backend.Rows) error {
	w.locked = nil
	for rows.Next() {
		var id any
		err := rows.Scan(&id)
		if err != nil {
			return err
		}
		w.locked = append(w.locked, core.Key{valueText(id)})
	}
	err := rows.Err()
	return err
}

func (w *writtenRows) LockedKeys() ([]core.Key, error) {
	return w.locked, nil
}

func (w *writtenRows) Reset() {
	w.rows, w.first, w.sizes, w.locked = nil, nil, nil, nil
	w.resets++
}

// scan keeps each of rows as text, whatever Go type the driver scans its
// values as.
func (w *writtenRows) scan(rows backend.Rows) error {
	for rows.Next() {
		values := make([]any, len(w.columns))
		dest := make([]any, len(w.columns))
		for i := range values {
			dest[i] = &values[i]
		}
		err := rows.Scan(dest...)
		if err != nil {
			return err
		}
		row := make(map[string]string, len(w.columns))
		for i, c := range w.columns {
			row[c] = valueText(values[i])
		}
		w.rows = append(w.rows, row)
	}
	err := rows.Err()
	return err
}

// valueText is v, a scanned value, as text.
func valueText(v any) string {
	raw, isBytes := v.([]byte)
	if isBytes {
		text := string(raw)
		return text
	}
	text := fmt.Sprint(v)
	return text
}

// requestRows are the request rows each kept row was written from, by
// the parts' first rows: a part's rows are its request rows in order, as
// a part is when the database fills the keys.
func (w *writtenRows) requestRows() []int {
	var rows []int
	for p, first := range w.first {
		for i := range w.sizes[p] {
			rows = append(rows, first+i)
		}
	}
	return rows
}

// byID is the rows by their id column.
func (w *writtenRows) byID() map[string]map[string]string {
	out := make(map[string]map[string]string, len(w.rows))
	for _, row := range w.rows {
		out[row["id"]] = row
	}
	return out
}

// storedIDs are the ids of write_items' rows, as r lists them.
func storedIDs(t *testing.T, r *quarry.Resource[writeItem]) []string {
	t.Helper()
	page := listPage(t, r, listAll(t, r), quarry.Scope{})
	ids := sortedIDs(page.Items, writeItemID)
	return ids
}

// conflict is what every provider reports alike of a *core.ConstraintError:
// all but the driver's error under it.
type conflict struct {
	Table      string
	Kind       core.ConstraintKind
	Key        bool
	Constraint string
	Columns    []string
	Index      int
}

// conflictOf is the *core.ConstraintError err holds, as conflict, under
// the *quarry.StatementError of the stage statement; err matches
// quarry.ErrConflict.
func conflictOf(t *testing.T, err error, statement string) conflict {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrConflict)
	stmt, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, statement, stmt.Statement, "the stage whose statement the database refused")
	ce, ok := errors.AsType[*quarry.ConstraintError](err)
	require.True(t, ok, "%v", err)
	got := conflict{Table: ce.Table, Kind: ce.Kind, Key: ce.Key, Constraint: ce.Constraint, Columns: ce.Columns, Index: ce.Index}
	return got
}

// batchIndex is the row index a provider reports of a violation by the
// row at of a statement of several: the memory provider's own, -1 on a
// SQL provider, whose database reports none.
func (b sqlBackend) batchIndex(at int) int {
	if b.engine == Memory {
		return at
	}
	return -1
}

// insertReturnsTheRows: an insert hands the sink every row it wrote, as
// stored, and the table holds them.
func insertReturnsTheRows(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s, r, catalog := openWrites(t, b)
		req := insertRequest(t, s, catalog, []any{"w3", "c", "three"}, []any{"w4", "d", "four"})
		sink := newWrittenRows(req.Resource)
		require.NoError(t, s.exec.Insert(t.Context(), req, sink))
		assert.Equal(t, map[string]map[string]string{
			"w3": {"id": "w3", "sku": "c", "name": "three"},
			"w4": {"id": "w4", "sku": "d", "name": "four"},
		}, sink.byID())
		assert.Equal(t, []int{0}, sink.first, "one statement of both rows")
		assert.Equal(t, []string{"w1", "w2", "w3", "w4"}, storedIDs(t, r))

		none := newWrittenRows(req.Resource)
		require.NoError(t, s.exec.Insert(t.Context(), insertRequest(t, s, catalog), none))
		assert.Empty(t, none.first, "an insert of no rows runs nothing")
	})
}

// insertConflicts: a row whose key or declared unique value a row holds,
// the insert's own earlier rows included, fails the insert with the same
// *ConstraintError on every provider, and nothing it wrote is kept.
func insertConflicts(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s, r, catalog := openWrites(t, b)
		key := conflict{Table: "write_items", Kind: core.ConstraintUnique, Key: true, Columns: []string{"id"}}
		sku := conflict{Table: "write_items", Kind: core.ConstraintUnique, Constraint: writeSKU, Columns: []string{"sku"}}
		at := func(c conflict, index int) conflict {
			c.Index = index
			return c
		}
		for _, tc := range []struct {
			name string
			rows [][]any
			want conflict
		}{
			{"a held key", [][]any{{"w1", "z", "again"}}, at(key, 0)},
			{"a held unique value", [][]any{{"w9", "a", "again"}}, at(sku, 0)},
			{"the batch's own key", [][]any{{"w8", "y", "eight"}, {"w8", "x", "again"}}, at(key, b.batchIndex(1))},
			{"the batch's own unique value", [][]any{{"w8", "y", "eight"}, {"w9", "y", "nine"}}, at(sku, b.batchIndex(1))},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := insertRequest(t, s, catalog, tc.rows...)
				err := s.exec.Insert(t.Context(), req, newWrittenRows(req.Resource))
				assert.Equal(t, tc.want, conflictOf(t, err, "insert"))
				assert.Equal(t, []string{"w1", "w2"}, storedIDs(t, r), "nothing is written")
			})
		}
	})
}

// insertChunksAtTheParameterBudget: an insert's rows go in as few
// statements as the parameter budget allows, each an insert stage of the
// create: one for 500 rows on PostgreSQL and CockroachDB, which bind a
// chunk as one document, and on SQLite as many as the rows a budget's
// parameters hold take; the memory provider writes them in one part.
func insertChunksAtTheParameterBudget(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		s, r, catalog := openWrites(t, b.with(observing(recorder)))
		recorder.take(t)
		rows := make([][]any, 500)
		for i := range rows {
			id := fmt.Sprintf("n%03d", i)
			rows[i] = []any{id, id, "bulk"}
		}
		for _, tc := range []struct {
			name   string
			budget int
		}{
			{"the dialect's budget", 0},
			{"a budget of 30 parameters", 30},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := insertRequest(t, s, catalog, rows...)
				req.MaxParameters = tc.budget
				sink := newWrittenRows(req.Resource)
				require.NoError(t, s.exec.Insert(t.Context(), req, sink))
				assert.Len(t, sink.rows, len(rows))
				want := 1
				if b.engine == SQLite {
					budget := tc.budget
					if budget == 0 {
						budget = b.dialect.MaxParams()
					}
					perStatement := budget / len(req.Columns)
					want = (len(rows) + perStatement - 1) / perStatement
				}
				inserts := stagesNamed(recorder.take(t), quarry.OperationCreate, quarry.StageInsert)
				assert.Len(t, inserts, want, "insert statements")
				assert.Len(t, sink.first, want, "a part per statement")

				bulk := deleteRequest(t, s, catalog, r, map[string]any{"name": "bulk"})
				require.NoError(t, s.exec.Delete(t.Context(), bulk, newWrittenRows(bulk.Resource)))
				recorder.take(t)
			})
		}
	})
}

// stagesNamed are the stages of stages of operation op named name.
func stagesNamed(stages []observedStage, op quarry.Operation, name quarry.StageName) []observedStage {
	var named []observedStage
	for _, stage := range stages {
		if stage.Operation == op && stage.Name == name {
			named = append(named, stage)
		}
	}
	return named
}

// deleteRequest is a delete from write_items of the rows f, a filter of
// the resource's, selects; keys, when given, are the keys it names.
func deleteRequest(t *testing.T, s *seam, catalog core.Catalog, r *quarry.Resource[writeItem], f map[string]any, keys ...string) backend.DeleteRequest {
	t.Helper()
	parsed, err := r.ParseFilterMap(f)
	require.NoError(t, err)
	req := backend.DeleteRequest{Resource: s.descriptor(t, "write_items"), Where: parsed.AST(), Catalog: catalog}
	for _, k := range keys {
		req.Keys = append(req.Keys, core.Key{k})
	}
	return req
}

// writesInTheCallersTransaction: an insert and a delete in a transaction
// the caller holds run under a savepoint of it, so one that fails leaves
// the transaction usable, holding what it wrote before, and what the
// transaction commits is kept.
func writesInTheCallersTransaction(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s, r, catalog := openWrites(t, b)
		ctx := t.Context()
		tx, err := s.exec.Begin(ctx, 1)
		require.NoError(t, err)
		defer func() { require.NoError(t, tx.Rollback(ctx)) }()
		in, err := s.exec.Join(tx)
		require.NoError(t, err)

		first := insertRequest(t, s, catalog, []any{"w3", "c", "three"})
		require.NoError(t, in.Insert(ctx, first, newWrittenRows(first.Resource)))
		held := insertRequest(t, s, catalog, []any{"w4", "c", "four"})
		err = in.Insert(ctx, held, newWrittenRows(held.Resource))
		want := conflict{Table: "write_items", Kind: core.ConstraintUnique, Constraint: writeSKU, Columns: []string{"sku"}, Index: 0}
		assert.Equal(t, want, conflictOf(t, err, "insert"), "the value the transaction's own insert wrote")
		del := deleteRequest(t, s, catalog, r, map[string]any{"id": "w1"}, "w1")
		require.NoError(t, in.Delete(ctx, del, newWrittenRows(del.Resource)), "the transaction is still usable")
		require.NoError(t, tx.Commit(ctx))
		assert.Equal(t, []string{"w2", "w3"}, storedIDs(t, r))
	})
}

// deleteReturnsTheRows: a delete by keys or by a filter removes the rows
// it selects and hands the sink each as it stood; a filter's bound refuses
// a delete of more rows with ErrTooManyRows, deleting none.
func deleteReturnsTheRows(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s, r, catalog := openWrites(t, b)
		ctx := t.Context()

		bounded := deleteRequest(t, s, catalog, r, map[string]any{"id": map[string]any{"$in": []string{"w1", "w2"}}})
		bounded.MaxRows = 1
		err := s.exec.Delete(ctx, bounded, newWrittenRows(bounded.Resource))
		require.ErrorIs(t, err, quarry.ErrTooManyRows)
		assert.Equal(t, []string{"w1", "w2"}, storedIDs(t, r), "a delete past its bound deletes nothing")

		byKey := deleteRequest(t, s, catalog, r, map[string]any{"id": "w1"}, "w1")
		sink := newWrittenRows(byKey.Resource)
		require.NoError(t, s.exec.Delete(ctx, byKey, sink))
		assert.Equal(t, []map[string]string{{"id": "w1", "sku": "a", "name": "one"}}, sink.rows)
		assert.Equal(t, []string{"w2"}, storedIDs(t, r))

		byFilter := deleteRequest(t, s, catalog, r, map[string]any{"name": "two"})
		byFilter.MaxRows = 1
		sink = newWrittenRows(byFilter.Resource)
		require.NoError(t, s.exec.Delete(ctx, byFilter, sink))
		assert.Equal(t, []map[string]string{{"id": "w2", "sku": "b", "name": "two"}}, sink.rows, "a filter within its bound")
		assert.Empty(t, storedIDs(t, r))

		sink = newWrittenRows(byFilter.Resource)
		require.NoError(t, s.exec.Delete(ctx, byFilter, sink))
		assert.Empty(t, sink.rows, "a target of no rows deletes nothing")

		req := insertRequest(t, s, catalog, []any{"w5", "a", "reused"})
		require.NoError(t, s.exec.Insert(ctx, req, newWrittenRows(req.Resource)), "a deleted row's unique value is free")
	})
}

// updateUniqueConflicts: an update writing a value a declared unique
// constraint holds fails with the same *ConstraintError on every provider,
// writing nothing, and in the caller's transaction leaves it usable.
func updateUniqueConflicts(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s, r, _ := openWrites(t, b)
		ctx := t.Context()
		toA, err := r.ParseMergePatch([]byte(`{"sku":"a"}`))
		require.NoError(t, err)
		toC, err := r.ParseMergePatch([]byte(`{"sku":"c"}`))
		require.NoError(t, err)
		want := conflict{Table: "write_items", Kind: core.ConstraintUnique, Constraint: writeSKU, Columns: []string{"sku"}, Index: -1}
		skus := func(t *testing.T) []string {
			t.Helper()
			page := listPage(t, r, listAll(t, r), quarry.Scope{})
			out := make([]string, len(page.Items))
			for i, item := range page.Items {
				out[i] = item.ID + "=" + item.SKU
			}
			slices.Sort(out)
			return out
		}

		_, err = r.Update(ctx, toA, quarry.ByID("w2"), quarry.Scope{})
		assert.Equal(t, want, conflictOf(t, err, "owner"))
		assert.Equal(t, []string{"w1=a", "w2=b"}, skus(t), "nothing is written")

		_, err = r.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{"w1"}, Patch: toC}, {Key: quarry.Key{"w2"}, Patch: toC}}, quarry.Scope{})
		batch := want
		batch.Index = b.batchIndex(1)
		assert.Equal(t, batch, conflictOf(t, err, "owner"), "the batch's own rows")
		assert.Equal(t, []string{"w1=a", "w2=b"}, skus(t), "nothing is written")

		t.Run("a unique column shifted, row by row", func(t *testing.T) {
			updateShiftsAUniqueColumn(t, b, s)
		})

		t.Run("in the caller's transaction", func(t *testing.T) {
			tx, err := s.p.Begin(ctx)
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(ctx)) }()
			scoped, err := r.In(tx)
			require.NoError(t, err)
			_, err = scoped.Update(ctx, toA, quarry.ByID("w2"), quarry.Scope{})
			assert.Equal(t, want, conflictOf(t, err, "owner"))
			res, err := scoped.Update(ctx, toC, quarry.ByID("w2"), quarry.Scope{})
			require.NoError(t, err, "the transaction is still usable")
			require.Len(t, res.Changed, 1)
			assert.Equal(t, "c", res.Changed[0].SKU)
			require.NoError(t, tx.Commit(ctx))
			assert.Equal(t, []string{"w1=a", "w2=c"}, skus(t))
		})
	})
}

// updateShiftsAUniqueColumn: an update moving every target's unique value
// one up is refused where a target takes the value another holds until its
// own turn, as every database checks a constraint not deferred row by row,
// and writes nothing.
func updateShiftsAUniqueColumn(t *testing.T, b sqlBackend, s *seam) {
	ctx := t.Context()
	ranks := quarry.MustNew[rankedItem](s.p, "write_ranks", quarry.Unique(writeRank, "rank"))
	table := sqlTable{name: "write_ranks", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[int64]("rank").required(), column[string]("name").required(),
	}, unique: []sqlUnique{{name: writeRank, columns: []string{"rank"}}}}
	b.load(t, s.db, table, [][]any{{"r1", int64(1), "one"}, {"r2", int64(2), "two"}})
	require.NoError(t, s.p.Check(ctx))
	renamed, err := ranks.ParseMergePatch([]byte(`{"name":"moved"}`))
	require.NoError(t, err)
	all, err := ranks.ParseFilter(`{"name":{"$in":["one","two"]}}`)
	require.NoError(t, err)

	_, err = ranks.Update(ctx, renamed, quarry.ByFilter(all), quarry.Scope{}, quarry.Increment("rank"))
	want := conflict{Table: "write_ranks", Kind: core.ConstraintUnique, Constraint: writeRank, Columns: []string{"rank"}, Index: -1}
	assert.Equal(t, want, conflictOf(t, err, "owner"), "r1 takes the rank r2 holds until its own turn")
	page := listPage(t, ranks, listAll(t, ranks), quarry.Scope{})
	got := make([]string, len(page.Items))
	for i, item := range page.Items {
		got[i] = item.ID + "=" + strconv.FormatInt(item.Rank, 10)
	}
	slices.Sort(got)
	assert.Equal(t, []string{"r1=1", "r2=2"}, got, "nothing is written")
}

// skipCatalogCheck opens a SQL provider that reads no constraint
// (Variant.SkipCatalogCheck).
func skipCatalogCheck() sqlBackendOption {
	option := func(b *sqlBackend) { b.variant.SkipCatalogCheck = true }
	return option
}

// uniqueItem is a row of a table catalogUniqueRefusals declares a unique
// constraint of.
type uniqueItem struct {
	ID   string `json:"id"   db:"id"`
	SKU  string `json:"sku"  db:"sku"`
	Name string `json:"name" db:"name"`
}

// catalogUniqueRefusals: a SQL provider's check refuses a declared unique
// constraint no unique index of its table holds under its name and over
// its columns, with a *DeclarationError naming both, and takes one held
// under its name, or under none, as SQLite holds a UNIQUE clause's; a
// provider opened with SkipCatalogCheck judges none.
func catalogUniqueRefusals(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		q := b.dialect.QuoteIdent
		create := func(t *testing.T, b sqlBackend) (*quarry.Provider, func(table string, columns ...string)) {
			t.Helper()
			p, db := b.open(t)
			for _, stmt := range []string{
				"CREATE TABLE " + q("cu_missing") + " (id TEXT PRIMARY KEY, sku TEXT, name TEXT)",
				"CREATE TABLE " + q("cu_renamed") + " (id TEXT PRIMARY KEY, sku TEXT, name TEXT)",
				"CREATE UNIQUE INDEX " + q("cu_renamed_other") + " ON " + q("cu_renamed") + " (sku)",
				"CREATE TABLE " + q("cu_widened") + " (id TEXT PRIMARY KEY, sku TEXT, name TEXT, CONSTRAINT " + q("cu_widened_sku") + " UNIQUE (sku, name))",
				"CREATE TABLE " + q("cu_held") + " (id TEXT PRIMARY KEY, sku TEXT, name TEXT, CONSTRAINT " + q("cu_held_sku") + " UNIQUE (sku))",
				"CREATE TABLE " + q("cu_indexed") + " (id TEXT PRIMARY KEY, sku TEXT, name TEXT)",
				"CREATE UNIQUE INDEX " + q("cu_indexed_sku") + " ON " + q("cu_indexed") + " (name, sku)",
			} {
				_, err := db.ExecContext(t.Context(), stmt)
				require.NoError(t, err, stmt)
			}
			declare := func(table string, columns ...string) {
				quarry.MustNew[uniqueItem](p, table, quarry.Unique(table+"_sku", columns...))
			}
			return p, declare
		}
		heldKey := "cu_missing_pkey (id), the key"
		renamedHeld := "cu_renamed_other (sku), cu_renamed_pkey (id), the key"
		if b.engine == SQLite {
			// SQLite names no index of a clause, the key's among them.
			heldKey = "(id), the key"
			renamedHeld = "cu_renamed_other (sku), (id), the key"
		}

		t.Run("refused", func(t *testing.T) {
			p, declare := create(t, b)
			for _, table := range []string{"cu_missing", "cu_renamed", "cu_widened", "cu_held"} {
				declare(table, "sku")
			}
			declare("cu_indexed", "sku", "name")
			err := p.Check(t.Context())
			require.Error(t, err)
			wantWidened := `quarry: cu_widened: declares Unique("cu_widened_sku", "sku"), which table cu_widened does not hold: its unique index cu_widened_sku is over (sku, name)`
			if b.engine == SQLite {
				// SQLite keeps no name of a UNIQUE clause's index.
				wantWidened = `quarry: cu_widened: declares Unique("cu_widened_sku", "sku"), which table cu_widened does not hold: no unique index of its holds it; it holds (id), the key, (sku, name)`
			}
			assert.Equal(t, []string{
				`quarry: cu_missing: declares Unique("cu_missing_sku", "sku"), which table cu_missing does not hold: no unique index of its holds it; it holds ` + heldKey,
				`quarry: cu_renamed: declares Unique("cu_renamed_sku", "sku"), which table cu_renamed does not hold: no unique index of its holds it; it holds ` + renamedHeld,
				wantWidened,
			}, strings.Split(err.Error(), "\n"), "a held constraint, named or over its columns in another order, is taken")
			declaration, ok := errors.AsType[*quarry.DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "cu_missing", declaration.Resource)
			assert.Equal(t, "cu_missing", declaration.Table)
			assert.Equal(t, `Unique("cu_missing_sku", "sku")`, declaration.Declared)
		})
		t.Run("skipped", func(t *testing.T) {
			p, declare := create(t, b.with(skipCatalogCheck()))
			for _, table := range []string{"cu_missing", "cu_renamed", "cu_widened"} {
				declare(table, "sku")
			}
			require.NoError(t, p.Check(t.Context()), "SkipCatalogCheck judges no constraint")
		})
	})
}

// serialItem is a row of wk_serials, whose key the database fills.
type serialItem struct {
	ID   int64  `json:"id"   db:"id"`
	Name string `json:"name" db:"name"`
}

// insertDatabaseKeys: an insert of rows whose key the database fills hands
// the sink each row with the key it was given, told apart by the
// statement that wrote it where RETURNING keeps no order (SQLite,
// CockroachDB: a statement per row) and by its order where it does
// (PostgreSQL: one statement).
func insertDatabaseKeys(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		s := b.with(observing(recorder)).openSeam(t, quarry.DefaultSettleTimeout)
		key := map[Kind]string{
			SQLite:    "id INTEGER PRIMARY KEY",
			Postgres:  "id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY",
			Cockroach: "id INT8 PRIMARY KEY DEFAULT unique_rowid()",
		}[b.engine]
		dbtest.Exec(t, s.db, "CREATE TABLE wk_serials ("+key+", name TEXT NOT NULL)")
		quarry.MustNew[serialItem](s.p, "wk_serials", quarry.DatabaseKeys())
		require.NoError(t, s.p.Check(t.Context()))
		recorder.take(t)

		req := backend.InsertRequest{Resource: s.descriptor(t, "wk_serials"), Columns: []string{"name"}, Rows: [][]any{{"a"}, {"b"}, {"c"}}, Catalog: b.catalog(t, s.db)}
		require.True(t, req.DatabaseKeys())
		sink := newWrittenRows(req.Resource)
		require.NoError(t, s.exec.Insert(t.Context(), req, sink))
		require.Len(t, sink.rows, 3)
		ids := map[string]bool{}
		for i, at := range sink.requestRows() {
			row := sink.rows[i]
			assert.Equal(t, req.Rows[at][0], row["name"], "row %d is the request's row %d", i, at)
			assert.NotEmpty(t, row["id"])
			ids[row["id"]] = true
		}
		assert.Len(t, ids, 3, "each row its own key")
		statements := 3
		if b.engine == Postgres {
			statements = 1
		}
		assert.Len(t, stagesNamed(recorder.take(t), quarry.OperationCreate, quarry.StageInsert), statements)
	})
}

// insertStoresEveryKind: an insert stores a value of every kind of column
// a patch writes, each in its storage form as a create composes it
// (core.StorageValue), as the fixture's own insert stores it, through the
// document PostgreSQL and CockroachDB read each value from by its column's
// type, and SQLite's bound values; the resource reads the row back alike.
func insertStoresEveryKind(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		s := b.openSeam(t, quarry.DefaultSettleTimeout)
		f := storedPatchFixtureOn(t, b, s.p, s.db)
		require.NoError(t, s.p.Check(t.Context()))
		f.reset(t, storedPatchCase{})
		want := f.row(t)
		wantItems := listPage(t, f.r, listAll(t, f.r), quarry.Scope{}).Items
		dbtest.Exec(t, s.db, "DELETE FROM patch_rows")

		desc := s.descriptor(t, "patch_rows")
		values := recordRows(t, f.table, []storedPatchRow{storedPatchSeed()})[0]
		columns := make([]string, len(f.table.columns))
		for i, c := range f.table.columns {
			columns[i] = c.name
			at := slices.IndexFunc(desc.TableColumns, func(dc backend.Column) bool {
				named := dc.Name == c.name
				return named
			})
			require.GreaterOrEqual(t, at, 0, "column %s", c.name)
			stored, err := core.StorageValue(desc.TableColumns[at].Type, values[i])
			require.NoError(t, err, "column %s", c.name)
			values[i] = stored
		}
		req := backend.InsertRequest{Resource: desc, Columns: columns, Rows: [][]any{values}, Catalog: b.catalog(t, s.db)}
		require.NoError(t, s.exec.Insert(t.Context(), req, newWrittenRows(desc)))
		got := f.row(t)
		for _, c := range f.table.columns {
			assert.Equal(t, want[c.name], got[c.name], "column %s", c.name)
		}
		assert.Equal(t, wantItems, listPage(t, f.r, listAll(t, f.r), quarry.Scope{}).Items)
	})
}

// listAll is a list of r's first page.
func listAll[T any](t *testing.T, r *quarry.Resource[T]) *quarry.ListRequest {
	t.Helper()
	req, err := r.ParseListInput(quarry.ListInput{})
	require.NoError(t, err)
	return req
}

// writeStages: an insert's statements are stages of operation create, a
// delete's of operation delete, each naming the resource's table.
func writeStages(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		s, r, catalog := openWrites(t, b.with(observing(recorder)))
		recorder.take(t)
		ctx := t.Context()

		insert := insertRequest(t, s, catalog, []any{"w3", "c", "three"})
		require.NoError(t, s.exec.Insert(ctx, insert, newWrittenRows(insert.Resource)))
		stages := recorder.take(t)
		inserts := stagesNamed(stages, quarry.OperationCreate, quarry.StageInsert)
		require.Len(t, inserts, 1)
		assert.Equal(t, "write_items", inserts[0].Table)
		assert.Equal(t, int64(1), inserts[0].Rows, "the rows the insert wrote")

		del := deleteRequest(t, s, catalog, r, map[string]any{"id": "w3"}, "w3")
		require.NoError(t, s.exec.Delete(ctx, del, newWrittenRows(del.Resource)))
		stages = recorder.take(t)
		deletes := stagesNamed(stages, quarry.OperationDelete, quarry.StageDelete)
		require.Len(t, deletes, 1)
		assert.Equal(t, "write_items", deletes[0].Table)
		assert.Equal(t, int64(1), deletes[0].Rows, "the rows the delete removed")
		for _, stage := range stages {
			assert.Contains(t, []quarry.Operation{quarry.OperationDelete, quarry.OperationTransaction}, stage.Operation, "stage %s", stage.Name)
		}
	})
}
