//go:build unit

package quarrymem_test

import (
	"fmt"
	"testing"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

// labelled is a row of the table BenchmarkListArrays reads: two of eight
// labels and three scores of a thousand.
type labelled struct {
	ID     int64    `json:"id"     db:"id"     quarry:"filter,sort"`
	Labels []string `json:"labels" db:"labels" quarry:"filter,facet" facet:"terms"`
	Scores []int64  `json:"scores" db:"scores" quarry:"filter"`
}

// BenchmarkListArrays lists a table of benchRows rows filtered or faceted
// by their array columns, each request with its count, so each is one
// pass that reads every row's arrays.
func BenchmarkListArrays(b *testing.B) {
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
	r, err := quarry.New[labelled](db.Provider(), "labelled")
	if err != nil {
		b.Fatal(err)
	}
	rows := make([]quarrymem.Row, benchRows)
	for i := range rows {
		labels := []string{fmt.Sprintf("l%d", i%8), fmt.Sprintf("l%d", (i/8)%8)}
		scores := []int64{int64(i % 1000), int64((i * 7) % 1000), int64((i * 13) % 1000)}
		rows[i] = quarrymem.Row{"id": int64(i), "labels": labels, "scores": scores}
	}
	err = db.Put(b.Context(), "labelled", rows...)
	if err != nil {
		b.Fatal(err)
	}
	lists := []struct {
		name  string
		input quarry.ListInput
	}{
		{"contains", quarry.ListInput{Filter: `{"labels":{"$contains":["l3"]}}`, PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"contains two", quarry.ListInput{Filter: `{"labels":{"$contains":["l3","l5"]}}`, PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"some in", quarry.ListInput{Filter: `{"scores":{"$some":{"$in":[7,70,700]}}}`, PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"none in a range", quarry.ListInput{Filter: `{"scores":{"$none":{"$gte":100,"$lt":900}}}`, PageSize: 50, IncludeTotal: filter.TotalExact}},
		{"terms facet", quarry.ListInput{PageSize: 50, Facets: []string{"labels"}}},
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
