package quarrysql

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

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
// (pragma_table_xinfo), as a statement may name each, with its place in the
// primary key, 0 for none, whether it is declared NOT NULL, and whether it
// declares a default or is generated, so the database fills it; or a key
// column of a unique index over whole rows ('i', the index's name, its
// origin and the column), in index order, and one with no index for a table
// or view present without one. A table absent from every schema has no row. An
// index over an expression has a column without a name, and is left out
// as it is read (scanCatalog). An index row also says whether the index is
// partial, and names the schema that holds the table, the one a statement
// resolves its name in, whose sqlite_schema keeps the index's predicate
// (predicateSQL): temp, then main, then the attached databases in the
// order they were attached.
const catalogSQL = `WITH named (name, schema, tbl) AS (
	SELECT value ->> '$[0]', value ->> '$[1]', value ->> '$[2]' FROM json_each(?1)
),
present AS (
	SELECT named.name, named.tbl,
		coalesce(named.schema, (
			SELECT t.schema FROM pragma_table_list(named.tbl) AS t
			JOIN pragma_database_list AS d ON d.name = t.schema
			ORDER BY d.name <> 'temp', d.seq LIMIT 1
		)) AS schema
	FROM named
	WHERE EXISTS (SELECT 1 FROM pragma_table_list(named.tbl) AS t WHERE named.schema IS NULL OR t.schema = named.schema)
)
SELECT present.name, 'c', col.name, '', NULL, col.cid, 0, '', col.pk, col."notnull",
	col.dflt_value IS NOT NULL OR col.hidden IN (2, 3)
FROM present
JOIN pragma_table_xinfo(present.tbl, present.schema) AS col
UNION ALL
SELECT present.name, 'i', coalesce(il.name, ''), coalesce(il.origin, ''), ii.name, coalesce(ii.seqno, 0), coalesce(il.partial, 0), coalesce(present.schema, ''), 0, 0, 0
FROM present
LEFT JOIN pragma_index_list(present.tbl, present.schema) AS il ON il."unique"
LEFT JOIN pragma_index_info(il.name, present.schema) AS ii
ORDER BY 1, 2, 3, 6`

// predicateSQL reads, from a schema's sqlite_schema, the statement that
// created each index its parameter names, a JSON array of their names, as
// SQLite keeps it: the predicate of a partial index is in no pragma's
// answer. %s is the schema, quoted.
const predicateSQL = `SELECT name, sql FROM %s.sqlite_schema WHERE type = 'index' AND name IN (SELECT value FROM json_each(?1))`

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
	on sqlexec.Sender
}

// ReadCatalog reads tables' columns and unique indexes, the stage
// core.StageCatalog of op, then their foreign keys, the stage
// core.StageConstraints, sent together within ctx's deadline, the
// catalog timeout (sqlexec.Catalog). An index SQLite names
// itself, a UNIQUE or PRIMARY KEY clause's, has no name, nor has a
// foreign key: SQLite keeps none of the clause's.
func (c catalog) ReadCatalog(ctx context.Context, op backend.Request, tables []string) (backend.CatalogRead, error) {
	named, err := namedTables(tables)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	read := backend.CatalogRead{
		Columns:     core.Catalog{},
		FoldName:    dialect.SQLite{}.FoldIdent,
		Constraints: map[string]backend.TableConstraints{},
	}
	var partials []pendingIndex
	scanTables := func(rows backend.Rows) error {
		var scanErr error
		partials, scanErr = scanCatalog(rows, read)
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
	err = c.readPredicates(ctx, op, partials, read)
	if err != nil {
		return backend.CatalogRead{}, err
	}
	return read, nil
}

// readPredicates reads the predicates of partials, the partial unique
// indexes scanCatalog found, the stage core.StageConstraints of op: a
// statement for each schema holding one, sent together, and none when
// there are none. It keeps in read each that is over the rows a column
// holds NULL in (backend.LiveColumn).
func (c catalog) readPredicates(ctx context.Context, op backend.Request, partials []pendingIndex, read backend.CatalogRead) error {
	if len(partials) == 0 {
		return nil
	}
	bySchema := map[string][]string{}
	for _, p := range partials {
		bySchema[p.schema] = append(bySchema[p.schema], p.name)
	}
	statements := map[string]map[string]string{}
	steps := make([]sqlexec.Step, 0, len(bySchema))
	for _, schema := range slices.Sorted(maps.Keys(bySchema)) {
		names, err := json.Marshal(bySchema[schema])
		if err != nil {
			return err
		}
		held := map[string]string{}
		statements[schema] = held
		readStatements := func(rows backend.Rows) error {
			for rows.Next() {
				var name, statement string
				scanErr := rows.Scan(&name, &statement)
				if scanErr != nil {
					return scanErr
				}
				held[name] = statement
			}
			rowsErr := rows.Err()
			return rowsErr
		}
		query := fmt.Sprintf(predicateSQL, dialect.SQLite{}.QuoteIdent(schema))
		steps = append(steps, sqlexec.Step{Name: core.StageConstraints, SQL: query, Args: []any{string(names)}, Read: readStatements})
	}
	err := c.on.Send(ctx, op, steps...)
	if err != nil {
		return err
	}
	for _, p := range partials {
		statement := statements[p.schema][p.name]
		predicate, partial := indexPredicate(statement)
		if !partial {
			continue
		}
		liveOn, live := backend.LiveColumn(predicate)
		if !live {
			continue
		}
		p.index.LiveOn = liveOn
		p.keep(read)
	}
	return nil
}

// indexPredicate is the predicate of statement, a CREATE INDEX statement
// as SQLite keeps it, the text after the WHERE that follows its column
// list; false when it has none. Quoted names and literals hold no
// parenthesis that counts.
func indexPredicate(statement string) (string, bool) {
	depth := 0
	var quote byte
	for i := 0; i < len(statement); i++ {
		c := statement[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '`' || c == '\'':
			quote = c
		case c == '[':
			quote = ']'
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth != 0 {
				continue
			}
			rest := strings.TrimSpace(statement[i+1:])
			keyword := len(rest) > len("WHERE") && strings.EqualFold(rest[:len("WHERE")], "WHERE")
			if !keyword {
				return "", false
			}
			// SQLite needs no space before a quoted identifier.
			after := rest[len("WHERE")]
			if !strings.ContainsRune(" \t\n\r\f(\"`[", rune(after)) {
				return "", false
			}
			predicate := rest[len("WHERE"):]
			return predicate, true
		}
	}
	return "", false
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
// of its unique indexes whose every column has a name, but the partial
// ones, which it returns for their predicates to be read
// (catalog.readPredicates). A table's columns come before its indexes, and
// the rows of one index are adjacent, in index order.
func scanCatalog(rows backend.Rows, read backend.CatalogRead) ([]pendingIndex, error) {
	var pending pendingIndex
	var partials []pendingIndex
	keys := map[string]*tableKey{}
	settle := func() {
		if pending.partial && pending.name != "" && !pending.overExpression {
			partials = append(partials, pending)
			return
		}
		pending.keep(read)
	}
	for rows.Next() {
		var (
			table, kind, name, origin, schema string
			column                            sql.NullString
			// seq orders the rows alone.
			seq, keyPlace            int
			partial, notNull, filled bool
		)
		err := rows.Scan(&table, &kind, &name, &origin, &column, &seq, &partial, &schema, &keyPlace, &notNull, &filled)
		if err != nil {
			return nil, err
		}
		_, seen := read.Columns[table]
		if !seen {
			read.Columns[table] = map[string]core.CatalogColumn{}
			read.Constraints[table] = backend.TableConstraints{}
			keys[table] = &tableKey{notNull: map[string]bool{}}
		}
		if kind == "c" {
			folded := read.FoldName(name)
			read.Columns[table][folded] = core.CatalogColumn{HasDefault: filled}
			keys[table].notNull[folded] = notNull
			if keyPlace > 0 {
				keys[table].columns = append(keys[table].columns, keyColumn{place: keyPlace, name: name})
			}
			continue
		}
		if name == "" {
			continue
		}
		if pending.table != table || pending.name != name {
			settle()
			pending = pendingIndex{table: table, name: name, schema: schema, partial: partial, index: backend.UniqueIndex{Primary: origin == "pk"}}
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
	settle()
	err := rows.Err()
	if err != nil {
		return nil, err
	}
	for table, key := range keys {
		constraints := read.Constraints[table]
		rowid, isRowid := key.rowid(constraints.Unique)
		if isRowid {
			folded := read.FoldName(rowid)
			column := read.Columns[table][folded]
			column.HasDefault = true
			read.Columns[table][folded] = column
		}
		constraints.Unique = key.complete(constraints.Unique, read.FoldName)
		read.Constraints[table] = constraints
	}
	return partials, nil
}

// tableKey is what SQLite's column list says of a table's keys: the
// primary key's columns, and which columns are declared NOT NULL, by folded
// name.
type tableKey struct {
	columns []keyColumn
	notNull map[string]bool
}

// keyColumn is a column of a table's primary key, at its place in it.
type keyColumn struct {
	place int
	name  string
}

// rowid is the key column that is the table's rowid, an INTEGER PRIMARY KEY,
// which SQLite fills when an insert leaves it out; false for a table whose
// primary key has an index (indexes, its unique indexes), or that has none.
// INTEGER PRIMARY KEY DESC and a WITHOUT ROWID table's key have one.
func (k *tableKey) rowid(indexes []backend.UniqueIndex) (string, bool) {
	if len(k.columns) != 1 || primaryIndexed(indexes) {
		return "", false
	}
	column := k.columns[0].name
	return column, true
}

// primaryIndexed reports whether indexes, a table's unique indexes, hold
// one of its primary key: every primary key but the rowid's has one.
func primaryIndexed(indexes []backend.UniqueIndex) bool {
	indexed := slices.ContainsFunc(indexes, func(index backend.UniqueIndex) bool { return index.Primary })
	return indexed
}

// complete is indexes, the table's unique indexes over every row, with the
// primary key SQLite lists no index for and each one's columns that may
// hold NULL. An INTEGER PRIMARY KEY is the table's rowid, so it has no
// index, and it never holds NULL though nothing declares it NOT NULL.
func (k *tableKey) complete(indexes []backend.UniqueIndex, fold func(string) string) []backend.UniqueIndex {
	if len(k.columns) > 0 && !primaryIndexed(indexes) {
		slices.SortFunc(k.columns, func(a, b keyColumn) int {
			order := cmp.Compare(a.place, b.place)
			return order
		})
		key := backend.UniqueIndex{Primary: true}
		for _, column := range k.columns {
			key.Columns = append(key.Columns, column.name)
			k.notNull[fold(column.name)] = true
		}
		indexes = append([]backend.UniqueIndex{key}, indexes...)
	}
	for i := range indexes {
		for _, column := range indexes[i].Columns {
			notNull := k.notNull[fold(column)]
			if !notNull {
				indexes[i].Nullable = append(indexes[i].Nullable, column)
			}
		}
	}
	return indexes
}

// pendingIndex is the index scanCatalog is reading the rows of: of table,
// SQLite's name for it, name, in schema, the table's; empty before the
// first. partial marks a partial index.
type pendingIndex struct {
	table, name, schema string
	index               backend.UniqueIndex
	overExpression      bool
	partial             bool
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
