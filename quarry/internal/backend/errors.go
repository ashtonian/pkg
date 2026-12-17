package backend

import (
	"errors"

	"github.com/ashtonian/pkg/quarry/core"
)

// The errors the executor and the transports raise. The root package
// aliases each and documents it for applications (quarry.ErrCommitUnknown,
// quarry.StatementError…), so a transport raises them without importing
// the root package.

// ErrCommitUnknown is a COMMIT whose outcome the provider cannot know
// (quarry.ErrCommitUnknown).
var ErrCommitUnknown = errors.New("commit outcome unknown")

// ErrSerialization is a transaction the database aborted to keep
// concurrent transactions serializable, or to break a deadlock
// (quarry.ErrSerialization).
var ErrSerialization = errors.New("transaction aborted to keep transactions serializable")

// Refusal is an application's judgment of a write's rows (quarry.Judge)
// carried out of the write's transaction: Err as the application returned
// it, whatever it wraps, so no transport reads a failure of its own in it
// and runs the write again. The root package returns Err alone.
type Refusal struct {
	Err error
}

func (e *Refusal) Error() string {
	msg := e.Err.Error()
	return msg
}

func (e *Refusal) Unwrap() error { return e.Err }

// Refused reports whether err is, or was joined to, a Refusal.
func Refused(err error) bool {
	_, refused := errors.AsType[*Refusal](err)
	return refused
}

// Undone is err, the failure a transaction or a savepoint was rolled back
// for, with the rollback's own failure joined: err itself when it has none.
func Undone(err, rollback error) error {
	if rollback == nil {
		return err
	}
	joined := errors.Join(err, rollback)
	return joined
}

// ErrSnapshotIsolation is a one-snapshot list in a transaction that takes
// a snapshot per statement (quarry.ErrSnapshotIsolation).
var ErrSnapshotIsolation = errors.New("the transaction takes a snapshot per statement, not one for the list")

// ErrUnsupported is an operation the provider does not support, refused
// before anything runs (quarry.ErrUnsupported).
var ErrUnsupported = errors.New("not supported by the provider")

// UnsupportedError is an operation a provider does not support
// (quarry.UnsupportedError): Provider is the provider's name, Capability
// the operation.
type UnsupportedError struct {
	Provider   string
	Capability string
}

func (e *UnsupportedError) Error() string {
	msg := "the " + e.Provider + " provider does not support " + e.Capability
	return msg
}

func (e *UnsupportedError) Unwrap() error { return ErrUnsupported }

// StatementError is the failure of one statement a resource ran on its
// provider (quarry.StatementError). Table is empty for a transaction's own
// begin, commit or rollback and for a catalog read that checks several
// resources.
type StatementError struct {
	Table     string
	Statement string
	Err       error
}

func (e *StatementError) Error() string {
	if e.Table == "" {
		msg := e.Statement + ": " + e.Err.Error()
		return msg
	}
	msg := "quarry: " + e.Table + ": " + e.Statement + ": " + e.Err.Error()
	return msg
}

func (e *StatementError) Unwrap() error { return e.Err }

// StatementFailed is err as the failure of the stage name, of relation for
// an include or an expansion (empty for any other), one of table's resource
// ("" for a transaction's own): a *StatementError whose Statement is the
// name the stage's observer sees (core.StatementName), or nil when err is
// nil. Every transport and the root package report a statement's failure
// so.
func StatementFailed(table string, name core.StageName, relation string, err error) error {
	if err == nil {
		return nil
	}
	failed := &StatementError{Table: table, Statement: core.StatementName(name, relation), Err: err}
	return failed
}
