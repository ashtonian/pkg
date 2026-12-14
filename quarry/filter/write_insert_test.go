//go:build unit

package filter_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlwrite"
)

// insertDialects are the dialects that insert a bound document, CockroachDB's
// typed by catalog.
func insertDialects(t *testing.T, catalog core.Catalog) []sqlwrite.Dialect {
	t.Helper()
	cockroach, err := sqlwrite.Of(filter.CockroachDialect{}.WithCatalog(catalog))
	require.NoError(t, err)
	dialects := []sqlwrite.Dialect{filter.PostgresDialect{}, cockroach}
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
					columns: []string{"id", "blob"}, types: []core.TypeInfo{text, document},
					rows: [][]any{{"a", []byte{1}}},
					want: "insert row 0: column blob: a document's stored bytes are no JSON text, which a create's document cannot carry",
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
// elements' texts; bytes as bytea's hex text; NULL as null.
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
	for _, d := range insertDialects(t, catalog) {
		t.Run(d.Name(), func(t *testing.T) {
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
			assert.JSONEq(t, `[{"doc":{"a":1},"raw":{"b":2},"tags":["x","y"],"scores":["1","2"],"blob":"\\x0001","note":null}]`, doc)
		})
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
