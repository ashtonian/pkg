// Package parsepgx is parse's PostgreSQL provider. New opens a
// parse.Provider over a pgx pool, and every resource built on it
// (parse.NewResource) compiles for filter.PostgresDialect and runs its
// lists, facets, queries and updates on that pool; Tx wraps a transaction
// of the application's own for a resource to run in (parse.Resource.In).
// The statements of one step go to the database in one pgx batch, one
// round trip. Rows scan through the resource's row contract
// (parse.RowScanner), and a column PostgreSQL reports as json or jsonb is
// decoded as a stored document whether or not the resource declares its
// type.
package parsepgx

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/backend"
	"github.com/ashtonian/pkg/parse/internal/sqlexec"
)

// Name is the provider's name in configuration (parse.Provider.Name).
const Name = "postgres"

// savepoint names the savepoint an update takes in a caller's transaction.
const savepoint = "parsepgx_update"

// Option configures New.
type Option func(*config)

type config struct {
	dialect  filter.PostgresDialect
	settle   time.Duration
	observer parse.Observer
}

// Collation is the code-point collation string sorts, keyset seeks and
// string ranges compile under (filter.PostgresDialect.Collation): the
// default, filter.CollationPgCUTF8, needs PostgreSQL 17; filter.CollationC
// serves PostgreSQL 14 to 16. New refuses a collation the server lacks.
func Collation(c filter.PostgresCollation) Option {
	collation := func(cfg *config) { cfg.dialect.Collation = c }
	return collation
}

// ContainmentMaxValues bounds the `$in` sets a jsonb path compares by
// containment (filter.PostgresDialect.ContainmentMaxValues): 0, the
// default, is filter.DefaultContainmentMaxValues, and a negative value
// compares no set by containment.
func ContainmentMaxValues(n int) Option {
	containmentMaxValues := func(cfg *config) { cfg.dialect.ContainmentMaxValues = n }
	return containmentMaxValues
}

// SettleTimeout bounds each statement that settles a transaction past the
// caller's cancellation: an update's COMMIT, ROLLBACK, RELEASE SAVEPOINT
// and ROLLBACK TO SAVEPOINT, and the ROLLBACK of a one-snapshot list that
// failed. It must be positive; the default is parse.DefaultSettleTimeout.
func SettleTimeout(d time.Duration) Option {
	settleTimeout := func(cfg *config) { cfg.settle = d }
	return settleTimeout
}

// Observer reports every stage the provider runs to o: each statement of
// a resource's requests, each that begins or settles a transaction or
// savepoint, and each wait for a pool's connection (parse.StageAcquire)
// (parse.Observer). The statements of one batch are sent together, so
// their stages start together and each ends as its result is read. The
// commit and rollback of a transaction the application began and wrapped
// (Tx) are its own, and not reported. Without it nothing is reported, at
// the cost of one check a stage. A typed nil pointer is an observer, not
// none (parse.Observer).
func Observer(o parse.Observer) Option {
	observer := func(cfg *config) { cfg.observer = o }
	return observer
}

// New opens the PostgreSQL provider over pool: it checks under ctx that the
// server has the provider's collation, so no string comparison meets one it
// lacks. pool is the application's, and stays open and owned by it; the
// provider runs every resource's statements on it.
func New(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (*parse.Provider, error) {
	if pool == nil {
		err := errors.New("parsepgx: nil pool")
		return nil, err
	}
	cfg := config{settle: parse.DefaultSettleTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.settle <= 0 {
		err := fmt.Errorf("parsepgx: settle timeout %s: must be positive", cfg.settle)
		return nil, err
	}
	err := checkCollation(ctx, pool, cfg.dialect.Collation)
	if err != nil {
		return nil, err
	}
	p := parse.NewProvider(sqlexec.Provider(Name, cfg.dialect, database{pool: pool}, cfg.settle, cfg.observer))
	return p, nil
}

// checkCollation refuses a collation the database cannot compare its
// strings under, by comparing two strings under it as the plans' SQL does:
// pg_c_utf8 is missing before PostgreSQL 17 and in a database not encoded
// UTF8 (undefined_object, 42704).
func checkCollation(ctx context.Context, pool *pgxpool.Pool, c filter.PostgresCollation) error {
	switch c {
	case filter.CollationPgCUTF8, filter.CollationC:
	default:
		err := fmt.Errorf("parsepgx: collation %d: no such collation", c)
		return err
	}
	const undefinedObject = "42704"
	var ok bool
	err := pool.QueryRow(ctx, "SELECT 'a' COLLATE "+c.String()+" < 'b'").Scan(&ok)
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	if answered && pgErr.Code == undefinedObject {
		err = fmt.Errorf("parsepgx: collation %s: %s; on PostgreSQL 14 to 16 open the provider with Collation(filter.CollationC)", c, pgErr.Message)
		return err
	}
	if err != nil {
		err = fmt.Errorf("parsepgx: checking collation %s: %w", c, err)
		return err
	}
	return nil
}

// Tx is tx, a transaction the application began on the provider's pool, as
// one a resource runs in (parse.Resource.In), so that the application's
// statements and parse's commit together. An update in it runs under a
// savepoint. Commit or roll back tx itself, or through the returned Tx.
func Tx(tx pgx.Tx) *parse.Tx {
	joinable := sqlexec.NewTx(transaction{tx: tx}, filter.PostgresDialect{}, parse.DefaultSettleTimeout)
	wrapped := parse.NewTx(backend.Transaction{Provider: Name, Tx: joinable})
	return wrapped
}

// database is the provider's pool. A request takes one of its connections
// as its acquire stage (acquire), the one stage the wait for a connection
// is in, so pool saturation has one name: a request outside a transaction
// for each batch it sends, an update or a one-snapshot list for its
// transaction, Begin for the transaction it begins.
type database struct {
	pool *pgxpool.Pool
}

// acquire takes one of the pool's connections under ctx as op's acquire
// stage, its failure named so; the caller releases it. One the observer's
// panic keeps from the caller goes back as the panic unwinds.
func (d database) acquire(ctx context.Context, op backend.Request) (*pgxpool.Conn, error) {
	if !op.Observed() {
		conn, err := d.pool.Acquire(ctx)
		err = parse.StatementFailed(op.Table, core.StageAcquire, "", err)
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
		err = parse.StatementFailed(op.Table, core.StageAcquire, "", err)
		return nil, err
	}
	handed = true
	return conn, nil
}

func (d database) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return err
	}
	defer conn.Release()
	err = send(ctx, op, conn, steps)
	return err
}

// Transact runs apply in a transaction of its own on a connection it takes
// (acquire), settled only once apply has returned, every row read and
// scanned: an error means nothing apply wrote is kept, but for
// parse.ErrCommitUnknown (commitOutcome). Once apply succeeds the update
// is finished whatever ctx does since, so a reported error never hides an
// applied update; each settling statement therefore runs under its own
// settle context (sqlexec.Settle), as pgx sends nothing on a done context.
// A panic, in apply or in the observer at any stage, rolls the
// transaction back on its way out, and a connection still in it (a
// rollback that failed) goes back to the pool, which discards it, so no
// transaction stays open.
func (d database) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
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
		var err error
		tx, err = conn.Begin(ctx)
		return err
	})
	if err != nil {
		err = parse.StatementFailed(op.Table, core.StageBegin, "", err)
		return err
	}
	err = apply(transaction{tx: tx}, op)
	if err != nil {
		// A transaction pgx already closed (its connection lost) kept
		// nothing to roll back.
		undone := op.Settle(ctx, core.StageRollback, rollback, rollback)
		if !errors.Is(undone, pgx.ErrTxClosed) {
			err = errors.Join(err, parse.StatementFailed(op.Table, core.StageRollback, "", undone))
		}
		return err
	}
	commit := func(ctx context.Context) error {
		settled = true
		commitOutcomeErr := commitOutcome(sqlexec.Settle(ctx, settle, tx.Commit))
		return commitOutcomeErr
	}
	err = parse.StatementFailed(op.Table, core.StageCommit, "", op.Settle(ctx, core.StageCommit, commit, rollback))
	return err
}

// beginSnapshot begins the transaction a list that asks for one snapshot
// reads in on a pool: REPEATABLE READ takes its snapshot at the first
// statement after BEGIN and keeps it to the end, and READ ONLY refuses any
// write.
const beginSnapshot = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY"

// Snapshot runs read on one of the pool's connections in a REPEATABLE READ
// READ ONLY transaction: its BEGIN leads read's first batch and its COMMIT
// ends the last, so the snapshot takes no round trip of its own. A failure
// that leaves the transaction open — a statement PostgreSQL refused, which
// aborts it and skips the batch's COMMIT; a scan or a panic before the last
// batch — is rolled back under the settle timeout, so the connection goes
// back to the pool idle; one whose rollback is unconfirmed is still in the
// transaction, and the pool discards it, as it does one a panic of the
// observer kept the rollback from. A connection through PgBouncer in
// statement pooling mode is refused before anything is sent
// (statementPooled). The connection is taken before the first batch, as
// the list's acquire stage (acquire), and its BEGIN is a stage of that
// batch.
func (d database) Snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(sqlexec.Sender, backend.Request) ([]sqlexec.Step, error)) (err error) {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return err
	}
	defer conn.Release()
	pgConn := conn.Conn().PgConn()
	if statementPooled(pgConn) {
		unsupported := &parse.UnsupportedError{Provider: Name, Capability: "one snapshot (parse.OneSnapshot) behind PgBouncer in statement pooling mode"}
		err = fmt.Errorf("parse: %s: %w", op.Table, unsupported)
		return err
	}
	defer func() {
		err = errors.Join(err, endSnapshot(ctx, op, settle, conn.Conn()))
	}()
	begin := []sqlexec.Step{{Name: core.StageBegin, SQL: beginSnapshot}}
	commit := []sqlexec.Step{{Name: core.StageCommit, SQL: "COMMIT"}}
	err = sqlexec.ReadBetween(ctx, connection{conn: conn}, op, begin, commit, read)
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
	err := parse.StatementFailed(op.Table, core.StageRollback, "", op.Settle(ctx, core.StageRollback, rollback, rollback))
	return err
}

// connection is a connection held from the pool for a snapshot's reads.
type connection struct {
	conn *pgxpool.Conn
}

func (c connection) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, c.conn, steps)
	return err
}

// Begin begins a transaction that lasts until Commit or Rollback, on a
// connection it takes (acquire) and holds until then: pgx reads ctx for the
// wait and the BEGIN alone. A connection whose BEGIN failed, or that the
// observer's panic keeps from the caller, goes back to the pool, which
// discards one still in a transaction.
func (d database) Begin(ctx context.Context, op backend.Request) (sqlexec.Tx, error) {
	conn, err := d.acquire(ctx, op)
	if err != nil {
		return nil, err
	}
	handed := false
	defer func() {
		if !handed {
			conn.Release()
		}
	}()
	var tx pgx.Tx
	err = op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		tx, err = conn.Begin(ctx)
		return err
	})
	if err != nil {
		err = parse.StatementFailed("", core.StageBegin, "", err)
		return nil, err
	}
	handed = true
	begun := transaction{tx: tx, conn: conn}
	return begun, nil
}

// transaction is a transaction on the provider's pool: one Begin began on
// conn, which goes back to the pool once the transaction settles, or the
// application's (Tx) or an update's own (database.Transact), whose
// connection is not the transaction's to release (conn nil).
type transaction struct {
	tx   pgx.Tx
	conn *pgxpool.Conn
}

func (t transaction) Send(ctx context.Context, op backend.Request, steps ...sqlexec.Step) error {
	err := send(ctx, op, t.tx, steps)
	return err
}

// Transact runs apply in the transaction after a savepoint, released once
// apply succeeds and rolled back to otherwise, or as a panic in apply
// unwinds. The savepoint is taken by hand rather than through pgx's nested
// Begin, whose failed release can no longer be rolled back.
func (t transaction) Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(sqlexec.Conn, backend.Request) error) error {
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		_, err := t.tx.Exec(ctx, "SAVEPOINT "+savepoint)
		return err
	})
	if err != nil {
		err = parse.StatementFailed(op.Table, core.StageSavepoint, "", err)
		return err
	}
	returned := false
	defer func() {
		if !returned {
			// The panic goes on to the caller; the undo's error has nowhere
			// to go.
			_ = t.undoSavepoint(ctx, op, settle)
		}
	}()
	err = apply(t, op)
	returned = true
	if err != nil {
		err = errors.Join(err, t.undoSavepoint(ctx, op, settle))
		return err
	}
	err = op.Run(ctx, core.StageReleaseSavepoint, func(ctx context.Context) error {
		settleExecErr := t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
		return settleExecErr
	})
	if err != nil {
		err = errors.Join(parse.StatementFailed(op.Table, core.StageReleaseSavepoint, "", err), t.undoSavepoint(ctx, op, settle))
		return err
	}
	return nil
}

// Snapshot runs read in the transaction when its isolation holds one
// snapshot for its life: REPEATABLE READ or SERIALIZABLE. The check leads
// read's first batch, so it costs no round trip, and refuses a transaction
// at READ COMMITTED (or READ UNCOMMITTED, which PostgreSQL runs as it) with
// parse.ErrSnapshotIsolation before the batch's other rows reach a sink.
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
	err = fmt.Errorf("%w (%s)", parse.ErrSnapshotIsolation, strings.ToUpper(level))
	return err
}

// Commit commits the transaction, its failure the COMMIT's cause
// (commitOutcome), and gives back the connection Begin took.
func (t transaction) Commit(ctx context.Context) error {
	err := t.tx.Commit(ctx)
	t.release()
	err = commitOutcome(err)
	return err
}

func (t transaction) Rollback(ctx context.Context) error {
	err := t.tx.Rollback(ctx)
	t.release()
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return err
}

// release gives the connection Begin took back to the pool, which discards
// one a failed settle left in the transaction; a second release does
// nothing.
func (t transaction) release() {
	if t.conn != nil {
		t.conn.Release()
	}
}

// undoSavepoint rolls the transaction back to the update's savepoint and
// releases it, so the transaction keeps nothing the update wrote and stays
// usable, a failed statement's abort included: together op's rollback to
// savepoint stage.
func (t transaction) undoSavepoint(ctx context.Context, op backend.Request, settle time.Duration) error {
	err := op.Run(ctx, core.StageRollbackToSavepoint, func(ctx context.Context) error {
		rollback := t.settleExec(ctx, settle, "ROLLBACK TO SAVEPOINT "+savepoint)
		release := t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
		err := errors.Join(rollback, release)
		return err
	})
	err = parse.StatementFailed(op.Table, core.StageRollbackToSavepoint, "", err)
	return err
}

// settleExec runs statement, one that settles the update, on the
// transaction under a settle context of its own.
func (t transaction) settleExec(ctx context.Context, settle time.Duration, statement string) error {
	err := sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
		_, err := t.tx.Exec(ctx, statement)
		return err
	})
	return err
}

// commitOutcome is a failed COMMIT's cause, saying whether it may have
// taken: err, or err wrapped with parse.ErrCommitUnknown. PostgreSQL
// answers a COMMIT it refuses with an ERROR (a deferred constraint, a
// serialization failure) and rolls the transaction back, as it does for the
// COMMIT of an aborted transaction (pgx.ErrTxCommitRollback); pgx reports a
// COMMIT it never sent as safe to retry. Any other failure — the connection
// lost or the settle timeout run out while the COMMIT was in flight, or a
// FATAL that ends the session — leaves the outcome unknown. It is the
// commit stage's end, so an observer sees the outcome as the caller does.
func commitOutcome(err error) error {
	if err == nil {
		return nil
	}
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	refused := answered && pgErr.SeverityUnlocalized == "ERROR"
	if refused || errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return err
	}
	err = fmt.Errorf("%w: %w", parse.ErrCommitUnknown, err)
	return err
}

// batcher sends statement batches: *pgxpool.Conn and pgx.Tx.
type batcher interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// send sends steps in one batch and reads every result through its step,
// stopping at the first that fails, its failure named as the step. Each
// step is a stage of op that starts as the batch is sent and ends as its
// result is read; a batch of one step is sent under its stage's context, as
// a statement sent alone is (core.Observer), and a batch of several under
// ctx. A failure ends the failed step's stage with its cause and every
// other stage not yet ended with parse.ErrStageNotRun, its result never
// read (failedAt). A panic leaves the rest of the batch unread and the
// connection busy; the rest is read off it as the panic unwinds (unwind),
// so it is free for the settle that follows.
func send(ctx context.Context, op backend.Request, db batcher, steps []sqlexec.Step) error {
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
	failed := failedAt(steps, r.done, err)
	r.endSpans(failed, err, parse.ErrStageNotRun)
	_, named := errors.AsType[*parse.StatementError](err)
	if named || failed >= len(steps) {
		return err
	}
	err = parse.StatementFailed(op.Table, steps[failed].Name, steps[failed].Relation, err)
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
	read, name, relation := step.Read, step.Name, step.Relation
	queued.Query(func(rs pgx.Rows) error {
		if r.unwinding {
			return errUnwinding
		}
		r.running = i
		span := r.span(i)
		err := read(span.Rows(rows{rs}))
		rs.Close()
		err = errors.Join(err, rs.Err())
		span.End(err)
		if err != nil {
			err = parse.StatementFailed(r.table, name, relation, err)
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
// parse.ErrStagePanicked and the later ones with parse.ErrStageNotRun, or,
// for a panic before any result was read (in the observer as the stages
// started, or in a parameter's driver.Valuer as the batch was sent), every
// stage with parse.ErrStagePanicked. results is nil when SendBatch itself
// panicked, which leaves the connection busy, so the pool discards it.
func (r *batchRead) unwind(results pgx.BatchResults) {
	r.unwinding = true
	if results != nil {
		_ = results.Close()
	}
	if r.running < 0 {
		r.endSpans(0, parse.ErrStagePanicked, parse.ErrStagePanicked)
		return
	}
	r.endSpans(r.running, parse.ErrStagePanicked, parse.ErrStageNotRun)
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

// rows are a statement's rows, which report the columns PostgreSQL types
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
