//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/dbtest"
)

// An include and an expansion read each owner's pairs only to the cap and
// one past it, however many the owner has, where the junction's index on
// the owner and then the related key in code-point order orders them: an
// owner with two thousand children reads as many junction rows as one with
// the cap. The expansion's rows are at most the cap per owner, and it
// names what the include names. PostgreSQL's executed plan counts the
// junction rows each statement reads; SQLite's plan reads each owner's
// first pairs by a search of the index, with no sort that would read them
// all first.
func includeReadsStopAtTheCapPerOwner(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		const big, perOwner = 2000, 3
		children := [][]any{}
		for i := range big {
			children = append(children, []any{fmt.Sprintf("c%04d", i), "big", "on"})
		}
		owners := []core.Key{{"big"}}
		for _, small := range []string{"s1", "s2", "s3", "s4"} {
			owners = append(owners, core.Key{small})
			children = append(children, []any{small + "-a", small, "on"}, []any{small + "-b", small, "off"})
		}
		text := func(name string) sqlColumn { return column[string](name).required() }
		b.load(t, db, sqlTable{name: "pair_children", key: []string{"id"}, columns: []sqlColumn{text("id"), text("owner_id"), text("state")}}, children)
		dbtest.Exec(t, db, "CREATE INDEX pair_children_owner ON pair_children (owner_id, "+b.dialect.CodePointOrder("id")+")", "ANALYZE")

		field := &filter.FieldSchema{
			ExternalName: "children", DataType: core.FieldTypeString, Includable: true,
			Relation: &core.RelationSchema{
				Kind: core.HasMany, JoinTable: "pair_children", SourceColumns: []string{"owner_id"}, TargetColumns: []string{"id"},
				SourceTypes: textKey(), TargetTypes: textKey(),
			},
			RelatedBy: []*filter.FieldSchema{{ExternalName: "id", Table: "pair_owners", Column: "id", DataType: core.FieldTypeString}},
		}
		want := filter.IncludeRows{
			IDs: map[string][]string{
				"big": {"c0000", "c0001", "c0002"},
				"s1":  {"s1-a", "s1-b"}, "s2": {"s2-a", "s2-b"}, "s3": {"s3-a", "s3-b"}, "s4": {"s4-a", "s4-b"},
			},
			Truncated: []string{"big"},
		}
		cap := filter.WithMaxIncludePerRelation(perOwner)
		readsAtMost := len(owners) * (perOwner + 1)

		include, err := filter.BuildIncludeQuery(field, b.dialect, owners, cap)
		require.NoError(t, err)
		assert.Equal(t, want, includeRows(t, db, include))

		expand, err := filter.BuildExpandQuery(field, b.dialect, owners, cap)
		require.NoError(t, err)
		statement := expand.SQL(`"pair_children"."state"`)
		expanded, states, err := expandedPairs(t, db, statement, expand)
		require.NoError(t, err, statement)
		assert.Equal(t, want, expanded)
		assert.Len(t, states, perOwner+2*(len(owners)-1), "no row past the cap")

		switch b.engine {
		case Postgres:
			assert.LessOrEqual(t, pgRowsRead(t, db, include.SQL, include.Args, "j"), float64(readsAtMost), include.SQL)
			assert.LessOrEqual(t, pgRowsRead(t, db, statement, expand.Args, "j"), float64(readsAtMost), statement)
		case SQLite:
			for _, query := range []struct {
				sql  string
				args []any
			}{{include.SQL, include.Args}, {statement, expand.Args}} {
				searchesEachOwnersFirstPairs(t, sqlitePlan(t, db, query.sql, query.args), "pair_children_owner")
			}
		}
	})
}

// A table column named as a column an expansion's statement computes never
// reads as either: a has-many's expansion on PostgreSQL reads the related
// rows beside its computed columns, under the table's name, so the
// statement fails as an ambiguous column reference; SQLite's computed
// columns are on the owners' rows, so its statement reads the table's own
// column and the pairs it computes. An include computes its columns apart
// from the junction's on both.
func expandReadsNoComputedColumnFromTheTable(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn { return column[string](name).required() }
		b.load(t, db, sqlTable{name: "clash_children", key: []string{"id"}, columns: []sqlColumn{
			text("id"), text("owner_id"), text("parse__rank"), text("parse__more"),
		}}, [][]any{
			{"a1", "a", "table rank", "table more"}, {"a2", "a", "table rank", "table more"}, {"a3", "a", "table rank", "table more"},
			{"b1", "b", "table rank", "table more"},
		})
		field := &filter.FieldSchema{
			ExternalName: "children", DataType: core.FieldTypeString, Includable: true,
			Relation: &core.RelationSchema{
				Kind: core.HasMany, JoinTable: "clash_children", SourceColumns: []string{"owner_id"}, TargetColumns: []string{"id"},
				SourceTypes: textKey(), TargetTypes: textKey(),
			},
			RelatedBy: []*filter.FieldSchema{{ExternalName: "id", Table: "clash_owners", Column: "id", DataType: core.FieldTypeString}},
		}
		owners := []core.Key{{"a"}, {"b"}}
		cap := filter.WithMaxIncludePerRelation(2)
		want := filter.IncludeRows{IDs: map[string][]string{"a": {"a1", "a2"}, "b": {"b1"}}, Truncated: []string{"a"}}

		include, err := filter.BuildIncludeQuery(field, b.dialect, owners, cap)
		require.NoError(t, err)
		assert.Equal(t, want, includeRows(t, db, include))

		expand, err := filter.BuildExpandQuery(field, b.dialect, owners, cap)
		require.NoError(t, err)
		statement := expand.SQL(`"clash_children"."parse__more"`)
		expanded, values, err := expandedPairs(t, db, statement, expand)
		switch b.engine {
		case SQLite:
			require.NoError(t, err, statement)
			assert.Equal(t, want, expanded)
			assert.Equal(t, []string{"table more", "table more", "table more"}, values, "the table's own column")
		default:
			require.ErrorContains(t, err, `column reference "parse__more" is ambiguous`, statement)
		}
	})
}

// expandedPairs reads statement, q's on db with one related column: the
// include its pairs name (filter.ExpandPairs) and the column's value in
// each row, or the error the statement fails with.
func expandedPairs(t *testing.T, db *sql.DB, statement string, q filter.ExpandQuery) (filter.IncludeRows, []string, error) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), statement, q.Args...)
	if err != nil {
		return filter.IncludeRows{}, nil, err
	}
	defer func() { require.NoError(t, rows.Close()) }()
	pairs := q.Pairs()
	var values []string
	for rows.Next() {
		var value string
		require.NoError(t, pairs.Scan(rows, &value), statement)
		values = append(values, value)
	}
	return pairs.Include(), values, rows.Err()
}

// pgPlanNode is a node of PostgreSQL's executed plan (EXPLAIN (ANALYZE,
// FORMAT JSON)): the rows it returned and removed, per loop, and its loops.
type pgPlanNode struct {
	Alias            string       `json:"Alias"`
	ActualRows       float64      `json:"Actual Rows"`
	ActualLoops      float64      `json:"Actual Loops"`
	RemovedByFilter  float64      `json:"Rows Removed by Filter"`
	RemovedByRecheck float64      `json:"Rows Removed by Index Recheck"`
	Plans            []pgPlanNode `json:"Plans"`
}

// rowsRead are the rows the scans of alias under n read: those they
// returned and those their filters removed, over every loop.
func (n pgPlanNode) rowsRead(alias string) float64 {
	var read float64
	if n.Alias == alias {
		read = (n.ActualRows + n.RemovedByFilter + n.RemovedByRecheck) * n.ActualLoops
	}
	for _, child := range n.Plans {
		read += child.rowsRead(alias)
	}
	return read
}

// pgRowsRead runs query on db as PostgreSQL's EXPLAIN ANALYZE and counts
// the rows its scans of alias read.
func pgRowsRead(t *testing.T, db *sql.DB, query string, args []any, alias string) float64 {
	t.Helper()
	var doc []byte
	require.NoError(t, db.QueryRowContext(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON) "+query, args...).Scan(&doc), query)
	var plans []struct {
		Plan pgPlanNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(doc, &plans), string(doc))
	require.Len(t, plans, 1)
	read := plans[0].Plan.rowsRead(alias)
	require.Positive(t, read, "the plan reads %s: %s", alias, doc)
	return read
}

// sqlitePlanNode is a line of SQLite's EXPLAIN QUERY PLAN.
type sqlitePlanNode struct {
	id, parent int64
	detail     string
}

func sqlitePlan(t *testing.T, db *sql.DB, query string, args []any) []sqlitePlanNode {
	t.Helper()
	var plan []sqlitePlanNode
	for _, row := range dbtest.QueryRows[[]any](t, db, "EXPLAIN QUERY PLAN "+query, args...) {
		id, isID := row[0].(int64)
		parent, isParent := row[1].(int64)
		detail, isDetail := row[3].(string)
		require.True(t, isID && isParent && isDetail, "a plan line is ids and text: %v", row)
		plan = append(plan, sqlitePlanNode{id: id, parent: parent, detail: detail})
	}
	return plan
}

// searchesEachOwnersFirstPairs holds that plan reads the junction (j) only
// by a search of index and that no correlated subquery, each owner's first
// pairs, sorts: a sort there would read all of an owner's pairs before its
// limit applies.
func searchesEachOwnersFirstPairs(t *testing.T, plan []sqlitePlanNode, index string) {
	t.Helper()
	lines := make([]string, len(plan))
	under := map[int64][]sqlitePlanNode{}
	for i, n := range plan {
		lines[i] = n.detail
		under[n.parent] = append(under[n.parent], n)
	}
	text := strings.Join(lines, "\n")
	assert.Contains(t, text, "SEARCH j USING COVERING INDEX "+index+" (owner_id=?)", text)
	assert.NotContains(t, text, "SCAN j", text)
	var subtree func(id int64) []string
	subtree = func(id int64) []string {
		var out []string
		for _, n := range under[id] {
			out = append(append(out, n.detail), subtree(n.id)...)
		}
		return out
	}
	correlated := 0
	for _, n := range plan {
		if !strings.HasPrefix(n.detail, "CORRELATED ") {
			continue
		}
		correlated++
		assert.NotContains(t, strings.Join(subtree(n.id), "\n"), "TEMP B-TREE", text)
	}
	assert.Positive(t, correlated, "each owner's pairs are a correlated subquery: %s", text)
}
