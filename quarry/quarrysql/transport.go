package quarrysql

// The transport: how the executor's statements reach SQLite through
// database/sql (sqlexec.Conn, sqlexec.DB, sqlexec.Tx).

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// database is the provider's *sql.DB.
type database struct {
	db *sql.DB
}

func (d database) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, d.db, steps)
	return err
}

// Transact runs apply in a write transaction (beginWrite, inTransaction)
// on a connection taken under ctx, so the wait for one keeps ctx's
// deadline.
func (d database) Transact(ctx context.Context, op backend.Request, _ time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	conn, err := d.begin(ctx, op, beginWrite)
	if err != nil {
		return err
	}
	// Close fails only on a second close. It runs after inTransaction's
	// own deferred settle, which ends the transaction holding conn.
	defer func() { _ = conn.Close() }()
	err = inTransaction(ctx, op, conn, func() error {
		applyErr := apply(openTx{q: conn}, op)
		return applyErr
	})
	return err
}

// Snapshot runs read in a read transaction (beginRead, inTransaction) on a
// connection taken under ctx, so the wait for one keeps ctx's deadline.
func (d database) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	conn, err := d.begin(ctx, op, beginRead)
	if err != nil {
		return err
	}
	// Close fails only on a second close. It runs after inTransaction's
	// own deferred settle, which ends the transaction holding conn.
	defer func() { _ = conn.Close() }()
	err = inTransaction(ctx, op, conn, func() error {
		readThroughErr := sqlexec.ReadThrough(ctx, openTx{q: conn}, op, read)
		return readThroughErr
	})
	return err
}

// begin takes a connection under ctx and begins a transaction on it with
// start, together op's begin stage. A connection whose BEGIN failed began
// nothing, and goes back to the pool as it came; one a panic keeps from the
// caller, the observer's as the stage ends included, is rolled back first,
// so it goes back outside any transaction.
func (d database) begin(ctx context.Context, op backend.Request, start func(context.Context, *sql.Conn) error) (*sql.Conn, error) {
	var conn *sql.Conn
	handed := false
	defer func() {
		if conn != nil && !handed {
			_ = rollback(ctx, conn)
			_ = conn.Close()
		}
	}()
	err := op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		conn, err = d.db.Conn(ctx)
		if err != nil {
			return err
		}
		err = start(ctx, conn)
		if err != nil {
			err = joinClose(err, conn)
			conn = nil
		}
		return err
	})
	if err != nil {
		err = backend.StatementFailed(op.Table, core.StageBegin, "", err)
		return nil, err
	}
	handed = true
	return conn, nil
}

// joinClose is err, a BEGIN's failure on conn, with conn returned to the
// pool, joined with that failure too if it fails.
func joinClose(err error, conn *sql.Conn) error {
	closed := conn.Close()
	if closed != nil {
		err = errors.Join(err, closed)
		return err
	}
	return err
}

// Begin begins a write transaction (beginWrite) on a connection taken
// under ctx, so the wait for one keeps ctx's deadline, as op's begin stage
// (begin). The transaction is not bound to ctx's cancellation: it holds the
// connection until Commit or Rollback, which run past the cancellation of
// the context each is given and take no deadline (commit, rollback), so the
// settle timeout bounds neither.
func (d database) Begin(ctx context.Context, op backend.Request, _ time.Duration) (sqlexec.Tx, error) {
	conn, err := d.begin(ctx, op, beginWrite)
	if err != nil {
		return nil, err
	}
	begun := &ownTransaction{conn: conn}
	return begun, nil
}

// Attempts runs attempt once: SQLite's writer transaction holds every
// other writer off, so no transaction is aborted to keep them
// serializable (sqlexec.DB.Attempts).
func (d database) Attempts(_ context.Context, op backend.Request, attempt func(op backend.Request) (again bool, err error)) error {
	_, err := attempt(op)
	return err
}

// ownTransaction is a transaction the provider began on a connection of
// its database (database.Begin), which it holds until settled and then
// returns to the pool.
type ownTransaction struct {
	// conn is nil once the transaction is settled.
	conn *sql.Conn
}

// statements is what the transaction's statements run on: its connection,
// or, once it is settled, a querier that refuses them.
func (t *ownTransaction) statements() querier {
	if t.conn == nil {
		return settled{}
	}
	return t.conn
}

func (t *ownTransaction) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := openTx{q: t.statements()}.Send(ctx, op, steps...)
	return err
}

func (t *ownTransaction) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	err := openTx{q: t.statements()}.Transact(ctx, op, settle, apply)
	return err
}

func (t *ownTransaction) Snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := openTx{q: t.statements()}.Snapshot(ctx, op, settle, read)
	return err
}

func (t *ownTransaction) Commit(ctx context.Context) error {
	if t.conn == nil {
		return sql.ErrTxDone
	}
	conn := t.conn
	t.conn = nil
	// Close fails only on a second close: commit discarded conn.
	defer func() { _ = conn.Close() }()
	err := commit(ctx, conn)
	return err
}

func (t *ownTransaction) Rollback(ctx context.Context) error {
	if t.conn == nil {
		return nil
	}
	conn := t.conn
	t.conn = nil
	// Close fails only on a second close: rollback discarded conn.
	defer func() { _ = conn.Close() }()
	err := rollback(ctx, conn)
	return err
}

// settled is the querier of a settled transaction: it refuses every
// statement with sql.ErrTxDone, as a settled *sql.Tx does.
type settled struct{}

func (settled) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, sql.ErrTxDone
}

func (settled) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, sql.ErrTxDone
}

// transaction is the application's transaction on the provider's database
// (Tx), settled through database/sql.
type transaction struct {
	openTx
	tx *sql.Tx
}

func (t transaction) Commit(context.Context) error {
	err := t.tx.Commit()
	return err
}

func (t transaction) Rollback(context.Context) error {
	err := t.tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// openTx sends statements in a transaction already open on q: a
// connection the provider began one on, or the application's *sql.Tx.
// Transact takes a savepoint of it.
type openTx struct {
	q querier
}

func (o openTx) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, o.q, steps)
	return err
}

// Transact runs apply in the transaction under a savepoint
// (sqlexec.UnderSavepoint).
func (o openTx) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	exec := func(ctx context.Context, statement string) error {
		_, err := o.q.ExecContext(ctx, statement)
		return err
	}
	sp := sqlexec.Savepoint{Name: savepoint, Exec: exec, Failed: backend.StatementFailed}
	err := sqlexec.UnderSavepoint(ctx, op, settle, sp, o, apply)
	return err
}

// Snapshot runs read in the transaction, which holds one snapshot: a
// SQLite transaction reads one state of the database from its first
// statement to its end, beside its own writes.
func (o openTx) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := sqlexec.ReadThrough(ctx, o, op, read)
	return err
}

// inTransaction runs body in the transaction begun on conn, an update's
// write transaction (beginWrite) or a one-snapshot list's read one
// (beginRead), committed once body succeeds and rolled back otherwise, or
// as a panic unwinds, body's or the observer's as the commit or rollback
// stage starts, so conn goes back to the pool outside any transaction. The
// statements in it take ctx; the ones that begin and settle it take ctx's
// values without its cancellation. SQLite's commit never leaves its
// outcome unknown, so quarry.ErrCommitUnknown is not one of its errors.
func inTransaction(ctx context.Context, op backend.Request, conn *sql.Conn, body func() error) error {
	settled := false
	settle := func(end func(context.Context, *sql.Conn) error) func(context.Context) error {
		settle := func(ctx context.Context) error {
			settled = true
			err := end(ctx, conn)
			return err
		}
		return settle
	}
	undo := settle(rollback)
	defer func() {
		if !settled {
			// The panic goes on to the caller; the rollback's error has
			// nowhere to go.
			_ = op.Settle(ctx, core.StageRollback, undo, undo)
		}
	}()
	err := body()
	if err != nil {
		undone := backend.StatementFailed(op.Table, core.StageRollback, "", op.Settle(ctx, core.StageRollback, undo, undo))
		err = backend.Undone(err, undone)
		return err
	}
	err = backend.StatementFailed(op.Table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, settle(commit), undo))
	return err
}

// beginRead begins a read transaction on conn. BEGIN DEFERRED takes no
// lock until the first read, whose snapshot the transaction keeps to its
// end: in WAL mode beside a writer's commits, in rollback-journal mode by
// holding off a writer's commit until the read ends. It is DEFERRED
// whatever _txlock the DSN names, which sets the mode of database/sql's
// transactions alone, so a read never takes the write lock. It runs
// without ctx's cancellation, as a write's BEGIN does.
func beginRead(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "BEGIN DEFERRED")
	return err
}

// beginWrite begins a write transaction on conn. BEGIN IMMEDIATE takes
// SQLite's write lock as the transaction begins, waiting for it up to the
// busy timeout, so no other connection writes between an update's read and
// its write. A deferred transaction, the connection string's default,
// holds only a read snapshot until its first write, which fails with
// SQLITE_BUSY whatever the busy timeout once another connection has
// written since the read. The statement runs without ctx's cancellation:
// an interrupt could report a BEGIN that took effect as failed, and the
// connection would go back to the pool inside a transaction.
func beginWrite(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "BEGIN IMMEDIATE")
	return err
}

// commit commits the transaction open on conn, without ctx's cancellation,
// which could report a COMMIT that took effect as failed. A COMMIT that
// fails can leave the transaction open (SQLITE_BUSY while a reader holds
// the database in rollback-journal mode, a deferred foreign key it
// violates); it is rolled back then, so conn leaves no transaction open.
func commit(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(context.WithoutCancel(ctx), "COMMIT")
	if err != nil {
		// The COMMIT's failure is the outcome; nothing is kept either way.
		_ = rollback(ctx, conn)
	}
	return err
}

// rollback rolls back the transaction open on conn, without ctx's
// cancellation, so conn goes back to the pool outside any transaction. A
// statement that failed can have rolled the whole transaction back already
// (a trigger's RAISE(ROLLBACK), SQLITE_FULL, an interrupt), and ROLLBACK
// then fails with nothing kept. SQLite refuses BEGIN inside a transaction,
// so a BEGIN that succeeds after a failed ROLLBACK shows that none is open,
// and the transaction it began ends at once. A connection still in a
// transaction is discarded, which ends it, rather than returned to the pool
// holding the write lock.
func rollback(ctx context.Context, conn *sql.Conn) error {
	settle := context.WithoutCancel(ctx)
	_, err := conn.ExecContext(settle, "ROLLBACK")
	if err == nil {
		return nil
	}
	_, probe := conn.ExecContext(settle, "BEGIN")
	if probe == nil {
		_, probe = conn.ExecContext(settle, "ROLLBACK")
	}
	if probe == nil {
		return nil
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	return err
}

// querier runs statements: *sql.DB, *sql.Conn and *sql.Tx.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// send runs steps one after another on q, each a stage of op
// (backend.Request.RunSpan), stopping at the first that fails, its
// failure named as the step, a constraint violation reported as the
// step's (violation).
func send(ctx context.Context, op backend.Request, q querier, steps []sqlexec.Step) error {
	for _, step := range steps {
		err := op.RunSpan(ctx, step.Name, step.Relation, step.Args, func(ctx context.Context, span backend.StageSpan) error {
			err := run(ctx, q, step, span)
			err = sqlexec.Violated(step.Violation, err, violation)
			return err
		})
		if err != nil {
			err = backend.StatementFailed(op.Table, step.Name, step.Relation, err)
			return err
		}
	}
	return nil
}

// run runs one step: a query whose rows its Read reads, or a statement
// whose changed rows its Changed is given, either counted as span's.
func run(ctx context.Context, q querier, step sqlexec.Step, span backend.StageSpan) error {
	if step.Read != nil {
		err := query(ctx, q, step, span)
		return err
	}
	res, err := q.ExecContext(ctx, step.SQL, step.Args...)
	if err != nil || step.Changed == nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	span.SetRows(n)
	step.Changed(n)
	return nil
}

// query runs step's query and hands its rows to step.Read, counted as
// span's, closing them after, as a panic in Read unwinds too.
func query(ctx context.Context, q querier, step sqlexec.Step, span backend.StageSpan) (err error) {
	rs, err := q.QueryContext(ctx, step.SQL, step.Args...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rs.Close()) }()
	err = step.Read(span.Rows(rows{rs}))
	if err != nil {
		return err
	}
	err = rs.Err()
	return err
}

// rows are a statement's rows; SQLite reports no column types.
type rows struct{ *sql.Rows }

func (rows) Documents([]string) []string { return nil }
