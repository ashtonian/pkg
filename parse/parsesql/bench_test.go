//go:build unit

package parsesql_test

import (
	"strconv"
	"testing"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/dbtest"
	"github.com/ashtonian/pkg/parse/internal/parsetest"
	"github.com/ashtonian/pkg/parse/parsesql"
)

// BenchmarkListPartial lists a page of wide rows from an in-memory
// database, whole and under a field mask, through List and ListPartial
// (parsetest.BenchWideLists): the cost of the columns a list reads, scans
// and decodes, without a network between.
func BenchmarkListPartial(b *testing.B) {
	db := parsesql.MemoryDB(b)
	dbtest.Exec(b, db, parsetest.WideTable("TEXT"))
	insert := parsetest.WideInsert(func(n int) string {
		placeholder := "?" + strconv.Itoa(n)
		return placeholder
	})
	for i := range 1000 {
		_, err := db.ExecContext(b.Context(), insert, parsetest.WideValues(b, i)...)
		if err != nil {
			b.Fatal(err)
		}
	}
	p, err := parsesql.New(b.Context(), db)
	if err != nil {
		b.Fatal(err)
	}
	parsetest.BenchWideLists(b, parse.MustResource[parsetest.WideRow](p, "wide_rows", parse.PageSize(100, 100)))
}

// BenchmarkListExpand lists a page of owners with their children from an
// in-memory database, as keys, as keys and then the children's own list,
// and as an expansion, whole and under a mask (parsetest.BenchExpandLists).
func BenchmarkListExpand(b *testing.B) {
	parsetest.BenchExpandLists(b, benchProvider(b))
}

// BenchmarkStages lists and updates owners from an in-memory database on a
// provider without an observer and on one observed by a counter
// (parsetest.BenchStages): what reporting the stages costs.
func BenchmarkStages(b *testing.B) {
	b.Run("unobserved", func(b *testing.B) { parsetest.BenchStages(b, parsetest.BenchStageOwners(benchProvider(b))) })
	b.Run("observed", func(b *testing.B) {
		counter := &parsetest.StageCounter{}
		parsetest.BenchStages(b, parsetest.BenchStageOwners(benchProvider(b, parsesql.Observer(counter))))
		ended := counter.Ended()
		if ended == 0 {
			b.Fatal("no stage was observed")
		}
	})
}

// benchProvider is the provider over a new in-memory database holding the
// owners and children parsetest.ExpandBenchData holds.
func benchProvider(b *testing.B, opts ...parsesql.Option) *parse.Provider {
	b.Helper()
	db := parsesql.MemoryDB(b)
	for _, table := range parsetest.ExpandBenchTables(filter.SQLiteDialect{}.CodePointOrder) {
		dbtest.Exec(b, db, table)
	}
	for insert, rows := range parsetest.ExpandBenchRows(func(n int) string {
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
	p, err := parsesql.New(b.Context(), db, opts...)
	if err != nil {
		b.Fatal(err)
	}
	return p
}
