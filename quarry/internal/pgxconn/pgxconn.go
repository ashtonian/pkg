// Package pgxconn is the transport quarry's pgx providers share (quarrypgx,
// quarrycrdb): a pgx pool or transaction as the connection the SQL executor
// sends its statements on (internal/sqlexec). The statements of one step go
// in one pgx batch, one round trip; a write runs in a transaction of its
// own, or under a savepoint of the caller's; a one-snapshot list reads in a
// read-only transaction whose BEGIN and COMMIT ride its own batches; and
// every failure is reported as the stage it is (backend.StatementFailed),
// marked with the quarry sentinel its SQLSTATE means (classify,
// commitOutcome), a constraint violation as the resource's
// (violation). Every statement, the wait for a pool's connection
// included (core.StageAcquire), is a stage of the request it serves,
// reported to the provider's observer (backend.Request). The two databases
// speak one wire protocol and answer these statements alike, so the
// providers differ only in their dialect, their settings, whether they run
// a transaction of their own again (Config.Retry), which answers leave a
// COMMIT's outcome unknown (Config.CommitUnknown) and CockroachDB's
// follower reads.
package pgxconn

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
)

// SQLSTATE codes the transport reads.
const (
	serializationFailure       = "40001"
	deadlockDetected           = "40P01"
	statementCompletionUnknown = "40003"
	uniqueViolation            = "23505"
	foreignKeyViolation        = "23503"
	checkViolation             = "23514"
)

// Config is how a provider runs its database (NewDB).
type Config struct {
	// Provider is the provider's name (quarry.Provider.Name), which a
	// capability the database refuses names (quarry.UnsupportedError).
	Provider string
	// Savepoint names the savepoint a write takes in a transaction Begin
	// began.
	Savepoint string
	// Retry runs each transaction of the database's own, a write's
	// (Transact) or a one-snapshot read's (Snapshot); nil runs each once.
	Retry Retry
	// Columns is the statement ReadCatalog reads columns and enums with:
	// PostgreSQLColumns or CockroachDBColumns.
	Columns string
	// Constraints is the statement ReadCatalog reads constraints with:
	// PostgreSQLConstraints or CockroachDBConstraints.
	Constraints string
	// SkipConstraints reads the catalog's columns and enums alone, which
	// the check still judges and the dialect types parameters by, and no
	// constraint, so the check judges none (Settings.SkipConstraints).
	SkipConstraints bool
	// CommitUnknown are the SQLSTATEs, besides 40003 (statement completion
	// unknown), with which the database answers a COMMIT whose outcome it
	// does not know, so a COMMIT that fails with one is
	// quarry.ErrCommitUnknown (commitOutcome). Which they are is the
	// database's fact: CockroachDB answers a COMMIT its statement_timeout or
	// transaction_timeout cut short with 57014 whatever the commit did,
	// where PostgreSQL's 57014 at COMMIT is a cancel during the deferred
	// triggers, which rolled the transaction back.
	CommitUnknown []string
}

// Retry runs attempt, a transaction from its acquire to its end, until
// attempt succeeds, fails in a way it says another run cannot mend, or the
// policy decides to stop, and returns the last attempt's error, or one that
// says why it stopped. It calls attempt with op first and, for each retry,
// with a copy of op whose Attempt counts it, so each attempt's stages
// report which they are and the executor knows to discard what an earlier
// one kept.
type Retry func(ctx context.Context, op backend.Request, attempt Attempt) error

// Attempt runs a transaction of the database's own once, as op, and
// reports its failure and whether running the whole transaction again is
// sound: whether the failure kept nothing and another run may pass. Which
// failures those are is the transport's to say, as it knows what the
// transaction does (writeAgain, snapshotAgain); how often and how soon to
// run again is the Retry's.
type Attempt func(op backend.Request) (again bool, err error)

// DB is a pgx pool as a SQL provider's database (sqlexec.DB). A request
// takes one of its connections as its acquire stage (acquire), the one
// stage the wait for a connection is in, so pool saturation has one name: a
// request outside a transaction for each batch it sends, a write or a
// one-snapshot list for each attempt of its transaction, Begin for the
// transaction it begins.
type DB struct {
	pool *pgxpool.Pool
	cfg  Config
}

// NewDB is pool as a SQL provider's database, run as cfg says.
func NewDB(pool *pgxpool.Pool, cfg Config) DB {
	db := DB{pool: pool, cfg: cfg}
	return db
}

// acquire takes one of the pool's connections under ctx as op's acquire
// stage, its failure named so; the caller releases it. One the observer's
// panic keeps from the caller goes back as the panic unwinds.
func (d DB) acquire(ctx context.Context, op backend.Request) (*pgxpool.Conn, error) {
	if !op.Observed() {
		conn, err := d.pool.Acquire(ctx)
		err = backend.StatementFailed(op.Table, core.StageAcquire, "", err)
		return conn, err
	}
	var conn *pgxpool.Conn
	handed := false
	defer func() {
		if conn != nil && !handed {
			conn.Release()
		}
	}()
	err := op.Run(ctx, core.StageAcquire, func(ctx context.Context) error {
		var err error
		conn, err = d.pool.Acquire(ctx)
		return err
	})
	if err != nil {
		err = backend.StatementFailed(op.Table, core.StageAcquire, "", err)
		return nil, err
	}
	handed = true
	return conn, nil
}

func (d DB) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return err
	}
	defer conn.Release()
	err = send(ctx, op, conn, steps, d.cfg.CommitUnknown)
	return err
}

// attempts runs attempt as the database's retry says, or once; again says
// which of its failures may be run again.
func (d DB) attempts(ctx context.Context, op backend.Request, again func(error) bool, attempt func(backend.Request) error) error {
	if d.cfg.Retry == nil {
		err := attempt(op)
		return err
	}
	err := d.cfg.Retry(ctx, op, func(op backend.Request) (bool, error) {
		err := attempt(op)
		ok := err != nil && again(err)
		return ok, err
	})
	return err
}

// Attempts runs attempt under the retry (Config.Retry), or once without
// one (sqlexec.DB.Attempts).
func (d DB) Attempts(ctx context.Context, op backend.Request, attempt func(op backend.Request) (again bool, err error)) error {
	if d.cfg.Retry == nil {
		_, err := attempt(op)
		return err
	}
	err := d.cfg.Retry(ctx, op, attempt)
	return err
}

// writeAgain reports whether a write's attempt that failed with err may
// run again: after a serialization failure alone, which kept nothing. A
// commit whose outcome is unknown never does, whatever it wraps, since the
// write may have been applied, nor does a write the application refused
// (backend.Refusal): the failure is the application's, not the database's.
func writeAgain(err error) bool {
	ok := errors.Is(err, backend.ErrSerialization) && !errors.Is(err, backend.ErrCommitUnknown) && !backend.Refused(err)
	return ok
}

// snapshotAgain reports whether a one-snapshot read's attempt that failed
// with err may run again: after a serialization failure at any of its
// statements, its COMMIT included, or a COMMIT whose outcome is unknown.
// Its reads hold only once its COMMIT has succeeded, and it wrote nothing
// another run could apply twice, unlike a write.
func snapshotAgain(err error) bool {
	ok := errors.Is(err, backend.ErrSerialization) || errors.Is(err, backend.ErrCommitUnknown)
	return ok
}

// Transact runs apply in a transaction of its own on a connection it takes
// (acquire), settled only once apply has returned, every row read and
// scanned: an error means nothing apply wrote is kept, but for
// quarry.ErrCommitUnknown (commitOutcome). Once apply succeeds the update
// is finished whatever ctx does since, so a reported error never hides an
// applied update; each settling statement therefore runs under its own
// settle context (sqlexec.Settle), as pgx sends nothing on a done context.
// A panic, in apply or in the observer at any stage, rolls the
// transaction back on its way out, and a connection still in it (a
// rollback that failed) goes back to the pool, which discards it, so no
// transaction stays open. The retry (Config.Retry) runs apply again after a
// serialization failure alone (writeAgain), each attempt on a connection
// and in a transaction of its own, released before the next.
func (d DB) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	err := d.attempts(ctx, op, writeAgain, func(op backend.Request) error {
		err := d.transact(ctx, op, settle, apply)
		return err
	})
	return err
}

func (d DB) transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return err
	}
	defer conn.Release()
	var tx pgx.Tx
	settled := false
	rollback := func(ctx context.Context) error {
		settled = true
		settleErr := sqlexec.Settle(ctx, settle, tx.Rollback)
		return settleErr
	}
	defer func() {
		if tx != nil && !settled {
			// The panic goes on to the caller, so the rollback's error has
			// nowhere to go.
			_ = op.Settle(ctx, core.StageRollback, rollback, rollback)
		}
	}()
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var beginErr error
		tx, beginErr = conn.Begin(ctx)
		beginErr = classify(beginErr)
		return beginErr
	})
	if err != nil {
		err = backend.StatementFailed(op.Table, core.StageBegin, "", err)
		return err
	}
	err = apply(transaction{tx: tx, savepoint: d.cfg.Savepoint, commitUnknown: d.cfg.CommitUnknown}, op)
	if err != nil {
		// A transaction pgx already closed (its connection lost) kept
		// nothing to roll back.
		undone := op.Settle(ctx, core.StageRollback, rollback, rollback)
		if !errors.Is(undone, pgx.ErrTxClosed) {
			err = backend.Undone(err, backend.StatementFailed(op.Table, core.StageRollback, "", undone))
		}
		return err
	}
	commit := func(ctx context.Context) error {
		settled = true
		commitOutcomeErr := commitOutcome(sqlexec.Settle(ctx, settle, tx.Commit), d.cfg.CommitUnknown)
		return commitOutcomeErr
	}
	err = backend.StatementFailed(op.Table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, commit, rollback))
	return err
}

// beginSnapshot begins the transaction a list that asks for one snapshot
// reads in on a pool: REPEATABLE READ takes its snapshot at the first
// statement after BEGIN and keeps it to the end, and READ ONLY refuses any
// write. CockroachDB runs it SERIALIZABLE, which reads at one timestamp,
// unless sql.txn.repeatable_read_isolation.enabled is set.
const beginSnapshot = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY"

// Snapshot runs read on one of the pool's connections in a REPEATABLE READ
// READ ONLY transaction: its BEGIN leads read's first batch and its COMMIT
// ends the last, so the snapshot takes no round trip of its own. A failure
// that leaves the transaction open — a statement the database refused,
// which aborts it and skips the batch's COMMIT; a scan or a panic before
// the last batch — is rolled back under the settle timeout, so the
// connection goes back to the pool idle; one whose rollback is unconfirmed
// is still in the transaction, and the pool discards it, as it does one a
// panic of the observer kept the rollback from. A connection through
// PgBouncer in statement pooling mode is refused before anything is sent
// (statementPooled). The connection is taken before the first batch, as
// the list's acquire stage (acquire), and its BEGIN is a stage of that
// batch. The retry (Config.Retry) runs the read again after a
// serialization failure at any of its statements, its COMMIT included, or
// a COMMIT whose outcome is unknown (snapshotAgain), each attempt on a
// connection and in a transaction of its own; the executor discards what
// an earlier attempt read.
func (d DB) Snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	err := d.attempts(ctx, op, snapshotAgain, func(op backend.Request) error {
		err := d.snapshot(ctx, op, settle, read)
		return err
	})
	return err
}

func (d DB) snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) (err error) {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return err
	}
	defer conn.Release()
	pgConn := conn.Conn().PgConn()
	if statementPooled(pgConn) {
		unsupported := &backend.UnsupportedError{Provider: d.cfg.Provider, Capability: "one snapshot (quarry.OneSnapshot) behind PgBouncer in statement pooling mode"}
		err = fmt.Errorf("quarry: %s: %w", op.Table, unsupported)
		return err
	}
	defer func() {
		err = errors.Join(err, endSnapshot(ctx, op, settle, conn.Conn()))
	}()
	begin := []sqlexec.Step{{Name: core.StageBegin, SQL: beginSnapshot}}
	commit := []sqlexec.Step{{Name: core.StageCommit, SQL: "COMMIT"}}
	err = sqlexec.ReadBetween(ctx, connection{conn: conn, commitUnknown: d.cfg.CommitUnknown}, op, begin, commit, read)
	return err
}

// statementPooled reports whether conn reaches the server through PgBouncer
// in statement pooling mode, as PgBouncer 1.26 and later report at login.
// PgBouncer holds a transaction there only until the end of the batch that
// began it: a one-snapshot list of one batch would run and one of two be
// refused at its first, so both are refused up front. An older PgBouncer
// reports no mode, and refuses only the second kind.
func statementPooled(conn *pgconn.PgConn) bool {
	ok := conn.ParameterStatus("pgbouncer.pool_mode") == "statement"
	return ok
}

// endSnapshot rolls back the snapshot's transaction where a failure left it
// open on conn, as op's rollback stage. A connection pgx closed, as a
// cancellation mid-statement closes one, holds no transaction, and the
// pool discards it.
func endSnapshot(ctx context.Context, op backend.Request, settle time.Duration, conn *pgx.Conn) error {
	matched := conn.IsClosed() || conn.PgConn().TxStatus() == 'I'
	if matched {
		return nil
	}
	rollback := func(ctx context.Context) error {
		err := sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
			_, err := conn.Exec(ctx, "ROLLBACK")
			return err
		})
		return err
	}
	err := backend.StatementFailed(op.Table, core.StageRollback, "", op.Settle(ctx, core.StageRollback, rollback, rollback))
	return err
}

// connection is a connection held from the pool for a snapshot's reads,
// whose last batch ends with its COMMIT (Config.CommitUnknown).
type connection struct {
	conn          *pgxpool.Conn
	commitUnknown []string
}

func (c connection) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, c.conn, steps, c.commitUnknown)
	return err
}

// Begin begins a transaction that lasts until Commit or Rollback, as
// BeginTx does, whose COMMIT and ROLLBACK the provider settles as it settles
// a write's own: past the cancellation of the context each is given, each
// bounded by settle (sqlexec.Settle), so a caller's deadline that ends as
// the COMMIT is sent cannot turn a commit the database applies into
// quarry.ErrCommitUnknown.
func (d DB) Begin(ctx context.Context, op backend.Request, settle time.Duration) (sqlexec.Tx, error) {
	begun, err := d.beginTx(ctx, op, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	begun.settle = settle
	return begun, nil
}

// BeginTx begins a transaction with opts, an isolation level, a read-only
// access mode or a BEGIN of the provider's own (pgx.TxOptions.BeginQuery),
// on a connection it takes (acquire) and holds until Commit or Rollback:
// pgx reads ctx for the wait and the BEGIN alone. A connection whose BEGIN
// failed, or that the observer's panic keeps from the caller, goes back to
// the pool, which discards one still in a transaction. A write in the
// transaction runs under the database's savepoint. The transaction is the
// application's: its COMMIT and ROLLBACK run under the context the
// application gives them.
func (d DB) BeginTx(ctx context.Context, op backend.Request, opts pgx.TxOptions) (sqlexec.Tx, error) {
	begun, err := d.beginTx(ctx, op, opts)
	if err != nil {
		return nil, err
	}
	return begun, nil
}

// beginTx is BeginTx's transaction.
func (d DB) beginTx(ctx context.Context, op backend.Request, opts pgx.TxOptions) (transaction, error) {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return transaction{}, err
	}
	handed := false
	defer func() {
		if !handed {
			conn.Release()
		}
	}()
	var tx pgx.Tx
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var beginErr error
		tx, beginErr = conn.BeginTx(ctx, opts)
		beginErr = classify(beginErr)
		return beginErr
	})
	if err != nil {
		err = backend.StatementFailed("", core.StageBegin, "", err)
		return transaction{}, err
	}
	handed = true
	begun := transaction{tx: tx, conn: conn, savepoint: d.cfg.Savepoint, commitUnknown: d.cfg.CommitUnknown}
	return begun, nil
}

// NewTx is tx, a transaction of the application's own on a provider's
// pool, as a SQL provider's transaction: a write in it runs under cfg's
// savepoint, released once the write succeeds and rolled back to
// otherwise, and its COMMIT's outcome is read as cfg says
// (Config.CommitUnknown). Its connection is the application's to release.
func NewTx(tx pgx.Tx, cfg Config) sqlexec.Tx {
	t := transaction{tx: tx, savepoint: cfg.Savepoint, commitUnknown: cfg.CommitUnknown}
	return t
}

// transaction is a transaction on a provider's pool: one BeginTx began on
// conn, which goes back to the pool once the transaction settles, or the
// application's (NewTx) or a write's own (DB.Transact), whose connection
// is not the transaction's to release (conn nil). A write in it runs
// under savepoint.
type transaction struct {
	tx        pgx.Tx
	conn      *pgxpool.Conn
	savepoint string
	// settle bounds the COMMIT and ROLLBACK of a transaction the provider
	// began (DB.Begin), each run past its caller's cancellation; zero for
	// the application's, settled under the context it gives.
	settle time.Duration
	// commitUnknown is Config.CommitUnknown, which its COMMIT's failure is
	// read by.
	commitUnknown []string
}

func (t transaction) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, t.tx, steps, t.commitUnknown)
	return err
}

// Transact runs apply in the transaction under a savepoint
// (sqlexec.UnderSavepoint), taken by hand rather than through pgx's nested
// Begin, whose failed release can no longer be rolled back. A database that
// aborted the whole transaction (quarry.ErrSerialization on CockroachDB)
// refuses the rollback to the savepoint too, and the error says so: the
// caller's transaction must then be rolled back. It runs apply once,
// whatever the database's retry: the transaction is the caller's.
func (t transaction) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	exec := func(ctx context.Context, statement string) error {
		_, err := t.tx.Exec(ctx, statement)
		return err
	}
	sp := sqlexec.Savepoint{Name: t.savepoint, Exec: exec, Classify: classify, Failed: backend.StatementFailed}
	err := sqlexec.UnderSavepoint(ctx, op, settle, sp, t, apply)
	return err
}

// Snapshot runs read in the transaction when its isolation holds one
// snapshot for its life: REPEATABLE READ or SERIALIZABLE, a CockroachDB
// follower read's included. The check leads read's first batch, so it
// costs no round trip, and refuses a transaction at READ COMMITTED (or
// READ UNCOMMITTED, which PostgreSQL runs as it) with
// quarry.ErrSnapshotIsolation before the batch's other rows reach a sink.
// It runs read once, whatever the database's retry: the transaction is the
// caller's.
func (t transaction) Snapshot(ctx context.Context, op backend.Request, _ time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) error {
	check := []sqlexec.Step{{Name: core.StageSnapshot, SQL: "SELECT current_setting('transaction_isolation')", Read: holdsOneSnapshot}}
	err := sqlexec.ReadBetween(ctx, t, op, check, nil, read)
	return err
}

// holdsOneSnapshot reads the transaction's isolation level and refuses one
// that takes a snapshot per statement.
func holdsOneSnapshot(rows backend.Rows) error {
	var level string
	err := sqlexec.ReadOne(rows, &level)
	if err != nil {
		return err
	}
	switch level {
	case "repeatable read", "serializable":
		return nil
	}
	err = fmt.Errorf("%w (%s)", backend.ErrSnapshotIsolation, strings.ToUpper(level))
	return err
}

// Commit commits the transaction, its failure the COMMIT's cause
// (commitOutcome), and gives back the connection BeginTx took.
func (t transaction) Commit(ctx context.Context) error {
	err := t.settled(ctx, t.tx.Commit)
	t.release()
	err = commitOutcome(err, t.commitUnknown)
	return err
}

func (t transaction) Rollback(ctx context.Context) error {
	err := t.settled(ctx, t.tx.Rollback)
	t.release()
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

// settled runs end, the transaction's COMMIT or ROLLBACK: past ctx's
// cancellation within the settle timeout for a transaction the provider
// began, under ctx for the application's.
func (t transaction) settled(ctx context.Context, end func(context.Context) error) error {
	if t.settle == 0 {
		err := end(ctx)
		return err
	}
	err := sqlexec.Settle(ctx, t.settle, end)
	return err
}

// release gives the connection BeginTx took back to the pool, which
// discards one a failed settle left in the transaction; a second release
// does nothing.
func (t transaction) release() {
	if t.conn != nil {
		t.conn.Release()
	}
}

// commitOutcome is a failed COMMIT's cause, saying whether it may have
// taken: err, marked as classify marks it, or err wrapped with
// quarry.ErrCommitUnknown. The database answers a COMMIT it refuses with an
// ERROR (a deferred constraint, a serialization failure) and rolls the
// transaction back, as it does for the COMMIT of an aborted transaction
// (pgx.ErrTxCommitRollback); pgx reports a COMMIT it never sent as safe to
// retry. Any other failure leaves the outcome unknown: an ERROR whose
// SQLSTATE says so, 40003 (statement_completion_unknown, CockroachDB's
// ambiguous result) on any database or one of unknown on the database that
// names it (Config.CommitUnknown); the connection lost or the settle
// timeout run out while the COMMIT was in flight; or a FATAL that ends the
// session. It is the commit stage's end, so an observer sees the outcome as
// the caller does.
func commitOutcome(err error, unknown []string) error {
	if err == nil {
		return nil
	}
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	refused := answered && pgErr.SeverityUnlocalized == "ERROR" && pgErr.Code != statementCompletionUnknown && !slices.Contains(unknown, pgErr.Code)
	if refused || errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		err = classify(err)
		return err
	}
	err = fmt.Errorf("%w: %w", backend.ErrCommitUnknown, err)
	return err
}

// classify marks err, a statement's failure as pgx reported it, with
// quarry.ErrSerialization when the database aborted the transaction for a
// concurrent one (40001, 40P01). Any other error, nil included, is
// returned as it is. A 40003 is not marked here: before its COMMIT a
// transaction has kept nothing, and the rollback that follows a failed
// statement settles it, so only a COMMIT's 40003 leaves the outcome
// unknown (commitOutcome).
func classify(err error) error {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	if pgErr.Code == serializationFailure || pgErr.Code == deadlockDetected {
		err = fmt.Errorf("%w: %w", backend.ErrSerialization, err)
		return err
	}
	return err
}

// violation is the constraint violation err, a statement's failure,
// reports: its kind, by SQLSTATE, and the constraint the database names,
// which PostgreSQL and CockroachDB both report (the error's constraint
// name field), and no columns. A NOT NULL violation (23502) is none.
func violation(err error) (backend.Violation, bool) {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return backend.Violation{}, false
	}
	var kind core.ConstraintKind
	switch pgErr.Code {
	case uniqueViolation:
		kind = core.ConstraintUnique
	case foreignKeyViolation:
		kind = core.ConstraintReference
	case checkViolation:
		kind = core.ConstraintCheck
	default:
		return backend.Violation{}, false
	}
	v := backend.Violation{Kind: kind, Constraint: pgErr.ConstraintName, Err: err}
	return v, true
}

// batcher sends statement batches: *pgxpool.Conn and pgx.Tx.
type batcher interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// send sends steps in one batch and reads every result through its step,
// stopping at the first that fails, its failure named as the step and
// marked as classify marks it, or a COMMIT's as commitOutcome does, and a
// constraint violation reported as the step's (mark).
// Each step is a stage of op that starts as the batch is sent and ends as
// its result is read; a batch of one step is sent under its stage's
// context, as a statement sent alone is (core.Observer), and a batch of
// several under ctx. A failure ends the
// failed step's stage with its cause and every other stage not yet ended
// with quarry.ErrStageNotRun, its result never read (failedAt). A panic
// leaves the rest of the batch unread and the connection busy; the rest is
// read off it as the panic unwinds (unwind), so it is free for the settle
// that follows.
func send(ctx context.Context, op backend.Request, db batcher, steps []sqlexec.Step, commitUnknown []string) error {
	r := &batchRead{table: op.Table, running: -1}
	if op.Observed() {
		r.spans = make([]backend.StageSpan, len(steps))
	}
	// Registered before anything that can panic: the observer's StageStart,
	// a parameter's driver.Valuer as SendBatch encodes it, a step's read.
	var results pgx.BatchResults
	closed := false
	defer func() {
		if !closed {
			r.unwind(results)
		}
	}()
	sendCtx := ctx
	if r.spans != nil {
		sendCtx = startSpans(ctx, op, steps, r.spans)
	}
	b := &pgx.Batch{}
	for i, step := range steps {
		r.queue(b, i, step)
	}
	results = db.SendBatch(sendCtx, b)
	err := results.Close()
	closed = true
	if err == nil {
		return nil
	}
	// A step's read names its own failure, marked; a failure the batch
	// reports on Close is marked here.
	_, named := errors.AsType[*backend.StatementError](err)
	failed := failedAt(steps, r.done, err)
	if !named {
		err = mark(steps, failed, err, commitUnknown)
	}
	r.endSpans(failed, err, core.ErrStageNotRun)
	if named || failed >= len(steps) {
		return err
	}
	err = backend.StatementFailed(op.Table, steps[failed].Name, steps[failed].Relation, err)
	return err
}

// errUnwinding is what a step's callback returns, at once, as a panic
// unwinds (batchRead.unwind).
var errUnwinding = errors.New("unwinding a panic")

// batchRead is what the callbacks of one batch's steps share as pgx runs
// them, in order, from Close: each callback is allocated with the batch, so
// it holds only this, its index, and its step's fields, not the request.
type batchRead struct {
	// table is the one a step's failure names.
	table string
	// spans are the steps' stages; nil without an observer.
	spans []backend.StageSpan
	// running is the step whose callback last began, the one a panic in a
	// callback ran in; -1 before any began.
	running int
	// done counts the steps read through, so a failure the batch reports on
	// Close, such as an Exec's, names the step it stopped at.
	done int
	// unwinding is set as a panic unwinds: pgx runs the callbacks of the
	// steps left as the batch is closed, and each returns errUnwinding
	// before its read runs or its rows reach a sink.
	unwinding bool
}

// queue queues step i on b, its result read through a callback that ends
// its stage.
func (r *batchRead) queue(b *pgx.Batch, i int, step sqlexec.Step) {
	queued := b.Queue(step.SQL, step.Args...)
	if step.Read == nil {
		changed := step.Changed
		queued.Exec(func(tag pgconn.CommandTag) error {
			if r.unwinding {
				return errUnwinding
			}
			r.running = i
			n := tag.RowsAffected()
			if changed != nil {
				changed(n)
			}
			span := r.span(i)
			span.SetRows(n)
			span.End(nil)
			r.done++
			return nil
		})
		return
	}
	read, name, relation, report := step.Read, step.Name, step.Relation, step.Violation
	queued.Query(func(rs pgx.Rows) error {
		if r.unwinding {
			return errUnwinding
		}
		r.running = i
		span := r.span(i)
		err := read(span.Rows(rows{rs}))
		rs.Close()
		err = classify(errors.Join(err, rs.Err()))
		err = sqlexec.Violated(report, err, violation)
		span.End(err)
		if err != nil {
			err = backend.StatementFailed(r.table, name, relation, err)
			return err
		}
		r.done++
		return nil
	})
}

// span is step i's stage; the zero span without an observer.
func (r *batchRead) span(i int) backend.StageSpan {
	if r.spans == nil {
		return backend.StageSpan{}
	}
	span := r.spans[i]
	return span
}

// unwind closes results as a panic unwinds, so the rest of the batch is
// read off the connection without a read running (unwinding), and ends
// every stage not yet ended: the step the panic ran in with
// quarry.ErrStagePanicked and the later ones with quarry.ErrStageNotRun, or,
// for a panic before any result was read (in the observer as the stages
// started, or in a parameter's driver.Valuer as the batch was sent), every
// stage with quarry.ErrStagePanicked. results is nil when SendBatch itself
// panicked, which leaves the connection busy, so the pool discards it.
func (r *batchRead) unwind(results pgx.BatchResults) {
	r.unwinding = true
	if results != nil {
		_ = results.Close()
	}
	if r.running < 0 {
		r.endSpans(0, core.ErrStagePanicked, core.ErrStagePanicked)
		return
	}
	r.endSpans(r.running, core.ErrStagePanicked, core.ErrStageNotRun)
}

// endSpans ends step failed's stage with err and every other stage with
// others; a stage that has ended reports nothing more
// (backend.StageSpan.End).
func (r *batchRead) endSpans(failed int, err, others error) {
	for i, span := range r.spans {
		end := others
		if i == failed {
			end = err
		}
		span.End(end)
	}
}

// startSpans starts a stage of op for each of steps into spans, as the
// batch holding them is sent, and returns the context the batch is sent
// under: the lone step's stage's, or ctx for several, whose stages overlap.
func startSpans(ctx context.Context, op backend.Request, steps []sqlexec.Step, spans []backend.StageSpan) context.Context {
	sendCtx := ctx
	for i, step := range steps {
		var started context.Context
		started, spans[i] = op.Start(ctx, step.Name, step.Relation, step.Args)
		if len(steps) == 1 {
			sendCtx = started
		}
	}
	return sendCtx
}

// mark marks err, the failure the batch reported on Close at step failed,
// as that step's outcome: a COMMIT the batch sent as commitOutcome says,
// with the database's commitUnknown, so one in flight as the connection was
// lost is quarry.ErrCommitUnknown, and any other step, or a COMMIT pgx
// refused before sending the batch (pgx.ErrPreprocessingBatch), as classify
// does, a constraint violation as the step reports it
// (sqlexec.Step.Violation).
func mark(steps []sqlexec.Step, failed int, err error, commitUnknown []string) error {
	_, unsent := errors.AsType[pgx.ErrPreprocessingBatch](err)
	if failed < len(steps) && steps[failed].Name == core.StageCommit && !unsent {
		err = commitOutcome(err, commitUnknown)
		return err
	}
	err = classify(err)
	if failed < len(steps) {
		err = sqlexec.Violated(steps[failed].Violation, err, violation)
	}
	return err
}

// failedAt is the step a failure the batch reported on Close stopped at:
// the first not read through, but for a statement pgx refused as it
// prepared or encoded the batch, before sending any of it
// (pgx.ErrPreprocessingBatch), the step whose SQL the failure names, the
// first not read through when several steps share it.
func failedAt(steps []sqlexec.Step, done int, err error) int {
	refused, ok := errors.AsType[pgx.ErrPreprocessingBatch](err)
	if !ok {
		return done
	}
	for i := done; i < len(steps); i++ {
		sql := refused.SQL()
		if steps[i].SQL == sql {
			return i
		}
	}
	return done
}

// rows are a statement's rows, which report the columns the database types
// json or jsonb, and those of inText pgx reads as text (readsText), once the
// first row is read.
type rows struct{ pgx.Rows }

func (r rows) Documents(inText []string) []string {
	var names []string
	for _, f := range r.FieldDescriptions() {
		document := f.DataTypeOID == pgtype.JSONOID || f.DataTypeOID == pgtype.JSONBOID
		if document || slices.Contains(inText, f.Name) && r.readsText(f.DataTypeOID) {
			names = append(names, f.Name)
		}
	}
	return names
}

// readsText reports whether pgx reads a value of type oid as its text: a type
// of text, or one the connection does not know, as citext is, and as every
// domain is on CockroachDB, which reports the domain where PostgreSQL reports
// its base type.
func (r rows) readsText(oid uint32) bool {
	registered, known := r.Conn().TypeMap().TypeForOID(oid)
	if !known {
		return true
	}
	_, text := registered.Codec.(pgtype.TextCodec)
	return text
}
