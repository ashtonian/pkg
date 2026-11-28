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
// metrics and traces hang off it without parse depending on any of them. A
// provider is given one when it is opened (parsesql.Observer,
// parsepgx.Observer, parsememory.Observer), and calls it for every
// resource on it and every transaction it begins.
//
// The provider calls StageStart before the stage runs and StageEnd once
// with the context StageStart returned, from the goroutine that runs the
// request; stages of concurrent requests are reported concurrently, so an
// Observer must be safe for concurrent use. A stage of a pipelined batch
// (parsepgx) starts when the batch is sent and ends when its result is
// read, so the stages of one batch overlap. Neither method may block: the
// request waits for them.
type Observer interface {
	// StageStart returns the context the stage runs under: ctx, or ctx
	// with a span or a start time added. A SQL provider runs a statement
	// it sends alone under it; a pipelined batch runs under the request's.
	StageStart(ctx context.Context, s Stage) context.Context
	// StageEnd reports the stage's outcome, with the context StageStart
	// returned for it.
	StageEnd(ctx context.Context, s Stage, end StageEnd)
}

// Operation is the request a stage is part of.
type Operation string

// The operations a provider reports stages of.
const (
	OperationList        Operation = "list"
	OperationFacets      Operation = "facets"
	OperationQuery       Operation = "query"
	OperationUpdate      Operation = "update"
	OperationUpdateBatch Operation = "update batch"
	// OperationTransaction is the begin, commit and rollback of a
	// transaction a provider began (parse.Provider.Begin).
	OperationTransaction Operation = "transaction"
)

// StageName is what a stage does: the statement a SQL provider sends, or
// the part of a request the memory provider runs that the SQL providers
// would send it as.
type StageName string

// The stages a provider runs.
const (
	StagePage   StageName = "page"
	StageCount  StageName = "count"
	StageFacets StageName = "facets"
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
	StageReread    StageName = "reread"
	StageBegin     StageName = "begin"
	// StageSnapshot checks that a transaction a one-snapshot list reads in
	// holds one snapshot.
	StageSnapshot            StageName = "snapshot"
	StageSavepoint           StageName = "savepoint"
	StageReleaseSavepoint    StageName = "release savepoint"
	StageRollbackToSavepoint StageName = "rollback to savepoint"
	StageRollback            StageName = "rollback"
	StageCommit              StageName = "commit"
)

// Stage is one stage a provider runs. Every field is the provider's,
// the request's operation, or the stage's description; none holds a value
// the request binds.
type Stage struct {
	// Provider is the provider's name: sqlite, postgres, memory.
	Provider string `json:"provider"`
	// Table is the table of the resource whose request the stage is part
	// of; empty for a transaction's own begin, commit or rollback.
	Table     string    `json:"table,omitempty"`
	Operation Operation `json:"operation"`
	// Attempt is the attempt of the transaction the stage runs in: 1, and
	// 2 on for each retry of it by a provider that retries transactions.
	Attempt int `json:"attempt"`
	StageDescription
}

// StageDescription names a stage and the parameters it binds, never
// their values. Relation is the relation field an include or an
// expansion reads (StageInclude, StageExpand), empty for every other
// stage. Params are the Go types of the values the stage's statement
// binds, in order ("string", "[]string", "int64", "nil" for a nil value);
// none for a stage that binds nothing or runs no SQL.
type StageDescription struct {
	Name     StageName `json:"name"`
	Relation string    `json:"relation,omitempty"`
	Params   []string  `json:"params,omitempty"`
}

// DescribeStage is the stage name, of relation (empty for none), whose
// statement binds args: each parameter described by its Go type, "nil" for
// a nil value, never by its value. A type is written without struct tags
// (gowalker.TypeText), which can hold a secret such as a default.
func DescribeStage(name StageName, relation string, args []any) StageDescription {
	d := StageDescription{Name: name, Relation: relation}
	if len(args) == 0 {
		return d
	}
	d.Params = make([]string, len(args))
	for i, arg := range args {
		d.Params[i] = "nil"
		if arg != nil {
			d.Params[i] = gowalker.TypeText(reflect.TypeOf(arg))
		}
	}
	return d
}

// Statement is the stage's name as a failure of it names it
// (parse.StatementError.Statement): its Name, then its Relation if it has
// one ("include tags").
func (d StageDescription) Statement() string {
	return StatementName(d.Name, d.Relation)
}

// StatementName is the name a failure of stage name, of relation (empty
// for none), carries: name, then relation if there is one.
func StatementName(name StageName, relation string) string {
	if relation == "" {
		return string(name)
	}
	return string(name) + " " + relation
}

// StageEnd is how a stage ended: the rows its statement returned or
// changed, and its failure, nil when it succeeded. A stage that failed
// may report the rows it read before it did.
type StageEnd struct {
	Rows int64
	Err  error
}

// ErrStageNotRun is the end of a stage sent in a pipelined batch
// (parsepgx) after a stage of the same batch that failed: its result was
// never read. After the database's own failure it ran none of the batch's
// later statements; after the request's, such as a row that did not scan,
// it may have, and the transaction an update runs in rolls them back.
var ErrStageNotRun = errors.New("not run: a stage sent before it in its batch failed")

// ErrStagePanicked is the failure of a stage the request panicked in, such
// as a row scanner's panic while the stage read its rows; the panic goes
// on to the request's caller.
var ErrStagePanicked = errors.New("panicked: the request panicked while the stage ran")
