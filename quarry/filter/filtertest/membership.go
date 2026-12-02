package filtertest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"

	googleuuid "github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// LookupTable is a table membership cases select from. A backend creates it
// beside "records" with a column per LookupColumn and loads Rows; a nil
// value is NULL.
type LookupTable struct {
	Name    string
	Columns []LookupColumn
	Rows    [][]any
}

// LookupColumn is one lookup column and the type its values have: string,
// uuid (uuid.UUID values), int (int64 values) or decimal (decimal text, held
// as written).
type LookupColumn struct {
	Name string
	Type core.FieldType
}

// LookupTables are the shapes authorization resolves through: a reflexive
// closure over record ids, a pair relation with users, groups, tenants and
// ended pairs, grants of UUID references, a nullable integer column, labels
// that are one record's id and another's name, and decimal prices written
// other than as their canonical text, two beyond float64's precision that
// round to one double.
func LookupTables() []LookupTable {
	text := func(name string) LookupColumn {
		text := LookupColumn{Name: name, Type: core.FieldTypeString}
		return text
	}
	tables := []LookupTable{
		{
			Name:    "record_tree",
			Columns: []LookupColumn{text("root_id"), text("descendant_id")},
			Rows: [][]any{
				{"a", "a"}, {"a", "b"}, {"a", "c"}, {"b", "b"}, {"c", "c"}, {"e", "e"}, {"e", "f"},
			},
		},
		{
			Name:    "record_members",
			Columns: []LookupColumn{text("record_id"), text("tenant_id"), text("user_id"), text("group_id"), text("ended_at")},
			Rows: [][]any{
				{"a", "t1", "u1", nil, nil},
				{"b", "t1", nil, "g1", nil},
				{"c", "t1", "u1", nil, "2020-01-01T00:00:00Z"}, // ended
				{"e", "t2", "u1", nil, nil},                    // another tenant's pair
				{"f", "t1", "u2", "g2", nil},
			},
		},
		{
			Name:    "ref_grants",
			Columns: []LookupColumn{text("grantee"), {Name: "ref_id", Type: core.FieldTypeUUID}},
			Rows:    [][]any{{"t1", *ref(1)}, {"t1", *ref(5)}, {"t2", *ref(2)}},
		},
		{
			Name:    "count_marks",
			Columns: []LookupColumn{text("mark"), {Name: "value", Type: core.FieldTypeInt}},
			Rows:    [][]any{{"big", int64(9007199254740993)}, {"small", int64(1)}, {"none", nil}},
		},
		{
			Name:    "record_labels",
			Columns: []LookupColumn{text("label"), text("kind")},
			Rows:    [][]any{{"beta", "x"}, {"c", "x"}, {"Alpha", "y"}},
		},
		{
			Name:    "record_prices",
			Columns: []LookupColumn{text("record_id"), {Name: "price", Type: core.FieldTypeDecimal}},
			Rows: [][]any{
				{"a", "1.50"}, {"b", "12345678901234567890.50"}, {"c", "12345678901234567890.4"}, {"d", "2"}, {"e", nil},
			},
		},
	}
	return tables
}

// MembershipCase applies Constraints to an empty filter over Records; Want
// is the matching IDs in ID order.
type MembershipCase struct {
	Name        string
	Constraints *filter.PolicyConstraints
	Want        []string
}

func member(field string, l *filter.Lookup, negate bool) *filter.PolicyConstraints {
	policyConstraints := &filter.PolicyConstraints{Constraints: []*filter.PolicyConstraint{{Field: field, Member: l, Negate: negate}}}
	return policyConstraints
}

// MembershipCases are the membership semantics every backend shares: SQL's
// `x IN (subquery)`, three-valued under NOT when x or a projected value is
// NULL.
func MembershipCases() []MembershipCase {
	closure := func(where *filter.LookupCond) *filter.Lookup {
		p := &filter.Lookup{Table: "record_tree", Project: "descendant_id", Where: where}
		return p
	}
	members := &filter.Lookup{Table: "record_members", Project: "record_id", Where: filter.WhereAll(
		filter.WhereEq("tenant_id", "t1"),
		filter.WhereAny(filter.WhereEq("user_id", "u1"), filter.WhereIn("group_id", "g1", "g2")),
		filter.WhereNull("ended_at"),
	)}
	grants := &filter.Lookup{Table: "ref_grants", Project: "ref_id", Where: filter.WhereEq("grantee", "t1")}
	priced := func(where *filter.LookupCond) *filter.Lookup {
		lookup := &filter.Lookup{Table: "record_prices", Project: "record_id", Where: where}
		return lookup
	}
	price := decimal.RequireFromString
	allMarks := &filter.Lookup{Table: "count_marks", Project: "value"}
	// A lookup's values as a caller holds them after a scan: pointers,
	// interface pointers (Rows.Scan into *any), database Valuers and UUID
	// types. Untyped, each takes the type of the value it stands for; typed,
	// the declared one; both select what the typed list of plain values does.
	scanned := func(v any) *any {
		scanned := &v
		return scanned
	}
	texts := func() []any {
		values := []any{new("b"), scanned("e"), sql.NullString{String: "b", Valid: true}, scanned(new("e"))}
		return values
	}
	refs := func() []any {
		values := []any{ref(1), scanned(*ref(2)), googleuuid.UUID(*ref(5)), scanned(new(googleuuid.UUID(*ref(5))))}
		return values
	}
	granted := func(where *filter.LookupCond) *filter.Lookup {
		lookup := &filter.Lookup{Table: "ref_grants", Project: "ref_id", Where: where}
		return lookup
	}
	typed := func(c *filter.LookupCond, t core.FieldType) *filter.LookupCond {
		c.Types = []core.TypeInfo{{Type: t}}
		return c
	}
	membershipCases := []MembershipCase{
		{Name: "closure under one root", Constraints: member("id", closure(filter.WhereEq("root_id", "a")), false), Want: ids("abc")},
		{Name: "closure under several roots", Constraints: member("id", closure(filter.WhereIn("root_id", "b", "e")), false), Want: ids("bef")},
		{Name: "no roots selects nothing", Constraints: member("id", closure(filter.WhereIn("root_id")), false), Want: ids("")},
		{Name: "not in an empty set is every row", Constraints: member("id", closure(filter.WhereIn("root_id")), true), Want: ids("abcdefgh")},
		{Name: "every lookup row", Constraints: member("id", closure(nil), false), Want: ids("abcef")},
		{Name: "pair relation: user or group, live, in tenant", Constraints: member("id", members, false), Want: ids("abf")},
		{Name: "outside a pair relation", Constraints: member("id", members, true), Want: ids("cdegh")},
		{Name: "uuid field", Constraints: member("ref", grants, false), Want: ids("ae")},
		{Name: "outside uuid grants excludes NULL refs", Constraints: member("ref", grants, true), Want: ids("bcfg")},
		{Name: "integer exact beyond 2^53", Constraints: member("count", &filter.Lookup{Table: "count_marks", Project: "value", Where: filter.WhereEq("mark", "big")}, false), Want: ids("e")},
		{Name: "a NULL in the set selects only members", Constraints: member("count", allMarks, false), Want: ids("ae")},
		{Name: "a NULL in the set under NOT selects nothing", Constraints: member("count", allMarks, true), Want: ids("")},
		{Name: "decimal equality by value", Constraints: member("id", priced(filter.WhereEq("price", price("1.5"))), false), Want: ids("a")},
		{Name: "decimal equality beyond float64", Constraints: member("id", priced(filter.WhereEq("price", price("12345678901234567890.5"))), false), Want: ids("b")},
		{Name: "decimal set by value", Constraints: member("id", priced(filter.WhereIn("price", price("1.5"), price("12345678901234567890.5"), price("3"))), false), Want: ids("ab")},
		{Name: "scanned text values, untyped", Constraints: member("id", closure(filter.WhereIn("root_id", texts()...)), false), Want: ids("bef")},
		{Name: "scanned text values, typed", Constraints: member("id", closure(typed(filter.WhereIn("root_id", texts()...), core.FieldTypeString)), false), Want: ids("bef")},
		{Name: "a scanned text value, untyped equality", Constraints: member("id", closure(filter.WhereEq("root_id", sql.NullString{String: "e", Valid: true})), false), Want: ids("ef")},
		{Name: "scanned uuid values, untyped", Constraints: member("ref", granted(filter.WhereIn("ref_id", refs()...)), false), Want: ids("abe")},
		{Name: "scanned uuid values, typed", Constraints: member("ref", granted(typed(filter.WhereIn("ref_id", refs()...), core.FieldTypeUUID)), false), Want: ids("abe")},
		{Name: "OR with a field constraint", Constraints: &filter.PolicyConstraints{Or: []*filter.PolicyConstraints{
			{Constraints: []*filter.PolicyConstraint{{Field: "name", Operator: filter.OpEq, Value: "beta"}}},
			member("id", closure(filter.WhereEq("root_id", "c")), false),
		}}, Want: ids("bc")},
		{Name: "AND of two memberships", Constraints: &filter.PolicyConstraints{And: []*filter.PolicyConstraints{
			member("id", closure(filter.WhereEq("root_id", "a")), false),
			member("id", members, false),
		}}, Want: ids("ab")},
	}
	return membershipCases
}

// Lookups resolves the cases' memberships over LookupTables with
// filter.MatchLookupRow: the in-memory answer to every lookup. Each row is
// matched by the lookup compiled with its columns' declared types too
// (filter.CompileLookup), and a lookup fails where the two disagree.
func Lookups() filter.MembershipLookup {
	lookups := tableLookup(LookupTables())
	return lookups
}

type tableLookup []LookupTable

// column is the position of the table's column name, -1 for none.
func (t LookupTable) column(name string) int {
	column := slices.IndexFunc(t.Columns, func(c LookupColumn) bool {
		ok := c.Name == name
		return ok
	})
	return column
}

// columnType is the type the table declares column c as
// (filter.ColumnTypes).
func (t LookupTable) columnType(c filter.ColumnRef) (core.TypeInfo, bool) {
	at := t.column(c.Column)
	if at < 0 || c.Expr != "" || c.Table != "" && c.Table != t.Name {
		return core.TypeInfo{}, false
	}
	typ := core.TypeInfo{Type: t.Columns[at].Type}
	return typ, true
}

func (ts tableLookup) LookupValues(ctx context.Context, l *filter.Lookup) ([]any, error) {
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(ts, func(t LookupTable) bool {
		ok := t.Name == l.Table
		return ok
	})
	if i < 0 {
		err = fmt.Errorf("filtertest: no lookup table %q", l.Table)
		return nil, err
	}
	t := ts[i]
	projected := l.ProjectKey
	if projected == nil {
		projected = []string{l.Project}
	}
	project := make([]int, len(projected))
	for j, name := range projected {
		project[j] = t.column(name)
		if project[j] < 0 {
			err = fmt.Errorf("filtertest: table %q has no column %q", l.Table, name)
			return nil, err
		}
	}
	compiled, err := filter.CompileLookup(&filter.Lookup{Table: l.Table, Where: l.Where}, t.columnType)
	if err != nil {
		err = fmt.Errorf("filtertest: lookup of %q: %w", l.Table, err)
		return nil, err
	}
	var out []any
	for _, row := range t.Rows {
		column := func(name string) (any, bool) {
			c := t.column(name)
			if c < 0 {
				return nil, false
			}
			v := row[c]
			return v, true
		}
		ok, err := filter.MatchLookupRow(l.Where, column)
		truth, compiledErr := compiled.Evaluate(filter.ColumnRow(func(ref filter.ColumnRef) (any, bool) {
			v, matched := column(ref.Column)
			return v, matched
		}))
		compiledOK := truth == filter.True
		if ok != compiledOK || (err == nil) != (compiledErr == nil) {
			err = fmt.Errorf("filtertest: lookup of %q: the compiled lookup answers %v, MatchLookupRow %v: %w", l.Table, compiledOK, ok, errors.Join(compiledErr, err))
			return nil, err
		}
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if l.ProjectKey == nil {
			out = append(out, row[project[0]])
			continue
		}
		key := make(core.Key, len(project))
		for j, c := range project {
			key[j] = row[c]
		}
		out = append(out, key)
	}
	return out, nil
}

// RunMembership evaluates every membership case on backend. The filter it
// passes still holds membership nodes: a SQL backend compiles them, a
// memory backend resolves them (filter.ResolveMemberships) first.
func RunMembership(t *testing.T, backend Backend) {
	t.Helper()
	schema, err := Schema()
	if err != nil {
		t.Fatalf("filtertest: schema: %v", err)
	}
	for _, c := range MembershipCases() {
		t.Run(c.Name, func(t *testing.T) {
			ast, err := filter.ApplyPolicyConstraints(schema, nil, c.Constraints)
			if err != nil {
				t.Fatalf("apply constraints: %v", err)
			}
			got, err := backend(t, filter.NewParsedFilter(ast))
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			err = sameIDs(got, c.Want)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
