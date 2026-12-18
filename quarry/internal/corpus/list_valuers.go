//go:build integration

package corpus

import (
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The cases holding a column of a list type that writes itself
// (driver.Valuer) to what the type writes, but for a native array and a
// column declared JSON, which hold the list's elements.

// listedRow is a row of fm_lists, each of whose fields but the key and the
// last is a list type that writes its column in a form of its own.
type listedRow struct {
	ID     string     `json:"id"     db:"id"     quarry:"filter"`
	Words  rowWords   `json:"words"  db:"words"  quarry:"filter,patch"`
	Marks  rowMarks   `json:"marks"  db:"marks"  quarry:"patch"`
	Pair   rowPair    `json:"pair"   db:"pair"   quarry:"patch"`
	Scores rowScores  `json:"scores" db:"scores" quarry:"patch"`
	Spots  rowSpots   `json:"spots"  db:"spots"  quarry:"patch"`
	Lines  rowLines   `json:"lines"  db:"lines"  quarry:"patch"`
	Cells  rowCells   `json:"cells"  db:"cells"  quarry:"patch"`
	Packed rowPacked  `json:"packed" db:"packed" quarry:"patch"`
	Maybe  *rowWords  `json:"maybe"  db:"maybe"  quarry:"patch"`
	Codes  []rowCoded `json:"codes"  db:"codes"  quarry:"patch"`
}

// scannedText is what a driver handed src as, text or bytes.
func scannedText(src any) (string, error) {
	switch v := src.(type) {
	case string:
		return v, nil
	case []byte:
		text := string(v)
		return text, nil
	}
	err := fmt.Errorf("the column is text, not %T", src)
	return "", err
}

// split is text's parts, none for an empty one.
func split(text, separator string) []string {
	if text == "" {
		return []string{}
	}
	parts := strings.Split(text, separator)
	return parts
}

// rowWords is a list that writes its column as comma-separated text.
type rowWords []string

func (w rowWords) Value() (driver.Value, error) {
	text := strings.Join(w, ",")
	return text, nil
}

func (w *rowWords) Scan(src any) error {
	if src == nil {
		*w = nil
		return nil
	}
	text, err := scannedText(src)
	*w = split(text, ",")
	return err
}

// rowMarks is rowWords with its driver.Valuer on the pointer.
type rowMarks []string

func (m *rowMarks) Value() (driver.Value, error) {
	text := strings.Join(*m, ",")
	return text, nil
}

func (m *rowMarks) Scan(src any) error {
	var words rowWords
	err := words.Scan(src)
	*m = rowMarks(words)
	return err
}

// rowPair is an array that writes its column as text.
type rowPair [2]string

func (p rowPair) Value() (driver.Value, error) {
	text := p[0] + "/" + p[1]
	return text, nil
}

func (p *rowPair) Scan(src any) error {
	text, err := scannedText(src)
	p[0], p[1], _ = strings.Cut(text, "/")
	return err
}

// rowScores is a list of integers that writes its column as text, which
// reads as a JSON number when it holds one.
type rowScores []int64

func (s rowScores) Value() (driver.Value, error) {
	parts := make([]string, len(s))
	for i, n := range s {
		parts[i] = strconv.FormatInt(n, 10)
	}
	text := strings.Join(parts, ";")
	return text, nil
}

func (s *rowScores) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	*s = rowScores{}
	for _, part := range split(text, ";") {
		n, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return err
		}
		*s = append(*s, n)
	}
	return nil
}

// rowSpot is an element of rowSpots.
type rowSpot struct {
	X int `json:"x"`
	Y int `json:"y"`
}

// rowSpots is a list of structs, a document, that writes its column as text.
type rowSpots []rowSpot

func (s rowSpots) Value() (driver.Value, error) {
	parts := make([]string, len(s))
	for i, spot := range s {
		parts[i] = strconv.Itoa(spot.X) + ":" + strconv.Itoa(spot.Y)
	}
	text := strings.Join(parts, ";")
	return text, nil
}

func (s *rowSpots) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	*s = rowSpots{}
	for _, part := range split(text, ";") {
		var spot rowSpot
		_, err := fmt.Sscanf(part, "%d:%d", &spot.X, &spot.Y)
		if err != nil {
			return err
		}
		*s = append(*s, spot)
	}
	return nil
}

// rowLines is a list that writes its column as JSON text.
type rowLines []string

func (l rowLines) Value() (driver.Value, error) {
	raw, err := json.Marshal([]string(l))
	text := string(raw)
	return text, err
}

func (l *rowLines) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	err = json.Unmarshal([]byte(text), l)
	return err
}

// rowCells is rowLines writing its JSON as bytes.
type rowCells []string

func (c rowCells) Value() (driver.Value, error) {
	raw, err := json.Marshal([]string(c))
	return raw, err
}

func (c *rowCells) Scan(src any) error {
	err := (*rowLines)(c).Scan(src)
	return err
}

// rowPacked is a list of integers that writes its column as bytes that are
// no text.
type rowPacked []uint16

func (p rowPacked) Value() (driver.Value, error) {
	raw := []byte{0xff}
	for _, n := range p {
		raw = binary.BigEndian.AppendUint16(raw, n)
	}
	return raw, nil
}

func (p *rowPacked) Scan(src any) error {
	raw, ok := src.([]byte)
	if !ok || len(raw) == 0 || raw[0] != 0xff {
		err := fmt.Errorf("packed integers are bytes, not %T %q", src, src)
		return err
	}
	*p = rowPacked{}
	for pair := range slices.Chunk(raw[1:], 2) {
		*p = append(*p, binary.BigEndian.Uint16(pair))
	}
	return nil
}

// rowCoded is a struct that writes its column itself as an element of a
// list that does not: the column holds the list's JSON.
type rowCoded struct {
	Code string `json:"code"`
}

func (c rowCoded) Value() (driver.Value, error) { return c.Code, nil }

// listTexts are what a row's columns hold, by column: each one's text, but
// for packed, whose bytes are in hexadecimal. A column that holds NULL has
// none.
type listTexts map[string]string

// listColumns are fm_lists' columns, each of the type its field writes.
func listColumns(b sqlBackend) []sqlColumn {
	packed := column[string]("packed")
	switch b.engine {
	case SQLite:
		packed = packed.holding(SQLite, "BLOB")
	default:
		packed = packed.holding(b.engine, "BYTEA")
	}
	columns := []sqlColumn{
		column[string]("id").required(), column[string]("words"), column[string]("marks"), column[string]("pair"),
		column[string]("scores"), column[string]("spots"), column[map[string]any]("lines"),
		column[map[string]any]("cells").holding(Postgres, "JSON"), packed, column[string]("maybe"), column[map[string]any]("codes"),
	}
	return columns
}

// listTextsOf are what the row of fm_lists with key id holds.
func listTextsOf(t *testing.T, b sqlBackend, db *sql.DB, id string) listTexts {
	t.Helper()
	texts := listTexts{}
	for _, c := range listColumns(b)[1:] {
		read := "CAST(" + c.name + " AS TEXT)"
		switch {
		case c.name == "packed" && b.engine == SQLite:
			read = "lower(hex(packed))"
		case c.name == "packed":
			read = "encode(packed, 'hex')"
		}
		var text sql.NullString
		row := db.QueryRowContext(t.Context(), "SELECT "+read+" FROM fm_lists WHERE id = "+b.dialect.Placeholder(1), id)
		require.NoError(t, row.Scan(&text))
		if text.Valid {
			texts[c.name] = text.String
		}
	}
	return texts
}

// A list type that writes its own column value is stored as it writes it,
// and read back as it was written, by every write: text, a JSON number's
// text, JSON, bytes, and a list whose elements write themselves as the JSON
// it is.
func listValuersStoreTheirOwnText(t *testing.T, engine Engine) {
	words := rowWords{"k"}
	first := listedRow{
		Words: rowWords{"a", "b c"}, Marks: rowMarks{"m"}, Pair: rowPair{"l", "r"}, Scores: rowScores{7}, Spots: rowSpots{{X: 1, Y: 2}},
		Lines: rowLines{"p"}, Cells: rowCells{"q"}, Packed: rowPacked{1}, Maybe: &words, Codes: []rowCoded{{Code: "c"}},
	}
	others := rowWords{"y", "z"}
	second := listedRow{
		Words: rowWords{"x", `"y"`}, Marks: rowMarks{"n", "o"}, Pair: rowPair{"L", "R"}, Scores: rowScores{42, -1}, Spots: rowSpots{{X: 3, Y: 4}, {X: -5, Y: 6}},
		Lines: rowLines{"s", "t"}, Cells: rowCells{"u", "v"}, Packed: rowPacked{2, 513}, Maybe: &others, Codes: []rowCoded{{Code: "d"}, {Code: "e"}},
	}
	held := listTexts{
		"words": `x,"y"`, "marks": "n,o", "pair": "L/R", "scores": "42;-1", "spots": "3:4;-5:6",
		"lines": `["s","t"]`, "cells": `["u","v"]`, "packed": "ff00020201", "maybe": "y,z", "codes": `[{"code":"d"},{"code":"e"}]`,
	}
	empty := listedRow{
		Words: rowWords{}, Marks: rowMarks{}, Scores: rowScores{}, Spots: rowSpots{},
		Lines: rowLines{}, Cells: rowCells{}, Packed: rowPacked{}, Codes: []rowCoded{},
	}
	heldEmpty := listTexts{
		"words": "", "marks": "", "pair": "/", "scores": "", "spots": "", "lines": `[]`, "cells": `[]`, "packed": "ff", "codes": `[]`,
	}
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "fm_lists", key: []string{"id"}, columns: listColumns(b)})
		r, err := quarry.New[listedRow](provider, "fm_lists", quarry.ClientKeys())
		require.NoError(t, err)
		members := func(t *testing.T, row listedRow) map[string]json.RawMessage {
			t.Helper()
			body, err := json.Marshal(row)
			require.NoError(t, err)
			var out map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(body, &out))
			return out
		}
		body := func(t *testing.T, v any) []byte {
			t.Helper()
			raw, err := json.Marshal(v)
			require.NoError(t, err)
			return raw
		}
		create := func(t *testing.T, reqs ...*quarry.CreateRequest) {
			t.Helper()
			res, err := r.Create(t.Context(), reqs, quarry.Scope{})
			require.NoError(t, err)
			require.Len(t, res.Created, len(reqs))
		}
		seed := func(t *testing.T, id string) {
			t.Helper()
			row := first
			row.ID = id
			req, err := r.ServerCreate(row)
			require.NoError(t, err)
			create(t, req)
		}
		update := func(t *testing.T, p *patch.ParsedPatch, id string) {
			t.Helper()
			res, err := r.Update(t.Context(), p, quarry.ByID(id), quarry.Scope{})
			require.NoError(t, err)
			require.Len(t, res.Changed, 1)
		}
		// document is row's fields as a JSON Patch replacing each.
		document := func(t *testing.T, row listedRow) []byte {
			t.Helper()
			fields := members(t, row)
			delete(fields, "id")
			var ops []map[string]any
			for _, name := range slices.Sorted(maps.Keys(fields)) {
				ops = append(ops, map[string]any{"op": "replace", "path": "/" + name, "value": fields[name]})
			}
			raw := body(t, ops)
			return raw
		}
		merge := func(t *testing.T, row listedRow) []byte {
			t.Helper()
			fields := members(t, row)
			delete(fields, "id")
			raw := body(t, fields)
			return raw
		}
		// Each writes row, whose key it holds.
		verbs := []struct {
			name  string
			write func(t *testing.T, row listedRow)
		}{
			{"a create", func(t *testing.T, row listedRow) {
				req, err := r.ParseCreate(body(t, row))
				require.NoError(t, err)
				create(t, req)
			}},
			{"a server's create", func(t *testing.T, row listedRow) {
				req, err := r.ServerCreate(row)
				require.NoError(t, err)
				create(t, req)
			}},
			{"a batch create", func(t *testing.T, row listedRow) {
				other := first
				other.ID = row.ID + " beside"
				create(t, batch(t, r, string(body(t, []listedRow{other, row})))...)
			}},
			{"a merge patch", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				p, err := r.ParseMergePatch(merge(t, row))
				require.NoError(t, err)
				update(t, p, row.ID)
			}},
			{"a JSON Patch", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				p, err := r.ParsePatch(document(t, row))
				require.NoError(t, err)
				update(t, p, row.ID)
			}},
			{"a typed patch", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				p, err := r.ServerMergePatchMap(map[string]any{
					"words": row.Words, "marks": row.Marks, "pair": row.Pair, "scores": row.Scores, "spots": row.Spots,
					"lines": row.Lines, "cells": row.Cells, "packed": row.Packed, "maybe": row.Maybe, "codes": row.Codes,
				})
				require.NoError(t, err)
				update(t, p, row.ID)
			}},
			{"a batch update", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				seed(t, row.ID+" beside")
				p, err := r.ParsePatch(document(t, row))
				require.NoError(t, err)
				beside, err := r.ParseMergePatch([]byte(`{"pair":["only","this"]}`))
				require.NoError(t, err)
				_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{
					{Key: quarry.Key{row.ID}, Patch: p}, {Key: quarry.Key{row.ID + " beside"}, Patch: beside},
				}, quarry.Scope{})
				require.NoError(t, err)
			}},
			{"an upsert", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				req, err := r.ParseCreate(body(t, row))
				require.NoError(t, err)
				res, err := r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
				require.NoError(t, err)
				require.Len(t, res.Updated, 1)
			}},
			{"a replace", func(t *testing.T, row listedRow) {
				seed(t, row.ID)
				req, err := r.ParseReplace(body(t, row))
				require.NoError(t, err)
				_, err = r.Replace(t.Context(), req, quarry.Key{row.ID}, quarry.Scope{})
				require.NoError(t, err)
			}},
		}
		for _, v := range verbs {
			for _, tc := range []struct {
				name string
				row  listedRow
				held listTexts
			}{
				{"elements", second, held},
				{"no elements", empty, heldEmpty},
			} {
				t.Run(v.name+" of "+tc.name, func(t *testing.T) {
					row := tc.row
					row.ID = v.name + " of " + tc.name
					v.write(t, row)
					got := listTextsOf(t, b, db, row.ID)
					for _, name := range []string{"lines", "cells", "codes"} {
						assert.JSONEq(t, tc.held[name], got[name], name)
						got[name] = tc.held[name]
					}
					assert.Equal(t, tc.held, got)
					read, err := r.Get(t.Context(), nil, quarry.Key{row.ID}, quarry.Scope{})
					require.NoError(t, err)
					assert.Equal(t, row, read.Item)
				})
			}
		}
		t.Run("null clears to the empty list the type writes", func(t *testing.T) {
			seed(t, "cleared")
			p, err := r.ParseMergePatch([]byte(`{"words":null,"marks":null,"scores":null,"maybe":null}`))
			require.NoError(t, err)
			update(t, p, "cleared")
			got := listTextsOf(t, b, db, "cleared")
			for _, name := range []string{"words", "marks", "scores"} {
				text, present := got[name]
				assert.True(t, present, "%s holds no NULL", name)
				assert.Empty(t, text, name)
			}
			assert.NotContains(t, got, "maybe", "a nullable list clears to NULL")
		})
		t.Run("an append to a list the patch replaces", func(t *testing.T) {
			seed(t, "appended")
			p, err := r.ParsePatch([]byte(`[{"op":"replace","path":"/words","value":["a"]},{"op":"array_append","path":"/words","value":"b"},` +
				`{"op":"remove","path":"/marks"},{"op":"array_append","path":"/marks","value":"m"}]`))
			require.NoError(t, err)
			update(t, p, "appended")
			got := listTextsOf(t, b, db, "appended")
			assert.Equal(t, "a,b", got["words"])
			assert.Equal(t, "m", got["marks"])
		})
	})
}

// storedLists is a row of fm_stored_lists, the columns of a list type that
// writes itself which hold its elements all the same: a native array and
// one declared JSON.
type storedLists[L any] struct {
	ID    string `json:"id"    db:"id"    quarry:"filter"`
	Items L      `json:"items" db:"items" quarry:"filter,facet,patch"`
	Maybe *L     `json:"maybe" db:"maybe" quarry:"patch"`
	Doc   L      `json:"doc"   db:"doc"   quarry:"filter,patch"`
}

// rowLiteral is a list that writes and reads PostgreSQL's array literal, as
// lib/pq's StringArray does.
type rowLiteral []string

func (l rowLiteral) Value() (driver.Value, error) {
	if l == nil {
		return nil, nil
	}
	parts := make([]string, len(l))
	for i, s := range l {
		parts[i] = strconv.Quote(s)
	}
	text := "{" + strings.Join(parts, ",") + "}"
	return text, nil
}

func (l *rowLiteral) Scan(src any) error {
	if src == nil {
		*l = nil
		return nil
	}
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	elements, ok := strings.CutPrefix(text, "{")
	if !ok {
		err = fmt.Errorf("an array literal, not %q", text)
		return err
	}
	*l = rowLiteral{}
	for _, part := range split(strings.TrimSuffix(elements, "}"), ",") {
		*l = append(*l, strings.Trim(part, `"`))
	}
	return nil
}

// rowJoined writes itself and leaves reading to the driver.
type rowJoined []string

func (j rowJoined) Value() (driver.Value, error) {
	text := strings.Join(j, ",")
	return text, nil
}

// A native array holds the elements of a list type that writes itself, and
// so does a column declared JSON, as each holds any other list's: every
// write stores them, an append writes one, and a filter or a facet reads
// them.
func listValuersLeaveElementsToTheColumn(t *testing.T, engine Engine) {
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		declared := []quarry.Option{quarry.ColumnType("items", core.SQLTextArray), quarry.ColumnType("maybe", core.SQLTextArray)}
		t.Run("a type that writes the array literal", func(t *testing.T) {
			listElementsStay[rowLiteral](t, b, declared...)
		})
		t.Run("a type that writes other text", func(t *testing.T) {
			listElementsStay[rowWords](t, b, declared...)
		})
		t.Run("a type that only writes itself", func(t *testing.T) {
			listElementsStay[rowJoined](t, b, declared...)
		})
		t.Run("an array its elements' type implies", func(t *testing.T) { listOfIntervalsStays(t, b) })
		if b.engine == SQLite {
			return // it has no native array to find one of undeclared
		}
		t.Run("an array the catalog alone declares, of a type that writes the array literal", func(t *testing.T) {
			listElementsStay[rowLiteral](t, b)
		})
		t.Run("an array the catalog alone declares, of a type that writes other text", func(t *testing.T) {
			listElementsStay[rowWords](t, b)
		})
		t.Run("an array the catalog alone declares, of a type that only writes itself", func(t *testing.T) {
			listElementsStay[rowJoined](t, b)
		})
	})
}

// listElementsStay holds a resource of storedLists[L] with opts to columns
// that hold L's elements.
func listElementsStay[L ~[]string](t *testing.T, b sqlBackend, opts ...quarry.Option) {
	provider, db := b.open(t)
	b.create(t, db, sqlTable{name: "fm_stored_lists", key: []string{"id"}, columns: []sqlColumn{
		column[string]("id").required(), column[[]string]("items"), column[[]string]("maybe"), column[map[string]any]("doc"),
	}})
	opts = append(opts, quarry.ClientKeys(), quarry.ColumnType("doc", core.SQLJSONB), quarry.CustomizeSchemas(func(s quarry.Schemas) error {
		err := s.Patch.AddPath("/items/*", &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpAdd}, DataType: core.FieldTypeAny})
		return err
	}))
	r, err := quarry.New[storedLists[L]](provider, "fm_stored_lists", opts...)
	require.NoError(t, err)
	holds := func(t *testing.T, step string, want ...string) {
		t.Helper()
		read := []string{"CAST(items AS TEXT)", "CAST(doc AS TEXT)"}
		if b.postgresFamily() {
			read[0] = "array_to_json(items)::text"
		}
		var items, doc string
		require.NoError(t, db.QueryRowContext(t.Context(), "SELECT "+strings.Join(read, ", ")+" FROM fm_stored_lists WHERE id = 'a'").Scan(&items, &doc))
		elements, err := json.Marshal(append([]string{}, want...))
		require.NoError(t, err)
		assert.JSONEq(t, string(elements), items, step)
		assert.JSONEq(t, string(elements), doc, step)
		got, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err, step)
		assert.Equal(t, append([]string{}, want...), append([]string{}, got.Item.Items...), step)
		assert.Equal(t, append([]string{}, want...), append([]string{}, got.Item.Doc...), step)
	}
	create := func(t *testing.T, list string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), "DELETE FROM fm_stored_lists")
		require.NoError(t, err)
		req, err := r.ParseCreate([]byte(`{"id":"a","items":` + list + `,"doc":` + list + `}`))
		require.NoError(t, err)
		_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
		require.NoError(t, err)
	}
	update := func(t *testing.T, p *patch.ParsedPatch, err error) int {
		t.Helper()
		require.NoError(t, err)
		res, err := r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{}, quarry.SkipUnchanged())
		require.NoError(t, err)
		changed := len(res.Changed)
		return changed
	}
	create(t, `["x","b c"]`)
	holds(t, "a create", "x", "b c")
	p, err := r.ParseMergePatch([]byte(`{"items":["x","z"],"doc":["x","z"]}`))
	assert.Equal(t, 1, update(t, p, err))
	holds(t, "a merge patch", "x", "z")
	p, err = r.ParsePatch([]byte(`[{"op":"replace","path":"/items","value":["x","z"]},{"op":"replace","path":"/doc","value":["x","z"]}]`))
	assert.Zero(t, update(t, p, err), "the row holds it")
	p, err = r.ParsePatch([]byte(`[{"op":"array_append","path":"/items","value":"w"},{"op":"add","path":"/items/-","value":"y"},{"op":"replace","path":"/doc","value":["x","z","w","y"]}]`))
	assert.Equal(t, 1, update(t, p, err))
	holds(t, "an append", "x", "z", "w", "y")
	for _, tc := range []struct {
		filter string
		rows   int
	}{
		{`{"items":{"$contains":["x","w"]}}`, 1},
		{`{"items":{"$contains":["v"]}}`, 0},
		{`{"items":{"$some":{"$eq":"w"}}}`, 1},
		{`{"items":{"$every":{"$in":["w","x","y","z"]}}}`, 1},
		{`{"items":{"$every":{"$in":["x"]}}}`, 0},
		{`{"doc":{"$contains":["x"]}}`, 1},
	} {
		req, err := r.ParseList(url.Values{filter.ParamFilter: {tc.filter}, filter.ParamFacets: {"items"}})
		require.NoError(t, err)
		page, err := r.List(t.Context(), req, quarry.Scope{})
		require.NoError(t, err, tc.filter)
		assert.Len(t, page.Items, tc.rows, tc.filter)
		assert.Len(t, page.Facets["items"], 4*tc.rows, tc.filter)
	}
	p, err = r.ParseMergePatch([]byte(`{"maybe":["m"]}`))
	assert.Equal(t, 1, update(t, p, err), "a nullable list holds NULL")
	got, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, &L{"m"}, got.Item.Maybe)
	p, err = r.ParseMergePatch([]byte(`{"maybe":null}`))
	assert.Equal(t, 1, update(t, p, err))
	got, err = r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
	require.NoError(t, err)
	assert.Nil(t, got.Item.Maybe)
	p, err = r.ParseMergePatch([]byte(`{"items":null,"doc":null}`))
	assert.Equal(t, 1, update(t, p, err))
	holds(t, "a clear")
	create(t, `[]`)
	holds(t, "a create of no elements")
	create(t, `null`)
	holds(t, "a create of null")

	// Several rows of one statement, each its own elements.
	var rows []*quarry.CreateRequest
	for _, body := range []string{
		`{"id":"b","items":["1","2"],"maybe":["1"],"doc":[]}`,
		`{"id":"c","items":[],"maybe":null,"doc":[]}`,
		`{"id":"d","items":["3"],"maybe":["2","3"],"doc":[]}`,
	} {
		req, err := r.ParseCreate([]byte(body))
		require.NoError(t, err)
		rows = append(rows, req)
	}
	_, err = r.Create(t.Context(), rows, quarry.Scope{})
	require.NoError(t, err)
	listed := func(t *testing.T) string {
		t.Helper()
		req, err := r.ParseList(url.Values{filter.ParamFilter: {`{"id":{"$in":["b","c","d"]}}`}})
		require.NoError(t, err)
		page, err := r.List(t.Context(), req, quarry.Scope{})
		require.NoError(t, err)
		var held []string
		for _, row := range page.Items {
			maybe := "null"
			if row.Maybe != nil {
				maybe = strings.Join(*row.Maybe, ",")
			}
			held = append(held, row.ID+" "+strings.Join(row.Items, ",")+" "+maybe)
		}
		slices.Sort(held)
		text := strings.Join(held, "; ")
		return text
	}
	assert.Equal(t, "b 1,2 1; c  null; d 3 2,3", listed(t), "a batch of creates")
	p, err = r.ParseMergePatch([]byte(`{"items":["4"],"maybe":null}`))
	require.NoError(t, err)
	beside, err := r.ParseMergePatch([]byte(`{"items":["5","6"],"maybe":["7"]}`))
	require.NoError(t, err)
	_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"b"}, Patch: p}, {Key: quarry.Key{"c"}, Patch: beside}}, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, "b 4 null; c 5,6 7; d 3 2,3", listed(t), "a batch of updates")
	req, err := r.ParseCreate([]byte(`{"id":"d","items":["8","9"],"maybe":["8"],"doc":[]}`))
	require.NoError(t, err)
	_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
	require.NoError(t, err)
	assert.Equal(t, "b 4 null; c 5,6 7; d 8,9 8", listed(t), "an upsert")
}

// waitedRow is a row of fm_waits.
type waitedRow struct {
	ID    string   `json:"id"    db:"id"    quarry:"filter"`
	Waits rowWaits `json:"waits" db:"waits" quarry:"patch"`
}

// rowWaits is a list that writes itself of a type whose arrays are native
// undeclared (core.ImpliedSQLType).
type rowWaits []core.Interval

func (w rowWaits) Value() (driver.Value, error) {
	text := fmt.Sprint([]core.Interval(w))
	return text, nil
}

func (w *rowWaits) Scan(src any) error {
	err := fmt.Errorf("the column holds intervals, not %T", src)
	return err
}

// listOfIntervalsStays holds a list of intervals that writes itself to an
// array of them.
func listOfIntervalsStays(t *testing.T, b sqlBackend) {
	provider, db := b.open(t)
	b.create(t, db, sqlTable{name: "fm_waits", key: []string{"id"}, columns: []sqlColumn{column[string]("id").required(), column[[]core.Interval]("waits")}})
	r, err := quarry.New[waitedRow](provider, "fm_waits", quarry.ClientKeys())
	require.NoError(t, err)
	req, err := r.ParseCreate([]byte(`{"id":"a","waits":["P1D"]}`))
	require.NoError(t, err)
	created, err := r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
	require.NoError(t, err)
	assert.Equal(t, rowWaits{{Days: 1}}, created.Created[0].Waits)
	for _, tc := range []struct {
		body string
		want rowWaits
	}{
		{`[{"op":"array_append","path":"/waits","value":"P2M"}]`, rowWaits{{Days: 1}, {Months: 2}}},
		{`[{"op":"replace","path":"/waits","value":["P3D"]}]`, rowWaits{{Days: 3}}},
		{`[{"op":"remove","path":"/waits"}]`, rowWaits{}},
	} {
		p, err := r.ParsePatch([]byte(tc.body))
		require.NoError(t, err)
		_, err = r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{})
		require.NoError(t, err, tc.body)
		read, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
		require.NoError(t, err)
		assert.Equal(t, tc.want, read.Item.Waits, tc.body)
	}
}

// spelledRow is a row of fm_spelled, a list and a map that write themselves
// as text that is no JSON.
type spelledRow struct {
	ID    string   `json:"id"    db:"id"    quarry:"filter"`
	Words rowWords `json:"words" db:"words" quarry:"filter,facet,patch"`
	Pairs rowPairs `json:"pairs" db:"pairs" quarry:"filter,patch"`
	Lines rowLines `json:"lines" db:"lines" quarry:"filter,facet,patch"`
}

// rowPairs is a map that writes its column as text.
type rowPairs map[string]string

func (p rowPairs) Value() (driver.Value, error) {
	parts := make([]string, 0, len(p))
	for _, name := range slices.Sorted(maps.Keys(p)) {
		parts = append(parts, name+"="+p[name])
	}
	text := strings.Join(parts, ";")
	return text, nil
}

func (p *rowPairs) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil {
		return err
	}
	*p = rowPairs{}
	for _, part := range split(text, ";") {
		name, value, _ := strings.Cut(part, "=")
		(*p)[name] = value
	}
	return nil
}

// An operation on an element of a list that writes itself, as one on a
// member of a map that does, would be the database's on the text the
// column holds, JSON or not: it is refused before any statement, an append
// when the update is composed and an operation below the map when the patch
// parses, and the row is as it was. So is a filter or a facet that reads
// the elements or the members: the list's when the list is compiled, the
// map's when the filter parses, on SQLite too, which would read the JSON a
// type writes as an array (Valuers_FiltersOnMembersOnlyAsJSON).
func valuersElementsAreTheColumnsText(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "fm_spelled", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[string]("words"), column[string]("pairs"), column[string]("lines"),
		}})
		r, err := quarry.New[spelledRow](provider, "fm_spelled", quarry.ClientKeys(), quarry.CustomizeSchemas(func(s quarry.Schemas) error {
			for _, column := range []string{"words", "pairs"} {
				path := core.FormatPointer(column, "*")
				err := s.Patch.AddPath(path, &patch.PathSchema{AllowedOps: []patch.PatchOp{patch.PatchOpAdd}, DataType: core.FieldTypeAny, SQLColumn: column})
				if err != nil {
					return err
				}
			}
			return nil
		}))
		require.NoError(t, err)
		seeded := spelledRow{ID: "a", Words: rowWords{"x", "y"}, Pairs: rowPairs{"k": "v"}, Lines: rowLines{"x", "y"}}
		req, err := r.ServerCreate(seeded)
		require.NoError(t, err)
		_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{})
		require.NoError(t, err)
		for _, tc := range []struct {
			body string
			// parses marks an operation the parse takes, refused once the
			// update is composed against the catalog.
			parses bool
		}{
			{`[{"op":"array_append","path":"/words","value":"z"}]`, true},
			{`[{"op":"add","path":"/words/-","value":"z"}]`, true},
			{`[{"op":"array_append","path":"/lines","value":"z"}]`, true},
			{`[{"op":"add","path":"/pairs/z","value":"1"}]`, false},
		} {
			t.Run(tc.body, func(t *testing.T) {
				p, err := r.ParsePatch([]byte(tc.body))
				if tc.parses {
					require.NoError(t, err)
					_, err = r.Update(t.Context(), p, quarry.ByID("a"), quarry.Scope{})
				}
				refusal, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, patch.ECodePatchValueInvalid.String(), refusal.Code)
				assert.Contains(t, refusal.Message, "Value method writes")
				read, err := r.Get(t.Context(), nil, quarry.Key{"a"}, quarry.Scope{})
				require.NoError(t, err)
				assert.Equal(t, seeded, read.Item)
			})
		}
		for _, tc := range []struct {
			query url.Values
			code  core.Code
			// parses marks a list's read, which the parse takes, refused
			// once the list is compiled against the catalog.
			parses bool
		}{
			{url.Values{filter.ParamFilter: {`{"words":{"$contains":["x"]}}`}}, filter.ECodeInvalidOperator, true},
			{url.Values{filter.ParamFilter: {`{"words":{"$some":{"$eq":"x"}}}`}}, filter.ECodeInvalidOperator, true},
			{url.Values{filter.ParamFilter: {`{"words":{"$every":{"$eq":"x"}}}`}}, filter.ECodeInvalidOperator, true},
			{url.Values{filter.ParamFilter: {`{"lines":{"$contains":["y"]}}`}}, filter.ECodeInvalidOperator, true},
			{url.Values{filter.ParamFilter: {`{"lines":{"$every":{"$in":["x","y"]}}}`}}, filter.ECodeInvalidOperator, true},
			{url.Values{filter.ParamFilter: {`{"pairs":{"$contains":{"k":"v"}}}`}}, filter.ECodeInvalidOperator, false},
			{url.Values{filter.ParamFacets: {"words"}}, filter.ECodeUnknownField, true},
			{url.Values{filter.ParamFacets: {"lines"}}, filter.ECodeUnknownField, true},
		} {
			t.Run(tc.query.Encode(), func(t *testing.T) {
				req, err := r.ParseList(tc.query)
				if tc.parses {
					require.NoError(t, err)
					_, err = r.List(t.Context(), req, quarry.Scope{})
				}
				refusal, ok := errors.AsType[*core.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, tc.code.String(), refusal.Code)
				assert.Contains(t, refusal.Message, "Value method writes")
			})
		}
	})
}

// pricedRow is a row of fm_priced, whose array columns hold types that write
// themselves and that quarry types as documents: a list of decimals, and a
// struct.
type pricedRow struct {
	ID     string    `json:"id"     db:"id"     quarry:"filter"`
	Prices rowPrices `json:"prices" db:"prices" quarry:"patch"`
	Codes  rowCodes  `json:"codes"  db:"codes"  quarry:"patch" patch_ops:"replace"`
}

// rowPrices is a list that writes itself as PostgreSQL's array literal.
type rowPrices []decimal.Decimal

func (p rowPrices) Value() (driver.Value, error) {
	texts := make([]string, len(p))
	for i, price := range p {
		texts[i] = price.String()
	}
	text := "{" + strings.Join(texts, ",") + "}"
	return text, nil
}

// Scan reads the literal, and leaves the list empty for the binary form
// pgx's other modes hand a scanner.
func (p *rowPrices) Scan(src any) error {
	*p = rowPrices{}
	text, err := scannedText(src)
	if err != nil || !strings.HasPrefix(text, "{") {
		return err
	}
	for _, element := range split(strings.Trim(text, "{}"), ",") {
		price, err := decimal.NewFromString(element)
		if err != nil {
			return err
		}
		*p = append(*p, price)
	}
	return nil
}

// rowCodes is a struct that writes itself as an array literal, and is the
// words of one text in JSON.
type rowCodes struct{ held rowLiteral }

func (c rowCodes) MarshalText() ([]byte, error) {
	text := []byte(strings.Join(c.held, " "))
	return text, nil
}

func (c *rowCodes) UnmarshalText(text []byte) error {
	c.held = strings.Fields(string(text))
	return nil
}

func (c rowCodes) Value() (driver.Value, error) {
	value, err := c.held.Value()
	return value, err
}

func (c *rowCodes) Scan(src any) error {
	text, err := scannedText(src)
	if err != nil || !strings.HasPrefix(text, "{") {
		return err
	}
	err = c.held.Scan(src)
	return err
}

// An array column takes the text of a type that writes itself and whose
// elements quarry does not type one by one, whole and cut to no length.
func valuersWriteArrayLiterals(t *testing.T, engine Engine) {
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		b.create(t, db, sqlTable{name: "fm_priced", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(),
			column[string]("prices").holding(Postgres, "NUMERIC(8,2)[]").holding(Cockroach, "NUMERIC(8,2)[]"),
			column[string]("codes").holding(Postgres, "CHAR(3)[]").holding(Cockroach, "CHAR(3)[]"),
		}})
		r, err := quarry.New[pricedRow](provider, "fm_priced", quarry.ClientKeys())
		require.NoError(t, err)
		holds := func(t *testing.T, step, id, prices, codes string) {
			t.Helper()
			var heldPrices, heldCodes string
			err := db.QueryRowContext(t.Context(), "SELECT CAST(prices AS TEXT), CAST(codes AS TEXT) FROM fm_priced WHERE id = "+b.dialect.Placeholder(1), id).Scan(&heldPrices, &heldCodes)
			require.NoError(t, err, step)
			assert.Equal(t, prices, heldPrices, step)
			assert.Equal(t, codes, strings.ReplaceAll(heldCodes, `"`, ""), step)
			got, err := r.Get(t.Context(), nil, quarry.Key{id}, quarry.Scope{})
			require.NoError(t, err, step)
			mode := b.variant.QueryExecMode
			readsText := b.engine == SQLite || mode == "exec" || mode == "simple_protocol"
			if readsText {
				read, err := got.Item.Prices.Value()
				require.NoError(t, err, step)
				assert.Equal(t, prices, read, step)
			}
		}
		var rows []*quarry.CreateRequest
		for _, body := range []string{
			`{"id":"a","prices":["1.75","22.25"],"codes":"abc xyz"}`,
			`{"id":"b","prices":[],"codes":""}`,
		} {
			req, err := r.ParseCreate([]byte(body))
			require.NoError(t, err)
			rows = append(rows, req)
		}
		_, err = r.Create(t.Context(), rows, quarry.Scope{})
		require.NoError(t, err)
		holds(t, "a create", "a", "{1.75,22.25}", "{abc,xyz}")
		holds(t, "a create of no elements", "b", "{}", "{}")
		p, err := r.ParseMergePatch([]byte(`{"prices":["3.25"]}`))
		require.NoError(t, err)
		_, err = r.Update(t.Context(), p, quarry.ByID("b"), quarry.Scope{})
		require.NoError(t, err)
		holds(t, "an update", "b", "{3.25}", "{}")
		_, err = r.UpdateBatch(t.Context(), []quarry.RowUpdate{{Key: quarry.Key{"a"}, Patch: p}}, quarry.Scope{})
		require.NoError(t, err)
		holds(t, "a batch", "a", "{3.25}", "{abc,xyz}")
		req, err := r.ParseCreate([]byte(`{"id":"b","prices":["1.75","4.75"],"codes":"def"}`))
		require.NoError(t, err)
		_, err = r.Create(t.Context(), []*quarry.CreateRequest{req}, quarry.Scope{}, quarry.OnConflict(quarry.KeyConflict, quarry.MergeExisting()))
		require.NoError(t, err)
		holds(t, "an upsert", "b", "{1.75,4.75}", "{def}")
	})
}
