//go:build integration

package quarrypgx_test

import (
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// BenchmarkListPartial lists a page of wide rows from the PostgreSQL test
// server, whole and under a field mask, through List and ListPartial
// (quarrytest.BenchWideLists): the columns a list reads cross the network
// and are decoded and scanned.
func BenchmarkListPartial(b *testing.B) {
	pool := pgtest.PostgresPool(b)
	ctx := pgtest.Context(b)
	_, err := pool.Exec(ctx, quarrytest.WideTable("JSONB"))
	if err != nil {
		b.Fatal(err)
	}
	insert := quarrytest.WideInsert(func(n int) string {
		placeholder := "$" + strconv.Itoa(n)
		return placeholder
	})
	batch := &pgx.Batch{}
	for i := range 1000 {
		batch.Queue(insert, quarrytest.WideValues(b, i)...)
	}
	err = pool.SendBatch(ctx, batch).Close()
	if err != nil {
		b.Fatal(err)
	}
	p, err := quarrypgx.New(ctx, pool)
	if err != nil {
		b.Fatal(err)
	}
	quarrytest.BenchWideLists(b, quarry.MustNew[quarrytest.WideRow](p, "wide_rows", quarry.PageSize(100, 100)))
}

// BenchmarkListExpand lists a page of owners with their children from the
// PostgreSQL test server, as keys, as keys and then the children's own
// list, and as an expansion, whole and under a mask
// (quarrytest.BenchExpandLists): each statement a round trip.
func BenchmarkListExpand(b *testing.B) {
	quarrytest.BenchExpandLists(b, benchProvider(b))
}

// BenchmarkStages lists and updates owners on the PostgreSQL test server
// on a provider without an observer and on one observed by a counter
// (quarrytest.BenchStages): what reporting the stages costs.
func BenchmarkStages(b *testing.B) {
	b.Run("unobserved", func(b *testing.B) { quarrytest.BenchStages(b, quarrytest.BenchStageOwners(b, benchProvider(b))) })
	b.Run("observed", func(b *testing.B) {
		counter := &quarrytest.StageCounter{}
		quarrytest.BenchStages(b, quarrytest.BenchStageOwners(b, benchProvider(b, quarrypgx.Observer(counter))))
		ended := counter.Ended()
		if ended == 0 {
			b.Fatal("no stage was observed")
		}
	})
}

// BenchmarkUpdateBatchTyped writes every column of a batch of rows of
// int8, float8, numeric, timestamptz, date, uuid and boolean columns on the
// PostgreSQL test server (quarrytest.BenchTypedUpdates): what binding each
// value costs beside the batch's round trips.
func BenchmarkUpdateBatchTyped(b *testing.B) {
	pool := pgtest.PostgresPool(b)
	ctx := pgtest.Context(b)
	_, err := pool.Exec(ctx, `CREATE TABLE typed_rows (
		id bigint PRIMARY KEY, i8 bigint NOT NULL, f8 double precision NOT NULL, num numeric NOT NULL,
		at timestamptz NOT NULL, day date NOT NULL, u uuid NOT NULL, flag boolean NOT NULL)`)
	if err != nil {
		b.Fatal(err)
	}
	batch := &pgx.Batch{}
	for id := range int64(quarrytest.TypedBenchRows) {
		batch.Queue(`INSERT INTO typed_rows VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, quarrytest.TypedBenchValues(id+1)...)
	}
	err = pool.SendBatch(ctx, batch).Close()
	if err != nil {
		b.Fatal(err)
	}
	p, err := quarrypgx.New(ctx, pool)
	if err != nil {
		b.Fatal(err)
	}
	quarrytest.BenchTypedUpdates(b, quarry.MustNew[quarrytest.TypedRow](p, "typed_rows"))
}

// benchProvider is the provider over a fresh schema of the test server
// holding the owners and children quarrytest.ExpandBenchData holds.
func benchProvider(b *testing.B, opts ...quarrypgx.Option) *quarry.Provider {
	b.Helper()
	pool := pgtest.PostgresPool(b)
	ctx := pgtest.Context(b)
	for _, table := range quarrytest.ExpandBenchTables(filter.PostgresDialect{}.CodePointOrder) {
		_, err := pool.Exec(ctx, table)
		if err != nil {
			b.Fatal(err)
		}
	}
	batch := &pgx.Batch{}
	for insert, rows := range quarrytest.ExpandBenchRows(func(n int) string {
		placeholder := "$" + strconv.Itoa(n)
		return placeholder
	}) {
		for _, row := range rows {
			batch.Queue(insert, row...)
		}
	}
	err := pool.SendBatch(ctx, batch).Close()
	if err != nil {
		b.Fatal(err)
	}
	p, err := quarrypgx.New(ctx, pool, opts...)
	if err != nil {
		b.Fatal(err)
	}
	return p
}
