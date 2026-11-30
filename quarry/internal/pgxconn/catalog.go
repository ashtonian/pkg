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

// uniqueSQL reads the unique indexes of the tables its parameters name, as
// catalogSQL's do: one row for each index over the table's own columns,
// its name, whether it is the key's, and its key columns in index order
// (an INCLUDE or STORING column is none). An index over an expression or
// over some of the rows (a partial index) holds no constraint a resource
// declares, and is left out. PostgreSQL and CockroachDB answer it alike.
const uniqueSQL = `WITH named AS (
	SELECT n.name, to_regclass(n.quoted) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
)
SELECT named.name, c.relname::text, i.indisprimary,
	ARRAY(
		SELECT a.attname::text
		FROM unnest(i.indkey::int2[]) WITH ORDINALITY AS k (attnum, ord)
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE k.ord <= i.indnkeyatts
		ORDER BY k.ord
	)
FROM named
JOIN pg_catalog.pg_index AS i ON i.indrelid = named.rel
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
WHERE i.indisunique AND i.indpred IS NULL AND i.indexprs IS NULL
ORDER BY named.name, c.relname`

// ReadCatalog reads the columns of tables from the database's catalog,
// and their unique indexes unless the provider skips the constraint check
// (Config.SkipConstraints): a statement of each, sent together in one
// batch as any other statements are, its acquire included, the stages
// core.StageCatalog and core.StageConstraints of op, and bounded by the
// catalog timeout, a deadline of its own: ctx carries no cancellation
// (sqlexec.Catalog). Every table the read finds has constraints, none
// where it has no unique index.
func (d DB) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	ctx, cancel := context.WithTimeout(ctx, d.cfg.CatalogTimeout)
	defer cancel()
	read := backend.CatalogRead{Columns: core.Catalog{}}
	args := []any{tables, quotedTables(tables)}
	readColumns := func(rows backend.Rows) error {
		err := scanCatalog(rows, read.Columns)
		return err
	}
	steps := []sqlexec.Step{{Name: core.StageCatalog, SQL: catalogSQL, Args: args, Read: readColumns}}
	if !d.cfg.SkipConstraints {
		read.Constraints = map[string]backend.TableConstraints{}
		readUnique := func(rows backend.Rows) error {
			err := scanUnique(rows, read.Constraints)
			return err
		}
		steps = append(steps, sqlexec.Step{Name: core.StageConstraints, SQL: uniqueSQL, Args: args, Read: readUnique})
	}
	err := d.Send(ctx, op, steps...)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	if read.Constraints != nil {
		for table := range read.Columns {
			_, indexed := read.Constraints[table]
			if !indexed {
				read.Constraints[table] = backend.TableConstraints{}
			}
		}
	}
	return read, nil
}

// scanUnique adds the rows of uniqueSQL to constraints: each index to its
// table's.
func scanUnique(rows filter.Rows, constraints map[string]backend.TableConstraints) error {
	for rows.Next() {
		var (
			table string
			index backend.UniqueIndex
		)
		err := rows.Scan(&table, &index.Name, &index.Primary, &index.Columns)
		if err != nil {
			return err
		}
		c := constraints[table]
		c.Unique = append(c.Unique, index)
		constraints[table] = c
	}
	err := rows.Err()
	return err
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
