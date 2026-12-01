//go:build integration

package corpus

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
)

// pairField is an includable relation field over rel, its owner
// correlated on ownerTable's id.
func pairField(ownerTable string, rel *core.RelationSchema) *filter.FieldSchema {
	field := &filter.FieldSchema{
		ExternalName: "related", DataType: core.FieldTypeString, Includable: true, Relation: rel,
		RelatedBy: []*filter.FieldSchema{{ExternalName: "id", Table: ownerTable, Column: "id", DataType: core.FieldTypeString}},
	}
	return field
}

// hasManyOf is a has-many of table's rows, keyed by id, by their owner_id.
func hasManyOf(table string) *core.RelationSchema {
	rel := &core.RelationSchema{
		Kind: core.HasMany, JoinTable: table, SourceColumns: []string{"owner_id"}, TargetColumns: []string{"id"},
		SourceTypes: textKey(), TargetTypes: textKey(),
	}
	return rel
}

// manyToManyOf pairs owners with target's rows, keyed by id, through
// pairs' owner_id and target_id.
func manyToManyOf(pairs, target string) *core.RelationSchema {
	rel := &core.RelationSchema{
		Kind: core.ManyToMany, JoinTable: pairs, SourceColumns: []string{"owner_id"}, TargetColumns: []string{"target_id"},
		SourceTypes: textKey(), TargetTypes: textKey(), TargetTable: target, TargetKeys: []string{"id"},
	}
	return rel
}

// belongsToOf is a belongs-to of child's rows to parent's by their
// owner_id, as quarry reads its expansion: a many-to-many through the
// child's own table, from its id to the parent's key its owner_id holds.
func belongsToOf(child, parent string) *core.RelationSchema {
	rel := &core.RelationSchema{
		Kind: core.ManyToMany, JoinTable: child, SourceColumns: []string{"id"}, OwnerKey: []string{"id"}, TargetColumns: []string{"owner_id"},
		SourceTypes: textKey(), TargetTypes: textKey(), TargetTable: parent, TargetKeys: []string{"id"},
	}
	return rel
}

// An include and an expansion read each owner's pairs only to the cap and
// one past it, however many the owner has, where the junction's index on
// the owner and then the related key in code-point order orders them: an
// owner with two thousand children or pairs reads as many junction rows as
// one with the cap, and a belongs-to reads each owner's one row by its
// key. The expansion's rows are at most the cap per owner, and it names
// what the include names. PostgreSQL's executed plan counts the rows each
// statement reads of each table, an expansion reading each related row
// once, with the pair that names it, under any alias; SQLite's plan
// reads each owner's first pairs by a search of the index, with no sort
// that would read them all first, and every other table by a search.
// CockroachDB's plan is not held: it decorrelates each owner's LATERAL
// read into a window over a lookup join of every pair the page's owners
// have, so its statements read the big owner's two thousand.
func includeReadsStopAtTheCapPerOwner(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		const big, perOwner = 2000, 3
		// parents holds rows no child names, so that a belongs-to reads
		// its parents by key from a table larger than the page.
		owners, parents := []core.Key{{"big"}}, [][]any{{"big"}}
		var children, targets, pairs [][]any
		for i := range big {
			id := fmt.Sprintf("c%04d", i)
			children = append(children, []any{id, "big", "on"})
			targets = append(targets, []any{id})
			pairs = append(pairs, []any{"big", id})
			parents = append(parents, []any{fmt.Sprintf("p%04d", i)})
		}
		for _, small := range []string{"s1", "s2", "s3", "s4"} {
			owners, parents = append(owners, core.Key{small}), append(parents, []any{small})
			children = append(children, []any{small + "-a", small, "on"}, []any{small + "-b", small, "off"})
			pairs = append(pairs, []any{small, "c0001"}, []any{small, "c0000"})
		}
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		b.load(t, db, sqlTable{name: "pair_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, parents)
		b.load(t, db, sqlTable{name: "pair_children", key: []string{"id"}, columns: []sqlColumn{text("id"), text("owner_id"), text("state")}}, children)
		b.load(t, db, sqlTable{name: "pair_targets", key: []string{"id"}, columns: []sqlColumn{text("id")}}, targets)
		b.load(t, db, sqlTable{name: "pair_owner_targets", columns: []sqlColumn{text("owner_id"), text("target_id")}}, pairs)
		dbtest.Exec(t, db,
			"CREATE INDEX pair_children_owner ON pair_children (owner_id, "+b.codePointIndexed("id")+")",
			"CREATE INDEX pair_owner_targets_owner ON pair_owner_targets (owner_id, "+b.codePointIndexed("target_id")+")",
			// CockroachDB analyzes a table it is named.
			"ANALYZE pair_owners", "ANALYZE pair_children", "ANALYZE pair_targets", "ANALYZE pair_owner_targets")
		// The statements are typed by the tables' catalog, as a provider's
		// are: CockroachDB's dialect compares no text key column without it.
		b = b.typed(t, db)

		ownChildren := map[string][]string{
			"big": {"c0000", "c0001", "c0002"},
			"s1":  {"s1-a", "s1-b"}, "s2": {"s2-a", "s2-b"}, "s3": {"s3-a", "s3-b"}, "s4": {"s4-a", "s4-b"},
		}
		pairedTargets := map[string][]string{
			"big": {"c0000", "c0001", "c0002"},
			"s1":  {"c0000", "c0001"}, "s2": {"c0000", "c0001"}, "s3": {"c0000", "c0001"}, "s4": {"c0000", "c0001"},
		}
		for _, tc := range []struct {
			name    string
			field   *filter.FieldSchema
			owners  []core.Key
			columns []filter.ExpandColumn
			want    filter.IncludeRows
			// table is the expansion's table; junction what the expansion's
			// statement reads the pairs under on PostgreSQL.
			table, junction string
			// search is how SQLite's plan reads each owner's first pairs.
			search string
		}{
			{
				name: "has-many", field: pairField("pair_owners", hasManyOf("pair_children")), owners: owners,
				columns: []filter.ExpandColumn{{Name: "state", Term: `"pair_children"."state"`}},
				want:    filter.IncludeRows{IDs: ownChildren, Truncated: []string{"big"}},
				table:   "pair_children", junction: "pair_children",
				search: "SEARCH j USING COVERING INDEX pair_children_owner (owner_id=?)",
			},
			{
				name: "many-to-many", field: pairField("pair_owners", manyToManyOf("pair_owner_targets", "pair_targets")), owners: owners,
				columns: []filter.ExpandColumn{{Name: "id", Term: `"pair_targets"."id"`}},
				want:    filter.IncludeRows{IDs: pairedTargets, Truncated: []string{"big"}},
				table:   "pair_targets", junction: "j",
				search: "SEARCH j USING COVERING INDEX pair_owner_targets_owner (owner_id=?)",
			},
			{
				name: "belongs-to", field: pairField("pair_children", belongsToOf("pair_children", "pair_owners")),
				owners:  []core.Key{{"c0000"}, {"c1999"}, {"s1-a"}, {"s4-b"}},
				columns: []filter.ExpandColumn{{Name: "id", Term: `"pair_owners"."id"`}},
				want:    filter.IncludeRows{IDs: map[string][]string{"c0000": {"big"}, "c1999": {"big"}, "s1-a": {"s1"}, "s4-b": {"s4"}}},
				table:   "pair_owners", junction: "j",
				search: "SEARCH j USING INDEX sqlite_autoindex_pair_children_1 (id=?)",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				capped := filter.WithMaxIncludePerRelation(perOwner)
				readsAtMost := float64(len(tc.owners) * (perOwner + 1))
				rows := 0
				for _, ids := range tc.want.IDs {
					rows += len(ids)
				}

				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, tc.owners, capped)
				require.NoError(t, err)
				assert.Equal(t, tc.want, includeRows(t, db, include))

				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, tc.owners, tc.columns, capped)
				require.NoError(t, err)
				expanded, values, err := expandedPairs(t, db, expand, len(tc.columns))
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, tc.want, expanded)
				assert.Len(t, values, rows, "no row past the cap")

				switch b.engine {
				case Postgres:
					assert.LessOrEqual(t, pgRowsRead(t, db, include.SQL, include.Args, "j"), readsAtMost, include.SQL)
					pairsRead := pgRowsRead(t, db, expand.SQL, expand.Args, tc.junction)
					assert.LessOrEqual(t, pairsRead, readsAtMost, expand.SQL)
					if tc.junction != tc.table {
						// Each pair the expansion keeps, and each truncated
						// owner's one past the cap, looks its related row up
						// once by key, and a lookup reads that row alone.
						// Loops are exact on every server version; rows per
						// loop are rounded before PostgreSQL 18 (rowsRead).
						plan := pgPlan(t, db, expand.SQL, expand.Args)
						lookups := plan.relationLoops(tc.table)
						pairsNamed := float64(rows + len(tc.want.Truncated))
						assert.LessOrEqual(t, lookups, pairsNamed,
							"each related row looked up once, by the pair naming it: %s", expand.SQL)
						assert.LessOrEqual(t, plan.relationRowsRead(tc.table), lookups,
							"each lookup reads its related row alone: %s", expand.SQL)
					}
				case SQLite:
					// A has-many's include reads the junction's rows of its
					// pairs (pair__); any other names its target rows by key,
					// as its expansion reads them.
					named := "pair__"
					if tc.field.Relation.TargetTable != "" {
						named = tc.table
					}
					includePlan := sqlitePlanNodes(t, db, include.SQL, include.Args)
					searchesEachOwnersFirstPairs(t, includePlan, tc.search)
					searchesOnly(t, includePlan, named)
					expandPlan := sqlitePlanNodes(t, db, expand.SQL, expand.Args)
					searchesEachOwnersFirstPairs(t, expandPlan, tc.search)
					searchesOnly(t, expandPlan, tc.table)
				}
			})
		}
	})
}

// codePointIndexed is column as an index orders it in the include's order
// (CodePointOrder). CockroachDB's is the column itself: it orders a STRING
// by code point and reads the include's cast of a STRING as the column,
// while it keeps `((id)::STRING)` as an expression index on (id), from
// which its optimizer takes no ordering or span, so the include would scan
// the junction whole.
func (b sqlBackend) codePointIndexed(column string) string {
	if b.engine == Cockroach {
		return column
	}
	order := b.dialect.CodePointOrder(column)
	return order
}

// An include and an expansion read a related table of a page or two by
// its key, as they read a large one: SQLite runs each owner's list of
// first pairs once, then searches the table for each row the list names.
// Left the join order, its planner scans a table that small and runs each
// owner's list again for every row it reads (sqliteListed). Each term reads
// a bare id, which names the related table's column alone. PostgreSQL's
// and CockroachDB's plans are not held: a planner reads a table of one
// page whole where a search would read that page anyway.
func includeReadsSmallTablesByKey(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		const owners, targets = 25, 8
		var keys, children []core.Key
		var ownerRows, childRows, targetRows, pairs [][]any
		ownChildren, pairedTargets, childOwners := map[string][]string{}, map[string][]string{}, map[string][]string{}
		for i := range targets {
			targetRows = append(targetRows, []any{fmt.Sprintf("t%d", i)})
		}
		for i := range owners {
			id := fmt.Sprintf("o%02d", i)
			keys = append(keys, core.Key{id})
			ownerRows = append(ownerRows, []any{id})
			own := []string{id + "-a", id + "-b"}
			childRows = append(childRows, []any{own[0], id}, []any{own[1], id})
			children = append(children, core.Key{own[0]})
			ownChildren[id] = own
			childOwners[own[0]] = []string{id}
			paired := []string{fmt.Sprintf("t%d", i%targets), fmt.Sprintf("t%d", (i+3)%targets)}
			slices.Sort(paired)
			pairs = append(pairs, []any{id, paired[0]}, []any{id, paired[1]})
			pairedTargets[id] = paired
		}
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		b.load(t, db, sqlTable{name: "small_owners", key: []string{"id"}, columns: []sqlColumn{text("id")}}, ownerRows)
		b.load(t, db, sqlTable{name: "small_children", key: []string{"id"}, columns: []sqlColumn{text("id"), text("owner_id")}}, childRows)
		b.load(t, db, sqlTable{name: "small_targets", key: []string{"id"}, columns: []sqlColumn{text("id")}}, targetRows)
		b.load(t, db, sqlTable{name: "small_pairs", columns: []sqlColumn{text("owner_id"), text("target_id")}}, pairs)
		dbtest.Exec(t, db,
			"CREATE INDEX small_children_owner ON small_children (owner_id, "+b.codePointIndexed("id")+")",
			"CREATE INDEX small_pairs_owner ON small_pairs (owner_id, "+b.codePointIndexed("target_id")+")",
			"ANALYZE small_owners", "ANALYZE small_children", "ANALYZE small_targets", "ANALYZE small_pairs")
		// The statements are typed by the tables' catalog, as a provider's
		// are: CockroachDB's dialect compares no text key column without it.
		b = b.typed(t, db)
		for _, tc := range []struct {
			name   string
			field  *filter.FieldSchema
			owners []core.Key
			want   map[string][]string
			// table is the expansion's table; named what SQLite's include
			// reads by key: a has-many's junction rows (pair__), any other
			// relation's target rows.
			table, named string
		}{
			{name: "has-many", field: pairField("small_owners", hasManyOf("small_children")), owners: keys, want: ownChildren, table: "small_children", named: "pair__"},
			{name: "many-to-many", field: pairField("small_owners", manyToManyOf("small_pairs", "small_targets")), owners: keys, want: pairedTargets, table: "small_targets", named: "small_targets"},
			{name: "belongs-to", field: pairField("small_children", belongsToOf("small_children", "small_owners")), owners: children, want: childOwners, table: "small_owners", named: "small_owners"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				capped := filter.WithMaxIncludePerRelation(10)
				want := filter.IncludeRows{IDs: tc.want}
				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, tc.owners, capped)
				require.NoError(t, err)
				assert.Equal(t, want, includeRows(t, db, include))

				columns := []filter.ExpandColumn{{Name: "id", Term: "id"}}
				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, tc.owners, columns, capped)
				require.NoError(t, err)
				expanded, values, err := expandedPairs(t, db, expand, len(columns))
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, want, expanded)
				var named, read []string
				for _, ids := range tc.want {
					named = append(named, ids...)
				}
				for _, row := range values {
					read = append(read, row[0])
				}
				assert.ElementsMatch(t, named, read, "a term's bare id is the related row's: %s", expand.SQL)

				if b.engine != SQLite {
					return
				}
				searchesOnly(t, sqlitePlanNodes(t, db, include.SQL, include.Args), tc.named)
				searchesOnly(t, sqlitePlanNodes(t, db, expand.SQL, expand.Args), tc.table)
			})
		}
	})
}

// An owner a page names twice is read, and named, once: its pairs once in
// the include, its related rows once in the expansion.
func includeReadsEachOwnerOnce(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		b.load(t, db, sqlTable{name: "once_children", key: []string{"id"}, columns: []sqlColumn{text("id"), text("owner_id")}},
			[][]any{{"a1", "a"}, {"a2", "a"}, {"b1", "b"}})
		b.load(t, db, sqlTable{name: "once_targets", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"k1"}, {"k2"}})
		b.load(t, db, sqlTable{name: "once_pairs", columns: []sqlColumn{text("owner_id"), text("target_id")}},
			[][]any{{"a", "k1"}, {"a", "k2"}, {"b", "k2"}})
		b = b.typed(t, db)
		owners := []core.Key{{"a"}, {"b"}, {"a"}, {"b"}, {"a"}}
		for _, tc := range []struct {
			name    string
			field   *filter.FieldSchema
			columns []filter.ExpandColumn
			want    map[string][]string
		}{
			{"has-many", pairField("once_owners", hasManyOf("once_children")), []filter.ExpandColumn{{Name: "id", Term: `"once_children"."id"`}},
				map[string][]string{"a": {"a1", "a2"}, "b": {"b1"}}},
			{"many-to-many", pairField("once_owners", manyToManyOf("once_pairs", "once_targets")), []filter.ExpandColumn{{Name: "id", Term: `"once_targets"."id"`}},
				map[string][]string{"a": {"k1", "k2"}, "b": {"k2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, owners)
				require.NoError(t, err)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, includeRows(t, db, include))
				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, owners, tc.columns)
				require.NoError(t, err)
				expanded, values, err := expandedPairs(t, db, expand, 1)
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, expanded)
				assert.Len(t, values, 3, "each related row once an owner")
			})
		}
	})
}

// An include and an expansion find integer owners whose pairs TEXT columns
// hold, by the columns' text: on SQLite an owner read back from its JSON
// array compares as a bound parameter does, under the column's affinity,
// and on PostgreSQL it binds as its canonical text, which the column reads.
func includeReadsIntegerOwnersOfTextColumns(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		b.load(t, db, sqlTable{name: "counted_children", key: []string{"id"}, columns: []sqlColumn{text("id"), text("owner_id")}},
			[][]any{{"c1", "1"}, {"c2", "1"}, {"c3", "2"}})
		b.load(t, db, sqlTable{name: "counted_targets", key: []string{"id"}, columns: []sqlColumn{text("id")}}, [][]any{{"k1"}, {"k2"}})
		b.load(t, db, sqlTable{name: "counted_pairs", columns: []sqlColumn{text("owner_id"), text("target_id")}},
			[][]any{{"1", "k1"}, {"1", "k2"}, {"2", "k2"}})
		b = b.typed(t, db)
		integerOwners := func(rel *core.RelationSchema) *filter.FieldSchema {
			rel.SourceTypes = []core.TypeInfo{{Type: core.FieldTypeInt, NumberKind: reflect.Int64}}
			field := pairField("counted_owners", rel)
			field.RelatedBy[0].DataType, field.RelatedBy[0].NumberKind = core.FieldTypeInt, reflect.Int64
			return field
		}
		owners := []core.Key{{int64(1)}, {int64(2)}}
		for _, tc := range []struct {
			name    string
			field   *filter.FieldSchema
			columns []filter.ExpandColumn
			want    map[string][]string
		}{
			{"has-many", integerOwners(hasManyOf("counted_children")), []filter.ExpandColumn{{Name: "id", Term: `"counted_children"."id"`}},
				map[string][]string{"1": {"c1", "c2"}, "2": {"c3"}}},
			{"many-to-many", integerOwners(manyToManyOf("counted_pairs", "counted_targets")), []filter.ExpandColumn{{Name: "id", Term: `"counted_targets"."id"`}},
				map[string][]string{"1": {"k1", "k2"}, "2": {"k2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, owners)
				require.NoError(t, err)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, includeRows(t, db, include))
				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, owners, tc.columns)
				require.NoError(t, err)
				expanded, _, err := expandedPairs(t, db, expand, 1)
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, expanded)
			})
		}
	})
}

// An expansion's columns read the related table as the target's own
// statements do, whichever relation reaches it: a computed column naming
// the table's columns bare reads the related row's, though the owner's
// table, the junction and the target share those names, and on
// PostgreSQL a system column (xmin) and the whole row (to_jsonb) read the
// table itself, the whole row holding the table's columns alone. A row
// tenant's owner row, joined to read its tenant, leaves the names alone
// too.
func expandReadsTermsReadTheTableAlone(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		shared := func(name string, columns ...sqlColumn) sqlTable {
			table := sqlTable{name: name, key: []string{"id"}, columns: append([]sqlColumn{text("id"), text("tenant_id"), text("title")}, columns...)}
			return table
		}
		b.load(t, db, shared("bare_owners"), [][]any{{"o1", "t1", "Owner One"}, {"o2", "t1", "Owner Two"}})
		b.load(t, db, shared("bare_children", text("owner_id")),
			[][]any{{"c1", "t1", "Child One", "o1"}, {"c2", "t1", "Child Two", "o1"}, {"c3", "t1", "Child Three", "o2"}})
		b.load(t, db, shared("bare_targets"), [][]any{{"k1", "t1", "Target One"}, {"k2", "t1", "Target Two"}})
		b.load(t, db, sqlTable{name: "bare_pairs", columns: []sqlColumn{text("owner_id"), text("target_id"), text("tenant_id"), text("title")}},
			[][]any{{"o1", "k1", "t1", "Pair"}, {"o1", "k2", "t1", "Pair"}, {"o2", "k1", "t1", "Pair"}})
		b = b.typed(t, db)

		// terms are the columns read of table: its key, its title lowered
		// through a bare column name, and on PostgreSQL whether xmin reads
		// and how many columns the whole row holds.
		terms := func(table string) []filter.ExpandColumn {
			columns := []filter.ExpandColumn{{Name: "id", Term: `"` + table + `"."id"`}, {Name: "label", Term: `lower(title) AS "label"`}}
			if b.engine == Postgres {
				columns = append(columns,
					filter.ExpandColumn{Name: "versioned", Term: `CAST(CAST("` + table + `".xmin AS TEXT) IS NOT NULL AS TEXT) AS "versioned"`},
					filter.ExpandColumn{Name: "width", Term: `CAST((SELECT count(*) FROM jsonb_object_keys(to_jsonb("` + table + `"))) AS TEXT) AS "width"`})
			}
			return columns
		}
		// read is the expansion's rows' columns after the key, by key.
		read := func(t *testing.T, field *filter.FieldSchema, owners []core.Key, table string, opts ...filter.IncludeQueryOption) map[string][]string {
			t.Helper()
			columns := terms(table)
			q, err := filter.BuildExpandQuery(field, b.dialect, owners, columns, opts...)
			require.NoError(t, err)
			_, values, err := expandedPairs(t, db, q, len(columns))
			require.NoError(t, err, q.SQL)
			out := make(map[string][]string, len(values))
			for _, row := range values {
				out[row[0]] = row[1:]
			}
			return out
		}
		row := func(label string, width int) []string {
			values := []string{label}
			if b.engine == Postgres {
				values = append(values, "true", fmt.Sprint(width))
			}
			return values
		}
		children := map[string][]string{"c1": row("child one", 4), "c2": row("child two", 4), "c3": row("child three", 4)}
		targets := map[string][]string{"k1": row("target one", 3), "k2": row("target two", 3)}
		parents := map[string][]string{"o1": row("owner one", 3), "o2": row("owner two", 3)}
		owners := []core.Key{{"o1"}, {"o2"}}

		assert.Equal(t, children, read(t, pairField("bare_owners", hasManyOf("bare_children")), owners, "bare_children"), "a has-many")
		assert.Equal(t, targets, read(t, pairField("bare_owners", manyToManyOf("bare_pairs", "bare_targets")), owners, "bare_targets"), "a many-to-many")
		assert.Equal(t, parents, read(t, pairField("bare_children", belongsToOf("bare_children", "bare_owners")), []core.Key{{"c1"}, {"c2"}, {"c3"}}, "bare_owners"),
			"a belongs-to")

		owner := &filter.ResourceSchema{Name: "bare_owners", Fields: map[string]*filter.FieldSchema{
			"id":        {ExternalName: "id", Column: "id", DataType: core.FieldTypeString},
			"tenant_id": {ExternalName: "tenant_id", Column: "tenant_id", DataType: core.FieldTypeString},
		}}
		rowTenant := []filter.IncludeQueryOption{filter.WithIncludeRelationScope(filter.RelationScope{RowTenant: "tenant_id"}), filter.WithIncludeOwner(owner)}
		hasMany := hasManyOf("bare_children")
		hasMany.TenantColumn, hasMany.OwnerKey = "tenant_id", []string{"id"}
		assert.Equal(t, children, read(t, pairField("bare_owners", hasMany), owners, "bare_children", rowTenant...), "a has-many in the owner row's tenant")
		manyToMany := manyToManyOf("bare_pairs", "bare_targets")
		manyToMany.TenantColumn, manyToMany.OwnerKey = "tenant_id", []string{"id"}
		assert.Equal(t, targets, read(t, pairField("bare_owners", manyToMany), owners, "bare_targets", rowTenant...), "a many-to-many in the owner row's tenant")
	})
}

// A table column named as a column an expansion's statement computes never
// reads as either: an expansion refuses to read a column of such a name,
// and the table's own columns of those names, unread, leave its pairs and
// rows alone, whichever relation reads them: a has-many's table, and a
// many-to-many's and a belongs-to's junction and target, whose columns
// PostgreSQL reads beside the ones it computes.
func expandReadsTableColumnsOfComputedNames(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		q := b.dialect.QuoteIdent
		// computed are the names of the columns the statements compute, a
		// column of each on every table holding "x", no row's key.
		computed := []string{"quarry__target", "quarry__target_o", "quarry__owner", "quarry__rank", "quarry__more", "quarry__pair"}
		table := func(name string, key []string, columns ...string) sqlTable {
			out := sqlTable{name: name, key: key}
			for _, c := range append(columns, computed...) {
				out.columns = append(out.columns, column[string](c).required())
			}
			return out
		}
		row := func(values ...any) []any {
			for range computed {
				values = append(values, "x")
			}
			return values
		}
		id := []string{"id"}
		b.load(t, db, table("clash_owners", id, "id", "state"), [][]any{row("a", "on"), row("b", "off")})
		b.load(t, db, table("clash_children", id, "id", "owner_id", "state"),
			[][]any{row("a1", "a", "on"), row("a2", "a", "off"), row("a3", "a", "on"), row("b1", "b", "off")})
		b.load(t, db, table("clash_targets", id, "id", "state"), [][]any{row("k1", "on"), row("k2", "off"), row("k3", "on")})
		b.load(t, db, table("clash_pairs", nil, "owner_id", "target_id"), [][]any{row("a", "k1"), row("a", "k2"), row("a", "k3"), row("b", "k2")})
		b = b.typed(t, db)
		capped := filter.WithMaxIncludePerRelation(2)

		for _, tc := range []struct {
			name   string
			field  *filter.FieldSchema
			owners []core.Key
			// table is the related rows'; states are their state column's
			// values in the expansion's order.
			table  string
			want   filter.IncludeRows
			states [][]string
		}{
			{
				name: "has-many", field: pairField("clash_owners", hasManyOf("clash_children")), owners: []core.Key{{"a"}, {"b"}}, table: "clash_children",
				want:   filter.IncludeRows{IDs: map[string][]string{"a": {"a1", "a2"}, "b": {"b1"}}, Truncated: []string{"a"}},
				states: [][]string{{"on"}, {"off"}, {"off"}},
			},
			{
				name: "many-to-many", field: pairField("clash_owners", manyToManyOf("clash_pairs", "clash_targets")), owners: []core.Key{{"a"}, {"b"}}, table: "clash_targets",
				want:   filter.IncludeRows{IDs: map[string][]string{"a": {"k1", "k2"}, "b": {"k2"}}, Truncated: []string{"a"}},
				states: [][]string{{"on"}, {"off"}, {"off"}},
			},
			{
				name: "belongs-to", field: pairField("clash_children", belongsToOf("clash_children", "clash_owners")), owners: []core.Key{{"a1"}, {"b1"}}, table: "clash_owners",
				want:   filter.IncludeRows{IDs: map[string][]string{"a1": {"a"}, "b1": {"b"}}},
				states: [][]string{{"on"}, {"off"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, tc.owners, capped)
				require.NoError(t, err)
				assert.Equal(t, tc.want, includeRows(t, db, include))

				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, tc.owners, []filter.ExpandColumn{{Name: "state", Term: q(tc.table) + "." + q("state")}}, capped)
				require.NoError(t, err)
				expanded, values, err := expandedPairs(t, db, expand, 1)
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, tc.want, expanded)
				assert.Equal(t, tc.states, values, "the table's own column")

				_, err = filter.BuildExpandQuery(tc.field, b.dialect, tc.owners, []filter.ExpandColumn{{Name: "quarry__more", Term: q(tc.table) + "." + q("quarry__more")}}, capped)
				require.ErrorContains(t, err, "begins with quarry__")
			})
		}
	})
}

// On PostgreSQL the owners bind as their key columns alone, each of its
// column's own type: a junction holding a NOT NULL domain column the key
// does not name, which a row of the junction's whole type would fail,
// includes and expands, and so does a key column of a domain type, which
// pgx binds by text. A key set of several columns binds the same way, and
// a date or an integer key a text column holds binds as that text.
func includeReadsKeyColumnsAlone(t *testing.T, engine Engine) {
	runInExecModes(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		dbtest.Exec(t, db, "CREATE DOMAIN key_code AS text NOT NULL", "CREATE DOMAIN key_note AS text NOT NULL")
		code := func(name string) sqlColumn {
			code := column[string](name).holding(Postgres, "key_code").holding(Cockroach, "key_code")
			return code
		}
		note := column[string]("note").holding(Postgres, "key_note").holding(Cockroach, "key_note")
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		b.load(t, db, sqlTable{name: "key_children", key: []string{"id"}, columns: []sqlColumn{text("id"), code("owner_id"), note}},
			[][]any{{"a1", "a", "n"}, {"a2", "a", "n"}, {"b1", "b", "n"}})
		b.load(t, db, sqlTable{name: "key_targets", key: []string{"id"}, columns: []sqlColumn{text("id"), note}}, [][]any{{"k1", "n"}, {"k2", "n"}})
		b.load(t, db, sqlTable{name: "key_pairs", columns: []sqlColumn{code("owner_id"), text("target_id"), note}},
			[][]any{{"a", "k1", "n"}, {"b", "k1", "n"}, {"b", "k2", "n"}})
		b = b.typed(t, db)
		owners := []core.Key{{"a"}, {"b"}}
		for _, tc := range []struct {
			name    string
			field   *filter.FieldSchema
			columns []filter.ExpandColumn
			want    map[string][]string
		}{
			{"has-many", pairField("key_owners", hasManyOf("key_children")), []filter.ExpandColumn{{Name: "note", Term: `"key_children"."note"`}},
				map[string][]string{"a": {"a1", "a2"}, "b": {"b1"}}},
			{"many-to-many", pairField("key_owners", manyToManyOf("key_pairs", "key_targets")), []filter.ExpandColumn{{Name: "note", Term: `"key_targets"."note"`}},
				map[string][]string{"a": {"k1"}, "b": {"k1", "k2"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				include, err := filter.BuildIncludeQuery(tc.field, b.dialect, owners)
				require.NoError(t, err)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, includeRows(t, db, include))
				expand, err := filter.BuildExpandQuery(tc.field, b.dialect, owners, tc.columns)
				require.NoError(t, err)
				expanded, _, err := expandedPairs(t, db, expand, 1)
				require.NoError(t, err, expand.SQL)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, expanded)
			})
		}
		t.Run("a key set of several columns", func(t *testing.T) {
			var args []any
			bind := func(v any) string {
				args = append(args, v)
				bind := b.dialect.Placeholder(len(args))
				return bind
			}
			in, err := b.dialect.KeyIn("key_pairs", "key_pairs", []string{"owner_id", "target_id"}, []core.TypeInfo{{Type: core.FieldTypeString}, {Type: core.FieldTypeString}},
				[]core.Key{{"b", "k2"}, {"a", "k1"}}, true, bind)
			require.NoError(t, err)
			got := dbtest.QueryRows[[]any](t, db, `SELECT owner_id, target_id FROM key_pairs WHERE `+in+` ORDER BY owner_id, target_id`, args...)
			assert.Equal(t, [][]any{{"a", "k1"}, {"b", "k2"}}, got)
		})
		// A date and an integer key whose columns are text: each owner's
		// value binds as the text the column holds.
		t.Run("keys a text column holds", func(t *testing.T) {
			dbtest.Exec(t, db, "CREATE TABLE text_children (id text PRIMARY KEY, day text NOT NULL, num text NOT NULL)",
				"INSERT INTO text_children VALUES ('c1', '2026-01-02', '7'), ('c2', '2026-01-02', '8'), ('c3', '2026-01-03', '7')")
			b = b.typed(t, db)
			for _, tc := range []struct {
				column string
				key    core.TypeInfo
				owners []core.Key
				want   map[string][]string
			}{
				{"day", core.TypeInfo{Type: core.FieldTypeDate}, []core.Key{{"2026-01-02"}, {"2026-01-04"}}, map[string][]string{"2026-01-02": {"c1", "c2"}}},
				{"num", core.TypeInfo{Type: core.FieldTypeInt, NumberKind: reflect.Int64}, []core.Key{{int64(7)}}, map[string][]string{"7": {"c1", "c3"}}},
			} {
				rel := hasManyOf("text_children")
				rel.SourceColumns, rel.SourceTypes = []string{tc.column}, []core.TypeInfo{tc.key}
				field := pairField("text_owners", rel)
				field.RelatedBy[0].DataType = tc.key.Type
				include, err := filter.BuildIncludeQuery(field, b.dialect, tc.owners)
				require.NoError(t, err)
				assert.Equal(t, filter.IncludeRows{IDs: tc.want}, includeRows(t, db, include), tc.column)
			}
		})
	})
}

// On SQLite an include and an expansion read the related rows by their key
// as the key columns compare, by their own collation, as the relation's
// join admits the pairs: a pair spelled "w1"/"abc" names the target row
// "W1"/"ABC" of a NOCASE key, which both read and name by the row's own
// spelling, the key's index serving the lookup.
func expandReadsTargetKeyCollation(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		nocase := func(name string) sqlColumn {
			nocase := text(name).holding(SQLite, "TEXT COLLATE NOCASE")
			return nocase
		}
		b.load(t, db, sqlTable{name: "nocase_stock", key: []string{"warehouse", "code"}, columns: []sqlColumn{nocase("warehouse"), nocase("code"), text("qty")}},
			[][]any{{"W1", "ABC", "1"}, {"W1", "DEF", "2"}, {"W2", "ABC", "3"}})
		b.load(t, db, sqlTable{name: "nocase_pairs", columns: []sqlColumn{text("owner_id"), text("warehouse_id"), text("sku")}},
			[][]any{{"o1", "w1", "abc"}, {"o1", "W1", "DEF"}, {"o2", "W2", "abc"}})
		field := pairField("nocase_owners", &core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "nocase_pairs", SourceColumns: []string{"owner_id"}, SourceTypes: textKey(),
			TargetColumns: []string{"warehouse_id", "sku"}, TargetTypes: []core.TypeInfo{{Type: core.FieldTypeString}, {Type: core.FieldTypeString}},
			TargetTable: "nocase_stock", TargetKeys: []string{"warehouse", "code"},
		})
		owners := []core.Key{{"o1"}, {"o2"}}

		named := filter.IncludeRows{IDs: map[string][]string{"o1": {`["W1","ABC"]`, `["W1","DEF"]`}, "o2": {`["W2","ABC"]`}}}
		include, err := filter.BuildIncludeQuery(field, b.dialect, owners)
		require.NoError(t, err)
		assert.Equal(t, named, includeRows(t, db, include), "the include names each row by its own key")
		searchesOnly(t, sqlitePlanNodes(t, db, include.SQL, include.Args), "nocase_stock")

		expand, err := filter.BuildExpandQuery(field, b.dialect, owners, []filter.ExpandColumn{{Name: "qty", Term: `"nocase_stock"."qty"`}})
		require.NoError(t, err)
		expanded, values, err := expandedPairs(t, db, expand, 1)
		require.NoError(t, err, expand.SQL)
		assert.Equal(t, named, expanded, "the expansion names each row by its own key")
		assert.Equal(t, [][]string{{"1"}, {"2"}, {"3"}}, values)
		searchesOnly(t, sqlitePlanNodes(t, db, expand.SQL, expand.Args), "nocase_stock")
	})
}

// The owner's text an include and an expansion name it by is its key's
// canonical text, read through the storage its key column declares: an
// inet key stored as PostgreSQL's inet reads as its address
// ("10.0.0.1"), not inet's own text ("10.0.0.1/32").
func includeReadsOwnerTextOfDeclaredStorage(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		db := b.db(t)
		text := func(name string) sqlColumn {
			text := column[string](name).required()
			return text
		}
		addr := column[core.Inet]("owner_id").required()
		b.load(t, db, sqlTable{name: "inet_children", key: []string{"id"}, columns: []sqlColumn{text("id"), addr}},
			[][]any{{"c1", "10.0.0.1"}, {"c2", "10.0.0.1"}, {"c3", "192.168.0.0/16"}})
		b = b.typed(t, db)
		inet := core.TypeInfo{Type: core.FieldTypeInet, SQLType: core.SQLInet}
		rel := &core.RelationSchema{
			Kind: core.HasMany, JoinTable: "inet_children", SourceColumns: []string{"owner_id"}, TargetColumns: []string{"id"},
			SourceTypes: []core.TypeInfo{inet}, TargetTypes: textKey(),
		}
		field := &filter.FieldSchema{
			ExternalName: "children", DataType: core.FieldTypeString, Includable: true, Relation: rel,
			RelatedBy: []*filter.FieldSchema{{ExternalName: "addr", Table: "inet_owners", Column: "addr", DataType: core.FieldTypeInet}},
		}
		owners := []core.Key{{"10.0.0.1"}, {"192.168.0.0/16"}}
		want := filter.IncludeRows{IDs: map[string][]string{"10.0.0.1": {"c1", "c2"}, "192.168.0.0/16": {"c3"}}}

		include, err := filter.BuildIncludeQuery(field, b.dialect, owners)
		require.NoError(t, err)
		assert.Equal(t, want, includeRows(t, db, include))
		expand, err := filter.BuildExpandQuery(field, b.dialect, owners, []filter.ExpandColumn{{Name: "id", Term: `"inet_children"."id"`}})
		require.NoError(t, err)
		expanded, _, err := expandedPairs(t, db, expand, 1)
		require.NoError(t, err, expand.SQL)
		assert.Equal(t, want, expanded)
	})
}

// expandedPairs reads q's statement on db, each row's n columns read as
// text: the include its pairs name (filter.ExpandPairs) and each row's
// columns, or the error the statement fails with.
func expandedPairs(t *testing.T, db *sql.DB, q filter.ExpandQuery, n int) (filter.IncludeRows, [][]string, error) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), q.SQL, q.Args...)
	if err != nil {
		return filter.IncludeRows{}, nil, err
	}
	defer func() { require.NoError(t, rows.Close()) }()
	pairs := q.Pairs()
	var values [][]string
	for rows.Next() {
		row := make([]string, n)
		dest := make([]any, n)
		for i := range row {
			dest[i] = &row[i]
		}
		require.NoError(t, pairs.Scan(rows, dest...), q.SQL)
		values = append(values, row)
	}
	include := pairs.Include()
	err = rows.Err()
	return include, values, err
}

// pgPlanNode is a node of PostgreSQL's executed plan (EXPLAIN (ANALYZE,
// FORMAT JSON)): the rows it returned and removed, per loop, and its loops.
type pgPlanNode struct {
	Alias            string       `json:"Alias"`
	Relation         string       `json:"Relation Name"`
	ActualRows       float64      `json:"Actual Rows"`
	ActualLoops      float64      `json:"Actual Loops"`
	RemovedByFilter  float64      `json:"Rows Removed by Filter"`
	RemovedByRecheck float64      `json:"Rows Removed by Index Recheck"`
	Plans            []pgPlanNode `json:"Plans"`
}

// rowsRead are the rows the scans of alias under n read: those they
// returned and those their filters removed, over every loop. Before
// PostgreSQL 18, EXPLAIN rounds a node's rows per loop to an integer, so
// the count can be off by up to half its loops: compare it only with a
// bound that has that margin, and compare loops where it must be exact.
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

// relationRowsRead are the rows every scan of the table relation under n
// read, whatever its alias, as rowsRead counts them.
func (n pgPlanNode) relationRowsRead(relation string) float64 {
	var read float64
	if n.Relation == relation {
		read = (n.ActualRows + n.RemovedByFilter + n.RemovedByRecheck) * n.ActualLoops
	}
	for _, child := range n.Plans {
		read += child.relationRowsRead(relation)
	}
	return read
}

// relationLoops are the times every scan of the table relation under n
// ran, an exact count on every server version.
func (n pgPlanNode) relationLoops(relation string) float64 {
	var loops float64
	if n.Relation == relation {
		loops = n.ActualLoops
	}
	for _, child := range n.Plans {
		loops += child.relationLoops(relation)
	}
	return loops
}

// pgPlan runs query on db as PostgreSQL's EXPLAIN ANALYZE: its executed
// plan.
func pgPlan(t *testing.T, db *sql.DB, query string, args []any) pgPlanNode {
	t.Helper()
	var doc []byte
	require.NoError(t, db.QueryRowContext(t.Context(), "EXPLAIN (ANALYZE, FORMAT JSON) "+query, args...).Scan(&doc), query)
	var plans []struct {
		Plan pgPlanNode `json:"Plan"`
	}
	require.NoError(t, json.Unmarshal(doc, &plans), string(doc))
	require.Len(t, plans, 1)
	plan := plans[0].Plan
	return plan
}

// pgRowsRead runs query on db as PostgreSQL's EXPLAIN ANALYZE and counts
// the rows its scans of alias read.
func pgRowsRead(t *testing.T, db *sql.DB, query string, args []any, alias string) float64 {
	t.Helper()
	read := pgPlan(t, db, query, args).rowsRead(alias)
	require.Positive(t, read, "the plan of %s reads %s", query, alias)
	return read
}

// sqlitePlanNode is a line of SQLite's EXPLAIN QUERY PLAN.
type sqlitePlanNode struct {
	id, parent int64
	detail     string
}

// sqlitePlanNodes is query's EXPLAIN QUERY PLAN, a node a line.
func sqlitePlanNodes(t testing.TB, db *sql.DB, query string, args []any) []sqlitePlanNode {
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

// planText is plan's lines, one a line.
func planText(plan []sqlitePlanNode) string {
	lines := make([]string, len(plan))
	for i, n := range plan {
		lines[i] = n.detail
	}
	text := strings.Join(lines, "\n")
	return text
}

// searchesEachOwnersFirstPairs holds that plan reads the junction (j) only
// as search, the line reading each owner's first pairs, and that no
// correlated subquery, each owner's first pairs, sorts: a sort there would
// read all of an owner's pairs before its limit applies.
func searchesEachOwnersFirstPairs(t *testing.T, plan []sqlitePlanNode, search string) {
	t.Helper()
	text := planText(plan)
	assert.Contains(t, text, search, text)
	searchesOnly(t, plan, "j")
	under := map[int64][]sqlitePlanNode{}
	for _, n := range plan {
		under[n.parent] = append(under[n.parent], n)
	}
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

// searchesOnly holds that plan reads alias, a table or its alias, and only
// by a search of an index, never by a scan.
func searchesOnly(t *testing.T, plan []sqlitePlanNode, alias string) {
	t.Helper()
	searched := false
	for _, n := range plan {
		assert.False(t, n.detail == "SCAN "+alias || strings.HasPrefix(n.detail, "SCAN "+alias+" "), "%s is scanned: %s", alias, planText(plan))
		if strings.HasPrefix(n.detail, "SEARCH "+alias+" ") {
			searched = true
		}
	}
	assert.True(t, searched, "%s is searched: %s", alias, planText(plan))
}
