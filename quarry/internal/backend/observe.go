package backend

import (
	"context"

	"github.com/ashtonian/pkg/quarry/core"
)

// Observing is what a provider reports its stages to: its observer, and
// the name it reports them under. A provider without an observer holds a
// nil *Observing, so an unobserved stage costs one nil check.
type Observing struct {
	Provider string
	Observer core.Observer
	// Reader marks the stages of the provider's reader handle
	// (core.Stage.Reader).
	Reader bool
}

// NewObserving is the provider's observing of o; nil when o is nil.
func NewObserving(provider string, o core.Observer) *Observing {
	if o == nil {
		return nil
	}
	observing := &Observing{Provider: provider, Observer: o}
	return observing
}

// OnReader is o for the stages of the provider's reader handle; nil when
// o is nil.
func (o *Observing) OnReader() *Observing {
	if o == nil {
		return nil
	}
	reader := &Observing{Provider: o.Provider, Observer: o.Observer, Reader: true}
	return reader
}

// Request is the first attempt of a request of operation name on table,
// its stages reported as o says; o may be nil, for none.
func (o *Observing) Request(table string, name core.Operation) Request {
	op := Request{Table: table, Name: name, Attempt: 1, observing: o}
	return op
}

// Request is one request a provider runs: the table its failures name
// (quarry.StatementFailed), and what each stage it reports to its
// provider's observer carries.
type Request struct {
	// Table is the resource's; empty for a transaction's own begin,
	// commit or rollback.
	Table string
	Name  core.Operation
	// Attempt is the attempt of the transaction the request runs in: 1,
	// and 2 on for each retry of it by a provider that retries, which
	// hands each attempt its own Request.
	Attempt int
	// observing is nil when no observer is told of the stages.
	observing *Observing
}

// Observed reports whether the request's stages are reported to an
// observer.
func (op Request) Observed() bool {
	observed := op.observing != nil
	return observed
}

// Start reports the stage name, of relation for an include or an
// expansion (empty for any other), whose statement binds args, as started,
// and returns the context it runs under and the span its end is reported
// through. With no observer it returns ctx and the zero span, and
// allocates nothing.
func (op Request) Start(ctx context.Context, name core.StageName, relation string, args []any) (started context.Context, span StageSpan) {
	started = ctx
	if op.observing != nil {
		started, span = op.start(ctx, name, relation, args)
	}
	return started, span
}

func (op Request) start(ctx context.Context, name core.StageName, relation string, args []any) (context.Context, StageSpan) {
	o := op.observing.Observer
	s := &observedStage{observer: o, stage: core.Stage{
		Provider: op.observing.Provider, Table: op.Table, Operation: op.Name, Attempt: op.Attempt,
		Reader: op.observing.Reader, StageDescription: core.DescribeStage(name, relation, args),
	}}
	s.ctx = o.StageStart(ctx, s.stage)
	span := StageSpan{s: s}
	return s.ctx, span
}

// Run runs the stage name, one that binds nothing (a statement that
// begins or settles a transaction or a savepoint, a part of a request on
// a provider without SQL), and reports it as RunSpan does.
func (op Request) Run(ctx context.Context, name core.StageName, run func(context.Context) error) error {
	if op.observing == nil {
		err := run(ctx)
		return err
	}
	err := op.observe(ctx, name, "", nil, func(ctx context.Context, _ StageSpan) error {
		err := run(ctx)
		return err
	})
	return err
}

// RunSpan runs the stage name, of relation (Start), whose statement binds
// args, under the context its start returns, with its span for the rows it
// reads or changes, and reports its end: run's error, or
// core.ErrStagePanicked as a panic in run unwinds. Without an observer it
// is a call of run with the zero span.
func (op Request) RunSpan(ctx context.Context, name core.StageName, relation string, args []any, run func(context.Context, StageSpan) error) error {
	if op.observing == nil {
		err := run(ctx, StageSpan{})
		return err
	}
	err := op.observe(ctx, name, relation, args, run)
	return err
}

// Settle runs end, which settles what the request holds (a transaction's
// commit or rollback, a savepoint's release or rollback, the memory
// provider's writer), as the stage name, reported as Run reports it. When
// the observer panics before end runs, undo runs in its place as the panic
// unwinds, so a panicking observer leaves nothing held: the rollback for a
// commit, end itself for a rollback.
func (op Request) Settle(ctx context.Context, name core.StageName, end, undo func(context.Context) error) error {
	if op.observing == nil {
		err := end(ctx)
		return err
	}
	ran := false
	defer func() {
		if !ran {
			_ = undo(ctx)
		}
	}()
	err := op.observe(ctx, name, "", nil, func(ctx context.Context, _ StageSpan) error {
		ran = true
		err := end(ctx)
		return err
	})
	return err
}

func (op Request) observe(ctx context.Context, name core.StageName, relation string, args []any, run func(context.Context, StageSpan) error) error {
	ctx, span := op.start(ctx, name, relation, args)
	// After run returns, its end is reported and this one is not.
	defer span.End(core.ErrStagePanicked)
	err := run(ctx, span)
	span.End(err)
	return err
}

// StageSpan is a stage Request.Start reported started, whose rows and
// end it reports; every copy of it is the same span. The zero StageSpan,
// an unobserved stage's, reports nothing.
type StageSpan struct {
	s *observedStage
}

// observedStage is the state of a stage an observer was told started. One
// request's goroutine reads and ends it.
type observedStage struct {
	observer core.Observer
	// ctx is the context StageStart returned, which StageEnd is given: the
	// observer keeps the stage's span or start time in it.
	ctx   context.Context
	stage core.Stage
	// rows counts the rows the stage read or changed.
	rows  int64
	ended bool
}

// Observed reports whether the stage is reported to an observer, which
// counts the rows it reads or changes.
func (s StageSpan) Observed() bool {
	observed := s.s != nil
	return observed
}

// Rows are rows, the stage's result, counting each row read through them
// as the stage's.
func (s StageSpan) Rows(rows Rows) Rows {
	if s.s == nil {
		return rows
	}
	counted := countedRows{Rows: rows, stage: s.s}
	return counted
}

// SetRows sets the stage's rows to n, the rows its statement changed or
// the part of a request without SQL wrote.
func (s StageSpan) SetRows(n int64) {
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
