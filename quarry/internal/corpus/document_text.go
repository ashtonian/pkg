//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// heldRow is a row of fm_held: a raw document in a column of each type that
// holds one on PostgreSQL, and of a domain over it.
type heldRow struct {
	ID          string          `json:"id"           db:"id"           quarry:"filter"`
	Doc         json.RawMessage `json:"doc"          db:"doc"          quarry:"patch"`
	DocDomain   json.RawMessage `json:"doc_domain"   db:"doc_domain"   quarry:"patch"`
	Plain       json.RawMessage `json:"plain"        db:"plain"        quarry:"patch"`
	PlainDomain json.RawMessage `json:"plain_domain" db:"plain_domain" quarry:"patch"`
	Text        json.RawMessage `json:"text"         db:"text"         quarry:"patch"`
	TextDomain  json.RawMessage `json:"text_domain"  db:"text_domain"  quarry:"patch"`
	Short       json.RawMessage `json:"short"        db:"short"        quarry:"patch"`
	Padded      json.RawMessage `json:"padded"       db:"padded"       quarry:"patch"`
	Folded      json.RawMessage `json:"folded"       db:"folded"       quarry:"patch"`
}

// heldColumn is a document column of fm_held and the type it is declared
// where the database has PostgreSQL's types.
type heldColumn struct{ name, declared string }

// heldColumns are fm_held's documents, a column of each type.
func heldColumns() []heldColumn {
	columns := []heldColumn{
		{"doc", "JSONB"},
		{"doc_domain", "held_jsonb"},
		{"plain", "JSON"},
		{"plain_domain", "held_json"},
		{"text", "TEXT"},
		{"text_domain", "held_text"},
		{"short", "VARCHAR(64)"},
		{"padded", "CHAR(64)"},
		{"folded", "CITEXT"},
	}
	return columns
}

// heldTypes creates the types heldColumns name that b does not have itself.
func heldTypes(t *testing.T, b sqlBackend, db *sql.DB) {
	t.Helper()
	if b.engine == Postgres {
		dbtest.Exec(t, db, `CREATE EXTENSION IF NOT EXISTS citext SCHEMA public`)
	}
	if b.postgresFamily() {
		dbtest.Exec(t, db, "CREATE DOMAIN held_jsonb AS JSONB", "CREATE DOMAIN held_json AS JSON", "CREATE DOMAIN held_text AS VARCHAR(64)")
	}
}

// holdDocuments creates table, a column of kind for each of heldColumns, and
// the types they name.
func holdDocuments(t *testing.T, b sqlBackend, db *sql.DB, table string, kind sqlColumn) {
	t.Helper()
	heldTypes(t, b, db)
	held := sqlTable{name: table, key: []string{"id"}, columns: []sqlColumn{column[string]("id").required()}}
	for _, c := range heldColumns() {
		named := kind
		named.name = c.name
		held.columns = append(held.columns, named.holding(Postgres, c.declared))
	}
	b.create(t, db, held)
}

// A merge builds a document from the stored one, whatever type holds it: an
// update, a batch and an upsert that merges leave the same document, beside
// rows that write it whole, clear it or leave it as it is.
func mergesWriteEachColumnType(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		holdDocuments(t, b, db, "fm_held", column[json.RawMessage](""))
		r, err := quarry.New[heldRow](provider, "fm_held", quarry.ClientKeys())
		require.NoError(t, err)
		ctx := t.Context()
		heldID := func(row heldRow) string { return row.ID }
		holds := func(t *testing.T, column, id, want string) {
			t.Helper()
			row, err := r.Get(ctx, nil, quarry.Key{id}, quarry.Scope{})
			require.NoError(t, err)
			data, err := json.Marshal(row.Item)
			require.NoError(t, err)
			var members map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(data, &members))
			assert.JSONEq(t, want, string(members[column]), "row %s", id)
		}
		const (
			stored = `{"a":1,"n":{"x":1}}`
			merged = `{"b":2,"n":{"y":[1,"q"]}}`
			after  = `{"a":1,"b":2,"n":{"x":1,"y":[1,"q"]}}`
		)
		ids := []string{"a", "b", "c", "d", "e"}
		// seed stores a row for each of ids holding stored in column, but for
		// c, which holds NULL.
		seed := func(t *testing.T, column string) {
			t.Helper()
			_, err := db.ExecContext(ctx, "DELETE FROM fm_held")
			require.NoError(t, err)
			document := `"` + column + `":` + stored
			_, err = r.Create(ctx, batch(t, r, `[{"id":"a",`+document+`},{"id":"b",`+document+`},{"id":"c"},{"id":"d",`+document+`},{"id":"e",`+document+`}]`), quarry.Scope{})
			require.NoError(t, err)
		}
		merge := func(column, value string) string {
			body := `{"` + column + `":` + value + `}`
			return body
		}
		replace := func(column, value string) string {
			body := `[{"op":"replace","path":"/` + column + `","value":` + value + `}]`
			return body
		}
		parse := func(t *testing.T, body string) *patch.ParsedPatch {
			t.Helper()
			parser := r.ParseMergePatch
			if body[0] == '[' {
				parser = r.ParsePatch
			}
			parsed, err := parser([]byte(body))
			require.NoError(t, err)
			return parsed
		}
		for _, c := range heldColumns() {
			for _, skips := range []struct {
				name string
				opts []quarry.UpdateOption
			}{{"", nil}, {", skipping unchanged rows", []quarry.UpdateOption{quarry.SkipUnchanged()}}} {
				t.Run(c.declared+", an update"+skips.name, func(t *testing.T) {
					seed(t, c.name)
					_, err := r.Update(ctx, parse(t, merge(c.name, merged)), quarry.ByID("a"), quarry.Scope{}, skips.opts...)
					require.NoError(t, err)
					holds(t, c.name, "a", after)
				})
				for _, tc := range []struct {
					name string
					// writes are the patch of each row, in the order of ids, and
					// holds the document it leaves; same marks the rows that
					// hold it already.
					writes, holds []string
					same          []string
				}{
					{
						name:   "merges before whole documents",
						writes: []string{merge(c.name, merged), merge(c.name, `{"a":1}`), merge(c.name, merged), replace(c.name, `{"w":1}`), merge(c.name, "null")},
						holds:  []string{after, stored, merged, `{"w":1}`, "null"},
						same:   []string{"b"},
					},
					{
						name:   "whole documents before merges",
						writes: []string{replace(c.name, `{"w":1}`), replace(c.name, stored), merge(c.name, merged), merge(c.name, merged), merge(c.name, `{"a":1}`)},
						holds:  []string{`{"w":1}`, stored, merged, after, stored},
						same:   []string{"b", "e"},
					},
				} {
					t.Run(c.declared+", a batch of "+tc.name+skips.name, func(t *testing.T) {
						seed(t, c.name)
						rows := make([]quarry.RowUpdate, len(ids))
						var changed []string
						for i, id := range ids {
							rows[i] = quarry.RowUpdate{Key: quarry.Key{id}, Patch: parse(t, tc.writes[i])}
							if len(skips.opts) == 0 || !slices.Contains(tc.same, id) {
								changed = append(changed, id)
							}
						}
						res, err := r.UpdateBatch(ctx, rows, quarry.Scope{}, skips.opts...)
						require.NoError(t, err)
						assert.ElementsMatch(t, changed, quarrytest.ItemIDs(res.Changed, heldID), "rows written")
						for i, id := range ids {
							holds(t, c.name, id, tc.holds[i])
						}
					})
				}
			}
			t.Run(c.declared+", an upsert", func(t *testing.T) {
				seed(t, c.name)
				rows := batch(t, r, `[{"id":"a","`+c.name+`":`+merged+`},{"id":"b","`+c.name+`":{"a":1}},{"id":"c","`+c.name+`":`+merged+`},{"id":"f","`+c.name+`":`+merged+`}]`)
				res, err := r.Create(ctx, rows, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
				require.NoError(t, err)
				assert.Equal(t, []string{"a", "c"}, quarrytest.ItemIDs(res.Updated, heldID), "rows merged")
				assert.Equal(t, []string{"b"}, quarrytest.ItemIDs(res.Existing, heldID), "rows left as they were")
				assert.Equal(t, []string{"f"}, quarrytest.ItemIDs(res.Created, heldID), "rows created")
				holds(t, c.name, "a", after)
				holds(t, c.name, "b", stored)
				holds(t, c.name, "c", merged)
				holds(t, c.name, "f", merged)
			})
		}
	})
}
