//go:build integration

package quarrycrdb_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// twoSchemas is a connection whose search path is two fresh schemas, the
// near one first, and the schemas' names.
func twoSchemas(t *testing.T) (conn *pgx.Conn, near, far string) {
	t.Helper()
	ctx := crdbtest.Context(t)
	farPool, nearPool := crdbtest.Pool(t), crdbtest.Pool(t)
	require.NoError(t, farPool.QueryRow(ctx, `SELECT current_schema()`).Scan(&far))
	require.NoError(t, nearPool.QueryRow(ctx, `SELECT current_schema()`).Scan(&near))
	acquired, err := nearPool.Acquire(ctx)
	require.NoError(t, err)
	conn = acquired.Hijack()
	t.Cleanup(func() { _ = conn.Close(crdbtest.Context(t)) })
	path := pgx.Identifier{near}.Sanitize() + ", " + pgx.Identifier{far}.Sanitize()
	_, err = conn.Exec(ctx, `SET search_path = `+path)
	require.NoError(t, err)
	return conn, near, far
}

func quoted(table string) string {
	parts := strings.Split(table, ".")
	name := pgx.Identifier(parts).Sanitize()
	return name
}

// The catalog's table of a name is the one a statement that names it reads:
// the first the search path finds, a temporary one and pg_catalog's before
// them, past an index of the name, or the one its schema qualifies.
func TestReadCatalog_ReadsTheTableAStatementNames(t *testing.T) {
	conn, near, far := twoSchemas(t)
	ctx := crdbtest.Context(t)
	var database string
	require.NoError(t, conn.QueryRow(ctx, `SELECT current_database()`).Scan(&database))
	for _, stmt := range []string{
		`SET experimental_enable_temp_tables = on`,
		`CREATE TABLE ` + quoted(near+".sites") + ` (near_id INT8 PRIMARY KEY, INDEX notes (near_id))`,
		`CREATE TABLE ` + quoted(far+".sites") + ` (far_id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".notes") + ` (note_id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+`.Odd"name`) + ` (odd_id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".pg_class") + ` (own_id INT8 PRIMARY KEY)`,
		`CREATE VIEW ` + quoted(far+".site_names") + ` AS SELECT far_id AS viewed_id FROM ` + quoted(far+".sites"),
		`CREATE TABLE ` + quoted(near+".drafts") + ` (near_id INT8 PRIMARY KEY)`,
		`CREATE TEMP TABLE drafts (temp_id INT8 PRIMARY KEY)`,
	} {
		_, err := conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	for _, table := range []string{
		"sites", near + ".sites", far + ".sites", "notes", `Odd"name`, "site_names", "pg_class", far + ".pg_class",
		"drafts", near + ".drafts", database + "." + far + ".sites",
	} {
		t.Run(table, func(t *testing.T) {
			rows, err := conn.Query(ctx, `SELECT * FROM `+quoted(table)+` LIMIT 0`)
			require.NoError(t, err)
			rows.Close()
			require.NoError(t, rows.Err())
			var read []string
			for _, field := range rows.FieldDescriptions() {
				read = append(read, field.Name)
			}
			catalog, err := quarrycrdb.ReadCatalog(ctx, conn, table)
			require.NoError(t, err)
			require.Contains(t, catalog, table)
			columns := slices.Collect(maps.Keys(catalog[table]))
			assert.ElementsMatch(t, read, columns)
		})
	}
	catalog, err := quarrycrdb.ReadCatalog(ctx, conn, "none", far+".drafts", "none.sites")
	require.NoError(t, err)
	assert.Empty(t, catalog)
}

// siteKeys creates, in far, a table no resource names for each way a foreign
// key's table is shown, and orders, which references them.
func siteKeys(t *testing.T, conn *pgx.Conn, near, far string) {
	t.Helper()
	for _, stmt := range []string{
		`CREATE TABLE ` + quoted(near+".sites") + ` (id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".sites") + ` (id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".buyers") + ` (id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".Odd Ones") + ` (id INT8 PRIMARY KEY)`,
		`CREATE TABLE ` + quoted(far+".orders") + ` (id INT8 PRIMARY KEY,
			near_site INT8 REFERENCES ` + quoted(near+".sites") + `,
			far_site INT8 REFERENCES ` + quoted(far+".sites") + `,
			buyer INT8 REFERENCES ` + quoted(far+".buyers") + `,
			odd INT8 REFERENCES ` + quoted(far+".Odd Ones") + `)`,
	} {
		_, err := conn.Exec(crdbtest.Context(t), stmt)
		require.NoError(t, err, stmt)
	}
}

// A foreign key's table that no resource names is named as its regclass
// shows it: bare where the search path finds it by that name, else
// qualified, each part quoted where it must be.
func TestConstraintsRead_NamesAReferencedTableAsTheSearchPathShowsIt(t *testing.T) {
	conn, near, far := twoSchemas(t)
	siteKeys(t, conn, near, far)
	ctx := crdbtest.Context(t)
	want := map[string]string{}
	rows, err := conn.Query(ctx, `SELECT conname::text, confrelid::regclass::text FROM pg_catalog.pg_constraint
		WHERE conrelid = 'orders'::regclass AND contype = 'f'`)
	require.NoError(t, err)
	var constraint, shown string
	_, err = pgx.ForEachRow(rows, []any{&constraint, &shown}, func() error {
		want[constraint] = shown
		return nil
	})
	require.NoError(t, err)
	require.Len(t, want, 4)

	got := map[string]string{}
	rows, err = conn.Query(ctx, pgxconn.CockroachDBConstraints, []string{"orders"}, []string{quoted("orders")})
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		values, err := rows.Values()
		require.NoError(t, err)
		if values[1] == "f" {
			got[values[2].(string)] = values[5].(string)
		}
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, want, got)
}

// Neither read of the catalog looks a table up by its name or its oid, which
// CockroachDB answers by walking every table of the database: with a
// thousand tables the lookups of sixty outlast the catalog timeout.
func TestCatalogRead_LooksUpNoTableOnItsOwn(t *testing.T) {
	conn, near, far := twoSchemas(t)
	siteKeys(t, conn, near, far)
	tables := []string{"orders", "sites", far + ".sites"}
	names := make([]string, len(tables))
	for i, table := range tables {
		names[i] = quoted(table)
	}
	// queryOid is CockroachDB's span for one such lookup.
	lookups := func(t *testing.T, statement string, args ...any) int {
		t.Helper()
		ctx := crdbtest.Context(t)
		_, err := conn.Exec(ctx, `SET tracing = on`)
		require.NoError(t, err)
		rows, err := conn.Query(ctx, statement, args...)
		require.NoError(t, err)
		rows.Close()
		require.NoError(t, rows.Err())
		_, err = conn.Exec(ctx, `SET tracing = off`)
		require.NoError(t, err)
		var count int
		err = conn.QueryRow(ctx, `SELECT count(DISTINCT span) FROM [SHOW TRACE FOR SESSION] WHERE operation = 'queryOid'`).Scan(&count)
		require.NoError(t, err)
		return count
	}
	require.Positive(t, lookups(t, `SELECT to_regclass('sites')`), "the span a lookup is traced as")
	assert.Zero(t, lookups(t, pgxconn.CockroachDBColumns, tables, names), "the columns' read")
	assert.Zero(t, lookups(t, pgxconn.CockroachDBConstraints, tables, names), "the constraints' read")
}
