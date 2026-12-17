//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// wholeRow is a row of fm_whole: a document of each kind of Go type in a
// jsonb column, and one in PostgreSQL's json and in text, which pgx reads
// into raw JSON alone.
type wholeRow struct {
	ID    string          `json:"id"    db:"id"    quarry:"filter"`
	Doc   map[string]any  `json:"doc"   db:"doc"   quarry:"patch"`
	List  []any           `json:"list"  db:"list"  quarry:"patch"`
	Size  *wholeSize      `json:"size"  db:"size"  quarry:"patch"`
	Raw   json.RawMessage `json:"raw"   db:"raw"   quarry:"patch"`
	Plain json.RawMessage `json:"plain" db:"plain" quarry:"patch"`
	Text  json.RawMessage `json:"text"  db:"text"  quarry:"patch"`
}

type wholeSize struct {
	W int `json:"w"`
}

func wholeID(row wholeRow) string { return row.ID }

func openWhole(t *testing.T, b sqlBackend) (*quarry.Resource[wholeRow], *sql.DB) {
	t.Helper()
	provider, db := b.open(t)
	b.create(t, db, sqlTable{name: "fm_whole", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[map[string]any]("doc"), column[[]any]("list"), column[*wholeSize]("size"),
		column[json.RawMessage]("raw"), column[json.RawMessage]("plain").holding(Postgres, "JSON"), column[string]("text"),
	}})
	r, err := quarry.New[wholeRow](provider, "fm_whole", quarry.ClientKeys())
	require.NoError(t, err)
	return r, db
}

// createWhole creates a row for each body, in one batch.
func createWhole(t *testing.T, r *quarry.Resource[wholeRow], bodies []string, opts ...quarry.CreateOption) (quarry.CreateResult[wholeRow], error) {
	t.Helper()
	reqs := make([]*quarry.CreateRequest, len(bodies))
	for i, body := range bodies {
		req, err := r.ParseCreate([]byte(body))
		require.NoError(t, err)
		reqs[i] = req
	}
	res, err := r.Create(t.Context(), reqs, quarry.Scope{}, opts...)
	return res, err
}

// wholeDocument is the document row id holds in column, as a read returns
// it.
func wholeDocument(t *testing.T, r *quarry.Resource[wholeRow], id, column string) string {
	t.Helper()
	row, err := r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{})
	require.NoError(t, err)
	data, err := json.Marshal(row.Item)
	require.NoError(t, err)
	var members map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &members))
	document := string(members[column])
	return document
}

// A batch that skips unchanged rows compares each row's document with the
// one its column holds and assigns it in a CASE over the rows, whose type
// the column gives: the batch writes a document whole, clears one, and does
// both in either order, whatever type holds it.
func skipUnchangedBatchesReplaceDocuments(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openWhole(t, b)
		ids := []string{"a", "b", "c"}
		for _, column := range []struct {
			name, stored, other string
			// cleared is what a read returns of a document set to null.
			cleared string
		}{
			{"doc", `{"a":1}`, `{"a":2}`, `{}`},
			{"list", `[1,"x"]`, `[2,"y"]`, `[]`},
			{"size", `{"w":1}`, `{"w":2}`, `null`},
			{"raw", `{"a":1}`, `{"a":2}`, `null`},
			{"plain", `{"a":1}`, `{"a":2}`, `null`},
			{"text", `{"a":1}`, `{"a":2}`, `null`},
		} {
			for _, tc := range []struct {
				name string
				// writes is the document each row takes, in the order of ids.
				writes  []string
				changed []string
			}{
				{"another document", []string{column.other}, []string{"a"}},
				{"the document stored", []string{column.stored}, nil},
				{"null", []string{"null"}, []string{"a"}},
				{"a document, then null", []string{column.other, "null"}, []string{"a", "b"}},
				{"null, then a document", []string{"null", column.other}, []string{"a", "b"}},
				{"the document stored between others", []string{column.other, column.stored, "null"}, []string{"a", "c"}},
			} {
				t.Run(column.name+", "+tc.name, func(t *testing.T) {
					_, err := db.ExecContext(t.Context(), "DELETE FROM fm_whole")
					require.NoError(t, err)
					var seeds []string
					for _, id := range ids {
						seeds = append(seeds, `{"id":"`+id+`","`+column.name+`":`+column.stored+`}`)
					}
					_, err = createWhole(t, r, seeds)
					require.NoError(t, err)
					var rows []quarry.RowUpdate
					for i, document := range tc.writes {
						parsed, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/` + column.name + `","value":` + document + `}]`))
						require.NoError(t, err)
						rows = append(rows, quarry.RowUpdate{Key: quarry.Key{ids[i]}, Patch: parsed})
					}
					for _, changed := range [][]string{tc.changed, nil} {
						res, err := r.UpdateBatch(t.Context(), rows, quarry.Scope{}, quarry.SkipUnchanged())
						require.NoError(t, err)
						assert.ElementsMatch(t, changed, quarrytest.ItemIDs(res.Changed, wholeID), "rows written")
					}
					for i, document := range tc.writes {
						held := document
						if document == "null" {
							held = column.cleared
						}
						assert.JSONEq(t, held, wholeDocument(t, r, ids[i], column.name), "row %s", ids[i])
					}
				})
			}
		}
	})
}

// An upsert that merges into the rows it conflicts with is such a batch: a
// list is written whole, whatever type holds it, beside a row that is
// created, one whose list is stored already and one whose list is cleared.
func createOnConflictMergesDocuments(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		r, db := openWhole(t, b)
		for _, column := range []struct{ name, cleared string }{{"list", `[]`}, {"raw", `null`}, {"plain", `null`}, {"text", `null`}} {
			t.Run(column.name, func(t *testing.T) {
				_, err := db.ExecContext(t.Context(), "DELETE FROM fm_whole")
				require.NoError(t, err)
				body := func(id, list string) string {
					text := `{"id":"` + id + `","` + column.name + `":` + list + `}`
					return text
				}
				_, err = createWhole(t, r, []string{body("a", `[1,"x"]`), body("b", `[1,"x"]`), body("c", `[1,"x"]`)})
				require.NoError(t, err)

				rows := []string{body("a", `[2,"y"]`), body("b", `[1,"x"]`), body("c", `null`), body("d", `[3]`)}
				res, err := createWhole(t, r, rows, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
				require.NoError(t, err)
				assert.Equal(t, []string{"a", "c"}, quarrytest.ItemIDs(res.Updated, wholeID), "rows merged")
				assert.Equal(t, []string{"b"}, quarrytest.ItemIDs(res.Existing, wholeID), "rows left as they were")
				assert.Equal(t, []string{"d"}, quarrytest.ItemIDs(res.Created, wholeID), "rows created")
				for id, held := range map[string]string{"a": `[2,"y"]`, "b": `[1,"x"]`, "c": column.cleared, "d": `[3]`} {
					assert.JSONEq(t, held, wholeDocument(t, r, id, column.name), "row %s", id)
				}
			})
		}
	})
}
