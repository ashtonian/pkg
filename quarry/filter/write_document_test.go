//go:build unit

package filter_test

import (
	"database/sql/driver"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlwrite"
)

// heldCatalog declares a column of every type a document or an array is held
// in.
func heldCatalog() core.Catalog {
	catalog := core.Catalog{"docs": {
		"jsonb":        {Type: "jsonb", Base: "jsonb"},
		"jsonb_domain": {Type: "held", Domain: true, Base: "jsonb"},
		"json":         {Type: "json", Base: "json"},
		"json_domain":  {Type: "held", Domain: true, Base: "json"},
		"text":         {Type: "text", Base: "text"},
		"text_domain":  {Type: "held", Domain: true, Base: "character varying"},
		"short":        {Type: "character varying", Base: "character varying"},
		"padded":       {Type: "character", Base: "character"},
		"folded":       {Type: "citext", Base: "citext"},
		"bytes":        {Type: "bytea", Base: "bytea"},
		"tags":         {Type: "text[]", Base: "text[]"},
	}}
	return catalog
}

// catalogDialects are the dialects of PostgreSQL's family holding catalog.
func catalogDialects(t *testing.T, catalog core.Catalog) []sqlwrite.Dialect {
	t.Helper()
	var dialects []sqlwrite.Dialect
	for _, d := range []filter.Dialect{filter.PostgresDialect{}, filter.CockroachDialect{}} {
		typed, err := sqlwrite.Of(d.WithCatalog(catalog))
		require.NoError(t, err)
		dialects = append(dialects, typed)
	}
	return dialects
}

// A document built over the stored one is assigned in its column's type, and
// as it is where no catalog declares the column or the column is an array.
func TestAssignedDocument_TakesTheColumnsType(t *testing.T) {
	document := core.TypeInfo{Type: core.FieldTypeObject}
	array := core.TypeInfo{Type: core.FieldTypeArray, Elem: core.FieldTypeString}
	for _, d := range catalogDialects(t, heldCatalog()) {
		for _, tt := range []struct {
			column, want string
			kind         core.TypeInfo
		}{
			{"jsonb", "(doc)", document},
			{"jsonb_domain", "(doc)", document},
			{"json", "(doc)::json", document},
			{"json_domain", "(doc)::json", document},
			{"text", "(doc)::text", document},
			{"text_domain", "(doc)::text", document},
			{"short", "(doc)::text", document},
			{"padded", "(doc)::text", document},
			{"folded", "(doc)::citext", document},
			{"tags", "(doc)", array},
			{"absent", "(doc)", document},
		} {
			t.Run(d.Name()+", "+tt.column, func(t *testing.T) {
				assert.Equal(t, tt.want, d.AssignedDocument("docs", tt.column, "(doc)", tt.kind))
				assert.Equal(t, "(doc)", d.AssignedDocument("", tt.column, "(doc)", tt.kind), "a table no catalog names")
			})
		}
	}
	for _, d := range []sqlwrite.Dialect{filter.PostgresDialect{}, filter.CockroachDialect{}} {
		assert.Equal(t, "(doc)", d.AssignedDocument("docs", "text", "(doc)", document), "%s without a catalog", d.Name())
	}
}

type byteText []byte

func (b byteText) Value() (driver.Value, error) {
	raw := []byte(b)
	return raw, nil
}

// The text a type writes as bytes is bound as a string for a column that reads
// a document from its text, and left to the driver for any other.
func TestAssignedValue_BindsADocumentsBytesAsText(t *testing.T) {
	written := core.TypeInfo{Type: core.FieldTypeObject, Valuer: true}
	value := byteText(`{"a":1}`)
	for _, d := range catalogDialects(t, heldCatalog()) {
		for _, column := range []string{"jsonb", "jsonb_domain", "json", "json_domain", "text", "text_domain", "short", "padded", "folded"} {
			bound, err := d.AssignedValue("docs", column, value, written)
			require.NoError(t, err)
			assert.Equal(t, `{"a":1}`, bound, "%s, column %s", d.Name(), column)
		}
		for _, column := range []string{"bytes", "absent"} {
			bound, err := d.AssignedValue("docs", column, value, written)
			require.NoError(t, err)
			assert.Equal(t, value, bound, "%s, column %s", d.Name(), column)
		}
	}
	bound, err := filter.PostgresDialect{}.AssignedValue("docs", "text", value, written)
	require.NoError(t, err)
	assert.Equal(t, value, bound, "without a catalog")
}

// joinedText is a list that writes its elements as one text.
type joinedText []string

func (j joinedText) Value() (driver.Value, error) {
	text := strings.Join(j, ",")
	return text, nil
}

// A list that writes itself is left to its type but in a native array, which
// takes the elements.
func TestAssignedValue_BindsANativeArraysElements(t *testing.T) {
	list := core.TypeOf(reflect.TypeFor[joinedText]())
	value := joinedText{"a", "b"}
	for _, d := range catalogDialects(t, heldCatalog()) {
		for column, want := range map[string]any{"tags": "{a,b}", "text": value, "absent": value} {
			bound, err := d.AssignedValue("docs", column, value, list)
			require.NoError(t, err)
			assert.Equal(t, want, bound, "%s, column %s", d.Name(), column)
		}
	}
	list.SQLType = core.SQLTextArray
	bound, err := filter.PostgresDialect{}.AssignedValue("docs", "tags", value, list)
	require.NoError(t, err)
	assert.Equal(t, "{a,b}", bound, "declared, without a catalog")
}
