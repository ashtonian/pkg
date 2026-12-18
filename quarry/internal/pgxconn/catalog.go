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

// PostgreSQLColumns and CockroachDBColumns read the columns of the tables
// their parameters name: a text array of the names statements name them by,
// each optionally schema-qualified as a lookup's table is, and beside each
// its quoted form (quotedTables), which resolves it: one row for each
// column, and one with no column for a table the search path finds none of.
// Each column's type is resolved through any domains it is over
// (typbasetype, recursively) to the base its values are, and an enum base's
// labels are read in their sort order. A timestamp base's precision, and an
// array of timestamps', is the column's type modifier (timestamptz(3)), else
// the first a domain over it declares, -1 when none does. A column the
// database fills when an insert leaves it out has a default of its own
// (atthasdef, a generation expression's included) or of a domain it is
// (typdefault), or is an identity (attidentity). The two differ in how they
// find the tables (postgresNames, cockroachNames).
const (
	PostgreSQLColumns  = `WITH RECURSIVE` + postgresNames + columnsTail
	CockroachDBColumns = `WITH RECURSIVE` + cockroachNames + columnsTail
)

// postgresNames finds each named table by a lookup of its own.
const postgresNames = `
named AS (
	SELECT n.name, to_regclass(n.quoted) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
),`

// cockroachNames finds the named tables among every relation, read in one
// pass of pg_class: CockroachDB answers to_regclass, a regclass's text and a
// lookup of an index by its oid by walking every table, so a lookup per name
// would cost the schema's size each. The schemas are searched in the order a
// statement searches them, which current_schemas(true) gives with those
// searched unasked (pg_catalog, pg_temp), and an index is named apart from
// the tables. A name no schema of the database holds is left to
// to_regclass: one qualified by its database, or of no table.
const cockroachNames = `
relations (oid, schema, name, kind, found) AS MATERIALIZED (
	SELECT c.oid, s.nspname::text, c.relname::text, c.relkind::text,
		path.place IS NOT NULL AND row_number() OVER (PARTITION BY c.relname, c.relkind = 'i' ORDER BY path.place NULLS LAST) = 1
	FROM pg_catalog.pg_class AS c
	JOIN pg_catalog.pg_namespace AS s ON s.oid = c.relnamespace
	LEFT JOIN unnest(current_schemas(true)) WITH ORDINALITY AS path (schema, place) ON path.schema = s.nspname
),
tables (quoted, oid) AS (
	SELECT '"' || replace(schema, '"', '""') || '"."' || replace(name, '"', '""') || '"', oid FROM relations WHERE kind <> 'i'
	UNION ALL
	SELECT '"' || replace(name, '"', '""') || '"', oid FROM relations WHERE kind <> 'i' AND found
),
named AS MATERIALIZED (
	SELECT n.name, COALESCE(tables.oid, to_regclass(n.quoted)::oid) AS rel
	FROM unnest($1::text[], $2::text[]) AS n (name, quoted)
	LEFT JOIN tables ON tables.quoted = n.quoted
),`

const columnsTail = `
cols AS (
	SELECT named.name, a.attname::text AS col, a.atttypid AS of_type, a.atttypmod AS typmod,
		a.atthasdef OR a.attidentity <> '' OR a.attgenerated <> '' AS filled
	FROM named JOIN pg_catalog.pg_attribute AS a ON a.attrelid = named.rel
	WHERE a.attnum > 0 AND NOT a.attisdropped
),
bases (of_type, base, typmod, defaulted) AS (
	SELECT DISTINCT of_type, of_type, CAST(-1 AS int4), false FROM cols
	UNION ALL
	SELECT bases.of_type, t.typbasetype, CASE WHEN bases.typmod = -1 THEN t.typtypmod ELSE bases.typmod END,
		bases.defaulted OR t.typdefault IS NOT NULL
	FROM bases JOIN pg_catalog.pg_type AS t ON t.oid = bases.base
	WHERE t.typtype = 'd'
),
resolved AS (
	SELECT bases.of_type, bases.base, bases.typmod, t.typtype = 'e' AS enum, bases.defaulted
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
	CASE WHEN resolved.base IN ('timestamp'::regtype::oid, 'timestamptz'::regtype::oid, 'timestamp[]'::regtype::oid, 'timestamptz[]'::regtype::oid)
		THEN CASE WHEN cols.typmod <> -1 THEN cols.typmod ELSE resolved.typmod END
	END,
	COALESCE(cols.filled OR resolved.defaulted, false)
FROM named
LEFT JOIN cols ON cols.name = named.name
LEFT JOIN resolved ON resolved.of_type = cols.of_type`

// PostgreSQLConstraints and CockroachDBConstraints read the constraints of
// the tables their parameters name, as the columns' statements do: a row for
// each
// unique index over the table's own columns ('u'), its name, whether it is
// the key's, and its key columns in index order (an INCLUDE or STORING
// column is none); and a row for each foreign key ('f'), its name, its
// columns, the table it references, by the name the parameters give it
// where they name it and as the search path shows it otherwise, the
// referenced columns, paired in order, its ON DELETE action
// (pg_constraint.confdeltype), and the columns that action names to set. A
// unique index's row ends with its predicate as the database renders it
// (pg_get_expr), empty for an index over every row (scanConstraints keeps a
// partial index only where it is over the rows a column holds NULL in,
// backend.LiveColumn), its key columns that may hold NULL, a NOT NULL added
// NOT VALID (PostgreSQL 18) being no promise of the rows stored before it,
// and whether the index is valid. An index over an expression holds no
// constraint a resource declares, and is left out.
//
// The two differ in how they find a table or an index and name it
// (postgresNames, cockroachNames, postgresIndexes, cockroachIndexes), in the
// columns the database adds to an index, and in whether a foreign key names
// the columns it sets (postgresSetColumns, cockroachSetColumns). Each step
// is materialized, so it reads the named tables alone whatever else the
// database holds.
const (
	PostgreSQLConstraints  = `WITH` + postgresNames + uniqueIndexes + postgresIndexes + postgresSetColumns + constraintsTail
	CockroachDBConstraints = `WITH` + cockroachNames + uniqueIndexes + cockroachIndexes + cockroachSetColumns + constraintsTail
)

// postgresIndexes are the names of the indexes the read is of. It shows no
// table's name, which the statement then asks for as it needs it, and has no
// implicit column: an index's key columns are the ones it was declared over.
const postgresIndexes = `
relations (oid, name) AS MATERIALIZED (
	SELECT c.oid, c.relname::text FROM pg_catalog.pg_class AS c
	WHERE c.oid IN (SELECT indexes.indexrelid FROM indexes)
),
shown (oid, name) AS (
	SELECT CAST(0 AS oid), '' WHERE false
),
implicit (index, col) AS (
	SELECT CAST(0 AS oid), '' WHERE false
),`

// cockroachIndexes are every table's name as its regclass shows it, bare
// where the search path finds the table by it, and the implicit columns:
// those CockroachDB put before the ones an index was declared over, which
// pg_index lists among them, the shard column of a hash-sharded index (USING
// HASH) and the partitioning columns of an implicitly partitioned one
// (PARTITION ALL BY, REGIONAL BY ROW). The constraint is over the declared
// columns alone: the shard is computed from them, and CockroachDB checks an
// implicitly partitioned index's uniqueness in every partition.
const cockroachIndexes = `
shown (oid, name) AS (
	SELECT oid, CASE WHEN found THEN quote_ident(name) ELSE quote_ident(schema) || '.' || quote_ident(name) END
	FROM relations WHERE kind <> 'i'
),
implicit (index, col) AS MATERIALIZED (
	SELECT i.indexrelid, s.column_name::text
	FROM indexes AS i
	JOIN relations AS x ON x.oid = i.indexrelid
	JOIN relations AS t ON t.oid = i.indrelid
	JOIN information_schema.statistics AS s ON s.table_schema = t.schema AND s.table_name = t.name AND s.index_name = x.name
	WHERE s.implicit = 'YES' AND s.storing = 'NO'
),`

// postgresSetColumns are the columns an ON DELETE SET NULL or SET DEFAULT
// names to set. PostgreSQL 14 has neither the clause nor
// pg_constraint.confdelsetcols, so the row is read as JSON, where a missing
// column is one that is null.
const postgresSetColumns = `
set_columns (con, ord, col) AS MATERIALIZED (
	SELECT con.oid, k.ord, a.attname::text
	FROM pg_catalog.pg_constraint AS con
	CROSS JOIN LATERAL jsonb_array_elements_text(NULLIF(to_jsonb(con) -> 'confdelsetcols', 'null')) WITH ORDINALITY AS k (attnum, ord)
	JOIN pg_catalog.pg_attribute AS a ON a.attrelid = con.conrelid AND a.attnum = k.attnum::int2
	WHERE con.conrelid IN (SELECT named.rel FROM named) AND con.contype = 'f'
),`

// cockroachSetColumns are none: CockroachDB has no list of the columns an ON
// DELETE action sets.
const cockroachSetColumns = `
set_columns (con, ord, col) AS (
	SELECT CAST(0 AS oid), 0, '' WHERE false
),`

const uniqueIndexes = `
indexes AS MATERIALIZED (
	SELECT i.indexrelid, i.indrelid, i.indisprimary, i.indisvalid, i.indkey::int2[] AS indkey, i.indnkeyatts,
		COALESCE(pg_catalog.pg_get_expr(i.indpred, i.indrelid), '') AS predicate
	FROM pg_catalog.pg_index AS i
	WHERE i.indrelid IN (SELECT named.rel FROM named) AND i.indisunique AND i.indexprs IS NULL
),`

const constraintsTail = `
keys AS MATERIALIZED (
	SELECT i.indexrelid AS index, k.ord, a.attname::text AS col,
		NOT a.attnotnull OR EXISTS (
			SELECT 1 FROM pg_catalog.pg_constraint AS n
			WHERE n.conrelid = i.indrelid AND n.contype = 'n' AND NOT n.convalidated AND a.attnum = ANY (n.conkey)
		) AS nullable
	FROM indexes AS i
	CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k (attnum, ord)
	JOIN pg_catalog.pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
	WHERE k.ord <= i.indnkeyatts
		AND NOT EXISTS (SELECT 1 FROM implicit WHERE implicit.index = i.indexrelid AND implicit.col = a.attname::text)
)
SELECT named.name, 'u', relations.name, i.indisprimary,
	ARRAY(SELECT keys.col FROM keys WHERE keys.index = i.indexrelid ORDER BY keys.ord),
	'', ARRAY[]::text[], '', i.predicate,
	ARRAY(SELECT keys.col FROM keys WHERE keys.index = i.indexrelid AND keys.nullable ORDER BY keys.ord),
	i.indisvalid, ARRAY[]::text[]
FROM named
JOIN indexes AS i ON i.indrelid = named.rel
JOIN relations ON relations.oid = i.indexrelid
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
		(SELECT shown.name FROM shown WHERE shown.oid = con.confrelid),
		con.confrelid::regclass::text
	),
	ARRAY(
		SELECT a.attname::text
		FROM unnest(con.confkey::int2[]) WITH ORDINALITY AS k (attnum, ord)
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = con.confrelid AND a.attnum = k.attnum
		ORDER BY k.ord
	),
	con.confdeltype::text, '', ARRAY[]::text[], true,
	ARRAY(SELECT set_columns.col FROM set_columns WHERE set_columns.con = con.oid ORDER BY set_columns.ord)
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
// within ctx's deadline, the catalog timeout (sqlexec.Catalog). Every
// table the read finds has constraints, none where it has no unique index
// or foreign key.
func (d DB) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	read := backend.CatalogRead{Columns: core.Catalog{}}
	args := []any{tables, quotedTables(tables)}
	readColumns := func(rows backend.Rows) error {
		err := scanCatalog(rows, read.Columns)
		return err
	}
	steps := []sqlexec.Step{{Name: core.StageCatalog, SQL: d.cfg.Columns, Args: args, Read: readColumns}}
	if !d.cfg.SkipConstraints {
		read.Constraints = map[string]backend.TableConstraints{}
		readConstraints := func(rows backend.Rows) error {
			err := scanConstraints(rows, read.Constraints)
			return err
		}
		steps = append(steps, sqlexec.Step{Name: core.StageConstraints, SQL: d.cfg.Constraints, Args: args, Read: readConstraints})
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

// scanConstraints adds the rows of Config.Constraints to constraints: each
// foreign key to its table's, and each unique index, but a partial one
// over other rows than those a column holds NULL in.
func scanConstraints(rows filter.Rows, constraints map[string]backend.TableConstraints) error {
	for rows.Next() {
		var (
			table, kind, name, referenced, action, predicate string
			primary, valid                                   bool
			columns, referencedColumns, nullable, setColumns []string
		)
		err := rows.Scan(&table, &kind, &name, &primary, &columns, &referenced, &referencedColumns, &action, &predicate, &nullable, &valid, &setColumns)
		if err != nil {
			return err
		}
		c := constraints[table]
		if kind == "f" {
			fk := backend.ForeignKey{Name: name, Columns: columns, Referenced: referenced, ReferencedColumns: referencedColumns, OnDelete: deleteAction(action), SetColumns: setColumns}
			c.Foreign = append(c.Foreign, fk)
			constraints[table] = c
			continue
		}
		index := backend.UniqueIndex{Name: name, Primary: primary, Columns: columns, Nullable: nullable, Invalid: !valid}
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
// statement (PostgreSQLColumns or CockroachDBColumns) and its decoding, sent
// on q as an application's own statement: it reports no stage, and ctx is
// its only bound.
func QueryCatalog(ctx context.Context, q Querier, statement string, tables []string) (core.Catalog, error) {
	rows, err := q.Query(ctx, statement, tables, quotedTables(tables))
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

// scanCatalog adds the rows of Config.Columns to catalog: each present table,
// with each of its columns.
func scanCatalog(rows filter.Rows, catalog core.Catalog) error {
	for rows.Next() {
		var (
			table, column string
			present       bool
			c             core.CatalogColumn
			precision     *int32
		)
		err := rows.Scan(&table, &present, &column, &c.Type, &c.Domain, &c.Base, &c.Enum, &c.Labels, &precision, &c.HasDefault)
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
// and zero for nil, a column that holds no timestamps.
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
