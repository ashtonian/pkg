//go:build unit

package quarrymem_test

import (
	"cmp"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
	"github.com/ashtonian/pkg/quarry/quarrymem"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
)

type note struct {
	ID        int64     `json:"id"         db:"id"         quarry:"filter,sort"`
	Title     string    `json:"title"      db:"title"      quarry:"filter,search,patch,facet,sort" facet:"terms"`
	Slug      string    `json:"slug"       db:"slug"`
	UpdatedAt time.Time `json:"updated_at" db:"updated_at"`
}

// noteTitle is the narrower resource another part of an application
// builds on the notes table.
type noteTitle struct {
	ID    int64  `json:"id"    db:"id"    quarry:"filter,sort"`
	Title string `json:"title" db:"title" quarry:"filter"`
}

// open opens a database of maxRows rows a table, closed when the test
// ends.
func open(t *testing.T, maxRows int) *quarrymem.Database {
	t.Helper()
	db, err := quarrymem.Open(t.Context(), quarrymem.Config{MaxRows: maxRows})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func notesOn(t *testing.T, db *quarrymem.Database) *quarry.Resource[note] {
	t.Helper()
	notes, err := quarry.New[note](db.Provider(), "notes")
	require.NoError(t, err)
	return notes
}

// list is the ids of every note r lists, in key order.
func list(t *testing.T, r *quarry.Resource[note]) []int64 {
	t.Helper()
	iDs := listIDs(t, r, func(n note) int64 { return n.ID })
	return iDs
}

// listIDs is the id of every row r lists, in key order.
func listIDs[T any](t *testing.T, r *quarry.Resource[T], id func(T) int64) []int64 {
	t.Helper()
	req, err := r.ParseList(url.Values{filter.ParamPageSize: {"100"}})
	require.NoError(t, err)
	page, err := r.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err)
	ids := make([]int64, len(page.Items))
	for i, item := range page.Items {
		ids[i] = id(item)
	}
	return ids
}

// row is a note holding every column a note reads.
func row(id int64, title string) quarrymem.Row {
	r := quarrymem.Row{"id": id, "title": title, "slug": "", "updated_at": time.Unix(id, 0)}
	return r
}

// The configuration's default opens a database a service runs on with no
// setting given, and Open refuses a setting out of range.
func TestOpen_DefaultAndRange(t *testing.T) {
	field, ok := reflect.TypeFor[quarrymem.Config]().FieldByName("MaxRows")
	require.True(t, ok)
	def, err := strconv.Atoi(field.Tag.Get("default"))
	require.NoError(t, err)
	assert.Equal(t, 100000, def)
	db := open(t, def)
	assert.Equal(t, quarrymem.Name, db.Provider().Name())
	require.NoError(t, db.Ping(t.Context()))

	for _, maxRows := range []int{0, -1} {
		opened, err := quarrymem.Open(t.Context(), quarrymem.Config{MaxRows: maxRows})
		require.EqualError(t, err, "quarrymem: max_rows: "+strconv.Itoa(maxRows)+": must be at least 1")
		assert.Nil(t, opened)
	}
}

// quarryprovider opens the memory provider by its name, and refuses another
// name, naming the one the binary links.
func TestChoice_OpensByName(t *testing.T) {
	cfg := quarrymem.Config{MaxRows: 10}
	opened, err := quarryprovider.Open(t.Context(), quarrymem.Name, quarrymem.Choice(cfg))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, opened.Close()) })
	db, ok := opened.(*quarrymem.Database)
	require.True(t, ok, "the opened database is the provider's own, for Put and Begin")
	require.NoError(t, db.Ping(t.Context()))

	_, err = quarryprovider.Open(t.Context(), "sqlite", quarrymem.Choice(cfg))
	require.EqualError(t, err, `quarryprovider: provider: "sqlite": this binary links memory`)
	_, err = quarryprovider.Open(t.Context(), quarrymem.Name, quarrymem.Choice(quarrymem.Config{}))
	require.EqualError(t, err, "quarrymem: max_rows: 0: must be at least 1")
}

// requireUnsupported asserts err is the memory provider's refusal of
// capability for the notes resource.
func requireUnsupported(t *testing.T, err error, capability string) {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrUnsupported)
	unsupported, ok := errors.AsType[*quarry.UnsupportedError](err)
	require.True(t, ok)
	assert.Equal(t, quarrymem.Name, unsupported.Provider)
	assert.Equal(t, capability, unsupported.Capability)
	require.EqualError(t, err, "quarry: notes: the memory provider does not support "+capability)
}

// The provider compiles no SQL: everything that needs SQL is refused with
// a typed error before anything runs, and nothing is written.
func TestCapabilities_RefuseWhatNeedsSQL(t *testing.T) {
	db := open(t, 10)
	_, err := quarry.New[note](db.Provider(), "notes", quarry.ReadExpr("slug", quarry.SQL("lower(title)")))
	requireUnsupported(t, err, "computed columns")

	notes := notesOn(t, db)
	require.NoError(t, db.Put(t.Context(), "notes", row(1, "first")))
	assert.Nil(t, notes.Columns(), "no projection without a dialect")
	patch, err := notes.ParseMergePatch([]byte(`{"title":"x"}`))
	require.NoError(t, err)
	search, err := notes.ParseList(url.Values{"search": {"x"}})
	require.NoError(t, err)
	facets, err := notes.ParseFacets(url.Values{"facets": {"title"}})
	require.NoError(t, err)

	t.Run("operations", func(t *testing.T) {
		ctx := t.Context()
		_, err := notes.Query(ctx, quarry.Statement{SQL: "SELECT 1"})
		requireUnsupported(t, err, "Query")
		_, err = notes.List(ctx, search, quarry.Scope{})
		requireUnsupported(t, err, "search")
		_, err = notes.Facets(ctx, search, quarry.Scope{})
		requireUnsupported(t, err, "search")
		_, err = notes.Update(ctx, patch, quarry.ByID(int64(1)), quarry.Scope{}, quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"))
		requireUnsupported(t, err, "StampSQL")
		_, err = notes.UpdateBatch(ctx, []quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: patch}}, quarry.Scope{}, quarry.UpdateBatchLimits{}, quarry.StampSQL("updated_at", "CURRENT_TIMESTAMP"))
		requireUnsupported(t, err, "StampSQL")
	})

	t.Run("SQL builders", func(t *testing.T) {
		_, err := notes.BuildList(nil, quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildFacets(facets, quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.IncludeQueries(&quarry.ListPlan{}, []quarry.Key{{int64(1)}})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.Page(nil, &quarry.ListPlan{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.ListQuery()
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildUpdate(patch, quarry.ByID(int64(1)), quarry.Scope{})
		requireUnsupported(t, err, "SQL builders")
		_, err = notes.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: patch}}, quarry.Scope{}, quarry.UpdateBatchLimits{})
		requireUnsupported(t, err, "SQL builders")
	})

	t.Run("a raw SQL policy", func(t *testing.T) {
		raw := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{RawSQL: "notes.title <> $1", RawArgs: []any{"x"}}}}
		_, err := notes.List(t.Context(), nil, quarry.Scope{Policy: raw})
		requireUnsupported(t, err, "raw SQL policy constraints")
		_, err = notes.Facets(t.Context(), facets, quarry.Scope{Policy: raw})
		requireUnsupported(t, err, "raw SQL policy constraints")
	})

	assert.Equal(t, []int64{1}, list(t, notes))
}

// Resources on one table declare it together: each adds the columns its
// type reads, and a column declared after rows were written reads as NULL
// in them. Resources that disagree on the key or on a column's type are
// refused, and the refused one declares nothing.
func TestDeclare_ResourcesShareATable(t *testing.T) {
	type keyedByTitle struct {
		Title string `json:"title" db:"title" quarry:"filter"`
	}
	type titleAsNumber struct {
		ID    int64 `json:"id"    db:"id"`
		Title int64 `json:"title" db:"title"`
	}
	type withColor struct {
		ID    int64   `json:"id"    db:"id"    quarry:"filter,sort"`
		Color *string `json:"color" db:"color" quarry:"filter"`
	}
	db := open(t, 10)
	_, err := quarry.New[noteTitle](db.Provider(), "notes")
	require.NoError(t, err)
	require.NoError(t, db.Put(t.Context(), "notes", quarrymem.Row{"id": int64(1), "title": "first"}))
	require.ErrorContains(t, db.Put(t.Context(), "notes", quarrymem.Row{"id": int64(2), "slug": "s"}), "no resource declares the column slug")

	notes := notesOn(t, db)
	require.NoError(t, db.Put(t.Context(), "notes", row(2, "second")))
	titles, err := quarry.New[noteTitle](db.Provider(), "notes")
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, listIDs(t, titles, func(n noteTitle) int64 { return n.ID }))
	_, err = notes.List(t.Context(), nil, quarry.Scope{})
	require.ErrorContains(t, err, "column slug: converting NULL to string is unsupported", "a NULL reads into a field as database/sql reads it")

	_, err = quarry.New[keyedByTitle](db.Provider(), "notes", quarry.PrimaryKey("title"))
	require.ErrorIs(t, err, quarrymem.ErrTableMismatch)
	require.ErrorContains(t, err, `quarry: notes: declaring the table: quarrymem: resources disagree on a table: table "notes": `)
	_, err = quarry.New[titleAsNumber](db.Provider(), "notes")
	require.ErrorIs(t, err, quarrymem.ErrTableMismatch)
	require.ErrorContains(t, err, `column "title" is int (int64), declared before as string`)

	colored, err := quarry.New[withColor](db.Provider(), "notes")
	require.NoError(t, err)
	page, err := colored.List(t.Context(), nil, quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, page.Items, 2)
	assert.Nil(t, page.Items[0].Color, "a column declared after its rows were written reads as NULL")

	// A Valuer's column stores its driver value unless it is declared JSON,
	// which stores its JSON text, so the two declarations disagree.
	_, err = quarry.New[located](db.Provider(), "places")
	require.NoError(t, err)
	_, err = quarry.New[located](db.Provider(), "places", quarry.ColumnType("at", core.SQLJSONB))
	require.ErrorIs(t, err, quarrymem.ErrTableMismatch)
	require.ErrorContains(t, err, `column "at"`)
}

// spot is a document its driver value writes as text.
type spot struct{ X, Y int }

func (s spot) Value() (driver.Value, error) {
	text := strconv.Itoa(s.X) + "," + strconv.Itoa(s.Y)
	return text, nil
}

type located struct {
	ID int64 `json:"id" db:"id" quarry:"filter,sort"`
	At spot  `json:"at" db:"at"`
}

// Put and Delete write only what a resource declared, and each call writes
// all of its rows or none.
func TestPut_WritesAllOrNothing(t *testing.T) {
	db := open(t, 10)
	notes := notesOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "notes", row(2, "b"), row(1, "a")))

	for _, tc := range []struct {
		name string
		put  func() error
		want string
	}{
		{"an undeclared table", func() error {
			err := db.Put(ctx, "drafts", row(3, "c"))
			return err
		}, `quarrymem: putting into "drafts": no resource declares the table`},
		{"an undeclared column", func() error {
			err := db.Put(ctx, "notes", row(3, "c"), quarrymem.Row{"id": int64(4), "body": "x", "author": "y"})
			return err
		}, `quarrymem: putting into "notes": row 1: no resource declares the column author, body`},
		{"no key", func() error {
			err := db.Put(ctx, "notes", row(3, "c"), quarrymem.Row{"title": "d"})
			return err
		}, `quarrymem: putting into "notes": row 1: key column id: NULL`},
		{"a value its column cannot hold", func() error {
			err := db.Put(ctx, "notes", row(3, "c"), quarrymem.Row{"id": "four"})
			return err
		}, `quarrymem: putting into "notes": row 1: column id:`},
		{"a timestamp that is no time", func() error {
			err := db.Put(ctx, "notes", quarrymem.Row{"id": int64(3), "updated_at": "yesterday"})
			return err
		}, `quarrymem: putting into "notes": row 0: column updated_at:`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, tc.put(), tc.want)
			assert.Equal(t, []int64{1, 2}, list(t, notes), "the refused call wrote nothing")
		})
	}

	require.NoError(t, db.Put(ctx, "notes", row(1, "replaced")))
	page, err := notes.List(ctx, nil, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, "replaced", page.Items[0].Title, "a row replaces the row of its key")

	require.NoError(t, db.Delete(ctx, "notes", quarry.Key{int64(2)}, quarry.Key{int64(9)}))
	assert.Equal(t, []int64{1}, list(t, notes), "a key no row holds deletes nothing")
	require.ErrorContains(t, db.Delete(ctx, "notes", quarry.Key{"x"}), `quarrymem: deleting from "notes": key 0:`)
	require.ErrorContains(t, db.Delete(ctx, "drafts", quarry.Key{int64(1)}), `quarrymem: deleting from "drafts": no resource declares the table`)
}

// A write past MaxRows fails with ErrRowLimit and keeps nothing it wrote;
// in a transaction it ends the transaction, keeping nothing the
// transaction wrote.
func TestMaxRows_KeepsNothingTheWriteWrote(t *testing.T) {
	db := open(t, 2)
	notes := notesOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "notes", row(1, "a")))
	err := db.Put(ctx, "notes", row(2, "b"), row(3, "c"))
	require.ErrorIs(t, err, quarrymem.ErrRowLimit)
	require.EqualError(t, err, `quarrymem: table "notes": more than 2 rows: quarrymem: row limit`)
	assert.Equal(t, []int64{1}, list(t, notes))
	require.NoError(t, db.Put(ctx, "notes", row(1, "replaced"), row(2, "b")), "a replaced row is no new row")

	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, txn.Delete(ctx, "notes", quarry.Key{int64(1)}))
	require.ErrorIs(t, txn.Put(ctx, "notes", row(3, "c"), row(4, "d")), quarrymem.ErrRowLimit)
	require.ErrorIs(t, txn.Put(ctx, "notes", row(5, "e")), quarrymem.ErrTxnDone)
	require.ErrorIs(t, txn.Commit(ctx), quarrymem.ErrTxnDone)
	require.NoError(t, txn.Rollback(ctx))
	assert.Equal(t, []int64{1, 2}, list(t, notes), "the delete before the limit was dropped with the transaction")
	require.NoError(t, db.Put(ctx, "notes", row(2, "b")), "the ended transaction released the writer")
}

// A transaction's reads see its own writes, which the database's other
// reads see only once it commits; a rollback drops them. It holds the
// writer, so another write waits for it under its context.
func TestTxn_IsolatesItsWrites(t *testing.T) {
	db := open(t, 10)
	notes := notesOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "notes", row(1, "a")))

	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, txn.Put(ctx, "notes", row(2, "b")))
	inTxn, err := notes.In(quarrymem.Tx(txn))
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, list(t, inTxn))
	assert.Equal(t, []int64{1}, list(t, notes), "the write is the transaction's until it commits")

	waiting, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	err = db.Put(waiting, "notes", row(3, "c"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "quarrymem: waiting for the writer")
	_, err = db.Begin(waiting)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	require.NoError(t, txn.Commit(ctx))
	assert.Equal(t, []int64{1, 2}, list(t, notes))
	require.ErrorIs(t, txn.Commit(ctx), quarrymem.ErrTxnDone)
	require.NoError(t, txn.Rollback(ctx), "a settled transaction rolls back to nothing")
	_, err = inTxn.List(ctx, nil, quarry.Scope{})
	require.ErrorIs(t, err, quarrymem.ErrTxnDone)

	rolled, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, rolled.Delete(ctx, "notes", quarry.Key{int64(1)}))
	require.NoError(t, rolled.Rollback(ctx))
	assert.Equal(t, []int64{1, 2}, list(t, notes))

	tx, err := notes.Provider().Begin(ctx)
	require.NoError(t, err)
	scoped, err := notes.In(tx)
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 2}, list(t, scoped), "quarry.Provider.Begin runs on the same transactions")
	require.NoError(t, tx.Rollback(ctx))

	other := open(t, 10)
	_, err = quarry.New[note](other.Provider(), "notes")
	require.NoError(t, err)
	otherTxn, err := other.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, otherTxn.Rollback(t.Context())) })
	_, err = notes.In(quarrymem.Tx(otherTxn))
	require.ErrorContains(t, err, "quarrymem: not a transaction of this database")
}

// Close drops every row, and every later operation reports ErrClosed.
func TestClose_EndsEveryOperation(t *testing.T) {
	db, err := quarrymem.Open(t.Context(), quarrymem.Config{MaxRows: 10})
	require.NoError(t, err)
	notes := notesOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "notes", row(1, "a")))
	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, txn.Put(ctx, "notes", row(2, "b")))

	require.NoError(t, db.Close())
	require.ErrorIs(t, db.Ping(ctx), quarrymem.ErrClosed)
	require.ErrorIs(t, db.Put(ctx, "notes", row(3, "c")), quarrymem.ErrClosed)
	require.ErrorIs(t, db.Delete(ctx, "notes", quarry.Key{int64(1)}), quarrymem.ErrClosed)
	_, err = db.Begin(ctx)
	require.ErrorIs(t, err, quarrymem.ErrClosed)
	_, err = notes.List(ctx, nil, quarry.Scope{})
	require.ErrorIs(t, err, quarrymem.ErrClosed)
	require.ErrorIs(t, txn.Commit(ctx), quarrymem.ErrClosed, "a transaction open at Close commits nothing")
}

type listed struct {
	ID     string   `json:"id"     db:"id"     quarry:"filter,sort"`
	Name   string   `json:"name"   db:"name"   quarry:"filter,sort,facet"`
	Rank   int64    `json:"rank"   db:"rank"   quarry:"filter,sort,facet"`
	Labels []string `json:"labels" db:"labels" quarry:"filter,facet"`
	Meta   struct {
		Color string `json:"color"`
	} `json:"meta" db:"meta"`
	Tags []string `json:"tags" db:"-" quarry:"filter,include" relation:"listed_tags,listed_id,tag_id,id"`
}

// A list evaluates its request over the stored rows: the page holds the
// rows past its cursor in sort order, either way, and the count, the facets
// and the includes come from the same rows, the count and facets over the
// whole population whatever the cursor.
func TestList_PagesCountsFacetsAndIncludes(t *testing.T) {
	db := open(t, 10)
	items, err := quarry.New[listed](db.Provider(), "listed")
	require.NoError(t, err)
	require.NoError(t, db.Put(t.Context(), "listed",
		quarrymem.Row{"id": "a", "name": "alpha", "rank": int64(3), "labels": []string{"x", "y"}, "meta": map[string]any{"color": "red"}},
		quarrymem.Row{"id": "b", "name": "beta", "rank": int64(1), "labels": []string{"y"}},
		quarrymem.Row{"id": "c", "name": "gamma", "rank": int64(2)},
	))
	require.NoError(t, db.Put(t.Context(), "listed_tags",
		quarrymem.Row{"listed_id": "a", "tag_id": "t1"}, quarrymem.Row{"listed_id": "a", "tag_id": "t2"}, quarrymem.Row{"listed_id": "c", "tag_id": "t1"}))
	list := func(t *testing.T, cursor filter.Cursor) *filter.Page[listed] {
		t.Helper()
		req, err := items.ParseListInput(quarry.ListInput{
			Filter: `{"rank":{"$gte":2}}`, Sort: "-rank", Cursor: string(cursor), PageSize: 1,
			IncludeTotal: true, Facets: []string{"name", "labels"}, Include: []string{"tags"},
		})
		require.NoError(t, err)
		page, err := items.List(t.Context(), req, quarry.Scope{})
		require.NoError(t, err)
		return page
	}
	ids := func(page *filter.Page[listed]) []string {
		out := make([]string, len(page.Items))
		for i, item := range page.Items {
			out[i] = item.ID
		}
		return out
	}

	first := list(t, "")
	assert.Equal(t, []string{"a"}, ids(first))
	assert.Equal(t, []string{"x", "y"}, first.Items[0].Labels)
	assert.Equal(t, "red", first.Items[0].Meta.Color)
	assert.True(t, first.PageInfo.HasNextPage)
	assert.False(t, first.PageInfo.HasPrevPage)
	require.NotNil(t, first.PageInfo.TotalCount)
	assert.Equal(t, int64(2), *first.PageInfo.TotalCount, "b falls outside the filter")
	assert.Equal(t, map[string][]filter.FacetBucket{
		"name":   {{Key: "alpha", Count: 1}, {Key: "gamma", Count: 1}},
		"labels": {{Key: "x", Count: 1}, {Key: "y", Count: 1}},
	}, first.Facets)
	assert.Equal(t, map[string]map[string][]string{"tags": {"a": {"t1", "t2"}}}, first.Relations, "the page's own pairs")

	second := list(t, first.PageInfo.EndCursor)
	assert.Equal(t, []string{"c"}, ids(second))
	assert.False(t, second.PageInfo.HasNextPage)
	assert.True(t, second.PageInfo.HasPrevPage)
	require.NotNil(t, second.PageInfo.TotalCount)
	assert.Equal(t, int64(2), *second.PageInfo.TotalCount, "the count ignores the cursor")
	assert.Equal(t, first.Facets, second.Facets, "so do the facets")
	assert.Equal(t, map[string]map[string][]string{"tags": {"c": {"t1"}}}, second.Relations)

	back := list(t, second.PageInfo.StartCursor)
	assert.Equal(t, []string{"a"}, ids(back), "a backward cursor reads the page before")
	assert.True(t, back.PageInfo.HasNextPage)
}

type tagged struct {
	ID    string            `json:"id"    db:"id"    quarry:"filter,sort"`
	Name  string            `json:"name"  db:"name"  quarry:"filter,patch"`
	Attrs map[string]string `json:"attrs" db:"attrs" quarry:"patch" patch_ops:"replace,add,remove"`
	Tags  []string          `json:"tags"  db:"-"     quarry:"filter,patch,include" relation:"tagged_tags,tagged_id,tag_id,id"`
}

// taggedOn builds the tagged resource, whose patches may write members of
// attrs, and writes a, tagged x, and b, untagged.
func taggedOn(t *testing.T, db *quarrymem.Database) *quarry.Resource[tagged] {
	t.Helper()
	r, err := quarry.New[tagged](db.Provider(), "tagged", quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		err := s.Patch.AddPath("/attrs/*", &patch.PathSchema{
			AllowedOps: []patch.PatchOp{patch.PatchOpAdd, patch.PatchOpReplace, patch.PatchOpRemove},
			DataType:   core.FieldTypeString, SQLColumn: "attrs",
		})
		return err
	}))
	require.NoError(t, err)
	require.NoError(t, db.Put(t.Context(), "tagged",
		quarrymem.Row{"id": "a", "name": "alpha", "attrs": map[string]string{"k": "v"}},
		quarrymem.Row{"id": "b", "name": "beta", "attrs": map[string]string{}}))
	return r
}

// stored is the row of id as r lists it, with its tags.
func stored(t *testing.T, r *quarry.Resource[tagged], id string) tagged {
	t.Helper()
	req, err := r.ParseListInput(quarry.ListInput{Filter: `{"id":"` + id + `"}`, Include: []string{"tags"}})
	require.NoError(t, err)
	page, err := r.List(t.Context(), req, quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	item := page.Items[0]
	item.Tags = page.Relations["tags"][id]
	return item
}

// An update writes the patch's columns and relations together, or, when
// any part fails, nothing: a member operation the stored document does not
// allow is the operation's own error and writes no target, and a write in
// a transaction that fails restores the transaction to where it stood,
// which goes on.
func TestUpdate_WritesAllOrNothing(t *testing.T) {
	db := open(t, 10)
	r := taggedOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "tagged_tags", quarrymem.Row{"tagged_id": "a", "tag_id": "x"}))

	p, err := r.ParseMergePatch([]byte(`{"name":"renamed","tags":["y","z"]}`))
	require.NoError(t, err)
	res, err := r.Update(ctx, p, quarry.ByID("a"), quarry.Scope{})
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	assert.Equal(t, int64(3), res.RelationRows, "x removed, y and z written")
	assert.Equal(t, tagged{ID: "a", Name: "renamed", Attrs: map[string]string{"k": "v"}, Tags: []string{"y", "z"}}, stored(t, r, "a"))

	missing, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/name","value":"lost"},{"op":"remove","path":"/attrs/k"}]`))
	require.NoError(t, err)
	_, err = r.Update(ctx, missing, quarry.ByIDs("a", "b"), quarry.Scope{})
	pe, ok := errors.AsType[*core.ParseError](err)
	require.True(t, ok, "the operation's own error: %v", err)
	assert.Equal(t, "/attrs/k", pe.Path)
	_, ran := errors.AsType[*quarry.StatementError](err)
	assert.False(t, ran, "a refused operation is the patch's error, as the SQL providers' conflict statement reports it")
	assert.Equal(t, "renamed", stored(t, r, "a").Name, "a, which the operation applies to, is not written either")

	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, txn.Put(ctx, "tagged", quarrymem.Row{"id": "c", "name": "gamma", "attrs": map[string]string{}}))
	inTxn, err := r.In(quarrymem.Tx(txn))
	require.NoError(t, err)
	_, err = inTxn.Update(ctx, missing, quarry.ByIDs("a", "c"), quarry.Scope{})
	require.Error(t, err)
	res, err = inTxn.Update(ctx, p, quarry.ByID("c"), quarry.Scope{})
	require.NoError(t, err, "the transaction goes on after the failed update")
	require.Len(t, res.Changed, 1)
	require.NoError(t, txn.Commit(ctx))
	assert.Equal(t, tagged{ID: "c", Name: "renamed", Attrs: map[string]string{}, Tags: []string{"y", "z"}}, stored(t, r, "c"))
}

// A relation write past MaxRows fails with ErrRowLimit and keeps nothing
// the update wrote, its column changes included; in a transaction it ends
// the transaction.
func TestUpdate_RowLimitKeepsNothingTheUpdateWrote(t *testing.T) {
	db := open(t, 2)
	r := taggedOn(t, db)
	ctx := t.Context()
	require.NoError(t, db.Put(ctx, "tagged_tags", quarrymem.Row{"tagged_id": "a", "tag_id": "x"}))
	p, err := r.ParseMergePatch([]byte(`{"name":"renamed","tags":["x","y","z"]}`))
	require.NoError(t, err)
	_, err = r.Update(ctx, p, quarry.ByID("a"), quarry.Scope{})
	require.ErrorIs(t, err, quarrymem.ErrRowLimit)
	assert.Equal(t, tagged{ID: "a", Name: "alpha", Attrs: map[string]string{"k": "v"}, Tags: []string{"x"}}, stored(t, r, "a"))

	txn, err := db.Begin(ctx)
	require.NoError(t, err)
	require.NoError(t, txn.Delete(ctx, "tagged", quarry.Key{"b"}))
	inTxn, err := r.In(quarrymem.Tx(txn))
	require.NoError(t, err)
	_, err = inTxn.Update(ctx, p, quarry.ByID("a"), quarry.Scope{})
	require.ErrorIs(t, err, quarrymem.ErrRowLimit)
	require.ErrorIs(t, txn.Commit(ctx), quarrymem.ErrTxnDone)
	assert.Equal(t, "beta", stored(t, r, "b").Name, "the delete before the limit was dropped with the transaction")
}

// A pair table a resource keys by a column of its own, which no pair
// writes, reads its relation's pairs but holds no pair a membership change
// writes: the memory provider generates no keys.
func TestUpdate_RefusesPairsATableCannotKey(t *testing.T) {
	type pairRow struct {
		Seq      int64  `json:"seq"       db:"seq"`
		TaggedID string `json:"tagged_id" db:"tagged_id"`
		TagID    string `json:"tag_id"    db:"tag_id"`
	}
	db := open(t, 10)
	_, err := quarry.New[pairRow](db.Provider(), "tagged_tags", quarry.PrimaryKey("seq"))
	require.NoError(t, err)
	r := taggedOn(t, db)
	require.NoError(t, db.Put(t.Context(), "tagged_tags", quarrymem.Row{"seq": int64(9), "tagged_id": "b", "tag_id": "x"}))
	assert.Equal(t, []string{"x"}, stored(t, r, "b").Tags)

	p, err := r.ParseMergePatch([]byte(`{"tags":["y"]}`))
	require.NoError(t, err)
	_, err = r.Update(t.Context(), p, quarry.ByID("b"), quarry.Scope{})
	require.ErrorContains(t, err, `quarry: tagged: relations: quarrymem: relation tags: pair table "tagged_tags": key column seq: NULL`)
	assert.Equal(t, []string{"x"}, stored(t, r, "b").Tags, "the replace's removal was undone with it")
}

// patched is a resource whose relation its patches write and its filters
// do not read.
type patched struct {
	ID   string   `json:"id"   db:"id"   quarry:"filter,sort"`
	Tags []string `json:"tags" db:"-"    quarry:"patch" relation:"patched_tags,patched_id,tag_id,id"`
}

// patchedPair is a row of patched's pair table, keyed by both its columns.
type patchedPair struct {
	PatchedID string `json:"patched_id" db:"patched_id" quarry:"filter,sort"`
	TagID     string `json:"tag_id"     db:"tag_id"     quarry:"filter,sort"`
}

// A relation a resource patches but does not filter declares its pair
// table as a filtered one does, so a patch writes and removes its pairs.
func TestUpdate_WritesARelationOnlyPatchesReach(t *testing.T) {
	db := open(t, 10)
	r, err := quarry.New[patched](db.Provider(), "patched")
	require.NoError(t, err)
	pairs, err := quarry.New[patchedPair](db.Provider(), "patched_tags", quarry.PrimaryKey("patched_id", "tag_id"))
	require.NoError(t, err)
	require.NoError(t, db.Put(t.Context(), "patched", quarrymem.Row{"id": "a"}, quarrymem.Row{"id": "b"}))
	held := func() []patchedPair {
		page, err := pairs.List(t.Context(), nil, quarry.Scope{})
		require.NoError(t, err)
		return page.Items
	}

	p, err := r.ParseMergePatch([]byte(`{"tags":["x","y"]}`))
	require.NoError(t, err)
	res, err := r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, int64(2), res.RelationRows)
	assert.Equal(t, []patchedPair{{"a", "x"}, {"a", "y"}}, held())

	p, err = r.ParsePatch([]byte(`[{"op":"remove","path":"/tags","value":["x"]}]`))
	require.NoError(t, err)
	res, err = r.Update(t.Context(), p, quarry.ByIDs("a", "b"), quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, int64(1), res.RelationRows)
	assert.Equal(t, []patchedPair{{"a", "y"}}, held())
}

// slot is a row keyed by two columns.
type slot struct {
	Shelf string `json:"shelf" db:"shelf" quarry:"filter,sort"`
	Bin   int64  `json:"bin"   db:"bin"   quarry:"filter,sort"`
	Label string `json:"label" db:"label" quarry:"filter,sort"`
}

// walkPages lists every page of slots under input, forward from the first
// page by each page's end cursor, and backward from the last page by each
// page's start cursor, and returns each walk's rows in walk order and the
// totals its pages report, nil for none.
func walkPages(t *testing.T, r *quarry.Resource[slot], input quarry.ListInput) (forward, backward []slot, totals []*int64) {
	t.Helper()
	list := func() *filter.Page[slot] {
		req, err := r.ParseListInput(input)
		require.NoError(t, err)
		page, err := r.List(t.Context(), req, quarry.Scope{})
		require.NoError(t, err)
		totals = append(totals, page.PageInfo.TotalCount)
		return page
	}
	for {
		page := list()
		forward = append(forward, page.Items...)
		if !page.PageInfo.HasNextPage {
			break
		}
		input.Cursor = string(page.PageInfo.EndCursor)
	}
	for {
		page := list()
		backward = append(slices.Clone(page.Items), backward...)
		if !page.PageInfo.HasPrevPage {
			break
		}
		input.Cursor = string(page.PageInfo.StartCursor)
	}
	return forward, backward, totals
}

// A page sorted by the table's key in one direction, which counts no
// filter, reads the tree from its cursor and stops once it holds its rows,
// its count the table's size: it pages exactly as a page that counts a
// filter, which reads every row, forward and backward, and as a sort by
// other keys does.
func TestList_KeyOrderPagesAsAFullPass(t *testing.T) {
	db := open(t, 100)
	r, err := quarry.New[slot](db.Provider(), "slots", quarry.PrimaryKey("shelf", "bin"))
	require.NoError(t, err)
	var rows []quarrymem.Row
	var want []slot
	for _, shelf := range []string{"z", "x", "y"} {
		for bin := int64(5); bin >= 1; bin-- {
			label := fmt.Sprintf("%s%d", shelf, bin)
			rows = append(rows, quarrymem.Row{"shelf": shelf, "bin": bin, "label": label})
			want = append(want, slot{Shelf: shelf, Bin: bin, Label: label})
		}
	}
	require.NoError(t, db.Put(t.Context(), "slots", rows...))
	byKey := func(a, b slot) int {
		n := cmp.Or(strings.Compare(a.Shelf, b.Shelf), cmp.Compare(a.Bin, b.Bin))
		return n
	}
	slices.SortFunc(want, byKey)
	descending := slices.Clone(want)
	slices.Reverse(descending)

	for _, tt := range []struct {
		sort string
		want []slot
	}{
		{"", want},
		{"shelf", want},
		{"-shelf", descending},
		{"-shelf,-bin", descending},
		{"label", want},
	} {
		t.Run("sort "+tt.sort, func(t *testing.T) {
			total := int64(len(tt.want))
			for _, input := range []quarry.ListInput{
				{Sort: tt.sort, PageSize: 4},
				{Sort: tt.sort, PageSize: 4, IncludeTotal: true},
				{Sort: tt.sort, PageSize: 4, IncludeTotal: true, Filter: `{"bin":{"$gte":1}}`},
			} {
				forward, backward, totals := walkPages(t, r, input)
				assert.Equal(t, tt.want, forward, "%+v", input)
				assert.Equal(t, tt.want, backward, "%+v", input)
				for _, got := range totals {
					if input.IncludeTotal {
						assert.Equal(t, &total, got, "%+v", input)
					} else {
						assert.Nil(t, got, "%+v", input)
					}
				}
			}
		})
	}
}

// requireStatement asserts err is the cancellation of ctx, reported as
// the part of the notes resource's request named statement.
func requireStatement(t *testing.T, err error, statement string) {
	t.Helper()
	require.ErrorIs(t, err, context.Canceled)
	failed, ok := errors.AsType[*quarry.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, "notes", failed.Table)
	assert.Equal(t, statement, failed.Statement)
}

// A request whose context is done runs nothing, as a SQL provider's first
// statement fails under it, whether or not the writer is free: a list, its
// facets, an update and a batch, alone or in a transaction, which goes on.
func TestCancelledContext_RunsNothing(t *testing.T) {
	db := open(t, 10)
	notes := notesOn(t, db)
	require.NoError(t, db.Put(t.Context(), "notes", row(1, "first")))
	done, cancel := context.WithCancel(t.Context())
	cancel()
	p, err := notes.ParseMergePatch([]byte(`{"title":"x"}`))
	require.NoError(t, err)
	facets, err := notes.ParseFacets(url.Values{"facets": {"title"}})
	require.NoError(t, err)

	_, err = notes.List(done, nil, quarry.Scope{})
	requireStatement(t, err, "page")
	_, err = notes.Facets(done, facets, quarry.Scope{})
	requireStatement(t, err, "facets")
	_, err = notes.Update(done, p, quarry.ByID(int64(1)), quarry.Scope{})
	requireStatement(t, err, "begin")
	_, err = notes.UpdateBatch(done, []quarry.RowUpdate{{Key: quarry.Key{int64(1)}, Patch: p}}, quarry.Scope{}, quarry.UpdateBatchLimits{})
	requireStatement(t, err, "begin")
	require.ErrorIs(t, db.Put(done, "notes", row(2, "second")), context.Canceled)
	_, err = db.Begin(done)
	require.ErrorIs(t, err, context.Canceled)

	txn, err := db.Begin(t.Context())
	require.NoError(t, err)
	scoped, err := notes.In(quarrymem.Tx(txn))
	require.NoError(t, err)
	_, err = scoped.Update(done, p, quarry.ByID(int64(1)), quarry.Scope{})
	requireStatement(t, err, "savepoint")
	_, err = scoped.List(done, nil, quarry.Scope{})
	requireStatement(t, err, "page")
	require.NoError(t, txn.Put(t.Context(), "notes", row(3, "third")))
	require.NoError(t, txn.Commit(t.Context()))

	assert.Equal(t, []int64{1, 3}, list(t, notes))
	unchanged, err := notes.ParseList(url.Values{"title": {"first"}})
	require.NoError(t, err)
	page, err := notes.List(t.Context(), unchanged, quarry.Scope{})
	require.NoError(t, err)
	assert.Len(t, page.Items, 1, "no update wrote")
}
