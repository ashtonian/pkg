package parsememory

import (
	"context"
	"errors"
	"fmt"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/internal/backend"
)

// executor runs composed requests (backend.Executor) on db's tables: in
// txn when it is set, its reads seeing its writes and its updates under a
// savepoint of it; otherwise each read on the published snapshot and each
// update in a write of its own.
type executor struct {
	db  *Database
	txn *Txn
}

// operation is the executor's request name on table, reported to the
// database's observer.
func (e executor) operation(table string, name core.Operation) backend.Operation {
	return e.db.observing.Operation(table, name)
}

// hold runs the executor's request alone in its transaction, after the
// operation in flight there and before the next (Txn.mu), until the
// returned release; outside a transaction it holds nothing.
func (e executor) hold() (release func()) {
	if e.txn == nil {
		return func() {}
	}
	e.txn.mu.Lock()
	return e.txn.mu.Unlock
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
		return e.db.store.read(), nil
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
// panic in apply, such as a sink's scanner panicking, settles the write on
// its way out as an error does: the savepoint is restored, or the write
// aborted and the writer released. A ctx already done runs nothing, and
// fails the part the SQL providers would run first: the savepoint in a
// transaction, the begin otherwise. Each of these is a stage of op, named
// as the SQL providers name the statement that does it: begin (the wait
// for the writer), commit, rollback, savepoint and rollback to savepoint.
func (e executor) write(ctx context.Context, op backend.Operation, apply func(*write) error) error {
	err := e.db.open()
	if err != nil {
		return err
	}
	if e.txn != nil {
		return e.underSavepoint(ctx, op, apply)
	}
	var w *write
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		w, err = e.db.store.begin(ctx)
		return err
	})
	if err != nil {
		return parse.StatementFailed(op.Table, core.StageBegin, "", err)
	}
	abort := func(context.Context) error {
		w.abort()
		return nil
	}
	returned := false
	defer func() {
		if !returned {
			_ = op.Run(ctx, core.StageRollback, abort)
		}
	}()
	err = apply(w)
	returned = true
	if err != nil {
		_ = op.Run(ctx, core.StageRollback, abort)
		return err
	}
	// A commit releases the writer whether or not it publishes.
	err = op.Run(ctx, core.StageCommit, func(context.Context) error { return w.commit() })
	return parse.StatementFailed(op.Table, core.StageCommit, "", err)
}

// underSavepoint runs apply in the executor's transaction, which it holds
// (hold) from the savepoint on, under a savepoint, restored unless apply
// returns nil.
func (e executor) underSavepoint(ctx context.Context, op backend.Operation, apply func(*write) error) error {
	var saved savepoint
	release := func() {}
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		err := ctx.Err()
		if err != nil {
			return parse.StatementFailed(op.Table, core.StageSavepoint, "", err)
		}
		release = e.hold()
		err = e.txn.live()
		if err == nil {
			saved = e.txn.w.savepoint()
		}
		return err
	})
	defer release()
	if err != nil {
		return err
	}
	w := e.txn.w
	restore := func(context.Context) error {
		w.restore(saved)
		return nil
	}
	returned := false
	defer func() {
		if !returned {
			_ = op.Run(ctx, core.StageRollbackToSavepoint, restore)
		}
	}()
	err = apply(w)
	returned = true
	switch {
	case errors.Is(err, ErrRowLimit):
		w.abort()
		e.txn.settled()
	case err != nil:
		_ = op.Run(ctx, core.StageRollbackToSavepoint, restore)
	}
	return err
}

func (e executor) Query(_ context.Context, req backend.QueryRequest, _ backend.QuerySink) error {
	unsupported := &parse.UnsupportedError{Provider: Name, Capability: backend.Query.String()}
	return fmt.Errorf("parse: %s: %w", req.Resource.Table, unsupported)
}

// database is the provider's database as a backend.DB, which declares the
// tables its resources read (backend.Declarer).
type database struct {
	executor
}

func newDatabase(db *Database) database {
	d := database{executor: executor{db: db}}
	return d
}

func (d database) Declare(res *backend.Resource) error {
	return d.db.catalog.declare(res)
}

// Begin begins a transaction that lasts until Commit or Rollback, waiting
// for the writer under ctx: parse.Provider.Begin's contract, which the SQL
// providers keep too, is a transaction not bound to ctx's cancellation.
func (d database) Begin(ctx context.Context) (backend.Tx, error) {
	op := d.operation("", core.OperationTransaction)
	var txn *Txn
	err := op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		txn, err = d.db.begin(ctx)
		return err
	})
	if err != nil {
		return nil, parse.StatementFailed("", core.StageBegin, "", err)
	}
	begun := transaction{executor: executor{db: d.db, txn: txn}, op: op}
	return begun, nil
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
var errNotJoinable = errors.New("parsememory: not a transaction of this database")

// transaction is a transaction of the database as a backend.Tx. One the
// provider began (Begin) reports its commit and rollback as stages of op,
// a rollback once it has settled reporting nothing; one the application
// began and wrapped (Tx) reports neither, as the SQL providers' do not.
type transaction struct {
	executor
	op backend.Operation
}

func (t transaction) Commit(ctx context.Context) error {
	err := t.op.Run(ctx, core.StageCommit, t.txn.Commit)
	return parse.StatementFailed("", core.StageCommit, "", err)
}

func (t transaction) Rollback(ctx context.Context) error {
	if t.txn.done() {
		return t.txn.Rollback(ctx)
	}
	return t.op.Run(ctx, core.StageRollback, t.txn.Rollback)
}
