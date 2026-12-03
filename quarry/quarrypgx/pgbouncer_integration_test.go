//go:build integration

package quarrypgx_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrypgx/internal/pgtest"
)

// Behind PgBouncer in transaction mode every path runs in every execution
// mode: an update's transaction and a one-snapshot list's each hold one
// server connection from BEGIN to COMMIT.
func TestPgBouncer_TransactionModeRunsEveryPath(t *testing.T) {
	db := pgtest.PgBouncer(t, pgtest.PgBouncerTransactionDSNEnv)
	everyExecMode(t, newCatalogOn(t, db.Direct), db.Bouncer)
}

// Behind PgBouncer in statement mode a plain list runs in every execution
// mode, includes and all, and no transaction does: a one-snapshot list,
// whether it takes one batch or two, is refused before anything is sent
// (quarry.ErrUnsupported), and an update's BEGIN is refused by PgBouncer,
// which closes the connection, with nothing written. The pool discards
// that connection and serves the next list.
func TestPgBouncer_StatementModeRefusesTransactions(t *testing.T) {
	db := pgtest.PgBouncer(t, pgtest.PgBouncerStatementDSNEnv)
	c := newCatalogOn(t, db.Direct)
	ctx := testContext(t)
	want, err := listProducts(t, ctx, c.products, walkQuery, c.scopeA)
	require.NoError(t, err)
	for name, mode := range execModes() {
		t.Run(name, func(t *testing.T) {
			products := newProducts(provider(t, ctx, openPool(t, ctx, db.Bouncer, mode)))
			page, err := listProducts(t, ctx, products, walkQuery, c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, want, page)

			for _, q := range []string{walkQuery, strings.Replace(walkQuery, "&include=labels", "", 1)} {
				page, err := products.List(ctx, listRequest(t, products, q), c.scopeA, quarry.OneSnapshot())
				require.ErrorIs(t, err, quarry.ErrUnsupported, q)
				require.EqualError(t, err, "quarry: products: the postgres provider does not support one snapshot (quarry.OneSnapshot) behind PgBouncer in statement pooling mode")
				assert.Nil(t, page)
			}

			// An estimated total takes no transaction: its count, below the
			// threshold, is a batch of its own.
			estimated := strings.Replace(walkQuery, "include_total=exact", "include_total=estimated", 1)
			counted, err := listProducts(t, ctx, products, estimated, c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, want, counted)
			planned, err := products.List(ctx, listRequest(t, products, estimated), c.scopeA, quarry.ExactBelow(0))
			require.NoError(t, err)
			assert.True(t, planned.PageInfo.TotalCountEstimated)

			_, err = products.Update(ctx, mergePatch(t, products, `{"name":"renamed"}`), quarry.ByID(c.ids["a"]), c.scopeA)
			failed, ok := errors.AsType[*quarry.StatementError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "begin", failed.Statement)
			pgErr, ok := errors.AsType[*pgconn.PgError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "transaction blocks not allowed in statement pooling mode", pgErr.Message)
			assert.Equal(t, "a", c.name(t, ctx, "a"), "nothing is written")

			page, err = listProducts(t, ctx, products, walkQuery, c.scopeA)
			require.NoError(t, err)
			assert.Equal(t, want, page)
		})
	}
}
