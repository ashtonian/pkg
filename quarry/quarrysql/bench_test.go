//go:build unit

package quarrysql_test

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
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

// benchDocument is a row of bench_documents: a document of ten members,
// about 250 bytes.
type benchDocument struct {
	ID    int64          `json:"id"    db:"id"    quarry:"filter"`
	Attrs map[string]any `json:"attrs" db:"attrs" quarry:"patch"`
}

// BenchmarkWriteDocuments writes a document in each of 4,096 rows of an
// in-memory database: the merge's UPDATE alone, the update that reads the
// rows back, the same skipping unchanged rows where each changes and where
// none does, and the rows' create.
func BenchmarkWriteDocuments(b *testing.B) {
	const rows = 4096
	db := quarrysql.MemoryDB(b)
	dbtest.Exec(b, db, `CREATE TABLE bench_documents (id INTEGER PRIMARY KEY, attrs TEXT)`)
	p, err := quarrysql.New(b.Context(), db)
	require.NoError(b, err)
	r := quarry.MustNew[benchDocument](p, "bench_documents", quarry.ClientKeys(), quarry.WriteLimits(quarry.Limits{MaxRows: rows}))
	creates := make([]*quarry.CreateRequest, rows)
	for i := range creates {
		body := fmt.Sprintf(`{"id":%d,"attrs":{"color":"blue","count":%d,"dims":{"w":10,"h":2.5,"d":4},"label":"item %d","maker":"acme works","notes":"a line of text about the item","price":19.95,"stock":true,"tags":["a","b","c"],"tier":3}}`, i+1, i, i)
		creates[i], err = r.ParseCreate([]byte(body))
		require.NoError(b, err)
	}
	create := func(b *testing.B) {
		b.Helper()
		_, err := r.Create(b.Context(), creates, quarry.Scope{})
		require.NoError(b, err)
	}
	merges := make([]*patch.ParsedPatch, 2)
	for i := range merges {
		merges[i], err = r.ParseMergePatch(fmt.Appendf(nil, `{"attrs":{"count":%d,"tier":%d}}`, -1-i, 4+i))
		require.NoError(b, err)
	}
	all, err := r.ParseFilter(`{"id":{"$gte":0}}`)
	require.NoError(b, err)
	create(b)

	b.Run("merge statement", func(b *testing.B) {
		for i := 0; b.Loop(); i++ {
			set, err := patch.BuildPatchSQL(merges[i%2], filter.SQLiteDialect{})
			require.NoError(b, err)
			_, err = db.ExecContext(b.Context(), "UPDATE bench_documents SET "+set.SetClause, set.Args...)
			require.NoError(b, err)
		}
	})
	for _, bench := range []struct {
		name   string
		merges []*patch.ParsedPatch
		opts   []quarry.UpdateOption
	}{
		{"merge", merges, nil},
		{"merge skipping unchanged, changed", merges, []quarry.UpdateOption{quarry.SkipUnchanged()}},
		{"merge skipping unchanged, unchanged", merges[1:], []quarry.UpdateOption{quarry.SkipUnchanged()}},
	} {
		b.Run(bench.name, func(b *testing.B) {
			_, err := r.Update(b.Context(), merges[1], quarry.ByFilter(all), quarry.Scope{})
			require.NoError(b, err)
			for i := 0; b.Loop(); i++ {
				_, err := r.Update(b.Context(), bench.merges[i%len(bench.merges)], quarry.ByFilter(all), quarry.Scope{}, bench.opts...)
				require.NoError(b, err)
			}
		})
	}
	b.Run("create", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			dbtest.Exec(b, db, `DELETE FROM bench_documents`)
			b.StartTimer()
			create(b)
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
