//go:build integration

package corpus

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dropEmptyMemberDropsOnlyAnEmptyMember holds the write dialect's
// DropEmptyMember (sqlwrite.Dialect) to its contract on each database: the
// document without the member where the member is an empty object or an
// empty array, and the document as it is where the member holds anything
// else, is null, is a string that spells {}, or is absent, and NULL for a
// NULL document. It also wraps a remove of the member's last entry, and
// itself, as patch.BuildPatchSQL wraps it over the member writes, each
// document expression written once in the statement.
func dropEmptyMemberDropsOnlyAnEmptyMember(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		_, db := b.open(t)
		doc := column[map[string]any]("doc")
		b.create(t, db, sqlTable{name: "dm_rows", key: []string{"id"}, columns: []sqlColumn{column[string]("id").required(), doc}})
		d := b.dialect
		table := d.QuoteIdent("dm_rows")
		insert := "INSERT INTO " + table + " (id, doc) VALUES (" + d.Placeholder(1) + ", " + b.placeholder(2, doc) + ")"
		drop := func(member ...string) func(string, func(any) string) (string, error) {
			dropped := func(document string, bind func(any) string) (string, error) {
				expr, err := d.DropEmptyMember(document, member, bind)
				return expr, err
			}
			return dropped
		}
		tests := []struct {
			name   string
			stored any
			expr   func(document string, bind func(any) string) (string, error)
			want   string
		}{
			{"an empty object", `{"m":{},"k":1}`, drop("m"), `{"k":1}`},
			{"an empty array", `{"m":[],"k":1}`, drop("m"), `{"k":1}`},
			{"an object with a member", `{"m":{"a":1},"k":1}`, drop("m"), `{"m":{"a":1},"k":1}`},
			{"an array with an element", `{"m":[1],"k":1}`, drop("m"), `{"m":[1],"k":1}`},
			{"a null", `{"m":null,"k":1}`, drop("m"), `{"m":null,"k":1}`},
			{"a string that spells an empty object", `{"m":"{}","k":1}`, drop("m"), `{"m":"{}","k":1}`},
			{"an absent member", `{"k":1}`, drop("m"), `{"k":1}`},
			{"an empty object below an object", `{"o":{"m":{},"k":1}}`, drop("o", "m"), `{"o":{"k":1}}`},
			{"the last entry removed first", `{"m":{"a":1},"k":1}`, func(document string, bind func(any) string) (string, error) {
				removed, err := d.RemoveMember(document, []string{"m", "a"}, bind)
				if err != nil {
					return "", err
				}
				expr, err := d.DropEmptyMember(removed, []string{"m"}, bind)
				return expr, err
			}, `{"k":1}`},
			{"two members, one over the other's document", `{"m":{},"n":[],"k":1}`, func(document string, bind func(any) string) (string, error) {
				first, err := d.DropEmptyMember(document, []string{"m"}, bind)
				if err != nil {
					return "", err
				}
				expr, err := d.DropEmptyMember(first, []string{"n"}, bind)
				return expr, err
			}, `{"k":1}`},
			{"a NULL document", nil, drop("m"), "NULL"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				id := tt.name
				_, err := db.ExecContext(t.Context(), insert, id, tt.stored)
				require.NoError(t, err)
				var args []any
				bind := func(v any) string {
					args = append(args, v)
					placeholder := d.Placeholder(len(args))
					return placeholder
				}
				document, err := d.MemberDocument(d.QuoteIdent("doc"))
				require.NoError(t, err)
				expr, err := tt.expr(document, bind)
				require.NoError(t, err)
				query := "SELECT CAST(" + expr + " AS TEXT) FROM " + table + " WHERE id = " + bind(id)
				var got sql.NullString
				require.NoError(t, db.QueryRowContext(t.Context(), query, args...).Scan(&got), query)
				if tt.want == "NULL" {
					assert.False(t, got.Valid, got.String)
					return
				}
				require.True(t, got.Valid, query)
				assert.Equal(t, spelled(t, tt.want), spelled(t, got.String), query)
			})
		}
	})
}
