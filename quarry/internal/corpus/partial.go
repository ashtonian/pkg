//go:build integration

package corpus

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/jsonmask"
)

// partialItem is a row of partial_items, wider than the masks the case
// lists it under: its notes and attrs are what a mask leaves unread unless
// the sort reads them.
type partialItem struct {
	ID    string          `json:"id"    db:"id"    quarry:"filter,sort"`
	Name  string          `json:"name"  db:"name"  quarry:"filter,sort"`
	Rank  int64           `json:"rank"  db:"rank"  quarry:"filter,sort"`
	Notes string          `json:"notes" db:"notes"`
	Attrs json.RawMessage `json:"attrs" db:"attrs" paths:"k:string:sort"`
	Tags  []string        `json:"tags"  db:"-"     quarry:"filter,include" relation:"partial_tags,item_id,tag_id,id"`
}

// A list read under a field mask (Resource.ListPartial) pages as the list
// does without one: the same cursors, total and includes, and items that
// encode as jsonmask.MaskPage narrows the List page's, byte for byte. It
// reads only the mask's columns and the page's own (the key, the sort's,
// a document whose member the sort reads): a column it leaves out is zero
// in the item, though every row holds a value there, and a column it reads
// for the page alone is not carried. Without a mask every field is read
// and carried.
func listPartialReadsTheMaskAndWhatThePageNeeds(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		items := quarry.MustNew[partialItem](p, "partial_items", quarry.PageSize(2, 10))
		b.load(t, db, sqlTable{name: "partial_items", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[string]("name").required(), column[int64]("rank").required(),
			column[string]("notes").required(), column[json.RawMessage]("attrs").required(),
		}}, [][]any{
			{"a", "alpha", int64(3), "notes of a", `{"k":"e"}`},
			{"b", "bravo", int64(1), "notes of b", `{"k":"d"}`},
			{"c", "charlie", int64(5), "notes of c", `{"k":"c"}`},
			{"d", "delta", int64(2), "notes of d", `{"k":"b"}`},
			{"e", "echo", int64(4), "notes of e", `{"k":"a"}`},
		})
		b.load(t, db, sqlTable{name: "partial_tags", key: []string{"item_id", "tag_id"}, columns: []sqlColumn{
			column[string]("item_id").required(), column[string]("tag_id").required(),
		}}, [][]any{{"a", "red"}, {"c", "blue"}, {"c", "red"}, {"e", "green"}})

		byRank, byK := []string{"c", "e", "a", "d", "b"}, []string{"e", "d", "c", "b", "a"}
		for _, tc := range []struct {
			name, fields, sort string
			// reads are the fields besides the key whose columns the list
			// reads: the mask's and the sort's.
			reads  []string
			walked []string
		}{
			{name: "a field the sort does not read", fields: "name", sort: "-rank", reads: []string{"name", "rank"}, walked: byRank},
			{name: "the key alone", fields: "id", sort: "-rank", reads: []string{"rank"}, walked: byRank},
			{name: "a relation field, which has no column", fields: "tags,name", sort: "-rank", reads: []string{"name", "rank"}, walked: byRank},
			{name: "a document", fields: "attrs,notes", sort: "-rank", reads: []string{"attrs", "notes", "rank"}, walked: byRank},
			{name: "a document member the sort reads", fields: "name", sort: "attrs.k", reads: []string{"attrs", "name"}, walked: byK},
			{name: "no mask", sort: "-rank", reads: []string{"attrs", "name", "notes", "rank"}, walked: byRank},
		} {
			t.Run(tc.name, func(t *testing.T) {
				q := url.Values{filter.ParamSort: {tc.sort}, filter.ParamIncludeTotal: {"exact"}, filter.ParamInclude: {"tags"}}
				carried := []string{"id", "name", "rank", "notes", "attrs", "tags"}
				if tc.fields != "" {
					q.Set(filter.ParamFields, tc.fields)
					carried = strings.Split(tc.fields, ",")
				}
				var walked []string
				for {
					req, err := items.ParseList(q)
					require.NoError(t, err)
					plain, err := items.List(t.Context(), req, quarry.Scope{})
					require.NoError(t, err)
					partial, err := items.ListPartial(t.Context(), req, quarry.Scope{})
					require.NoError(t, err)

					assert.Equal(t, plain.PageInfo, partial.PageInfo)
					assert.Equal(t, plain.Relations, partial.Relations)
					want := any(plain)
					if tc.fields != "" {
						want, err = jsonmask.MaskPage(plain, req.FieldMembers())
						require.NoError(t, err)
					}
					wantJSON, err := json.Marshal(want)
					require.NoError(t, err)
					gotJSON, err := json.Marshal(partial)
					require.NoError(t, err)
					assert.Equal(t, string(wantJSON), string(gotJSON)) //nolint:testifylint // the bytes are under test: JSONEq would pass a member order or escaping MaskPage does not write

					require.Len(t, partial.Items, len(plain.Items))
					for i, item := range partial.Items {
						whole := plain.Items[i]
						assert.Equal(t, whole.ID, item.Item.ID, "the key is read")
						read := partialItem{ID: whole.ID}
						for _, field := range tc.reads {
							switch field {
							case "name":
								read.Name = whole.Name
							case "rank":
								read.Rank = whole.Rank
							case "notes":
								read.Notes = whole.Notes
							case "attrs":
								read.Attrs = whole.Attrs
							}
						}
						assert.Equal(t, read, item.Item, "the columns read, and only those")
						for _, field := range []string{"id", "name", "rank", "notes", "attrs", "tags"} {
							assert.Equal(t, slices.Contains(carried, field), item.Has(field), field)
						}
						walked = append(walked, item.Item.ID)
					}
					if !partial.PageInfo.HasNextPage {
						break
					}
					q.Set(filter.ParamCursor, string(partial.PageInfo.EndCursor))
				}
				assert.Equal(t, tc.walked, walked)
			})
		}
	})
}
