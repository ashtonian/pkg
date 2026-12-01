package quarrysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// catalogSQL reads, through SQLite's pragma functions, the columns and
// unique indexes of the tables its parameter names, a JSON array of
// [name, schema, table] for each, schema null for a name a statement
// resolves as SQLite does (temp, then main, then the attached databases).
// Each row is of one table present, by its name in the parameter, and of
// one kind: a column ('c', its name), generated and hidden ones included
// (pragma_table_xinfo), as a statement may name each; or a key column of
// a unique index over whole rows ('i', the index's name, its origin and
// the column), in index order, and one with no index for a table or view
// present without one. A table absent from every schema has no row. An
// index over an expression has a column without a name, and is left out
// as it is read (scanCatalog).
const catalogSQL = `WITH named (name, schema, tbl) AS (
	SELECT value ->> '$[0]', value ->> '$[1]', value ->> '$[2]' FROM json_each(?1)
),
present AS (
	SELECT named.name, named.schema, named.tbl FROM named
	WHERE EXISTS (SELECT 1 FROM pragma_table_list(named.tbl) AS t WHERE named.schema IS NULL OR t.schema = named.schema)
)
SELECT present.name, 'c', col.name, '', NULL, col.cid
FROM present
JOIN pragma_table_xinfo(present.tbl, present.schema) AS col
UNION ALL
SELECT present.name, 'i', coalesce(il.name, ''), coalesce(il.origin, ''), ii.name, coalesce(ii.seqno, 0)
FROM present
LEFT JOIN pragma_index_list(present.tbl, present.schema) AS il ON il."unique" AND NOT il.partial
LEFT JOIN pragma_index_info(il.name, present.schema) AS ii
ORDER BY 1, 2, 3, 6`

// foreignSQL reads the foreign keys of the tables its parameter names, as
// catalogSQL's do: a row for each column of each foreign key, in its
// order, with the table it references, by the name the parameter gives it
// where it names it (SQLite compares names in any case) and as the schema
// wrote it otherwise, the column it references, the referenced table's
// key column at its position where the key names none, its ON DELETE
// action, and whether the connection enforces foreign keys
// (PRAGMA foreign_keys).
const foreignSQL = `WITH named (name, schema, tbl) AS (
	SELECT value ->> '$[0]', value ->> '$[1]', value ->> '$[2]' FROM json_each(?1)
)
SELECT named.name, fk.id, fk."from",
	coalesce(
		(SELECT r.name FROM named AS r
			WHERE r.tbl = fk."table" COLLATE NOCASE AND (r.schema IS NULL OR named.schema IS NULL OR r.schema = named.schema)
			ORDER BY r.name LIMIT 1),
		fk."table"),
	coalesce(fk."to", (SELECT p.name FROM pragma_table_info(fk."table", named.schema) AS p WHERE p.pk = fk.seq + 1), ''),
	fk.on_delete,
	(SELECT foreign_keys FROM pragma_foreign_keys)
FROM named
JOIN pragma_foreign_key_list(named.tbl, named.schema) AS fk
ORDER BY named.name, fk.id, fk.seq`

// catalog reads SQLite's catalog for the root package's check
// (sqlexec.Catalog) on on, the database or a transaction a request runs in
// (sqlexec.Config.TxCatalog): which tables are present, their columns'
// names, their unique indexes and their foreign keys. SQLite declares no
// column type a resource could contradict, so a column has none, and it
// compares column names ignoring ASCII case, as the read keys them.
type catalog struct {
	on      sqlexec.Sender
	timeout time.Duration
}

// ReadCatalog reads tables' columns and unique indexes, the stage
// core.StageCatalog of op, then their foreign keys, the stage
// core.StageConstraints, sent
// together, bounded by the catalog timeout, a deadline of its own: ctx
// carries no cancellation (sqlexec.Catalog). An index SQLite names
// itself, a UNIQUE or PRIMARY KEY clause's, has no name, nor has a
// foreign key: SQLite keeps none of the clause's.
func (c catalog) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	named, err := namedTables(tables)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	read := backend.CatalogRead{
		Columns:     core.Catalog{},
		FoldName:    dialect.SQLite{}.FoldIdent,
		Constraints: map[string]backend.TableConstraints{},
	}
	scanTables := func(rows backend.Rows) error {
		scanErr := scanCatalog(rows, read)
		return scanErr
	}
	scanForeign := func(rows backend.Rows) error {
		scanErr := scanForeignKeys(rows, &read)
		return scanErr
	}
	err = c.on.Send(ctx, op,
		sqlexec.Step{Name: core.StageCatalog, SQL: catalogSQL, Args: []any{named}, Read: scanTables},
		sqlexec.Step{Name: core.StageConstraints, SQL: foreignSQL, Args: []any{named}, Read: scanForeign})
	if err != nil {
		return backend.CatalogRead{}, err
	}
	return read, nil
}

// scanForeignKeys adds the rows of foreignSQL to read: each foreign key to
// its table's constraints, and whether the connection enforces them. The
// rows of one foreign key are adjacent, in its order.
func scanForeignKeys(rows backend.Rows, read *backend.CatalogRead) error {
	var (
		pending      backend.ForeignKey
		pendingTable string
		pendingID    = -1
	)
	keep := func() {
		if pendingID < 0 {
			return
		}
		c := read.Constraints[pendingTable]
		c.Foreign = append(c.Foreign, pending)
		read.Constraints[pendingTable] = c
	}
	for rows.Next() {
		var (
			table, from, referenced, to, onDelete string
			id                                    int
			enforced                              bool
		)
		err := rows.Scan(&table, &id, &from, &referenced, &to, &onDelete, &enforced)
		if err != nil {
			return err
		}
		read.ForeignKeysUnenforced = !enforced
		if table != pendingTable || id != pendingID {
			keep()
			pending = backend.ForeignKey{Referenced: referenced, OnDelete: onDelete}
			pendingTable, pendingID = table, id
		}
		pending.Columns = append(pending.Columns, from)
		pending.ReferencedColumns = append(pending.ReferencedColumns, to)
	}
	keep()
	err := rows.Err()
	return err
}

// namedTables is tables as catalogSQL's parameter: each name, its schema
// where it is qualified (main.items), null where it is not, and its
// table.
func namedTables(tables []string) (string, error) {
	named := make([][3]*string, len(tables))
	for i, table := range tables {
		name := table
		entry := [3]*string{&name, nil, &name}
		schema, bare, qualified := strings.Cut(table, ".")
		if qualified {
			entry[1], entry[2] = &schema, &bare
		}
		named[i] = entry
	}
	encoded, err := json.Marshal(named)
	if err != nil {
		return "", err
	}
	text := string(encoded)
	return text, nil
}

// scanCatalog adds the rows of catalogSQL to read: each table present,
// each of its columns, by its name folded as SQLite compares it, and each
// of its unique indexes whose every column has a name. The rows of one
// index are adjacent, in index order.
func scanCatalog(rows backend.Rows, read backend.CatalogRead) error {
	var pending pendingIndex
	for rows.Next() {
		var (
			table, kind, name, origin string
			column                    sql.NullString
			// seq orders the rows alone.
			seq int
		)
		err := rows.Scan(&table, &kind, &name, &origin, &column, &seq)
		if err != nil {
			return err
		}
		_, seen := read.Columns[table]
		if !seen {
			read.Columns[table] = map[string]core.CatalogColumn{}
			read.Constraints[table] = backend.TableConstraints{}
		}
		if kind == "c" {
			read.Columns[table][read.FoldName(name)] = core.CatalogColumn{}
			continue
		}
		if name == "" {
			continue
		}
		if pending.table != table || pending.name != name {
			pending.keep(read)
			pending = pendingIndex{table: table, name: name, index: backend.UniqueIndex{Primary: origin == "pk"}}
			// Only an index CREATE UNIQUE INDEX made has a name the
			// schema chose; SQLite names a clause's itself.
			if origin == "c" {
				pending.index.Name = name
			}
		}
		if !column.Valid {
			pending.overExpression = true
			continue
		}
		pending.index.Columns = append(pending.index.Columns, column.String)
	}
	pending.keep(read)
	err := rows.Err()
	return err
}

// pendingIndex is the index scanCatalog is reading the rows of: of table,
// SQLite's name for it, name; empty before the first.
type pendingIndex struct {
	table, name    string
	index          backend.UniqueIndex
	overExpression bool
}

// keep adds the index to its table's constraints in read, unless it is
// none or over an expression.
func (p pendingIndex) keep(read backend.CatalogRead) {
	if p.name == "" || p.overExpression {
		return
	}
	c := read.Constraints[p.table]
	c.Unique = append(c.Unique, p.index)
	read.Constraints[p.table] = c
}
