package pgxconn

import (
	"context"
	"strings"
	"time"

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
// read in their sort order. A timestamp base's precision is the column's
// type modifier (timestamptz(3)), else the first a domain over it
// declares, -1 when none does. PostgreSQL and CockroachDB answer it alike.
const catalogSQL = `WITH RECURSIVE
named AS (
	SELECT n.name, to_regclass(n.quoted) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
),
cols AS (
	SELECT named.name, a.attname::text AS col, a.atttypid AS of_type, a.atttypmod AS typmod
	FROM named JOIN pg_catalog.pg_attribute AS a ON a.attrelid = named.rel
	WHERE a.attnum > 0 AND NOT a.attisdropped
),
bases (of_type, base, typmod) AS (
	SELECT DISTINCT of_type, of_type, CAST(-1 AS int4) FROM cols
	UNION ALL
	SELECT bases.of_type, t.typbasetype, CASE WHEN bases.typmod = -1 THEN t.typtypmod ELSE bases.typmod END
	FROM bases JOIN pg_catalog.pg_type AS t ON t.oid = bases.base
	WHERE t.typtype = 'd'
),
resolved AS (
	SELECT bases.of_type, bases.base, bases.typmod, t.typtype = 'e' AS enum
	FROM bases JOIN pg_catalog.pg_type AS t ON t.oid = bases.base
	WHERE t.typtype <> 'd'
)
SELECT named.name, named.rel IS NOT NULL,
	COALESCE(cols.col, ''),
	COALESCE(format_type(cols.of_type, NULL), ''),
	COALESCE(resolved.base <> cols.of_type, false),
	COALESCE(format_type(resolved.base, NULL), ''),
	COALESCE(resolved.enum, false),
	(SELECT array_agg(e.enumlabel::text ORDER BY e.enumsortorder) FROM pg_catalog.pg_enum AS e WHERE resolved.enum AND e.enumtypid = resolved.base),
	CASE WHEN resolved.base IN ('timestamp'::regtype::oid, 'timestamptz'::regtype::oid)
		THEN CASE WHEN cols.typmod <> -1 THEN cols.typmod ELSE resolved.typmod END
	END
FROM named
LEFT JOIN cols ON cols.name = named.name
LEFT JOIN resolved ON resolved.of_type = cols.of_type`

// constraintsSQL reads the constraints of the tables its parameters name,
// as catalogSQL's do: a row for each unique index over the table's own
// columns ('u'), its name, whether it is the key's, and its key columns in
// index order (an INCLUDE or STORING column is none); and a row for each
// foreign key ('f'), its name, its columns, the table it references, by
// the name the parameters give it where they name it and as the search
// path shows it otherwise, the referenced columns, paired in order, and
// its ON DELETE action (pg_constraint.confdeltype). A unique index's row
// ends with its predicate as the database renders it (pg_get_expr), empty
// for an index over every row: scanConstraints keeps a partial index only
// where it is over the rows a column holds NULL in (backend.LiveColumn).
// An index over an expression holds no constraint a resource declares,
// and is left out. PostgreSQL and CockroachDB answer it alike.
const constraintsSQL = `WITH named AS (
	SELECT n.name, to_regclass(n.quoted) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
)
SELECT named.name, 'u', c.relname::text, i.indisprimary,
	ARRAY(
		SELECT a.attname::text
		FROM unnest(i.indkey::int2[]) WITH ORDINALITY AS k (attnum, ord)
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
		WHERE k.ord <= i.indnkeyatts
		ORDER BY k.ord
	),
	'', ARRAY[]::text[], '', COALESCE(pg_catalog.pg_get_expr(i.indpred, i.indrelid), '')
FROM named
JOIN pg_catalog.pg_index AS i ON i.indrelid = named.rel
JOIN pg_catalog.pg_class AS c ON c.oid = i.indexrelid
WHERE i.indisunique AND i.indexprs IS NULL
UNION ALL
SELECT named.name, 'f', con.conname::text, false,
	ARRAY(
		SELECT a.attname::text
		FROM unnest(con.conkey::int2[]) WITH ORDINALITY AS k (attnum, ord)
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
		ORDER BY k.ord
	),
	COALESCE(
		(SELECT ref.name FROM named AS ref WHERE ref.rel = con.confrelid ORDER BY ref.name LIMIT 1),
		con.confrelid::regclass::text
	),
	ARRAY(
		SELECT a.attname::text
		FROM unnest(con.confkey::int2[]) WITH ORDINALITY AS k (attnum, ord)
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = con.confrelid AND a.attnum = k.attnum
		ORDER BY k.ord
	),
	con.confdeltype::text, ''
FROM named
JOIN pg_catalog.pg_constraint AS con ON con.conrelid = named.rel AND con.contype = 'f'
ORDER BY 1, 2, 3`

// deleteAction is the SQL words of a pg_constraint.confdeltype code; a
// code PostgreSQL does not define is returned as it is, so a refusal
// names it.
func deleteAction(code string) string {
	switch code {
	case "a":
		return "NO ACTION"
	case "r":
		return "RESTRICT"
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	}
	return code
}

// ReadCatalog reads the columns of tables from the database's catalog,
// and their unique indexes and foreign keys unless the provider skips the
// constraint check (Config.SkipConstraints): a statement of each, sent
// together in one batch as any other statements are, its acquire
// included, the stages core.StageCatalog and core.StageConstraints of op,
// and bounded by the catalog timeout, a deadline of its own: ctx carries
// no cancellation (sqlexec.Catalog). Every table the read finds has
// constraints, none where it has no unique index or foreign key.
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
		readConstraints := func(rows backend.Rows) error {
			err := scanConstraints(rows, read.Constraints)
			return err
		}
		steps = append(steps, sqlexec.Step{Name: core.StageConstraints, SQL: constraintsSQL, Args: args, Read: readConstraints})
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

// scanConstraints adds the rows of constraintsSQL to constraints: each
// foreign key to its table's, and each unique index, but a partial one
// over other rows than those a column holds NULL in.
func scanConstraints(rows filter.Rows, constraints map[string]backend.TableConstraints) error {
	for rows.Next() {
		var (
			table, kind, name, referenced, action, predicate string
			primary                                          bool
			columns, referencedColumns                       []string
		)
		err := rows.Scan(&table, &kind, &name, &primary, &columns, &referenced, &referencedColumns, &action, &predicate)
		if err != nil {
			return err
		}
		c := constraints[table]
		if kind == "f" {
			fk := backend.ForeignKey{Name: name, Columns: columns, Referenced: referenced, ReferencedColumns: referencedColumns, OnDelete: deleteAction(action)}
			c.Foreign = append(c.Foreign, fk)
			constraints[table] = c
			continue
		}
		index := backend.UniqueIndex{Name: name, Primary: primary, Columns: columns}
		if predicate != "" {
			liveOn, live := backend.LiveColumn(predicate)
			if !live {
				continue
			}
			index.LiveOn = liveOn
		}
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
			precision     *int32
		)
		err := rows.Scan(&table, &present, &column, &c.Type, &c.Domain, &c.Base, &c.Enum, &c.Labels, &precision)
		if err != nil {
			return err
		}
		if !present {
			continue
		}
		c.Resolution = timestampResolution(precision)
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

// microsecondDigits are the fractional digits of a second a timestamp
// stores when its type declares no precision.
const microsecondDigits = 6

// timestampResolution is the step a timestamp column stores at precision,
// its fractional digits of a second (-1 for the default, a microsecond),
// and zero for nil, a column that is no timestamp.
func timestampResolution(precision *int32) time.Duration {
	if precision == nil {
		return 0
	}
	digits := int(*precision)
	if digits < 0 || digits > microsecondDigits {
		digits = microsecondDigits
	}
	resolution := time.Microsecond
	for range microsecondDigits - digits {
		resolution *= 10
	}
	return resolution
}
