//go:build integration

package corpus

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The catalog check (quarry.Provider.Check): PostgreSQL's and CockroachDB's
// catalogs declare each column's type, and a resource is checked against
// them once, by Check or by its first request, a declaration the schema
// contradicts refused for the resource's life. SQLite has no catalog to
// check against.

// undeclaredLevel reads a level column as text: it declares no enum.
type undeclaredLevel struct {
	N     int64   `json:"n"     db:"n"`
	Level *string `json:"level" db:"level" quarry:"filter,sort"`
}

// reorderedLevel declares its level column an enum of levelLabels in
// another order.
type reorderedLevel struct {
	N     int64   `json:"n"     db:"n"`
	Level *string `json:"level" db:"level" quarry:"filter,sort" storage:"enum" enum:"low,high,medium,'it''s urgent'"`
}

// untaggedTicket relates tickets to levels through a tag relation that
// declares no enum.
type untaggedTicket struct {
	ID     int64    `json:"id"     db:"id"`
	Levels []string `json:"levels" db:"-"  quarry:"filter,include" relation:"cc_ticket_levels,ticket_id,level" indexed:"true"`
}

// catalogLevelTable creates table, keyed by n, with a level column of the
// enum type cc_level (levelType).
func catalogLevelTable(t *testing.T, db *sql.DB, table string) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), "CREATE TABLE "+table+" (n bigint PRIMARY KEY, level cc_level)")
	require.NoError(t, err)
}

// checkReads are the tables each of stages' reads of the catalog names
// (quarry.Stage.Table): a resource's for a check of one, "" for a check of
// several.
func checkReads(stages []observedStage) []string {
	var tables []string
	for _, s := range stages {
		if s.Operation == quarry.OperationCheck && s.Name == quarry.StageCatalog {
			tables = append(tables, s.Table)
		}
	}
	return tables
}

// firstPage lists r's first page, for its error alone.
func firstPage[T any](ctx context.Context, t *testing.T, r *quarry.Resource[T]) error {
	t.Helper()
	req, err := r.ParseListInput(quarry.ListInput{})
	require.NoError(t, err)
	_, err = r.List(ctx, req, quarry.Scope{})
	return err
}

// catalogRefusals refuses each declaration the schema contradicts: a
// column of an enum, or of a domain over one, the resource declares no enum
// of; an enum of other labels or of the same in another order; an enum
// declared of a text column; and a relation's column of an enum its tag
// declares none of. A resource no Check answered is refused at its first
// request with the error Check returns, and a refusal is cached: no later
// Check or request reads the catalog for it.
func catalogRefusals(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		levelType(t, db, b, "cc_level")
		for _, stmt := range []string{
			"CREATE DOMAIN cc_level_d AS cc_level",
			"CREATE TABLE cc_text (n bigint PRIMARY KEY, level text)",
			"CREATE TABLE cc_domain (n bigint PRIMARY KEY, level cc_level_d)",
			"CREATE TABLE cc_tickets (id bigint PRIMARY KEY)",
			"CREATE TABLE cc_ticket_levels (ticket_id bigint, level cc_level, PRIMARY KEY (ticket_id, level))",
		} {
			_, err := db.ExecContext(t.Context(), stmt)
			require.NoError(t, err, stmt)
		}
		catalogLevelTable(t, db, "cc_undeclared")
		catalogLevelTable(t, db, "cc_reordered")
		const (
			labels = "(low, medium, high, it's urgent)"
			tag    = `enum:"low,medium,high,it's urgent"`
		)
		undeclaredText := "quarry: cc_undeclared.level: the database declares enum cc_level " + labels + `, and the resource declares no labels; declare it storage:"enum" with ` + tag
		undeclared := quarry.MustNew[undeclaredLevel](p, "cc_undeclared", quarry.PrimaryKey("n"))

		t.Run("at its first request", func(t *testing.T) {
			err := firstPage(t.Context(), t, undeclared)
			mismatch, ok := errors.AsType[*quarry.EnumMismatchError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, quarry.EnumMismatchError{
				Resource: "cc_undeclared", Table: "cc_undeclared", Column: "level",
				Type: "cc_level", Enum: true, Labels: levelLabels(),
			}, *mismatch)
			require.EqualError(t, err, undeclaredText)
			stages := recorder.take(t)
			assert.Equal(t, []string{"cc_undeclared"}, checkReads(stages), "the request reads the catalog for its resource")
			assert.Equal(t, []string{"acquire", "catalog", "constraints"}, stageNames(stages), "the refused request runs nothing")
		})
		t.Run("cached", func(t *testing.T) {
			err := firstPage(t.Context(), t, undeclared)
			require.EqualError(t, err, undeclaredText)
			err = p.Check(t.Context())
			require.EqualError(t, err, undeclaredText, "Check reports the refusal a request met")
			assert.Empty(t, recorder.take(t), "a refusal is not read again")
		})
		t.Run("at Check", func(t *testing.T) {
			reordered := quarry.MustNew[reorderedLevel](p, "cc_reordered", quarry.PrimaryKey("n"))
			text := quarry.MustNew[leveled](p, "cc_text", quarry.PrimaryKey("n"))
			domain := quarry.MustNew[leveled](p, "cc_domain", quarry.PrimaryKey("n"))
			quarry.MustNew[untaggedTicket](p, "cc_tickets")
			err := p.Check(t.Context())
			require.Error(t, err)
			assert.Equal(t, []string{
				"quarry: cc_reordered.level: enum labels (low, high, medium, it's urgent) differ from the database's cc_level " + labels + " in members or order",
				"quarry: cc_text.level: the resource declares enum labels " + labels + ", and the database's column is text, not an enum",
				"quarry: cc_tickets: relation levels: cc_ticket_levels.level: the database declares enum cc_level " + labels + `, and the resource declares no labels; declare it storage:"enum" with ` + tag,
				undeclaredText,
			}, strings.Split(err.Error(), "\n"), "in the order of their tables")
			assert.Equal(t, []string{""}, checkReads(recorder.take(t)), "one read for every resource Check had not read")

			err = firstPage(t.Context(), t, reordered)
			mismatch, ok := errors.AsType[*quarry.EnumMismatchError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, []string{"low", "high", "medium", "it's urgent"}, mismatch.Declared)
			require.NoError(t, firstPage(t.Context(), t, domain), "a domain over the enum its resource declares")
			require.Error(t, firstPage(t.Context(), t, text))
			assert.Empty(t, checkReads(recorder.take(t)), "each request has the verdict Check read")
		})
	})
}

// checkSignal records stages as stageRecorder does, and closes acquiring
// as a check's read starts to wait for a connection.
type checkSignal struct {
	stageRecorder
	once      sync.Once
	acquiring chan struct{}
}

func (s *checkSignal) StageStart(ctx context.Context, stage quarry.Stage) context.Context {
	if stage.Operation == quarry.OperationCheck && stage.Name == quarry.StageAcquire {
		s.once.Do(func() { close(s.acquiring) })
	}
	stageCtx := s.stageRecorder.StageStart(ctx, stage)
	return stageCtx
}

// awaitSignal waits for done to close; a minute without it fails the test
// rather than hang it.
func awaitSignal(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatalf("no %s in a minute", what)
	}
}

// catalogSharedRead holds the pool's one connection while a resource's
// first requests arrive together: the one whose read of the catalog waits
// for it answers every other, and all of them list once it is free.
func catalogSharedRead(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		signal := &checkSignal{acquiring: make(chan struct{})}
		p, db := b.with(observing(signal), onePooledConnection()).open(t)
		levelType(t, db, b, "cc_level")
		catalogLevelTable(t, db, "cc_levels")
		res := quarry.MustNew[leveled](p, "cc_levels", quarry.PrimaryKey("n"))
		held, err := db.Conn(t.Context())
		require.NoError(t, err)

		const requests = 8
		errs := make([]error, requests)
		var started, done sync.WaitGroup
		for i := range requests {
			started.Add(1)
			done.Go(func() {
				started.Done()
				errs[i] = firstPage(t.Context(), t, res)
			})
		}
		started.Wait()
		awaitSignal(t, signal.acquiring, "read of the catalog")
		require.NoError(t, held.Close())
		done.Wait()
		for i, err := range errs {
			require.NoError(t, err, "request %d", i)
		}
		assert.Equal(t, []string{"cc_levels"}, checkReads(signal.take(t)), "one read answers every request")
	})
}

// catalogRetry fails a resource's check at the catalog timeout while the
// pool's one connection is held: the request returns the read's failure,
// named as its acquire stage, and the next request, the connection free,
// reads the catalog again and lists.
func catalogRetry(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder), onePooledConnection(), catalogTimeout(time.Second)).open(t)
		levelType(t, db, b, "cc_level")
		catalogLevelTable(t, db, "cc_levels")
		res := quarry.MustNew[leveled](p, "cc_levels", quarry.PrimaryKey("n"))
		held, err := db.Conn(t.Context())
		require.NoError(t, err)

		err = firstPage(t.Context(), t, res)
		failed, ok := errors.AsType[*quarry.StatementError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, "cc_levels", failed.Table)
		assert.Equal(t, "acquire", failed.Statement)
		require.ErrorIs(t, err, context.DeadlineExceeded, "the catalog timeout ends the read")
		stages := recorder.take(t)
		require.Len(t, stages, 1)
		assert.Equal(t, quarry.OperationCheck, stages[0].Operation)
		require.ErrorIs(t, err, stages[0].Err, "the stage ends with the request's failure")

		require.NoError(t, held.Close())
		require.NoError(t, firstPage(t.Context(), t, res), "a failed read is not cached")
		assert.Equal(t, []string{"cc_levels"}, checkReads(recorder.take(t)))
		require.NoError(t, firstPage(t.Context(), t, res))
		assert.Empty(t, checkReads(recorder.take(t)))
	})
}

// catalogIncremental reads the catalog only for what no read has answered:
// Check again reads nothing, a resource built after it is read on its own,
// and the resources a model binds after it are read together, in one read,
// a relation's pair table with its owner.
func catalogIncremental(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		levelType(t, db, b, "cc_level")
		catalogLevelTable(t, db, "cc_first")
		catalogLevelTable(t, db, "cc_second")
		_, err := db.ExecContext(t.Context(), "CREATE TABLE cc_pairs (first_n bigint, second_n bigint, PRIMARY KEY (first_n, second_n))")
		require.NoError(t, err)

		quarry.MustNew[leveled](p, "cc_first", quarry.PrimaryKey("n"))
		require.NoError(t, p.Check(t.Context()))
		assert.Equal(t, []string{"cc_first"}, checkReads(recorder.take(t)))
		require.NoError(t, p.Check(t.Context()))
		assert.Empty(t, checkReads(recorder.take(t)), "nothing is left to read")

		second := quarry.MustNew[leveled](p, "cc_second", quarry.PrimaryKey("n"))
		require.NoError(t, p.Check(t.Context()))
		assert.Equal(t, []string{"cc_second"}, checkReads(recorder.take(t)), "the resource built since")
		require.NoError(t, firstPage(t.Context(), t, second))
		assert.Empty(t, checkReads(recorder.take(t)))

		firstDef := quarry.MustDefine[leveled]("cc_first", quarry.PrimaryKey("n"))
		secondDef := quarry.MustDefine[leveled]("cc_second", quarry.PrimaryKey("n"))
		model := quarry.MustModel(quarry.Related(firstDef, "seconds", quarry.ManyToMany(secondDef, quarry.Through("cc_pairs", "first_n", "second_n"))))
		bound := quarrytest.BindModel(t, model, p)
		require.NoError(t, p.Check(t.Context()))
		assert.Len(t, checkReads(recorder.take(t)), 1, "one read answers the resources the model bound")
		require.NoError(t, firstPage(t.Context(), t, quarry.Of(bound, firstDef)))
		assert.Empty(t, checkReads(recorder.take(t)))
	})
}

// catalogTableCreatedLater refuses a resource whose table the database
// lacks without caching the refusal: Check and each request read the
// catalog again, and the check passes once the table is created.
func catalogTableCreatedLater(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		levelType(t, db, b, "cc_level")
		res := quarry.MustNew[leveled](p, "cc_later", quarry.PrimaryKey("n"))

		err := p.Check(t.Context())
		require.ErrorIs(t, err, quarry.ErrTableNotFound)
		require.EqualError(t, err, "quarry: cc_later: table cc_later: the database has no such table")
		require.ErrorIs(t, firstPage(t.Context(), t, res), quarry.ErrTableNotFound)
		assert.Equal(t, []string{"cc_later", "cc_later"}, checkReads(recorder.take(t)), "each reads the catalog again")

		catalogLevelTable(t, db, "cc_later")
		require.NoError(t, p.Check(t.Context()))
		require.NoError(t, firstPage(t.Context(), t, res))
		assert.Equal(t, []string{"cc_later"}, checkReads(recorder.take(t)))
	})
}

// versioned is a row of a table whose version column a migration adds
// once the provider is open.
type versioned struct {
	N       int64 `json:"n"       db:"n"`
	Version int64 `json:"version" db:"version"`
}

// keyOnly is a row of a table of keys alone.
type keyOnly struct {
	N int64 `json:"n" db:"n"`
}

// catalogColumnAddedLater refuses a resource whose table lacks a column
// its statements name, its own or a relation's key column, naming each,
// without caching the refusal: Check and each request read the catalog
// again, and the check passes once a migration adds the columns.
func catalogColumnAddedLater(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		ctx := t.Context()
		for _, stmt := range []string{
			"CREATE TABLE cc_marked (n bigint PRIMARY KEY)",
			"CREATE TABLE cc_versioned (n bigint PRIMARY KEY)",
			"CREATE TABLE cc_marks (versioned_n bigint)",
		} {
			_, err := db.ExecContext(ctx, stmt)
			require.NoError(t, err)
		}
		marked := quarry.MustDefine[keyOnly]("cc_marked", quarry.PrimaryKey("n"))
		resDef := quarry.MustDefine[versioned]("cc_versioned", quarry.PrimaryKey("n"))
		model := quarry.MustModel(quarry.Related(resDef, "marks", quarry.ManyToMany(marked, quarry.Through("cc_marks", "versioned_n", "marked_n"))))
		bound := quarrytest.BindModel(t, model, p)
		require.NoError(t, firstPage(ctx, t, quarry.Of(bound, marked)), "the relation's target reads and passes on its own")
		recorder.take(t)
		res := quarry.Of(bound, resDef)

		err := p.Check(ctx)
		require.ErrorIs(t, err, quarry.ErrColumnNotFound)
		require.EqualError(t, err, "quarry: cc_versioned: table cc_versioned: column version: the table has no such column\n"+
			"quarry: cc_versioned: relation marks: table cc_marks: column marked_n: the table has no such column")
		require.ErrorIs(t, firstPage(ctx, t, res), quarry.ErrColumnNotFound)
		assert.Equal(t, []string{"cc_versioned", "cc_versioned"}, checkReads(recorder.take(t)), "each reads the catalog again")

		for _, stmt := range []string{
			"ALTER TABLE cc_versioned ADD COLUMN version bigint NOT NULL DEFAULT 1",
			"ALTER TABLE cc_marks ADD COLUMN marked_n bigint",
		} {
			_, err = db.ExecContext(ctx, stmt)
			require.NoError(t, err)
		}
		require.NoError(t, p.Check(ctx))
		require.NoError(t, firstPage(ctx, t, res))
		assert.Equal(t, []string{"cc_versioned"}, checkReads(recorder.take(t)))
	})
}

// cased is a row of a table whose columns SQLite names in another case
// than the resource, one of them generated.
type cased struct {
	N       int64 `json:"n"       db:"n"`
	Version int64 `json:"version" db:"version"`
	Doubled int64 `json:"doubled" db:"doubled"`
}

// catalogSQLiteColumnNames finds each column a SQLite statement can name:
// in any ASCII case, as SQLite compares names, quoted or not, and a
// generated column, which SQLite's pragma_table_info leaves out. A declared
// key and a declared unique constraint name their columns the same way.
func catalogSQLiteColumnNames(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		ctx := t.Context()
		_, err := db.ExecContext(ctx, `CREATE TABLE cc_cased (N bigint PRIMARY KEY, "VERSION" bigint NOT NULL, Doubled bigint GENERATED ALWAYS AS (N * 2) VIRTUAL, UNIQUE ("VERSION", N))`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO cc_cased (N, "VERSION") VALUES (3, 1)`)
		require.NoError(t, err)
		res := quarry.MustNew[cased](p, "cc_cased", quarry.PrimaryKey("n"), quarry.Unique("cc_cased_version", "version", "n"))

		require.NoError(t, p.Check(ctx))
		req, err := res.ParseListInput(quarry.ListInput{})
		require.NoError(t, err)
		page, err := res.List(ctx, req, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, []cased{{N: 3, Version: 1, Doubled: 6}}, page.Items)
	})
}

// catalogReadInTheTransaction: on SQLite, whose database is by default the
// one connection a transaction holds, a request in a transaction checks
// its resource by reading the catalog in that transaction, where a read on
// the database would wait for the transaction to end; the verdict is the
// resource's, so a request outside it reads nothing.
func catalogReadInTheTransaction(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		recorder := &stageRecorder{}
		p, db := b.with(observing(recorder)).open(t)
		catalogLevelTable(t, db, "cc_levels")
		res := quarry.MustNew[leveled](p, "cc_levels", quarry.PrimaryKey("n"))
		ctx := t.Context()

		tx, err := p.Begin(ctx)
		require.NoError(t, err)
		scoped, err := res.In(tx)
		require.NoError(t, err)
		require.NoError(t, firstPage(ctx, t, scoped))
		require.NoError(t, tx.Commit(ctx))
		assert.Equal(t, []string{"cc_levels"}, checkReads(recorder.take(t)), "one read, in the transaction")

		require.NoError(t, firstPage(ctx, t, res))
		assert.Empty(t, checkReads(recorder.take(t)), "the verdict outlives the transaction")
	})
}

// catalogBuildersBeforeCheck: a SQL builder types its statements by what
// the catalog check has read. CockroachDB, which cannot type every
// parameter itself, refuses to build over a table no read has found, the
// resource's own or a relation's, until Check reads it
// (quarry.ErrCatalogUnchecked); PostgreSQL and SQLite build without one.
// Each statement built selects the rows the filter admits.
func catalogBuildersBeforeCheck(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		levelType(t, db, b, "cc_level")
		catalogLevelTable(t, db, "cc_first")
		catalogLevelTable(t, db, "cc_second")
		_, err := db.ExecContext(t.Context(), "CREATE TABLE cc_pairs (first_n bigint, second_n bigint, PRIMARY KEY (first_n, second_n))")
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), "INSERT INTO cc_first (n, level) VALUES (1, 'high'), (2, 'low'), (3, 'medium')")
		require.NoError(t, err)
		first := quarry.MustNew[leveled](p, "cc_first", quarry.PrimaryKey("n"))
		listedBy := func(t *testing.T, r *quarry.Resource[leveled]) ([]int64, error) {
			t.Helper()
			req, err := r.ParseList(url.Values{filter.ParamFilter: {`{"level":{"$in":["high","medium"]}}`}})
			require.NoError(t, err)
			plan, err := r.BuildList(req, quarry.Scope{})
			if err != nil {
				return nil, err
			}
			rows := quarrytest.ResourceRows(t, r, plan.Page)
			ns := quarrytest.ItemIDs(rows, func(l leveled) int64 { return l.N })
			return ns, nil
		}
		listed := func(t *testing.T) ([]int64, error) {
			t.Helper()
			ns, err := listedBy(t, first)
			return ns, err
		}
		created := func(t *testing.T) error {
			t.Helper()
			rows, err := first.ParseCreateBatch([]byte(`[{"n":4}]`))
			require.NoError(t, err)
			_, err = first.BuildCreate(t.Context(), rows, quarry.Scope{})
			return err
		}
		refuses := b.engine == Cockroach

		ns, err := listed(t)
		if refuses {
			require.ErrorIs(t, err, quarry.ErrCatalogUnchecked)
			require.EqualError(t, err, "quarry: cc_first: table cc_first: not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements")
			require.ErrorIs(t, created(t), quarry.ErrCatalogUnchecked, "a create's document is typed by the catalog too")
		} else {
			require.NoError(t, err, "a database that types every parameter itself needs no check")
			assert.Equal(t, []int64{1, 3}, ns)
			require.NoError(t, created(t))
		}
		require.NoError(t, p.Check(t.Context()))
		ns, err = listed(t)
		require.NoError(t, err)
		assert.Equal(t, []int64{1, 3}, ns)
		require.NoError(t, created(t))

		firstDef := quarry.MustDefine[leveled]("cc_first", quarry.PrimaryKey("n"))
		secondDef := quarry.MustDefine[leveled]("cc_second", quarry.PrimaryKey("n"))
		model := quarry.MustModel(quarry.Related(firstDef, "seconds", quarry.ManyToMany(secondDef, quarry.Through("cc_pairs", "first_n", "second_n"))))
		bound := quarrytest.BindModel(t, model, p)
		related := quarry.Of(bound, firstDef)
		ns, err = listedBy(t, related)
		if refuses {
			require.ErrorIs(t, err, quarry.ErrCatalogUnchecked)
			require.EqualError(t, err, "quarry: cc_first: tables cc_pairs, cc_second: not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements")
		} else {
			require.NoError(t, err)
			assert.Equal(t, []int64{1, 3}, ns)
		}
		require.NoError(t, p.Check(t.Context()))
		ns, err = listedBy(t, related)
		require.NoError(t, err)
		assert.Equal(t, []int64{1, 3}, ns)
	})
}

// filledKey is a row whose key the database fills (DatabaseKeys).
type filledKey struct {
	ID   int64  `json:"id"   db:"id"   quarry:"filter,sort"`
	Name string `json:"name" db:"name" quarry:"filter,patch"`
}

// catalogDatabaseFills holds each column a create leaves to the database
// to one the database fills. A DatabaseDefault column with a default of its
// own or of its domain, or a generation expression, binds and comes back
// with what the database stored, as does a DatabaseKeys key that is an
// identity, has a default or is SQLite's rowid. One the database leaves
// NULL is refused, at its first request and by Check, with a
// *DeclarationError naming the table and the column. SkipCatalogCheck
// leaves PostgreSQL's and CockroachDB's check reading the columns, so it
// still refuses one, and SQLite's checking nothing.
func catalogDatabaseFills(t *testing.T, engine Engine) {
	key := map[Kind]string{
		SQLite:    "id INTEGER PRIMARY KEY",
		Postgres:  "id BIGINT GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY",
		Cockroach: "id INT8 PRIMARY KEY DEFAULT unique_rowid()",
	}
	statements := []string{
		"CREATE TABLE cf_defaulted (id TEXT PRIMARY KEY, name TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'draft')",
		"CREATE TABLE cf_generated (id TEXT PRIMARY KEY, name TEXT NOT NULL, state TEXT GENERATED ALWAYS AS (upper(name)) STORED)",
		"CREATE TABLE cf_bare (id TEXT PRIMARY KEY, name TEXT NOT NULL, state TEXT)",
		"CREATE TABLE cf_bare_keys (id BIGINT PRIMARY KEY, name TEXT NOT NULL)",
	}
	refusals := []string{
		`quarry: cf_bare: declares DatabaseDefault("state"), which table cf_bare does not hold: column state has no default, identity or generation expression`,
		`quarry: cf_bare_keys: declares DatabaseKeys(), which table cf_bare_keys does not hold: column id has no default, identity or generation expression`,
	}
	if engine.Kind == SQLite {
		// Declared DESC, an INTEGER PRIMARY KEY is no rowid.
		statements = append(statements, "CREATE TABLE cf_desc_keys (id INTEGER PRIMARY KEY DESC, name TEXT NOT NULL)")
		refusals = append(refusals, `quarry: cf_desc_keys: declares DatabaseKeys(), which table cf_desc_keys does not hold: column id has no default, identity or generation expression`)
	} else {
		statements = append(statements,
			"CREATE DOMAIN cf_state AS TEXT DEFAULT 'draft'",
			"CREATE TABLE cf_domain (id TEXT PRIMARY KEY, name TEXT NOT NULL, state cf_state)")
	}
	open := func(t *testing.T, b sqlBackend) *quarry.Provider {
		t.Helper()
		p, db := b.open(t)
		dbtest.Exec(t, db, "CREATE TABLE cf_keyed ("+key[b.engine]+", name TEXT NOT NULL)")
		for _, stmt := range statements {
			dbtest.Exec(t, db, stmt)
		}
		return p
	}
	// refused binds the resources the check refuses, and returns cf_bare's.
	refused := func(p *quarry.Provider) *quarry.Resource[createdDraft] {
		bare := quarry.MustNew[createdDraft](p, "cf_bare", quarry.DatabaseDefault("state"))
		quarry.MustNew[filledKey](p, "cf_bare_keys", quarry.DatabaseKeys())
		if engine.Kind == SQLite {
			quarry.MustNew[filledKey](p, "cf_desc_keys", quarry.DatabaseKeys())
		}
		return bare
	}
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		ctx := t.Context()
		var all quarry.Scope
		p := open(t, b)
		bare := refused(p)

		t.Run("at its first request", func(t *testing.T) {
			_, err := bare.Create(ctx, batch(t, bare, `[{"id":"a","name":"one"}]`), all)
			declaration, ok := errors.AsType[*quarry.DeclarationError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, quarry.DeclarationError{
				Resource: "cf_bare", Table: "cf_bare", Declared: `DatabaseDefault("state")`,
				Database: "column state has no default, identity or generation expression",
			}, *declaration)
			require.EqualError(t, err, refusals[0])
		})
		t.Run("at Check", func(t *testing.T) {
			err := p.Check(ctx)
			require.Error(t, err)
			assert.Equal(t, refusals, strings.Split(err.Error(), "\n"), "in the order of their tables")
		})
		t.Run("filled", func(t *testing.T) {
			states := map[string]string{"cf_defaulted": "draft", "cf_generated": "ONE"}
			if engine.Kind != SQLite {
				states["cf_domain"] = "draft"
			}
			for table, state := range states {
				drafts := quarry.MustNew[createdDraft](p, table, quarry.DatabaseDefault("state"))
				res, err := drafts.Create(ctx, batch(t, drafts, `[{"id":"a","name":"one"}]`), all)
				require.NoError(t, err, table)
				assert.Equal(t, []string{"a:one:" + state}, quarrytest.ItemIDs(res.Created, createdDraftState), table)
			}
			keyed := quarry.MustNew[filledKey](p, "cf_keyed", quarry.DatabaseKeys())
			res, err := keyed.Create(ctx, batch(t, keyed, `[{"name":"one"}]`), all)
			require.NoError(t, err)
			require.Len(t, res.Created, 1)
			assert.NotZero(t, res.Created[0].ID, "the key the database gave the row")
		})
		t.Run("skipped", func(t *testing.T) {
			skipping := open(t, b.with(skipCatalogCheck()))
			refused(skipping)
			err := skipping.Check(ctx)
			if engine.Kind == SQLite {
				require.NoError(t, err, "SQLite's SkipCatalogCheck checks nothing")
				return
			}
			require.Error(t, err, "the columns are read whatever constraints are")
			assert.Equal(t, refusals, strings.Split(err.Error(), "\n"))
		})
	})
}
