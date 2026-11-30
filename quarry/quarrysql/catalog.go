package quarrysql

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// catalogSQL reads, through SQLite's pragma functions, the unique indexes
// of the tables its parameter names, a JSON array of [name, schema,
// table] for each, schema null for a name a statement resolves as SQLite
// does (temp, then main, then the attached databases): one row for each
// key column of each unique index over whole rows, in index order, and
// one with no index for a table or view present without one. A table
// absent from every schema has no row. An index over an expression has a
// column without a name, and is left out as it is read (scanUnique).
const catalogSQL = `WITH named (name, schema, tbl) AS (
	SELECT value ->> '$[0]', value ->> '$[1]', value ->> '$[2]' FROM json_each(?1)
)
SELECT named.name, coalesce(il.name, ''), coalesce(il.origin, ''), ii.name
FROM named
LEFT JOIN pragma_index_list(named.tbl, named.schema) AS il ON il."unique" AND NOT il.partial
LEFT JOIN pragma_index_info(il.name, named.schema) AS ii
WHERE EXISTS (SELECT 1 FROM pragma_table_list(named.tbl) AS t WHERE named.schema IS NULL OR t.schema = named.schema)
ORDER BY named.name, il.name, ii.seqno`

// catalog reads SQLite's catalog for the root package's check
// (sqlexec.Catalog) on on, the database or a transaction a request runs in
// (sqlexec.Config.TxCatalog): which tables are present, and their unique
// indexes. SQLite declares no column type a resource could contradict, so
// a present table has no columns.
type catalog struct {
	on      sqlexec.Sender
	timeout time.Duration
}

// ReadCatalog reads tables' unique indexes in one statement, the stage
// core.StageCatalog of op, bounded by the catalog timeout, a deadline of
// its own: ctx carries no cancellation (sqlexec.Catalog). An index SQLite
// names itself, a UNIQUE or PRIMARY KEY clause's, has no name: SQLite
// keeps none of the clause's.
func (c catalog) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	named, err := namedTables(tables)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	read := backend.CatalogRead{Columns: core.Catalog{}, Constraints: map[string]backend.TableConstraints{}}
	scan := func(rows backend.Rows) error {
		err := scanUnique(rows, read)
		return err
	}
	err = c.on.Send(ctx, op, sqlexec.Step{Name: core.StageCatalog, SQL: catalogSQL, Args: []any{named}, Read: scan})
	if err != nil {
		return backend.CatalogRead{}, err
	}
	return read, nil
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

// scanUnique adds the rows of catalogSQL to read: each table present, and
// each of its unique indexes whose every column has a name. The rows of
// one index are adjacent, in index order.
func scanUnique(rows backend.Rows, read backend.CatalogRead) error {
	var pending pendingIndex
	for rows.Next() {
		var (
			table, name, origin string
			column              sql.NullString
		)
		err := rows.Scan(&table, &name, &origin, &column)
		if err != nil {
			return err
		}
		read.Columns[table] = map[string]core.CatalogColumn{}
		_, seen := read.Constraints[table]
		if !seen {
			read.Constraints[table] = backend.TableConstraints{}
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

// pendingIndex is the index scanUnique is reading the rows of: of table,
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
