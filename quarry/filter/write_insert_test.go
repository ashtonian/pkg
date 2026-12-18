//go:build unit

package filter_test

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlwrite"
)

// insertDialects are the dialects that insert a bound document:
// catalogDialects, and PostgreSQL's without a catalog, which it needs none of.
func insertDialects(t *testing.T, catalog core.Catalog) []sqlwrite.Dialect {
	t.Helper()
	dialects := append(catalogDialects(t, catalog), filter.PostgresDialect{})
	return dialects
}

// An insert's document refuses what it cannot carry, naming the row and the
// column: a row of another width than the columns, bytes (what a Valuer
// stores, core.StorageValue) that are no JSON text for a document, bytes
// for text, an integer no column stores; on CockroachDB, a table its
// catalog lacks, whose columns' types decide how a document is written.
func TestInsertRows_RefusesWhatTheDocumentCannotCarry(t *testing.T) {
	catalog := core.Catalog{"items": {
		"id":   {Type: "text", Base: "text"},
		"blob": {Type: "text", Base: "text"},
		"doc":  {Type: "jsonb", Base: "jsonb"},
		"n":    {Type: "bigint", Base: "bigint"},
	}}
	text := core.TypeInfo{Type: core.FieldTypeString}
	integer := core.TypeInfo{Type: core.FieldTypeInt}
	document := core.TypeInfo{Type: core.FieldTypeObject}
	bind := func(any) string { return "$1" }
	for _, d := range insertDialects(t, catalog) {
		t.Run(d.Name(), func(t *testing.T) {
			for _, tt := range []struct {
				name    string
				table   string
				columns []string
				types   []core.TypeInfo
				rows    [][]any
				want    string
			}{
				{
					name: "a row of another width", table: "items",
					columns: []string{"id", "n"}, types: []core.TypeInfo{text, integer},
					rows: [][]any{{"a", int64(1)}, {"b"}},
					want: "insert row 1 holds 1 values for 2 columns",
				},
				{
					name: "bytes that are no JSON for a document", table: "items",
					columns: []string{"id", "doc"}, types: []core.TypeInfo{text, document},
					rows: [][]any{{"a", []byte{1}}},
					want: "insert row 0: column doc: a document's stored bytes are no JSON text, which a create's document cannot carry",
				},
				{
					name: "bytes for text", table: "items",
					columns: []string{"id", "blob"}, types: []core.TypeInfo{text, text},
					rows: [][]any{{"a", []byte{1}}},
					want: "insert row 0: column blob: expected string, got []uint8",
				},
				{
					name: "an integer no column stores", table: "items",
					columns: []string{"id", "n"}, types: []core.TypeInfo{text, integer},
					rows: [][]any{{"a", uint64(math.MaxUint64)}},
					want: "insert row 0: column n: " + core.ErrIntegerBeyondStorage.Error() + ": 18446744073709551615",
				},
			} {
				t.Run(tt.name, func(t *testing.T) {
					_, err := d.InsertRows(tt.table, tt.columns, tt.types, tt.rows, nil, bind)
					require.Error(t, err)
					assert.ErrorContains(t, err, tt.want)
				})
			}
		})
	}
	t.Run("text of no encoding for a column of text", func(t *testing.T) {
		for _, d := range catalogDialects(t, catalog) {
			for _, stored := range []any{"\xff", []byte{0xff}} {
				_, err := d.InsertRows("items", []string{"id", "blob"}, []core.TypeInfo{text, document}, [][]any{{"a", stored}}, nil, bind)
				require.Error(t, err, d.Name())
				assert.EqualError(t, err, "insert row 0: column blob: a document's stored text is not valid UTF-8, which no column of text holds", d.Name())
			}
		}
	})
	t.Run("a table CockroachDB's catalog lacks", func(t *testing.T) {
		d, err := sqlwrite.Of(filter.CockroachDialect{}.WithCatalog(catalog))
		require.NoError(t, err)
		_, err = d.InsertRows("absent", []string{"id"}, []core.TypeInfo{text}, [][]any{{"a"}}, nil, bind)
		require.ErrorIs(t, err, core.ErrCatalogUnchecked)
		assert.ErrorContains(t, err, "column id: ")
	})
}

// An insert's document holds each storage form (core.StorageValue) as the
// column's input reads it: a document's JSON text, whether a string or
// bytes, as the document itself; a native array's JSON text as its
// elements' texts; bytes as bytea's hex text; NULL as null. A dialect that
// knows the jsonb columns carries their documents apart from the record.
func TestInsertRows_WritesEachStorageForm(t *testing.T) {
	catalog := core.Catalog{"docs": {
		"doc":    {Type: "jsonb", Base: "jsonb"},
		"raw":    {Type: "jsonb", Base: "jsonb"},
		"tags":   {Type: "text[]", Base: "text[]"},
		"scores": {Type: "bigint[]", Base: "bigint[]"},
		"blob":   {Type: "bytea", Base: "bytea"},
		"note":   {Type: "text", Base: "text"},
	}}
	columns := []string{"doc", "raw", "tags", "scores", "blob", "note"}
	types := []core.TypeInfo{
		{Type: core.FieldTypeObject},
		{Type: core.FieldTypeJSON},
		{Type: core.FieldTypeArray, Elem: core.FieldTypeString},
		{Type: core.FieldTypeArray, Elem: core.FieldTypeInt},
		{Type: core.FieldTypeAny},
		{Type: core.FieldTypeString},
	}
	rows := [][]any{{`{"a":1}`, []byte(`{"b":2}`), `["x","y"]`, `[1,2]`, []byte{0, 1}, nil}}
	insert := func(t *testing.T, d sqlwrite.Dialect) string {
		t.Helper()
		var bound []any
		bind := func(v any) string {
			bound = append(bound, v)
			return "$1"
		}
		_, err := d.InsertRows("docs", columns, types, rows, nil, bind)
		require.NoError(t, err)
		require.Len(t, bound, 1)
		doc, ok := bound[0].(string)
		require.True(t, ok, "the rows bind as one document")
		return doc
	}
	for _, d := range catalogDialects(t, catalog) {
		assert.JSONEq(t, `[[{"tags":["x","y"],"scores":["1","2"],"blob":"\\x0001","note":null},{"doc":{"a":1},"raw":{"b":2}}]]`, insert(t, d), d.Name())
	}
	untyped := insert(t, filter.PostgresDialect{})
	assert.JSONEq(t, `[{"doc":{"a":1},"raw":{"b":2},"tags":["x","y"],"scores":["1","2"],"blob":"\\x0001","note":null}]`, untyped, "without a catalog")
}

// A column the catalog declares JSON is read from the insert's document with
// ->, which keeps a JSON string a string, where CockroachDB would read a
// record's string as the text of a document. A JSON null there is SQL NULL,
// left out, unless the resource declares the column JSON.
func TestInsertRows_ReadsEachJSONColumnAsItsDocument(t *testing.T) {
	catalog := core.Catalog{"docs": {
		"doc":  {Type: "jsonb", Base: "jsonb"},
		"decl": {Type: "jsonb", Base: "jsonb"},
		"held": {Type: "held", Domain: true, Base: "json"},
	}}
	columns := []string{"doc", "decl", "held"}
	types := []core.TypeInfo{{Type: core.FieldTypeJSON}, {Type: core.FieldTypeJSON, SQLType: core.SQLJSONB}, {Type: core.FieldTypeJSON}}
	rows := [][]any{{`"s"`, `"s"`, `"{\"a\":1}"`}, {`null`, `null`, `null`}, {nil, nil, nil}}
	for _, d := range catalogDialects(t, catalog) {
		var doc string
		bind := func(v any) string {
			doc, _ = v.(string)
			return "$1"
		}
		query, err := d.InsertRows("docs", columns, types, rows, nil, bind)
		require.NoError(t, err)
		for _, column := range columns {
			assert.Contains(t, query, "src.doc -> 1 -> '"+column+"'", d.Name())
		}
		assert.JSONEq(t, `[[{},{"doc":"s","decl":"s","held":"{\"a\":1}"}],[{},{"decl":null}],[{},{}]]`, doc, d.Name())
	}
}

// A column of text takes a document's stored text in a JSON string, which
// reads as exactly that text; a PostgreSQL dialect that holds no catalog, or
// one without the column, sends what is JSON as itself.
func TestInsertRows_WritesADocumentsTextToAColumnOfText(t *testing.T) {
	catalog := core.Catalog{"docs": {
		"text":   {Type: "text", Base: "text"},
		"domain": {Type: "held", Domain: true, Base: "character varying"},
		"short":  {Type: "character", Base: "character"},
		"folded": {Type: "citext", Base: "citext"},
	}}
	document := core.TypeInfo{Type: core.FieldTypeObject}
	written := core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}
	declared := core.TypeInfo{Type: core.FieldTypeJSON, SQLType: core.SQLJSON}
	typed := catalogDialects(t, catalog)
	for _, tt := range []struct {
		name   string
		kind   core.TypeInfo
		stored any
		// typed is the member a dialect that knows the column sends, and
		// untyped one without its catalog.
		typed, untyped string
	}{
		{"an object", document, `{"b":1, "a":2}`, `"{\"b\":1, \"a\":2}"`, `{"b":1, "a":2}`},
		{"a string", document, `"q"`, `"\"q\""`, `"q"`},
		{"the JSON null", document, `null`, `null`, `null`},
		{"the JSON null of a column declared JSON", declared, `null`, `"null"`, ``},
		{"NULL", document, nil, `null`, `null`},
		{"a string a type writes itself", written, `"q"`, `"\"q\""`, `"q"`},
		{"a null a type writes itself", written, `null`, `"null"`, `null`},
		{"bytes a type writes itself", written, []byte(`[1]`), `"[1]"`, `[1]`},
		{"text that is no JSON", written, `v1`, `"v1"`, `"v1"`},
		{"a number a type writes itself", written, int64(7), `"7"`, `7`},
		{"a time a type writes itself", written, time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC), `"2026-01-02T03:04:05Z"`, `"2026-01-02T03:04:05Z"`},
		{"an array", core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString}, `["x"]`, `"[\"x\"]"`, `["x"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for column := range catalog["docs"] {
				insert := func(d sqlwrite.Dialect) string {
					var doc string
					bind := func(v any) string {
						doc, _ = v.(string)
						return "$1"
					}
					_, err := d.InsertRows("docs", []string{column}, []core.TypeInfo{tt.kind}, [][]any{{tt.stored}}, nil, bind)
					require.NoError(t, err)
					return doc
				}
				for _, d := range typed {
					assert.Equal(t, `[{"`+column+`":`+tt.typed+`}]`, insert(d), "%s, column %s", d.Name(), column)
				}
				if tt.untyped == "" {
					continue
				}
				for _, catalog := range []core.Catalog{nil, {}, {"docs": {}}} {
					untyped, err := sqlwrite.Of(filter.PostgresDialect{}.WithCatalog(catalog))
					require.NoError(t, err)
					assert.Equal(t, `[{"`+column+`":`+tt.untyped+`}]`, insert(untyped), "column %s of a catalog without it", column)
				}
				assert.Equal(t, `[{"`+column+`":`+tt.untyped+`}]`, insert(filter.PostgresDialect{}), "column %s without a catalog", column)
			}
		})
	}
}

// An array of a type of text is no column of text: its elements are sent as
// an array's.
func TestInsertRows_WritesAnArrayOfText(t *testing.T) {
	for _, base := range []string{"text[]", "character varying[]", "character[]"} {
		catalog := core.Catalog{"docs": {"tags": {Type: base, Base: base}}}
		for _, d := range catalogDialects(t, catalog) {
			var doc string
			bind := func(v any) string {
				doc, _ = v.(string)
				return "$1"
			}
			_, err := d.InsertRows("docs", []string{"tags"}, []core.TypeInfo{{Type: core.FieldTypeArray, Elem: core.FieldTypeString}}, [][]any{{`["x"]`}}, nil, bind)
			require.NoError(t, err)
			assert.JSONEq(t, `[{"tags":["x"]}]`, doc, "%s, %s", d.Name(), base)
		}
	}
}

// An array column takes the text a type writes itself through a cast that
// cuts no element, whatever JSON the text spells, and a list of scalars as
// its elements.
func TestInsertRows_CastsTheTextATypeWritesToAnArray(t *testing.T) {
	written := core.TypeInfo{Type: core.FieldTypeJSON, Valuer: true}
	for _, tt := range []struct {
		base, cast string
	}{
		{"numeric[]", "numeric[]"},
		{"character[]", "text[]"},
		{"bit[]", "bit varying[]"},
	} {
		catalog := core.Catalog{"docs": {"held": {Type: "held_domain", Domain: true, Base: tt.base}}}
		for _, d := range catalogDialects(t, catalog) {
			var doc string
			bind := func(v any) string {
				doc, _ = v.(string)
				return "$1"
			}
			insert := func(kind core.TypeInfo, stored any) string {
				query, err := d.InsertRows("docs", []string{"held"}, []core.TypeInfo{kind}, [][]any{{stored}}, nil, bind)
				require.NoError(t, err)
				return query
			}
			query := insert(written, "{}")
			assert.Equal(t, `[[{},{"held":"{}"}]]`, doc, "%s, %s", d.Name(), tt.base)
			assert.Contains(t, query, "SELECT (src.doc -> 1 ->> 'held')::"+tt.cast+" FROM ", "%s, %s", d.Name(), tt.base)
			insert(core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString, Valuer: true}, `["1"]`)
			assert.JSONEq(t, `[{"held":["1"]}]`, doc, "%s, %s", d.Name(), tt.base)
		}
	}
}

func TestInsertRows_JSONColumnsBindOneParameterAcrossBatchSizes(t *testing.T) {
	const column = "owner's data"
	catalog := core.Catalog{"docs": {
		"id":   {Type: "text", Base: "text"},
		column: {Type: "jsonb", Base: "jsonb"},
	}}
	columns := []string{"id", column}
	types := []core.TypeInfo{
		{Type: core.FieldTypeString},
		{Type: core.FieldTypeJSON, SQLType: core.SQLJSONB},
	}
	rows := [][]any{{"first", "null"}, {"second", nil}, {"third", `"null"`}}
	for _, d := range insertDialects(t, catalog) {
		t.Run(d.Name(), func(t *testing.T) {
			var statement string
			for i := range rows {
				var args []any
				bind := func(v any) string {
					args = append(args, v)
					return "$1"
				}
				query, err := d.InsertRows("docs", columns, types, rows[:i+1], nil, bind)
				require.NoError(t, err)
				require.Len(t, args, 1)
				if i == 0 {
					statement = query
					assert.Contains(t, statement, "'owner''s data'")
				}
				assert.Equal(t, statement, query)
			}
		})
	}
}
