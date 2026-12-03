//go:build unit

package quarrypgx_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
)

// New refuses a nil pool, a settle timeout that is not positive, a
// collation filter does not define, a retry policy out of range, and a nil
// reader or one on its own pool before it sends any statement, so none
// needs a server.
func TestNew_RefusesBeforeAnyStatement(t *testing.T) {
	_, err := quarrypgx.New(t.Context(), nil)
	require.EqualError(t, err, "quarrypgx: nil pool")

	// The pool connects lazily: nothing here dials the address.
	cfg, err := pgxpool.ParseConfig("postgres://quarry@192.0.2.1:5432/quarry")
	require.NoError(t, err)
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	for _, d := range []string{"0s", "-1s"} {
		timeout, err := time.ParseDuration(d)
		require.NoError(t, err)
		_, err = quarrypgx.New(t.Context(), pool, quarrypgx.SettleTimeout(timeout))
		require.EqualError(t, err, "quarrypgx: settle timeout "+d+": must be positive")
		_, err = quarrypgx.New(t.Context(), pool, quarrypgx.CatalogTimeout(timeout))
		require.EqualError(t, err, "quarrypgx: catalog timeout "+d+": must be positive")
	}
	_, err = quarrypgx.New(t.Context(), pool, quarrypgx.Collation(filter.PostgresCollation(9)))
	require.EqualError(t, err, "quarrypgx: collation 9: no such collation")
	_, err = quarrypgx.New(t.Context(), pool, quarrypgx.Retries(quarry.RetryPolicy{MaxAttempts: 0, Backoff: time.Millisecond, MaxBackoff: time.Second}))
	require.EqualError(t, err, "quarrypgx: retry max attempts 0: must be at least 1")
	_, err = quarrypgx.New(t.Context(), pool, quarrypgx.Retries(quarry.RetryPolicy{MaxAttempts: 3, Backoff: time.Second, MaxBackoff: time.Millisecond}))
	require.EqualError(t, err, "quarrypgx: retry backoff max 1ms: must be at least the backoff (1s)")
	_, err = quarrypgx.New(t.Context(), pool, quarrypgx.Reader(nil))
	require.EqualError(t, err, "quarrypgx: reader: nil pool")
	_, err = quarrypgx.New(t.Context(), pool, quarrypgx.Reader(pool))
	require.EqualError(t, err, "quarrypgx: reader: the writer's pool; pass a replica's, or no reader")
}
