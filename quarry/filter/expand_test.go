//go:build unit

package filter_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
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
// the pairs within the cap, each row leading with its pair. On PostgreSQL
// the owners' rows hold their keys alone, a parameter per key column; a
// has-many's pairs are rows of its own table, whose columns the subquery
// ranking them reads from the table alone, under its own name, the owner's
// row a row tenant reads joined beside the owners; a many-to-many's pairs
// join the target's rows by key as a relation join compares it, a key of
// several columns on each column. SQLite reads the related rows by a list
// of each owner's first keys, compared as the target's key columns
// compare, and the flag from a second list. Keys paired with no target
// table have no rows to read, and an expansion reads no column named as
// the columns it computes.
func TestBuildExpandQuery(t *testing.T) {
	unscoped := filter.WithIncludeRelationScope(filter.RelationScope{Unscoped: true})
	status := []filter.ExpandColumn{{Name: "status", Term: `"commands"."status"`}, {Name: "label", Term: `lower(status) AS "label"`}}
	t.Run("a has-many's own table", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1), TenantColumn: "tenant_id",
		})
		opts := []filter.IncludeQueryOption{filter.WithIncludeRelationScope(filter.RelationScope{Tenant: "t1"}), filter.WithMaxIncludePerRelation(2)}
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}, {"d1"}}, status, opts...)
		require.NoError(t, err)
		assert.Equal(t, `SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT), include__.quarry__more, include__."status", include__."label" `+
			`FROM unnest(COALESCE($1, ARRAY[(NULL::"commands")."device_id"])) AS "quarry__owners"("quarry__owner") `+
			`CROSS JOIN LATERAL (SELECT pairs__.*, ROW_NUMBER() OVER w AS quarry__rank, (ROW_NUMBER() OVER w = 2 AND LEAD(1) OVER w IS NOT NULL) AS quarry__more `+
			`FROM (SELECT DISTINCT ON (quarry__target_o) "commands"."id" AS quarry__target, "commands"."id" COLLATE pg_c_utf8 AS quarry__target_o, "commands"."status", lower(status) AS "label" `+
			`FROM "commands" WHERE "commands"."device_id" = "quarry__owners"."quarry__owner" AND "commands"."tenant_id" = $2 ORDER BY quarry__target_o LIMIT 3) pairs__ `+
			`WINDOW w AS (ORDER BY quarry__target_o)) include__ WHERE include__.quarry__rank <= 2 `+
			`ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__target_o`,
			q.SQL)
		assert.Equal(t, []any{`{d1,d2}`, "t1"}, q.Args, "each owner once")
		assert.Equal(t, "commands", q.Table)
		assert.Equal(t, 2, q.Limit)
		include, err := filter.BuildIncludeQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}, {"d2"}, {"d1"}}, opts...)
		require.NoError(t, err)
		assert.Contains(t, include.SQL, "ORDER BY quarry__target LIMIT 3) include__", "both read the key one past the cap")
		assert.Equal(t, include.Args, q.Args)
	})

	t.Run("a has-many under the owner row's tenant", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1), TenantColumn: "tenant_id",
		})
		owner := &filter.ResourceSchema{Name: "devices", Fields: map[string]*filter.FieldSchema{
			"id":        {ExternalName: "id", Column: "id", DataType: core.FieldTypeString},
			"tenant_id": {ExternalName: "tenant_id", Column: "tenant_id", DataType: core.FieldTypeString},
		}}
		field.Relation.OwnerKey = []string{"id"}
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, status,
			filter.WithIncludeRelationScope(filter.RelationScope{RowTenant: "tenant_id"}), filter.WithIncludeOwner(owner), filter.WithMaxIncludePerRelation(2))
		require.NoError(t, err)
		assert.Contains(t, q.SQL, `AS "quarry__owners"("quarry__owner") JOIN "devices" owner__ ON "owner__"."id" = "quarry__owners"."quarry__owner" CROSS JOIN LATERAL (`,
			"the owner's row joins the owners, once an owner")
		assert.Contains(t, q.SQL, `FROM "commands" WHERE "commands"."device_id" = "quarry__owners"."quarry__owner" AND "commands"."tenant_id" = "owner__"."tenant_id" ORDER BY`,
			"the subquery reading the columns reads the table alone")
	})

	t.Run("a many-to-many's target table", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "device_zones", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"zone_id"}, TargetTypes: stringKeys(1), TargetTable: "zones", TargetKeys: []string{"id"},
		})
		zones := []filter.ExpandColumn{{Name: "id", Term: `"zones"."id"`}, {Name: "label", Term: `lower(name) AS "label"`}}
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, zones, unscoped, filter.WithMaxIncludePerRelation(2))
		require.NoError(t, err)
		// Each pair is named by its zone's key and counted by the junction's
		// spelling, in the junction's order, and the zone it joins is read
		// once, its columns with it, where the junction's columns are out of
		// reach of the bare name; the zones come in their keys' order.
		assert.Equal(t, `SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT), include__.quarry__more, include__."id", include__."label" `+
			`FROM unnest(COALESCE($1, ARRAY[(NULL::"device_zones")."device_id"])) AS "quarry__owners"("quarry__owner") `+
			`CROSS JOIN LATERAL (SELECT pairs__.*, ROW_NUMBER() OVER w AS quarry__rank, (ROW_NUMBER() OVER w = 2 AND LEAD(1) OVER w IS NOT NULL) AS quarry__more `+
			`FROM (SELECT DISTINCT ON (quarry__target_o) "zones"."id" AS quarry__target, "j"."quarry__pair" COLLATE pg_c_utf8 AS quarry__target_o, "zones"."id", lower(name) AS "label" `+
			`FROM (SELECT "j"."zone_id" AS quarry__pair FROM "device_zones" j WHERE "j"."device_id" = "quarry__owners"."quarry__owner") j `+
			`JOIN "zones" ON "zones"."id" = "j"."quarry__pair" `+
			`ORDER BY quarry__target_o LIMIT 3) pairs__ WINDOW w AS (ORDER BY quarry__target_o)) include__ `+
			`WHERE include__.quarry__rank <= 2 `+
			`ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__target COLLATE pg_c_utf8`,
			q.SQL)
		assert.Equal(t, "zones", q.Table)
	})

	t.Run("a target table by a key of two columns", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "device_stock", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"warehouse_id", "sku"}, TargetTypes: stringKeys(2),
			TargetTable: "stock", TargetKeys: []string{"warehouse", "code"},
		})
		stock := []filter.ExpandColumn{{Name: "qty", Term: `"stock"."qty"`}}
		q, err := filter.BuildExpandQuery(field, filter.SQLiteDialect{}, []core.Key{{"d1"}}, stock, unscoped)
		require.NoError(t, err)
		others := `SELECT 1 FROM "device_stock" spelling__ WHERE "spelling__"."device_id" = %[1]s AND `
		spelling := `AND ((CAST("j"."warehouse_id" AS TEXT) COLLATE BINARY = CAST("target__"."warehouse" AS TEXT) COLLATE BINARY AND ` +
			`CAST("j"."sku" AS TEXT) COLLATE BINARY = CAST("target__"."code" AS TEXT) COLLATE BINARY) OR (` +
			`NOT EXISTS (` + others + `"spelling__"."warehouse_id" COLLATE BINARY = "target__"."warehouse" COLLATE BINARY AND ` +
			`CAST("spelling__"."warehouse_id" AS TEXT) COLLATE BINARY = CAST("target__"."warehouse" AS TEXT) COLLATE BINARY AND ` +
			`"spelling__"."sku" COLLATE BINARY = "target__"."code" COLLATE BINARY AND CAST("spelling__"."sku" AS TEXT) COLLATE BINARY = CAST("target__"."code" AS TEXT) COLLATE BINARY) AND ` +
			`NOT EXISTS (` + others + `("spelling__"."warehouse_id" COLLATE BINARY, "spelling__"."sku" COLLATE BINARY) < ("j"."warehouse_id" COLLATE BINARY, "j"."sku" COLLATE BINARY) AND ` +
			`"target__"."warehouse" = "spelling__"."warehouse_id" AND "target__"."code" = "spelling__"."sku"))) `
		// The list holds one spelling of each stock row a device pairs: a pair
		// spelling its row's key byte for byte, or else the lowest pair that
		// joins the row.
		first := `SELECT DISTINCT "j"."warehouse_id" COLLATE BINARY AS quarry__target, "j"."sku" COLLATE BINARY AS quarry__target_1 FROM "device_stock" j ` +
			`JOIN "stock" target__ ON "target__"."warehouse" = "j"."warehouse_id" AND "target__"."code" = "j"."sku" ` +
			`WHERE "j"."device_id" = %[1]s ` + spelling + `ORDER BY "j"."warehouse_id" COLLATE BINARY, "j"."sku" COLLATE BINARY `
		assert.Equal(t, `WITH quarry__owners AS MATERIALIZED (SELECT +"keys__"."value" AS quarry__owner, `+
			`EXISTS (SELECT 1 FROM (`+fmt.Sprintf(first, `+"keys__"."value"`)+`LIMIT 1 OFFSET 100)) AS quarry__more FROM json_each(?1) AS "keys__") `+
			`SELECT CAST(listed__.quarry__owner AS TEXT), json_array(CAST("stock"."warehouse" COLLATE BINARY AS TEXT), CAST("stock"."code" COLLATE BINARY AS TEXT)), listed__.quarry__more, "stock"."qty" `+
			`FROM (SELECT quarry__owners.quarry__owner AS quarry__owner, quarry__owners.quarry__more AS quarry__more, `+
			`json_extract(each__.value, '$[0]') AS quarry__listed, json_extract(each__.value, '$[1]') AS quarry__listed_1 `+
			`FROM quarry__owners CROSS JOIN json_each((SELECT json_group_array(json_array(quarry__target, quarry__target_1)) FROM (`+fmt.Sprintf(first, "quarry__owners.quarry__owner")+`LIMIT 100))) AS each__) listed__ `+
			`CROSS JOIN "stock" ON "stock"."warehouse" = listed__.quarry__listed AND "stock"."code" = listed__.quarry__listed_1 `+
			`ORDER BY listed__.quarry__owner COLLATE BINARY, "stock"."warehouse" COLLATE BINARY, "stock"."code" COLLATE BINARY`,
			q.SQL)
		assert.Equal(t, []any{`["d1"]`}, q.Args)
		assert.Equal(t, "stock", q.Table)
	})

	t.Run("keys paired alone", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.ManyToMany, JoinTable: "device_zones", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"zone_id"}, TargetTypes: stringKeys(1),
		})
		_, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, status, unscoped)
		require.EqualError(t, err, `BuildExpandQuery: field "rel" pairs keys alone, through device_zones: it names no target table to read rows of`)
	})

	t.Run("no owners", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1),
		})
		q, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, nil, status, unscoped)
		require.NoError(t, err)
		assert.Empty(t, q.SQL, "no statement")
		assert.Equal(t, "commands", q.Table)
	})

	t.Run("columns", func(t *testing.T) {
		field := expandField(&core.RelationSchema{
			Kind: core.HasMany, JoinTable: "commands", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
			TargetColumns: []string{"id"}, TargetTypes: stringKeys(1),
		})
		for _, tt := range []struct {
			name    string
			columns []filter.ExpandColumn
			err     string
		}{
			{"none", nil, `BuildExpandQuery: field "rel": an expansion reads at least one column of its rows`},
			{"no term", []filter.ExpandColumn{{Name: "status"}}, `BuildExpandQuery: field "rel": expansion column "status" (term "") needs a name and a term`},
			{"a computed column's name", []filter.ExpandColumn{{Name: "Quarry__more", Term: `"commands"."Quarry__more"`}},
				`BuildExpandQuery: field "rel": expansion column "Quarry__more" begins with quarry__, which names the columns the statement computes`},
		} {
			t.Run(tt.name, func(t *testing.T) {
				_, err := filter.BuildExpandQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, tt.columns, unscoped)
				require.EqualError(t, err, tt.err)
			})
		}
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

func (r *pairRows) Next() bool {
	ok := r.i < len(r.rows)
	return ok
}
func (r *pairRows) Err() error { return nil }
func (r *pairRows) Scan(dest ...any) error {
	row := r.rows[r.i]
	r.i++
	*dest[0].(*any), *dest[1].(*any), *dest[2].(*bool), *dest[3].(*string) = row.owner, row.target, row.more, row.state
	return nil
}

// An include of a relation with a target table names each pair by the key
// of the row it joins. On PostgreSQL the owner's pairs are counted and cut
// in the junction's order and ranked, so the pairs within the cap come in
// their rows' keys' order with the pair past the cap after them; SQLite
// reads the rows of one spelling each of the owner's first pairs, as its
// expansion does, and marks an owner with more by a last row of no key.
func TestBuildIncludeQuery_TargetTable(t *testing.T) {
	field := expandField(&core.RelationSchema{
		Kind: core.ManyToMany, JoinTable: "device_zones", SourceColumns: []string{"device_id"}, SourceTypes: stringKeys(1),
		TargetColumns: []string{"zone_id"}, TargetTypes: stringKeys(1), TargetTable: "zones", TargetKeys: []string{"id"},
	})
	unscoped := filter.WithIncludeRelationScope(filter.RelationScope{Unscoped: true})
	capped := filter.WithMaxIncludePerRelation(2)

	q, err := filter.BuildIncludeQuery(field, filter.PostgresDialect{}, []core.Key{{"d1"}}, unscoped, capped)
	require.NoError(t, err)
	assert.Equal(t, `SELECT CAST("quarry__owners"."quarry__owner" AS TEXT), CAST(include__.quarry__target AS TEXT) `+
		`FROM unnest(COALESCE($1, ARRAY[(NULL::"device_zones")."device_id"])) AS "quarry__owners"("quarry__owner") `+
		`CROSS JOIN LATERAL (SELECT pairs__.*, ROW_NUMBER() OVER (ORDER BY quarry__target_o) AS quarry__rank `+
		`FROM (SELECT DISTINCT ON (quarry__target_o) "target__"."id" COLLATE pg_c_utf8 AS quarry__target, "j"."zone_id" COLLATE pg_c_utf8 AS quarry__target_o FROM "device_zones" j `+
		`JOIN "zones" target__ ON "target__"."id" = "j"."zone_id" `+
		`WHERE "j"."device_id" = "quarry__owners"."quarry__owner" ORDER BY quarry__target_o LIMIT 3) pairs__) include__ `+
		`ORDER BY "quarry__owners"."quarry__owner" COLLATE pg_c_utf8, include__.quarry__rank > 2, include__.quarry__target`,
		q.SQL)

	q, err = filter.BuildIncludeQuery(field, filter.SQLiteDialect{}, []core.Key{{"d1"}}, unscoped, capped)
	require.NoError(t, err)
	others := `SELECT 1 FROM "device_zones" spelling__ WHERE "spelling__"."device_id" = %[1]s AND `
	first := `SELECT DISTINCT "j"."zone_id" COLLATE BINARY AS quarry__target FROM "device_zones" j JOIN "zones" target__ ON "target__"."id" = "j"."zone_id" ` +
		`WHERE "j"."device_id" = %[1]s AND (CAST("j"."zone_id" AS TEXT) COLLATE BINARY = CAST("target__"."id" AS TEXT) COLLATE BINARY OR (` +
		`NOT EXISTS (` + others + `"spelling__"."zone_id" COLLATE BINARY = "target__"."id" COLLATE BINARY AND CAST("spelling__"."zone_id" AS TEXT) COLLATE BINARY = CAST("target__"."id" AS TEXT) COLLATE BINARY) AND ` +
		`NOT EXISTS (` + others + `"spelling__"."zone_id" COLLATE BINARY < "j"."zone_id" COLLATE BINARY AND "target__"."id" = "spelling__"."zone_id"))) ` +
		`ORDER BY "j"."zone_id" COLLATE BINARY `
	assert.Equal(t, `WITH quarry__owners AS MATERIALIZED (SELECT +"keys__"."value" AS quarry__owner, `+
		`EXISTS (SELECT 1 FROM (`+fmt.Sprintf(first, `+"keys__"."value"`)+`LIMIT 1 OFFSET 2)) AS quarry__more FROM json_each(?1) AS "keys__") `+
		`SELECT CAST(include__.quarry__owner AS TEXT), CAST(include__.quarry__target AS TEXT) `+
		`FROM (SELECT listed__.quarry__owner AS quarry__owner, "zones"."id" COLLATE BINARY AS quarry__target, 0 AS quarry__rank `+
		`FROM (SELECT quarry__owners.quarry__owner AS quarry__owner, quarry__owners.quarry__more AS quarry__more, +each__.value AS quarry__listed `+
		`FROM quarry__owners CROSS JOIN json_each((SELECT json_group_array(quarry__target) FROM (`+fmt.Sprintf(first, "quarry__owners.quarry__owner")+`LIMIT 2))) AS each__) listed__ `+
		`CROSS JOIN "zones" ON "zones"."id" = listed__.quarry__listed `+
		`UNION ALL SELECT quarry__owners.quarry__owner AS quarry__owner, NULL AS quarry__target, 1 AS quarry__rank FROM quarry__owners WHERE quarry__owners.quarry__more) include__ `+
		`ORDER BY include__.quarry__owner COLLATE BINARY, include__.quarry__rank, include__.quarry__target`,
		q.SQL)
}

// Each owner's keys are its rows' in the order the statement gives them,
// a row naming its owner's previous key (a second spelling of the row's
// key) names it once, and a row flagged as having more marks its owner
// truncated.
func TestExpandPairs(t *testing.T) {
	rows := &pairRows{rows: []pairRow{
		{"d1", "c1", false, "ok"}, {"d1", "c1", false, "ok"}, {"d1", "c2", false, "worn"},
		{"d2", "c4", false, "ok"}, {"d2", "c7", true, "worn"},
	}}
	pairs := filter.ExpandQuery{Limit: 2}.Pairs()
	var states []string
	for rows.Next() {
		var state string
		require.NoError(t, pairs.Scan(rows, &state))
		states = append(states, state)
	}
	assert.Equal(t, []string{"ok", "ok", "worn", "ok", "worn"}, states, "each row's own columns reach the scan")
	assert.Equal(t, filter.IncludeRows{
		IDs:       map[string][]string{"d1": {"c1", "c2"}, "d2": {"c4", "c7"}},
		Truncated: []string{"d2"},
	}, pairs.Include())
}
