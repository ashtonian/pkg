package core

import (
	"errors"
	"maps"
	"time"
)

// ErrCatalogUnchecked is a statement compiled for a dialect that types
// what its database cannot type itself by the catalog (CockroachDB's), over
// a table no read of the catalog has found: its parameters would bind as
// the database types them, which it refuses in some pgx execution mode for
// a CITEXT or a domain-typed column. The SQL providers refuse to compile
// one (filter.Dialect.Typed), and the dialect refuses each render whose SQL
// depends on a column's type over such a table, a CITEXT set or a write
// to a domain-typed column, when an application compiles for it itself
// (filter.CockroachDialect). A SQL builder (quarry.Resource.BuildList,
// BuildUpdate, BuildUpdateBatch, ListQuery) called before quarry.Provider.Check
// has read the resource's tables, or a policy lookup's table no resource
// names, which Check reads when given it, is the usual cause; a request
// reads both itself before it compiles.
var ErrCatalogUnchecked = errors.New("not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements")

// Catalog is what a database's catalog declares of the columns of tables:
// by table, by the name statements quote it by, each table's columns by
// name. A provider whose database has a catalog (PostgreSQL, CockroachDB)
// reads it to check its resources against it (quarry.Provider.Check), and a
// dialect types the parameters its database cannot type itself by it
// (filter.Dialect.WithCatalog). A Catalog handed on is not changed after.
type Catalog map[string]map[string]CatalogColumn

// CatalogColumn is what the database's catalog declares of a column: its
// type, and whether the database fills it. Type names are as the database
// writes them (format_type): text, citext, citext[], timestamp with time
// zone, an enum's or a domain's own name. SQLite declares no type a
// resource could contradict, so its columns have none.
type CatalogColumn struct {
	// Type is the column's type.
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
	// Resolution is the finest step a timestamp column, or one of an array
	// of them, stores, by the precision its type declares, through any
	// domain: a microsecond for one that declares none, a millisecond for
	// timestamptz(3), a second for timestamptz(0). It is zero for a column of
	// any other type.
	Resolution time.Duration
	// HasDefault reports that the database fills the column when an insert
	// leaves it out: the column or a domain it is declares a default (a
	// serial's nextval, gen_random_uuid()), it is an identity or a generated
	// column, or it is SQLite's rowid (an INTEGER PRIMARY KEY).
	HasDefault bool
}

// Column is what c declares of column of table, and whether it declares it.
func (c Catalog) Column(table, column string) (CatalogColumn, bool) {
	columns, ok := c[table]
	if !ok {
		return CatalogColumn{}, false
	}
	declared, ok := columns[column]
	return declared, ok
}

// Merged is c with every table of read, which replaces c's of the same
// name: c as a later read of the tables read names found them. Neither c
// nor read is changed.
func (c Catalog) Merged(read Catalog) Catalog {
	merged := make(Catalog, len(c)+len(read))
	maps.Copy(merged, c)
	maps.Copy(merged, read)
	return merged
}
