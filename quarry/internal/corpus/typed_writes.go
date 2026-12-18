//go:build integration

package corpus

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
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

// ruleSpread holds a struct as a member, behind a pointer, as a map's
// value and as a list's element.
type ruleSpread struct {
	Value   ruleAddress            `json:"value"`
	Pointer *ruleAddress           `json:"pointer"`
	Map     map[string]ruleAddress `json:"map"`
	List    []ruleAddress          `json:"list"`
}

// ruleOmit has an omitempty map, typed numbers and an untyped member.
type ruleOmit struct {
	Name string            `json:"name"`
	Meta map[string]string `json:"meta,omitempty"`
	F    float64           `json:"f"`
	I    int64             `json:"i"`
	U    any               `json:"u"`
}

// rulePointJSON is a struct that writes its column as JSON.
type rulePointJSON struct {
	X int `json:"x"`
	Y int `json:"y"`
}

func (p rulePointJSON) Value() (driver.Value, error) {
	data, err := json.Marshal(map[string]int{"x": p.X, "y": p.Y})
	text := string(data)
	return text, err
}

func (p *rulePointJSON) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	var members map[string]int
	err = json.Unmarshal([]byte(text), &members)
	p.X, p.Y = members["x"], members["y"]
	return err
}

// rulePointText is a struct that writes its column as "x:y".
type rulePointText struct {
	X int `json:"x"`
	Y int `json:"y"`
}

func (p rulePointText) Value() (driver.Value, error) {
	text := fmt.Sprintf("%d:%d", p.X, p.Y)
	return text, nil
}

func (p *rulePointText) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	_, err = fmt.Sscanf(text, "%d:%d", &p.X, &p.Y)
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

// ruleStopsText is a list that writes its column as "city/zip;city/zip".
type ruleStopsText []ruleAddress

func (l ruleStopsText) Value() (driver.Value, error) {
	parts := make([]string, len(l))
	for i, a := range l {
		parts[i] = a.City + "/" + a.Zip
	}
	text := strings.Join(parts, ";")
	return text, nil
}

func (l *ruleStopsText) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	stops := ruleStopsText{}
	for _, part := range split(text, ";") {
		city, zip, ok := strings.Cut(part, "/")
		if !ok {
			err = fmt.Errorf("ruleStopsText: %q is no city/zip pair", part)
			return err
		}
		stops = append(stops, ruleAddress{City: city, Zip: zip})
	}
	*l = stops
	return nil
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
	if !seeded {
		w.hold(t)
		return
	}
	w.hold(t, ruleStored{id: "a", v: w.table.seed})
}

// ruleStored is a row the table holds: its id and v's text, NULL for nil.
type ruleStored struct {
	id string
	v  any
}

// hold empties the table, then stores rows, each holding ruleNote.
func (w ruleWriter[V]) hold(t *testing.T, rows ...ruleStored) {
	t.Helper()
	table := w.b.dialect.QuoteIdent(w.table.name)
	_, err := w.db.ExecContext(t.Context(), "DELETE FROM "+table)
	require.NoError(t, err)
	values := w.b.dialect.Placeholder(1) + ", " + w.b.placeholder(2, w.table.column) + ", " + w.b.dialect.Placeholder(3)
	insert := "INSERT INTO " + table + " (id, v, note) VALUES (" + values + ")"
	for _, row := range rows {
		_, err = w.db.ExecContext(t.Context(), insert, row.id, row.v, ruleNote)
		require.NoError(t, err)
	}
}

// selectA is the statement reading expr of the row its parameter names.
func (w ruleWriter[V]) selectA(expr string) string {
	query := "SELECT " + expr + " FROM " + w.b.dialect.QuoteIdent(w.table.name) + " WHERE id = " + w.b.dialect.Placeholder(1)
	return query
}

// held is what row a holds of v.
func (w ruleWriter[V]) held(t *testing.T) ruleHeld {
	t.Helper()
	held := w.heldBy(t, "a")
	return held
}

// heldBy is what row id holds of v.
func (w ruleWriter[V]) heldBy(t *testing.T, id string) ruleHeld {
	t.Helper()
	var text sql.NullString
	require.NoError(t, w.db.QueryRowContext(t.Context(), w.selectA("CAST(v AS TEXT)"), id).Scan(&text))
	row, err := w.r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{})
	require.NoError(t, err)
	read, err := json.Marshal(row.Item.V)
	require.NoError(t, err)
	held := ruleHeld{text: text.String, read: string(read)}
	if !text.Valid {
		held.text = "NULL"
	}
	return held
}

// count is how many rows the table holds.
func (w ruleWriter[V]) count(t *testing.T) int {
	t.Helper()
	var n int
	query := "SELECT COUNT(*) FROM " + w.b.dialect.QuoteIdent(w.table.name)
	require.NoError(t, w.db.QueryRowContext(t.Context(), query).Scan(&n))
	return n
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

// members is the body naming v as a server's code would build it, its
// numbers kept as written.
func (w ruleWriter[V]) members(t *testing.T, v string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(`{"id":"a","v":` + v + `}`))
	decoder.UseNumber()
	var members map[string]any
	require.NoError(t, decoder.Decode(&members))
	return members
}

// rulePath is a write that sets v whole in row a: into an empty table, or,
// when seeded, over the seeded row. keeps marks a write that leaves the
// row's note as stored, and goValue one that writes v decoded into V, which
// holds no null V does not.
type rulePath[V any] struct {
	name    string
	seeded  bool
	keeps   bool
	goValue bool
	write   func(t *testing.T, w ruleWriter[V], v string) error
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

// replacePaths are the other writes of v whole over the seeded row:
// ServerReplace and a JSON Patch replace of the column.
func replacePaths[V any]() []rulePath[V] {
	paths := []rulePath[V]{
		{name: "ServerReplace", seeded: true, goValue: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			req, err := w.r.ServerReplace(w.decoded(t, v))
			if err != nil {
				return err
			}
			_, err = w.r.Replace(t.Context(), req, quarry.Key{"a"}, quarry.Scope{})
			return err
		}},
		{name: "JSON Patch replace", seeded: true, keeps: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			parsed, err := w.r.ParsePatch([]byte(`[{"op":"replace","path":"/v","value":` + v + `}]`))
			if err != nil {
				return err
			}
			_, err = w.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
			return err
		}},
	}
	return paths
}

// createPaths are the creates of row a naming v into an empty table: from
// a body, a batch, the Go client's body (json.Marshal of the row), the
// server's members and Go value, and an upsert's insert.
func createPaths[V any]() []rulePath[V] {
	create := func(t *testing.T, w ruleWriter[V], reqs []*quarry.CreateRequest, opts ...quarry.CreateOption) error {
		_, err := w.r.Create(t.Context(), reqs, quarry.Scope{}, opts...)
		return err
	}
	parsed := func(t *testing.T, w ruleWriter[V], body []byte, opts ...quarry.CreateOption) error {
		req, err := w.r.ParseCreate(body)
		if err != nil {
			return err
		}
		err = create(t, w, []*quarry.CreateRequest{req}, opts...)
		return err
	}
	paths := []rulePath[V]{
		{name: "create", write: func(t *testing.T, w ruleWriter[V], v string) error {
			err := parsed(t, w, []byte(`{"id":"a","v":`+v+`}`))
			return err
		}},
		{name: "batch create", write: func(t *testing.T, w ruleWriter[V], v string) error {
			reqs, err := w.r.ParseCreateBatch([]byte(`[{"id":"a","v":` + v + `}]`))
			if err != nil {
				return err
			}
			err = create(t, w, reqs)
			return err
		}},
		{name: "Go client create", goValue: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			// quarryclient's Create sends json.Marshal of its body.
			body, err := json.Marshal(w.decoded(t, v))
			require.NoError(t, err)
			err = parsed(t, w, body)
			return err
		}},
		{name: "ServerCreateMap", write: func(t *testing.T, w ruleWriter[V], v string) error {
			req, err := w.r.ServerCreateMap(w.members(t, v))
			if err != nil {
				return err
			}
			err = create(t, w, []*quarry.CreateRequest{req})
			return err
		}},
		{name: "ServerCreate", goValue: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
			req, err := w.r.ServerCreate(w.decoded(t, v))
			if err != nil {
				return err
			}
			err = create(t, w, []*quarry.CreateRequest{req})
			return err
		}},
		{name: "upsert insert", write: func(t *testing.T, w ruleWriter[V], v string) error {
			err := parsed(t, w, []byte(`{"id":"a","v":`+v+`}`), quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
			return err
		}},
	}
	return paths
}

// wholePaths are the writes that set v whole, but for the replace each is
// held to: createPaths, then replacePaths.
func wholePaths[V any]() []rulePath[V] {
	paths := append(createPaths[V](), replacePaths[V]()...)
	return paths
}

// everyPath is every write that sets v whole: the replace (replaceRow),
// wholePaths and upsertPaths.
func everyPath[V any]() []rulePath[V] {
	replace := rulePath[V]{name: "replace", seeded: true, write: replaceRow[V]}
	paths := append([]rulePath[V]{replace}, wholePaths[V]()...)
	paths = append(paths, upsertPaths[V]()...)
	return paths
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
		{name: "ServerCreate upsert", seeded: true, keeps: true, goValue: true, write: func(t *testing.T, w ruleWriter[V], v string) error {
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
		written, err := json.Marshal(ruleProfile{Name: "n"})
		require.NoError(t, err)
		profileSeed := `{"name":"s","limit":5,"home":null,"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		profiles := []ruleBody{
			{`{"name":"n"}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","labels":{"k":"v"},"any":{"z":1}}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":{"k":"v"},"tags":null,"any":{"z":1}}`},
			{string(written), string(written)},
		}
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_profile", column: document, seed: profileSeed}, profiles, upsertPaths[ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_profile_pointer", column: document, seed: profileSeed}, profiles, upsertPaths[*ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_places", column: document, seed: `{"a":{"city":"x","zip":"y"}}`},
			[]ruleBody{{`{"k":{"city":"c","zip":"z"}}`, `{"k":{"city":"c","zip":"z"}}`}},
			upsertPaths[map[string]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_labels", column: document, seed: `{"a":"b"}`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}},
			upsertPaths[map[string]string]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_stops", column: document, seed: `[{"city":"x","zip":"y"}]`},
			[]ruleBody{{`[{"city":"c","zip":"z"}]`, `[{"city":"c","zip":"z"}]`}},
			upsertPaths[[]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_custom", column: document, seed: `{"custom":"s"}`},
			[]ruleBody{{`{"custom":"c"}`, `{"custom":"c"}`}},
			upsertPaths[ruleCustom]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_untyped", column: document, seed: `{"a":1,"k":{"y":1}}`},
			[]ruleBody{{`{"k":{"z":null}}`, `{"k":{"z":null}}`}},
			upsertPaths[map[string]any]())
		checkWholeWrites(t, b, ruleTable{name: "tw_upsert_point_json", column: text, seed: `{"x":1,"y":2}`},
			[]ruleBody{{`{"x":5}`, `{"x":5,"y":0}`}},
			upsertPaths[rulePointJSON]())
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

// typedWritesStoreWhatTheTypeWrites holds every write that sets a typed
// document whole to one rule, for each kind of document: a create, a batch,
// the Go client's create, ServerCreateMap, ServerCreate, an upsert's
// insert, a replace, ServerReplace and a JSON Patch replace of the column
// store the same text, the document as its type writes it. A create's member left out
// takes its zero value, a null is kept where the type holds one, and a
// partial struct is filled wherever it sits.
func typedWritesStoreWhatTheTypeWrites(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		text := column[string]("v")
		declared := []quarry.Option{quarry.ColumnType("v", core.SQLJSONB)}
		written, err := json.Marshal(ruleProfile{Name: "n"})
		require.NoError(t, err)
		zero := `{"name":"","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`
		profileSeed := `{"name":"s","limit":5,"home":null,"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		profiles := []ruleBody{
			{`{}`, zero},
			{`{"name":"n"}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{string(written), string(written)},
			{`{"name":"n","nested":{"city":"e"}}`, `{"name":"n","home":null,"nested":{"city":"e","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","limit":2,"home":{"city":"h","zip":"1"},"office":{"city":"o","zip":"2"},"nested":{"city":"e","zip":"3"},"labels":{"k":"v"},"tags":["t"],"raw":{"r":1},"any":{"x":1}}`, ""},
			{`{"name":"n","home":{"city":"h"}}`, `{"name":"n","home":{"city":"h","zip":""},"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","limit":0}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","home":null,"labels":null,"tags":null,"any":null}`, ""},
			{`{"NAME":"n"}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`},
			{`{"name":"n","any":{"a":1.5,"c":null}}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":{"a":1.5,"c":null}}`},
			{`{"name":"n","raw":{"r":null}}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"raw":{"r":null},"any":null}`},
			{`{"name":"n","custom":{"custom":"c"}}`, ""},
			{`{"name":"n","labels":{},"tags":[]}`, `{"name":"n","home":null,"nested":{"city":"","zip":""},"labels":{},"tags":[],"any":null}`},
		}
		checkWholeWrites(t, b, ruleTable{name: "tw_profile", column: document, seed: profileSeed}, profiles, wholePaths[ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_profile_text", column: text, seed: profileSeed}, profiles[:4], wholePaths[ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_profile_pointer", column: document, seed: profileSeed},
			[]ruleBody{{`{}`, zero}, {`{"name":"n"}`, ""}, {string(written), string(written)}}, wholePaths[*ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_profile_declared", column: document, opts: declared, seed: profileSeed},
			[]ruleBody{{`{}`, zero}, {`{"name":"n","nested":{"city":"e"}}`, ""}, {`{"name":"n","custom":{"custom":"c"}}`, ""}}, wholePaths[ruleProfile]())
		checkWholeWrites(t, b, ruleTable{name: "tw_spread", column: document, seed: `{"value":{"city":"a","zip":"b"},"pointer":null,"map":null,"list":null}`},
			[]ruleBody{{`{"value":{"city":"c"},"pointer":{"city":"c"},"map":{"k":{"city":"c"}},"list":[{"city":"c"}]}`,
				`{"value":{"city":"c","zip":""},"pointer":{"city":"c","zip":""},"map":{"k":{"city":"c","zip":""}},"list":[{"city":"c","zip":""}]}`}}, wholePaths[ruleSpread]())
		checkWholeWrites(t, b, ruleTable{name: "tw_places", column: document, seed: `{"a":{"city":"x","zip":"y"}}`},
			[]ruleBody{{`{}`, `{}`}, {`{"k":{"city":"c"}}`, `{"k":{"city":"c","zip":""}}`}, {`{"k":{"City":"c","zip":"z"}}`, `{"k":{"city":"c","zip":"z"}}`}}, wholePaths[map[string]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_stops", column: document, seed: `[{"city":"x","zip":"y"}]`},
			[]ruleBody{{`[]`, `[]`}, {`[{"city":"c"}]`, `[{"city":"c","zip":""}]`}}, wholePaths[[]ruleAddress]())
		checkWholeWrites(t, b, ruleTable{name: "tw_custom", column: document, seed: `{"custom":"s"}`},
			[]ruleBody{{`{"custom":"c"}`, `{"custom":"c"}`}, {`{}`, `{"custom":""}`}}, wholePaths[ruleCustom]())
		checkWholeWrites(t, b, ruleTable{name: "tw_omit", column: document, seed: `{"name":"a","meta":{"a":"b"},"f":1,"i":1,"u":1}`},
			[]ruleBody{{`{"name":"n","f":100,"i":1,"u":100}`, ""}, {`{"name":"n","f":1.50,"i":1,"u":1.5}`, ""}, {`{"name":"n","meta":{},"f":0,"i":0,"u":null}`, `{"name":"n","f":0,"i":0,"u":null}`}}, wholePaths[ruleOmit]())
		checkWholeWrites(t, b, ruleTable{name: "tw_untyped", column: document, seed: `{"a":1}`},
			[]ruleBody{{`{}`, `{}`}, {`{"a":null}`, `{"a":null}`}, {`{"z":{"y":null}}`, `{"z":{"y":null}}`}, {`{"a":1.5,"b":100}`, ""}}, wholePaths[map[string]any]())
		checkWholeWrites(t, b, ruleTable{name: "tw_any", column: document, seed: `{"a":1}`},
			[]ruleBody{{`{"a":null}`, `{"a":null}`}, {`[1,null]`, `[1,null]`}, {`1.5`, `1.5`}}, wholePaths[any]())
		checkWholeWrites(t, b, ruleTable{name: "tw_raw", column: document, seed: `{"a":1}`},
			[]ruleBody{{`{"a":null}`, `{"a":null}`}, {`[1,null]`, `[1,null]`}, {`{"b":1, "a" : 2}`, `{"a":2,"b":1}`}}, wholePaths[json.RawMessage]())
		checkWholeWrites(t, b, ruleTable{name: "tw_point_json", column: text, seed: `{"x":1,"y":2}`},
			[]ruleBody{{`{"x":5}`, `{"x":5,"y":0}`}, {`{}`, `{"x":0,"y":0}`}}, wholePaths[rulePointJSON]())
		checkWholeWrites(t, b, ruleTable{name: "tw_point_declared", column: document, opts: declared, seed: `{"x":1,"y":2}`},
			[]ruleBody{{`{"x":5}`, `{"x":5,"y":0}`}, {`{}`, `{"x":0,"y":0}`}}, wholePaths[rulePointJSON]())
		checkWholeWrites(t, b, ruleTable{name: "tw_point_text", column: text, seed: `1:2`},
			[]ruleBody{{`{"x":5}`, `{"x":5,"y":0}`}, {`{}`, `{"x":0,"y":0}`}}, wholePaths[rulePointText]())
		checkWholeWrites(t, b, ruleTable{name: "tw_tags_json", column: text, seed: `{"a":"b"}`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}, {`{}`, `{}`}}, wholePaths[ruleTagsJSON]())
		checkWholeWrites(t, b, ruleTable{name: "tw_tags_text", column: text, seed: `a=b`},
			[]ruleBody{{`{"k":"v"}`, `{"k":"v"}`}, {`{"a":"b","c":"d"}`, `{"a":"b","c":"d"}`}}, wholePaths[ruleTagsText]())
		checkWholeWrites(t, b, ruleTable{name: "tw_stops_json", column: text, seed: `[{"city":"x","zip":"y"}]`},
			[]ruleBody{{`[{"city":"c"}]`, `[{"city":"c","zip":""}]`}, {`[]`, `[]`}}, wholePaths[ruleStopsJSON]())
		checkWholeWrites(t, b, ruleTable{name: "tw_stops_text", column: text, seed: `x/y`},
			[]ruleBody{{`[{"city":"c","zip":"z"}]`, `[{"city":"c","zip":"z"}]`}}, wholePaths[ruleStopsText]())
	})
}

// ruleChecked is a document whose column has a validator.
type ruleChecked struct {
	Mode  string `json:"mode"`
	Title string `json:"title"`
	Count int    `json:"count"`
}

// typedWritesValidateWhatTheTypeWrites holds a column's validators to the
// document a write stores: every write of a partial document, a create, a
// replace, an upsert and a JSON Patch replace among them, shows the
// validator the document as its type writes it.
func typedWritesValidateWhatTheTypeWrites(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		var seen []string
		record := func(value any) error {
			data, err := json.Marshal(value)
			if err != nil {
				return err
			}
			seen = append(seen, string(data))
			return nil
		}
		validated := quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			for _, schema := range []*patch.PatchSchema{s.Patch, s.ServerPatch, s.Create} {
				err := schema.UpdatePath("/v", func(ps *patch.PathSchema) { ps.Validators = append(ps.Validators, record) })
				if err != nil {
					return err
				}
			}
			return nil
		})
		table := ruleTable{name: "tw_checked", column: column[map[string]any]("v"), opts: []quarry.Option{validated}, seed: `{"mode":"off","title":"t","count":1}`}
		r, db := ruleRows[ruleChecked](t, b, table)
		w := ruleWriter[ruleChecked]{b: b, db: db, r: r, table: table}
		whole := `{"count":0,"mode":"on","title":""}`
		for _, path := range everyPath[ruleChecked]() {
			t.Run(path.name, func(t *testing.T) {
				w.reset(t, path.seeded)
				seen = nil
				err := path.write(t, w, `{"mode":"on"}`)
				require.NoError(t, err)
				require.NotEmpty(t, seen, "the validator ran")
				for _, value := range seen {
					assert.JSONEq(t, whole, value)
				}
			})
		}
	})
}

// typedWritesDefaultWhatTheTypeWrites stores a column's Default given as a
// map as its type writes it: on a create that leaves the column out, and on
// a replace that resets it.
func typedWritesDefaultWhatTheTypeWrites(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		table := ruleTable{name: "tw_defaulted", column: column[map[string]any]("v"),
			opts: []quarry.Option{quarry.Default("v", map[string]any{"name": "d"})},
			seed: `{"name":"s","home":null,"nested":{"city":"x","zip":"y"},"labels":null,"tags":null,"any":null}`}
		r, db := ruleRows[ruleProfile](t, b, table)
		w := ruleWriter[ruleProfile]{b: b, db: db, r: r, table: table}
		whole := `{"name":"d","home":null,"nested":{"city":"","zip":""},"labels":null,"tags":null,"any":null}`

		w.reset(t, false)
		req, err := r.ParseCreate([]byte(`{"id":"a"}`))
		require.NoError(t, err)
		_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
		require.NoError(t, err)
		created := w.held(t)
		assert.JSONEq(t, whole, created.read, "a create")

		w.reset(t, true)
		replace, err := r.ParseReplace([]byte(`{}`))
		require.NoError(t, err)
		_, err = r.Replace(t.Context(), replace, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, created, w.held(t), "a replace's reset stores what a create does")
	})
}

// typedWritesTakeNullsTheTypeHoldsNoneAsNoValue holds every write that sets
// a document whole, but for the Go values, which hold no such null, to one
// reading of a null its member, map entry or element type holds none of:
// no value. A struct member sent so is stored as one the body leaves out,
// and a map entry or a list element within the document as its element's
// zero value, a struct's with each member at its own. Each body stores what
// a replace of the same document without those nulls stores.
func typedWritesTakeNullsTheTypeHoldsNoneAsNoValue(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		profileSeed := `{"name":"s","home":null,"nested":{"city":"x","zip":"y"},"labels":null,"tags":null,"any":null}`
		checkNoValue[ruleProfile](t, b, ruleTable{name: "tw_null_profile", column: document, seed: profileSeed}, []ruleNull{
			{`{"name":null}`, `{}`},
			{`{"name":"n","limit":null}`, `{"name":"n"}`},
			{`{"name":"n","nested":null}`, `{"name":"n"}`},
			{`{"name":"n","nested":{"city":null,"zip":"z"}}`, `{"name":"n","nested":{"zip":"z"}}`},
			{`{"name":"n","labels":{"k":null}}`, `{"name":"n","labels":{"k":""}}`},
			{`{"name":"n","tags":["t",null]}`, `{"name":"n","tags":["t",""]}`},
			{`{"name":"n","home":{"city":null}}`, `{"name":"n","home":{}}`},
		})
		checkNoValue[*ruleProfile](t, b, ruleTable{name: "tw_null_profile_declared", column: document,
			opts: []quarry.Option{quarry.ColumnType("v", core.SQLJSONB)}, seed: profileSeed}, []ruleNull{
			{`{"name":null,"nested":{"city":null}}`, `{"nested":{}}`},
			{`{"name":"n","labels":{"k":null}}`, `{"name":"n","labels":{"k":""}}`},
		})
		checkNoValue[map[string]ruleAddress](t, b, ruleTable{name: "tw_null_places", column: document, seed: `{"a":{"city":"x","zip":"y"}}`}, []ruleNull{
			{`{"a":null}`, `{"a":{}}`},
			{`{"a":{"city":null,"zip":"z"}}`, `{"a":{"zip":"z"}}`},
		})
		checkNoValue[[]ruleAddress](t, b, ruleTable{name: "tw_null_stops", column: document, seed: `[{"city":"x","zip":"y"}]`}, []ruleNull{
			{`[{"city":null,"zip":"z"}]`, `[{"zip":"z"}]`},
		})
		checkNoValue[ruleSpread](t, b, ruleTable{name: "tw_null_spread", column: document, seed: `{"value":{"city":"a","zip":"b"},"pointer":null,"map":null,"list":null}`}, []ruleNull{
			{`{"value":null,"map":{"k":null},"list":[null]}`, `{"map":{"k":{}},"list":[{}]}`},
		})
	})
}

// ruleNull is a body naming nulls its type holds none of, and the same
// document without them.
type ruleNull struct {
	body string
	same string
}

// checkNoValue writes each body through every path that sets v whole from
// a document and holds what each stores to what a replace of its same
// document stores.
func checkNoValue[V any](t *testing.T, b sqlBackend, table ruleTable, nulls []ruleNull) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		for _, null := range nulls {
			t.Run(null.body, func(t *testing.T) {
				w.reset(t, true)
				replaceErr := replaceRow(t, w, null.same)
				require.NoError(t, replaceErr, "the replace of the same document")
				want := w.held(t)
				for _, path := range everyPath[V]() {
					if path.goValue {
						// A Go value holds no null its type does not.
						continue
					}
					t.Run(path.name, func(t *testing.T) {
						w.reset(t, path.seeded)
						err := path.write(t, w, null.body)
						require.NoError(t, err)
						assert.Equal(t, want, w.held(t), "it stores what a replace of the document without the nulls does")
					})
				}
			})
		}
	})
}

// typedWritesRefuseNullForANonNullableDocument refuses a null for a
// document whose type holds none, a struct's, with one code on every path
// that writes the column: E2077 at parse, naming the column, and nothing
// written. A merge patch and a JSON Patch add of null are refused alike.
func typedWritesRefuseNullForANonNullableDocument(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		type parser = func(*quarry.Resource[ruleRow[ruleProfile]], []byte, ...quarry.PatchOption) (*patch.ParsedPatch, error)
		update := func(parse parser, body string) func(t *testing.T, w ruleWriter[ruleProfile], v string) error {
			write := func(t *testing.T, w ruleWriter[ruleProfile], v string) error {
				parsed, err := parse(w.r, []byte(fmt.Sprintf(body, v)))
				if err != nil {
					return err
				}
				_, err = w.r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{})
				return err
			}
			return write
		}
		paths := append(everyPath[ruleProfile](),
			rulePath[ruleProfile]{name: "merge patch", seeded: true, write: update((*quarry.Resource[ruleRow[ruleProfile]]).ParseMergePatch, `{"v":%s}`)},
			rulePath[ruleProfile]{name: "JSON Patch add", seeded: true, write: update((*quarry.Resource[ruleRow[ruleProfile]]).ParsePatch, `[{"op":"add","path":"/v","value":%s}]`)},
		)
		table := ruleTable{name: "tw_null_document", column: column[map[string]any]("v"),
			seed: `{"name":"s","home":null,"nested":{"city":"x","zip":"y"},"labels":null,"tags":null,"any":null}`}
		r, db := ruleRows[ruleProfile](t, b, table)
		w := ruleWriter[ruleProfile]{b: b, db: db, r: r, table: table}
		for _, path := range paths {
			if path.goValue {
				continue
			}
			t.Run(path.name, func(t *testing.T) {
				w.reset(t, path.seeded)
				rows := w.count(t)
				err := path.write(t, w, "null")
				refusal, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "a request's error: %v", err)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), refusal.Code, refusal.Message)
				assert.Equal(t, "/v", refusal.Path)
				assert.Contains(t, refusal.Message, "field is not nullable")
				assert.Equal(t, rows, w.count(t), "nothing is written")
				if path.seeded {
					assert.JSONEq(t, table.seed, w.held(t).read, "nothing is written")
				}
			})
		}
	})
}

// typedWritesMergeIntoNullWritesWhole holds a merge patch into a typed
// document column that holds no document (NULL) to a replace of the
// merged object: an update, one that skips unchanged rows and an update
// batch store the document as its type writes it, the column nullable or
// not, declared JSON or not. A merge into a stored document merges into it.
func typedWritesMergeIntoNullWritesWhole(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		document := column[map[string]any]("v")
		declared := []quarry.Option{quarry.ColumnType("v", core.SQLJSONB)}
		seed := `{"name":"s","limit":5,"home":null,"office":{"city":"o","zip":"p"},"nested":{"city":"x","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		body := `{"name":"n","nested":{"city":"e"},"office":null}`
		merged := `{"name":"n","limit":5,"home":null,"nested":{"city":"e","zip":"y"},"labels":{"a":"b"},"tags":["s"],"any":{"q":1}}`
		checkMergeIntoNull[*ruleProfile](t, b, ruleTable{name: "tw_merge_profile_pointer", column: document, seed: seed}, body, merged)
		checkMergeIntoNull[ruleProfile](t, b, ruleTable{name: "tw_merge_profile", column: document, seed: seed}, body, merged)
		checkMergeIntoNull[*ruleProfile](t, b, ruleTable{name: "tw_merge_profile_declared", column: document, opts: declared, seed: seed}, body, merged)
		checkMergeIntoNull[*ruleProfile](t, b, ruleTable{name: "tw_merge_profile_text", column: column[string]("v"), seed: seed}, body, merged)
		checkMergeIntoNull[map[string]ruleAddress](t, b, ruleTable{name: "tw_merge_places", column: document, seed: `{"a":{"city":"x","zip":"y"}}`},
			`{"k":{"city":"c","zip":"z"}}`, `{"a":{"city":"x","zip":"y"},"k":{"city":"c","zip":"z"}}`)
	})
}

// assertSameDocument asserts that got holds the document want does, which
// a read answers alike. Its text may be another spelling of it: a merge
// stores, in a column of text on PostgreSQL and CockroachDB, the text jsonb
// writes.
func assertSameDocument(t *testing.T, want, got ruleHeld, msg string) {
	t.Helper()
	assert.JSONEq(t, want.text, got.text, msg)
	assert.Equal(t, want.read, got.read, msg)
}

// checkMergeIntoNull merges body into v of row a, holding NULL, then holding
// the table's seed, through each update, and holds what it stores to the
// replace of body where v was NULL and to merged where the seed was. A batch
// merges into both rows at once.
func checkMergeIntoNull[V any](t *testing.T, b sqlBackend, table ruleTable, body, merged string) {
	t.Run(table.name, func(t *testing.T) {
		r, db := ruleRows[V](t, b, table)
		w := ruleWriter[V]{b: b, db: db, r: r, table: table}
		w.reset(t, true)
		replaceErr := replaceRow(t, w, body)
		require.NoError(t, replaceErr, "the replace")
		whole := w.held(t)
		parsed, err := r.ParseMergePatch([]byte(`{"v":` + body + `}`))
		require.NoError(t, err)
		for _, update := range []struct {
			name string
			opts []quarry.UpdateOption
		}{{"an update", nil}, {"an update skipping unchanged rows", []quarry.UpdateOption{quarry.SkipUnchanged()}}} {
			t.Run(update.name+" into NULL", func(t *testing.T) {
				w.hold(t, ruleStored{id: "a"})
				res, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{}, update.opts...)
				require.NoError(t, err)
				assert.Len(t, res.Changed, 1)
				assertSameDocument(t, whole, w.held(t), "it stores what a replace of the merged object does")
			})
			t.Run(update.name+" into a stored document", func(t *testing.T) {
				w.reset(t, true)
				_, err := r.Update(t.Context(), parsed, quarry.ByID("a"), quarry.Scope{}, update.opts...)
				require.NoError(t, err)
				assert.JSONEq(t, merged, w.held(t).read)
			})
		}
		t.Run("an update batch", func(t *testing.T) {
			w.hold(t, ruleStored{id: "a"}, ruleStored{id: "b", v: table.seed})
			rows := []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: parsed}, {Key: quarry.Key{"b"}, Patch: parsed}}
			_, err := r.UpdateBatch(t.Context(), rows, quarry.Scope{})
			require.NoError(t, err)
			assertSameDocument(t, whole, w.held(t), "the row holding NULL stores what a replace of the merged object does")
			assert.JSONEq(t, merged, w.heldBy(t, "b").read, "the row holding a document merges into it")
		})
	})
}
