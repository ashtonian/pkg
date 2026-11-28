//go:build unit

package filter_test

import (
	"fmt"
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

// An expansion is one statement: each owner's first pairs, read as the
// include reads them to one past the cap, ranked within the owner, the
// pair at the cap flagging whether one follows, and the related rows of
// the pairs within the cap joined by key as a relation join compares it,
// a key of several columns on each column, each row leading with its pair.
// SQLite reads the related rows by a list of each owner's first keys and
// the flag from a second list. A has-many reads its join table, a relation
// with a target table that table, and keys paired with no target table
// have no rows to read.
func TestBuildExpandQuery(t *testing.T) {
	unscoped := filter.WithIncludeRelationScope(filter.RelationScope{Unscoped: true})
	t.Run("a has-many's own table", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1), TenantColumn: "tenant_id",
		})
		opts := []filter.IncludeQueryOption{filter.WithIncludeRelationScope(filter.RelationScope{Tenant: "t1"}), filter.WithMaxIncludePerRelation(2)}
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}, {"d1"}}, opts...)
		require.NoError(t, err)
		assert.Equal(t, `SELECT CAST("owners__"."device_id" AS TEXT), CAST(include__.target_id AS TEXT), include__.include_more, "commands"."status" `+
			`FROM jsonb_populate_recordset(NULL::"commands", $1) AS "owners__" `+
			`CROSS JOIN LATERAL (SELECT target_id, target_id_o, ROW_NUMBER() OVER w AS include_rank, (ROW_NUMBER() OVER w = 2 AND LEAD(1) OVER w IS NOT NULL) AS include_more `+
			`FROM (SELECT DISTINCT ON (target_id_o) "j"."id" AS target_id, "j"."id" COLLATE pg_c_utf8 AS target_id_o FROM "commands" j `+
			`WHERE "j"."device_id" = "owners__"."device_id" AND "j"."tenant_id" = $2 ORDER BY target_id_o LIMIT 3) pairs__ WINDOW w AS (ORDER BY target_id_o)) include__ `+
			`JOIN "commands" ON "commands"."id" = include__.target_id WHERE include__.include_rank <= 2 `+
			`ORDER BY "owners__"."device_id" COLLATE pg_c_utf8, include__.target_id_o`,
			q.SQL(`"commands"."status"`))
		assert.Equal(t, []any{`[{"device_id":"d1"},{"device_id":"d2"}]`, "t1"}, q.Args, "each owner once")
		assert.Equal(t, "commands", q.Table)
		assert.Equal(t, 2, q.Limit)
		include, err := filter.BuildIncludeQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}, {"d1"}}, opts...)
		require.NoError(t, err)
		assert.Contains(t, include.SQL, "ORDER BY target_id LIMIT 3) include__", "both read the key one past the cap")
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
		first := `SELECT DISTINCT "j"."warehouse_id" COLLATE BINARY, "j"."sku" COLLATE BINARY FROM "device_stock" j ` +
			`JOIN "stock" target__ ON "target__"."warehouse" = "j"."warehouse_id" AND "target__"."code" = "j"."sku" ` +
			`WHERE "j"."device_id" = %s ORDER BY "j"."warehouse_id" COLLATE BINARY, "j"."sku" COLLATE BINARY `
		assert.Equal(t, `WITH owners__ AS MATERIALIZED (SELECT "keys__"."value" AS owner_v, `+
			`EXISTS (SELECT 1 FROM (`+fmt.Sprintf(first, `"keys__"."value"`)+`LIMIT 1 OFFSET 100)) AS include_more FROM json_each(?1) AS "keys__") `+
			`SELECT CAST(owners__.owner_v AS TEXT), json_array(CAST("stock"."warehouse" COLLATE BINARY AS TEXT), CAST("stock"."code" COLLATE BINARY AS TEXT)), owners__.include_more, "stock".* `+
			`FROM owners__ JOIN "stock" ON ("stock"."warehouse" COLLATE BINARY, "stock"."code" COLLATE BINARY) IN (`+fmt.Sprintf(first, "owners__.owner_v")+`LIMIT 100) `+
			`ORDER BY owners__.owner_v COLLATE BINARY, "stock"."warehouse" COLLATE BINARY, "stock"."code" COLLATE BINARY`,
			q.SQL(`"stock".*`))
		assert.Equal(t, []any{`["d1"]`}, q.Args)
		assert.Equal(t, "stock", q.Table)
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
	more          bool
	state         string
}

func (r *pairRows) Next() bool { return r.i < len(r.rows) }
func (r *pairRows) Err() error { return nil }
func (r *pairRows) Scan(dest ...any) error {
	row := r.rows[r.i]
	r.i++
	*dest[0].(*any), *dest[1].(*any), *dest[2].(*bool), *dest[3].(*string) = row.owner, row.target, row.more, row.state
	return nil
}

// Each owner's keys are its rows' in the order the statement gives them,
// and a row flagged as having more marks its owner truncated.
func TestExpandPairs(t *testing.T) {
	rows := &pairRows{rows: []pairRow{
		{"d1", "c1", false, "ok"}, {"d1", "c2", false, "worn"},
		{"d2", "c4", false, "ok"}, {"d2", "c7", true, "worn"},
	}}
	pairs := filter.ExpandQuery{Limit: 2}.Pairs()
	var states []string
	for rows.Next() {
		var state string
		require.NoError(t, pairs.Scan(rows, &state))
		states = append(states, state)
	}
	assert.Equal(t, []string{"ok", "worn", "ok", "worn"}, states, "each row's own columns reach the scan")
	assert.Equal(t, filter.IncludeRows{
		IDs:       map[string][]string{"d1": {"c1", "c2"}, "d2": {"c4", "c7"}},
		Truncated: []string{"d2"},
	}, pairs.Include())
}
