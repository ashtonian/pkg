package quarrycrdb

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/pgxconn"
)

// Querier is what ReadCatalog reads the catalog on: a *pgxpool.Pool, a
// *pgx.Conn or a pgx.Tx.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ReadCatalog reads what CockroachDB's catalog declares of the columns of
// tables, named as statements name them, each optionally schema-qualified
// as a lookup's table is (authz.grants), by the statement
// quarry.Provider.Check reads it with, sent on q. It is for SQL compiled for
// filter.CockroachDialect outside a provider: the dialect it types
// (filter.CockroachDialect.WithCatalog) casts the parameters CockroachDB
// cannot type itself, which the dialect without it refuses to render
// (quarry.ErrCatalogUnchecked). A table the search path finds none of is
// absent from the catalog, and the renders over it that need a column's
// type stay refused. Read it again once a migration changes a column's
// type. ctx bounds the read, and quarry.DefaultCatalogTimeout does when ctx
// has no deadline.
func ReadCatalog(ctx context.Context, q Querier, tables ...string) (core.Catalog, error) {
	if len(tables) == 0 {
		return core.Catalog{}, nil
	}
	_, bounded := ctx.Deadline()
	if !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, quarry.DefaultCatalogTimeout)
		defer cancel()
	}
	catalog, err := pgxconn.QueryCatalog(ctx, q, pgxconn.CockroachDBColumns, tables)
	if err != nil {
		err = fmt.Errorf("quarrycrdb: reading the catalog of %s: %w", strings.Join(tables, ", "), err)
		return nil, err
	}
	return catalog, nil
}
