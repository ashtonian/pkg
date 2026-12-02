package pgxconn

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// catalogSQL reads the columns of the tables its parameters name: a text
// array of the names statements name them by, each optionally
// schema-qualified as a lookup's table is, and beside each its quoted
// form (quotedTables), which resolves it: one row for each column, and one
// with no column for a table the search path finds none of. Each column's
// type is resolved through any domains it is over (typbasetype,
// recursively) to the base its values are, and an enum base's labels are
// read in their sort order. PostgreSQL and CockroachDB answer it alike.
const catalogSQL = `WITH RECURSIVE
named AS (
	SELECT n.name, to_regclass(n.quoted) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
),
cols AS (
	SELECT named.name, a.attname::text AS col, a.atttypid AS of_type
	FROM named JOIN pg_catalog.pg_attribute AS a ON a.attrelid = named.rel
	WHERE a.attnum > 0 AND NOT a.attisdropped
),
bases (of_type, base) AS (
	SELECT DISTINCT of_type, of_type FROM cols
	UNION ALL
	SELECT bases.of_type, t.typbasetype
	FROM bases JOIN pg_catalog.pg_type AS t ON t.oid = bases.base
	WHERE t.typtype = 'd'
),
resolved AS (
	SELECT bases.of_type, bases.base, t.typtype = 'e' AS enum
	FROM bases JOIN pg_catalog.pg_type AS t ON t.oid = bases.base
	WHERE t.typtype <> 'd'
)
SELECT named.name, named.rel IS NOT NULL,
	COALESCE(cols.col, ''),
	COALESCE(format_type(cols.of_type, NULL), ''),
	COALESCE(resolved.base <> cols.of_type, false),
	COALESCE(format_type(resolved.base, NULL), ''),
	COALESCE(resolved.enum, false),
	(SELECT array_agg(e.enumlabel::text ORDER BY e.enumsortorder) FROM pg_catalog.pg_enum AS e WHERE resolved.enum AND e.enumtypid = resolved.base)
FROM named
LEFT JOIN cols ON cols.name = named.name
LEFT JOIN resolved ON resolved.of_type = cols.of_type`

// ReadCatalog reads the columns of tables from the database's catalog in
// one statement, the stage core.StageCatalog of op, sent as any other
// statement is, its acquire included, and bounded by the catalog timeout,
// a deadline of its own: ctx carries no cancellation (sqlexec.Catalog).
func (d DB) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (core.Catalog, error) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.CatalogTimeout)
	defer cancel()
	catalog := core.Catalog{}
	read := func(rows backend.Rows) error {
		err := scanCatalog(rows, catalog)
		return err
	}
	err := d.Send(ctx, op, sqlexec.Step{Name: core.StageCatalog, SQL: catalogSQL, Args: []any{tables, quotedTables(tables)}, Read: read})
	if err != nil {
		return nil, err
	}
	return catalog, nil
}

// quotedTables are tables as statements quote them, each part of a
// schema-qualified name quoted on its own ("authz"."node_closure"), as
// filter quotes a lookup's table: the text to_regclass resolves each by.
func quotedTables(tables []string) []string {
	quoted := make([]string, len(tables))
	for i, table := range tables {
		quoted[i] = pgx.Identifier(strings.Split(table, ".")).Sanitize()
	}
	return quoted
}

// Querier is what QueryCatalog sends its read on: a pgx pool, connection
// or transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// QueryCatalog is ReadCatalog's read of the columns of tables, its
// statement and its decoding, sent on q as an application's own statement:
// it reports no stage, and ctx is its only bound.
func QueryCatalog(ctx context.Context, q Querier, tables []string) (core.Catalog, error) {
	rows, err := q.Query(ctx, catalogSQL, tables, quotedTables(tables))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	catalog := core.Catalog{}
	err = scanCatalog(rows, catalog)
	if err != nil {
		return nil, err
	}
	return catalog, nil
}

// scanCatalog adds the rows of catalogSQL to catalog: each present table,
// with each of its columns.
func scanCatalog(rows filter.Rows, catalog core.Catalog) error {
	for rows.Next() {
		var (
			table, column string
			present       bool
			c             core.CatalogColumn
		)
		err := rows.Scan(&table, &present, &column, &c.Type, &c.Domain, &c.Base, &c.Enum, &c.Labels)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		columns, ok := catalog[table]
		if !ok {
			columns = map[string]core.CatalogColumn{}
			catalog[table] = columns
		}
		if column != "" {
			columns[column] = c
		}
	}
	err := rows.Err()
	return err
}
