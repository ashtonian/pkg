//go:build integration

package corpus

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// A resource runs in a transaction its provider began, or in the
// application's own wrapped by the provider package (Engine.CallerTx), and
// is then on its provider; it refuses one another provider of its kind
// began. A transaction of another kind of provider is refused without a
// database, in the root package's tests.
func inTransactionsOfItsProvider(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		t.Run("begun by the provider", func(t *testing.T) {
			p, _ := b.open(t)
			r := quarrytest.ExecItems(p)
			tx, err := p.Begin(t.Context())
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
			scoped, err := r.In(tx)
			require.NoError(t, err)
			assert.Same(t, p, scoped.Provider())
		})

		t.Run("the application's own", func(t *testing.T) {
			p, db := b.open(t)
			r := quarrytest.ExecItems(p)
			callerTx(t, b, db, func(tx *quarry.Tx, _ inTx) {
				scoped, err := r.In(tx)
				require.NoError(t, err)
				assert.Same(t, p, scoped.Provider())
			})
		})

		t.Run("begun by another provider of its kind", func(t *testing.T) {
			p, _ := b.open(t)
			other, _ := b.open(t)
			tx, err := other.Begin(t.Context())
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
			_, err = quarrytest.ExecItems(p).In(tx)
			require.ErrorIs(t, err, quarry.ErrProviderMismatch)
			assert.ErrorContains(t, err, "quarry: exec_items: transaction another "+string(b.engine)+" provider began")
		})
	})
}

// A list that asks for one snapshot (quarry.OneSnapshot) lists what one
// without it lists, on the database and in a transaction that holds one
// snapshot for its life: any memory or SQLite transaction, the provider's
// or the application's own. A PostgreSQL transaction at READ COMMITTED,
// the isolation the provider begins and the application's own takes by
// default, takes a snapshot per statement: the list is refused with
// quarry.ErrSnapshotIsolation, no page returned, and the transaction stays
// usable. A CockroachDB transaction is SERIALIZABLE unless the session
// says otherwise, reading at one timestamp, so the list is served there.
// What a commit between a list's statements does, and a CockroachDB
// transaction at READ COMMITTED, are each provider's own tests.
func oneSnapshotListsInTransactionsThatHoldOne(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		query := url.Values{filter.ParamIncludeTotal: {"exact"}, filter.ParamInclude: {"tags"}}
		list := func(t *testing.T, r *quarry.Resource[quarrytest.ExecItem], refused bool) {
			t.Helper()
			req, err := r.ParseList(query)
			require.NoError(t, err)
			plain, err := r.List(t.Context(), req, execScope())
			require.NoError(t, err)
			page, err := r.List(t.Context(), req, execScope(), quarry.OneSnapshot())
			if refused {
				require.ErrorIs(t, err, quarry.ErrSnapshotIsolation)
				require.ErrorContains(t, err, "quarry: exec_items: snapshot: the transaction takes a snapshot per statement, not one for the list (READ COMMITTED)")
				assert.Nil(t, page)
				_, err = r.List(t.Context(), req, execScope())
				require.NoError(t, err, "the transaction is usable")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, plain, page)
			assert.Equal(t, []string{"e1", "e2"}, sortedIDs(page.Items, execItemID))
			assert.EqualValues(t, 2, *page.PageInfo.TotalCount)
			assert.Equal(t, map[string][]string{"e1": {"red"}}, page.Relations["tags"])
		}
		inTransaction := b.engine == Postgres

		t.Run("on the database", func(t *testing.T) {
			r, _ := openExec(t, b)
			list(t, r, false)
		})

		t.Run("in a transaction the provider began", func(t *testing.T) {
			r, _ := openExec(t, b)
			tx, err := r.Provider().Begin(t.Context())
			require.NoError(t, err)
			defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
			scoped, err := r.In(tx)
			require.NoError(t, err)
			list(t, scoped, inTransaction)
		})

		t.Run("in the application's own transaction", func(t *testing.T) {
			r, db := openExec(t, b)
			callerTx(t, b, db, func(tx *quarry.Tx, _ inTx) {
				scoped, err := r.In(tx)
				require.NoError(t, err)
				list(t, scoped, inTransaction)
			})
		})
	})
}
