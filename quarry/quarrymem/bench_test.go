//go:build unit

package quarrymem_test

import (
	"encoding/json"
	"fmt"
	"runtime"
	"runtime/metrics"
	"testing"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// event is a row of the table the benchmarks read: as many rows as the
// default MaxRows allows, each at its own instant, of one of eight kinds,
// and paired with one of sixteen tags.
type event struct {
	ID    int64     `json:"id"    db:"id"    quarry:"filter,sort"`
	At    time.Time `json:"at"    db:"at"    quarry:"filter,sort"`
	Kind  string    `json:"kind"  db:"kind"  quarry:"filter,facet,patch" facet:"terms"`
	Score float64   `json:"score" db:"score" quarry:"filter,sort"`
	Tags  []string  `json:"tags"  db:"-"     quarry:"filter,include" relation:"event_tags,event_id,tag_id,id"`
}

const benchRows = 100_000

// openEvents is a database at the default MaxRows holding benchRows
// events, and the resource on it.
func openEvents(b *testing.B) (*quarrymem.Database, *quarry.Resource[event]) {
	b.Helper()
	db, err := quarrymem.Open(b.Context(), quarrymem.Config{MaxRows: benchRows})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		err := db.Close()
		if err != nil {
			b.Error(err)
		}
	})
	r, err := quarry.New[event](db.Provider(), "events")
	if err != nil {
		b.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := make([]quarrymem.Row, benchRows)
	for i := range rows {
		// 7919 is prime to benchRows, so the instants and scores are a
		// permutation of the ids'.
		at := start.Add(time.Duration((i*7919)%benchRows) * time.Second)
		rows[i] = quarrymem.Row{"id": int64(i), "at": at, "kind": fmt.Sprintf("k%d", i%8), "score": float64((i*7919)%benchRows) / 7}
	}
	err = db.Put(b.Context(), "events", rows...)
	if err != nil {
		b.Fatal(err)
	}
	pairs := make([]quarrymem.Row, benchRows)
	for i := range pairs {
		pairs[i] = quarrymem.Row{"event_id": int64(i), "tag_id": fmt.Sprintf("t%d", i%16)}
	}
	err = db.Put(b.Context(), "event_tags", pairs...)
	if err != nil {
		b.Fatal(err)
	}
	return db, r
}

// BenchmarkList lists a table of benchRows rows: each list is one pass
// over the rows the filter selects, its page a top-k selection of the
// page size plus one, so the cost is linear in the rows selected and the
// page's memory bounded by its size, whatever the sort. An include reads
// each page row's pairs by a range of the pair table's key, in O(log n).
func BenchmarkList(b *testing.B) {
	_, r := openEvents(b)
	first, err := r.ParseListInput(quarry.ListInput{Sort: "-at", PageSize: 50})
	if err != nil {
		b.Fatal(err)
	}
	page, err := r.List(b.Context(), first, quarry.Scope{})
	if err != nil {
		b.Fatal(err)
	}
	// A cursor nine tenths of the way through the table in key order.
	deep, err := r.ParseListInput(quarry.ListInput{Filter: `{"id":{"$gte":90000}}`, PageSize: 50})
	if err != nil {
		b.Fatal(err)
	}
	deepPage, err := r.List(b.Context(), deep, quarry.Scope{})
	if err != nil {
		b.Fatal(err)
	}
	lists := []struct {
		name  string
		input quarry.ListInput
	}{
		{"key order", quarry.ListInput{PageSize: 50}},
		{"key order past a cursor", quarry.ListInput{PageSize: 50, Cursor: string(deepPage.PageInfo.EndCursor)}},
		{"key order with its count", quarry.ListInput{PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"timestamp", quarry.ListInput{Sort: "-at", PageSize: 50}},
		{"timestamp past a cursor", quarry.ListInput{Sort: "-at", PageSize: 50, Cursor: string(page.PageInfo.EndCursor)}},
		{"float", quarry.ListInput{Sort: "score", PageSize: 50}},
		{"filtered with its count", quarry.ListInput{Filter: `{"kind":"k3"}`, Sort: "-at", PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"terms facet", quarry.ListInput{Sort: "-at", PageSize: 50, Facets: []string{"kind"}}},
		{"key order with an include", quarry.ListInput{PageSize: 50, Include: []string{"tags"}}},
	}
	for _, l := range lists {
		req, err := r.ParseListInput(l.input)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(l.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, err := r.List(b.Context(), req, quarry.Scope{})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// item is a row of the table BenchmarkRowMemory writes: a key, and a
// document and an array either of which a row may hold.
type item struct {
	ID     int64           `json:"id"     db:"id"     quarry:"filter,sort"`
	Attrs  json.RawMessage `json:"attrs"  db:"attrs"  quarry:"filter" paths:"color:string:filter;labels:[]string:filter"`
	Labels []string        `json:"labels" db:"labels" quarry:"filter"`
}

// memoryRows is how many rows BenchmarkRowMemory writes a run.
const memoryRows = 10_000

// BenchmarkRowMemory writes memoryRows rows to an empty table and reports
// the heap each holds once written (B/row): its values, its share of the
// table's tree and, for a row holding a document or an array, its JSON
// text and its reading beside it; and the part of it the collector scans
// for pointers on every cycle (scan-B/row, runtime/metrics'
// /gc/scan/heap:bytes), the rest being memory of no pointers it only
// marks. The document has a catalog's attributes' shape: four members, one
// a list of two labels, ~70 bytes of text.
func BenchmarkRowMemory(b *testing.B) {
	rows := []struct {
		name string
		row  func(i int) quarrymem.Row
	}{
		{"key only", func(i int) quarrymem.Row {
			row := quarrymem.Row{"id": int64(i)}
			return row
		}},
		{"a document", func(i int) quarrymem.Row {
			attrs := fmt.Sprintf(`{"color":"c%d","labels":["l%d","l%d"],"size":%d,"sku":"sku-%05d"}`, i%8, i%5, i%7, i%4, i)
			row := quarrymem.Row{"id": int64(i), "attrs": json.RawMessage(attrs)}
			return row
		}},
		{"an array", func(i int) quarrymem.Row {
			row := quarrymem.Row{"id": int64(i), "labels": []string{fmt.Sprintf("l%d", i%5), fmt.Sprintf("l%d", i%7)}}
			return row
		}},
	}
	for _, tc := range rows {
		batch := make([]quarrymem.Row, memoryRows)
		for i := range batch {
			batch[i] = tc.row(i)
		}
		b.Run(tc.name, func(b *testing.B) {
			var held, scanned float64
			runs := 0
			for b.Loop() {
				heap, scan := rowMemory(b, batch)
				held += heap
				scanned += scan
				runs++
			}
			b.ReportMetric(held/float64(runs), "B/row")
			b.ReportMetric(scanned/float64(runs), "scan-B/row")
		})
	}
}

// heapScanBytes is the live heap the collector scans for pointers, as of
// the last cycle.
const heapScanBytes = "/gc/scan/heap:bytes"

// rowMemory is the heap each of rows holds once written to an empty
// table, and the part of it the collector scans: the live heap, and its
// scanned bytes, after the write less before it, per row.
func rowMemory(b *testing.B, rows []quarrymem.Row) (heap, scan float64) {
	b.Helper()
	db, err := quarrymem.Open(b.Context(), quarrymem.Config{MaxRows: len(rows)})
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		err := db.Close()
		if err != nil {
			b.Error(err)
		}
	}()
	_, err = quarry.New[item](db.Provider(), "items")
	if err != nil {
		b.Fatal(err)
	}
	var before, after runtime.MemStats
	scanBefore := []metrics.Sample{{Name: heapScanBytes}}
	scanAfter := []metrics.Sample{{Name: heapScanBytes}}
	runtime.GC()
	runtime.ReadMemStats(&before)
	metrics.Read(scanBefore)
	err = db.Put(b.Context(), "items", rows...)
	if err != nil {
		b.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	metrics.Read(scanAfter)
	runtime.KeepAlive(db)
	n := float64(len(rows))
	heap = (float64(after.HeapAlloc) - float64(before.HeapAlloc)) / n
	scan = (float64(scanAfter[0].Value.Uint64()) - float64(scanBefore[0].Value.Uint64())) / n
	return heap, scan
}

// BenchmarkWrite writes one row of a table of benchRows rows: a write
// copies the table's tree in O(1) and changes it in O(log n), whatever the
// table's size.
func BenchmarkWrite(b *testing.B) {
	db, r := openEvents(b)
	at := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	b.Run("put", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			err := db.Put(b.Context(), "events", quarrymem.Row{"id": int64(i % benchRows), "at": at, "kind": "k0", "score": 0.5})
			if err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
	p, err := r.ParseMergePatch([]byte(`{"kind":"k9"}`))
	if err != nil {
		b.Fatal(err)
	}
	b.Run("update by key", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			_, err := r.Update(b.Context(), p, quarry.ByID(int64(i%benchRows)), quarry.Scope{})
			if err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
}

// BenchmarkRead gets rows of a table of benchRows rows by their keys: a
// get finds each key's row in O(log n), whatever the table's size.
func BenchmarkRead(b *testing.B) {
	_, r := openEvents(b)
	b.Run("get by key", func(b *testing.B) {
		b.ReportAllocs()
		i := 0
		for b.Loop() {
			key := quarry.Key{int64(i % benchRows)}
			_, err := r.Get(b.Context(), nil, key, quarry.Scope{})
			if err != nil {
				b.Fatal(err)
			}
			i++
		}
	})
	// 1009 is prime to benchRows, so the keys are spread over the table.
	keys := make([]quarry.Key, 20)
	for i := range keys {
		keys[i] = quarry.Key{int64(i * 1009 % benchRows)}
	}
	b.Run("get twenty keys", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := r.GetMany(b.Context(), nil, keys, quarry.Scope{})
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkStages lists and updates owners on a provider without an
// observer and on one observed by a counter (quarrytest.BenchStages): what
// reporting the stages costs.
func BenchmarkStages(b *testing.B) {
	b.Run("unobserved", func(b *testing.B) { quarrytest.BenchStages(b, openStageOwners(b)) })
	b.Run("observed", func(b *testing.B) {
		counter := &quarrytest.StageCounter{}
		quarrytest.BenchStages(b, openStageOwners(b, quarrymem.Observer(counter)))
		ended := counter.Ended()
		if ended == 0 {
			b.Fatal("no stage was observed")
		}
	})
}

// openStageOwners is the owners of a database configured by opts holding
// quarrytest.ExpandBenchData (quarrytest.BenchStageOwners).
func openStageOwners(b *testing.B, opts ...quarrymem.Option) *quarry.Resource[quarrytest.BenchOwner] {
	b.Helper()
	db, err := quarrymem.Open(b.Context(), quarrymem.Config{MaxRows: benchRows}, opts...)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		err := db.Close()
		if err != nil {
			b.Error(err)
		}
	})
	owners := quarrytest.BenchStageOwners(b, db.Provider())
	for _, table := range quarrytest.ExpandBenchData() {
		rows := make([]quarrymem.Row, len(table.Rows))
		for i, values := range table.Rows {
			rows[i] = make(quarrymem.Row, len(values))
			for c, value := range values {
				rows[i][table.Columns[c]] = value
			}
		}
		err = db.Put(b.Context(), table.Name, rows...)
		if err != nil {
			b.Fatal(err)
		}
	}
	return owners
}
