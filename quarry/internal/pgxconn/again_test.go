//go:build unit

package pgxconn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

func refusal(code string) *pgconn.PgError {
	refused := &pgconn.PgError{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: code}
	return refused
}

// A write runs again after a serialization failure alone; a one-snapshot
// read after one at any statement, its COMMIT included, and after a COMMIT
// whose outcome is unknown, which a write never runs again.
func TestAgain_SaysWhichFailuresRunAgain(t *testing.T) {
	serialization := backend.StatementFailed("accounts", core.StagePage, "", classify(refusal("40001")))
	for _, tc := range []struct {
		name     string
		err      error
		write    bool
		snapshot bool
	}{
		{"a serialization failure at a statement", serialization, true, true},
		{"a deadlock at a statement", backend.StatementFailed("accounts", core.StageOwner, "", classify(refusal("40P01"))), true, true},
		{"a serialization failure at COMMIT", backend.StatementFailed("accounts", core.StageCommit, "", commitOutcome(refusal("40001"), nil)), true, true},
		{"an ambiguous COMMIT", backend.StatementFailed("accounts", core.StageCommit, "", commitOutcome(refusal("40003"), nil)), false, true},
		{"the connection lost during COMMIT", backend.StatementFailed("accounts", core.StageCommit, "", commitOutcome(io.ErrUnexpectedEOF, nil)), false, true},
		{"a COMMIT whose outcome is unknown after a serialization failure", fmt.Errorf("%w: %w", backend.ErrCommitUnknown, serialization), false, true},
		{"a refusal at a statement", backend.StatementFailed("accounts", core.StagePage, "", classify(refusal("23505"))), false, false},
		{"the connection lost at a statement", backend.StatementFailed("accounts", core.StagePage, "", classify(io.ErrUnexpectedEOF)), false, false},
		{"an ended context", context.Canceled, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.write, writeAgain(tc.err), "a write")
			assert.Equal(t, tc.snapshot, snapshotAgain(tc.err), "a one-snapshot read")
		})
	}
}

// A write the application's judge refused never runs again, though its error
// wraps a serialization failure of the judge's own, and though undoing the
// transaction failed beside it.
func TestWriteAgain_NotAfterARefusal(t *testing.T) {
	serialization := backend.StatementFailed("accounts", core.StageOwner, "", classify(refusal("40001")))
	refused := &backend.Refusal{Err: fmt.Errorf("reading the quota: %w", serialization)}
	assert.False(t, writeAgain(refused))
	assert.False(t, writeAgain(backend.Undone(refused, io.ErrUnexpectedEOF)))
}

// The retry hears that an attempt may run again only from a failed one, as
// the transaction's rule says; without a retry each attempt runs once.
func TestDB_AttemptsReportWhetherEachMayRunAgain(t *testing.T) {
	serialization := backend.StatementFailed("accounts", core.StageCommit, "", commitOutcome(refusal("40001"), nil))
	unknown := backend.StatementFailed("accounts", core.StageCommit, "", commitOutcome(io.ErrUnexpectedEOF, nil))
	op := (*backend.Observing)(nil).Request("accounts", core.OperationList)
	for _, tc := range []struct {
		name  string
		again func(error) bool
		err   error
		want  bool
	}{
		{"a success", snapshotAgain, nil, false},
		{"a snapshot's unknown COMMIT", snapshotAgain, unknown, true},
		{"a write's unknown COMMIT", writeAgain, unknown, false},
		{"a write's serialization failure", writeAgain, serialization, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var heard []bool
			db := DB{cfg: Config{Retry: func(_ context.Context, op backend.Request, attempt Attempt) error {
				again, err := attempt(op)
				heard = append(heard, again)
				return err
			}}}
			err := db.attempts(t.Context(), op, tc.again, func(backend.Request) error { return tc.err })
			assert.Equal(t, tc.err, err)
			assert.Equal(t, []bool{tc.want}, heard)
		})
	}
	runs := 0
	err := DB{}.attempts(t.Context(), op, snapshotAgain, func(backend.Request) error {
		runs++
		return serialization
	})
	assert.Same(t, serialization, err)
	assert.Equal(t, 1, runs)
}

// replayed answers a batch as a database whose answer to each statement is
// errs' in turn: a hand-rolled stand-in for a connection lost while a
// pipelined COMMIT is in flight, which a live server cannot be made to do
// on cue. Its steps only execute, so it reads no rows.
type replayed struct {
	pgx.BatchResults
	errs  []error
	batch *pgx.Batch
	next  int
}

func (r *replayed) SendBatch(_ context.Context, b *pgx.Batch) pgx.BatchResults {
	r.batch = b
	return r
}

func (r *replayed) Exec() (pgconn.CommandTag, error) {
	err := r.errs[r.next]
	r.next++
	commandTag := pgconn.NewCommandTag("")
	return commandTag, err
}

// Close runs each statement's callback in order, stopping at the first that
// fails, as pgx's does.
func (r *replayed) Close() error {
	for _, q := range r.batch.QueuedQueries[r.next:] {
		err := q.Fn(r)
		if err != nil {
			return err
		}
	}
	return nil
}

// ends records each stage's end.
type ends struct {
	mu   sync.Mutex
	ends map[core.StageName]error
}

func (e *ends) StageStart(ctx context.Context, _ core.Stage) context.Context { return ctx }

func (e *ends) StageEnd(_ context.Context, s core.Stage, end core.StageEnd) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ends[s.Name] = end.Err
}

// A COMMIT a batch carries is marked as its outcome says, as one sent alone
// is (commitOutcome), with the database's own unknown SQLSTATEs: one in
// flight as the connection was lost may have taken, and the request and
// the commit stage's end both say so; a failure at an earlier step leaves
// the COMMIT unsent.
func TestSend_MarksABatchsCommitByItsOutcome(t *testing.T) {
	steps := []sqlexec.Step{{Name: core.StageBegin, SQL: beginSnapshot}, {Name: core.StageCommit, SQL: "COMMIT"}}
	cockroach := []string{"57014"}
	for _, tc := range []struct {
		name          string
		errs          []error
		commitUnknown []string
		failed        core.StageName
		unknown       bool
		serialization bool
	}{
		{"the connection lost in flight", []error{nil, io.ErrUnexpectedEOF}, nil, core.StageCommit, true, false},
		{"an ambiguous result", []error{nil, refusal("40003")}, nil, core.StageCommit, true, false},
		{"a SQLSTATE the database leaves unknown", []error{nil, refusal("57014")}, cockroach, core.StageCommit, true, false},
		{"a SQLSTATE the database refuses with", []error{nil, refusal("57014")}, nil, core.StageCommit, false, false},
		{"refused to keep transactions serializable", []error{nil, refusal("40001")}, cockroach, core.StageCommit, false, true},
		{"refused otherwise", []error{nil, refusal("23505")}, nil, core.StageCommit, false, false},
		{"never sent", []error{nil, unsent{}}, nil, core.StageCommit, false, false},
		{"the connection lost before it", []error{io.ErrUnexpectedEOF}, nil, core.StageBegin, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := &ends{ends: map[core.StageName]error{}}
			op := backend.NewObserving("cockroachdb", observed).Request("accounts", core.OperationList)
			err := send(t.Context(), op, &replayed{errs: tc.errs}, steps, tc.commitUnknown)
			require.ErrorIs(t, err, tc.errs[len(tc.errs)-1])
			failed, named := errors.AsType[*backend.StatementError](err)
			require.True(t, named, "%v", err)
			assert.Equal(t, string(tc.failed), failed.Statement)
			assert.Equal(t, tc.unknown, errors.Is(err, backend.ErrCommitUnknown))
			assert.Equal(t, tc.serialization, errors.Is(err, backend.ErrSerialization))
			end := observed.ends[tc.failed]
			assert.Equal(t, tc.unknown, errors.Is(end, backend.ErrCommitUnknown), "the stage ends as the request does: %v", end)
			assert.Equal(t, tc.serialization, errors.Is(end, backend.ErrSerialization))
			if tc.failed == core.StageBegin {
				require.ErrorIs(t, observed.ends[core.StageCommit], core.ErrStageNotRun)
			}
		})
	}
}
