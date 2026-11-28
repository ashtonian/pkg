//go:build unit

package parsememory_test

import (
	"fmt"
	"testing"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/parsememory"
)

// labelled is a row of the table BenchmarkListArrays reads: two of eight
// labels and three scores of a thousand.
type labelled struct {
	ID     int64    `json:"id"     db:"id"     parse:"filter,sort"`
	Labels []string `json:"labels" db:"labels" parse:"filter,facet" facet:"terms"`
	Scores []int64  `json:"scores" db:"scores" parse:"filter"`
}

// BenchmarkListArrays lists a table of benchRows rows filtered or faceted
// by their array columns, each request with its count, so each is one
// pass that reads every row's arrays.
func BenchmarkListArrays(b *testing.B) {
	db, err := parsememory.Open(b.Context(), parsememory.Config{MaxRows: benchRows})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		err := db.Close()
		if err != nil {
			b.Error(err)
		}
	})
	r, err := parse.NewResource[labelled](db.Provider(), "labelled")
	if err != nil {
		b.Fatal(err)
	}
	rows := make([]parsememory.Row, benchRows)
	for i := range rows {
		labels := []string{fmt.Sprintf("l%d", i%8), fmt.Sprintf("l%d", (i/8)%8)}
		scores := []int64{int64(i % 1000), int64((i * 7) % 1000), int64((i * 13) % 1000)}
		rows[i] = parsememory.Row{"id": int64(i), "labels": labels, "scores": scores}
	}
	err = db.Put(b.Context(), "labelled", rows...)
	if err != nil {
		b.Fatal(err)
	}
	lists := []struct {
		name  string
		input parse.ListInput
	}{
		{"contains", parse.ListInput{Filter: `{"labels":{"$contains":["l3"]}}`, PageSize: 50, IncludeTotal: true}},
		{"contains two", parse.ListInput{Filter: `{"labels":{"$contains":["l3","l5"]}}`, PageSize: 50, IncludeTotal: true}},
		{"some in", parse.ListInput{Filter: `{"scores":{"$some":{"$in":[7,70,700]}}}`, PageSize: 50, IncludeTotal: true}},
		{"none in a range", parse.ListInput{Filter: `{"scores":{"$none":{"$gte":100,"$lt":900}}}`, PageSize: 50, IncludeTotal: true}},
		{"terms facet", parse.ListInput{PageSize: 50, Facets: []string{"labels"}}},
	}
	for _, l := range lists {
		req, err := r.ParseListInput(l.input)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(l.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, err := r.List(b.Context(), req, parse.Scope{})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
