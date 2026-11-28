//go:build unit

package parsesql_test

import (
	"strconv"
	"testing"

	"github.com/ashtonian/pkg/parse"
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
	insert := parsetest.WideInsert(func(n int) string { return "?" + strconv.Itoa(n) })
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
