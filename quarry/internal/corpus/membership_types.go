//go:build integration

package corpus

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

type membershipRow struct {
	ID      string  `json:"id" db:"id" quarry:"filter,sort"`
	Value   *string `json:"value" db:"value" quarry:"filter"`
	GroupID int64   `json:"group_id" db:"group_id" quarry:"filter"`
}

// A membership has the same column comparison as a relation join, even
// when the lookup is nested in a policy and no resource names its table.
func membershipColumnTypes(t *testing.T, engine Engine) {
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		for _, shape := range []struct {
			name, left, right string
			want              []string
		}{
			{"citext to text", "citext", "text", []string{"b"}},
			{"text to citext", "text", "citext", []string{"b"}},
			{"citext to citext", "citext", "citext", []string{"a", "b"}},
		} {
			t.Run(shape.name, func(t *testing.T) {
				p, db := b.open(t)
				if b.engine == Postgres {
					dbtest.Exec(t, db, "CREATE EXTENSION IF NOT EXISTS citext SCHEMA public")
				}
				left := sqlTable{name: "member_rows", key: []string{"id"}, columns: []sqlColumn{
					column[string]("id"), column[string]("value").holding(b.engine, shape.left), column[int64]("group_id"),
				}}
				right := sqlTable{name: "member_lookup", columns: []sqlColumn{
					column[string]("value").holding(b.engine, shape.right), column[int64]("group_id"),
				}}
				b.load(t, db, left, [][]any{{"a", "ABC", 1}, {"b", "abc", 1}, {"c", "def", 1}, {"d", nil, 1}})
				b.load(t, db, right, [][]any{{"abc", 1}})
				rows := quarry.MustNew[membershipRow](p, left.name)
				req, err := rows.ParseList(url.Values{filter.ParamSort: {"id"}})
				require.NoError(t, err)
				lookup := &filter.Lookup{Table: right.name, Project: "value"}
				typed := filter.WhereMember("value", lookup)
				typed.Types = []core.TypeInfo{{Type: core.FieldTypeString}}
				tuple := filter.WhereKeyMember([]string{"value", "group_id"}, &filter.Lookup{
					Table: right.name, ProjectKey: []string{"value", "group_id"},
				})
				tuple.Types = []core.TypeInfo{{Type: core.FieldTypeString}, {Type: core.FieldTypeInt}}
				for _, tc := range []struct {
					name       string
					constraint *filter.PolicyConstraint
				}{
					{"field", &filter.PolicyConstraint{Field: "value", Member: lookup}},
					{"policy member", &filter.PolicyConstraint{Field: "id", Member: &filter.Lookup{Table: left.name, Project: "id", Where: filter.WhereMember("value", lookup)}}},
					{"typed policy member", &filter.PolicyConstraint{Field: "id", Member: &filter.Lookup{Table: left.name, Project: "id", Where: typed}}},
					{"typed policy tuple", &filter.PolicyConstraint{Field: "id", Member: &filter.Lookup{Table: left.name, Project: "id", Where: tuple}}},
				} {
					t.Run(tc.name, func(t *testing.T) {
						scope := quarry.Scope{Policy: &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{tc.constraint}}}
						page := listPage(t, rows, req, scope)
						ids := quarrytest.ItemIDs(page.Items, func(row membershipRow) string { return row.ID })
						assert.Equal(t, shape.want, ids)
					})
				}
			})
		}
	})
}
