package sqlexec

import (
	"context"
	"errors"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Savepoint is how a transport takes a savepoint in a transaction already
// open (UnderSavepoint).
type Savepoint struct {
	// Name names the savepoint.
	Name string
	// Exec runs statement in the transaction, under ctx.
	Exec func(ctx context.Context, statement string) error
	// Classify marks a failed SAVEPOINT or RELEASE SAVEPOINT as the
	// transport marks a failed statement (quarry.ErrSerialization for a
	// transaction the database aborted); nil leaves the failure as it is.
	Classify func(error) error
	// Failed reports a stage's failure as the transport reports every
	// statement's (backend.StatementFailed), nil for a nil err.
	Failed func(table string, stage core.StageName, relation string, err error) error
}

// UnderSavepoint runs apply in tx, a transaction already open, after a
// savepoint, released once apply succeeds and rolled back to otherwise, so
// the transaction keeps nothing apply wrote when it fails and stays usable
// (Conn.Transact). A panic before the release has run, apply's or the
// observer's as any of the savepoint's stages starts or ends, rolls back to
// the savepoint as it unwinds; once the release has run, the transaction
// holds what apply wrote. The SAVEPOINT runs under ctx, and the release
// and the rollback to the savepoint settle (Settle) within settle, each
// statement its own. Each is a stage of op, its failure named so.
func UnderSavepoint(ctx context.Context, op backend.Request, settle time.Duration, sp Savepoint, tx Conn, apply func(Conn, backend.Request) error) error {
	taken, settled := false, false
	undo := func(ctx context.Context) error {
		settled = true
		rollback := sp.settle(ctx, settle, "ROLLBACK TO SAVEPOINT "+sp.Name)
		release := sp.settle(ctx, settle, "RELEASE SAVEPOINT "+sp.Name)
		err := errors.Join(rollback, release)
		return err
	}
	// undoSavepoint is the rollback to savepoint stage: together the
	// rollback to the savepoint and its release.
	undoSavepoint := func() error {
		err := op.Settle(ctx, core.StageRollbackToSavepoint, undo, undo)
		failed := sp.Failed(op.Table, core.StageRollbackToSavepoint, "", err)
		return failed
	}
	defer func() {
		if taken && !settled {
			// The panic goes on to the caller; the undo's error has nowhere
			// to go.
			_ = undoSavepoint()
		}
	}()
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		execErr := sp.Exec(ctx, "SAVEPOINT "+sp.Name)
		taken = execErr == nil
		classified := sp.classified(execErr)
		return classified
	})
	if err != nil {
		failed := sp.Failed(op.Table, core.StageSavepoint, "", err)
		return failed
	}
	err = apply(tx, op)
	if err != nil {
		err = backend.Undone(err, undoSavepoint())
		return err
	}
	release := func(ctx context.Context) error {
		settled = true
		releaseErr := sp.settle(ctx, settle, "RELEASE SAVEPOINT "+sp.Name)
		classified := sp.classified(releaseErr)
		return classified
	}
	err = op.Settle(ctx, core.StageReleaseSavepoint, release, undo)
	if err != nil {
		err = errors.Join(sp.Failed(op.Table, core.StageReleaseSavepoint, "", err), undoSavepoint())
		return err
	}
	return nil
}

// settle runs statement, one that settles the savepoint, under a settle
// context of its own (Settle).
func (sp Savepoint) settle(ctx context.Context, timeout time.Duration, statement string) error {
	err := Settle(ctx, timeout, func(ctx context.Context) error {
		execErr := sp.Exec(ctx, statement)
		return execErr
	})
	return err
}

// classified is err as Classify marks it.
func (sp Savepoint) classified(err error) error {
	if err == nil || sp.Classify == nil {
		return err
	}
	classified := sp.Classify(err)
	return classified
}
