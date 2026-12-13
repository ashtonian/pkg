//go:build unit

package quarrymem

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// indexView is a view holding the indexes built, and no rows.
type indexView struct {
	built map[indexRef]*tree
}

func (v indexView) rows(string) *tree { return nil }

func (v indexView) builtIndex(ref indexRef) *tree {
	t := v.built[ref]
	return t
}

// columnTypes are the types of the columns these tests' tables hold: text,
// a 64-bit integer and a timestamp.
func columnTypes() (core.TypeInfo, core.TypeInfo, core.TypeInfo) {
	text := core.TypeInfo{Type: core.FieldTypeString}
	integer := core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}
	timestamp := core.TypeInfo{Type: core.FieldTypeTimestamp}
	return text, integer, timestamp
}

// accessTable is a table keyed by (region, id), with a unique constraint
// over code, one among the live rows over slug, an untyped column, and a
// foreign key's index over parent; the view built every index.
func accessTable(t *testing.T) (*tableDef, indexView) {
	t.Helper()
	text, integer, timestamp := columnTypes()
	columns := []column{
		{name: "region", typ: text}, {name: "id", typ: text}, {name: "code", typ: text}, {name: "slug", typ: text},
		{name: "rank", typ: integer}, {name: "parent", typ: text}, {name: "deleted_at", typ: timestamp}, {name: "loose"},
	}
	def, err := newTableDef("things", columns, []string{"region", "id"}, false)
	require.NoError(t, err)
	code, err := def.uniqueOf(backend.Unique{Name: "things_code_key", Columns: []string{"code"}})
	require.NoError(t, err)
	slug, err := def.uniqueOf(backend.Unique{Name: "things_slug_key", Columns: []string{"slug"}, LiveOn: "deleted_at"})
	require.NoError(t, err)
	loose, err := def.uniqueOf(backend.Unique{Name: "things_loose_key", Columns: []string{"loose"}})
	require.NoError(t, err)
	def.uniques = []indexDef{code, slug, loose}
	parent, ok := def.foreignKeyOf([]string{"parent"})
	require.True(t, ok)
	def.foreignKeys = []indexDef{parent}
	v := indexView{built: map[indexRef]*tree{}}
	for _, ix := range append(def.uniques, def.foreignKeys...) {
		v.built[ix.ref(def.name)] = newTree()
	}
	return def, v
}

// path names the access a plan takes: scan, key/<width>, or the index's
// description, and its probes or ranges.
func path(a access) (string, int) {
	switch {
	case a.scan:
		return "scan", 0
	case a.index != nil:
		name := a.ix.describe()
		probes := len(a.probes)
		return name, probes
	}
	name := fmt.Sprintf("key/%d", a.ranges[0].width)
	ranges := len(a.ranges)
	return name, ranges
}

func eq(column string, v any) *filter.LookupCond {
	cond := filter.WhereEq(column, v)
	return cond
}

// The plan reads the rows whole keys name, then a unique constraint's
// index, then a prefix of the key, then a foreign key's index, and every
// row when the condition names none of them in values its columns hold,
// when an index is not built or holds only the live rows of a read that
// asks for others, and when the values are so many a scan costs less.
func TestAccessFor_PicksThePathOfTheFewestRows(t *testing.T) {
	_, integer, _ := columnTypes()
	for _, tt := range []struct {
		name    string
		cond    *filter.LookupCond
		rows    int
		unbuilt string
		want    string
		probes  int
	}{
		{"the whole key", filter.WhereAll(eq("region", "r1"), eq("id", "a")), 1000, "", "key/2", 1},
		{"the whole key over a unique constraint", filter.WhereAll(eq("code", "c"), eq("region", "r1"), eq("id", "a")), 1000, "", "key/2", 1},
		{"a key set in another column order", &filter.LookupCond{Op: filter.LookupOpKeyIn, Columns: []string{"id", "region"}, Keys: []core.Key{{"a", "r1"}, {"b", "r1"}}}, 1000, "", "key/2", 2},
		{"a unique constraint over a prefix of the key", filter.WhereAll(eq("region", "r1"), eq("code", "c")), 1000, "", "unique constraint things_code_key", 1},
		{"a prefix of the key", eq("region", "r1"), 1000, "", "key/1", 1},
		{"a set over the whole key", filter.WhereAll(filter.WhereIn("region", "r1", "r2"), filter.WhereIn("id", "a", "b", "a")), 1000, "", "key/2", 4},
		{"a foreign key", eq("parent", "p"), 1000, "", "index of (parent)", 1},
		{"a set's repeated values once", filter.WhereIn("code", "c", "d", "c"), 1000, "", "unique constraint things_code_key", 2},
		{"a set of no values", filter.WhereIn("code"), 1000, "", "unique constraint things_code_key", 0},
		{"the live rows", filter.WhereAll(eq("slug", "s"), filter.WhereNull("deleted_at")), 1000, "", "unique constraint things_slug_key", 1},
		{"every row of a live constraint's values", eq("slug", "s"), 1000, "", "scan", 0},
		{"NULL", eq("code", nil), 1000, "", "scan", 0},
		{"a value its column cannot hold", eq("rank", "seven"), 1000, "", "scan", 0},
		{"an untyped column", eq("loose", "l"), 1000, "", "scan", 0},
		{"a type that does not agree", &filter.LookupCond{Column: "code", Op: filter.LookupOpEq, Value: int64(7), Types: []core.TypeInfo{integer}}, 1000, "", "scan", 0},
		{"a disjunction", filter.WhereAny(eq("code", "c"), eq("code", "d")), 1000, "", "scan", 0},
		{"an index not built", eq("code", "c"), 1000, "things_code_key", "scan", 0},
		{"more values than a scan costs", filter.WhereIn("code", "a", "b", "c", "d"), 12, "", "scan", 0},
		{"no condition", nil, 1000, "", "scan", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			def, v := accessTable(t)
			for _, ix := range def.uniques {
				if ix.name == tt.unbuilt {
					delete(v.built, ix.ref(def.name))
				}
			}
			got, probes := path(def.accessFor(v, tt.rows, lookupConjuncts(tt.cond)))
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.probes, probes)
		})
	}
}

// A list's filter holds the columns its `$eq`, `$in`, key set and `$null`
// conditions name, alone or under `$and`, each compared as its field's
// type; a document path, a computed field, a relation, a disjunction and
// a negation hold none.
func TestFilterConjuncts_ReadTheConjunctsOfColumns(t *testing.T) {
	def, v := accessTable(t)
	text, integer, timestamp := columnTypes()
	field := func(column string, typ core.TypeInfo) *filter.FieldSchema {
		f := &filter.FieldSchema{ExternalName: column, Table: "things", Column: column, DataType: typ.Type, NumberKind: typ.NumberKind}
		return f
	}
	code, slug, deleted := field("code", text), field("slug", text), field("deleted_at", timestamp)
	member := field("code", text)
	member.Path = &filter.JSONPath{Table: "things", Column: "code", Segments: []string{"a"}}
	computed := field("code", text)
	computed.Expr = "upper(code)"
	for _, tt := range []struct {
		name string
		root *filter.FilterNode
		want string
	}{
		{"an equality", &filter.FilterNode{Field: code, Op: filter.OpEq, Value: "c"}, "unique constraint things_code_key"},
		{"an equality of NULL", &filter.FilterNode{Field: code, Op: filter.OpEq, Value: nil}, "scan"},
		{"a set", &filter.FilterNode{Field: code, Op: filter.OpIn, Value: []any{"c", "d"}}, "unique constraint things_code_key"},
		{"nested conjunctions", &filter.FilterNode{Op: filter.OpAnd, Children: []*filter.FilterNode{
			{Op: filter.OpAnd, Children: []*filter.FilterNode{{Field: slug, Op: filter.OpEq, Value: "s"}}},
			{Field: deleted, Op: filter.OpNull},
		}}, "unique constraint things_slug_key"},
		{"a key set", &filter.FilterNode{Op: filter.OpKeyIn, Keys: &filter.KeySet{Table: "things",
			Fields: []*filter.FieldSchema{field("region", text), field("id", text)}, Keys: []core.Key{{"r1", "a"}}}}, "key/2"},
		{"a path", &filter.FilterNode{Field: member, Op: filter.OpEq, Value: "c"}, "scan"},
		{"a computed field", &filter.FilterNode{Field: computed, Op: filter.OpEq, Value: "c"}, "scan"},
		{"a disjunction", &filter.FilterNode{Op: filter.OpOr, Children: []*filter.FilterNode{{Field: code, Op: filter.OpEq, Value: "c"}}}, "scan"},
		{"a negation", &filter.FilterNode{Op: filter.OpNot, Children: []*filter.FilterNode{{Field: code, Op: filter.OpEq, Value: "c"}}}, "scan"},
		{"a field typed otherwise", &filter.FilterNode{Field: field("code", integer), Op: filter.OpEq, Value: int64(7)}, "scan"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, _ := path(def.accessFor(v, 1000, filterConjuncts(def, tt.root)))
			assert.Equal(t, tt.want, got)
		})
	}
}
