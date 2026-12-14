package sqlexec

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// Step is one statement a provider sends, a stage of the request Send
// was given (backend.Request.Start): page, count, facets, include,
// expand, query, current, conflict, lock, owner, relations, reread, insert
// or delete, or a snapshot's begin, snapshot (its transaction's check) or
// commit. The provider reports a failed step as
// backend.StatementFailed(op.Table, step.Name, step.Relation, err), err
// reported as step's Violation reports it where the provider finds a
// constraint violation in it (Violated).
type Step struct {
	Name core.StageName
	// Relation is the relation an include or an expansion reads; empty for
	// any other step.
	Relation string
	SQL      string
	Args     []any
	// Read reads the statement's rows; the provider closes them after. A
	// statement without Read is run for the rows it changes (Changed).
	Read func(backend.Rows) error
	// Changed, when set, is given the number of rows a statement without
	// Read changed.
	Changed func(int64)
	// Violation, set on a statement that writes, is the error a violation
	// of a constraint the statement raises is reported as: the resource's
	// (backend.Resource.ConstraintError).
	Violation func(backend.Violation) error
}

// Violated is err, a step's failure, as the provider reports it: the
// error report, the step's Violation, gives the constraint violation
// classify, the provider's reading of its driver's errors, finds in err,
// or err as it is when it finds none or the step writes nothing (report
// nil).
func Violated(report func(backend.Violation) error, err error, classify func(error) (backend.Violation, bool)) error {
	if err == nil || report == nil {
		return err
	}
	v, ok := classify(err)
	if !ok {
		return err
	}
	violated := report(v)
	return violated
}

// Sender sends statements: a Conn, or the read a Conn holds one snapshot
// for (Conn.Snapshot). op is the request whose statements they are: every
// failure the provider reports names its table (backend.StatementFailed),
// and every statement is a stage of it (backend.Request.Start).
type Sender interface {
	// Send runs steps in order and stops at the first that fails. A
	// provider may send them in one round trip (a pgx batch); each runs in
	// its own snapshot unless the Conn is a transaction that holds one, or
	// the Sender is a snapshot's.
	Send(ctx context.Context, op backend.Request, steps ...Step) error
}

// Conn sends statements: a provider's database, or a transaction on it.
type Conn interface {
	Sender
	// Transact runs apply in one transaction, settled only once apply has
	// returned. On a database it begins one of its own and commits or
	// rolls it back; in a transaction it takes a savepoint, released or
	// rolled back to, so the caller's transaction keeps nothing apply wrote
	// when it fails and stays usable, unless the database aborted the whole
	// transaction and refuses the rollback to the savepoint (CockroachDB's
	// 40001 once the transaction has read or written), whose failure the
	// error joins. Every settling statement runs past ctx's cancellation,
	// under Settle with the settle timeout, but SQLite's COMMIT and
	// ROLLBACK of a transaction of its own, which run in process and take
	// no deadline. An error means nothing apply wrote is
	// kept, unless errors.Is(err, quarry.ErrCommitUnknown). apply's error is
	// returned as it is, joined with the failure of the statements that
	// undo its writes, if they fail too. A panic, apply's or the
	// observer's as any stage that begins or settles the transaction or
	// savepoint starts or ends, settles as an error does on its way out,
	// unless the COMMIT or the release has run (in a transaction,
	// UnderSavepoint). Each statement that begins or settles the
	// transaction or savepoint is a stage of op, named as its failure is,
	// and apply is given the request its statements are stages of: op,
	// or, from a provider that runs a transaction of its own again
	// (quarrycrdb), the attempt's, whose Attempt is 2 on, apply then
	// running once per attempt and discarding what an earlier one kept.
	// Every write the executor runs enters here, a composition of several
	// (Atomic) once for all of them, and no read does, so a connection that
	// takes no writes (a CockroachDB follower read) refuses them here,
	// before anything is sent.
	Transact(ctx context.Context, op backend.Request, settle time.Duration, apply func(tx Conn, op backend.Request) error) error
	// Snapshot runs read with every statement it sends reading one
	// snapshot of the database. read sends what it must read before it can
	// name the rest and returns the steps that end it, which Snapshot sends
	// itself: a provider that pipelines its statements begins the snapshot
	// in read's first send and ends it in the last (ReadBetween), so the
	// snapshot costs no round trip of its own. On a database it reads on
	// one connection, in a read-only transaction of its own that holds one
	// snapshot, rolled back when read or a statement fails or a panic in
	// read unwinds, each settling statement under Settle with the settle
	// timeout. In a transaction it reads there when the transaction holds
	// one snapshot for its life, and otherwise refuses with
	// quarry.ErrSnapshotIsolation before any of read's rows reach a sink.
	// Each statement that begins, checks or ends the snapshot is a stage
	// of op, and read is given the request its statements are stages of,
	// and run once per attempt, as Transact's apply is.
	Snapshot(ctx context.Context, op backend.Request, settle time.Duration, read func(s Sender, op backend.Request) ([]Step, error)) error
}

// joined is a transaction an Atomic composition runs its requests in: a
// request's Transact runs its apply there directly, taking no savepoint,
// since the composition keeps or discards everything its requests write
// together, and a failure ends the composition, which settles the
// transaction or the savepoint it took.
type joined struct {
	Conn
}

// join is tx as an Atomic composition's requests run in it (joined).
func join(tx Conn) Conn {
	_, already := tx.(joined)
	if already {
		return tx
	}
	j := joined{Conn: tx}
	return j
}

// Transact runs apply in the transaction, as its request (op).
func (c joined) Transact(_ context.Context, op backend.Request, _ time.Duration, apply func(tx Conn, op backend.Request) error) error {
	err := apply(c, op)
	return err
}

// ReadThrough runs read through s and sends the steps it returns: a read
// in one snapshot where s already holds one, or in a statement's own
// snapshot each.
func ReadThrough(ctx context.Context, s Sender, op backend.Request, read func(Sender, backend.Request) ([]Step, error)) error {
	err := ReadBetween(ctx, s, op, nil, nil, read)
	return err
}

// ReadBetween runs read through s with lead sent ahead of the first
// statements read sends, in the same send, and tail after the steps read
// returns, which it sends: the statements that begin and end a snapshot,
// or that check the transaction holds one, sent in the round trips read's
// own statements take. A read that sends nothing and returns nothing sends
// neither.
func ReadBetween(ctx context.Context, s Sender, op backend.Request, lead, tail []Step, read func(Sender, backend.Request) ([]Step, error)) error {
	l := &leading{s: s, lead: lead}
	last, err := read(l, op)
	if err != nil {
		return err
	}
	if len(last) == 0 && !l.sent {
		return nil
	}
	err = l.Send(ctx, op, slices.Concat(last, tail)...)
	return err
}

// leading is a Sender that sends lead ahead of the first statements sent
// through it.
type leading struct {
	s    Sender
	lead []Step
	sent bool
}

func (l *leading) Send(ctx context.Context, op backend.Request, steps ...Step) error {
	if !l.sent {
		steps = slices.Concat(l.lead, steps)
		l.sent = true
	}
	if len(steps) == 0 {
		return nil
	}
	err := l.s.Send(ctx, op, steps...)
	return err
}

// ReadOne reads a statement's single row into dest.
func ReadOne(rows backend.Rows, dest ...any) error {
	if !rows.Next() {
		err := rows.Err()
		if err != nil {
			return err
		}
		return errNoRow
	}
	err := rows.Scan(dest...)
	return err
}

// errNoRow is a statement that returns one row returning none.
var errNoRow = errors.New("no row")

// DB is a SQL provider's database.
type DB interface {
	Conn
	// Begin begins a transaction the caller settles (quarry.Provider.Begin),
	// each statement that takes its connection or begins it a stage of op.
	// The transaction is not bound to ctx's cancellation: it lasts until
	// Commit or Rollback, which settle as Transact's own transaction does,
	// past the cancellation of the context each is given: bounded by settle
	// (Settle) where a COMMIT can go unanswered (pgxconn), and without a
	// bound on SQLite, whose COMMIT runs in process and cannot be
	// interrupted safely. A failure names the stage it failed at
	// (backend.StatementFailed), and leaves nothing held, as does a panic of
	// op's observer.
	Begin(ctx context.Context, op backend.Request, settle time.Duration) (Tx, error)
	// Attempts runs attempt, an application's transaction from its begin to
	// its end (backend.DB.Attempts), under the policy the database runs its
	// own transactions again by: again while attempt says another run may
	// pass and the policy allows one, each run op's copy with its number as
	// Attempt. A database without a policy runs it once.
	Attempts(ctx context.Context, op backend.Request, attempt func(op backend.Request) (again bool, err error)) error
}

// Tx is a transaction a caller holds and settles. Rollback of a
// transaction already settled does nothing and returns nil. Commit's and
// Rollback's errors are the causes (backend.Tx): a COMMIT whose outcome is
// unknown wraps quarry.ErrCommitUnknown.
type Tx interface {
	Conn
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Settle runs call, one statement that settles a transaction (a COMMIT, a
// ROLLBACK or a savepoint's release or rollback), under ctx's values
// without its cancellation, bounded by timeout. The request may be gone by
// the time an update settles, and a settle its cancellation cut short would
// leave the update half reported; the timeout holds a stalled database to
// that long. Each settling statement takes its own, so one that ran out of
// time leaves the next its full bound.
func Settle(ctx context.Context, timeout time.Duration, call func(context.Context) error) error {
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	err := call(settle)
	return err
}
