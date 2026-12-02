package quarry

import "github.com/ashtonian/pkg/quarry/core"

// Observer is told of each stage a provider runs (core.Observer). A
// provider takes one when it is opened (quarrysql.Observer,
// quarrypgx.Observer, quarrycrdb.Observer, quarrymem.Observer) and reports
// to it the stages of every resource's requests on it, in a transaction
// (In) or not, so no resource can be left unobserved, and the begin,
// commit and rollback of every transaction it begins (Provider.Begin). A
// transaction the application began and wrapped (quarrysql.Tx, quarrypgx.Tx,
// quarrycrdb.Tx, quarrymem.Tx), or a follower read
// (quarrycrdb.FollowerRead), settles without the provider, so its commit
// and rollback are not reported.
type Observer = core.Observer

// Stage is one stage a provider runs (core.Stage).
type Stage = core.Stage

// StageDescription names a stage and its parameters' types, never their
// values (core.StageDescription).
type StageDescription = core.StageDescription

// StageEnd is how a stage ended (core.StageEnd).
type StageEnd = core.StageEnd

// Operation is a request: a verb a resource serves, and the request a
// stage is part of (core.Operation).
type Operation = core.Operation

// The operations (core.OperationList…).
const (
	OperationList        = core.OperationList
	OperationFacets      = core.OperationFacets
	OperationQuery       = core.OperationQuery
	OperationUpdate      = core.OperationUpdate
	OperationUpdateBatch = core.OperationUpdateBatch
	OperationGet         = core.OperationGet
	OperationCount       = core.OperationCount
	OperationExists      = core.OperationExists
	OperationCreate      = core.OperationCreate
	OperationReplace     = core.OperationReplace
	OperationDelete      = core.OperationDelete
	OperationRestore     = core.OperationRestore
	OperationTransaction = core.OperationTransaction
	OperationCheck       = core.OperationCheck
)

// StageName is what a stage does (core.StageName).
type StageName = core.StageName

// The stages a provider runs (core.StagePage…).
const (
	StagePage                = core.StagePage
	StageCount               = core.StageCount
	StageEstimate            = core.StageEstimate
	StageFacets              = core.StageFacets
	StageInclude             = core.StageInclude
	StageExpand              = core.StageExpand
	StageQuery               = core.StageQuery
	StageCurrent             = core.StageCurrent
	StageConflict            = core.StageConflict
	StageLock                = core.StageLock
	StageOwner               = core.StageOwner
	StageRelations           = core.StageRelations
	StageVersion             = core.StageVersion
	StageReread              = core.StageReread
	StageInsert              = core.StageInsert
	StageDelete              = core.StageDelete
	StageAcquire             = core.StageAcquire
	StageBegin               = core.StageBegin
	StageSnapshot            = core.StageSnapshot
	StageSavepoint           = core.StageSavepoint
	StageReleaseSavepoint    = core.StageReleaseSavepoint
	StageRollbackToSavepoint = core.StageRollbackToSavepoint
	StageRollback            = core.StageRollback
	StageCommit              = core.StageCommit
	StageCatalog             = core.StageCatalog
	StageConstraints         = core.StageConstraints
)

// ErrStageNotRun is the end of a stage of a pipelined batch whose result
// was never read because another stage of it failed (core.ErrStageNotRun).
var ErrStageNotRun = core.ErrStageNotRun

// ErrStagePanicked is the failure of a stage the request panicked in
// (core.ErrStagePanicked).
var ErrStagePanicked = core.ErrStagePanicked

// PlanDescription describes a compiled plan for a log line or a trace
// attribute: its operation, its resource's table, and its stages in the
// order the provider runs them, each with the Go types of the parameters
// it binds. It holds no bound value and no SQL, which inlines
// request-derived numbers such as a page's LIMIT.
type PlanDescription struct {
	// Operation is the verb the plan runs, as its stages report it: a
	// count's plan (BuildCount) is OperationCount, a list's OperationList.
	Operation Operation `json:"operation"`
	// Table is the resource's table, as a Stage names it.
	Table  string             `json:"table"`
	Stages []StageDescription `json:"stages"`
}

// Describe describes the list's or the count's stages: page, unless the
// list asks for no rows (NoRows), as a count never does, then estimate, count and facets when asked for, then an
// include for each relation the list includes. An estimated total's count
// runs only for an estimate below the threshold, and is described
// whether it runs or not. An include is compiled once the page's keys are
// known, so it is described without parameters.
func (p *ListPlan) Describe() PlanDescription {
	var stages []StageDescription
	if !p.NoRows {
		stages = append(stages, core.DescribeStage(StagePage, "", p.Page.Args))
	}
	if p.Estimate != nil {
		stages = append(stages, core.DescribeStage(StageEstimate, "", p.Estimate.Args))
	}
	if p.Count != nil {
		stages = append(stages, core.DescribeStage(StageCount, "", p.Count.Args))
	}
	if p.Facets != nil {
		stages = append(stages, core.DescribeStage(StageFacets, "", p.Facets.Args))
	}
	for _, field := range p.Include {
		stages = append(stages, core.DescribeStage(StageInclude, field, nil))
	}
	d := PlanDescription{Operation: p.request.Operation(), Table: p.table, Stages: stages}
	return d
}

// Describe describes the get's or the existence check's stages: page, the
// statement Rows is, unless the get has no keys, then an include for each
// relation the get includes, described without parameters as a list's
// are.
func (p *GetPlan) Describe() PlanDescription {
	var stages []StageDescription
	if p.Rows != nil {
		stages = append(stages, core.DescribeStage(StagePage, "", p.Rows.Args))
	}
	for _, field := range p.Include {
		stages = append(stages, core.DescribeStage(StageInclude, field, nil))
	}
	d := PlanDescription{Operation: p.operation, Table: p.table, Stages: stages}
	return d
}

// Describe describes the update's stages in the order Update runs them:
// current, conflict and lock when the plan has them, then owner; then,
// for a patch that changes relations, relations, version for a resource
// with a version column (VersionColumn), and reread for one with computed
// columns. Those last three are compiled once Owner's rows are known, so
// each is described once and without parameters, however many statements
// it runs.
func (p *UpdatePlan) Describe() PlanDescription {
	var stages []StageDescription
	for _, s := range []struct {
		name StageName
		stmt *Statement
	}{{StageCurrent, p.Current}, {StageConflict, p.Conflict}, {StageLock, p.Lock}, {StageOwner, &p.Owner}} {
		if s.stmt != nil {
			stages = append(stages, core.DescribeStage(s.name, "", s.stmt.Args))
		}
	}
	if p.HasRelations() {
		stages = append(stages, core.DescribeStage(StageRelations, "", nil))
		if p.versioned {
			stages = append(stages, core.DescribeStage(StageVersion, "", nil))
		}
		if p.computed {
			stages = append(stages, core.DescribeStage(StageReread, "", nil))
		}
	}
	operation := p.operation
	if operation == "" {
		operation = OperationUpdate
	}
	d := PlanDescription{Operation: operation, Table: p.table, Stages: stages}
	return d
}

// Describe describes the delete's stages in the order Delete runs them: a
// soft delete's, its update's under OperationDelete; a hard delete's, the
// lock, each relation's pairs, then the delete.
func (p *DeletePlan) Describe() PlanDescription {
	if p.Soft != nil {
		d := p.Soft.Describe()
		return d
	}
	stages := make([]StageDescription, 0, len(p.Pairs)+2)
	if p.Lock != nil {
		stages = append(stages, core.DescribeStage(StageLock, "", p.Lock.Args))
	}
	for _, pairs := range p.Pairs {
		stages = append(stages, core.DescribeStage(StageRelations, "", pairs.Args))
	}
	stages = append(stages, core.DescribeStage(StageDelete, "", p.Owner.Args))
	d := PlanDescription{Operation: OperationDelete, Table: p.table, Stages: stages}
	return d
}

// Describe describes the create's stages in the order Create runs them:
// every chunk's insert, then, when its rows name targets, the relations,
// then the reread, under a policy (Admits) or for a resource with computed
// columns whose rows the create wrote pairs of.
func (p *CreatePlan) Describe() PlanDescription {
	stages := make([]StageDescription, 0, len(p.Inserts)+2)
	for _, chunk := range p.Inserts {
		stages = append(stages, core.DescribeStage(StageInsert, "", chunk.Args))
	}
	relations := p.HasRelations()
	if relations {
		stages = append(stages, core.DescribeStage(StageRelations, "", nil))
	}
	rereads := p.Admits() || (relations && p.req.Resource.Computed)
	if rereads {
		stages = append(stages, core.DescribeStage(StageReread, "", nil))
	}
	d := PlanDescription{Operation: OperationCreate, Table: p.table, Stages: stages}
	return d
}

// Describe describes the batch's stages in the order UpdateBatch runs
// them: every chunk's current, then every chunk's owner.
func (p *UpdateBatchPlan) Describe() PlanDescription {
	stages := make([]StageDescription, 0, 2*len(p.Chunks))
	for _, chunk := range p.Chunks {
		stages = append(stages, core.DescribeStage(StageCurrent, "", chunk.Current.Args))
	}
	for _, chunk := range p.Chunks {
		if chunk.Owner != nil {
			stages = append(stages, core.DescribeStage(StageOwner, "", chunk.Owner.Args))
		}
	}
	d := PlanDescription{Operation: OperationUpdateBatch, Table: p.table, Stages: stages}
	return d
}
