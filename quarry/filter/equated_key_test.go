//go:build unit

package filter

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// CockroachDB compares no CITEXT with a STRING, so a CITEXT key column
// equated with a column of another type reads as a STRING, PostgreSQL's
// citext = text; every other pairing reads as it is. Which applies is the
// catalog's to say, so a text key over a table the catalog lacks is
// refused, and a key that holds no text, or a side no column holds, needs
// no catalog.
func TestCockroachDialect_EquatedKey(t *testing.T) {
	catalog := core.Catalog{
		"labels":       {"id": {Type: "citext", Base: "citext"}},
		"owner_labels": {"label_id": {Type: "text", Base: "text"}},
		"tags":         {"id": {Type: "citext", Base: "citext"}},
		"handles":      {"id": {Type: "ci_handle", Domain: true, Base: "citext"}},
	}
	text := core.TypeInfo{Type: core.FieldTypeString}
	label := core.KeyColumn{Table: "labels", Column: "id", Expr: "l.id"}
	pair := core.KeyColumn{Table: "owner_labels", Column: "label_id", Expr: "j.label_id"}
	tag := core.KeyColumn{Table: "tags", Column: "id", Expr: "t.id"}
	handle := core.KeyColumn{Table: "handles", Column: "id", Expr: "h.id"}
	absent := core.KeyColumn{Table: "absent", Column: "id", Expr: "a.id"}
	bound := core.KeyColumn{Expr: "v.k"}
	typed := CockroachDialect{}.WithCatalog(catalog)
	enum, err := core.NewEnum([]string{"a", "b"})
	require.NoError(t, err)
	tests := []struct {
		name     string
		d        Dialect
		c, other core.KeyColumn
		t        core.TypeInfo
		want     string
	}{
		{"citext against text reads as a STRING", typed, label, pair, text, "(l.id)::STRING"},
		{"text against citext reads as it is", typed, pair, label, text, "j.label_id"},
		{"citext against citext compares case-insensitively", typed, label, tag, text, "l.id"},
		{"a domain over citext is citext", typed, handle, pair, text, "(h.id)::STRING"},
		{"a domain over citext against citext", typed, handle, label, text, "h.id"},
		{"a bound value needs no catalog", CockroachDialect{}, label, bound, text, "l.id"},
		{"an integer key needs no catalog", CockroachDialect{}, label, pair, core.TypeInfo{Type: core.FieldTypeInt}, "l.id"},
		{"an enum key needs no catalog", CockroachDialect{}, label, pair, core.TypeInfo{Type: core.FieldTypeString, Enum: enum}, "l.id"},
		{"PostgreSQL reads it as it is", PostgresDialect{}, label, pair, text, "l.id"},
		{"SQLite reads it as it is", SQLiteDialect{}, label, pair, text, "l.id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.d.EquatedKey(tt.c, tt.other, tt.t)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	refused := []struct {
		name     string
		d        Dialect
		c, other core.KeyColumn
		want     string
	}{
		{"its own table unread", CockroachDialect{}, label, pair, "key column id: table labels: not yet read by a catalog check"},
		{"a citext column's other table unread", typed, label, absent, "key column id: table absent: not yet read by a catalog check"},
		{"a text column's table unread", typed, absent, label, "key column id: table absent: not yet read by a catalog check"},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.d.EquatedKey(tt.c, tt.other, text)
			require.ErrorIs(t, err, core.ErrCatalogUnchecked)
			require.ErrorContains(t, err, tt.want)
		})
	}
}
