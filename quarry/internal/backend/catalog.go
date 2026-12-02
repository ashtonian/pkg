package backend

import (
	"context"

	"github.com/ashtonian/pkg/quarry/core"
)

// CatalogReader reads the catalog of a provider's database, which declares
// the type of each column of the tables the application created: the root
// package checks what each resource declares of its columns against it
// (quarry.Provider.Check). The PostgreSQL and CockroachDB providers have
// one (Provider.Catalog); a database whose tables declare nothing a
// resource could contradict (SQLite) or that holds its tables itself
// (memory, Declarer) has none, and nothing to check.
type CatalogReader interface {
	// ReadCatalog reads the columns of tables, by the names the
	// resources' statements quote, in one statement: the stage
	// core.StageCatalog of a request of operation core.OperationCheck on
	// table's resource ("" for a check of several), bounded by the
	// provider's catalog timeout: its only bound, since one read answers
	// every caller waiting on it and ctx, the starting caller's, carries
	// its values but not its cancellation (context.WithoutCancel). A
	// table the database lacks is absent from the catalog; a failure is
	// the stage's (quarry.StatementFailed).
	ReadCatalog(ctx context.Context, table string, tables []string) (core.Catalog, error)
}
