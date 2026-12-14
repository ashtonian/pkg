//go:build unit

package filter

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

func memberSchema() *ResourceSchema {
	schema := &ResourceSchema{Name: "docs", Fields: map[string]*FieldSchema{
		"id":        {ExternalName: "id", Table: "docs", Column: "id", DataType: core.FieldTypeString},
		"parent_id": {ExternalName: "parent_id", Table: "docs", Column: "parent_id", DataType: core.FieldTypeUUID},
		"count":     {ExternalName: "count", Table: "docs", Column: "count", DataType: core.FieldTypeInt},
		"at":        {ExternalName: "at", Table: "docs", Column: "at", DataType: core.FieldTypeTimestamp},
		"doc":       {ExternalName: "doc", Table: "docs", Column: "doc", DataType: core.FieldTypeJSON},
	}}
	return schema
}

func memberAST(t *testing.T, field string, l *Lookup, negate bool) *FilterAST {
	t.Helper()
	ast, err := ApplyPolicyConstraints(memberSchema(), nil, &PolicyConstraints{
		Constraints: []*PolicyConstraint{{Field: field, Member: l, Negate: negate}},
	})
	require.NoError(t, err)
	return ast
}

func TestMembership_CompilesToAnInSubquery(t *testing.T) {
	l := &Lookup{Table: "authz.node_closure", Project: "descendant_id", Where: WhereAll(
		WhereIn("root_id", "r1", "r2"),
		WhereAny(WhereEq("user_id", "u1"), WhereNull("ended_at")),
	)}
	for name, tc := range map[string]struct {
		d     Dialect
		where string
		args  []any
	}{
		"postgres": {PostgresDialect{}, `"docs"."parent_id" IN (SELECT "authz"."node_closure"."descendant_id" FROM "authz"."node_closure" WHERE ("authz"."node_closure"."root_id" = ANY($1) AND ("authz"."node_closure"."user_id" = $2 OR "authz"."node_closure"."ended_at" IS NULL)))`, []any{`{r1,r2}`, "u1"}},
		"sqlite":   {SQLiteDialect{}, `"docs"."parent_id" IN (SELECT "authz"."node_closure"."descendant_id" FROM "authz"."node_closure" WHERE ("authz"."node_closure"."root_id" IN (SELECT +value AS v FROM json_each(?1)) AND ("authz"."node_closure"."user_id" = ?2 OR "authz"."node_closure"."ended_at" IS NULL)))`, []any{`["r1","r2"]`, "u1"}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := NewSQLBuilder(memberSchema(), tc.d).Build(memberAST(t, "parent_id", l, false))
			require.NoError(t, err)
			assert.Equal(t, tc.where, res.Where)
			assert.Equal(t, tc.args, res.Args)
		})
	}
}

// A decimal lookup value compares its column by value, as a decimal
// field's `$eq` and `$in` do: through DecimalOrder on both sides, so on
// SQLite a stored "1.50" equals 1.5 and digits beyond float64's precision
// count.
func TestMembership_DecimalValuesCompareByValue(t *testing.T) {
	dec := decimal.RequireFromString
	l := &Lookup{Table: "billing.prices", Project: "doc_id", Where: WhereAll(
		WhereEq("amount", dec("1.50")),
		WhereIn("amount", dec("2"), dec("12345678901234567890.50")),
	)}
	for name, tc := range map[string]struct {
		d     Dialect
		where string
		args  []any
	}{
		"postgres": {PostgresDialect{}, `"docs"."id" IN (SELECT "billing"."prices"."doc_id" FROM "billing"."prices" WHERE ("billing"."prices"."amount" = $1::numeric AND "billing"."prices"."amount" = ANY($2)))`, []any{"1.5", `{2,12345678901234567890.5}`}},
		"sqlite":   {SQLiteDialect{}, `"docs"."id" IN (SELECT "billing"."prices"."doc_id" FROM "billing"."prices" WHERE (parse_decimal_key("billing"."prices"."amount") = parse_decimal_key(?1) AND parse_decimal_key("billing"."prices"."amount") IN (SELECT parse_decimal_key(value) FROM json_each(?2))))`, []any{"1.5", `["2","12345678901234567890.5"]`}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := NewSQLBuilder(memberSchema(), tc.d).Build(memberAST(t, "id", l, false))
			require.NoError(t, err)
			assert.Equal(t, tc.where, res.Where)
			assert.Equal(t, tc.args, res.Args)
		})
	}
}

// A WhereIn list binds as one parameter, as `$in` does, so the statement's
// text and parameter count are those of a one-value list however long it
// is: 70,000 values are past PostgreSQL's 65,535 bind parameters.
func TestMembership_InListBindsOneSet(t *testing.T) {
	ids := make([]any, 70_000)
	for i := range ids {
		ids[i] = int64(i)
	}
	for name, d := range map[string]Dialect{"postgres": PostgresDialect{}, "sqlite": SQLiteDialect{}} {
		t.Run(name, func(t *testing.T) {
			one, err := NewSQLBuilder(memberSchema(), d).Build(memberAST(t, "parent_id", &Lookup{Table: "t", Project: "p", Where: WhereIn("c", int64(0))}, false))
			require.NoError(t, err)
			res, err := NewSQLBuilder(memberSchema(), d).Build(memberAST(t, "parent_id", &Lookup{Table: "t", Project: "p", Where: WhereIn("c", ids...)}, false))
			require.NoError(t, err)
			assert.Equal(t, one.Where, res.Where)
			assert.Equal(t, 1, res.ParamCount)
		})
	}
	res, err := NewSQLBuilder(memberSchema(), PostgresDialect{}).Build(memberAST(t, "parent_id", &Lookup{Table: "t", Project: "p", Where: WhereIn("c", 1, int32(2), uint8(3))}, false))
	require.NoError(t, err)
	assert.Equal(t, []any{`{1,2,3}`}, res.Args, "integers of any Go kind are one integer set")
}

// A WhereIn list is one set of one scalar type; the lookup is the server's,
// so a list it cannot bind is a plain error, never a request's.
func TestMembership_InListOfOneScalarType(t *testing.T) {
	for name, vs := range map[string][]any{
		"mixed types":  {"a", int64(1)},
		"a document":   {map[string]any{"a": 1}},
		"a byte slice": {[]byte("a")},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewSQLBuilder(memberSchema(), PostgresDialect{}).Build(memberAST(t, "parent_id", &Lookup{Table: "t", Project: "p", Where: WhereIn("c", vs...)}, false))
			require.ErrorIs(t, err, ErrPolicyInvalid)
			_, isCodedError := errors.AsType[*core.Error](err)
			assert.False(t, isCodedError)
		})
	}
}

func TestMembership_SQLShapes(t *testing.T) {
	for name, tc := range map[string]struct {
		l      *Lookup
		negate bool
		where  string
	}{
		"every row":      {&Lookup{Table: "t", Project: "p"}, false, `"docs"."id" IN (SELECT "t"."p" FROM "t")`},
		"empty list":     {&Lookup{Table: "t", Project: "p", Where: WhereIn("c")}, false, `"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE 1=0)`},
		"negated":        {&Lookup{Table: "t", Project: "p", Where: WhereEq("c", "x")}, true, `NOT ("docs"."id" IN (SELECT "t"."p" FROM "t" WHERE "t"."c" = $1))`},
		"one-child And":  {&Lookup{Table: "t", Project: "p", Where: WhereAll(WhereNull("c"))}, false, `"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE ("t"."c" IS NULL))`},
		"placeholder ok": {&Lookup{Table: "t", Project: "p", Where: WhereEq("c", "$1; DROP TABLE t")}, false, `"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE "t"."c" = $1)`},
		"typed member": {&Lookup{Table: "t", Project: "p", Where: typedCond(WhereMember("a", &Lookup{Table: "u", Project: "x"}), decimalType())}, false,
			`"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE "t"."a" IN (SELECT "u"."x" FROM "u"))`},
		"typed in": {&Lookup{Table: "t", Project: "p", Where: typedCond(WhereIn("a", "1.50"), decimalType())}, false,
			`"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE "t"."a" = ANY($1))`},
		"key member": {&Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a", "b"}, &Lookup{Table: "u", ProjectKey: []string{"x", "y"}, Where: WhereEq("z", "q")})}, false,
			`"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE ("t"."a", "t"."b") IN (SELECT "u"."x", "u"."y" FROM "u" WHERE "u"."z" = $1))`},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := NewSQLBuilder(memberSchema(), PostgresDialect{}).Build(memberAST(t, "id", tc.l, tc.negate))
			require.NoError(t, err)
			assert.Equal(t, tc.where, res.Where)
		})
	}
}

func stringType() []core.TypeInfo {
	types := []core.TypeInfo{{Type: core.FieldTypeString}}
	return types
}

func decimalType() []core.TypeInfo {
	types := []core.TypeInfo{{Type: core.FieldTypeDecimal}}
	return types
}

// On SQLite, which stores a decimal as text, a typed member compares both
// sides by value.
func TestMembership_TypedMemberComparesByValueOnSQLite(t *testing.T) {
	l := &Lookup{Table: "t", Project: "p", Where: typedCond(WhereMember("a", &Lookup{Table: "u", Project: "x"}), decimalType())}
	res, err := NewSQLBuilder(memberSchema(), SQLiteDialect{}).Build(memberAST(t, "id", l, false))
	require.NoError(t, err)
	assert.Equal(t, `"docs"."id" IN (SELECT "t"."p" FROM "t" WHERE parse_decimal_key("t"."a") IN (SELECT parse_decimal_key("u"."x") FROM "u"))`, res.Where)
}

// A policy's lookup tables are every table its lookups read, at any depth:
// a constraint's lookup, the lookups its conditions and its filter test
// membership in, and those of nested groups, each once.
func TestPolicyConstraints_LookupTables(t *testing.T) {
	inner := &Lookup{Table: "authz.kinds", Project: "kind"}
	filtered := NewParsedFilter(&FilterAST{Root: &FilterNode{Op: OpAnd, Children: []*FilterNode{
		{Field: &FieldSchema{ExternalName: "team"}, Op: OpMember, Member: &Lookup{Table: "teams", Project: "id"}},
	}}})
	pc := &PolicyConstraints{
		Constraints: []*PolicyConstraint{
			{Field: "id", Member: &Lookup{Table: "grants", Project: "person_id", Where: WhereAll(WhereEq("role", "admin"), WhereMember("badge", inner))}},
			{Field: "status", Operator: OpEq, Value: "open"},
		},
		Or: []*PolicyConstraints{{Constraints: []*PolicyConstraint{
			{Field: "owner_id", Member: &Lookup{Table: "owners", Project: "id", Filter: filtered}},
		}}},
		And: []*PolicyConstraints{{Not: true, Constraints: []*PolicyConstraint{
			{Field: "id", Member: &Lookup{Table: "grants", Project: "person_id"}},
		}}},
	}
	assert.Equal(t, []string{"authz.kinds", "grants", "owners", "teams"}, pc.LookupTables())
	assert.Empty(t, (*PolicyConstraints)(nil).LookupTables())
	assert.Empty(t, (&PolicyConstraints{Constraints: []*PolicyConstraint{{Field: "id", Operator: OpEq, Value: "a"}}}).LookupTables())
}

func TestMembership_RefusesMalformedLookups(t *testing.T) {
	for name, tc := range map[string]struct {
		field string
		l     *Lookup
	}{
		"table injection":         {"id", &Lookup{Table: "t; DROP TABLE docs", Project: "p"}},
		"three-part table":        {"id", &Lookup{Table: "a.b.c", Project: "p"}},
		"project injection":       {"id", &Lookup{Table: "t", Project: "p) OR (1=1"}},
		"column injection":        {"id", &Lookup{Table: "t", Project: "p", Where: WhereEq(`c" = c --`, "x")}},
		"comparison and group":    {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{Column: "c", Op: LookupOpNull, And: []*LookupCond{WhereNull("d")}}}},
		"And and Or":              {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{And: []*LookupCond{WhereNull("c")}, Or: []*LookupCond{WhereNull("d")}}}},
		"empty condition":         {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{}}},
		"nil child":               {"id", &Lookup{Table: "t", Project: "p", Where: WhereAny(nil)}},
		"equality with NULL":      {"id", &Lookup{Table: "t", Project: "p", Where: WhereEq("c", nil)}},
		"typed nil equality":      {"id", &Lookup{Table: "t", Project: "p", Where: WhereEq("c", (*string)(nil))}},
		"NULL in a list":          {"id", &Lookup{Table: "t", Project: "p", Where: WhereIn("c", "x", nil)}},
		"unknown operator":        {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{Column: "c", Op: "gt", Value: 1}}},
		"document field":          {"doc", &Lookup{Table: "t", Project: "p"}},
		"key projected":           {"id", &Lookup{Table: "t", ProjectKey: []string{"a", "b"}}},
		"both projections":        {"id", &Lookup{Table: "t", Project: "p", ProjectKey: []string{"a", "b"}}},
		"key of one column":       {"id", &Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a"}, &Lookup{Table: "u", Project: "x"})}},
		"key column twice":        {"id", &Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a", "a"}, &Lookup{Table: "u", ProjectKey: []string{"x", "y"}})}},
		"key column injection":    {"id", &Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a", `b" --`}, &Lookup{Table: "u", ProjectKey: []string{"x", "y"}})}},
		"key and a column":        {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{Column: "c", Columns: []string{"a", "b"}, Op: LookupOpKeyMember, Lookup: &Lookup{Table: "u", ProjectKey: []string{"x", "y"}}}}},
		"columns on a column":     {"id", &Lookup{Table: "t", Project: "p", Where: &LookupCond{Column: "c", Columns: []string{"a", "b"}, Op: LookupOpEq, Value: 1}}},
		"key member of a column":  {"id", &Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a", "b"}, &Lookup{Table: "u", Project: "x"})}},
		"key member of no lookup": {"id", &Lookup{Table: "t", Project: "p", Where: WhereKeyMember([]string{"a", "b"}, nil)}},
		"types on a NULL test":    {"id", &Lookup{Table: "t", Project: "p", Where: typedCond(WhereNull("c"), stringType())}},
		"types of another width":  {"id", &Lookup{Table: "t", Project: "p", Where: typedCond(WhereKeyMember([]string{"a", "b"}, &Lookup{Table: "u", ProjectKey: []string{"x", "y"}}), stringType())}},
		"typed as no scalar":      {"id", &Lookup{Table: "t", Project: "p", Where: typedCond(WhereEq("c", "x"), []core.TypeInfo{{Type: core.FieldTypeObject}})}},
		"value its type refuses":  {"id", &Lookup{Table: "t", Project: "p", Where: typedCond(WhereIn("c", "x"), []core.TypeInfo{{Type: core.FieldTypeInt}})}},
		"member of a key":         {"id", &Lookup{Table: "t", Project: "p", Where: WhereMember("a", &Lookup{Table: "u", ProjectKey: []string{"x", "y"}})}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ApplyPolicyConstraints(memberSchema(), nil, &PolicyConstraints{
				Constraints: []*PolicyConstraint{{Field: tc.field, Member: tc.l}},
			})
			require.ErrorIs(t, err, ErrPolicyInvalid)
			assert.ErrorContains(t, err, `field "`+tc.field+`": `, "the constraint is named")
			_, isCodedError := errors.AsType[*core.Error](err)
			assert.False(t, isCodedError, "a lookup is the server's, never the request's")
		})
	}
	_, err := ApplyPolicyConstraints(memberSchema(), nil, &PolicyConstraints{
		Constraints: []*PolicyConstraint{{Field: "nope", Member: &Lookup{Table: "t", Project: "p"}}},
	})
	assert.ErrorIs(t, err, ErrPolicyInvalid)
}

// typedCond is c with its compared columns typed by types (LookupCond.Types).
func typedCond(c *LookupCond, types []core.TypeInfo) *LookupCond {
	c.Types = types
	return c
}
