//go:build integration

package corpus

import (
	"fmt"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// The capability matrix (docs/capabilities.md): what a request asks of a
// provider, against each engine, each cell linking the cases that execute
// it there. A case declares the capabilities it executes (sqlCase.covers),
// and a capability declares the engines that do not implement it
// (capabilityRow.support). A case that asserts a refusal asks the
// declaration whether to expect one (sqlBackend.supports) instead of
// naming an engine, so the matrix cannot claim what an engine does not do.

// Capability is a row of the capability matrix, as the matrix names it.
type Capability string

// Support is what an engine does with a capability.
type Support string

const (
	// Implemented means the engine runs the capability as the guides
	// describe.
	Implemented Support = "implemented"
	// Experimental means the engine runs it under a contract that may
	// still change.
	Experimental Support = "experimental"
	// Unsupported means the engine refuses it before anything runs.
	Unsupported Support = "unsupported"
)

// The capabilities that are neither a field type's filters (filterOn) nor
// a JSON Patch operation (patchOp).
const (
	Logical       Capability = "`$and`, `$or`, `$not`"
	JSONPaths     Capability = "Declared JSON paths"
	SortsAndPages Capability = "Sorts and keyset pages, both ways"
	CompositeKeys Capability = "Composite primary keys"
	NetworkKeys   Capability = "Primary keys of inet or cidr values"
	IntervalKeys  Capability = "Primary keys of interval values"
	EnumColumns   Capability = "Database enum columns (`storage:\"enum\"`), keys among them"
	Totals        Capability = "Totals (`include_total`)"
	// EstimatedTotals is the planner's estimate on PostgreSQL, and the
	// count on every other engine.
	EstimatedTotals Capability = "Estimated totals (`include_total=estimated`)"
	// Counts is a list's total alone, which equals the list's, and a
	// count bounded at n rows.
	Counts         Capability = "Counts alone, bounded or not (`Resource.Count`, `quarry.UpTo`)"
	Search         Capability = "Substring search (`search`)"
	LanguageSearch Capability = "Stemmed full-text search (`SearchLanguage`)"
	Facets         Capability = "Terms and range facets"
	RelationFacets Capability = "Relation facets"
	PathFacets     Capability = "JSON path facets"
	Includes       Capability = "Includes (`include`)"
	Expansions     Capability = "Expansions (`expand`)"
	FieldMasks     Capability = "Field masks (`fields`)"
	ListBodies     Capability = "A list in a POST body"
	OneSnapshot    Capability = "One snapshot per list (`quarry.OneSnapshot`)"
	// Gets is a get's rows by key, reached as a list in its scope reaches
	// them.
	Gets         Capability = "Rows by key (`Resource.Get`, `Resource.GetMany`)"
	GetRelations Capability = "Includes and expansions of a get's rows (`quarry.Row`)"
	GetMasks     Capability = "Field masks of a get (`Resource.GetPartial`)"
	// Existence is whether a get would find a key's row, read without
	// the row.
	Existence Capability = "Existence by key, as a get finds the row (`Resource.Exists`)"
	// Creates is a created row's composition: its request's members, its
	// defaults, its tenant and its stamps.
	Creates       Capability = "Rows from a create body or the server's, with their defaults (`Resource.Create`)"
	CreateBatches Capability = "Batches of rows, refused whole before any statement (`Resource.ParseCreateBatch`)"
	GeneratedKeys Capability = "Keys a generator gives (`quarry.GeneratedKeys`)"
	// NamedOrGeneratedKeys is a created row's key named by its request or
	// given by the generator, one batch mixing both.
	NamedOrGeneratedKeys Capability = "Keys a create names or a generator gives (`quarry.ClientOrGeneratedKeys`)"
	CreateRelations      Capability = "The pairs of a created row's many-to-many relations"
	// CreatePolicies is a create held to its scope's policy: its rows read
	// back with their pairs, and refused unless the policy admits each.
	CreatePolicies Capability = "Rows the scope's policy admits, read back with their pairs (`quarry.Scope.Policy`)"
	// Upserts is a create's rows that conflict on its target, the key or
	// a declared unique constraint, left as they stand or merged into
	// under the create's scope, in one transaction.
	Upserts Capability = "Rows that conflict on the key or a unique constraint left or merged (`quarry.OnConflict`)"
	// Replaces is a row written whole: the members a body names, the
	// writable members it leaves out reset, its relations set exactly.
	Replaces Capability = "Rows replaced from a body or the server's row, absent members reset (`Resource.Replace`)"
	// ReplaceHolds is a replace body's members the replace does not write,
	// held to the stored row under its lock.
	ReplaceHolds Capability = "Members a replace does not write, held to the stored values (E2092)"
	// Deletes is a delete of rows by keys or a filter: soft-deleted, the
	// deleted column and UpdatedAt stamped, on a resource with a deleted
	// column; the keys it reaches no row of missing.
	Deletes Capability = "Rows soft-deleted by keys or a filter, the keys of none missing (`Resource.Delete`)"
	// HardDeletes is a delete that removes rows and their pairs.
	HardDeletes Capability = "Rows deleted with their pairs, soft-deleted rows purged (`quarry.Hard`)"
	// DeleteRules is what a hard delete does to a has-many's rows, and the
	// rule held to the schema's foreign key.
	DeleteRules Capability = "A has-many's rows restricted, cascaded, set to NULL or left (`quarry.OnDelete`)"
	// Restores is soft-deleted rows brought back.
	Restores        Capability = "Soft-deleted rows brought back, live rows left unchanged (`Resource.Restore`)"
	MergePatch      Capability = "Merge Patch"
	DocumentMembers Capability = "Document members (`/attrs/color`)"
	RelationWrites  Capability = "Relation membership changes"
	Batches         Capability = "Batches (`Resource.UpdateBatch`)"
	SkipUnchanged   Capability = "Skipping unchanged rows (`quarry.SkipUnchanged`)"
	Judges          Capability = "Rows judged before they are written (`quarry.Judge`)"
	Findings        Capability = "Broken constraints left to the judge (`quarry.WithPatchFindings`)"
	Stamps          Capability = "Stamps (`quarry.Stamp`)"
	DatabaseStamps  Capability = "Stamps the database evaluates (`quarry.StampSQL`)"
	Counters        Capability = "Counters (`quarry.Increment`)"
	Lifecycle       Capability = "Lifecycle columns (`quarry.UpdatedAt`)"
	Versions        Capability = "Version columns every change moves (`quarry.VersionColumn`)"
	WriteLimits     Capability = "Row bounds (`quarry.WriteLimits`, `quarry.WithLimits`)"
	// UniqueConstraints is a declared unique constraint: a write's
	// conflict with it, or with the key, reported alike by every provider,
	// and its declaration checked against the catalog.
	UniqueConstraints Capability = "Unique constraints and conflicts (`quarry.Unique`, `quarry.ErrConflict`)"
	// LiveUniqueConstraints is a unique constraint among the live rows
	// alone: a soft-deleted row's values free for another row, a restore
	// that would duplicate a live row's refused, an upsert conflicting
	// with live rows alone, and its partial index checked against the
	// catalog.
	LiveUniqueConstraints Capability = "Unique constraints among the live rows alone (`quarry.LiveUnique`)"
	// References is a belongs-to's foreign key: a write naming no row of
	// the target, or another tenant's, refused, and a hard delete of a row
	// one names restricted, by the schema's foreign key, held to the
	// declaration by the catalog check.
	References    Capability = "The rows a belongs-to names held to exist, in the writer's tenant (`quarry.BelongsTo`, `quarry.Unenforced`)"
	Tenants       Capability = "Tenants (`quarry.TenantColumn`)"
	SoftDeletes   Capability = "Soft-deleted rows (`quarry.DeletedColumn`)"
	FieldPolicies Capability = "Field policies (`filter.PolicyConstraint`)"
	Memberships   Capability = "Membership policies"
	RawPolicies   Capability = "Raw SQL policies (`filter.PolicyConstraint.RawSQL`)"
	ProviderTx    Capability = "The provider's (`Provider.Begin`, `Resource.In`)"
	ApplicationTx Capability = "The application's own (`quarrysql.Tx`, `quarrypgx.Tx`, `quarrycrdb.Tx`)"
	LockingReads  Capability = "Locking reads (`quarry.ForUpdate`)"
	Transact      Capability = "Transactions run again on a serialization failure (`Provider.Transact`)"
	// RowTags is a row's state named for its ETag: alike for every read
	// of one state on every provider, and by the keys the scope relates.
	RowTags Capability = "Row tags (`rowtag.Version`, `rowtag.Digest`, an application's `exchange.Tagger`)"
	// ConditionalWrites is a write held to the If-Match and If-None-Match
	// its request names, against the state it replaces.
	ConditionalWrites Capability = "Writes under `If-Match` and `If-None-Match` (`exchange.Conditional`)"
	SQLBuilders       Capability = "SQL builders (`Resource.BuildList`, `Resource.BuildFacets`, `Resource.IncludeQueries`, `Resource.Page`, `Resource.PagePointers`, `Resource.ListQuery`, `Resource.BuildGet`, `Resource.BuildExists`, `Resource.BuildCount`, `Resource.BuildCreate`, `Resource.BuildUpdate`, `Resource.BuildReplace`, `Resource.BuildUpdateBatch`, `Resource.BuildDelete`, `Resource.BuildRestore`)"
	Statements        Capability = "The application's own statements (`Resource.QueryStatement`)"
	ComputedColumns   Capability = "Computed columns (`quarry.ReadExpr`)"
	DatabaseFills     Capability = "Columns the database fills (`quarry.DatabaseKeys`, `quarry.DatabaseDefault`)"
	// RelationFilters is the filters on a relation field, which take
	// its target key's operators.
	RelationFilters Capability = "relation"
)

// filterOn is the capability of filtering a field of type ft by the
// operators its type takes (filter.OperatorsFor).
func filterOn(ft core.FieldType) Capability {
	capability := Capability(ft)
	return capability
}

// patchOp is the capability of updating a row by op.
func patchOp(op patch.PatchOp) Capability {
	capability := Capability("JSON Patch `" + string(op) + "`")
	return capability
}

// capabilityRow is a capability and what each engine does with it.
type capabilityRow struct {
	capability Capability
	// support is what the engines it names do; every other engine
	// implements the capability.
	support map[Kind]Support
}

// capabilityTable is one table of the matrix: its rendered region in the
// guide and the name of its first column.
type capabilityTable struct {
	name, header string
	rows         []capabilityRow
}

// refusedBy is the support of a capability the engines of each kind in ks
// refuse.
func refusedBy(ks ...Kind) map[Kind]Support {
	support := map[Kind]Support{}
	for _, k := range ks {
		support[k] = Unsupported
	}
	return support
}

// capabilityTables are the matrix's tables, in the guide's order.
func capabilityTables() []capabilityTable {
	var filters []capabilityRow
	for _, ft := range fieldTypes() {
		filters = append(filters, capabilityRow{capability: filterOn(ft)})
	}
	filters = append(filters, capabilityRow{capability: RelationFilters})
	var patches []capabilityRow
	for _, op := range patch.Ops() {
		row := capabilityRow{capability: patchOp(op)}
		switch op {
		case patch.PatchOpMove, patch.PatchOpCopy, patch.PatchOpTest:
			// An update composes into one statement per row, which none
			// of them compiles to: each is refused (E2070, E2068).
			row.support = refusedBy(kinds()...)
		}
		patches = append(patches, row)
	}
	tables := []capabilityTable{
		{name: "capabilities-filters", header: "Type", rows: filters},
		{name: "capabilities-lists", header: "List", rows: []capabilityRow{
			{capability: Logical},
			{capability: JSONPaths},
			{capability: SortsAndPages},
			{capability: CompositeKeys},
			// CockroachDB orders an INET by its prefix length before its
			// network (filter.CockroachDialect); no backend shares an
			// interval's equality (core.ErrIntervalKey).
			{capability: NetworkKeys, support: refusedBy(Cockroach)},
			{capability: IntervalKeys, support: refusedBy(kinds()...)},
			{capability: EnumColumns},
			{capability: Totals},
			{capability: EstimatedTotals},
			{capability: Counts},
			{capability: Search},
			{capability: LanguageSearch, support: refusedBy(SQLite)},
			{capability: Facets},
			{capability: RelationFacets},
			{capability: PathFacets},
			{capability: Includes},
			{capability: Expansions},
			{capability: FieldMasks},
			{capability: ListBodies},
			{capability: OneSnapshot},
		}},
		{name: "capabilities-gets", header: "Get", rows: []capabilityRow{
			{capability: Gets},
			{capability: GetRelations},
			{capability: GetMasks},
			{capability: Existence},
		}},
		{name: "capabilities-creates", header: "Create", rows: []capabilityRow{
			{capability: Creates},
			{capability: CreateBatches},
			{capability: GeneratedKeys},
			{capability: NamedOrGeneratedKeys},
			{capability: CreateRelations},
			{capability: CreatePolicies},
			{capability: Upserts},
		}},
		{name: "capabilities-replaces", header: "Replace", rows: []capabilityRow{
			{capability: Replaces},
			{capability: ReplaceHolds},
		}},
		{name: "capabilities-deletes", header: "Delete", rows: []capabilityRow{
			{capability: Deletes},
			{capability: HardDeletes},
			{capability: DeleteRules},
		}},
		{name: "capabilities-restores", header: "Restore", rows: []capabilityRow{
			{capability: Restores},
		}},
		{name: "capabilities-updates", header: "Update", rows: append(patches, []capabilityRow{
			{capability: MergePatch},
			{capability: DocumentMembers},
			{capability: RelationWrites},
			{capability: Batches},
			{capability: SkipUnchanged},
			{capability: Judges},
			{capability: Findings},
			{capability: Stamps},
			{capability: DatabaseStamps},
			{capability: Counters},
			{capability: Lifecycle},
			{capability: Versions},
			{capability: WriteLimits},
			{capability: UniqueConstraints},
			{capability: LiveUniqueConstraints},
			{capability: References},
		}...)},
		{name: "capabilities-scopes", header: "Scope", rows: []capabilityRow{
			{capability: Tenants},
			{capability: SoftDeletes},
			{capability: FieldPolicies},
			{capability: Memberships},
			{capability: RawPolicies},
		}},
		{name: "capabilities-transactions", header: "Transaction", rows: []capabilityRow{
			{capability: ProviderTx},
			{capability: ApplicationTx},
			{capability: LockingReads},
			{capability: Transact},
		}},
		{name: "capabilities-conditions", header: "Condition", rows: []capabilityRow{
			{capability: RowTags},
			{capability: ConditionalWrites},
		}},
		{name: "capabilities-sql", header: "Operation", rows: []capabilityRow{
			{capability: SQLBuilders},
			{capability: Statements},
			{capability: ComputedColumns},
			{capability: DatabaseFills},
		}},
	}
	return tables
}

// fieldTypes are core's field types, in its declaration order, each a row
// of the matrix's filters (TestCapabilityMatrix holds the list to core's).
func fieldTypes() []core.FieldType {
	types := []core.FieldType{
		core.FieldTypeString, core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal, core.FieldTypeBool,
		core.FieldTypeTimestamp, core.FieldTypeDate, core.FieldTypeTime, core.FieldTypeInterval,
		core.FieldTypeInet, core.FieldTypeCIDR, core.FieldTypeMACAddr, core.FieldTypeUUID,
		core.FieldTypeJSON, core.FieldTypeArray, core.FieldTypeObject, core.FieldTypeAny, core.FieldTypeGeo,
	}
	return types
}

// on is what engine k does with the row's capability.
func (r capabilityRow) on(k Kind) Support {
	s, ok := r.support[k]
	if !ok {
		return Implemented
	}
	return s
}

// capabilityMatrix is the matrix's tables and their rows by capability. Run
// builds it once for all its cases, since every case asserting a refusal
// asks it (sqlBackend.supports).
type capabilityMatrix struct {
	tables []capabilityTable
	rows   map[Capability]capabilityRow
}

// newCapabilityMatrix builds the matrix. A capability's first row stands for
// it; TestCapabilityMatrix holds each capability to one row.
func newCapabilityMatrix() *capabilityMatrix {
	m := &capabilityMatrix{tables: capabilityTables(), rows: map[Capability]capabilityRow{}}
	for _, table := range m.tables {
		for _, row := range table.rows {
			_, seen := m.rows[row.capability]
			if !seen {
				m.rows[row.capability] = row
			}
		}
	}
	return m
}

// support is what engine k does with c, as the matrix declares.
func (m *capabilityMatrix) support(c Capability, k Kind) Support {
	row, ok := m.rows[c]
	if !ok {
		panic(fmt.Sprintf("corpus: the capability matrix has no row %q", c))
	}
	support := row.on(k)
	return support
}

// supports reports whether b's engine runs c, as the matrix declares: a
// case asserting a refusal asks this instead of naming the engine.
func (b sqlBackend) supports(c Capability) bool {
	supports := b.opener.matrix.support(c, b.engine) != Unsupported
	return supports
}

// queryStatementScansItsRows: a statement of the application's own,
// selecting the resource's columns, reads its rows through the resource's
// row contract.
func queryStatementScansItsRows(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		widgets, _ := widgetStore(t, b)
		statement := quarry.Statement{SQL: "SELECT " + quarrytest.JoinColumns(widgets.Columns()) + " FROM widgets WHERE id = 'w1'"}
		rows, err := widgets.QueryStatement(t.Context(), statement)
		require.NoError(t, err)
		assert.Equal(t, []string{"w1"}, quarrytest.ItemIDs(rows, widgetID))
	})
}

// sqlBuildersCompileEveryVerb: every SQL builder compiles for the caller
// to run: a list, its facets and includes and the list's query, which
// page the list's rows read by hand, then a create, an update, a batch, a
// get, an existence check, a count and a replace.
func sqlBuildersCompileEveryVerb(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		widgets, _ := widgetStore(t, b)
		quarrytest.Checked(t, widgets.Provider())
		scope := quarry.Scope{Tenant: "t1"}
		req, err := widgets.ParseList(url.Values{filter.ParamInclude: {"tags"}})
		require.NoError(t, err)
		plan, err := widgets.BuildList(req, scope)
		require.NoError(t, err, "BuildList")
		items := quarrytest.ResourceRows(t, widgets, plan.Page)
		pointers := make([]*pagedWidget, len(items))
		for i := range items {
			pointers[i] = &items[i]
		}
		facets, err := widgets.ParseFacets(url.Values{filter.ParamFacets: {"name"}})
		require.NoError(t, err)
		_, err = widgets.BuildFacets(facets, scope)
		require.NoError(t, err, "BuildFacets")
		_, err = widgets.IncludeQueries(plan, []quarry.Key{{"w1"}})
		require.NoError(t, err, "IncludeQueries")
		_, err = widgets.Page(items, plan)
		require.NoError(t, err, "Page")
		_, err = widgets.PagePointers(pointers, plan)
		require.NoError(t, err, "PagePointers")
		_, err = widgets.ListQuery()
		require.NoError(t, err, "ListQuery")

		provider, _ := loadGadgets(t, b)
		gadgets := quarrytest.Gadgets(t, provider)
		quarrytest.Checked(t, provider)
		rename, err := gadgets.ParseMergePatch([]byte(`{"name":"x"}`))
		require.NoError(t, err)
		_, err = gadgets.BuildCreate(t.Context(), batch(t, gadgets, `[{"id":"g9","name":"x"}]`), scope)
		require.NoError(t, err, "BuildCreate")
		_, err = gadgets.BuildUpdate(rename, quarry.ByID("g1"), scope)
		require.NoError(t, err, "BuildUpdate")
		_, err = gadgets.BuildUpdateBatch([]quarry.RowUpdate{{Key: quarry.Key{"g1"}, Patch: rename}}, scope)
		require.NoError(t, err, "BuildUpdateBatch")
		_, err = gadgets.BuildGet(nil, []quarry.Key{{"g1"}}, scope)
		require.NoError(t, err, "BuildGet")
		_, err = gadgets.BuildExists(quarry.Key{"g1"}, scope)
		require.NoError(t, err, "BuildExists")
		_, err = gadgets.BuildCount(nil, scope)
		require.NoError(t, err, "BuildCount")
		renamed, err := gadgets.ParseReplace([]byte(`{"name":"x","rank":1}`))
		require.NoError(t, err)
		_, err = gadgets.BuildReplace(t.Context(), renamed, quarry.Key{"g1"}, scope)
		require.NoError(t, err, "BuildReplace")
	})
}
