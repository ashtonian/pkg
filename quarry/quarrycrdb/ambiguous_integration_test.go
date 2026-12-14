//go:build integration

package quarrycrdb_test

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrycrdb/internal/crdbtest"
)

// ambiguity answers the next COMMITs it is armed for as CockroachDB
// answers one whose outcome it could not establish: an error of SQLSTATE
// 40003 (statement_completion_unknown) in place of the COMMIT's
// completion. The COMMIT itself ran, so the transaction committed, as an
// ambiguous one may have.
type ambiguity struct {
	remaining atomic.Int64
	// result is the ErrorResponse a COMMIT's completion becomes.
	result []byte
}

// arm answers the next commits COMMITs ambiguously.
func (a *ambiguity) arm(commits int64) { a.remaining.Store(commits) }

// take reports whether the COMMIT completing now is answered ambiguously.
func (a *ambiguity) take() bool {
	take := a.remaining.Add(-1) >= 0
	return take
}

// ambiguousConn is a connection whose server messages pass whole, as they
// arrived, but for a COMMIT's completion its ambiguity takes.
type ambiguousConn struct {
	net.Conn
	a   *ambiguity
	buf []byte
	// in holds the server's bytes past its last whole message, out the
	// messages passed on and not yet read, and err the read's error that
	// follows them.
	in, out []byte
	err     error
}

func (c *ambiguousConn) Read(p []byte) (int, error) {
	for len(c.out) == 0 {
		if c.err != nil {
			err := c.err
			c.err = nil
			return 0, err
		}
		n, err := c.Conn.Read(c.buf)
		c.in = append(c.in, c.buf[:n]...)
		c.err = err
		c.pass()
	}
	n := copy(p, c.out)
	c.out = c.out[n:]
	return n, nil
}

// pass moves each whole message of in to out: a type byte, then its
// length, itself included.
func (c *ambiguousConn) pass() {
	for len(c.in) >= 5 {
		size := 1 + int(binary.BigEndian.Uint32(c.in[1:5]))
		if len(c.in) < size {
			return
		}
		msg := c.in[:size]
		c.in = c.in[size:]
		if msg[0] == 'C' && string(msg[5:size-1]) == "COMMIT" && c.a.take() {
			c.out = append(c.out, c.a.result...)
			continue
		}
		c.out = append(c.out, msg...)
	}
}

// ambiguous is a pool on l's schema whose COMMITs its ambiguity answers.
// It reads the server's messages, so the DSN must not ask for TLS.
func (l *ledger) ambiguous(t *testing.T) (*pgxpool.Pool, *ambiguity) {
	t.Helper()
	config := l.config.Copy()
	require.Nil(t, config.ConnConfig.TLSConfig, "the test reads the server's messages in plain text: the DSN must set sslmode=disable")
	for _, f := range config.ConnConfig.Fallbacks {
		require.Nil(t, f.TLSConfig, "the test reads the server's messages in plain text: the DSN must set sslmode=disable")
	}
	answer := &pgproto3.ErrorResponse{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "40003", Message: "result is ambiguous (injected)"}
	result, err := answer.Encode(nil)
	require.NoError(t, err)
	a := &ambiguity{result: result}
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		c := &ambiguousConn{Conn: conn, a: a, buf: make([]byte, 32<<10)}
		return c, nil
	}
	pool, err := pgxpool.NewWithConfig(crdbtest.Context(t), config)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool, a
}

// requireAmbiguous checks err is a COMMIT's ambiguous result:
// quarry.ErrCommitUnknown, CockroachDB's 40003 under it.
func requireAmbiguous(t *testing.T, err error) {
	t.Helper()
	require.ErrorIs(t, err, quarry.ErrCommitUnknown)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "the database's error is under the sentinel: %v", err)
	assert.Equal(t, "40003", pgErr.Code)
}

// A one-snapshot list whose COMMIT CockroachDB answers as ambiguous runs
// again, as one aborted at its COMMIT does: a read-only transaction has
// nothing to apply twice, and its snapshot holds only once a COMMIT
// succeeds. The page is the second attempt's, the first attempt's commit
// stage ends with the ambiguous result, and one whose every COMMIT is
// ambiguous fails after its last attempt with quarry.ErrCommitUnknown.
func TestList_OneSnapshotRetriesAnAmbiguousCommit(t *testing.T) {
	attempt := []string{"acquire", "begin", "page", "count", "include labels", "commit"}
	for _, tc := range []struct {
		name      string
		ambiguous int64
		// committed is whether an attempt commits within the two.
		committed bool
	}{
		{"once", 1, true},
		{"at every attempt", 1000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLedger(t)
			pool, ambiguous := l.ambiguous(t)
			tr := &trail{}
			r := labelledAccounts(t, pool, retries(2), quarrycrdb.Observer(tr))
			tr.checked(t)
			ambiguous.arm(tc.ambiguous)

			page, err := r.List(crdbtest.Context(t), labelsList(t, r), quarry.Scope{}, quarry.OneSnapshot())
			if tc.committed {
				require.NoError(t, err)
				assert.Equal(t, []account{{ID: "a", Balance: 10, Version: 1}, {ID: "b", Balance: 20, Version: 1}}, page.Items, "one page, the committed attempt's")
				assert.Equal(t, []string{"red"}, page.Relations["labels"]["a"])
			} else {
				requireAmbiguous(t, err)
				require.ErrorContains(t, err, "quarrycrdb: 2 attempts: ")
				assert.Nil(t, page)
			}
			steps, stages := tr.take(t)
			var want, ambiguousAt []string
			for _, n := range []string{"1", "2"} {
				for _, stage := range attempt {
					want = append(want, n+" "+stage)
				}
			}
			for i, s := range stages {
				if s.Err == nil {
					continue
				}
				requireAmbiguous(t, s.Err)
				ambiguousAt = append(ambiguousAt, steps[i])
			}
			assert.Equal(t, want, steps)
			wantAmbiguous := []string{"1 commit", "2 commit"}
			if tc.committed {
				wantAmbiguous = wantAmbiguous[:1]
			}
			assert.Equal(t, wantAmbiguous, ambiguousAt, "each ambiguous COMMIT ends its attempt")
		})
	}
}

// An update whose COMMIT CockroachDB answers as ambiguous is never run
// again, as it may have been applied; here it was, once. The caller gets
// quarry.ErrCommitUnknown.
func TestUpdate_StopsAtAnAmbiguousCommit(t *testing.T) {
	l := newLedger(t)
	pool, ambiguous := l.ambiguous(t)
	tr := &trail{}
	r := accounts(t, pool, retries(3), quarrycrdb.Observer(tr))
	tr.checked(t)
	ambiguous.arm(1)

	_, err := r.Update(t.Context(), balancePatch(t, r, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
	requireAmbiguous(t, err)
	steps, _ := tr.take(t)
	assert.Equal(t, []string{"1 acquire", "1 begin", "1 owner", "1 commit"}, steps, "one attempt")
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(5), balance, "the COMMIT ran")
	assert.Equal(t, int64(2), version, "once")
}

// CockroachDB answers a COMMIT its transaction or statement timeout cuts
// short with 57014 whether or not the commit took, so the caller's
// transaction gets quarry.ErrCommitUnknown, CockroachDB's 57014 under it.
// Here the transaction timeout has run out before the COMMIT, which
// CockroachDB answers without running it, so nothing was kept; its answer
// alone could not say so.
func TestTx_CommitCutShortByTheTransactionTimeoutIsUnknown(t *testing.T) {
	l := newLedger(t)
	r := accounts(t, l.pool)
	ctx := crdbtest.Context(t)
	appTx, err := l.pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = appTx.Rollback(context.WithoutCancel(ctx)) })
	tx := quarrycrdb.Tx(appTx)
	scoped, err := r.In(tx)
	require.NoError(t, err)
	_, err = scoped.Update(ctx, balancePatch(t, scoped, 5).Patch, quarry.ByID("a"), quarry.Scope{}, quarry.Increment("version"))
	require.NoError(t, err)
	// CockroachDB checks a statement against the transaction timeout in
	// force as the statement starts, so the timeout set here applies from
	// the COMMIT on, by which the transaction has run for longer.
	_, err = appTx.Exec(ctx, `SET LOCAL transaction_timeout = '1us'`)
	require.NoError(t, err)

	err = tx.Commit(ctx)
	require.ErrorIs(t, err, quarry.ErrCommitUnknown)
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	require.True(t, ok, "the database's error is under the sentinel: %v", err)
	assert.Equal(t, "57014", pgErr.Code)
	balance, version := l.balance(t, "a")
	assert.Equal(t, int64(10), balance, "the COMMIT never ran")
	assert.Equal(t, int64(1), version)
}
