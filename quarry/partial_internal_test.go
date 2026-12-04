//go:build unit

package quarry

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
)

type partialRow struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Count int    `json:"count"`
}

// Every member of the page but its items is the page it was built from
// (withItems, which every typed page and partial page is built by): a
// member Page gains fails here until the fixture sets it.
func TestWithItems_KeepsEveryPageMember(t *testing.T) {
	total := int64(2)
	page := &filter.Page[partialRow]{
		Items:     []partialRow{{ID: "a"}, {ID: "b"}},
		PageInfo:  filter.PageInfo{HasNextPage: true, EndCursor: "c", TotalCount: &total},
		Relations: map[string]map[string][]string{"tags": {"a": {"red"}}},
		Truncated: map[string][]string{"tags": {"a"}},
		Expanded:  map[string]map[string]any{"tags": {"red": &Partial[partialRow]{Item: partialRow{ID: "red"}}}},
		Facets:    map[string][]filter.FacetBucket{"name": {{Key: "x", Count: 1}}},
	}
	partial := withItems(page, partialItems(page.Items, nil))
	src, dst := reflect.ValueOf(page).Elem(), reflect.ValueOf(partial).Elem()
	for i := range src.NumField() {
		name := src.Type().Field(i).Name
		if name == "Items" {
			continue
		}
		require.False(t, src.Field(i).IsZero(), "the fixture sets %s", name)
		assert.Equal(t, src.Field(i).Interface(), dst.FieldByName(name).Interface(), name)
	}
	require.Len(t, partial.Items, 2)
	assert.Equal(t, page.Items[1], partial.Items[1].Item)
}

// An item carries the fields its mask names and encodes as their members
// alone, as the encoder wrote them; one without a mask carries and encodes
// every field.
func TestPartial_CarriesTheMasksFields(t *testing.T) {
	mask := newFieldMask([]string{"name", "id"}, []string{"name", "id"})
	masked := Partial[partialRow]{Item: partialRow{ID: "a", Count: 3}, mask: mask}
	assert.True(t, masked.Has("id"))
	assert.False(t, masked.Has("count"))
	assert.Equal(t, []string{"name", "id"}, masked.Fields())
	encoded, err := json.Marshal(masked)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a"}`, string(encoded), "name is empty, and omitempty leaves it out")

	whole := Partial[partialRow]{Item: partialRow{ID: "a", Count: 3}}
	assert.True(t, whole.Has("count"))
	assert.Nil(t, whole.Fields())
	encoded, err = json.Marshal(whole)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"a","count":3}`, string(encoded))
}

// An item encodes as encoding/json encodes its row, HTML escaping
// included, whichever way it is encoded: in a page, alone, by an Encoder,
// or by its MarshalJSON.
func TestPartial_EncodesAsTheRowDoes(t *testing.T) {
	row := partialRow{ID: "<a&b>", Name: "x\u2028", Count: 1}
	mask := newFieldMask([]string{"id"}, []string{"id"})
	for _, tc := range []struct {
		name string
		item Partial[partialRow]
		want any
	}{
		{"whole", Partial[partialRow]{Item: row}, row},
		{"masked", Partial[partialRow]{Item: row, mask: mask}, map[string]string{"id": row.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := json.Marshal(tc.want)
			require.NoError(t, err)
			page, err := json.Marshal([]Partial[partialRow]{tc.item})
			require.NoError(t, err)
			assert.Equal(t, "["+string(want)+"]", string(page))
			alone, err := json.Marshal(tc.item)
			require.NoError(t, err)
			assert.Equal(t, string(want), string(alone))
			var buf bytes.Buffer
			require.NoError(t, json.NewEncoder(&buf).Encode(&tc.item))
			assert.Equal(t, string(want)+"\n", buf.String())
			method, err := tc.item.MarshalJSON()
			require.NoError(t, err)
			assert.Equal(t, string(want), string(method))
		})
	}

	var nilRow *partialRow
	_, err := json.Marshal(Partial[*partialRow]{Item: nilRow, mask: mask})
	require.ErrorContains(t, err, "masking: it encodes as null, not an object")
}
