//go:build integration

package quarrycrdb_test

import (
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// isolatedAccount is an account with the isolation level of the
// transaction that last updated it, which a stamp writes.
type isolatedAccount struct {
	ID        string `json:"id"        db:"id"        quarry:"filter,sort"`
	Balance   int64  `json:"balance"   db:"balance"   quarry:"filter,patch"`
	Version   int64  `json:"version"   db:"version"`
	Isolation string `json:"isolation" db:"isolation"`
}

// readCommitted is a pool on l's schema whose sessions run their
// transactions READ COMMITTED, as an application chooses through
// default_transaction_isolation.
func (l *ledger) readCommitted(t *testing.T) *pgxpool.Pool {
	t.Helper()
	config := l.config.Copy()
	config.ConnConfig.RuntimeParams["default_transaction_isolation"] = "read committed"
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// The provider's own transactions run at the session's isolation level,
// READ COMMITTED here, as CockroachDB has enabled by default since v24.1,
// and concurrent updates of the same rows under it lose no write without
// a retry: each increment lands once, and batches that lock overlapping
// rows each commit.
func TestUpdate_ReadCommittedKeepsEveryWrite(t *testing.T) {
	l := newLedger(t)
	_, err := l.pool.Exec(crdbtest.Context(t), `ALTER TABLE accounts ADD COLUMN isolation STRING NOT NULL DEFAULT ''`)
	require.NoError(t, err)
	p, _ := crdbtest.ProviderOn(t, l.readCommitted(t), retries(1))
	r := quarry.MustNew[isolatedAccount](p, "accounts")
	stamp := quarry.StampSQL("isolation", "current_setting('transaction_isolation')")
	patch := func(balance int) quarry.RowUpdate {
		parsed, err := r.ParseMergePatch([]byte(`{"balance":` + strconv.Itoa(balance) + `}`))
		require.NoError(t, err)
		update := quarry.RowUpdate{Patch: parsed}
		return update
	}

	res, err := r.Update(t.Context(), patch(11).Patch, quarry.ByID("a"), quarry.Scope{}, stamp)
	require.NoError(t, err)
	require.Len(t, res.Changed, 1)
	assert.Equal(t, "read committed", res.Changed[0].Isolation, "the update's transaction runs at the session's level, not upgraded")

	const writers = 8
	updates := make([]quarry.RowUpdate, writers)
	batches := make([][]quarry.RowUpdate, writers)
	for i := range writers {
		a, b := patch(i), patch(i)
		a.Key, b.Key = quarry.Key{"a"}, quarry.Key{"b"}
		updates[i], batches[i] = a, []quarry.RowUpdate{b, a}
	}
	var wg sync.WaitGroup
	errs := make([]error, 2*writers)
	for i := range writers {
		wg.Go(func() {
			_, errs[i] = r.Update(t.Context(), updates[i].Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
		})
		wg.Go(func() {
			_, errs[writers+i] = r.UpdateBatch(t.Context(), batches[i], quarry.Scope{}, quarry.UpdateBatchLimits{}, quarry.Increment("version"))
		})
	}
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "writer %d", i)
	}
	_, version := l.balance(t, "a")
	assert.Equal(t, int64(1+2*writers), version, "every update and batch of a moved its version once")
	_, version = l.balance(t, "b")
	assert.Equal(t, int64(1+writers), version, "every batch moved b's version once")
}
