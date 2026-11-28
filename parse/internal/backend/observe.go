package backend

import (
	"context"

	"github.com/ashtonian/pkg/parse/core"
)

// Observing is what a provider reports its stages to: its observer, and
// the name it reports them under. A provider without an observer holds a
// nil *Observing, so an unobserved stage costs one nil check.
type Observing struct {
	Provider string
	Observer core.Observer
}

// NewObserving is the provider's observing of o; nil when o is nil.
func NewObserving(provider string, o core.Observer) *Observing {
	if o == nil {
		return nil
	}
	observing := &Observing{Provider: provider, Observer: o}
	return observing
}

// Operation is the first attempt of operation name on table, its stages
// reported as o says; o may be nil, for none.
func (o *Observing) Operation(table string, name core.Operation) Operation {
	op := Operation{Table: table, Name: name, Attempt: 1, observing: o}
	return op
}

// Operation is one request a provider runs: the table its failures name
// (parse.StatementFailed), and what each stage it reports to its
// provider's observer carries.
type Operation struct {
	// Table is the resource's; empty for a transaction's own begin,
	// commit or rollback.
	Table string
	Name  core.Operation
	// Attempt is the attempt of the transaction the operation runs in:
	// 1, and 2 on for each retry of it by a provider that retries, which
	// hands each attempt its own Operation.
	Attempt int
	// observing is nil when no observer is told of the stages.
	observing *Observing
}

// Observed reports whether the operation's stages are reported to an
// observer.
func (op Operation) Observed() bool { return op.observing != nil }

// Start reports the stage name, of relation for an include or an
// expansion (empty for any other), whose statement binds args, as started,
// and returns the context it runs under and the span its end is reported
// through. With no observer it returns ctx and the zero span, and
// allocates nothing.
func (op Operation) Start(ctx context.Context, name core.StageName, relation string, args []any) (started context.Context, span StageSpan) {
	started = ctx
	if op.observing != nil {
		started, span = op.start(ctx, name, relation, args)
	}
	return started, span
}

func (op Operation) start(ctx context.Context, name core.StageName, relation string, args []any) (context.Context, StageSpan) {
	o := op.observing.Observer
	s := &observedStage{observer: o, stage: core.Stage{
		Provider: op.observing.Provider, Table: op.Table, Operation: op.Name, Attempt: op.Attempt,
		StageDescription: core.DescribeStage(name, relation, args),
	}}
	s.ctx = o.StageStart(ctx, s.stage)
	span := StageSpan{s: s}
	return s.ctx, span
}

// Run runs the stage name, one that binds nothing (a statement that
// begins or settles a transaction or a savepoint, a part of a request on
// a provider without SQL), and reports it as RunSpan does.
func (op Operation) Run(ctx context.Context, name core.StageName, run func(context.Context) error) error {
	if op.observing == nil {
		return run(ctx)
	}
	return op.observe(ctx, name, "", nil, func(ctx context.Context, _ StageSpan) error { return run(ctx) })
}

// RunSpan runs the stage name, of relation (Start), whose statement binds
// args, under the context its start returns, with its span for the rows it
// reads or changes, and reports its end: run's error, or
// core.ErrStagePanicked as a panic in run unwinds. Without an observer it
// is a call of run with the zero span.
func (op Operation) RunSpan(ctx context.Context, name core.StageName, relation string, args []any, run func(context.Context, StageSpan) error) error {
	if op.observing == nil {
		return run(ctx, StageSpan{})
	}
	return op.observe(ctx, name, relation, args, run)
}

func (op Operation) observe(ctx context.Context, name core.StageName, relation string, args []any, run func(context.Context, StageSpan) error) error {
	ctx, span := op.start(ctx, name, relation, args)
	// After run returns, its end is reported and this one is not.
	defer span.End(core.ErrStagePanicked)
	err := run(ctx, span)
	span.End(err)
	return err
}

// StageSpan is a stage Operation.Start reported started, whose rows and
// end it reports; every copy of it is the same span. The zero StageSpan,
// an unobserved stage's, reports nothing.
type StageSpan struct {
	s *observedStage
}

// observedStage is the state of a stage an observer was told started. One
// request's goroutine reads and ends it.
type observedStage struct {
	observer core.Observer
	ctx      context.Context
	stage    core.Stage
	// rows counts the rows the stage read or changed.
	rows  int64
	ended bool
}

// Observed reports whether the stage is reported to an observer, which
// counts the rows it reads or changes.
func (s StageSpan) Observed() bool { return s.s != nil }

// Rows are rows, the stage's result, counting each row read through them
// as the stage's.
func (s StageSpan) Rows(rows Rows) Rows {
	if s.s == nil {
		return rows
	}
	counted := countedRows{Rows: rows, stage: s.s}
	return counted
}

// Changed reports n, the rows the stage's statement changed.
func (s StageSpan) Changed(n int64) {
	if s.s != nil {
		s.s.rows = n
	}
}

// End reports the stage ended, failed with err or succeeded with nil. A
// stage reports its end once: End of a span that has ended does nothing.
func (s StageSpan) End(err error) {
	if s.s != nil {
		s.s.end(err)
	}
}

func (s *observedStage) end(err error) {
	if s.ended {
		return
	}
	s.ended = true
	s.observer.StageEnd(s.ctx, s.stage, core.StageEnd{Rows: s.rows, Err: err})
}

// countedRows are a stage's rows, each read through Next counted.
type countedRows struct {
	Rows
	stage *observedStage
}

func (r countedRows) Next() bool {
	if !r.Rows.Next() {
		return false
	}
	r.stage.rows++
	return true
}
