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

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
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
			err := commitOutcome(tc.err)
			require.ErrorIs(t, err, tc.err)
			assert.Equal(t, tc.unknown, errors.Is(err, quarry.ErrCommitUnknown))
			assert.Equal(t, tc.serialization, errors.Is(err, quarry.ErrSerialization))
			// The commit stage's end is the cause; the request names it.
			_, named := errors.AsType[*quarry.StatementError](err)
			assert.False(t, named, "%v", err)
			if !tc.unknown && !tc.serialization {
				assert.Equal(t, tc.err, err, "a known outcome is the cause as it is")
			}
		})
	}
	require.NoError(t, commitOutcome(nil))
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
			err := quarry.StatementFailed("products", core.StageOwner, "", classify(fmt.Errorf("reading rows: %w", pgErr)))
			require.ErrorIs(t, err, pgErr)
			assert.Equal(t, tc.serialization, errors.Is(err, quarry.ErrSerialization))
			assert.Equal(t, tc.unknown, errors.Is(err, quarry.ErrCommitUnknown))
		})
	}
	other := errors.New("conn closed")
	assert.Same(t, other, classify(other))
}
