//go:build unit

package pgxconn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// unsent is an error pgx reports for a statement it never sent.
type unsent struct{}

func (unsent) Error() string     { return "conn closed before the statement was sent" }
func (unsent) SafeToRetry() bool { return true }

func TestCommitOutcome_SaysWhetherTheCommitMayHaveTaken(t *testing.T) {
	for _, tc := range []struct {
		name          string
		err           error
		unknown       bool
		serialization bool
	}{
		{"refused by the server", &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "23505"}, false, false},
		{"refused to keep transactions serializable", &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "40001"}, false, true},
		{"an ambiguous result", &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: "40003"}, true, false},
		{"the commit of an aborted transaction", pgx.ErrTxCommitRollback, false, false},
		{"never sent", unsent{}, false, false},
		{"a session the server ended", &pgconn.PgError{Severity: "FATAL", SeverityUnlocalized: "FATAL", Code: "57P01"}, true, false},
		{"the connection lost in flight", io.ErrUnexpectedEOF, true, false},
		{"the settle timeout run out in flight", context.DeadlineExceeded, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := commitOutcome(tc.err, nil)
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.unknown, errors.Is(err, backend.ErrCommitUnknown))
			assert.Equal(t, tc.serialization, errors.Is(err, backend.ErrSerialization))
			// The commit stage's end is the cause; the request names it.
			_, named := errors.AsType[*backend.StatementError](err)
			assert.False(t, named, "%v", err)
			if !tc.unknown && !tc.serialization {
				assert.Equal(t, tc.err, err, "a known outcome is the cause as it is")
			}
		})
	}
	require.NoError(t, commitOutcome(nil, nil))
}

// committedTx is a pgx.Tx whose COMMIT ends with err.
type committedTx struct {
	pgx.Tx
	err error
}

func (c committedTx) Commit(context.Context) error { return c.err }

// Which SQLSTATEs leave a COMMIT's outcome unknown is the database's own
// (Config.CommitUnknown): CockroachDB answers a COMMIT its statement or
// transaction timeout cut short with 57014 whether or not the commit took,
// where PostgreSQL's 57014 at COMMIT is a cancel during the deferred
// triggers, which rolled the transaction back. 40003 is unknown on both.
func TestTransaction_CommitReadsTheDatabasesUnknownSQLSTATEs(t *testing.T) {
	postgres := Config{}
	cockroach := Config{CommitUnknown: []string{"57014"}}
	for _, tc := range []struct {
		name          string
		cfg           Config
		err           error
		unknown       bool
		serialization bool
	}{
		{"a cancel on CockroachDB", cockroach, refusal("57014"), true, false},
		{"a cancel on PostgreSQL", postgres, refusal("57014"), false, false},
		{"an ambiguous result on CockroachDB", cockroach, refusal("40003"), true, false},
		{"an ambiguous result on PostgreSQL", postgres, refusal("40003"), true, false},
		{"a serialization failure on CockroachDB", cockroach, refusal("40001"), false, true},
		{"a constraint violation on CockroachDB", cockroach, refusal("23505"), false, false},
		{"a success on CockroachDB", cockroach, nil, false, false},
		{"a success on PostgreSQL", postgres, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := NewTx(committedTx{err: tc.err}, tc.cfg)
			err := tx.Commit(t.Context())
			if tc.err == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.unknown, errors.Is(err, backend.ErrCommitUnknown))
			assert.Equal(t, tc.serialization, errors.Is(err, backend.ErrSerialization))
		})
	}
}

// A statement's failure carries the sentinel its SQLSTATE means, under the
// database's own error.
func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		code          string
		serialization bool
		unknown       bool
	}{
		{"40001", true, false},
		{"40P01", true, false},
		// A statement's ambiguous result before COMMIT leaves nothing kept
		// once the transaction rolls back.
		{"40003", false, false},
		{"23505", false, false},
		{"25P02", false, false},
	} {
		t.Run(tc.code, func(t *testing.T) {
			pgErr := &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: tc.code}
			err := backend.StatementFailed("products", core.StageOwner, "", classify(fmt.Errorf("reading rows: %w", pgErr)))
			require.ErrorIs(t, err, pgErr)
			assert.Equal(t, tc.serialization, errors.Is(err, backend.ErrSerialization))
			assert.Equal(t, tc.unknown, errors.Is(err, backend.ErrCommitUnknown))
		})
	}
	other := errors.New("conn closed")
	assert.Same(t, other, classify(other))
}
