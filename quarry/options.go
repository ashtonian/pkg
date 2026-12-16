package quarry

import (
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/patch"
)

// ResourceOption configures New. An option that sets one value, such as
// TenantColumn, PageSize or WriteLimits, is given once: Define refuses a
// second, the same value included, naming both, so no option silently
// replaces another. The key sources (ClientKeys and the rest) set one value
// between them, and so do the search modes. Options that each add to a list
// (ReadColumns, QueryOnlyColumns, ColumnType, ReadExpr, AcceptParams,
// ParserOptions, CustomizeSchemas, Unique, LiveUnique and the defaults)
// accumulate.
type ResourceOption func(*resourceConfig)

// singleValues are the values a declaration's options have set that each
// take one option, so a second is refused rather than replacing the first.
type singleValues struct {
	// setBy is the option that set each value, as its call is written.
	setBy map[string]string
	// repeated refuses the first value set twice; nil for none.
	repeated error
}

// set records that option, as its call is written, sets value.
func (s *singleValues) set(value, option string) {
	first, again := s.setBy[value]
	if !again {
		if s.setBy == nil {
			s.setBy = map[string]string{}
		}
		s.setBy[value] = option
		return
	}
	if s.repeated == nil {
		s.repeated = fmt.Errorf("%s and %s both set %s, which is declared once", first, option, value)
	}
}

// The values more than one option sets, and the one the catalog check reads
// back.
const (
	valueKey        = "the key"
	valueKeySource  = "the key source"
	valueSearchMode = "the search mode"
)

type resourceConfig struct {
	singleValues

	pk []string
	// keyUnverified is UnverifiedKey: the key is not held to the table's
	// unique constraints, and the resource only reads.
	keyUnverified   bool
	tenant, deleted string
	// global is Global: the rows belong to no tenant.
	global            bool
	pageSize, maxPage int
	maxExpandRows     int
	estimateThreshold int64
	parserOpts        []core.Option
	accepted          []string
	read              []string
	queryOnly         []string
	sqlTypes          []columnType
	readExprs         []columnExpr
	customize         []func(Schemas) error
	// estimatedTotalsOnly is EstimatedTotalsOnly, and totalsUpTo
	// TotalsUpTo's bound, nil for none.
	estimatedTotalsOnly bool
	totalsUpTo          *int64
	// search is the search mode SearchSubstring or SearchLanguage chose;
	// nil keeps the generated schema's.
	search *searchMode
	// createdAt, updatedAt and version are the lifecycle columns.
	createdAt, updatedAt, version string
	keys                          keySource
	defaults                      []columnDefault
	uniques                       []uniqueConstraint
	limits                        Limits
	// operations are the verbs Operations named, and operationsNamed
	// whether it was given: a resource without it serves every verb.
	operations      []Operation
	operationsNamed bool
}

// searchMode is a search's Language: empty for substring search.
type searchMode struct {
	language string
}

type columnType struct {
	column string
	t      core.SQLType
}

// PrimaryKey names the key's columns, in key order; the default is
// core.DefaultPrimaryKey ("id") alone. The columns must be unique together
// among the table's rows: every list ends its keyset with them, so pages
// are stable over a non-unique sort, and an update by key (ByID, ByKey)
// reaches the rows holding the key. Columns two rows share page one of the
// rows out of every list and let an update by key change both, so
// Provider.Check, or the resource's first request, refuses a key the schema
// does not hold unique, with a *DeclarationError naming the unique indexes
// it found: the key must hold every column of the table's primary key, or
// of a unique constraint over every row whose columns are all NOT NULL
// (UnverifiedKey for a resource that only reads). A key may include the
// tenant column, as (tenant_id, sku) does. New refuses no column, a column
// listed twice, and a column that is not one of T's, is computed
// (ReadExpr), is not read (ReadColumns) or is the soft-delete column.
//
// A key of several columns is a Key of a value per column (ByKey, ByKeys,
// Resource.Key), and a relation to or from the resource pairs a column
// with each of them in key order (HasMany, BelongsTo, Through). A key
// column is of any scalar type (core.IsKeyType) but an interval: a string,
// UUID, integer, float, decimal, boolean, date, time of day, timestamp or
// network value, or a pointer to or nullable wrapper (core.NullWrapperOf)
// of one. Every statement compares it by value, as a filter
// compares its type (a decimal stored as "1.50" is the key 1.5), and Go
// tells keys apart by their canonical text (core.KeyTextOf). A document,
// array or geometry column has no equality to identify a row by, and an
// interval none the backends share (core.ErrIntervalKey): New
// refuses either as a key column.
func PrimaryKey(columns ...string) ResourceOption {
	primaryKey := func(c *resourceConfig) {
		c.set(valueKey, "PrimaryKey("+quotedList(columns)+")")
		c.pk = slices.Clone(columns)
	}
	return primaryKey
}

// UnverifiedKey declares that the schema does not hold the resource's key
// unique, so Provider.Check does not ask it to, as it does of any other key
// (PrimaryKey): a view, a materialized view or a table without a unique
// constraint over the key. The resource only reads: it serves list, facets
// and get (Operations), Define refuses Operations naming another, and
// every write is refused before any statement with ErrKeyUnverified.
// The declaration makes the key no more unique than the rows are: a list
// whose page ends between two rows of one key skips the rest of them, and a
// get of a key several rows have is ErrKeyRepeated. No relation to it is
// Expandable, since an expansion names each related row by its key.
func UnverifiedKey() ResourceOption {
	unverifiedKey := func(c *resourceConfig) {
		c.set("the key's verification", "UnverifiedKey()")
		c.keyUnverified = true
	}
	return unverifiedKey
}

// TenantColumn names the column that holds a row's tenant. Every list is then
// held to Scope.Tenant, and so are tenant-scoped relation junctions. The
// column's field is a string, a UUID or an integer, or a pointer to or
// nullable wrapper (core.NullWrapperOf) of one; Scope.Tenant is
// normalized to it, and to every tenant column the resource's relations
// reach (Model).
func TenantColumn(column string) ResourceOption {
	tenantColumn := func(c *resourceConfig) {
		c.set("the tenant column", fmt.Sprintf("TenantColumn(%q)", column))
		c.tenant = column
	}
	return tenantColumn
}

// Global declares that the resource's rows belong to no tenant, such as a
// shared catalog's: a scope's tenant reaches every row, and binds only
// where the resource's relations reach tenant columns. A resource that
// declares neither Global nor TenantColumn refuses a scope that names a
// tenant (ErrTenantUnbound), so a TenantColumn left out never drops the
// scope's tenant silently. Define refuses Global with TenantColumn.
func Global() ResourceOption {
	global := func(c *resourceConfig) {
		c.set("the global tenancy", "Global()")
		c.global = true
	}
	return global
}

// DeletedColumn names the soft-delete timestamp: a row is live while it is
// NULL, so its field must hold NULL (core.IsNullableType: a pointer, slice,
// map or interface, or a type such as sql.NullTime whose zero value writes
// NULL and scans NULL back; an sql.Scanner with no Value, or whose zero
// value writes a value, does not), it must be a timestamp, which Delete
// stamps with the instant it deletes the row at (*time.Time,
// sql.NullTime), and it is neither the key nor the tenant column. Lists
// exclude deleted rows unless Scope.IncludeDeleted; updates never reach
// them; Delete soft-deletes rows unless Hard, and Restore brings them
// back.
func DeletedColumn(column string) ResourceOption {
	deletedColumn := func(c *resourceConfig) {
		c.set("the deleted column", fmt.Sprintf("DeletedColumn(%q)", column))
		c.deleted = column
	}
	return deletedColumn
}

// PageSize sets the page size a list request gets when it names none, and the
// largest it may name; default 50 and 1000.
func PageSize(def, max int) ResourceOption {
	pageSize := func(c *resourceConfig) {
		c.set("the page sizes", fmt.Sprintf("PageSize(%d, %d)", def, max))
		c.pageSize, c.maxPage = def, max
	}
	return pageSize
}

// DefaultEstimateThreshold is the estimate below which an estimated
// total is counted exactly (EstimateThreshold).
const DefaultEstimateThreshold = 10_000

// EstimateThreshold sets the estimate below which a list asking for an
// estimated total (include_total=estimated) is counted exactly: a small
// population is where the planner's estimate errs most against the truth,
// and where a count costs least. n is not negative; 0 answers every
// estimated total with the estimate. The default is
// DefaultEstimateThreshold. Only PostgreSQL estimates (Dialect.EstimateRows):
// every other provider counts an estimated total exactly. ExactBelow
// overrides it for one list.
func EstimateThreshold(n int64) ResourceOption {
	estimateThreshold := func(c *resourceConfig) {
		c.set("the estimate threshold", fmt.Sprintf("EstimateThreshold(%d)", n))
		c.estimateThreshold = n
	}
	return estimateThreshold
}

// EstimatedTotalsOnly refuses a list request's include_total=exact with
// E2067 on include_total, so no request counts the resource's rows exactly
// on demand; include_total=estimated is answered as without it. The
// schema document's list.totals names the values a request may give. Only
// PostgreSQL estimates (Dialect.EstimateRows): every other provider counts
// an estimated total, so bound that count with TotalsUpTo. It holds every
// request a parser of the resource reads, Query's included; a count the
// server asks for itself (Count of a nil request) is exact.
func EstimatedTotalsOnly() ResourceOption {
	estimatedTotalsOnly := func(c *resourceConfig) {
		c.set("the totals a request may ask for", "EstimatedTotalsOnly()")
		c.estimatedTotalsOnly = true
	}
	return estimatedTotalsOnly
}

// TotalsUpTo bounds the count of every total a list request asks for at n
// rows, n at least 1: an exact total, and the count an estimated total
// runs in the estimate's place (below EstimateThreshold on PostgreSQL, and
// always on every other provider). A population of n rows or more counts
// n, so a total of n reads as n or more, and a count of a large population
// costs at most n rows. An estimate at or above the threshold is the
// planner's and unbounded. The schema document's list.totals_up_to states
// n. It holds every request a parser of the resource reads, Query's and
// Count's of a parsed request included; Count of a nil request counts every
// row, and Count's UpTo replaces it for one count.
func TotalsUpTo(n int64) ResourceOption {
	totalsUpTo := func(c *resourceConfig) {
		c.set("the bound of a total's count", fmt.Sprintf("TotalsUpTo(%d)", n))
		c.totalsUpTo = &n
	}
	return totalsUpTo
}

// DefaultMaxExpandRows is the most related rows one page of a list
// expands (MaxExpandRows).
const DefaultMaxExpandRows = 500

// MaxExpandRows caps the related rows one page of the resource's lists
// expands (Expandable) at n, which is positive; the default is
// DefaultMaxExpandRows. The relations a list expands share it evenly, and
// each owner carries at most its relation's share over the page size,
// never more than the relation's ExpandLimit: a page of 50 rows expanding
// two relations carries at most 5 rows an owner of each. A page too large
// to carry one row an owner (page_size above n over the relations
// expanded) is E2067.
func MaxExpandRows(n int) ResourceOption {
	maxExpandRows := func(c *resourceConfig) {
		c.set("the most rows a page expands", fmt.Sprintf("MaxExpandRows(%d)", n))
		c.maxExpandRows = n
	}
	return maxExpandRows
}

// ReadColumns limits the columns the resource reads — Columns, a list's
// page, an update's RETURNING — to these columns of T; the default is every
// column. Sensitive columns (hashes, secrets, tokens) then stay in the
// database and their fields read as zero. No response carries a value of a
// column the resource does not read, so the key, every sort key's column
// (cursors carry the keys' values) and every facet's column (buckets are
// keyed by its values) must be read, and so must the columns a relation's
// includes and facets pair. A filter, search or relation over an unread
// column returns no values, but its matches disclose them by inference, so
// it must be read too unless QueryOnlyColumns names it. A relation is held to
// its target's read set as well as its owner's. Define, NewModel and
// WithPaths refuse a declaration that needs another column.
func ReadColumns(columns ...string) ResourceOption {
	resourceOption := func(c *resourceConfig) { c.read = append(c.read, columns...) }
	return resourceOption
}

// QueryOnlyColumns names columns ReadColumns leaves out that requests may
// still filter and search by, and filter by a relation correlating on: a
// large text column searched but never listed, for example. Their values
// never appear in a response, but a request can infer them from which rows
// match, so name only columns whose values the caller may learn. A
// query-only column is still no sort key or facet, and no relation that
// includes or facets correlates on it. Each must be a column of T the
// resource does not read.
func QueryOnlyColumns(columns ...string) ResourceOption {
	onlyColumns := func(c *resourceConfig) { c.queryOnly = append(c.queryOnly, columns...) }
	return onlyColumns
}

// ColumnType declares a column's storage role, including JSON documents and
// native SQL arrays, or a dialect read cast for network/interval values.
// New validates the field representation and refuses duplicate or
// unknown declarations. Values still require their declared storage codec.
func ColumnType(column string, t core.SQLType) ResourceOption {
	resourceOption := func(c *resourceConfig) { c.sqlTypes = append(c.sqlTypes, columnType{column, t}) }
	return resourceOption
}

// ParserOptions sets the parser's limits, clock, codec and schema generation
// (core.With*).
func ParserOptions(opts ...core.Option) ResourceOption {
	parserOptions := func(c *resourceConfig) { c.parserOpts = append(c.parserOpts, opts...) }
	return parserOptions
}

// AcceptParams names query parameters the endpoint reads itself. ParseList
// leaves them alone; any other parameter that is neither a list parameter
// (filter.Param*) nor a filterable field is an error (E2071). A name that is
// a list parameter, the search parameter, or a flat filter on a request
// field (filter.CheckAcceptedParam) is refused by Define, and by NewModel
// and WithPaths for the fields they add: ParseList would skip that filter.
func AcceptParams(names ...string) ResourceOption {
	acceptParams := func(c *resourceConfig) { c.accepted = append(c.accepted, names...) }
	return acceptParams
}

// SearchSubstring searches by substring, the default: a row matches when
// one of its search fields holds the query as one string, both lowercased
// by Unicode's simple mapping, with LIKE's metacharacters matching
// themselves, on every provider. It has no index on SQLite, which scans
// the rows a list's filter leaves; PostgreSQL's and CockroachDB's
// trigram index (`USING gin (<column> gin_trgm_ops)`) serves it. New
// refuses it on a resource with no search fields.
func SearchSubstring() ResourceOption {
	searchSubstring := func(c *resourceConfig) {
		c.set(valueSearchMode, "SearchSubstring()")
		c.search = &searchMode{}
	}
	return searchSubstring
}

// SearchLanguage searches by stemmed full text under the text search
// configuration lang ("english", or schema-qualified as
// "pg_catalog.simple"): to_tsvector @@ plainto_tsquery, every query word
// required, on PostgreSQL and CockroachDB. New refuses it on SQLite
// (ErrUnsupported), on a resource with no search fields, and for a
// lang that is no (schema-qualified) identifier.
func SearchLanguage(lang string) ResourceOption {
	searchLanguage := func(c *resourceConfig) {
		c.set(valueSearchMode, fmt.Sprintf("SearchLanguage(%q)", lang))
		c.search = &searchMode{language: lang}
	}
	return searchLanguage
}

// Schemas are the schemas Define generates from T's struct tags, as
// CustomizeSchemas hands them over.
type Schemas struct {
	Filter *filter.ResourceSchema
	Sort   *filter.SortSchema
	// Search is nil when T has no search fields.
	Search *filter.SearchSchema
	// Patch holds the `quarry:"patch"` fields: an update's and a replace's
	// body.
	Patch *patch.PatchSchema
	// ServerPatch holds the fields a client or the server writes: Patch's,
	// the `quarry:"create"` fields and the `quarry:"server"` fields
	// (ParseServerMergePatch).
	ServerPatch *patch.PatchSchema
	// Create holds a create body's members: the `quarry:"patch"` and
	// `quarry:"create"` fields, and the key columns under ClientKeys and
	// ClientOrGeneratedKeys.
	Create *patch.PatchSchema
}

// CustomizeSchemas changes the generated schemas while the resource is
// built: a patch path pattern (patch.PatchSchema.AddPath), a patch path's
// validator or narrower operation set (UpdatePath), a filter field's
// narrower operator set. New runs the functions in order, before its
// checks, so a customized schema is held to the read set (ReadColumns), the
// column declarations and the computed columns as a generated one is; an
// error fails New. The key and system fields are set after the
// functions run. The resource keeps copies: a schema a function holds on to
// changes nothing once New returns, and the accessors hand out
// copies too.
func CustomizeSchemas(fn func(Schemas) error) ResourceOption {
	customizeSchemas := func(c *resourceConfig) { c.customize = append(c.customize, fn) }
	return customizeSchemas
}
