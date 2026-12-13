package core

import (
	"context"
	"errors"
	"reflect"

	"github.com/ashtonian/pkg/gowalker"
)

// Observer is told of each stage a provider runs for a request, as it
// starts and once as it ends, whether it succeeds, fails or panics: a
// statement on a SQL provider, a part of a request on the memory
// provider, and each statement that begins or settles a transaction. Logs,
// metrics and traces hang off it without quarry depending on any of them. A
// provider is given one when it is opened (quarrysql.Observer,
// quarrypgx.Observer, quarrycrdb.Observer, quarrymem.Observer), and calls
// it for every resource on it and every transaction it begins.
//
// The provider calls StageStart before the stage runs and StageEnd once
// with the context StageStart returned, from the goroutine that runs the
// request, or, for the catalog check's read (OperationCheck), which
// answers every request waiting on it, from a goroutine of its own;
// stages of concurrent requests are reported concurrently, so an
// Observer must be safe for concurrent use. A stage of a pipelined batch
// (quarrypgx, quarrycrdb) starts when the batch is sent and ends when its
// result is read, so the stages of one batch overlap. Neither method may
// block: the request waits for them.
//
// Neither method may panic. One that does panics the request, as a panic
// in its sink would, and the provider still leaves nothing held: a
// transaction the request began is rolled back, and a connection, the
// memory provider's writer or a transaction's lock goes back as the panic
// unwinds, so the next request proceeds. A panic in the catalog check's
// read panics the request that started the read and fails every other
// request waiting on it with quarry.CatalogPanicError, which holds the
// panic's value and stack; once the request that started it has stopped
// waiting, it ends the process, since no request remains to take it. A
// nil Observer is none; a typed nil pointer is an Observer whose methods
// are called, and is a programming error unless they are written for a
// nil receiver.
type Observer interface {
	// StageStart returns the context the stage runs under: ctx, or ctx
	// with a span or a start time added. A SQL provider runs a statement
	// it sends alone under it, a pipelined batch of one statement
	// included; a batch of several runs under the request's.
	StageStart(ctx context.Context, s Stage) context.Context
	// StageEnd reports the stage's outcome, with the context StageStart
	// returned for it.
	StageEnd(ctx context.Context, s Stage, end StageEnd)
}

// Operation is a request: the verb a resource serves a client, as a schema
// document lists it, and the request a stage is part of.
type Operation string

// The operations. A provider reports stages of list, facets, query, get,
// count, exists, update, update batch, create, delete, transaction and
// check.
const (
	OperationList        Operation = "list"
	OperationFacets      Operation = "facets"
	OperationQuery       Operation = "query"
	OperationUpdate      Operation = "update"
	OperationUpdateBatch Operation = "update batch"
	// OperationGet reads rows by their keys (quarry.Resource.Get,
	// GetPartial, GetMany): a list's stages, reported under it.
	OperationGet Operation = "get"
	// OperationCount counts a list's population alone
	// (quarry.Resource.Count): a list for no rows's count, or its estimate
	// and the count that may follow it.
	OperationCount Operation = "count"
	// OperationExists reads whether a key's row exists
	// (quarry.Resource.Exists): a get's page, of the key's columns alone.
	OperationExists Operation = "exists"
	// OperationCreate inserts rows (quarry.Resource.Create): their
	// inserts, then their pairs and the reread.
	OperationCreate Operation = "create"
	// OperationReplace sets every replaceable field of a row from a
	// replace body.
	OperationReplace Operation = "replace"
	// OperationDelete deletes a row, or soft-deletes it under a deleted
	// column.
	OperationDelete Operation = "delete"
	// OperationRestore brings a soft-deleted row back.
	OperationRestore Operation = "restore"
	// OperationTransaction is the begin, commit and rollback of a
	// transaction a provider began (quarry.Provider.Begin).
	OperationTransaction Operation = "transaction"
	// OperationCheck is the read of the database's catalog that checks
	// what resources declare of their columns (quarry.Provider.Check, and
	// a resource's first request).
	OperationCheck Operation = "check"
)

// StageName is what a stage does: the statement a SQL provider sends, or
// the part of a request the memory provider runs that the SQL providers
// would send it as.
type StageName string

// The stages a provider runs.
const (
	StagePage  StageName = "page"
	StageCount StageName = "count"
	// StageEstimate reads the planner's estimate of the rows a list
	// matches, for an estimated total (filter.TotalEstimated); a count
	// follows it when the estimate falls below the resource's threshold.
	StageEstimate StageName = "estimate"
	StageFacets   StageName = "facets"
	// StageInclude reads an included relation's related keys; the stage's
	// Relation names the relation.
	StageInclude StageName = "include"
	// StageExpand reads an expanded relation's related rows; the stage's
	// Relation names the relation.
	StageExpand    StageName = "expand"
	StageQuery     StageName = "query"
	StageCurrent   StageName = "current"
	StageConflict  StageName = "conflict"
	StageLock      StageName = "lock"
	StageOwner     StageName = "owner"
	StageRelations StageName = "relations"
	// StageTouch writes the rows whose memberships an update moved and
	// whose columns it did not write: their UpdatedAt stamp, their version
	// and the call's stamps and counters (patch.ComposedPatch.Touch).
	StageTouch  StageName = "touch"
	StageReread StageName = "reread"
	// StageInsert inserts a create's rows: one statement per chunk of rows
	// on a SQL provider, one stage for all of them on the memory provider.
	StageInsert StageName = "insert"
	// StageDelete deletes a delete's target rows.
	StageDelete StageName = "delete"
	// StageAcquire is the wait for a pool's connection on PostgreSQL,
	// which every request outside a transaction takes for each batch it
	// sends, and an update or a transaction for its life: pool saturation
	// shows here and in no other stage.
	StageAcquire StageName = "acquire"
	StageBegin   StageName = "begin"
	// StageSnapshot checks that a transaction a one-snapshot list reads in
	// holds one snapshot.
	StageSnapshot            StageName = "snapshot"
	StageSavepoint           StageName = "savepoint"
	StageReleaseSavepoint    StageName = "release savepoint"
	StageRollbackToSavepoint StageName = "rollback to savepoint"
	StageRollback            StageName = "rollback"
	StageCommit              StageName = "commit"
	// StageCatalog reads the database's catalog of the tables a check
	// covers (OperationCheck): their columns on PostgreSQL and
	// CockroachDB, their presence and unique indexes on SQLite.
	StageCatalog StageName = "catalog"
	// StageConstraints reads the constraints of the tables a check covers
	// after its StageCatalog: their unique indexes and foreign keys on
	// PostgreSQL and CockroachDB, in the same round trip, unless the
	// provider skips the constraint check; their foreign keys and whether
	// the connection enforces them on SQLite.
	StageConstraints StageName = "constraints"
)

// Stage is one stage a provider runs. Every field is the provider's,
// the request's operation, or the stage's description; none holds a value
// the request binds.
type Stage struct {
	// Provider is the provider's name: sqlite, postgres, cockroachdb,
	// memory.
	Provider string `json:"provider"`
	// Table is the table of the resource whose request the stage is part
	// of; empty for a transaction's own begin, commit or rollback.
	Table     string    `json:"table,omitempty"`
	Operation Operation `json:"operation"`
	// Attempt is the attempt of the transaction the stage runs in: 1, and
	// 2 on for each retry of it by a provider that retries transactions
	// (quarry.RetryPolicy).
	Attempt int `json:"attempt"`
	// Reader reports that the stage ran on the provider's reader handle
	// (quarrysql.Reader, quarrypgx.Reader, quarrycrdb.Reader), not its
	// writer: a read outside a transaction on a provider opened with one.
	Reader bool `json:"reader,omitempty"`
	StageDescription
}

// StageDescription names a stage and the parameters it binds, never
// their values. Relation is the relation field an include or an
// expansion reads (StageInclude, StageExpand), empty for every other
// stage. Params are the Go types of the values the stage's statement
// binds, in order ("string", "[]string", "int64", "nil" for a nil value
// or a nil pointer); none for a stage that binds nothing or runs no SQL.
//
// "nil" in place of a type is one thing Params tell of a value: that a
// nullable value bound, such as a patch's field set to null, was NULL.
// That is the one bit of a request's values a description discloses.
type StageDescription struct {
	Name     StageName `json:"name"`
	Relation string    `json:"relation,omitempty"`
	Params   []string  `json:"params,omitempty"`
}

// DescribeStage is the stage name, of relation (empty for none), whose
// statement binds args: each parameter described by its Go type, "nil" for
// a nil value or a nil pointer, which the driver binds as NULL, never by
// its value. A type is written without struct tags (gowalker.TypeText),
// which can hold a secret such as a default.
func DescribeStage(name StageName, relation string, args []any) StageDescription {
	d := StageDescription{Name: name, Relation: relation}
	if len(args) == 0 {
		return d
	}
	d.Params = make([]string, len(args))
	for i, arg := range args {
		d.Params[i] = paramType(arg)
	}
	return d
}

// paramType is the description of arg, a value a statement binds.
func paramType(arg any) string {
	if arg == nil {
		return "nil"
	}
	v := reflect.ValueOf(arg)
	kind := v.Kind()
	if kind == reflect.Pointer && v.IsNil() {
		return "nil"
	}
	typeText := gowalker.TypeText(v.Type())
	return typeText
}

// Statement is the stage's name as a failure of it names it
// (quarry.StatementError.Statement): its Name, then its Relation if it has
// one ("include tags").
func (d StageDescription) Statement() string {
	statement := StatementName(d.Name, d.Relation)
	return statement
}

// StatementName is the name a failure of stage name, of relation (empty
// for none), carries: name, then relation if there is one.
func StatementName(name StageName, relation string) string {
	if relation == "" {
		statementName := string(name)
		return statementName
	}
	statementName := string(name) + " " + relation
	return statementName
}

// StageEnd is how a stage ended: the rows its statement returned or
// changed, and its failure, nil when it succeeded. A stage that failed
// may report the rows it read before it did.
//
// Err is the cause, never the *quarry.StatementError a request's failure
// names the stage with: the driver's or the store's error, a row's scan
// failure, a COMMIT whose outcome is unknown wrapped with
// quarry.ErrCommitUnknown, ErrStageNotRun or ErrStagePanicked. A request
// that fails at the stage returns an error that wraps Err, so
// errors.Is(requestErr, end.Err) holds.
type StageEnd struct {
	Rows int64
	Err  error
}

// ErrStageNotRun is the end of a stage of a pipelined batch (quarrypgx,
// quarrycrdb) whose result was never read because another stage of the batch failed:
// one sent after the stage that failed, or panicked, or any stage of a
// batch the driver refused before sending any of it, as it prepared or
// encoded another of its statements. After the database's own failure it
// ran none of the batch's later statements; after the request's, such as a
// row that did not scan, it may have, and the transaction an update runs
// in rolls them back.
var ErrStageNotRun = errors.New("not run: another stage of its batch failed")

// ErrStagePanicked is the failure of a stage the request panicked in, such
// as a row scanner's panic while the stage read its rows, or of every
// stage of a pipelined batch a panic unwound before any of its results
// was read (a parameter's driver.Valuer panicking as it was sent); the
// panic goes on to the request's caller.
var ErrStagePanicked = errors.New("panicked: the request panicked while the stage ran")
