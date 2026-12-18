//go:build integration

package corpus

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// The cases holding every write that sets a typed document whole to one
// rule: it stores the document as its type writes it, decoded into its Go
// type and encoded again, whichever path writes it.

// ruleAddress is a struct member of the documents below.
type ruleAddress struct {
	City string `json:"city"`
	Zip  string `json:"zip"`
}

// ruleProfile is a document with a member of each kind encoding/json
// writes: plain, omitempty, a pointer with and without omitempty, a nested
// struct, a map, a slice, raw JSON, an interface and a type that encodes
// itself.
type ruleProfile struct {
	Name   string            `json:"name"`
	Limit  int               `json:"limit,omitempty"`
	Home   *ruleAddress      `json:"home"`
	Office *ruleAddress      `json:"office,omitempty"`
	Nested ruleAddress       `json:"nested"`
	Labels map[string]string `json:"labels"`
	Tags   []string          `json:"tags"`
	Raw    json.RawMessage   `json:"raw,omitempty"`
	Any    any               `json:"any"`
	Custom *ruleCustom       `json:"custom,omitempty"`
}

// ruleCustom encodes and decodes itself.
type ruleCustom struct{ A string }

func (c ruleCustom) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(map[string]string{"custom": c.A})
	return data, err
}

func (c *ruleCustom) UnmarshalJSON(data []byte) error {
	var members map[string]string
	err := json.Unmarshal(data, &members)
	c.A = members["custom"]
	return err
}

// ruleTagsJSON is a map that writes its column as JSON.
type ruleTagsJSON map[string]string

func (m ruleTagsJSON) Value() (driver.Value, error) {
	data, err := json.Marshal(map[string]string(m))
	text := string(data)
	return text, err
}

func (m *ruleTagsJSON) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	var members map[string]string
	err = json.Unmarshal([]byte(text), &members)
	*m = members
	return err
}

// ruleTagsText is a map that writes its column as "k=v;k=v".
type ruleTagsText map[string]string

func (m ruleTagsText) Value() (driver.Value, error) {
	parts := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		parts = append(parts, k+"="+m[k])
	}
	text := strings.Join(parts, ";")
	return text, nil
}

func (m *ruleTagsText) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	members := ruleTagsText{}
	for _, part := range split(text, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			err = fmt.Errorf("ruleTagsText: %q is no k=v pair", part)
			return err
		}
		members[k] = v
	}
	*m = members
	return nil
}

// ruleStopsJSON is a list that writes its column as JSON.
type ruleStopsJSON []ruleAddress

func (l ruleStopsJSON) Value() (driver.Value, error) {
	data, err := json.Marshal([]ruleAddress(l))
	text := string(data)
	return text, err
}

func (l *ruleStopsJSON) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	var stops []ruleAddress
	err = json.Unmarshal([]byte(text), &stops)
	*l = stops
	return err
}

// ruleRow is a row of a table holding one value, v, of type V, and a note
// only the seeded row holds.
type ruleRow[V any] struct {
	ID   string  `json:"id"   db:"id"   quarry:"filter"`
	V    V       `json:"v"    db:"v"    quarry:"patch"`
	Note *string `json:"note" db:"note" quarry:"patch"`
}

// ruleNote is the note the seeded row holds.
const ruleNote = "kept"

// ruleTable is a table of rows of one kind of v: its name, v's column,
// the resource's options, and the text of v in the row a write over a
// stored row writes over.
type ruleTable struct {
	name   string
	column sqlColumn
	opts   []quarry.Option
	seed   string
}

// ruleBody is a v a write names, and want, when set, the JSON a read
// answers for it.
type ruleBody struct {
	v    string
	want string
}

// ruleRows is the resource over table, created afresh, and its database.
func ruleRows[V any](t *testing.T, b sqlBackend, table ruleTable) (*quarry.Resource[ruleRow[V]], *sql.DB) {
	t.Helper()
	provider, db := b.open(t)
	columns := []sqlColumn{column[string]("id").required(), table.column, column[*string]("note")}
	b.create(t, db, sqlTable{name: table.name, key: []string{"id"}, columns: columns})
	opts := append([]quarry.Option{quarry.ClientKeys()}, table.opts...)
	r, err := quarry.New[ruleRow[V]](provider, table.name, opts...)
	require.NoError(t, err)
	return r, db
}

// ruleHeld is what row a holds of v: its column's text, and the JSON a
// read answers for it.
type ruleHeld struct {
	text string
	read string
}

// ruleWriter writes rows of one table.
type ruleWriter[V any] struct {
	b     sqlBackend
	db    *sql.DB
	r     *quarry.Resource[ruleRow[V]]
	table ruleTable
}

// reset empties the table, then, when seeded, stores row a holding the
// table's seed and ruleNote.
func (w ruleWriter[V]) reset(t *testing.T, seeded bool) {
	t.Helper()
	table := w.b.dialect.QuoteIdent(w.table.name)
	_, err := w.db.ExecContext(t.Context(), "DELETE FROM "+table)
	require.NoError(t, err)
	if !seeded {
		return
	}
	values := w.b.dialect.Placeholder(1) + ", " + w.b.placeholder(2, w.table.column) + ", " + w.b.dialect.Placeholder(3)
	_, err = w.db.ExecContext(t.Context(), "INSERT INTO "+table+" (id, v, note) VALUES ("+values+")", "a", w.table.seed, ruleNote)
	require.NoError(t, err)
}

// selectA is the statement reading expr of row a.
func (w ruleWriter[V]) selectA(expr string) string {
	query := "SELECT " + expr + " FROM " + w.b.dialect.QuoteIdent(w.table.name) + " WHERE id = " + w.b.dialect.Placeholder(1)
	return query
}

// held is what row a holds of v.
func (w ruleWriter[V]) held(t *testing.T) ruleHeld {
	t.Helper()
	var text sql.NullString
	require.NoError(t, w.db.QueryRowContext(t.Context(), w.selectA("CAST(v AS TEXT)"), "a").Scan(&text))
	row, err := w.r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
	require.NoError(t, err)
	read, err := json.Marshal(row.Item.V)
	require.NoError(t, err)
	held := ruleHeld{text: text.String, read: string(read)}
	if !text.Valid {
		held.text = "NULL"
	}
	return held
}

// note is row a's note.
func (w ruleWriter[V]) note(t *testing.T) string {
	t.Helper()
	var note sql.NullString
	require.NoError(t, w.db.QueryRowContext(t.Context(), w.selectA("note"), "a").Scan(&note))
	return note.String
}

// decoded is row a naming v, decoded as a server's code would hold it.
func (w ruleWriter[V]) decoded(t *testing.T, v string) ruleRow[V] {
	t.Helper()
	var row ruleRow[V]
	require.NoError(t, json.Unmarshal([]byte(`{"id":"a","v":`+v+`}`), &row))
	return row
}

// rulePath is a write that sets v whole in row a: into an empty table, or,
// when seeded, over the seeded row. keeps marks a write that leaves the
// row's note as stored.
type rulePath[V any] struct {
	name   string
	seeded bool
	keeps  bool
	write  func(t *testing.T, w ruleWriter[V], v string) error
}

// replaceRow replaces row a, the seeded row, with a body naming v: the
// write every other path is held to.
func replaceRow[V any](t *testing.T, w ruleWriter[V], v string) error {
	req, err := w.r.ParseReplace([]byte(`{"v":` + v + `}`))
	if err != nil {
		return err
	}
	_, err = w.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
	return err
}

// upsertPaths are the upserts of row a naming v over the seeded row, from a
// body and from ServerCreate, each merging into the existing row.
func upsertPaths[V any]() []rulePath[V] {
	upsert := func(t *testing.T, w ruleWriter[V], req *quarry.CreateRequest) error {
		_, err := w.r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
		return err
	}
	paths := []rulePath[V]{
		{name: "body upsert", seeded: true, keeps: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			req, err := w.r.ParseCreate([]byte(`{"id":"a","v":` + v + `}`))
			if err != nil {
				return err
			}
			err = upsert(t, w, req)
			return err
		}},
		{name: "ServerCreate upsert", seeded: true, keeps: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			row := w.decoded(t, v)
			note := ruleNote
			row.Note = &note
			req, err := w.r.ServerCreate(row)
			if err != nil {
				return err
			}
			err = upsert(t, w, req)
			return err
		}},
	}
	return paths
}

// checkWholeWrites writes each body as a replace (replaceRow), then
// through each of paths, and holds what each stores of v, its text and
// what a read answers, to what the replace stores; the replace's to the
// body's want, when it has one. A path that keeps the note leaves it.
func checkWholeWrites[V any](t *testing.T, b sqlBackend, table ruleTable, bodies []ruleBody, paths []rulePath[V]) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, body := range bodies {
			t.Run(body.v, func(t *testing.T) {
				w.reset(t, true)
				replaceErr := replaceRow(t, w, body.v)
				require.NoError(t, replaceErr, "the replace")
				replaced := w.held(t)
				if body.want != "" {
					assert.JSONEq(t, body.want, replaced.read, "what the type writes")
				}
				for _, path := range paths {
					t.Run(path.name, func(t *testing.T) {
						w.reset(t, path.seeded)
						err := path.write(t, w, body.v)
						require.NoError(t, err)
						assert.Equal(t, replaced, w.held(t), "it stores what a replace does")
						if path.keeps {
							assert.Equal(t, ruleNote, w.note(t), "it leaves the member it does not name")
						}
					})
				}
			})
		}
	})
}

// typedWritesUpsertsWriteEachMemberWhole holds an upsert over a stored row
// to a replace: a body upsert and a ServerCreate upsert write each member
// they name whole, as a replace writes it, for typed documents, maps,
// lists, self-writing types and untyped documents, and leave the members
// they do not name.
func typedWritesUpsertsWriteEachMemberWhole(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		text := column[string]("v")
		profileSeed := `{"name":"s","limit":5,"home":null,"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_profile", column: document, seed: profileSeed}, []ruleBody{
			{`{"name":"n"}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","labels":{"k":"v"},"any":{"z":1}}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":{"k":"v"},"tags":null,"any":{"z":1}}`},
		}, upsertPaths[ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_places", column: document, seed: `{"a":{"city":"x","zip":"y"}}`},
			[]ruleBody{{`{"k":{"city":"c","zip":"z"}}`, `{"k":{"city":"c","zip":"z"}}`}},
			upsertPaths[map[string]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_labels", column: document, seed: `{"a":"b"}`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}},
			upsertPaths[map[string]string]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_stops", column: document, seed: `[{"city":"x","zip":"y"}]`},
			[]ruleBody{{`[{"city":"c","zip":"z"}]`, `[{"city":"c","zip":"z"}]`}},
			upsertPaths[[]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_untyped", column: document, seed: `{"a":1,"k":{"y":1}}`},
			[]ruleBody{{`{"k":{"z":null}}`, `{"k":{"z":null}}`}},
			upsertPaths[map[string]any]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_tags_json", column: text, seed: `{"a":"b"}`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}},
			upsertPaths[ruleTagsJSON]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_tags_text", column: text, seed: `a=b`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}},
			upsertPaths[ruleTagsText]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_stops_json", column: text, seed: `[{"city":"x","zip":"y"}]`},
			[]ruleBody{{`[{"city":"c","zip":"z"}]`, `[{"city":"c","zip":"z"}]`}},
			upsertPaths[ruleStopsJSON]())
	})
}
