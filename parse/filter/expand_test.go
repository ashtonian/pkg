//go:build unit

package filter_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
)

// expandField is an includable relation field of devices over rel, its
// owner correlated on rel's source columns.
func expandField(rel *core.RelationSchema) *filter.FieldSchema {
	field := &filter.FieldSchema{ExternalName: "rel", Table: "devices", DataType: core.FieldTypeString, Includable: true, Relation: rel}
	for _, c := range rel.SourceColumns {
		field.RelatedBy = append(field.RelatedBy, &filter.FieldSchema{ExternalName: c, Table: "devices", Column: c, DataType: core.FieldTypeString})
	}
	return field
}

func stringKeys(n int) []core.TypeInfo {
	out := make([]core.TypeInfo, n)
	for i := range out {
		out[i] = core.TypeInfo{Type: core.FieldTypeString}
	}
	return out
}

// An expansion is one statement: the include's ranked pairs, ranked once,
// cut one past the cap as the include cuts them, joined to the related
// rows by key as a relation join compares it, a key of several columns on
// each column, each row leading with its pair. A has-many reads its join
// table, a relation with a target table that table, and keys paired with
// no target table have no rows to read.
func TestBuildExpandQuery(t *testing.T) {
	unscoped := filter.WithIncludeRelationScope(filter.RelationScope{Unscoped: true})
	t.Run("a has-many's own table", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1), TenantColumn: "tenant_id",
		})
		opts := []filter.IncludeQueryOption{filter.WithIncludeRelationScope(filter.RelationScope{Tenant: "t1"}), filter.WithMaxIncludePerRelation(2)}
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}}, opts...)
		require.NoError(t, err)
		assert.Equal(t, `SELECT CAST(include__.owner_pk AS TEXT), CAST(include__.target_id AS TEXT), include__.include_rank, "commands"."status" `+
			`FROM (SELECT owner_pk, target_id, target_id_o, ROW_NUMBER() OVER (PARTITION BY owner_pk ORDER BY target_id_o) AS include_rank `+
			`FROM (SELECT DISTINCT "j"."device_id" AS owner_pk, "j"."id" AS target_id, "j"."id" COLLATE pg_c_utf8 AS target_id_o FROM "commands" j WHERE "j"."device_id" = ANY($1) AND "j"."tenant_id" = $2) pairs__) include__ `+
			`JOIN "commands" ON "commands"."id" = include__.target_id WHERE include__.include_rank <= 3`,
			q.SQL(`"commands"."status"`))
		assert.Equal(t, []any{[]string{"d1", "d2"}, "t1"}, q.Args)
		assert.Equal(t, "commands", q.Table)
		assert.Equal(t, 2, q.Limit)
		include, err := filter.BuildIncludeQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}}, opts...)
		require.NoError(t, err)
		assert.Contains(t, include.SQL, "WHERE include_rank <= 3", "both read the key one past the cap")
		assert.Equal(t, include.Args, q.Args)
	})

	t.Run("a target table by a key of two columns", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "device_stock", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"warehouse_id", "sku"}, TargetTypes: stringKeys(2),
			TargetTable: "stock", TargetKeys: []string{"warehouse", "code"},
		})
		q, err := filter.BuildExpandQuery(field, filter.SQLiteDialect{}, []core.Key{{"d1"}}, unscoped)
		require.NoError(t, err)
		statement := q.SQL(`"stock".*`)
		assert.Equal(t, "stock", q.Table)
		assert.Contains(t, statement, `JOIN "stock" target__ ON "target__"."warehouse" = "j"."warehouse_id" AND "target__"."code" = "j"."sku"`, "the pairs' visible targets")
		assert.Contains(t, statement, `) include__ JOIN "stock" ON "stock"."warehouse" = include__.target_id AND "stock"."code" = include__.target_id_1 WHERE include__.include_rank <= 101`, "the default cap")
	})

	t.Run("keys paired alone", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "device_zones", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"zone_id"}, TargetTypes: stringKeys(1),
		})
		_, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, unscoped)
		require.EqualError(t, err, `BuildExpandQuery: field "rel" pairs keys alone, through device_zones: it names no target table to read rows of`)
	})

	t.Run("no owners", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1),
		})
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, nil, unscoped)
		require.NoError(t, err)
		assert.Empty(t, q.SQL(`"commands".*`), "no statement")
		assert.Equal(t, "commands", q.Table)
	})
}

// pairRows are an expansion statement's rows: a pair and one related
// column each.
type pairRows struct {
	rows []pairRow
	i    int
}

type pairRow struct {
	owner, target string
	rank          int64
	state         string
}

func (r *pairRows) Next() bool { return r.i < len(r.rows) }
func (r *pairRows) Err() error { return nil }
func (r *pairRows) Scan(dest ...any) error {
	row := r.rows[r.i]
	r.i++
	*dest[0].(*any), *dest[1].(*any), *dest[2].(*int64), *dest[3].(*string) = row.owner, row.target, row.rank, row.state
	return nil
}

// The rows come in any order: each owner's keys are its pairs in rank
// order, and the pair one past the cap names no key and marks its owner
// truncated.
func TestExpandPairs(t *testing.T) {
	rows := &pairRows{rows: []pairRow{
		{"d2", "c9", 3, "ok"}, {"d1", "c2", 2, "worn"}, {"d2", "c4", 1, "ok"},
		{"d1", "c1", 1, "ok"}, {"d2", "c7", 2, "worn"},
	}}
	pairs := filter.ExpandQuery{Limit: 2}.Pairs()
	var states []string
	for rows.Next() {
		var state string
		require.NoError(t, pairs.Scan(rows, &state))
		states = append(states, state)
	}
	assert.Equal(t, []string{"ok", "worn", "ok", "ok", "worn"}, states, "each row's own columns reach the scan")
	assert.Equal(t, filter.IncludeRows{
		IDs:       map[string][]string{"d1": {"c1", "c2"}, "d2": {"c4", "c7"}},
		Truncated: []string{"d2"},
	}, pairs.Include())
}
