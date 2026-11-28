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
	dialect filter.PostgresDialect
	settle  time.Duration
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

// SettleTimeout bounds each statement that settles an update's
// transaction: COMMIT, ROLLBACK, RELEASE SAVEPOINT and ROLLBACK TO
// SAVEPOINT; and the ROLLBACK of a one-snapshot list's that failed. It must
// be positive; the default is parse.DefaultSettleTimeout.
func SettleTimeout(d time.Duration) Option {
	return func(cfg *config) { cfg.settle = d }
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
	p := parse.NewProvider(sqlexec.Provider(Name, cfg.dialect, database{pool: pool}, cfg.settle))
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

func (d database) Send(ctx context.Context, table string, steps ...sqlexec.Step) error {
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
func (d database) Transact(ctx context.Context, table string, settle time.Duration, apply func(sqlexec.Conn) error) error {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return parse.StatementFailed(table, "begin", err)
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
	err = apply(transaction{tx: tx})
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
// (statementPooled).
func (d database) Snapshot(ctx context.Context, table string, settle time.Duration, read func(sqlexec.Sender) ([]sqlexec.Step, error)) (err error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return parse.StatementFailed(table, "begin", err)
	}
	if statementPooled(conn.Conn().PgConn()) {
		conn.Release()
		unsupported := &parse.UnsupportedError{Provider: Name, Capability: "one snapshot (parse.OneSnapshot) behind PgBouncer in statement pooling mode"}
		return fmt.Errorf("parse: %s: %w", table, unsupported)
	}
	defer func() {
		err = errors.Join(err, endSnapshot(ctx, table, settle, conn.Conn()))
		conn.Release()
	}()
	begin := []sqlexec.Step{{Name: "begin", SQL: beginSnapshot}}
	commit := []sqlexec.Step{{Name: "commit", SQL: "COMMIT"}}
	return sqlexec.ReadBetween(ctx, connection{conn: conn}, table, begin, commit, read)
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
// open on conn. A connection pgx closed, as a cancellation mid-statement
// closes one, holds no transaction, and the pool discards it.
func endSnapshot(ctx context.Context, table string, settle time.Duration, conn *pgx.Conn) error {
	if conn.IsClosed() || conn.PgConn().TxStatus() == 'I' {
		return nil
	}
	return parse.StatementFailed(table, "rollback", sqlexec.Settle(ctx, settle, func(ctx context.Context) error {
		_, err := conn.Exec(ctx, "ROLLBACK")
		return err
	}))
}

// connection is a connection held from the pool for a snapshot's reads.
type connection struct {
	conn *pgxpool.Conn
}

func (c connection) Send(ctx context.Context, table string, steps ...sqlexec.Step) error {
	return send(ctx, table, c.conn, steps)
}

// Begin begins a transaction that lasts until Commit or Rollback: pgx reads
// ctx for the BEGIN alone.
func (d database) Begin(ctx context.Context) (sqlexec.Tx, error) {
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		return nil, parse.StatementFailed("", "begin", err)
	}
	begun := transaction{tx: tx}
	return begun, nil
}

// transaction is a transaction on the provider's pool.
type transaction struct {
	tx pgx.Tx
}

func (t transaction) Send(ctx context.Context, table string, steps ...sqlexec.Step) error {
	return send(ctx, table, t.tx, steps)
}

// Transact runs apply in the transaction after a savepoint, released once
// apply succeeds and rolled back to otherwise, or as a panic in apply
// unwinds. The savepoint is taken by hand rather than through pgx's nested
// Begin, whose failed release can no longer be rolled back.
func (t transaction) Transact(ctx context.Context, table string, settle time.Duration, apply func(sqlexec.Conn) error) error {
	_, err := t.tx.Exec(ctx, "SAVEPOINT "+savepoint)
	if err != nil {
		return parse.StatementFailed(table, "savepoint", err)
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
	err = t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
	if err != nil {
		return errors.Join(parse.StatementFailed(table, "release savepoint", err), t.undoSavepoint(ctx, table, settle))
	}
	return nil
}

// Snapshot runs read in the transaction when its isolation holds one
// snapshot for its life: REPEATABLE READ or SERIALIZABLE. The check leads
// read's first batch, so it costs no round trip, and refuses a transaction
// at READ COMMITTED (or READ UNCOMMITTED, which PostgreSQL runs as it) with
// parse.ErrSnapshotIsolation before the batch's other rows reach a sink.
func (t transaction) Snapshot(ctx context.Context, table string, _ time.Duration, read func(sqlexec.Sender) ([]sqlexec.Step, error)) error {
	check := []sqlexec.Step{{Name: "snapshot", SQL: "SELECT current_setting('transaction_isolation')", Read: holdsOneSnapshot}}
	return sqlexec.ReadBetween(ctx, t, table, check, nil, read)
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
	return parse.StatementFailed("", "rollback", err)
}

// undoSavepoint rolls the transaction back to the update's savepoint and
// releases it, so the transaction keeps nothing the update wrote and stays
// usable, a failed statement's abort included.
func (t transaction) undoSavepoint(ctx context.Context, table string, settle time.Duration) error {
	rollback := t.settleExec(ctx, settle, "ROLLBACK TO SAVEPOINT "+savepoint)
	release := t.settleExec(ctx, settle, "RELEASE SAVEPOINT "+savepoint)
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
		return parse.StatementFailed(table, "commit", err)
	}
	return parse.StatementFailed(table, "commit", fmt.Errorf("%w: %w", parse.ErrCommitUnknown, err))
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
				return parse.StatementFailed(table, step.Name, err)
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
	return parse.StatementFailed(table, steps[done].Name, err)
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
