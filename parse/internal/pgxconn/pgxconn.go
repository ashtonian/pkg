// Package pgxconn is the transport parse's pgx providers share (parsepgx,
// parsecrdb): a pgx pool or transaction as the connection the SQL executor
// sends its statements on (internal/sqlexec). The statements of one step go
// in one pgx batch, one round trip; an update runs in a transaction of its
// own, or under a savepoint of the caller's; and every failure is reported
// as the statement it is (parse.StatementFailed), marked with the parse
// sentinel its SQLSTATE means (classify, commitFailed). The two databases speak one wire
// protocol and answer these statements alike, so the providers differ only
// in their dialect, their settings and what they wrap around the executor.
package pgxconn

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/internal/sqlexec"
)

// SQLSTATE codes the transport reads.
const (
	serializationFailure       = "40001"
	deadlockDetected           = "40P01"
	statementCompletionUnknown = "40003"
)

// DB is a pgx pool as a SQL provider's database (sqlexec.DB).
type DB struct {
	pool      *pgxpool.Pool
	savepoint string
}

// NewDB is pool as a SQL provider's database. An update in a transaction
// Begin began runs under savepoint (NewTx).
func NewDB(pool *pgxpool.Pool, savepoint string) DB {
	db := DB{pool: pool, savepoint: savepoint}
	return db
}

func (d DB) Send(ctx context.Context, table string, steps ...sqlexec.Step) error {
	return send(ctx, table, d.pool, steps)
}

// Transact runs apply in a transaction of its own, settled only once apply
// has returned, every row read and scanned: an error means nothing apply
// wrote is kept, but for parse.ErrCommitUnknown (commitFailed). Once apply
// succeeds the update is finished whatever ctx does since, so a reported
// error never hides an applied update; each settling statement therefore
// runs under its own settle context (sqlexec.Settle), as pgx sends nothing
// on a done context. A panic in apply settles as an error does on its way
// out, so no transaction stays open on the connection.
func (d DB) Transact(ctx context.Context, table string, settle time.Duration, apply func(sqlexec.Conn) error) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return parse.StatementFailed(table, "begin", classify(err))
	}
	returned := false
	defer func() {
		if !returned {
			// The panic goes on to the caller, so the rollback's error has
			// nowhere to go; a rollback that fails closes the connection,
			// and the server rolls back with it.
			_ = sqlexec.Settle(ctx, settle, tx.Rollback)
		}
	}()
	err = apply(transaction{tx: tx, savepoint: d.savepoint})
	returned = true
	if err != nil {
		// A transaction pgx already closed (its connection lost) kept
		// nothing to roll back.
		rollback := sqlexec.Settle(ctx, settle, tx.Rollback)
		if !errors.Is(rollback, pgx.ErrTxClosed) {
			err = errors.Join(err, parse.StatementFailed(table, "rollback", rollback))
		}
		return err
	}
	return commitFailed(table, sqlexec.Settle(ctx, settle, tx.Commit))
}

// Begin begins a transaction that lasts until Commit or Rollback: pgx reads
// ctx for the BEGIN alone.
func (d DB) Begin(ctx context.Context) (sqlexec.Tx, error) {
	return d.BeginTx(ctx, pgx.TxOptions{})
}

// BeginTx is Begin with opts: an isolation level, a read-only access mode,
// or a BEGIN of the provider's own (pgx.TxOptions.BeginQuery).
func (d DB) BeginTx(ctx context.Context, opts pgx.TxOptions) (sqlexec.Tx, error) {
	tx, err := d.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, parse.StatementFailed("", "begin", classify(err))
	}
	return NewTx(tx, d.savepoint), nil
}

// NewTx is tx, a transaction on a provider's pool, as a SQL provider's
// transaction: an update in it runs under savepoint, released once the
// update succeeds and rolled back to otherwise.
func NewTx(tx pgx.Tx, savepoint string) sqlexec.Tx {
	t := transaction{tx: tx, savepoint: savepoint}
	return t
}

// transaction is a transaction on a provider's pool.
type transaction struct {
	tx        pgx.Tx
	savepoint string
}

func (t transaction) Send(ctx context.Context, table string, steps ...sqlexec.Step) error {
	return send(ctx, table, t.tx, steps)
}

// Transact runs apply in the transaction after a savepoint, released once
// apply succeeds and rolled back to otherwise, or as a panic in apply
// unwinds. The savepoint is taken by hand rather than through pgx's nested
// Begin, whose failed release can no longer be rolled back. A database that
// aborted the whole transaction (parse.ErrSerialization on CockroachDB)
// refuses the rollback to the savepoint too, and the error says so: the
// caller's transaction must then be rolled back.
func (t transaction) Transact(ctx context.Context, table string, settle time.Duration, apply func(sqlexec.Conn) error) error {
	_, err := t.tx.Exec(ctx, "SAVEPOINT "+t.savepoint)
	if err != nil {
		return parse.StatementFailed(table, "savepoint", classify(err))
	}
	returned := false
	defer func() {
		if !returned {
			// The panic goes on to the caller; the undo's error has nowhere
			// to go.
			_ = t.undoSavepoint(ctx, table, settle)
		}
	}()
	err = apply(t)
	returned = true
	if err != nil {
		return errors.Join(err, t.undoSavepoint(ctx, table, settle))
	}
	err = t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+t.savepoint)
	if err != nil {
		return errors.Join(parse.StatementFailed(table, "release savepoint", classify(err)), t.undoSavepoint(ctx, table, settle))
	}
	return nil
}

func (t transaction) Commit(ctx context.Context) error {
	return commitFailed("", t.tx.Commit(ctx))
}

func (t transaction) Rollback(ctx context.Context) error {
	err := t.tx.Rollback(ctx)
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return parse.StatementFailed("", "rollback", err)
}

// undoSavepoint rolls the transaction back to the update's savepoint and
// releases it, so the transaction keeps nothing the update wrote and stays
// usable, a failed statement's abort included.
func (t transaction) undoSavepoint(ctx context.Context, table string, settle time.Duration) error {
	rollback := t.settleExec(ctx, settle, "ROLLBACK TO SAVEPOINT "+t.savepoint)
	release := t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+t.savepoint)
	return parse.StatementFailed(table, "rollback to savepoint", errors.Join(rollback, release))
}

// settleExec runs statement, one that settles the update, on the
// transaction under a settle context of its own.
func (t transaction) settleExec(ctx context.Context, settle time.Duration, statement string) error {
	return sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
		_, err := t.tx.Exec(ctx, statement)
		return err
	})
}

// commitFailed is a failed COMMIT's error, saying whether it may have taken.
// The database answers a COMMIT it refuses with an ERROR (a deferred
// constraint, a serialization failure) and rolls the transaction back, as it
// does for the COMMIT of an aborted transaction (pgx.ErrTxCommitRollback);
// pgx reports a COMMIT it never sent as safe to retry. A 40003
// (statement_completion_unknown, CockroachDB's ambiguous result) is an
// ERROR that says the outcome is unknown, and so is any other failure: the
// connection lost or the settle timeout run out while the COMMIT was in
// flight, or a FATAL that ends the session. table names the update whose
// transaction it commits ("" for a Tx).
func commitFailed(table string, err error) error {
	if err == nil {
		return nil
	}
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	refused := answered && pgErr.SeverityUnlocalized == "ERROR" && pgErr.Code != statementCompletionUnknown
	if refused || errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return parse.StatementFailed(table, "commit", classify(err))
	}
	return parse.StatementFailed(table, "commit", fmt.Errorf("%w: %w", parse.ErrCommitUnknown, err))
}

// classify marks err, a statement's failure as pgx reported it, with
// parse.ErrSerialization when the database aborted the transaction for a
// concurrent one (40001, 40P01). Any other error is returned as it is. A
// 40003 is not marked here: before its COMMIT a transaction has kept
// nothing, and the rollback that follows a failed statement settles it, so
// only a COMMIT's 40003 leaves the outcome unknown (commitFailed).
func classify(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	if pgErr.Code == serializationFailure || pgErr.Code == deadlockDetected {
		return fmt.Errorf("%w: %w", parse.ErrSerialization, err)
	}
	return err
}

// batcher sends statement batches: *pgxpool.Pool and pgx.Tx.
type batcher interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// send sends steps in one batch and reads every result through its step,
// stopping at the first that fails, its failure named as the step. A step
// that panics leaves the rest of the batch unread and the connection busy
// (and a pool's connection unreleased); reading the rest as the panic
// unwinds frees it for the settle that follows.
func send(ctx context.Context, table string, db batcher, steps []sqlexec.Step) error {
	b := &pgx.Batch{}
	// done counts the steps read through, so a failure the batch reports on
	// Close, such as an Exec's, names the step it stopped at.
	done := 0
	for _, step := range steps {
		queued := b.Queue(step.SQL, step.Args...)
		if step.Read == nil {
			queued.Exec(func(tag pgconn.CommandTag) error {
				if step.Changed != nil {
					step.Changed(tag.RowsAffected())
				}
				done++
				return nil
			})
			continue
		}
		queued.Query(func(rs pgx.Rows) error {
			err := step.Read(rows{rs})
			rs.Close()
			err = errors.Join(err, rs.Err())
			if err != nil {
				return parse.StatementFailed(table, step.Name, classify(err))
			}
			done++
			return nil
		})
	}
	results := db.SendBatch(ctx, b)
	closed := false
	defer func() {
		if !closed {
			_ = results.Close()
		}
	}()
	err := results.Close()
	closed = true
	if err == nil {
		return nil
	}
	_, named := errors.AsType[*parse.StatementError](err)
	if named || done >= len(steps) {
		return err
	}
	return parse.StatementFailed(table, steps[done].Name, classify(err))
}

// rows are a statement's rows, which report the columns the database types
// json or jsonb once the first row is read.
type rows struct{ pgx.Rows }

func (r rows) Documents() []string {
	var names []string
	for _, f := range r.FieldDescriptions() {
		if f.DataTypeOID == pgtype.JSONOID || f.DataTypeOID == pgtype.JSONBOID {
			names = append(names, f.Name)
		}
	}
	return names
}
