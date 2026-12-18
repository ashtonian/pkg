//go:build integration

package corpus

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// undeclaredRow is a row of cr_undeclared, whose documents no ColumnType
// declares JSON: only the catalog says their columns hold it (jsonb, or
// SQLite's text).
type undeclaredRow struct {
	ID  string          `json:"id"  db:"id"  quarry:"filter"`
	Any any             `json:"any" db:"any" quarry:"patch"`
	Raw json.RawMessage `json:"raw" db:"raw" quarry:"patch"`
}

// createStoresUndeclaredDocuments: every write that inserts a row stores
// the JSON value an undeclared document holds as it is, whatever its JSON
// type, as a replace or a merge does: a create, ServerCreate, and both
// halves of an upsert from a body and from ServerCreate. A string, one
// holding JSON text among them, stays a string, and null is SQL NULL.
func createStoresUndeclaredDocuments(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		p, db := b.open(t)
		b.create(t, db, sqlTable{name: "cr_undeclared", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[any]("any"), column[json.RawMessage]("raw"),
		}})
		r, newErr := quarry.New[undeclaredRow](p, "cr_undeclared")
		require.NoError(t, newErr)
		require.NoError(t, p.Check(t.Context()))
		var all quarry.Scope
		merge := quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting())
		fromBody := func(t *testing.T, value string) *quarry.CreateRequest {
			t.Helper()
			req, parseErr := r.ParseCreate([]byte(`{"id":"r","any":` + value + `,"raw":` + value + `}`))
			require.NoError(t, parseErr)
			return req
		}
		fromServer := func(t *testing.T, value string) *quarry.CreateRequest {
			t.Helper()
			row := undeclaredRow{ID: "r", Raw: json.RawMessage(value)}
			require.NoError(t, json.Unmarshal([]byte(value), &row.Any))
			req, serverErr := r.ServerCreate(row)
			require.NoError(t, serverErr)
			return req
		}
		for _, path := range []struct {
			name    string
			request func(t *testing.T, value string) *quarry.CreateRequest
			// stored is a row the write meets, NULL in both documents.
			stored bool
			opts   []quarry.CreateOption
		}{
			{name: "create", request: fromBody},
			{name: "ServerCreate", request: fromServer},
			{name: "upsert inserting", request: fromBody, opts: []quarry.CreateOption{merge}},
			{name: "upsert updating", request: fromBody, stored: true, opts: []quarry.CreateOption{merge}},
			{name: "ServerCreate upsert inserting", request: fromServer, opts: []quarry.CreateOption{merge}},
			{name: "ServerCreate upsert updating", request: fromServer, stored: true, opts: []quarry.CreateOption{merge}},
		} {
			for _, value := range []string{`"s"`, `"{\"a\":1}"`, `1.5`, `{"a":1}`, `[1,"x"]`, `null`} {
				t.Run(path.name+", "+value, func(t *testing.T) {
					ctx := t.Context()
					_, err := db.ExecContext(ctx, "DELETE FROM cr_undeclared")
					require.NoError(t, err)
					if path.stored {
						_, err = r.Create(ctx, batch(t, r, `[{"id":"r"}]`), all)
						require.NoError(t, err)
					}
					_, err = r.Create(ctx, []*quarry.CreateRequest{path.request(t, value)}, all, path.opts...)
					require.NoError(t, err)
					got, err := r.Get(ctx, nil, quarry.Key{"r"}, all)
					require.NoError(t, err)
					read, err := json.Marshal(got.Item.Any)
					require.NoError(t, err)
					assert.JSONEq(t, value, string(read), "any")
					if value == "null" {
						assert.Nil(t, got.Item.Raw, "raw")
						rows := b.tableRows(t, db, "cr_undeclared", "any", "raw")
						assert.Equal(t, [][]any{{nil, nil}}, rows, "null is SQL NULL, as a replace stores it")
						return
					}
					assert.JSONEq(t, value, string(got.Item.Raw), "raw")
				})
			}
		}
	})
}
