//go:build unit

package core_test

import (
	"database/sql/driver"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

type writtenPoint struct {
	X int `json:"x"`
}

func (writtenPoint) Value() (driver.Value, error) { return "x", nil }

type writtenTags map[string]string

func (writtenTags) Value() (driver.Value, error) { return "k=v", nil }

type writtenWords []string

func (writtenWords) Value() (driver.Value, error) { return "a,b", nil }

type plainPoint struct {
	X int `json:"x"`
}

// A storage tag written out on a document that writes itself declares its
// column JSON, as a JSON column type does; no other tag, type or column
// declaration does.
func TestFieldType_StorageTagDeclaresJSON(t *testing.T) {
	type row struct {
		ValuerText   writtenPoint  `db:"valuer_text"   storage:"text"`
		ValuerJSON   writtenPoint  `db:"valuer_json"   storage:"json"`
		ValuerJSONB  writtenPoint  `db:"valuer_jsonb"  storage:"jsonb"`
		MapText      writtenTags   `db:"map_text"      storage:"text"`
		PointerText  *writtenPoint `db:"pointer_text"  storage:"text"`
		Untagged     writtenPoint  `db:"untagged"`
		Scalar       writtenPoint  `db:"scalar"        storage:"scalar:string"`
		List         writtenWords  `db:"list"`
		PlainText    plainPoint    `db:"plain_text"    storage:"text"`
		DeclaredText writtenPoint  `db:"declared_text" storage:"json"`
		Declared     writtenPoint  `db:"declared"`
	}
	fields, err := core.StructFieldsOf(reflect.TypeFor[row](), "json", "db")
	require.NoError(t, err)
	g := core.NewSchemaGenerator(core.WithColumnTypes(map[string]core.SQLType{"declared_text": core.SQLJSON, "declared": core.SQLJSONB}))
	want := map[string]core.SQLType{
		"valuer_text": core.SQLJSON, "valuer_json": core.SQLJSON, "valuer_jsonb": core.SQLJSONB, "map_text": core.SQLJSON, "pointer_text": core.SQLJSON,
		"untagged": "", "scalar": "", "list": "", "plain_text": "", "declared_text": core.SQLJSON, "declared": core.SQLJSONB,
	}
	for f := range fields.Fields() {
		column, ok, err := g.FieldColumn(f)
		require.NoError(t, err)
		require.True(t, ok)
		info, err := g.FieldType(f)
		require.NoError(t, err, column)
		assert.Equal(t, want[column], info.SQLType, column)
		assert.Equal(t, want[column] == "" && info.Valuer, info.WritesItself(), column)
	}
}

// A storage tag naming another JSON storage than the column's declared JSON
// type is refused, storage:"text" on a column declared json among them.
func TestFieldType_StorageTagConflictsWithDeclaredJSON(t *testing.T) {
	type row struct {
		Point writtenPoint `db:"point" storage:"text"`
	}
	fields, err := core.StructFieldsOf(reflect.TypeFor[row](), "json", "db")
	require.NoError(t, err)
	g := core.NewSchemaGenerator(core.WithColumnTypes(map[string]core.SQLType{"point": core.SQLJSON}))
	for f := range fields.Fields() {
		_, err = g.FieldType(f)
		assert.EqualError(t, err, `storage "text" conflicts with declared column type "json"`)
	}
}
