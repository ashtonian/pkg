//go:build unit

package filter

import (
	"go/ast"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/doctable"
)

// A schema cannot advertise an operator its type has no meaning for.
func TestGenerateFilterSchema_RejectsInapplicableOperators(t *testing.T) {
	type likeOnInt struct {
		N int `json:"n" quarry:"filter" filter_ops:"eq,like"`
	}
	_, err := GenerateFilterSchema[likeOnInt](core.NewSchemaGenerator())
	assert.ErrorContains(t, err, `operator "like" does not apply to int fields`)

	type eqOnArray struct {
		Tags []string `json:"tags" quarry:"filter" filter_ops:"eq"`
	}
	_, err = GenerateFilterSchema[eqOnArray](core.NewSchemaGenerator())
	assert.Error(t, err)

	type containsOnRelation struct {
		ID   string   `json:"-" db:"id"`
		Tags []string `json:"-" quarry:"filter" filter_ops:"contains" relation:"item_tags,item_id,tag_id"`
	}
	_, err = GenerateFilterSchema[containsOnRelation](core.NewSchemaGenerator())
	assert.ErrorContains(t, err, "relation (string target)")

	type bad struct {
		N int `json:"n" quarry:"filter"`
	}
	g := core.NewSchemaGenerator(func(o *core.GeneratorOptions) {
		o.DefaultFilterOps = map[core.FieldType][]string{core.FieldTypeInt: {"eq", "contains"}}
	})
	_, err = GenerateFilterSchema[bad](g)
	assert.Error(t, err, "DefaultFilterOps are held to the same table")
}

func TestGenerateFilterSchema_DefaultsFollowTypeModel(t *testing.T) {
	type doc struct {
		Labels  map[string]any  `json:"labels"  quarry:"filter"`
		Tags    []string        `json:"tags"    quarry:"filter"`
		Tiers   []any           `json:"tiers"   quarry:"filter"`
		Counts  []int64         `json:"counts"  quarry:"filter"`
		Profile struct{ A int } `json:"profile" quarry:"filter"`
	}
	s, err := GenerateFilterSchema[doc](core.NewSchemaGenerator())
	require.NoError(t, err)
	assert.Equal(t, core.FieldTypeJSON, s.Fields["labels"].DataType)
	assert.Equal(t, []FilterOperator{OpEq, OpNe, OpContains, OpHasKey, OpExists, OpNull}, s.Fields["labels"].AllowedOperators)
	assert.Equal(t, core.FieldTypeArray, s.Fields["tags"].DataType)
	assert.Equal(t, core.FieldTypeString, s.Fields["tags"].Elem)
	assert.Equal(t, []FilterOperator{OpContains, OpSome, OpNone, OpEvery, OpNull}, s.Fields["tags"].AllowedOperators)
	assert.Equal(t, core.FieldTypeJSON, s.Fields["tiers"].DataType, "[]any is a document, not a native array")
	assert.Equal(t, core.FieldTypeInt, s.Fields["counts"].Elem)
	assert.Empty(t, s.Fields["profile"].AllowedOperators, "struct fields opt in explicitly")
}

// Every operator a type admits is a name filter_ops and DefaultFilterOps
// accept: the declarable names derive from the per-type table.
func TestOperators_EveryTypeOperatorIsDeclarable(t *testing.T) {
	for ft := range typeOperators {
		for _, relation := range []bool{false, true} {
			for _, op := range OperatorsFor(ft, relation) {
				assert.True(t, isValidOperator(op), "%s on %s (relation %v)", op, ft, relation)
			}
		}
	}
	for _, op := range []FilterOperator{OpAnd, OpOr, OpNot, OpIs, OpIsNot, OpRawSQL, OpMember, OpUnknown, "regex"} {
		assert.False(t, isValidOperator(op), op)
	}
	assert.NotSame(t, &Operators()[0], &Operators()[0], "a caller cannot write the table")
}

func TestGenerateFilterSchema_ArrayElementOperators(t *testing.T) {
	type declared struct {
		Tags []string `json:"tags" quarry:"filter" filter_ops:"some,none"`
	}
	s, err := GenerateFilterSchema[declared](core.NewSchemaGenerator())
	require.NoError(t, err)
	assert.Equal(t, []FilterOperator{OpSome, OpNone}, s.Fields["tags"].AllowedOperators)

	type defaulted struct {
		Tags []string `json:"tags" quarry:"filter"`
	}
	g := core.NewSchemaGenerator(func(o *core.GeneratorOptions) {
		o.DefaultFilterOps = map[core.FieldType][]string{core.FieldTypeArray: {"contains", "some"}}
	})
	s, err = GenerateFilterSchema[defaulted](g)
	require.NoError(t, err)
	assert.Equal(t, []FilterOperator{OpContains, OpSome}, s.Fields["tags"].AllowedOperators)
}

// Every operator has one `$` key, and the grammar reads each.
func TestParseOperator(t *testing.T) {
	for _, d := range operatorTable {
		op, ok := parseOperator("$" + string(d.op))
		assert.True(t, ok, d.op)
		assert.Equal(t, d.op, op)
	}
	for _, key := range []string{"eq", "$regex", "$raw_sql", "$member", "$unknown", ""} {
		_, ok := parseOperator(key)
		assert.False(t, ok, key)
	}
}

// The package documentation lists the operators and suffixes the table
// holds, in its order.
func TestDocListsTheOperatorTable(t *testing.T) {
	doc, err := os.ReadFile("doc.go")
	require.NoError(t, err)
	text := strings.Join(strings.Fields(strings.ReplaceAll(string(doc), "//", "")), " ")
	list := func(pattern string) []string {
		m := regexp.MustCompile(pattern).FindStringSubmatch(text)
		require.Len(t, m, 2, pattern)
		values := strings.Split(m[1], ", ")
		return values
	}

	var ops []string
	for _, op := range Operators() {
		ops = append(ops, string(op))
	}
	assert.Equal(t, ops, list(`Field operators \(\[Operators\]\): ([a-z_, ]+)\.`))

	var suffixes []string
	for _, d := range operatorTable {
		if d.suffix != "" {
			suffixes = append(suffixes, d.suffix)
		}
	}
	assert.Equal(t, suffixes, list(`suffix conventions: ([a-z_, ]+)\. No suffix`))

	var relations, logical []string
	for _, d := range operatorTable {
		switch d.kind {
		case kindRelation:
			relations = append(relations, "$"+string(d.op))
		case kindLogical:
			logical = append(logical, "$"+string(d.op))
		}
	}
	assert.Equal(t, logical, list(`Logical operators: ([$a-z_, ]+)\.`))
	assert.Equal(t, relations, list(`Relation predicates: ([$a-z_, ]+)\.`))
	assert.True(t, slices.IsSortedFunc(querySuffixes, func(a, b operatorDef) int {
		cmp := len(b.suffix) - len(a.suffix)
		return cmp
	}))
}

// OperatorKeys are exactly the keys parseOperator reads: each names its
// operator, and a key no operator has is not among them.
func TestOperatorKeys_AreTheKeysTheGrammarReads(t *testing.T) {
	keys := OperatorKeys()
	require.NotEmpty(t, keys)
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		assert.False(t, seen[key], "%s is listed once", key)
		seen[key] = true
		op, ok := parseOperator(key)
		require.True(t, ok, key)
		assert.Equal(t, "$"+string(op), key)
	}
	for _, key := range []string{"$eq", "$and", "$or", "$not", "$some", "$every", "$is_not", "$near"} {
		assert.True(t, seen[key], "%s is an operator key", key)
	}
	for _, key := range []string{"$bogus", "eq", "$", ""} {
		_, ok := parseOperator(key)
		assert.False(t, ok, key)
		assert.False(t, seen[key], key)
	}
}

// Every operator the grammar reads is an exported FilterOperator constant,
// so a caller names it as filter.Op… rather than as a string.
func TestOperatorKeys_EachIsAnExportedConstant(t *testing.T) {
	declared := doctable.DeclaredConstants(t, ".", func(name string, typ ast.Expr) bool {
		ident, ok := typ.(*ast.Ident)
		keep := ok && ident.Name == "FilterOperator" && ast.IsExported(name)
		return keep
	})
	for _, key := range OperatorKeys() {
		name := strings.TrimPrefix(key, "$")
		assert.Contains(t, declared, name, "operator %s has no exported FilterOperator constant", key)
	}
}
