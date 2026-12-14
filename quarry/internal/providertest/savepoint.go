//go:build unit

package providertest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// Exec runs one statement a transaction sends outside a write's own steps:
// a savepoint's.
type Exec func(ctx context.Context, statement string) error

// errApplyFailed is a write's statements failing in its savepoint.
var errApplyFailed = errors.New("providertest: the write failed")

// errStatementFailed is a savepoint's statement the database refused.
var errStatementFailed = errors.New("providertest: the database refused the statement")

// SavepointStages holds a transport's write in a transaction it holds open
// (sqlexec.Conn.Transact) to the savepoint every transport takes there: the
// statements it sends, in order, as the write succeeds, fails or panics,
// as the database refuses the savepoint or its release, as the caller's
// context ends during the write, and as an observer panics at the start or
// the end of each of the savepoint's stages. Every transport runs these
// cases and is held to the same statements. open is the transport's
// transaction over exec, which every statement of its savepoint must run
// through, and savepoint the savepoint's name.
func SavepointStages(t *testing.T, savepoint string, open func(exec Exec) sqlexec.Conn) {
	t.Helper()
	take := "SAVEPOINT " + savepoint
	release := "RELEASE SAVEPOINT " + savepoint
	rollback := "ROLLBACK TO SAVEPOINT " + savepoint
	const write = "-- the write"
	cases := []struct {
		name string
		// apply is how the write ends: nil, errApplyFailed, or a panic
		// with its value (panics).
		apply  error
		panics bool
		// cancels ends the caller's context during the write.
		cancels bool
		// refused is the statement the database refuses the first time it
		// is sent.
		refused string
		// observer panics at the start, or else the end, of the stage
		// stage; none when stage is "".
		stage   core.StageName
		atStart bool
		// sent are the statements the transaction sends, the write's
		// marked.
		sent []string
		// failed is the stage the write's error names, "" for none; a
		// write whose observer or apply panics returns no error.
		failed core.StageName
	}{
		{name: "the write succeeds", sent: []string{take, write, release}},
		{name: "the write fails", apply: errApplyFailed, sent: []string{take, write, rollback, release}},
		{name: "the write panics", panics: true, sent: []string{take, write, rollback, release}},
		{name: "the caller's context ends during the write", cancels: true, sent: []string{take, write, release}},
		{name: "the database refuses the savepoint", refused: take, sent: []string{take}, failed: core.StageSavepoint},
		{name: "the database refuses the release", refused: release, sent: []string{take, write, release, rollback, release}, failed: core.StageReleaseSavepoint},
		{name: "the observer panics as the savepoint starts", stage: core.StageSavepoint, atStart: true, sent: nil},
		{name: "the observer panics as the savepoint ends", stage: core.StageSavepoint, sent: []string{take, rollback, release}},
		{name: "the observer panics as the release starts", stage: core.StageReleaseSavepoint, atStart: true, sent: []string{take, write, rollback, release}},
		{name: "the observer panics as the release ends", stage: core.StageReleaseSavepoint, sent: []string{take, write, release}},
		{name: "the observer panics as the rollback to the savepoint starts", apply: errApplyFailed, stage: core.StageRollbackToSavepoint, atStart: true, sent: []string{take, write, rollback, release}},
		{name: "the observer panics as the rollback to the savepoint ends", apply: errApplyFailed, stage: core.StageRollbackToSavepoint, sent: []string{take, write, rollback, release}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var sent []string
			refused := false
			exec := func(ctx context.Context, statement string) error {
				sent = append(sent, statement)
				if statement == tt.refused && !refused {
					refused = true
					return errStatementFailed
				}
				// A statement on an ended context fails, as pgx's and
				// database/sql's do.
				err := ctx.Err()
				return err
			}
			var observer core.Observer
			if tt.stage != "" {
				observer = panicking{stage: tt.stage, atStart: tt.atStart}
			}
			op := backend.NewObserving("provider", observer).Request("items", core.OperationUpdate)
			apply := func(sqlexec.Conn, backend.Request) error {
				sent = append(sent, write)
				if tt.cancels {
					cancel()
				}
				if tt.panics {
					panic(errApplyPanicked)
				}
				return tt.apply
			}

			var err error
			raised := recovered(func() {
				err = open(exec).Transact(ctx, op, time.Second, apply)
			})
			assert.Equal(t, tt.sent, sent)
			switch {
			case tt.stage != "":
				assert.Equal(t, errObserverPanicked, raised, "the observer's panic goes on")
			case tt.panics:
				assert.Equal(t, errApplyPanicked, raised, "the write's panic goes on")
			default:
				require.Nil(t, raised)
			}
			if tt.apply != nil && tt.stage == "" {
				require.ErrorIs(t, err, tt.apply, "the write's failure is returned")
			}
			if tt.failed == "" {
				if tt.apply == nil {
					require.NoError(t, err)
				}
				return
			}
			statement, ok := errors.AsType[*quarry.StatementError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "items", statement.Table)
			assert.Equal(t, string(tt.failed), statement.Statement)
			require.ErrorIs(t, err, errStatementFailed)
			undone := strings.Contains(err.Error(), string(core.StageRollbackToSavepoint))
			assert.False(t, undone, "the undo of a refused release succeeds: %v", err)
		})
	}
}

// errObserverPanicked is what a panicking observer panics with, and
// errApplyPanicked what a panicking write panics with.
var (
	errObserverPanicked = errors.New("providertest: the observer panicked")
	errApplyPanicked    = errors.New("providertest: the write panicked")
)

// panicking is an observer that panics at the start, or else the end, of
// stage.
type panicking struct {
	stage   core.StageName
	atStart bool
}

func (p panicking) StageStart(ctx context.Context, s core.Stage) context.Context {
	if p.atStart && s.Name == p.stage {
		panic(errObserverPanicked)
	}
	return ctx
}

func (p panicking) StageEnd(_ context.Context, s core.Stage, _ core.StageEnd) {
	if !p.atStart && s.Name == p.stage {
		panic(errObserverPanicked)
	}
}

// recovered runs f and returns what it panicked with, nil for nothing.
func recovered(f func()) (raised any) {
	defer func() { raised = recover() }()
	f()
	return nil
}
