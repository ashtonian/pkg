package quarrymem

import (
	"context"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// executor runs composed requests (backend.Executor) on db's tables: in
// txn when it is set, its reads seeing its writes and its updates under a
// savepoint of it; otherwise each read on the published snapshot and each
// update in a write of its own.
type executor struct {
	db  *Database
	txn *Txn
	// attempt is the attempt of the transaction txn is (Begin), which
	// every request reports; 1 outside one.
	attempt int
	// joined marks the executor an Atomic composition runs its requests
	// on: each update runs in txn directly, under no savepoint of its own,
	// since the composition keeps or discards them together.
	joined bool
}

// request is the executor's request of operation name on table, reported
// to the database's observer.
func (e executor) request(table string, name core.Operation) backend.Request {
	request := e.db.observing.Request(table, name)
	request.Attempt = e.attempt
	return request
}

// hold runs the executor's request alone in its transaction, after the
// operation in flight there and before the next (Txn.mu), until the
// returned release; outside a transaction it holds nothing.
func (e executor) hold() (release func()) {
	if e.txn == nil {
		release = func() {}
		return release
	}
	e.txn.mu.Lock()
	release = e.txn.mu.Unlock
	return release
}

// view is what the executor's reads read: the transaction's write, or the
// snapshot published when the read begins. A read in a transaction holds
// it (hold) while it reads.
func (e executor) view() (view, error) {
	err := e.db.open()
	if err != nil {
		return nil, err
	}
	if e.txn == nil {
		p := e.db.store.read()
		return p, nil
	}
	err = e.txn.live()
	if err != nil {
		return nil, err
	}
	return e.txn.w, nil
}

// write runs apply, one update of table's resource, in a write: under a
// savepoint of the transaction, restored when apply fails, or in a write
// of its own, which waits for the writer under ctx and is published only
// when apply succeeds. ErrRowLimit ends the transaction it happens in. A
// panic, in apply, such as a sink's scanner panicking, or in the observer
// at any stage, settles the write on its way out as an error does: the
// savepoint is restored, or the write aborted and the writer released. A
// ctx already done runs nothing, and fails the part the SQL providers
// would run first: the savepoint in a transaction, the begin otherwise.
// Each of these is a stage of op, named as the SQL providers name the
// statement that does it: begin (the wait for the writer), commit,
// rollback, savepoint and rollback to savepoint.
func (e executor) write(ctx context.Context, op backend.Request, apply func(*write) error) error {
	err := e.db.open()
	if err != nil {
		return err
	}
	if e.joined {
		err = e.inJoined(apply)
		return err
	}
	if e.txn != nil {
		err = e.underSavepoint(ctx, op, apply)
		return err
	}
	var w *write
	settled := false
	abort := func(context.Context) error {
		settled = true
		w.abort()
		return nil
	}
	defer func() {
		if w != nil && !settled {
			_ = op.Settle(ctx, core.StageRollback, abort, abort)
		}
	}()
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		w, err = e.db.store.begin(ctx)
		return err
	})
	if err != nil {
		err = quarry.StatementFailed(op.Table, core.StageBegin, "", err)
		return err
	}
	err = apply(w)
	if err != nil {
		_ = op.Settle(ctx, core.StageRollback, abort, abort)
		return err
	}
	// A commit releases the writer whether or not it publishes.
	commit := func(context.Context) error {
		settled = true
		commitErr := w.commit()
		return commitErr
	}
	err = quarry.StatementFailed(op.Table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, commit, abort))
	return err
}

// underSavepoint runs apply in the executor's transaction, which it holds
// (hold) from the savepoint on, under a savepoint, restored unless apply
// returns nil. The hold is released, and a savepoint taken restored, as a
// panic unwinds, the observer's as the savepoint stage ends included.
func (e executor) underSavepoint(ctx context.Context, op backend.Request, apply func(*write) error) error {
	release := func() {}
	defer func() { release() }()
	var w *write
	var saved savepoint
	restore := func(context.Context) error {
		w.restore(saved)
		return nil
	}
	returned := false
	defer func() {
		if w != nil && !returned {
			_ = op.Settle(ctx, core.StageRollbackToSavepoint, restore, restore)
		}
	}()
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		err := ctx.Err()
		if err != nil {
			return err
		}
		release = e.hold()
		err = e.txn.live()
		if err != nil {
			return err
		}
		w = e.txn.w
		saved = w.savepoint()
		return nil
	})
	if err != nil {
		err = quarry.StatementFailed(op.Table, core.StageSavepoint, "", err)
		return err
	}
	err = apply(w)
	returned = true
	switch {
	case errors.Is(err, ErrRowLimit):
		w.abort()
		e.txn.settled()
	case err != nil:
		_ = op.Settle(ctx, core.StageRollbackToSavepoint, restore, restore)
	}
	return err
}

// inJoined runs apply in the transaction of an Atomic composition, which
// it holds (hold) while apply runs, with no savepoint: the composition
// restores or rolls back what its requests wrote together. ErrRowLimit
// ends the transaction, as under a savepoint.
func (e executor) inJoined(apply func(*write) error) error {
	release := e.hold()
	defer release()
	err := e.txn.live()
	if err != nil {
		return err
	}
	err = apply(e.txn.w)
	if errors.Is(err, ErrRowLimit) {
		e.txn.w.abort()
		e.txn.settled()
	}
	return err
}

// Atomic runs compose (backend.Executor.Atomic) in a transaction of its
// own, which waits for the writer under ctx and holds it until compose
// returns, then commits, or rolls back on compose's error; in the
// executor's transaction, under a savepoint of it, restored on compose's
// error; and in an Atomic composition's, as one of its requests. compose
// runs its requests on the transaction joined (executor.joined), each
// under no savepoint of its own. The writer serializes every write, so
// compose runs once. Each begin, commit, rollback, savepoint and restore
// is a stage of a transaction request of table, named as the SQL
// providers name the statement that does it, settled as a panic in
// compose unwinds as on its error.
func (e executor) Atomic(ctx context.Context, table string, compose func(ctx context.Context, exec backend.Executor) error) error {
	err := e.db.open()
	if err != nil {
		return err
	}
	if e.joined {
		err = compose(ctx, e)
		return err
	}
	op := e.request(table, core.OperationTransaction)
	if e.txn != nil {
		err = e.atomicUnderSavepoint(ctx, op, compose)
		return err
	}
	var txn *Txn
	settled := false
	rollback := func(ctx context.Context) error {
		settled = true
		rollbackErr := txn.Rollback(ctx)
		return rollbackErr
	}
	defer func() {
		if txn != nil && !settled {
			_ = op.Settle(ctx, core.StageRollback, rollback, rollback)
		}
	}()
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var beginErr error
		txn, beginErr = e.db.begin(ctx)
		return beginErr
	})
	if err != nil {
		err = quarry.StatementFailed(table, core.StageBegin, "", err)
		return err
	}
	joined := executor{db: e.db, txn: txn, attempt: e.attempt, joined: true}
	err = compose(ctx, joined)
	if err != nil {
		_ = op.Settle(ctx, core.StageRollback, rollback, rollback)
		return err
	}
	commit := func(ctx context.Context) error {
		settled = true
		commitErr := txn.Commit(ctx)
		return commitErr
	}
	err = quarry.StatementFailed(table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, commit, rollback))
	return err
}

// atomicUnderSavepoint runs compose in the executor's transaction under a
// savepoint, taken holding the transaction (hold) and restored on
// compose's error, its requests on the transaction joined, each holding
// it as it runs.
func (e executor) atomicUnderSavepoint(ctx context.Context, op backend.Request, compose func(ctx context.Context, exec backend.Executor) error) error {
	var saved savepoint
	taken := false
	restore := func(context.Context) error {
		release := e.hold()
		defer release()
		if !e.txn.w.done {
			e.txn.w.restore(saved)
		}
		return nil
	}
	returned := false
	defer func() {
		if taken && !returned {
			_ = op.Settle(ctx, core.StageRollbackToSavepoint, restore, restore)
		}
	}()
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		err := ctx.Err()
		if err != nil {
			return err
		}
		release := e.hold()
		defer release()
		err = e.txn.live()
		if err != nil {
			return err
		}
		saved, taken = e.txn.w.savepoint(), true
		return nil
	})
	if err != nil {
		err = quarry.StatementFailed(op.Table, core.StageSavepoint, "", err)
		return err
	}
	joined := e
	joined.joined = true
	err = compose(ctx, joined)
	returned = true
	if err != nil {
		_ = op.Settle(ctx, core.StageRollbackToSavepoint, restore, restore)
	}
	return err
}

// runStage runs part, a part of a request the SQL providers would send as
// a statement, as op's stage name, of relation, and returns its failure as
// the request returns it. The stage ends with part's cause, and the request
// fails with it named as the stage (quarry.StatementFailed), unless part
// refused the request (refuse), which it returns as it is.
func runStage(ctx context.Context, op backend.Request, name core.StageName, relation string, part func(context.Context, backend.StageSpan) error) error {
	refused := false
	err := op.RunSpan(ctx, name, relation, nil, func(ctx context.Context, span backend.StageSpan) error {
		err := part(ctx, span)
		r, ok := errors.AsType[*refusal](err)
		if ok {
			refused = true
			return r.err
		}
		return err
	})
	if err == nil || refused {
		return err
	}
	err = quarry.StatementFailed(op.Table, name, relation, err)
	return err
}

// refusal is the provider's refusal of a request, which it finds only as a
// part of the request runs: a filter holding raw SQL (checkEvaluable), a
// governed list's row tenant column no column of its table, a patch that
// does not apply to a target's stored value (a *core.Error). The SQL
// providers raise such a failure before any statement runs, or not at all,
// so it names no stage (runStage).
type refusal struct{ err error }

func (r *refusal) Error() string {
	msg := r.err.Error()
	return msg
}
func (r *refusal) Unwrap() error { return r.err }

// refuse marks err, a refusal of the request, as one; nil for nil.
func refuse(err error) error {
	if err == nil {
		return nil
	}
	refused := &refusal{err: err}
	return refused
}

func (e executor) Query(_ context.Context, req backend.QueryRequest, _ backend.QuerySink) error {
	unsupported := &quarry.UnsupportedError{Provider: Name, Capability: backend.Query.String()}
	err := fmt.Errorf("quarry: %s: %w", req.Resource.Table, unsupported)
	return err
}

// database is the provider's database as a backend.DB, which declares the
// tables its resources read (backend.Declarer).
type database struct {
	executor
}

func newDatabase(db *Database) database {
	d := database{executor: executor{db: db, attempt: 1}}
	return d
}

func (d database) Declare(res *backend.Resource) error {
	err := d.db.catalog.declare(res)
	return err
}

// Begin begins a transaction that lasts until Commit or Rollback, waiting
// for the writer under ctx: quarry.Provider.Begin's contract, which the SQL
// providers keep too, is a transaction not bound to ctx's cancellation.
func (d database) Begin(ctx context.Context, attempt int) (backend.Tx, error) {
	op := d.request("", core.OperationTransaction)
	op.Attempt = attempt
	var txn *Txn
	handed := false
	defer func() {
		if txn != nil && !handed {
			// Only a panic, the observer's as the begin stage ends, keeps
			// a begun transaction from the caller; it releases the writer.
			_ = txn.Rollback(ctx)
		}
	}()
	err := op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		txn, err = d.db.begin(ctx)
		return err
	})
	if err != nil {
		err = quarry.StatementFailed("", core.StageBegin, "", err)
		return nil, err
	}
	handed = true
	begun := transaction{executor: executor{db: d.db, txn: txn, attempt: attempt}, op: op}
	return begun, nil
}

// Attempts runs attempt once: the one writer holds every other writer off
// for a transaction's life, so none is aborted (backend.DB.Attempts).
func (d database) Attempts(_ context.Context, attempt func(n int) (again bool, err error)) error {
	_, err := attempt(1)
	return err
}

// Join runs requests in tx, a transaction of this database (Begin, Tx).
func (d database) Join(tx backend.Tx) (backend.Executor, error) {
	t, ok := tx.(transaction)
	if !ok || t.db != d.db {
		return nil, errNotJoinable
	}
	return t.executor, nil
}

// errNotJoinable is a transaction to join that this database did not
// begin.
var errNotJoinable = errors.New("quarrymem: not a transaction of this database")

// transaction is a transaction of the database as a backend.Tx. One the
// provider began (Begin) reports its commit and rollback as stages of op,
// a rollback once it has settled reporting nothing; one the application
// began and wrapped (Tx) reports neither, as the SQL providers' do not.
type transaction struct {
	executor
	op backend.Request
}

// Commit commits the transaction as its commit stage, or rolls it back
// when the observer panics before the commit runs, so the writer is
// released either way.
func (t transaction) Commit(ctx context.Context) error {
	err := t.op.Settle(ctx, core.StageCommit, t.txn.Commit, t.txn.Rollback)
	return err
}

func (t transaction) Rollback(ctx context.Context) error {
	if !t.op.Observed() || t.txn.done() {
		err := t.txn.Rollback(ctx)
		return err
	}
	err := t.op.Settle(ctx, core.StageRollback, t.txn.Rollback, t.txn.Rollback)
	return err
}
