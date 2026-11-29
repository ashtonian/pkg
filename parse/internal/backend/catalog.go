package backend

import "context"

// CatalogReader reads the catalog of a provider's database, which declares
// the type of each column of the tables the application created: the root
// package checks what each resource declares of its columns against it
// (parse.Provider.Check). The PostgreSQL and CockroachDB providers have
// one (Provider.Catalog); a database whose tables declare nothing a
// resource could contradict (SQLite) or that holds its tables itself
// (memory, Declarer) has none, and nothing to check.
type CatalogReader interface {
	// ReadCatalog reads the columns of tables, by the names the
	// resources' statements quote, in one statement: the stage
	// core.StageCatalog of a request of operation core.OperationCheck on
	// table's resource ("" for a check of several), bounded by the
	// provider's catalog timeout. A table the database lacks is absent
	// from the catalog; a failure is the stage's
	// (parse.StatementFailed).
	ReadCatalog(ctx context.Context, table string, tables []string) (Catalog, error)
}

// Catalog is the columns of the tables a read covered, by table, each
// table's by column name.
type Catalog map[string]map[string]ColumnType

// ColumnType is a column's type as the database's catalog declares it.
type ColumnType struct {
	// Type is the column's type, as the database names it.
	Type string
	// Domain reports that Type is a domain, whose values are Base's.
	Domain bool
	// Base is the type of the column's values: Type, or the type the
	// domain Type is over, through any domain that is over in turn.
	Base string
	// Enum reports that Base is an enum, whose labels Labels holds in
	// their sort order.
	Enum   bool
	Labels []string
}
