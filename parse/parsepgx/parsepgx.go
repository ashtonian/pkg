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
	return func(cfg *config) { cfg.dialect.Collation = c }
}

// ContainmentMaxValues bounds the `$in` sets a jsonb path compares by
// containment (filter.PostgresDialect.ContainmentMaxValues): 0, the
// default, is filter.DefaultContainmentMaxValues, and a negative value
// compares no set by containment.
func ContainmentMaxValues(n int) Option {
	return func(cfg *config) { cfg.dialect.ContainmentMaxValues = n }
}

// SettleTimeout bounds each statement that settles a transaction past the
// caller's cancellation: an update's COMMIT, ROLLBACK, RELEASE SAVEPOINT
// and ROLLBACK TO SAVEPOINT, and the ROLLBACK of a one-snapshot list that
// failed. It must be positive; the default is parse.DefaultSettleTimeout.
func SettleTimeout(d time.Duration) Option {
	return func(cfg *config) { cfg.settle = d }
}

// Observer reports every stage the provider runs to o: each statement of
// a resource's requests, and each that begins or settles a transaction or
// savepoint (parse.Observer). The statements of one batch are sent
// together, so their stages start together and each ends as its result is
// read. The commit and rollback of a transaction the application began
// and wrapped (Tx) are its own, and not reported. Without it nothing is
// reported, at the cost of one check a stage.
func Observer(o parse.Observer) Option {
	return func(cfg *config) { cfg.observer = o }
}

// New opens the PostgreSQL provider over pool: it checks under ctx that the
// server has the provider's collation, so no string comparison meets one it
// lacks. pool is the application's, and stays open and owned by it; the
// provider runs every resource's statements on it.
func New(ctx context.Context, pool *pgxpool.Pool, opts ...Option) (*parse.Provider, error) {
	if pool == nil {
		return nil, errors.New("parsepgx: nil pool")
	}
	cfg := config{settle: parse.DefaultSettleTimeout}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.settle <= 0 {
		return nil, fmt.Errorf("parsepgx: settle timeout %s: must be positive", cfg.settle)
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
		return fmt.Errorf("parsepgx: collation %d: no such collation", c)
	}
	const undefinedObject = "42704"
	var ok bool
	err := pool.QueryRow(ctx, "SELECT 'a' COLLATE "+c.String()+" < 'b'").Scan(&ok)
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	if answered && pgErr.Code == undefinedObject {
		return fmt.Errorf("parsepgx: collation %s: %s; on PostgreSQL 14 to 16 open the provider with Collation(filter.CollationC)", c, pgErr.Message)
	}
	if err != nil {
		return fmt.Errorf("parsepgx: checking collation %s: %w", c, err)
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

// database is the provider's pool.
type database struct {
	pool *pgxpool.Pool
}

func (d database) Send(ctx context.Context, op backend.Operation, steps ...sqlexec.Step) error {
	return send(ctx, op, d.pool, steps)
}

// Transact runs apply in a transaction of its own, settled only once apply
// has returned, every row read and scanned: an error means nothing apply
// wrote is kept, but for parse.ErrCommitUnknown (commitFailed). Once apply
// succeeds the update is finished whatever ctx does since, so a reported
// error never hides an applied update; each settling statement therefore
// runs under its own settle context (sqlexec.Settle), as pgx sends nothing
// on a done context. A panic in apply settles as an error does on its way
// out, so no transaction stays open on the connection.
func (d database) Transact(ctx context.Context, op backend.Operation, settle time.Duration, apply func(sqlexec.Conn, backend.Operation) error) error {
	var tx pgx.Tx
	err := op.Run(ctx, core.StageBegin, func(ctx context.Context) error {
		var err error
		tx, err = d.pool.Begin(ctx)
		return err
	})
	if err != nil {
		return parse.StatementFailed(op.Table, core.StageBegin, "", err)
	}
	settleTx := func(name core.StageName, end func(context.Context) error) error {
		return op.Run(ctx, name, func(ctx context.Context) error { return sqlexec.Settle(ctx, settle, end) })
	}
	returned := false
	defer func() {
		if !returned {
			// The panic goes on to the caller, so the rollback's error has
			// nowhere to go; a rollback that fails closes the connection,
			// and the server rolls back with it.
			_ = settleTx(core.StageRollback, tx.Rollback)
		}
	}()
	err = apply(transaction{tx: tx}, op)
	returned = true
	if err != nil {
		// A transaction pgx already closed (its connection lost) kept
		// nothing to roll back.
		rollback := settleTx(core.StageRollback, tx.Rollback)
		if !errors.Is(rollback, pgx.ErrTxClosed) {
			err = errors.Join(err, parse.StatementFailed(op.Table, core.StageRollback, "", rollback))
		}
		return err
	}
	return commitFailed(op.Table, settleTx(core.StageCommit, tx.Commit))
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
// transaction, and the pool discards it. A connection through PgBouncer in
// statement pooling mode is refused before anything is sent
// (statementPooled). The connection is taken before the first batch, whose
// BEGIN is a stage of it, so the wait for it is in no stage; a failure to
// take one is a begin stage's.
func (d database) Snapshot(ctx context.Context, op backend.Operation, settle time.Duration, read func(sqlexec.Sender, backend.Operation) ([]sqlexec.Step, error)) (err error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		_ = op.Run(ctx, core.StageBegin, func(context.Context) error { return err })
		return parse.StatementFailed(op.Table, core.StageBegin, "", err)
	}
	if statementPooled(conn.Conn().PgConn()) {
		conn.Release()
		unsupported := &parse.UnsupportedError{Provider: Name, Capability: "one snapshot (parse.OneSnapshot) behind PgBouncer in statement pooling mode"}
		return fmt.Errorf("parse: %s: %w", op.Table, unsupported)
	}
	defer func() {
		err = errors.Join(err, endSnapshot(ctx, op, settle, conn.Conn()))
		conn.Release()
	}()
	begin := []sqlexec.Step{{Name: core.StageBegin, SQL: beginSnapshot}}
	commit := []sqlexec.Step{{Name: core.StageCommit, SQL: "COMMIT"}}
	return sqlexec.ReadBetween(ctx, connection{conn: conn}, op, begin, commit, read)
}

// statementPooled reports whether conn reaches the server through PgBouncer
// in statement pooling mode, as PgBouncer 1.26 and later report at login.
// PgBouncer holds a transaction there only until the end of the batch that
// began it: a one-snapshot list of one batch would run and one of two be
// refused at its first, so both are refused up front. An older PgBouncer
// reports no mode, and refuses only the second kind.
func statementPooled(conn *pgconn.PgConn) bool {
	return conn.ParameterStatus("pgbouncer.pool_mode") == "statement"
}

// endSnapshot rolls back the snapshot's transaction where a failure left it
// open on conn, as op's rollback stage. A connection pgx closed, as a
// cancellation mid-statement closes one, holds no transaction, and the
// pool discards it.
func endSnapshot(ctx context.Context, op backend.Operation, settle time.Duration, conn *pgx.Conn) error {
	if conn.IsClosed() || conn.PgConn().TxStatus() == 'I' {
		return nil
	}
	err := op.Run(ctx, core.StageRollback, func(ctx context.Context) error {
		return sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
			_, err := conn.Exec(ctx, "ROLLBACK")
			return err
		})
	})
	return parse.StatementFailed(op.Table, core.StageRollback, "", err)
}

// connection is a connection held from the pool for a snapshot's reads.
type connection struct {
	conn *pgxpool.Conn
}

func (c connection) Send(ctx context.Context, op backend.Operation, steps ...sqlexec.Step) error {
	return send(ctx, op, c.conn, steps)
}

// Begin begins a transaction that lasts until Commit or Rollback: pgx reads
// ctx for the BEGIN alone.
func (d database) Begin(ctx context.Context) (sqlexec.Tx, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, parse.StatementFailed("", core.StageBegin, "", err)
	}
	begun := transaction{tx: tx}
	return begun, nil
}

// transaction is a transaction on the provider's pool.
type transaction struct {
	tx pgx.Tx
}

func (t transaction) Send(ctx context.Context, op backend.Operation, steps ...sqlexec.Step) error {
	return send(ctx, op, t.tx, steps)
}

// Transact runs apply in the transaction after a savepoint, released once
// apply succeeds and rolled back to otherwise, or as a panic in apply
// unwinds. The savepoint is taken by hand rather than through pgx's nested
// Begin, whose failed release can no longer be rolled back.
func (t transaction) Transact(ctx context.Context, op backend.Operation, settle time.Duration, apply func(sqlexec.Conn, backend.Operation) error) error {
	err := op.Run(ctx, core.StageSavepoint, func(ctx context.Context) error {
		_, err := t.tx.Exec(ctx, "SAVEPOINT "+savepoint)
		return err
	})
	if err != nil {
		return parse.StatementFailed(op.Table, core.StageSavepoint, "", err)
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
		return errors.Join(err, t.undoSavepoint(ctx, op, settle))
	}
	err = op.Run(ctx, core.StageReleaseSavepoint, func(ctx context.Context) error {
		return t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
	})
	if err != nil {
		return errors.Join(parse.StatementFailed(op.Table, core.StageReleaseSavepoint, "", err), t.undoSavepoint(ctx, op, settle))
	}
	return nil
}

// Snapshot runs read in the transaction when its isolation holds one
// snapshot for its life: REPEATABLE READ or SERIALIZABLE. The check leads
// read's first batch, so it costs no round trip, and refuses a transaction
// at READ COMMITTED (or READ UNCOMMITTED, which PostgreSQL runs as it) with
// parse.ErrSnapshotIsolation before the batch's other rows reach a sink.
func (t transaction) Snapshot(ctx context.Context, op backend.Operation, _ time.Duration, read func(sqlexec.Sender, backend.Operation) ([]sqlexec.Step, error)) error {
	check := []sqlexec.Step{{Name: core.StageSnapshot, SQL: "SELECT current_setting('transaction_isolation')", Read: holdsOneSnapshot}}
	return sqlexec.ReadBetween(ctx, t, op, check, nil, read)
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
	return fmt.Errorf("%w (%s)", parse.ErrSnapshotIsolation, strings.ToUpper(level))
}

func (t transaction) Commit(ctx context.Context) error {
	return commitFailed("", t.tx.Commit(ctx))
}

func (t transaction) Rollback(ctx context.Context) error {
	err := t.tx.Rollback(ctx)
	if errors.Is(err, pgx.ErrTxClosed) {
		return nil
	}
	return parse.StatementFailed("", core.StageRollback, "", err)
}

// undoSavepoint rolls the transaction back to the update's savepoint and
// releases it, so the transaction keeps nothing the update wrote and stays
// usable, a failed statement's abort included: together op's rollback to
// savepoint stage.
func (t transaction) undoSavepoint(ctx context.Context, op backend.Operation, settle time.Duration) error {
	err := op.Run(ctx, core.StageRollbackToSavepoint, func(ctx context.Context) error {
		rollback := t.settleExec(ctx, settle, "ROLLBACK TO SAVEPOINT "+savepoint)
		release := t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
		return errors.Join(rollback, release)
	})
	return parse.StatementFailed(op.Table, core.StageRollbackToSavepoint, "", err)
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
// PostgreSQL answers a COMMIT it refuses with an ERROR (a deferred
// constraint, a serialization failure) and rolls the transaction back, as it
// does for the COMMIT of an aborted transaction (pgx.ErrTxCommitRollback);
// pgx reports a COMMIT it never sent as safe to retry. Any other failure —
// the connection lost or the settle timeout run out while the COMMIT was in
// flight, or a FATAL that ends the session — leaves the outcome unknown.
// table names the update whose transaction it commits ("" for a Tx).
func commitFailed(table string, err error) error {
	if err == nil {
		return nil
	}
	pgErr, answered := errors.AsType[*pgconn.PgError](err)
	refused := answered && pgErr.SeverityUnlocalized == "ERROR"
	if refused || errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return parse.StatementFailed(table, core.StageCommit, "", err)
	}
	return parse.StatementFailed(table, core.StageCommit, "", fmt.Errorf("%w: %w", parse.ErrCommitUnknown, err))
}

// batcher sends statement batches: *pgxpool.Pool and pgx.Tx.
type batcher interface {
	SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
}

// send sends steps in one batch and reads every result through its step,
// stopping at the first that fails, its failure named as the step. Each
// step is a stage of op that starts as the batch is sent and ends as its
// result is read; a failure ends the failed step's stage with it and the
// later steps' with parse.ErrStageNotRun, their results never read. A step
// that panics leaves the rest of the batch unread and the connection busy
// (and a pool's connection unreleased); reading the rest as the panic
// unwinds frees it for the settle that follows, and every stage not ended
// ends with parse.ErrStagePanicked.
func send(ctx context.Context, op backend.Operation, db batcher, steps []sqlexec.Step) error {
	b := &pgx.Batch{}
	// done counts the steps read through, so a failure the batch reports on
	// Close, such as an Exec's, names the step it stopped at.
	done := 0
	spans := startSpans(ctx, op, steps)
	// Each callback is allocated with the batch, so it holds only what it
	// reads: the table its failure names, not the operation, and its step's
	// fields, not the step.
	table := op.Table
	for i, step := range steps {
		queued := b.Queue(step.SQL, step.Args...)
		var span backend.StageSpan
		if spans != nil {
			span = spans[i]
		}
		if step.Read == nil {
			changed := step.Changed
			queued.Exec(func(tag pgconn.CommandTag) error {
				n := tag.RowsAffected()
				if changed != nil {
					changed(n)
				}
				span.Changed(n)
				span.End(nil)
				done++
				return nil
			})
			continue
		}
		read, name, relation := step.Read, step.Name, step.Relation
		queued.Query(func(rs pgx.Rows) error {
			err := read(span.Rows(rows{rs}))
			rs.Close()
			err = errors.Join(err, rs.Err())
			span.End(err)
			if err != nil {
				return parse.StatementFailed(table, name, relation, err)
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
			endSpans(spans, done, parse.ErrStagePanicked, parse.ErrStagePanicked)
		}
	}()
	err := results.Close()
	closed = true
	if err == nil {
		return nil
	}
	endSpans(spans, done, err, parse.ErrStageNotRun)
	_, named := errors.AsType[*parse.StatementError](err)
	if named || done >= len(steps) {
		return err
	}
	return parse.StatementFailed(op.Table, steps[done].Name, steps[done].Relation, err)
}

// startSpans starts a stage of op for each of steps, as the batch holding
// them is sent; nil without an observer.
func startSpans(ctx context.Context, op backend.Operation, steps []sqlexec.Step) []backend.StageSpan {
	if !op.Observed() {
		return nil
	}
	spans := make([]backend.StageSpan, len(steps))
	for i, step := range steps {
		_, spans[i] = op.Start(ctx, step.Name, step.Relation, step.Args)
	}
	return spans
}

// endSpans ends the stages from step failed on: failed's with err and
// every later one's with later. A stage its callback ended reports
// nothing more (backend.StageSpan.End).
func endSpans(spans []backend.StageSpan, failed int, err, later error) {
	for i := failed; i < len(spans); i++ {
		end := later
		if i == failed {
			end = err
		}
		spans[i].End(end)
	}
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
