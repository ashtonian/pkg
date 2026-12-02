//go:build unit

package quarrysql_test

import (
	"strconv"
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// BenchmarkListPartial lists a page of wide rows from an in-memory
// database, whole and under a field mask, through List and ListPartial
// (quarrytest.BenchWideLists): the cost of the columns a list reads, scans
// and decodes, without a network between.
func BenchmarkListPartial(b *testing.B) {
	db := quarrysql.MemoryDB(b)
	dbtest.Exec(b, db, quarrytest.WideTable("TEXT"))
	insert := quarrytest.WideInsert(func(n int) string {
		placeholder := "?" + strconv.Itoa(n)
		return placeholder
	})
	for i := range 1000 {
		_, err := db.ExecContext(b.Context(), insert, quarrytest.WideValues(b, i)...)
		if err != nil {
			b.Fatal(err)
		}
	}
	p, err := quarrysql.New(b.Context(), db)
	if err != nil {
		b.Fatal(err)
	}
	quarrytest.BenchWideLists(b, quarry.MustNew[quarrytest.WideRow](p, "wide_rows", quarry.PageSize(100, 100)))
}

// BenchmarkListExpand lists a page of owners with their children from an
// in-memory database, as keys, as keys and then the children's own list,
// and as an expansion, whole and under a mask (quarrytest.BenchExpandLists).
func BenchmarkListExpand(b *testing.B) {
	quarrytest.BenchExpandLists(b, benchProvider(b))
}

// BenchmarkStages lists and updates owners from an in-memory database on a
// provider without an observer and on one observed by a counter
// (quarrytest.BenchStages): what reporting the stages costs.
func BenchmarkStages(b *testing.B) {
	b.Run("unobserved", func(b *testing.B) { quarrytest.BenchStages(b, quarrytest.BenchStageOwners(b, benchProvider(b))) })
	b.Run("observed", func(b *testing.B) {
		counter := &quarrytest.StageCounter{}
		quarrytest.BenchStages(b, quarrytest.BenchStageOwners(b, benchProvider(b, quarrysql.Observer(counter))))
		ended := counter.Ended()
		if ended == 0 {
			b.Fatal("no stage was observed")
		}
	})
}

// benchProvider is the provider over a new in-memory database holding the
// owners and children quarrytest.ExpandBenchData holds.
func benchProvider(b *testing.B, opts ...quarrysql.Option) *quarry.Provider {
	b.Helper()
	db := quarrysql.MemoryDB(b)
	for _, table := range quarrytest.ExpandBenchTables(filter.SQLiteDialect{}.CodePointOrder) {
		dbtest.Exec(b, db, table)
	}
	for insert, rows := range quarrytest.ExpandBenchRows(func(n int) string {
		placeholder := "?" + strconv.Itoa(n)
		return placeholder
	}) {
		for _, row := range rows {
			_, err := db.ExecContext(b.Context(), insert, row...)
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	p, err := quarrysql.New(b.Context(), db, opts...)
	if err != nil {
		b.Fatal(err)
	}
	return p
}
