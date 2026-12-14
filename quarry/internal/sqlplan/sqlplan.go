// Package sqlplan compiles quarry's composed requests (internal/backend) to
// SQL for a dialect: a list's page, fragment, count, facet and include
// statements; an update's Current, Conflict, Lock and Owner, then its
// relation statements and rereads once its owners' keys are known; an
// update batch's chunks; an insert's chunks; and a delete's Lock and
// Owner. Each statement is compiled here and nowhere else:
// the SQL executor (internal/sqlexec) runs what it compiles, and the root
// package's SQL builders (quarry.Resource.BuildList, BuildFacets,
// IncludeQueries, BuildUpdate, BuildUpdateBatch) return it. It reads a
// resource through its descriptor (backend.Resource) and its SQL text
// (backend.SQLResource), and imports neither the root package nor the
// executor. Every entry point compiles for the dialect the request's
// catalog types (backend.ListRequest.Catalog, filter.Dialect.WithCatalog),
// and refuses a request whose resource's tables that dialect cannot type
// (Typed), so whoever compiles a request binds its parameters as its
// database takes them in every execution mode.
package sqlplan

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Statement is one parameterized SQL statement.
type Statement struct {
	SQL  string
	Args []any
}

// Typed is untyped typed by catalog (filter.Dialect.WithCatalog): the
// dialect every statement over res compiles for, or, when it cannot type a
// table res's statements name (filter.Dialect.Typed), its refusal, which
// wraps core.ErrCatalogUnchecked. A request's catalog is its check's, read
// before it compiles, so only a SQL builder called before
// quarry.Provider.Check is refused; PostgreSQL's and SQLite's dialects type
// every table.
func Typed(untyped filter.Dialect, catalog core.Catalog, res *backend.Resource) (filter.Dialect, error) {
	d := untyped.WithCatalog(catalog)
	err := d.Typed(res.Tables())
	if err != nil {
		refused := fmt.Errorf("quarry: %s: %w", res.Table, err)
		return nil, refused
	}
	return d, nil
}

// sqlOf is the SQL text res's statements are compiled around, which the
// root package renders for the provider's dialect; a descriptor built
// without it is refused.
func sqlOf(res *backend.Resource) (*backend.SQLResource, error) {
	if res.SQL == nil {
		err := fmt.Errorf("quarry: %s: the resource has no SQL for a dialect", res.Table)
		return nil, err
	}
	return res.SQL, nil
}

// keyOrder is the ORDER BY list that reads res's key columns in their
// types' one order (filter.KeyOrder), as the root package compares keys.
func keyOrder(d filter.Dialect, res *backend.Resource) string {
	order := make([]string, len(res.Key))
	for i, column := range res.Key {
		order[i] = filter.KeyOrder(d, d.QuoteIdent(res.Table)+"."+d.QuoteIdent(column), res.KeyTypes[i])
	}
	joined := strings.Join(order, ", ")
	return joined
}
