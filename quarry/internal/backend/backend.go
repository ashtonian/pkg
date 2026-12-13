// Package backend is the contract between quarry's root package and the
// providers. The root package composes every request (filter.ComposedList
// for a list; an update's filter, keys, patch and options), scans every row
// into the resource's type and builds every page and result; it holds no
// executor. Each provider runs composed requests through an executor of its
// own (Executor), and hands every result's rows to a sink the root package
// implements (ListSink, UpdateSink, BatchSink, InsertSink, DeleteSink,
// QuerySink). The SQL providers
// (quarrysql, quarrypgx) share one executor, internal/sqlexec, which compiles
// the requests to SQL through internal/sqlplan; nothing here assumes SQL, so
// a provider that evaluates requests in Go implements the same interfaces
// over its own store. A provider runs each request as a Request whose
// stages it reports to the observer it was opened with (Observing). The package
// imports filter, patch and core alone, and is internal so that only
// quarry's own packages open a provider.
package backend

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Provider is what a provider package hands the root package
// (quarry.NewProvider): the provider's name in configuration, the dialect its
// SQL compiles for (nil for a provider that compiles none), its database,
// and the operations it supports.
type Provider struct {
	Name    string
	Dialect filter.Dialect
	// Storage is how the provider's database stores the values a row scan
	// reads back; nil is the Dialect's. A provider without a dialect whose
	// rows hold values as text sets it.
	Storage Storage
	DB      DB
	// Reader runs the reads outside a transaction, lists, facets and gets,
	// on the provider's reader handle (quarrysql.Reader, quarrypgx.Reader,
	// quarrycrdb.Reader); nil reads them on DB. Everything else, and every
	// read in a transaction or that asks for the writer (quarry.Primary),
	// runs on DB.
	Reader       Reader
	Capabilities Capabilities
	// Catalog reads the database's catalog; nil for a database quarry
	// reads none of (CatalogReader).
	Catalog CatalogReader
	// RequireTenancy refuses every resource built on the provider that
	// declares neither a tenant column nor rows of no tenant
	// (quarry.ErrTenancyUndeclared), as each provider package's
	// RequireTenancy option asks.
	RequireTenancy bool
}

// Reader is the part of an Executor that reads: what a provider's reader
// handle runs (Provider.Reader). Every Executor is one.
type Reader interface {
	List(ctx context.Context, req ListRequest, sink ListSink) error
	// Facets counts the rows the request matches by each facet it names;
	// nil when it names none.
	Facets(ctx context.Context, req ListRequest) ([]filter.FacetResult, error)
}

// Storage is how a provider's database stores column values, as a row scan
// reads them back: StoresAsText reports the types it holds as text the
// scan decodes, a timestamp's canonical text, a document's or an array's
// JSON (filter.Dialect is one). Name names it in a scan's refusals.
type Storage interface {
	Name() string
	StoresAsText(t core.FieldType) bool
}

// Capabilities is a set of the operations a provider may lack. The root
// package refuses an operation its provider lacks (quarry.ErrUnsupported)
// before the request reaches the provider's executor, and never
// approximates it.
type Capabilities uint8

const (
	// SQLBuilders compiles a resource's requests to SQL for the caller:
	// quarry.Resource's BuildList, BuildFacets, IncludeQueries, BuildCreate,
	// BuildUpdate, BuildUpdateBatch, Page and PagePointers. It needs a
	// Dialect.
	SQLBuilders Capabilities = 1 << iota
	// Query runs a statement of the application's own (quarry.Resource.QueryStatement).
	Query
	// LanguageSearch narrows a list or a facets request by stemmed
	// full-text search (filter.SearchModeLanguage). Substring search needs
	// no capability: every provider has it.
	LanguageSearch
	// ComputedColumns reads a column through an expression (quarry.ReadExpr).
	ComputedColumns
	// StampSQL stamps an update or a create with an expression the
	// database evaluates (quarry.StampSQL).
	StampSQL
	// DatabaseDefaults fills a column a create leaves out with the
	// database's default and reads it back (quarry.DatabaseKeys,
	// quarry.DatabaseDefault).
	DatabaseDefaults
)

// AllCapabilities is every capability, as the SQL providers declare.
const AllCapabilities = SQLBuilders | Query | LanguageSearch | ComputedColumns | StampSQL | DatabaseDefaults

// Has reports whether c holds every capability in want.
func (c Capabilities) Has(want Capabilities) bool {
	ok := c&want == want
	return ok
}

// String names c's capabilities, in declaration order: the name
// quarry.UnsupportedError gives the one a provider lacks.
func (c Capabilities) String() string {
	names := []struct {
		capability Capabilities
		name       string
	}{
		{SQLBuilders, "SQL builders"},
		{Query, "Query"},
		{LanguageSearch, "language search"},
		{ComputedColumns, "computed columns"},
		{StampSQL, "StampSQL"},
		{DatabaseDefaults, "database defaults"},
	}
	var held []string
	for _, n := range names {
		if c.Has(n.capability) {
			held = append(held, n.name)
		}
	}
	if len(held) == 0 {
		return "no capability"
	}
	joined := strings.Join(held, ", ")
	return joined
}

// Transaction is a transaction a provider package wraps for the root
// package (quarry.NewTx): the name of the provider it belongs to and the
// transaction. A resource runs in it once its provider's database joins it
// (DB.Join).
type Transaction struct {
	Provider string
	Tx       Tx
}

// Rows are one result's rows as a provider reads them.
type Rows interface {
	filter.Rows
	// Documents names the result's columns the database reports as JSON
	// documents (PostgreSQL's json and jsonb), which a row scan decodes as
	// documents whatever the resource declares. Nil from a database that
	// reports no column types (SQLite).
	Documents() []string
}

// Resource is a resource's descriptor: what an executor knows of the table
// every request it runs reads. The root package builds it once, when the
// resource is built (quarry.New, and quarry.Resource.WithPaths for a
// view), and nothing writes it after.
type Resource struct {
	Table string
	// Columns are the columns the resource reads, in scan order: every row
	// handed to a sink holds these, in this order.
	Columns []string
	// Key are the key columns, in key order, and KeyTypes their types with
	// the storage each declares.
	Key      []string
	KeyTypes []core.TypeInfo
	// TableColumns are every column of the resource's type, in field
	// order, each with its type and the storage it declares: the table a
	// provider that holds its own rows declares (Declarer). Columns are
	// among them.
	TableColumns []Column
	// Tenant and Deleted are the tenant and soft-delete columns, "" for
	// none.
	Tenant  string
	Deleted string
	// Schema is the filter schema: the fields, system fields and relations
	// the composed filters name.
	Schema *filter.ResourceSchema
	// PatchRelations are the many-to-many relations the resource's patches
	// write that Schema does not hold, by field name: a field patched but
	// not filtered (`quarry:"patch"`), or a relation path a patch schema
	// was customized with. Schema holds every other relation a patch
	// writes, one a model declares (quarry.Related) included.
	PatchRelations map[string]*core.RelationSchema
	// Computed reports whether the resource reads a column through an
	// expression (quarry.ReadExpr).
	Computed bool
	// Unique are the unique constraints the resource declares
	// (quarry.Unique), which the application's migrations create: the
	// memory provider keeps an index for each, and every provider names a
	// violation by them (ConstraintError).
	Unique []Unique
	// References are the belongs-to relations the resource declares, by
	// field name: the rows its rows name, which an enforced reference's
	// foreign key holds.
	References []Reference
	// SQL is the SQL text the resource's statements are compiled around;
	// nil on a provider without a dialect.
	SQL *SQLResource
}

// Reference is a belongs-to a resource declares (quarry.BelongsTo): each
// of its rows names the row of Table whose Referenced columns hold what
// its Columns hold, paired by position.
type Reference struct {
	// Relation is the relation's field name.
	Relation   string
	Columns    []string
	Table      string
	Referenced []string
	// Tenant is Table's tenant column, which holds the naming row's tenant
	// (Resource.Tenant) when the reference holds the tenant: both tables
	// are tenant-scoped and the relation is not policy-scoped. "" when it
	// holds none.
	Tenant string
	// Enforced reports a reference the schema's foreign key holds, one
	// that is not quarry.Unenforced: the memory provider refuses a write
	// naming no row, or a row of another tenant, and the catalog check
	// requires the foreign key.
	Enforced bool
	// Inverse reports that the model declares the has-many over the same
	// columns (core.RelationSchema.Inverse), whose OnDelete decides what
	// deleting a row of Table does to the rows naming it. Without one,
	// such a delete is restricted, as a foreign key's default restricts it.
	Inverse bool
}

// Unique is a unique constraint a resource declares: its name, as the
// database names it, and its columns, in declared order.
type Unique struct {
	Name    string
	Columns []string
	// LiveOn is the deleted column of a constraint among the live rows
	// alone (quarry.LiveUnique), whose index is partial on it being NULL;
	// empty for one over every row.
	LiveOn string
}

// Violation is a statement's violation of a constraint as its driver
// reports it: the constraint's name where the database reports one, its
// columns where it reports them instead (SQLite's unique constraints), and
// the driver's error.
type Violation struct {
	Kind       core.ConstraintKind
	Constraint string
	Columns    []string
	Err        error
}

// ConstraintError is v, a violation by a write of r's table, as the error
// the write returns. A unique violation names the declared unique
// constraint (Unique) or the key it violates, each found by the database's
// name for it or, where the database reports columns and no name, by its
// columns: primary is the database's name of the key's constraint, "" when
// it is not known, as on a provider whose catalog was not read. A
// violation of anything else names what the database reports. index is
// the row of the write's batch that violated it, -1 when it is not known.
func (r *Resource) ConstraintError(v Violation, primary string, index int) *core.ConstraintError {
	err := &core.ConstraintError{Table: r.Table, Kind: v.Kind, Constraint: v.Constraint, Columns: v.Columns, Index: index, Err: v.Err}
	if v.Kind != core.ConstraintUnique {
		return err
	}
	for _, u := range r.Unique {
		named := v.Constraint != "" && v.Constraint == u.Name
		covered := v.Constraint == "" && SameColumns(v.Columns, u.Columns)
		if named || covered {
			err.Constraint, err.Columns = u.Name, slices.Clone(u.Columns)
			return err
		}
	}
	keyed := v.Constraint != "" && v.Constraint == primary
	keyCovered := v.Constraint == "" && SameColumns(v.Columns, r.Key)
	if keyed || keyCovered {
		err.Key, err.Constraint, err.Columns = true, "", slices.Clone(r.Key)
	}
	return err
}

// SameColumns reports whether a and b name the same columns, in any
// order: a unique index's columns hold one value however they are
// ordered.
func SameColumns(a, b []string) bool {
	if len(a) == 0 || len(a) != len(b) {
		return false
	}
	sortedA := slices.Sorted(slices.Values(a))
	sortedB := slices.Sorted(slices.Values(b))
	same := slices.Equal(sortedA, sortedB)
	return same
}

// Relations yields the relations res's statements reach, by field name:
// Schema's relation fields, then PatchRelations, in no order.
func (r *Resource) Relations() iter.Seq2[string, *core.RelationSchema] {
	relations := func(yield func(string, *core.RelationSchema) bool) {
		if r.Schema != nil {
			for name, f := range r.Schema.Fields {
				if f.Relation != nil && !yield(name, f.Relation) {
					return
				}
			}
		}
		for name, rel := range r.PatchRelations {
			if !yield(name, rel) {
				return
			}
		}
	}
	return relations
}

// Tables yields the tables res's statements name: its own, then each
// relation's (Relations) join table and target table, a table several
// relations name once for each.
func (r *Resource) Tables() iter.Seq[string] {
	tables := func(yield func(string) bool) {
		if !yield(r.Table) {
			return
		}
		for _, rel := range r.Relations() {
			if !yield(rel.JoinTable) {
				return
			}
			if rel.TargetTable != "" && !yield(rel.TargetTable) {
				return
			}
		}
	}
	return tables
}

// Column is one column of a resource's table and the type its values hold.
type Column struct {
	Name string
	Type core.TypeInfo
}

// Declarer is a provider's database that holds its tables itself rather
// than reading a schema the application created: the root package declares
// each resource's table to it as the resource is bound (quarry.New,
// quarry.Definition.Bind, quarry.Model.Bind), its relations' pair tables
// included.
// Declare declares res's table, with its key and every column of
// TableColumns, and the pair table of each many-to-many relation its
// Schema or PatchRelations hold, whose rows are keyed by every column.
// It is idempotent: a table already declared gains the columns it lacks.
// Resources on one table must agree on its key and on every column's
// type; a disagreement is refused and declares nothing.
type Declarer interface {
	Declare(res *Resource) error
}

// SQLResource is the SQL text a resource's descriptor carries for a
// provider with a dialect, rendered once for that dialect.
type SQLResource struct {
	// Projection selects Columns, each table-qualified and quoted, a
	// computed column through its expression, each under its own name.
	Projection string
	// Terms are Projection's terms, one per Columns entry in its order,
	// for a list that reads some of the columns (ListRequest.Columns).
	Terms []string
}

// ListRequest is a composed list or facets request.
type ListRequest struct {
	Resource *Resource
	// List is the composed list: its filter with the floor and policy
	// merged in, keyset, cursor, limit, search, count and facets, and the
	// scope its relations are reached under.
	List *filter.ComposedList
	// NoRows asks for no page, only the count and the facets the list
	// asks for (quarry.ListRequest.NoRows): no page statement or stage
	// runs, and neither do the includes and expansions, which have no
	// owners.
	NoRows bool
	// Include names the relation fields whose related keys the page
	// carries.
	Include []string
	// IncludeLimits is the per-owner cap of each included relation that
	// is not filter.DefaultMaxIncludePerRelation (quarry.IncludeKeys).
	IncludeLimits map[string]int
	// EstimateThreshold is the estimate below which an estimated total is
	// counted exactly (quarry.EstimateThreshold, quarry.ExactBelow).
	EstimateThreshold int64
	// Snapshot asks for every part of a list (page, count, facets and
	// includes) to read one snapshot of the database (quarry.OneSnapshot).
	Snapshot bool
	// Lock asks for the page's rows to be locked until the transaction the
	// request runs in ends (quarry.ForUpdate): a get's, which counts and
	// facets nothing. An executor whose writer holds every other writer off
	// for a transaction's life takes no lock of its own.
	Lock bool
	// Columns are the columns the page's rows hold, a subsequence of
	// Resource.Columns, for a list read under a field mask
	// (quarry.Resource.ListPartial): the mask's columns and the ones the
	// page needs, its key and keyset columns. Nil holds every column.
	Columns []string
	// Expand are the relations whose related rows the page carries beside
	// their keys; none of them is in Include.
	Expand []Expansion
	// Catalog is what the database's catalog declares of the tables the
	// request's statements name, as the provider's check read it: a SQL
	// executor compiles for its dialect typed by it
	// (filter.Dialect.WithCatalog). Nil where the provider reads no
	// catalog, or has read none yet.
	Catalog core.Catalog
	// Op is the operation the list's stages report under: the verb that
	// composed it, quarry.Resource.Get's OperationGet for a get; empty for
	// a list (Operation).
	Op core.Operation
	// Keys are the keys a keyed read names, each once and as the key
	// columns hold them: a get's, whose filter holds the request's rows to
	// them too. An executor may read each key's row by its key in place of
	// reading the table, and must answer exactly the rows the filter
	// selects among them. Nil for a list.
	Keys []core.Key
}

// IncludeLimit is the per-owner cap of the included relation field:
// IncludeLimits', or filter.DefaultMaxIncludePerRelation.
func (r ListRequest) IncludeLimit(field string) int {
	limit, ok := r.IncludeLimits[field]
	if !ok {
		return filter.DefaultMaxIncludePerRelation
	}
	return limit
}

// Operation is the operation the list's stages report under: Op, or
// OperationList for a list.
func (r ListRequest) Operation() core.Operation {
	if r.Op == "" {
		return core.OperationList
	}
	return r.Op
}

// Expansion is a relation a list expands (quarry.Expandable): the related
// keys of the page's rows, read as an include of Relation is read and
// capped at PerOwner keys an owner, and the rows of Target those keys
// name. An executor reads both from the page's keys (ListSink.Keys) and
// one snapshot, hands the rows, of Columns, to ListSink.Expanded and the
// keys to ListSink.Include.
type Expansion struct {
	// Relation is the relation as an include reads it, its name the
	// field's ExternalName: the resource's has-many or many-to-many field,
	// or for a belongs-to a relation of the owner's key with the target's
	// key its foreign key holds, through the owner's own table.
	Relation *filter.FieldSchema
	// Target is the related resource's descriptor.
	Target *Resource
	// Columns are the columns the related rows hold, a subsequence of
	// Target.Columns holding its key; nil holds every column.
	Columns []string
	// PerOwner is the most related keys, and rows, an owner carries.
	PerOwner int
}

// QueryRequest is a statement of the application's own over the resource's
// table, selecting its Columns (quarry.Resource.QueryStatement).
type QueryRequest struct {
	Resource *Resource
	SQL      string
	Args     []any
}

// UpdateRequest is a composed update.
type UpdateRequest struct {
	Resource *Resource
	// Where selects the target rows: the floor a list in the same scope
	// reads (the tenant, live rows, the policy), ANDed with the target.
	Where *filter.FilterAST
	// Keys are the target's keys, each normalized to its key columns'
	// types, when the target is keys; nil when it is a filter.
	Keys []core.Key
	// Relations is the scope Where's relation predicates and the patch's
	// relation changes reach related rows under.
	Relations filter.RelationScope
	Patch     *patch.ParsedPatch
	Options   UpdateOptions
	// MaxRows bounds a filter target, when Keys is nil: the executor reads
	// at most MaxRows+1 of its rows, under the lock it takes, before it
	// writes, and refuses the update with quarry.ErrTooManyRows when it
	// finds more, as it does an update that would write more. Positive for
	// a filter target; a key target names a row a key, and the resource
	// bounds its keys before composing it.
	MaxRows int
	// Catalog types the update's statements (ListRequest.Catalog).
	Catalog core.Catalog
	// Operation is the operation the update's stages are reported under:
	// a replace's (core.OperationReplace), or core.OperationUpdate when it
	// is empty.
	Operation core.Operation
	// Judged asks the executor to hand the sink the target rows as they
	// stand, under the update's lock and before anything is written, and
	// to stop when the sink refuses them (UpdateSink.Judge).
	Judged bool
}

// Op is the operation the update's stages are reported under
// (UpdateRequest.Operation).
func (r UpdateRequest) Op() core.Operation {
	if r.Operation == "" {
		return core.OperationUpdate
	}
	return r.Operation
}

// ErrTooManyRows is a write whose target holds more rows than its bound
// (UpdateRequest.MaxRows), refused with nothing written, or a get of more
// keys than one page reads (quarry.ErrTooManyRows).
var ErrTooManyRows = errors.New("more rows than the call's bound")

// TooManyRows is ErrTooManyRows for an update of table bounded at max rows.
func TooManyRows(table string, max int) error {
	err := fmt.Errorf("quarry: %s: the target holds more than %d rows: %w", table, max, ErrTooManyRows)
	return err
}

// UpdateOptions are what an update writes beyond its patch.
type UpdateOptions struct {
	// SkipUnchanged writes only the target rows the patch's columns change.
	SkipUnchanged bool
	// Sets are columns the update writes as its own change, beyond the
	// patch: a soft delete's deleted column at its instant, a restore's
	// cleared. Unlike a stamp, each is a column the update assigns, so an
	// update whose patch assigns none still writes, stamps and counts the
	// rows it reaches, and SkipUnchanged compares it.
	Sets []Set
	// Stamps are the columns stamped on every update that writes one, each
	// named once, in the order the resource composed them: the declared
	// UpdatedAt column, then the caller's.
	Stamps []Stamp
	// Increments are integer columns moved one up on every update that
	// writes a column, in the order they were named.
	Increments []string
}

// Set is a column an update writes as its own change
// (patch.WithSetTimestamp, patch.WithSetNull): to NULL when Null, else to
// the instant At.
type Set struct {
	Column string
	At     time.Time
	Null   bool
}

// Stamp is the column an update stamps and what it stamps it with: At, or
// SQL, an expression the database evaluates (the server's, trusted) when
// it is set. A positive Step stamps the later of At and the stamp the row
// holds plus Step (patch.WithMonotonicTimestamp), as the declared
// UpdatedAt column is stamped on every update.
type Stamp struct {
	Column string
	At     time.Time
	SQL    string
	Step   time.Duration
}

// UpdateBatchRequest is a composed update batch.
type UpdateBatchRequest struct {
	Resource *Resource
	// Rows are the batch's rows in key order, their keys distinct as the
	// provider's database holds them.
	Rows []BatchRow
	// Relations is the scope every row's Where reaches related rows under.
	Relations filter.RelationScope
	// MaxParameters bounds the parameters of each statement an executor
	// that binds parameters sends; zero is its own default.
	MaxParameters int
	Options       UpdateOptions
	// Catalog types the batch's statements (ListRequest.Catalog).
	Catalog core.Catalog
}

// BatchRow is one row of an update batch: its key, its column patch, and
// the filter selecting it, the batch's floor and policy and the row's own
// policy ANDed with its key.
type BatchRow struct {
	Key   core.Key
	Patch *patch.ParsedPatch
	Where *filter.FilterAST
}

// InsertRequest is a composed insert: the rows a create writes.
type InsertRequest struct {
	Resource *Resource
	// Columns are the columns the insert writes, each once, every row's
	// values in their order: each of Resource.TableColumns the rows write,
	// the key's and the tenant's among them unless the database fills the
	// key (DatabaseKeys). A column left out takes the database's default,
	// which RETURNING reads back.
	Columns []string
	// Rows are the rows, in the create's order: a value per Columns entry,
	// each of its column's type as a patch writes it, nil for NULL.
	Rows [][]any
	// Stamps are the columns the database stamps every row with, each by
	// its expression (Stamp.SQL), written after Columns: a stamp at a time
	// is a value of Rows. Only a provider that evaluates SQL is handed one
	// (StampSQL).
	Stamps []Stamp
	// Relations are the many-to-many relations whose pairs the insert
	// writes for its rows, after them and in their transaction, in the
	// order the create named them.
	Relations []InsertRelation
	// RelationScope is the scope the pairs are written under: the tenant
	// a tenant-scoped pair table's pairs are written for, and the targets
	// the insert may relate, a pair to any other skipped as a membership
	// add skips it. Admit's relation predicates reach related rows under
	// it too.
	RelationScope filter.RelationScope
	// Admit is the floor and the policy of the create's scope, which every
	// inserted row must pass as a list in that scope would read it: the
	// rows are read back under it once their pairs are written, in the
	// insert's transaction (InsertSink.Reread), and the sink refuses the
	// insert when one is missing (InsertSink.Admitted). Nil when the scope
	// holds no policy.
	Admit *filter.FilterAST
	// MaxParameters bounds the parameters of each statement an executor
	// that binds parameters sends; zero is its own default.
	MaxParameters int
	// Catalog types the insert's statements (ListRequest.Catalog).
	Catalog core.Catalog
	// SkipConflicts are the columns of the key or of a unique constraint
	// the resource declares (Resource.Unique), in declared order: a row
	// whose values of them a row of the table holds is skipped, ON
	// CONFLICT (columns) DO NOTHING, as is a row an earlier one of the
	// request wrote them for. The insert then writes, pairs and rereads the
	// other rows alone (InsertSink.Keys), and a row that violates another
	// constraint fails it as ever. Nil skips no row.
	SkipConflicts []string
}

// HasPairs reports whether a row names a target of one of the insert's
// relations: the insert writes pairs.
func (r InsertRequest) HasPairs() bool {
	for _, rel := range r.Relations {
		if rel.HasPairs() {
			return true
		}
	}
	return false
}

// InsertRelation is one relation an insert writes pairs of: each row's
// targets, as patch.RelationPatchOp.Values holds them, by the row's
// position in InsertRequest.Rows, nil for a row that names none.
type InsertRelation struct {
	Field   string
	Schema  *core.RelationSchema
	Targets [][]any
}

// HasPairs reports whether a row names a target: an insert writes pairs
// of r.
func (r InsertRelation) HasPairs() bool {
	for _, targets := range r.Targets {
		if len(targets) > 0 {
			return true
		}
	}
	return false
}

// Pairs are r's pairs of owners, the request's rows' keys in its order
// (InsertSink.Keys): a row the insert skipped (InsertRequest.SkipConflicts),
// whose owner is nil, pairs nothing.
func (r InsertRelation) Pairs(owners []core.Key) (patch.RelationPairs, error) {
	if len(owners) != len(r.Targets) {
		err := fmt.Errorf("relation %s: %d owners for %d rows", r.Field, len(owners), len(r.Targets))
		return patch.RelationPairs{}, err
	}
	pairs := patch.RelationPairs{Field: r.Field, Schema: r.Schema}
	for i, owner := range owners {
		if owner == nil {
			continue
		}
		pairs.Owners = append(pairs.Owners, owner)
		pairs.Targets = append(pairs.Targets, r.Targets[i])
	}
	return pairs, nil
}

// Written are owners, the request's rows' keys (InsertSink.Keys), less
// the rows the insert skipped: the keys of the rows it wrote.
func Written(owners []core.Key) []core.Key {
	written := slices.DeleteFunc(slices.Clone(owners), func(k core.Key) bool {
		skipped := k == nil
		return skipped
	})
	return written
}

// DatabaseKeys reports whether the database fills the rows' keys: a key
// column is not among Columns.
func (r InsertRequest) DatabaseKeys() bool {
	for _, k := range r.Resource.Key {
		if !slices.Contains(r.Columns, k) {
			return true
		}
	}
	return false
}

// InsertSink keeps an insert's rows.
type InsertSink interface {
	// Inserted scans the rows one statement inserted, of the resource's
	// Columns: the request's rows from first on, as many as the statement
	// wrote, in their order when the database fills their keys
	// (InsertRequest.DatabaseKeys) and in any order otherwise, when the
	// sink matches each to its row by key. An insert that skips conflicts
	// (InsertRequest.SkipConflicts) leaves out the rows it skipped, so a
	// sink matches each row it scans to its request by its key, or, where
	// the database fills the keys, by its values of the conflict's columns.
	// Each call is the next part.
	Inserted(first int, rows Rows) error
	// Keys are the keys of the rows Inserted scanned, in the request's
	// order, each as its row holds it, normalized to the key columns'
	// types: the owners of the insert's pairs. A row the insert skipped
	// (InsertRequest.SkipConflicts) has none, nil in its place (Written).
	Keys() ([]core.Key, error)
	// RelationRows counts pairs the insert wrote.
	RelationRows(int64)
	// Reread scans inserted rows read again once their pairs are written,
	// under InsertRequest.Admit when the insert has one, otherwise because
	// a computed column may read the pairs (Resource.Computed): each
	// replaces the row Inserted scanned with its key, in any order.
	Reread(rows Rows) error
	// Admitted refuses the insert unless Reread scanned every row it
	// wrote, for an insert under InsertRequest.Admit: a row the read did
	// not return is one the scope's policy refuses. The executor asks it
	// once the reread has run, inside the insert's transaction, and
	// returns its error, so nothing is kept.
	Admitted() error
	// Reset discards every part the sink kept (UpdateSink.Reset).
	Reset()
}

// DeleteRequest is a composed delete: the rows a hard delete removes.
type DeleteRequest struct {
	Resource *Resource
	// Where selects the target rows: the floor a list in the same scope
	// reads, ANDed with the target (UpdateRequest.Where).
	Where *filter.FilterAST
	// Keys are the target's keys, each normalized to its key columns'
	// types, when the target is keys; nil when it is a filter.
	Keys []core.Key
	// Relations is the scope Where's relation predicates reach related
	// rows under.
	Relations filter.RelationScope
	// MaxRows bounds a filter target, as UpdateRequest.MaxRows does: the
	// executor reads at most MaxRows+1 of its rows, under the lock it
	// takes, and refuses the delete with quarry.ErrTooManyRows, deleting
	// nothing, when it finds more.
	MaxRows int
	// Catalog types the delete's statements (ListRequest.Catalog).
	Catalog core.Catalog
	// Tables are what deleting a table's rows removes with them and does
	// to the rows that reference them, by table: the resource's own
	// table's, and each table a cascade (core.DeleteCascade) reaches from
	// it. Every provider removes the resource's own table's pairs (Pairs);
	// the memory provider carries every table's rules out, and the SQL
	// providers leave them to the schema's foreign keys, which the catalog
	// check holds to the declared rules.
	Tables map[string]TableDelete
}

// Pairs are the many-to-many relations whose pairs the delete removes for
// the rows it deletes, before it deletes them (TableDelete.Pairs of the
// resource's table). A pair table's tenant column holds Relations.Tenant.
func (r DeleteRequest) Pairs() []*core.RelationSchema {
	pairs := r.Tables[r.Resource.Table].Pairs
	return pairs
}

// TableDelete is what deleting rows of one table removes with them and
// does to the rows that reference them.
type TableDelete struct {
	// Tenant is the table's tenant column, "" for a global table. A
	// has-many whose TenantColumn is set pairs it with that column: the
	// rows referencing a deleted row are its tenant's, as the foreign key
	// that pairs the tenants reaches them.
	Tenant string
	// Pairs are the table's many-to-many relations a deleted row's pairs
	// are removed from: those its resource's patches write
	// (quarry.Writable), in field order.
	Pairs []*core.RelationSchema
	// Children are the table's has-many relations whose OnDelete acts on
	// the rows, every one but an Orphan, in name order: the rows of each
	// JoinTable whose SourceColumns hold a deleted row's OwnerColumns
	// refuse the delete, are deleted as rows of their own table are, or
	// are set to NULL, by its OnDelete.
	Children []*core.RelationSchema
}

// LockSink keeps the keys of the rows a write's first statement locks:
// an update's Current or Lock, a delete's Lock. The write's later
// statements reach those rows and no other (sqlplan.Bound), so a row that
// comes to match the write after that statement ran is not the write's,
// and none is locked out of the key order the first statement locked in.
type LockSink interface {
	// Locked scans the rows a write's Lock returned: the key columns
	// (Resource.Key), in key order, of each row it locked.
	Locked(Rows) error
	// LockedKeys are the keys of the rows the write's first statement
	// locked, normalized to the key columns' types: the rows Locked
	// scanned, or the rows an update's Current read (UpdateSink.Targets).
	LockedKeys() ([]core.Key, error)
}

// DeleteSink keeps a delete's rows.
type DeleteSink interface {
	LockSink
	// Deleted scans the rows the delete removed, of the resource's
	// Columns, as they stood, in any order. Each scan replaces the rows
	// scanned before it.
	Deleted(Rows) error
	// Judge refuses the rows Deleted scanned, before the delete commits:
	// an error it returns fails the delete, which deletes nothing, as it
	// returns it.
	Judge() error
	// RelationRows adds n, how many pairs the delete removed
	// (DeleteRequest.Pairs).
	RelationRows(n int64)
	// Reset discards the rows the sink kept (UpdateSink.Reset).
	Reset()
}

// ListSink keeps a list's results and builds its page.
type ListSink interface {
	// Page scans the page's rows: up to the list's limit plus one, in the
	// keyset's order, or its reverse for a backward cursor.
	Page(Rows) error
	// Count keeps the size of the population the list matches without its
	// cursor, when it counts.
	Count(int64)
	// Estimate keeps the planner's estimate of that size, in place of a
	// count, for an estimated total at or above the list's
	// EstimateThreshold.
	Estimate(int64)
	// Facets keeps the population's facet counts, when the list asks for
	// them.
	Facets([]filter.FacetResult)
	// Keys builds the page from the rows Page scanned and returns its rows'
	// keys, normalized to the key columns' types, for the list's includes
	// and expansions: none when the list includes and expands nothing or
	// the page holds no row. An executor that reads includes calls it once
	// the page's rows are read.
	Keys() ([]core.Key, error)
	// Include keeps the related keys of one relation field the list
	// includes or expands, by owner key.
	Include(field string, rows filter.IncludeRows)
	// Expanded scans the related rows of one relation field the list
	// expands: the rows of its Expansion's target, of the expansion's
	// columns, in any order.
	Expanded(field string, rows Rows) error
	// Reset discards everything the sink kept, for an executor that reads
	// a one-snapshot list again from its start after the database aborted
	// its transaction (quarry.ErrSerialization).
	Reset()
}

// QuerySink keeps the rows of a statement of the application's own.
type QuerySink interface {
	Rows(Rows) error
}

// UpdateSink keeps an update's rows. Each scan replaces the rows the same
// method scanned before it.
type UpdateSink interface {
	LockSink
	// Targets scans every target row the update's filter selects as it
	// stands before the update writes, the rows it will leave among them:
	// for an executor that reads the targets apart from the rows it writes.
	Targets(Rows) error
	// Changed scans the rows the update wrote, as it left them.
	Changed(Rows) error
	// Unchanged scans target rows the update left as they were.
	Unchanged(Rows) error
	// Split ends the reads that decide the update's targets, before its
	// relation changes: the changed rows are Changed's, the unchanged ones
	// Unchanged's, then Targets' whose keys none of Changed's rows hold.
	Split() error
	// Keys are the keys of the changed and the unchanged rows, once Split,
	// normalized to the key columns' types: the owners of the update's
	// relation changes.
	Keys() (changed, unchanged []core.Key, err error)
	// RelationRows counts junction rows the relation changes touched.
	RelationRows(int64)
	// Judge refuses the target rows of a request that asks
	// (UpdateRequest.Judged) before the update writes them: the rows
	// Targets read, or, for an update whose owner statement writes no
	// column and reads them itself, the rows Unchanged read. The executor
	// calls it once, while the update's lock holds the rows, and returns its
	// error with nothing written.
	Judge() error
	// Moved makes the unchanged rows of owners changed rows (Keys): the
	// update's relation changes moved their memberships, which writes the
	// row (patch.ComposedPatch.Touch), though it wrote none of their
	// columns.
	Moved(owners []core.Key) error
	// Touched scans the rows the update's touch (patch.ComposedPatch.Touch)
	// wrote, rows Moved made changed, as it left them: each replaces the
	// changed row of its key.
	Touched(Rows) error
	// Reset discards everything the sink kept, for an executor that runs
	// the update again from its start after the database aborted its
	// transaction (quarry.ErrSerialization).
	Reset()
}

// BatchSink keeps an update batch's rows. An executor may run the batch in
// parts, such as statements bounded by their parameters.
type BatchSink interface {
	// Targets scans the target rows of one part, the rows with keys keys
	// the rows' filters select, as they stand before the batch writes. Each
	// call is the next part, numbered from zero.
	Targets(keys []core.Key, rows Rows) error
	// Check refuses the targets when a part's rows are not exactly its
	// keys, before the batch writes (quarry.ErrUpdateBatchTargets).
	Check() error
	// Changed scans the rows the batch wrote of part, as it left them.
	Changed(part int, rows Rows) error
	// Split ends the batch's reads: each part's unchanged rows are its
	// targets whose keys none of its changed rows hold.
	Split() error
	// Reset discards every part the sink kept, for an executor that runs
	// the batch again from its start (UpdateSink.Reset).
	Reset()
}

// Executor runs composed requests. A list's or a facets request's reads
// may run in whatever order and round trips the executor chooses, each in
// its own snapshot unless it runs in a transaction that holds one. A list
// that asks for one snapshot (ListRequest.Snapshot) reads every part from
// one: outside a transaction, in a read of the executor's own that holds
// one; in a transaction, there when the transaction holds one snapshot for
// its life, and otherwise it is refused with quarry.ErrSnapshotIsolation
// before any of its rows reach the sink. An update or a batch runs in one
// transaction, or under a savepoint of the transaction the executor runs
// in, settled only once every row has scanned: an error means nothing it
// wrote is kept, unless errors.Is(err, quarry.ErrCommitUnknown). An insert
// and a delete run alike. A write the database refuses for violating a
// constraint fails with a *core.ConstraintError under the failed stage's
// error (Resource.ConstraintError). Under a
// savepoint the transaction keeps what it wrote before, unless the
// database aborted it whole, as CockroachDB's 40001 does once it has read
// or written.
type Executor interface {
	Reader
	Query(ctx context.Context, req QueryRequest, sink QuerySink) error
	Update(ctx context.Context, req UpdateRequest, sink UpdateSink) error
	UpdateBatch(ctx context.Context, req UpdateBatchRequest, sink BatchSink) error
	// Insert inserts the request's rows; a request of no rows writes
	// nothing.
	Insert(ctx context.Context, req InsertRequest, sink InsertSink) error
	Delete(ctx context.Context, req DeleteRequest, sink DeleteSink) error
	// Atomic runs compose, requests a caller composes from what earlier
	// ones returned, as one write of table's: in one transaction, or under
	// one savepoint of the transaction the executor runs in, settled once
	// compose returns. compose runs its requests on exec, which runs each
	// in that transaction directly, under no savepoint of its own: an error
	// compose returns, a request's included, means nothing any of them
	// wrote is kept, unless errors.Is(err, quarry.ErrCommitUnknown). The
	// begin and the settling of the transaction or savepoint are stages of
	// a transaction request of table (core.OperationTransaction). A
	// provider that runs its own transactions again (CockroachDB) runs
	// compose again from the start, exec reporting the attempt
	// (Request.Attempt).
	Atomic(ctx context.Context, table string, compose func(ctx context.Context, exec Executor) error) error
}

// DB is a provider's database, which runs requests outside a transaction.
type DB interface {
	Executor
	// Begin begins a transaction the caller settles (quarry.Provider.Begin),
	// the attempt-th run of an application's transaction (Attempts; 1 for
	// one that never runs again): its begin, commit and rollback, and every
	// request in it (Join), report that attempt (Request.Attempt). The
	// transaction is not bound to ctx's cancellation: it lasts until Commit
	// or Rollback. A failure names the stage it failed at
	// (quarry.StatementFailed): the begin, or PostgreSQL's acquire.
	Begin(ctx context.Context, attempt int) (Tx, error)
	// Attempts runs attempt, an application's transaction from its Begin
	// to its end (quarry.Provider.Transact), again while attempt says
	// another run may pass, under the policy the database runs its own
	// transactions again by (CockroachDB's retry policy), each run handed
	// its number from 1; a database with none runs it once.
	Attempts(ctx context.Context, attempt func(n int) (again bool, err error)) error
	// Join is the executor that runs requests in tx, a transaction Begin
	// began or a provider package wrapped (Transaction), configured as the
	// database is: a resource in a transaction (quarry.Resource.In) runs as
	// its provider runs, whichever of the provider's transactions it is.
	Join(tx Tx) (Executor, error)
}

// Tx is a transaction a caller holds and settles. Requests run in it
// through the executor its provider's database joins to it (DB.Join),
// configured as that database is. Rollback of a transaction already
// settled does nothing and returns nil. Commit's and Rollback's errors are
// the causes, the commit's or the rollback's stage's end, which quarry.Tx
// names (quarry.StatementFailed): sqlexec, which reports those stages for
// the SQL providers, cannot. A COMMIT whose outcome is unknown wraps
// quarry.ErrCommitUnknown.
type Tx interface {
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Compose is p composed for any executor under o's writes beyond the
// patch: the sets, the stamps and the increments, in the order they were
// named (patch.ComposePatch). An executor renders it (patch.ComposedPatch.SQL),
// or applies it to each target's stored values (patch.ComposedPatch.Apply).
func (o UpdateOptions) Compose(p *patch.ParsedPatch) (*patch.ComposedPatch, error) {
	var opts []patch.PatchSQLOption
	for _, set := range o.Sets {
		if set.Null {
			opts = append(opts, patch.WithSetNull(set.Column))
			continue
		}
		opts = append(opts, patch.WithSetTimestamp(set.Column, set.At))
	}
	for _, stamp := range o.Stamps {
		switch {
		case stamp.SQL != "":
			opts = append(opts, patch.WithAutoTimestampSQL(stamp.Column, stamp.SQL))
		case stamp.Step != 0:
			opts = append(opts, patch.WithMonotonicTimestamp(stamp.Column, stamp.At, stamp.Step))
		default:
			opts = append(opts, patch.WithAutoTimestampAt(stamp.Column, stamp.At))
		}
	}
	for _, column := range o.Increments {
		opts = append(opts, patch.WithIncrement(column))
	}
	compose, err := patch.ComposePatch(p, opts...)
	return compose, err
}

// CheckUpdate refuses an update that assigns a key column or the tenant
// column, to a row whose columns it writes or to one whose memberships it
// moves (patch.ComposedPatch.Touch). New refuses a patch path over either,
// so only a server column (quarry.Stamp, quarry.Increment) can name one
// here; every executor holds every update to the rule before it runs one,
// and an update that assigns nothing and changes no membership is never
// refused.
func (r *Resource) CheckUpdate(update *patch.ComposedPatch) error {
	err := r.checkIdentity(update, "update")
	if err != nil {
		return err
	}
	moves := update.RelationOps()
	if len(moves) == 0 {
		return nil
	}
	// A row whose memberships the update moves is written by its touch.
	err = r.checkIdentity(update.Touch(), "update")
	return err
}

// CheckBatchRow refuses a row of an update batch that the batch cannot
// write as one keyed row: one that changes relations, one that writes a
// member of a JSON document the stored row must decide (a batch locks and
// checks its rows by key alone; which operation a row's document fails is
// a single update's to report), and one that assigns an identity column
// (CheckUpdate).
func (r *Resource) CheckBatchRow(key core.Key, update *patch.ComposedPatch) error {
	relationOps := update.RelationOps()
	if len(relationOps) != 0 {
		err := fmt.Errorf("quarry: %s: update batch relation mutations are unsupported", r.Table)
		return err
	}
	preconditions := update.Preconditions()
	if len(preconditions) != 0 {
		refused := core.NewError(patch.ECodeOpNotSQLCompilable, fmt.Sprintf("row %v: a batch update does not compile an operation below a JSON document field that the stored row must decide; update the row with BuildUpdate", key),
			core.WithPath(preconditions[0].Path))
		return refused
	}
	err := r.checkIdentity(update, "update batch")
	return err
}

func (r *Resource) checkIdentity(update *patch.ComposedPatch, builder string) error {
	for _, column := range update.Columns() {
		if slices.Contains(r.Key, column) || (r.Tenant != "" && column == r.Tenant) {
			err := fmt.Errorf("quarry: %s: %s cannot change identity column %s", r.Table, builder, column)
			return err
		}
	}
	return nil
}
