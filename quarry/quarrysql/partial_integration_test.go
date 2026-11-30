//go:build integration

package quarrysql_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

// shelfItem is a row of shelf_items: a document and a long text beside
// the fields a mask names.
type shelfItem struct {
	ID    string            `json:"id"    db:"id"    quarry:"filter,sort"`
	Name  string            `json:"name"  db:"name"  quarry:"filter,sort"`
	Rank  int64             `json:"rank"  db:"rank"  quarry:"filter,sort"`
	Notes string            `json:"notes" db:"notes"`
	Attrs map[string]string `json:"attrs" db:"attrs"`
	Tags  []string          `json:"tags"  db:"-"     quarry:"filter,include" relation:"shelf_item_tags,item_id,tag_id,id"`
}

// A list under a field mask (ListPartial) selects the columns of the
// fields the mask names and the ones the page needs, its key and its
// sort's, and nothing else; the includes read for the page's keys as they
// do without a mask. Without a mask it selects every column the resource
// reads, as List does.
func TestListPartial_SelectsTheMasksColumns(t *testing.T) {
	db := quarrysql.HookedMemoryDB(t)
	dbtest.Exec(t, db,
		`CREATE TABLE shelf_items (id TEXT PRIMARY KEY, name TEXT NOT NULL, rank INTEGER NOT NULL, notes TEXT NOT NULL, attrs TEXT NOT NULL)`,
		`CREATE TABLE shelf_item_tags (item_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (item_id, tag_id))`,
		`INSERT INTO shelf_items VALUES ('a', 'alpha', 2, 'notes of a', '{"k":"a"}'), ('b', 'bravo', 1, 'notes of b', '{"k":"b"}'), ('c', 'charlie', 3, 'notes of c', '{"k":"c"}')`,
		`INSERT INTO shelf_item_tags VALUES ('a', 'red'), ('c', 'blue')`,
	)
	p, err := quarrysql.New(t.Context(), db)
	require.NoError(t, err)
	items := quarry.MustNew[shelfItem](p, "shelf_items", quarry.PageSize(2, 10))

	for _, tc := range []struct {
		name, fields, columns string
	}{
		{"a field the sort does not read", "name", `"shelf_items"."id", "shelf_items"."name", "shelf_items"."rank"`},
		{"a relation field, which has no column", "tags,notes", `"shelf_items"."id", "shelf_items"."rank", "shelf_items"."notes"`},
		{"no mask", "", `"shelf_items"."id", "shelf_items"."name", "shelf_items"."rank", "shelf_items"."notes", "shelf_items"."attrs"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := url.Values{filter.ParamSort: {"-rank"}, filter.ParamInclude: {"tags"}}
			if tc.fields != "" {
				q.Set(filter.ParamFields, tc.fields)
			}
			req, err := items.ParseList(q)
			require.NoError(t, err)
			plain, err := items.List(t.Context(), req, quarry.Scope{})
			require.NoError(t, err)
			var sent []string
			ctx := dbtest.OnStatement(t.Context(), func(_ context.Context, query string) {
				sent = append(sent, query)
			})
			page, err := items.ListPartial(ctx, req, quarry.Scope{})
			require.NoError(t, err)

			require.Len(t, sent, 2, "the page, then the includes")
			assert.True(t, strings.HasPrefix(sent[0], "SELECT "+tc.columns+` FROM "shelf_items" `), sent[0])
			assert.Equal(t, plain.PageInfo, page.PageInfo)
			assert.Equal(t, map[string]map[string][]string{"tags": {"a": {"red"}, "c": {"blue"}}}, page.Relations)
			require.Len(t, page.Items, 2)
			for i, item := range page.Items {
				assert.Equal(t, plain.Items[i].ID, item.Item.ID)
				assert.Equal(t, tc.fields == "", item.Has("attrs"))
				if tc.fields != "" {
					assert.Nil(t, item.Item.Attrs, "attrs is not read")
				}
			}
		})
	}
}
