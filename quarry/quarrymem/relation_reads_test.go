//go:build unit

package quarrymem_test

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarrymem"
)

type shelf struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

type label struct {
	ID string `json:"id" db:"id" quarry:"filter,sort"`
}

// An include and a relation facet of a relation with a target table read
// the target rows the owners' pairs name, by their keys: what a request
// allocates does not grow with the rows of the target table its pairs do
// not name.
func TestRelationReads_CostWhatThePairsName(t *testing.T) {
	read := func(t *testing.T, labels int, query url.Values) float64 {
		t.Helper()
		db := open(t, labels)
		shelvesDef, err := quarry.Define[shelf]("shelves")
		require.NoError(t, err)
		labelled, err := quarry.Define[label]("labels")
		require.NoError(t, err)
		model, err := quarry.NewModel(quarry.Related(shelvesDef, "labels", quarry.ManyToMany(labelled, quarry.Through("shelf_labels", "shelf_id", "label_id"),
			quarry.Includable(), quarry.Facetable())))
		require.NoError(t, err)
		bound := quarrytest.BindModel(t, model, db.Provider())
		shelves := quarry.Of(bound, shelvesDef)
		rows := make([]quarrymem.Row, labels)
		for i := range rows {
			rows[i] = quarrymem.Row{"id": fmt.Sprintf("l%05d", i)}
		}
		require.NoError(t, db.Put(t.Context(), "labels", rows...))
		require.NoError(t, db.Put(t.Context(), "shelves", quarrymem.Row{"id": "s1"}, quarrymem.Row{"id": "s2"}))
		require.NoError(t, db.Put(t.Context(), "shelf_labels",
			quarrymem.Row{"shelf_id": "s1", "label_id": "l00000"}, quarrymem.Row{"shelf_id": "s1", "label_id": "l00001"},
			quarrymem.Row{"shelf_id": "s2", "label_id": "l00001"}))
		req, err := shelves.ParseList(query)
		require.NoError(t, err)
		page, err := shelves.List(t.Context(), req, quarry.Scope{})
		require.NoError(t, err)
		require.Len(t, page.Items, 2)
		allocs := testing.AllocsPerRun(20, func() {
			_, err := shelves.List(t.Context(), req, quarry.Scope{})
			if err != nil {
				panic(err)
			}
		})
		return allocs
	}
	for _, tt := range []struct {
		name  string
		query url.Values
	}{
		{"include", url.Values{filter.ParamInclude: {"labels"}}},
		{"facet", url.Values{filter.ParamFacets: {"labels"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			few := read(t, 10, tt.query)
			many := read(t, 10_000, tt.query)
			// Reading every label allocates about one value a label. The
			// delta leaves room for the pooled buffers the race detector
			// drops at random, which a request then allocates again.
			assert.InDelta(t, few, many, 25, "allocations with 10 labels and with 10,000")
		})
	}
}
