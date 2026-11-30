//go:build integration

package quarrypgx_test

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// inetKeyed and cidrKeyed are rows keyed by a network value.
type (
	inetKeyed struct {
		Key core.Inet `json:"key" db:"key" quarry:"filter"`
		N   int64     `json:"n"   db:"n"`
	}
	cidrKeyed struct {
		Key core.CIDR `json:"key" db:"key" quarry:"filter"`
		N   int64     `json:"n"   db:"n"`
	}
)

// A page of a resource keyed by an inet or a cidr reads its primary key's
// index in key order, forwards and backwards, from the first row and from
// a cursor, custom and generic (a cached prepared statement may run a
// generic plan): the keyset's order is the type's own (core.NetworkKey),
// so no page sorts or scans the table.
func TestKeyPlans_NetworkKeysReadThePrimaryKey(t *testing.T) {
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, pgtest.PostgresConfig(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	for _, stmt := range []string{
		"CREATE TABLE inet_keyed (key inet PRIMARY KEY, n bigint NOT NULL)",
		// Hosts and /24 networks among them, so the order is no address order.
		"INSERT INTO inet_keyed SELECT CASE WHEN g % 2 = 0 THEN '10.0.0.0'::inet + g ELSE set_masklen('10.0.0.0'::inet + g * 256, 24) END, g FROM generate_series(1, 50000) g",
		"CREATE TABLE cidr_keyed (key cidr PRIMARY KEY, n bigint NOT NULL)",
		"INSERT INTO cidr_keyed SELECT set_masklen('10.0.0.0'::inet + g * 256, 16 + g % 9)::cidr, g FROM generate_series(1, 50000) g ON CONFLICT DO NOTHING",
		"ANALYZE inet_keyed",
		"ANALYZE cidr_keyed",
		"SET max_parallel_workers_per_gather = 0",
	} {
		_, err := conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	// PostgreSQL compares a cidr with inet's operators, which the cidr
	// index's operator class (inet_ops) holds, so its bound reads the
	// column as an inet.
	for _, tc := range []struct {
		table, cursorValue, indexed string
		schema                      func(t *testing.T, table string) *filter.ResourceSchema
	}{
		{"inet_keyed", "10.0.100.0/24", "key", keyedSchema[inetKeyed]},
		{"cidr_keyed", "10.1.0.0/20", "(key)::inet", keyedSchema[cidrKeyed]},
	} {
		lq, err := filter.NewListQuery(tc.schema(t, tc.table), nil, filter.PostgresDialect{})
		require.NoError(t, err)
		cursor := func(reverse bool) string {
			field := filter.CursorField{Name: "key", Value: tc.cursorValue, Direction: filter.SortAsc}
			c, err := filter.EncodeCursor(&filter.PageToken{Fields: []filter.CursorField{field}, Reverse: reverse})
			require.NoError(t, err)
			return c
		}
		for _, page := range []struct {
			name, cursor, scan, seek string
		}{
			{"the first page", "", "Index Scan using " + tc.table + "_pkey", ""},
			{"after a cursor", cursor(false), "Index Scan using " + tc.table + "_pkey", "Index Cond: (" + tc.indexed + " > "},
			{"before a cursor", cursor(true), "Index Scan Backward using " + tc.table + "_pkey", "Index Cond: (" + tc.indexed + " < "},
		} {
			t.Run(tc.table+"/"+page.name, func(t *testing.T) {
				res, err := lq.Build(filter.ListLimit(10), filter.ListCursor(page.cursor))
				require.NoError(t, err)
				query := "SELECT key, n FROM " + tc.table + " " + res.Fragment
				custom, generic := keyPlans(t, conn, query, res.Args)
				for _, plan := range []string{custom, generic} {
					assert.Contains(t, plan, page.scan, query)
					assert.Contains(t, plan, page.seek, "the cursor bounds the index scan: %s", query)
					assert.NotContains(t, plan, "Sort", query)
					assert.NotContains(t, plan, "Seq Scan", query)
				}
			})
		}
	}
}

// enumKeyed is a row keyed by a level, a label of a database enum, and n.
type enumKeyed struct {
	Level string `json:"level" db:"level" quarry:"filter,sort" storage:"enum" enum:"low,medium,high,urgent"`
	N     int64  `json:"n"     db:"n"     quarry:"filter,sort"`
}

// A page keyed by a database enum orders by the bare column, which
// PostgreSQL orders by label position, so its primary key's index serves
// each page, forwards and backwards, from the first row and from a cursor,
// custom and generic. The labels' code-point order is not theirs.
func TestKeyPlans_EnumKeysReadThePrimaryKey(t *testing.T) {
	ctx := t.Context()
	conn, err := pgx.ConnectConfig(ctx, pgtest.PostgresConfig(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	for _, stmt := range []string{
		"CREATE TYPE plan_level AS ENUM ('low', 'medium', 'high', 'urgent')",
		"CREATE TABLE enum_keyed (level plan_level, n bigint, PRIMARY KEY (level, n))",
		"INSERT INTO enum_keyed SELECT (enum_range(NULL::plan_level))[1 + g % 4], g FROM generate_series(1, 50000) g",
		"ANALYZE enum_keyed",
		"SET max_parallel_workers_per_gather = 0",
	} {
		_, err := conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	schema, err := filter.GenerateFilterSchema[enumKeyed](core.NewSchemaGenerator(core.WithSQLTableName("enum_keyed")))
	require.NoError(t, err)
	schema.PrimaryKey = []string{"level", "n"}
	lq, err := filter.NewListQuery(schema, nil, filter.PostgresDialect{})
	require.NoError(t, err)
	cursor := func(reverse bool) string {
		fields := []filter.CursorField{
			{Name: "level", Value: "high", Direction: filter.SortAsc},
			{Name: "n", Value: int64(25002), Direction: filter.SortAsc},
		}
		c, err := filter.EncodeCursor(&filter.PageToken{Fields: fields, Reverse: reverse})
		require.NoError(t, err)
		return c
	}
	for _, page := range []struct {
		name, cursor, scan, seek string
	}{
		{"the first page", "", "Index Only Scan using enum_keyed_pkey", ""},
		{"after a cursor", cursor(false), "Index Only Scan using enum_keyed_pkey", "Index Cond: (ROW(level, n) > ROW("},
		{"before a cursor", cursor(true), "Index Only Scan Backward using enum_keyed_pkey", "Index Cond: (ROW(level, n) < ROW("},
	} {
		t.Run(page.name, func(t *testing.T) {
			res, err := lq.Build(filter.ListLimit(10), filter.ListCursor(page.cursor))
			require.NoError(t, err)
			query := "SELECT level, n FROM enum_keyed " + res.Fragment
			custom, generic := keyPlans(t, conn, query, res.Args)
			for _, plan := range []string{custom, generic} {
				assert.Contains(t, plan, page.scan, query)
				assert.Contains(t, plan, page.seek, "the cursor bounds the index scan: %s", query)
				assert.NotContains(t, plan, "Sort", query)
				assert.NotContains(t, plan, "Seq Scan", query)
			}
		})
	}
}

// keyedSchema is T's filter schema for table, keyed by its key column.
func keyedSchema[T any](t *testing.T, table string) *filter.ResourceSchema {
	t.Helper()
	schema, err := filter.GenerateFilterSchema[T](core.NewSchemaGenerator(core.WithSQLTableName(table)))
	require.NoError(t, err)
	schema.PrimaryKey = []string{"key"}
	return schema
}

// keyPlans are PostgreSQL's custom plan of query with args bound and its
// generic plan, with the parameters unbound, as the plan cache's generic
// plan is; GENERIC_PLAN takes no parameter values, so it goes over the
// simple protocol unchanged.
func keyPlans(t *testing.T, conn *pgx.Conn, query string, args []any) (custom, generic string) {
	t.Helper()
	ctx := t.Context()
	rows, err := conn.Query(ctx, "EXPLAIN (COSTS OFF) "+query, args...)
	require.NoError(t, err)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	custom = strings.Join(lines, "\n")
	results, err := conn.PgConn().Exec(ctx, "EXPLAIN (GENERIC_PLAN, COSTS OFF) "+query).ReadAll()
	require.NoError(t, err)
	var genericLines []string
	for _, r := range results {
		for _, row := range r.Rows {
			genericLines = append(genericLines, string(row[0]))
		}
	}
	generic = strings.Join(genericLines, "\n")
	return custom, generic
}
