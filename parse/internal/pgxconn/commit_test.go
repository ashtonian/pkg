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

	"github.com/ashtonian/pkg/parse"
)

// unsent is an error pgx reports for a statement it never sent.
type unsent struct{}

func (unsent) Error() string     { return "conn closed before the statement was sent" }
func (unsent) SafeToRetry() bool { return true }

func TestCommitFailed_SaysWhetherTheCommitMayHaveTaken(t *testing.T) {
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
			err := commitFailed("products", tc.err)
			require.ErrorIs(t, err, tc.err)
			failed, ok := errors.AsType[*parse.StatementError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "products", failed.Table, "the resource whose update commits")
			assert.Equal(t, "commit", failed.Statement)
			require.ErrorContains(t, err, "parse: products: commit: ")
			assert.Equal(t, tc.unknown, errors.Is(err, parse.ErrCommitUnknown))
			assert.Equal(t, tc.serialization, errors.Is(err, parse.ErrSerialization))
			if tc.unknown {
				require.ErrorContains(t, err, "parse: products: commit: commit outcome unknown: ")
			}
		})
	}
	require.NoError(t, commitFailed("products", nil))

	// A transaction's own commit (parse.Tx) belongs to no resource.
	err := commitFailed("", io.ErrUnexpectedEOF)
	failed, ok := errors.AsType[*parse.StatementError](err)
	require.True(t, ok, "%v", err)
	assert.Empty(t, failed.Table)
	assert.Equal(t, "commit", failed.Statement)
	require.ErrorIs(t, err, parse.ErrCommitUnknown)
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
			err := parse.StatementFailed("products", "owner", classify(fmt.Errorf("reading rows: %w", pgErr)))
			require.ErrorIs(t, err, pgErr)
			assert.Equal(t, tc.serialization, errors.Is(err, parse.ErrSerialization))
			assert.Equal(t, tc.unknown, errors.Is(err, parse.ErrCommitUnknown))
		})
	}
	other := errors.New("conn closed")
	assert.Same(t, other, classify(other))
}
