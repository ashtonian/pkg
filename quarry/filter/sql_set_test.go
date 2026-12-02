//go:build unit

package filter

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

var (
	statusField = &FieldSchema{ExternalName: "status", Table: "items", Column: "status", DataType: core.FieldTypeString}
	colorField  = &FieldSchema{ExternalName: "attrs.color", DataType: core.FieldTypeString,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"color"}, Storage: StorageJSONB}}
)

func buildWhere(t *testing.T, d Dialect, root *FilterNode) *SQLResult {
	t.Helper()
	res, err := NewSQLBuilder(&ResourceSchema{Name: "items"}, d).Build(&FilterAST{Root: root})
	require.NoError(t, err)
	return res
}

func notNode(c *FilterNode) *FilterNode {
	node := &FilterNode{Op: OpNot, Children: []*FilterNode{c}}
	return node
}

func members(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = fmt.Sprintf("v%06d", i)
	}
	return out
}

func TestSetsBindOneParameter(t *testing.T) {
	for _, d := range []Dialect{PostgresDialect{}, SQLiteDialect{}} {
		for _, field := range []*FieldSchema{statusField, colorField} {
			for _, op := range []FilterOperator{OpIn, OpNin} {
				t.Run(d.Name()+" "+field.ExternalName+" "+string(op), func(t *testing.T) {
					small := buildWhere(t, d, &FilterNode{Field: field, Op: op, Value: members(1)})
					large := buildWhere(t, d, &FilterNode{Field: field, Op: op, Value: members(100_000)})
					assert.Equal(t, 1, small.ParamCount)
					assert.Equal(t, 1, large.ParamCount)
					assert.Len(t, large.Args, 1)
				})
			}
		}
	}
}

// An array's `$contains` list binds as one set: the statement is the same
// text and one parameter whatever the list's size.
func TestContainsBindsOneSet(t *testing.T) {
	tagsPath := &FieldSchema{ExternalName: "attrs.tags", DataType: core.FieldTypeArray, Elem: core.FieldTypeString,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"tags"}, Storage: StorageJSONB}}
	labels := &FieldSchema{ExternalName: "labels", Table: "items", Column: "labels", DataType: core.FieldTypeArray, Elem: core.FieldTypeString}
	contains := func(f *FieldSchema, n int) *FilterNode {
		contains := &FilterNode{Field: f, Op: OpContains, Value: members(n)}
		return contains
	}
	tests := []struct {
		name string
		d    Dialect
		node func(n int) *FilterNode
	}{
		{"pg path", PostgresDialect{}, func(n int) *FilterNode {
			node := notNode(contains(tagsPath, n))
			return node
		}},
		{"pg path by containment", PostgresDialect{}, func(n int) *FilterNode {
			filterNode := contains(tagsPath, n)
			return filterNode
		}},
		{"pg column", PostgresDialect{}, func(n int) *FilterNode {
			filterNode := contains(labels, n)
			return filterNode
		}},
		{"sqlite path", SQLiteDialect{}, func(n int) *FilterNode {
			filterNode := contains(tagsPath, n)
			return filterNode
		}},
		{"sqlite column", SQLiteDialect{}, func(n int) *FilterNode {
			filterNode := contains(labels, n)
			return filterNode
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			small := buildWhere(t, tt.d, tt.node(2))
			large := buildWhere(t, tt.d, tt.node(100_000))
			assert.Equal(t, small.Where, large.Where)
			assert.Equal(t, 1, large.ParamCount)
			assert.Len(t, large.Args, 1)
		})
	}
}

func TestSetCostIsIndependentOfSize(t *testing.T) {
	cost := func(n int) int {
		cost := NewParsedFilter(&FilterAST{Root: &FilterNode{Field: statusField, Op: OpIn, Value: members(n)}}).EstimatedCost()
		return cost
	}
	assert.Equal(t, cost(1), cost(100_000))
}

func TestSetRendering(t *testing.T) {
	decimalPath := &FieldSchema{ExternalName: "attrs.price", DataType: core.FieldTypeDecimal,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"price"}, Storage: StorageJSONB}}
	boolPath := &FieldSchema{ExternalName: "attrs.on", DataType: core.FieldTypeBool,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"on"}, Storage: StorageJSONB}}
	textColor := &FieldSchema{ExternalName: "attrs.color", DataType: core.FieldTypeString,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"color"}, Storage: StorageText}}
	tagsPath := &FieldSchema{ExternalName: "attrs.tags", DataType: core.FieldTypeArray, Elem: core.FieldTypeString,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"tags"}, Storage: StorageJSONB}}
	noContainment := PostgresDialect{ContainmentMaxValues: -1}
	// A column's set on CockroachDB is typed by the catalog: a STRING
	// column's binds as it is, a CITEXT column's is cast to CITEXT[].
	crdbText := CockroachDialect{}.WithCatalog(core.Catalog{"items": {"status": {Type: "text", Base: "text"}}})
	crdbCitext := CockroachDialect{}.WithCatalog(core.Catalog{"items": {"status": {Type: "citext", Base: "citext"}}})
	tests := []struct {
		name  string
		d     Dialect
		node  *FilterNode
		where string
		args  []any
	}{
		{"pg column", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"a", "b"}},
			`"items"."status" = ANY($1)`, []any{`{a,b}`}},
		{"pg column nin", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpNin, Value: []any{"a"}},
			`"items"."status" <> ALL($1)`, []any{`{a}`}},
		{"pg NULL member makes a miss unknown", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"a", nil}},
			`("items"."status" = ANY($1) OR NULL)`, []any{`{a}`}},
		{"pg NULL member in nin", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpNin, Value: []any{nil, "a"}},
			`("items"."status" <> ALL($1) AND NULL)`, []any{`{a}`}},
		{"pg members array_out quotes", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"NULL", "null", "", "a b", "a,b", "{a}", `say "hi"`, `back\slash`, "Ωmega"}},
			`"items"."status" = ANY($1)`, []any{`{"NULL","null","","a b","a,b","{a}","say \"hi\"","back\\slash",Ωmega}`}},
		{"only NULL members", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpNin, Value: []any{nil}}, "NULL", []any{}},
		{"empty in", PostgresDialect{}, &FilterNode{Field: statusField, Op: OpIn, Value: []any{}}, "1=0", []any{}},
		{"pg path string set by containment", PostgresDialect{}, &FilterNode{Field: colorField, Op: OpIn, Value: []any{"red", "blue"}},
			`"items"."attrs" @> ANY($1::jsonb[])`, []any{`{"{\"color\":\"red\"}","{\"color\":\"blue\"}"}`}},
		{"pg path set beyond the containment bound", PostgresDialect{ContainmentMaxValues: 1}, &FilterNode{Field: colorField, Op: OpIn, Value: []any{"red", "blue"}},
			`(CASE WHEN jsonb_typeof("items"."attrs" -> 'color') = 'string' THEN ("items"."attrs" ->> 'color') END) IN (SELECT unnest($1::text[]) AS v)`, []any{`{red,blue}`}},
		{"pg path set without containment", noContainment, &FilterNode{Field: colorField, Op: OpNin, Value: []any{"red"}},
			`(CASE WHEN jsonb_typeof("items"."attrs" -> 'color') = 'string' THEN ("items"."attrs" ->> 'color') END) NOT IN (SELECT unnest($1::text[]) AS v)`, []any{`{red}`}},
		{"pg path decimal set", PostgresDialect{}, &FilterNode{Field: decimalPath, Op: OpIn, Value: []any{"9.5", "100"}},
			FieldExpr(PostgresDialect{}, decimalPath) + " IN (SELECT unnest($1::text[])::numeric AS v)", []any{`{9.5,100}`}},
		{"pg path bool set", noContainment, &FilterNode{Field: boolPath, Op: OpIn, Value: []any{true}},
			FieldExpr(PostgresDialect{}, boolPath) + " IN (SELECT unnest($1::text[])::boolean AS v)", []any{`{true}`}},
		{"pg text storage keeps the typed set", PostgresDialect{}, &FilterNode{Field: textColor, Op: OpIn, Value: []any{"red"}},
			FieldExpr(PostgresDialect{}, textColor) + " IN (SELECT unnest($1::text[]) AS v)", []any{`{red}`}},
		{"crdb column", crdbText, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"a", "b"}},
			`"items"."status" = ANY($1)`, []any{`{a,b}`}},
		{"crdb citext column", crdbCitext, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"a", "b"}},
			`"items"."status" = ANY($1::CITEXT[])`, []any{`{a,b}`}},
		{"crdb path string set by member", CockroachDialect{}, &FilterNode{Field: colorField, Op: OpIn, Value: []any{"red", "blue"}},
			`"items"."attrs" -> 'color' = ANY($1::JSONB[])`, []any{`{"\"red\"","\"blue\""}`}},
		{"crdb element set by containment", CockroachDialect{}, &FilterNode{Field: tagsPath, Op: OpSome,
			Children: []*FilterNode{{Field: elementOf(tagsPath), Op: OpIn, Value: []any{"a", "b"}}}},
			`("items"."attrs" IS NOT NULL AND ("items"."attrs" @> ($1::JSONB[])[1] OR "items"."attrs" @> ($1::JSONB[])[2]))`,
			[]any{`{"{\"tags\":[\"a\"]}","{\"tags\":[\"b\"]}"}`}},
		{"sqlite column", SQLiteDialect{}, &FilterNode{Field: statusField, Op: OpIn, Value: []any{"a", "b"}},
			`"items"."status" IN (SELECT +value AS v FROM json_each(?1))`, []any{`["a","b"]`}},
		{"sqlite floats are REAL", SQLiteDialect{}, &FilterNode{Field: &FieldSchema{ExternalName: "score", Table: "items", Column: "score", DataType: core.FieldTypeFloat}, Op: OpNin, Value: []any{2.5, 8.172340535545245e18, 1.0}},
			`"items"."score" NOT IN (SELECT +value AS v FROM json_each(?1))`, []any{`[2.5,8.172340535545245e+18,1.0]`}},
		{"sqlite decimals", SQLiteDialect{}, &FilterNode{Field: &FieldSchema{ExternalName: "amount", Table: "items", Column: "amount", DataType: core.FieldTypeDecimal}, Op: OpIn, Value: []any{"9.5"}},
			`parse_decimal_key("items"."amount") IN (SELECT parse_decimal_key(value) FROM json_each(?1))`, []any{`["9.5"]`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := buildWhere(t, tt.d, tt.node)
			assert.Equal(t, tt.where, res.Where)
			assert.Equal(t, tt.args, res.Args)
		})
	}
}

func TestContainmentOnlyWhereSelectionIsTwoValued(t *testing.T) {
	eq := func(f *FieldSchema, v any) *FilterNode {
		eq := &FilterNode{Field: f, Op: OpEq, Value: v}
		return eq
	}
	typed := FieldExpr(PostgresDialect{}, colorField) + " = $1"
	nested := &FieldSchema{ExternalName: "attrs.dims.w", DataType: core.FieldTypeFloat,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"dims", "w"}, Storage: StorageJSONB}}
	numbered := &FieldSchema{ExternalName: "attrs.list.0", DataType: core.FieldTypeString,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"list", "0"}, Storage: StorageJSONB}}
	decimalPath := &FieldSchema{ExternalName: "attrs.price", DataType: core.FieldTypeDecimal,
		Path: &JSONPath{Table: "items", Column: "attrs", Segments: []string{"price"}, Storage: StorageJSONB}}
	tests := []struct {
		name  string
		node  *FilterNode
		where string
		args  []any
	}{
		{"selected", eq(colorField, "red"), `"items"."attrs" @> $1::jsonb`, []any{`{"color":"red"}`}},
		{"nested members nest the fragment", eq(nested, 2.5), `"items"."attrs" @> $1::jsonb`, []any{`{"dims":{"w":2.5}}`}},
		{"under and / or", &FilterNode{Op: OpOr, Children: []*FilterNode{eq(colorField, "red"), {Op: OpAnd, Children: []*FilterNode{eq(colorField, "blue"), eq(nested, 1.0)}}}},
			`("items"."attrs" @> $1::jsonb OR ("items"."attrs" @> $2::jsonb AND "items"."attrs" @> $3::jsonb))`, []any{`{"color":"red"}`, `{"color":"blue"}`, `{"dims":{"w":1}}`}},
		{"under not, typed", notNode(eq(colorField, "red")), "NOT (" + typed + ")", []any{"red"}},
		{"under not of or, typed", notNode(&FilterNode{Op: OpOr, Children: []*FilterNode{eq(colorField, "red"), eq(colorField, "blue")}}),
			"NOT ((" + typed + " OR " + FieldExpr(PostgresDialect{}, colorField) + " = $2))", []any{"red", "blue"}},
		{"double negation selects again", notNode(notNode(eq(colorField, "red"))), `NOT (NOT ("items"."attrs" @> $1::jsonb))`, []any{`{"color":"red"}`}},
		{"NULL equality stays typed", eq(colorField, nil), FieldExpr(PostgresDialect{}, colorField) + " = $1", []any{nil}},
		{"a numeric member is an object key", eq(numbered, "x"), `"items"."attrs" @> $1::jsonb`, []any{`{"list":{"0":"x"}}`}},
		{"decimals stay typed", eq(decimalPath, "9.5"), FieldExpr(PostgresDialect{}, decimalPath) + " = $1::numeric", []any{"9.5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := buildWhere(t, PostgresDialect{}, tt.node)
			assert.Equal(t, tt.where, res.Where)
			assert.Equal(t, tt.args, res.Args)
		})
	}
}

// An unsigned operand above int64 is a value an integer column on no
// provider holds (core.ErrIntegerBeyondStorage): each dialect refuses it,
// alone, in a set or in an integer array's $contains, as the request's
// E2073 naming the field, before a statement runs.
func TestSetMembersOutsideTheDialect(t *testing.T) {
	big := uint64(math.MaxInt64) + 1
	count := &FieldSchema{ExternalName: "count", Table: "items", Column: "count", DataType: core.FieldTypeInt, NumberKind: reflect.Uint64}
	native := &FieldSchema{ExternalName: "counts", Table: "items", Column: "counts", DataType: core.FieldTypeArray, Elem: core.FieldTypeInt, NumberKind: reflect.Uint64}
	for _, d := range []Dialect{PostgresDialect{}, SQLiteDialect{}} {
		for name, node := range map[string]*FilterNode{
			"eq":       {Field: count, Op: OpEq, Value: big},
			"in":       {Field: count, Op: OpIn, Value: []any{uint64(1), big}},
			"contains": {Field: native, Op: OpContains, Value: []any{uint64(1), big}},
		} {
			_, err := NewSQLBuilder(&ResourceSchema{Name: "items"}, d).Build(&FilterAST{Root: node})
			assertValueMismatch(t, err, node.Field.ExternalName, d.Name()+" "+name)
		}
	}

	// A document's number is no integer column's: PostgreSQL reads the
	// member as numeric, which holds it, while SQLite's driver binds no
	// integer above int64.
	member := &FieldSchema{ExternalName: "doc.n", DataType: core.FieldTypeInt, NumberKind: reflect.Uint64,
		Path: &JSONPath{Table: "items", Column: "doc", Segments: []string{"n"}, Storage: StorageJSONB}}
	_, err := NewSQLBuilder(&ResourceSchema{Name: "items"}, PostgresDialect{}).Build(&FilterAST{Root: &FilterNode{Field: member, Op: OpGt, Value: big}})
	require.NoError(t, err)
	counts := &FieldSchema{ExternalName: "doc.counts", DataType: core.FieldTypeArray, Elem: core.FieldTypeInt,
		Path: &JSONPath{Table: "items", Column: "doc", Segments: []string{"counts"}, Storage: StorageJSON}}
	_, err = NewSQLBuilder(&ResourceSchema{Name: "items"}, SQLiteDialect{}).Build(&FilterAST{Root: &FilterNode{Field: counts, Op: OpContains, Value: []any{big}}})
	assertValueMismatch(t, err, "doc.counts", "a document array's set ends at int64 on SQLite")
}

func assertValueMismatch(t *testing.T, err error, field, msg string) {
	t.Helper()
	require.ErrorIs(t, err, ECodeValueTypeMismatch, msg)
	pe, ok := errors.AsType[*core.ParseError](err)
	require.True(t, ok, msg)
	assert.Equal(t, field, pe.Details[core.DetailField], msg)
}
