package backend

import (
	"context"

	"github.com/ashtonian/pkg/quarry/core"
)

// CatalogReader reads the catalog of a provider's database, which declares
// the type of each column of the tables the application created and the
// constraints its migrations created: the root package checks what each
// resource declares of its columns and its unique constraints against it
// (quarry.Provider.Check). The SQL providers have one (Provider.Catalog);
// a database that holds its tables itself (memory, Declarer) has none,
// and nothing to check.
//
// The executor of a joined transaction (DB.Join) is one too where the
// provider reads the catalog in the transaction a request runs in: where
// the transaction may hold the one connection a read on the database
// would wait for (SQLite), and a failed read leaves it as it was, as a
// failed statement does not on PostgreSQL. A request in that transaction
// reads there, for itself alone, under its own ctx.
type CatalogReader interface {
	// ReadCatalog reads the columns of tables, by the names the
	// resources' statements quote, and their constraints unless the
	// provider skips them, in one round trip: the stage
	// core.StageCatalog of a request of operation core.OperationCheck on
	// table's resource ("" for a check of several), and
	// core.StageConstraints after it, bounded by the
	// provider's catalog timeout. On the database that is its only bound,
	// since one read answers every caller waiting on it and ctx, the
	// starting caller's, carries its values but not its cancellation
	// (context.WithoutCancel). A table the database lacks is absent from
	// the read; a failure is the stage's (quarry.StatementFailed).
	ReadCatalog(ctx context.Context, table string, tables []string) (CatalogRead, error)
}

// CatalogRead is what one read of the catalog found of the tables it
// read.
type CatalogRead struct {
	// Columns are each table's columns with their types: a table the read
	// found is present with every column it has, each keyed by its name
	// as FoldName folds it. A column has no type where the database
	// declares none a resource could contradict (SQLite).
	Columns core.Catalog
	// FoldName is how the database compares column names, which Columns
	// keys them by: nil for exactly, as PostgreSQL and CockroachDB compare
	// the quoted names statements send; SQLite ignores ASCII case.
	FoldName func(string) string
	// Constraints are each table's constraints, by table, as Columns holds
	// its columns; nil when the provider reads none (the SQL providers'
	// SkipCatalogCheck).
	Constraints map[string]TableConstraints
	// ForeignKeysUnenforced reports a connection that enforces none of
	// the foreign keys the read found: SQLite's, unless PRAGMA
	// foreign_keys is on.
	ForeignKeysUnenforced bool
}

// Column is what r found of column of table, and whether it found it: the
// name compared as the database compares it (FoldName).
func (r CatalogRead) Column(table, column string) (core.CatalogColumn, bool) {
	name := column
	if r.FoldName != nil {
		name = r.FoldName(column)
	}
	found, ok := r.Columns.Column(table, name)
	return found, ok
}

// TableConstraints are the constraints of one table a check judges.
type TableConstraints struct {
	// Unique are the table's unique indexes over its own columns, the
	// key's included; an index over an expression, or over some of the
	// rows (a partial index), is none.
	Unique []UniqueIndex
	// Foreign are the table's foreign keys, in the order the catalog lists
	// them.
	Foreign []ForeignKey
}

// ForeignKey is a foreign key the catalog declares on a table: Columns
// reference ReferencedColumns of Referenced, paired in order, and
// OnDelete is what deleting a referenced row does to the rows that
// reference it, the rule's SQL words (NO ACTION, RESTRICT, CASCADE, SET
// NULL, SET DEFAULT).
type ForeignKey struct {
	// Name is the constraint's name; empty where the database keeps none
	// (SQLite).
	Name              string
	Columns           []string
	Referenced        string
	ReferencedColumns []string
	OnDelete          string
}

// UniqueIndex is a unique index the catalog declares: of a unique
// constraint, of the primary key (Primary), or created on its own
// (CREATE UNIQUE INDEX).
type UniqueIndex struct {
	// Name is the index's name, which is its constraint's on PostgreSQL
	// and CockroachDB; empty where the database names it itself and keeps
	// no name of the constraint (SQLite's index of a UNIQUE or PRIMARY KEY
	// clause).
	Name string
	// Columns are its columns, in index order.
	Columns []string
	Primary bool
}
