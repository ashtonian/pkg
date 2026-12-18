package quarry

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Code identifies a parse error without an application error catalog.
type Code = core.Code

// Error carries a code and the location and context of a refused request.
type Error = core.Error

// The schema discovery codes exchange.SchemaRoutes answer.
const (
	// ECodeSchemaNotFound is a resource the registry has not registered,
	// answered 404.
	ECodeSchemaNotFound = core.CodeSchemaNotFound
	// ECodeSchemaEncodingFailed is a schema document that could not be
	// encoded: a server defect, answered 500.
	ECodeSchemaEncodingFailed = core.CodeSchemaEncodingFailed
	// ECodeSchemaViewFailed is a view function (RegisterResourceViews) that
	// failed with an error other than a parse error, answered 500.
	ECodeSchemaViewFailed = core.CodeSchemaViewFailed
)

// Codes returns every code quarry and its packages answer, in order, each
// with one status and message. filter.Codes and patch.Codes are the codes of
// their grammars; a limit both enforce has one code.
func Codes() []Code {
	codes := core.Codes()
	return codes
}

// ErrNoSuchKey is ParseKey's refusal of a key's text: text a key column
// cannot hold, such as letters for an integer column, or text holding
// U+0000 or invalid UTF-8 (core.CheckText). The text is the request's, an
// item route's path segment, and no row has that key, so answer it as the
// row not found. ErrKeyInvalid, unlike it, is the server's.
var ErrNoSuchKey = errors.New("no key of the key columns has this text")

// ErrTenantInvalid is a Scope.Tenant a tenant column the request reaches
// cannot hold: text that is not a UUID for a UUID column, or not a decimal
// integer in the range of an integer column and of the int64 every provider
// stores (core.ErrIntegerBeyondStorage). Like ErrTenantRequired, it is the
// server's mistake, never the request's.
var ErrTenantInvalid = errors.New("Scope.Tenant is not a value of the tenant column's type")

// ErrTenantRequired is a list or a get of a tenant-scoped resource built
// with neither Scope.Tenant nor Scope.Governance, or a write without
// Scope.Tenant. It is the server's mistake, never the request's.
var ErrTenantRequired = errors.New("a tenant-scoped resource needs Scope.Tenant")

// ErrTenantUnbound is a scope that names a tenant, without governance, on
// a resource that declares neither TenantColumn nor Global: its rows hold
// no tenant, so serving it would drop the tenant and reach every tenant's
// rows. It is refused before any statement is built, on every verb, and
// is the server's mistake, never the request's: Coded answers it 500 E2122
// with the catalog message alone.
var ErrTenantUnbound = errors.New("a resource that declares neither TenantColumn nor Global serves no Scope.Tenant")

// ErrTenancyUndeclared is a resource that declares neither TenantColumn
// nor Global, bound on a provider opened to require tenancy (quarrysql's,
// quarrypgx's and quarrycrdb's RequireTenancy): Bind,
// Model.Bind and New refuse it, so a multi-tenant application fails at
// startup rather than serve a table whose tenancy it never declared.
var ErrTenancyUndeclared = errors.New("declares neither TenantColumn nor Global, and the provider requires tenancy")

// ErrNoTarget is an update built without keys or a non-empty filter.
var ErrNoTarget = errors.New("an update needs a key or a filter")

// ErrKeyInvalid is a target key, a Target's or an update batch row's, the
// key columns cannot hold: a value of another Go type, text that is not a
// UUID for a UUID column, or another number of values than the key has
// columns (ByID on a key of two). The key is the server's, from its route
// or its store, so a client never sees it as a filter error.
var ErrKeyInvalid = errors.New("not a value of the key column's type")

// ErrNotFound is a one-row read's key that names no row its scope reaches
// (Get, GetPartial): no row has the key, or the scope's tenant, live rows,
// policy or governance hide it, which the error does not tell apart.
var ErrNotFound = errors.New("no such row")

// ErrKeyRepeated is a read by key (Get, GetPartial, GetMany) of a key more
// than one row its scope reaches has, so no one row answers it. Only a
// resource whose key nothing holds unique returns it: one declared
// UnverifiedKey, or on a provider opened with SkipCatalogCheck. It is the
// schema's fault, never the request's.
var ErrKeyRepeated = errors.New("more than one row has the key")

// ErrKeyUnverified is a write of a resource declared UnverifiedKey, whose
// key may name several rows: it is refused before any statement. It is the
// server's mistake, never the request's.
var ErrKeyUnverified = errors.New("UnverifiedKey declares a resource that only reads")

// ErrForeign is a request value a resource did not parse handed to it: a
// ListRequest, GetRequest, filter or patch another resource parsed, a
// WithPaths view's or its base's included, or one assembled by hand. A
// resource compiles and applies only what its own schemas validated; parse
// the value with it.
var ErrForeign = errors.New("not parsed by this resource")

// ErrUnjudged is a patch with findings, the broken constraints and document
// members a parse WithPatchFindings keeps, given to a write without Judge,
// to a build or to ApplyValidatedPatch (patch.ErrUnjudged): nothing would
// have decided them, so nothing is written. It is the server's mistake, not
// the request's, and carries no code. Give the update a Judge, or parse the
// patch without the option.
var ErrUnjudged = patch.ErrUnjudged

// ErrWriteScope is a write built with a Scope that reaches past the rows
// it writes: Governance on any write, which reaches its own tenant's rows
// alone, and IncludeDeleted on a create, an update, a replace or a soft
// delete, which write live rows alone. A hard delete takes IncludeDeleted
// to purge soft-deleted rows, and a restore implies it.
var ErrWriteScope = errors.New("the scope reaches past the rows the write writes")

// ErrConflictTarget is an OnConflict target that names neither the key
// (KeyConflict) nor a unique constraint the resource declares (Unique).
var ErrConflictTarget = errors.New("the conflict target is neither the key nor a declared unique constraint")

// ErrTooManyRows is a multi-row write that reaches more rows than its
// MaxRows (Limits): an update batch of more rows, a target naming more
// keys, or a ByFilter target of an update, a delete or a restore matching
// more rows. Nothing is written. A
// GetMany naming more keys than it reads in one page (PageSize,
// MaxExpandRows) is ErrTooManyRows too, refused before anything is read.
var ErrTooManyRows = backend.ErrTooManyRows

// ErrConflict is a write refused because a unique constraint the
// resource declares (Unique), or its key, already holds a value the write
// writes: the cause is a *ConstraintError of kind ConstraintUnique
// (core.ErrConflict). Nothing is written.
var ErrConflict = core.ErrConflict

// ConstraintError is a write the database refused for violating a
// constraint (core.ConstraintError): a unique constraint the resource
// declares, which every provider names by the declared name and columns,
// the key, or a constraint the database reports. Each provider classifies
// its own: by SQLSTATE 23505, 23503 and 23514 on PostgreSQL and
// CockroachDB and by SQLite's constraint messages. errors.As finds it
// under the *StatementError naming the stage.
type ConstraintError = core.ConstraintError

// ConstraintKind is the kind of constraint a write violated
// (core.ConstraintKind).
type ConstraintKind = core.ConstraintKind

// The constraint kinds (core.ConstraintUnique…).
const (
	ConstraintUnique    = core.ConstraintUnique
	ConstraintReference = core.ConstraintReference
	ConstraintCheck     = core.ConstraintCheck
)

// ErrUpdateBatchTargets means the locked preimages do not match every named key.
var ErrUpdateBatchTargets = errors.New("update batch targets did not match")

// ErrCommitUnknown is a COMMIT whose outcome the provider cannot know: the
// connection failed, or the settle timeout ran out, while the database was
// committing, or the database answered in a way that does not say whether
// the commit took: a FATAL that ended the session, CockroachDB's ambiguous
// result (SQLSTATE 40003), or CockroachDB's 57014, which it answers when
// its statement or transaction timeout cuts a COMMIT short. After an
// update, the update may have been applied. Every other error from Update
// or UpdateBatch means nothing the update wrote is kept; after this one,
// read the rows back before retrying a write that is not idempotent, and a
// provider that retries never runs the update again itself. A one-snapshot
// list (OneSnapshot) in a transaction of its own wrote nothing, so its
// unknown COMMIT leaves only its reads unconfirmed: a provider that
// retries runs it again, as after ErrSerialization, and one that does not
// returns this, which the caller may retry the same way. errors.Is matches
// it; the commit's own error is under it.
var ErrCommitUnknown = backend.ErrCommitUnknown

// ErrSerialization is a transaction the database aborted to keep
// concurrent transactions serializable (SQLSTATE 40001), or one it chose to
// abort to break a deadlock (40P01). An update, or a one-snapshot list
// (OneSnapshot), in a transaction of its own keeps nothing, and running it
// again may succeed: a provider that retries does so within its bound
// before it returns this (RetryPolicy: quarrycrdb by default, quarrypgx when
// given a policy of more than one attempt). A one-snapshot list's reads hold only
// once its COMMIT succeeds, so this at its COMMIT discards them too. In a
// caller's transaction (Resource.In) it is returned at once, never
// retried. The update's savepoint undoes its own writes and the
// transaction keeps what it wrote before, and stays usable, but for
// CockroachDB once the transaction has read or written: it aborted the
// whole transaction, and the error joins its refusal to roll back to the
// savepoint. The retry that holds either way is the caller's: roll the
// transaction back and run it again from its start, its reads included.
// errors.Is matches it; the database's error is under it.
var ErrSerialization = backend.ErrSerialization

// ErrSnapshotIsolation is a list that asks for one snapshot (OneSnapshot)
// in a transaction that takes a snapshot per statement, a PostgreSQL or
// CockroachDB transaction at READ COMMITTED: the list's parts could read
// different states, so it is refused before any of its rows are returned.
// Run the list outside the transaction, where it reads in one of its own,
// or in a transaction begun REPEATABLE READ or SERIALIZABLE. It is the
// server's mistake, never the request's.
var ErrSnapshotIsolation = backend.ErrSnapshotIsolation

// ErrNoTransaction is a get that locks the rows it reads (ForUpdate) on a
// resource no transaction scopes (In): the lock would end with the
// statement that took it. It is the server's mistake, never the
// request's.
var ErrNoTransaction = errors.New("a locking read needs a transaction")

// ErrProviderMismatch is a resource given a transaction of another
// provider (In): a transaction holds one database's statements.
var ErrProviderMismatch = errors.New("not the resource's provider")

// ErrRegistered is a registration under a name the registry already holds.
var ErrRegistered = errors.New("already registered")

// ErrBindOptionMissing is a Bind, or a New, not given a dependency its
// definition declares it needs: WithKeyGenerator under GeneratedKeys or
// ClientOrGeneratedKeys, or WithDefaultFunc for a GeneratedDefault column.
var ErrBindOptionMissing = errors.New("the definition needs a bind option it was not given")

// ErrBindOptionUndeclared is a Bind, or a New, given a dependency its
// definition does not declare: WithKeyGenerator for keys from elsewhere, or
// WithDefaultFunc for a column with no GeneratedDefault.
var ErrBindOptionUndeclared = errors.New("a bind option the definition does not declare")

// ErrUnsupported is an operation the resource's provider, or its
// declaration, does not support, refused before anything runs and never
// approximated: stemmed search (SearchLanguage) on SQLite, a key or facet
// the dialect cannot compare, a write in a CockroachDB follower read
// (quarrycrdb.FollowerRead), the PostgreSQL provider's one-snapshot list
// (OneSnapshot) on a connection through PgBouncer in statement pooling
// mode, which holds no transaction, a restore or Revive on a resource
// without a deleted column, a Revive on a LiveUnique conflict target, and
// a BuildCreate under OnConflict. *UnsupportedError names the provider
// and the operation where a provider refuses it; errors.Is matches this
// under it.
var ErrUnsupported = backend.ErrUnsupported

// UnsupportedError is an operation a provider does not support
// (ErrUnsupported): Provider is the provider's name, Capability the
// operation, such as language search.
type UnsupportedError = backend.UnsupportedError

// ErrTableNotFound is a table a resource's statements name that the
// database's catalog lacks (Provider.Check): the resource's own, a
// relation's, or a policy lookup's a request or Check names. It is not
// cached, so a table a migration creates once the provider is open is
// found by the next check.
var ErrTableNotFound = errors.New("the database has no such table")

// ErrColumnNotFound is a column a resource's statements name that its
// table, by the database's catalog, lacks (Provider.Check): a column of
// the resource's own table but a computed one (ReadExpr), or a key column
// of a relation's pair or target table. It is not cached, so a column a
// migration adds once the provider is open is found by the next check.
var ErrColumnNotFound = errors.New("the table has no such column")

// ErrCatalogUnchecked is a SQL builder (BuildList, BuildFacets,
// IncludeQueries, ListQuery, BuildUpdate, BuildUpdateBatch) called on a
// CockroachDB resource whose tables no read of the catalog has found, or
// under a scope whose policy looks up a table no read has found: the
// builder refuses rather than build statements whose parameters CockroachDB
// would type itself, which it refuses in some pgx execution mode for a
// CITEXT or a domain-typed column, or compare a CITEXT key with a STRING
// one, which it compares in no mode. Call Provider.Check once every
// resource is bound, naming the lookup tables no resource
// names (filter.PolicyConstraints.LookupTables), then build. A request
// reads both itself before it compiles, so it never returns this;
// PostgreSQL and SQLite type every parameter themselves and never return
// it either. SQL an application
// compiles for filter.CockroachDialect itself returns it too, from each
// render that needs a column's type over a table the dialect's catalog
// lacks: read one with quarrycrdb.ReadCatalog and type the dialect with it
// (filter.Dialect.WithCatalog) (core.ErrCatalogUnchecked).
var ErrCatalogUnchecked = core.ErrCatalogUnchecked

// CatalogPanicError is a read of the database's catalog (Provider.Check)
// that panicked, as an observer's panic in its stage does. The read
// answers every caller waiting on it: the caller that started it panics
// with this error while it waits, every other caller returns it as soon as
// the read ends, and no caller is answered with facts or a verdict, so the
// next check reads again. A read that panics once the caller that started
// it has stopped waiting, its ctx ended, and with no other caller waiting,
// is held: the next caller to claim the read, a request or a Check, returns
// this error, and the one after reads again. Value is what the panic raised,
// and Stack the read's goroutine's stack as it panicked, which a panic
// raised again on another goroutine would lose; Error reports both.
// errors.Is matches ErrStagePanicked under it, and Value when it is an
// error.
type CatalogPanicError struct {
	// Provider is the name of the provider whose catalog was read.
	Provider string
	Value    any
	Stack    []byte
}

func (e *CatalogPanicError) Error() string {
	msg := fmt.Sprintf("quarry: %s: reading the catalog: panicked: %v\n\n%s", e.Provider, e.Value, e.Stack)
	return msg
}

func (e *CatalogPanicError) Unwrap() []error {
	unwrapped := []error{ErrStagePanicked}
	value, ok := e.Value.(error)
	if ok {
		unwrapped = append(unwrapped, value)
	}
	return unwrapped
}

// DeclarationError is a constraint a resource declares that its table's
// catalog contradicts (Provider.Check): a key (PrimaryKey) no primary key
// or unique constraint of the table holds unique, a unique constraint
// (Unique) no unique index of the table holds, under its name and over its
// columns, a relation whose foreign keys do otherwise (OnDelete,
// BelongsTo), or a column a create leaves to the database (DatabaseDefault,
// DatabaseKeys) that the database does not fill.
// quarry creates no constraint, and names a write's violation by the
// declared one (ConstraintError), so the declaration and the migrations
// must agree. A database that names no unique index after its constraint
// (SQLite, which keeps no name of a UNIQUE clause) holds a declared
// constraint in any unique index over its columns. The resource is refused
// for its life, as for an *EnumMismatchError.
type DeclarationError struct {
	// Resource is the table of the resource whose declaration it is, and
	// Table the table whose catalog contradicts it.
	Resource string
	Table    string
	// Declared is the declaration, as its option is written:
	// Unique("gadgets_sku_key", "sku").
	Declared string
	// Database is what the catalog holds instead.
	Database string
}

func (e *DeclarationError) Error() string {
	msg := "quarry: " + e.Resource + ": declares " + e.Declared + ", which table " + e.Table + " does not hold: " + e.Database
	return msg
}

// EnumMismatchError is a column the resource and the database's catalog
// declare different enums of (Provider.Check): the database declares an
// enum the resource does not, the resource declares one the database does
// not, or the two list other labels or the same labels in another order.
// The resource is refused for its life.
type EnumMismatchError struct {
	// Resource is the table of the resource whose declaration it is, and
	// Relation the relation field whose table holds the column; empty for
	// a column of the resource's own table.
	Resource string
	Relation string
	// Table and Column name the column.
	Table  string
	Column string
	// Declared are the labels the resource declares (storage:"enum"), in
	// their order; nil when it declares no enum.
	Declared []string
	// Type is the type of the column's values in the database: the
	// column's type, or the type the domain it is is over. Enum reports
	// whether that is an enum, and Labels are its labels in their order.
	Type   string
	Enum   bool
	Labels []string
}

func (e *EnumMismatchError) Error() string {
	var b strings.Builder
	b.WriteString("quarry: ")
	if e.Relation != "" {
		b.WriteString(e.Resource + ": relation " + e.Relation + ": ")
	}
	b.WriteString(e.Table + "." + e.Column + ": ")
	labels := strings.Join(e.Labels, ", ")
	switch {
	case e.Declared == nil:
		fmt.Fprintf(&b, `the database declares enum %s (%s), and the resource declares no labels; declare it storage:"enum" with enum:"%s"`,
			e.Type, labels, core.FormatEnumTag(e.Labels))
	case !e.Enum:
		fmt.Fprintf(&b, "the resource declares enum labels (%s), and the database's column is %s, not an enum", strings.Join(e.Declared, ", "), e.Type)
	default:
		fmt.Fprintf(&b, "enum labels (%s) differ from the database's %s (%s) in members or order", strings.Join(e.Declared, ", "), e.Type, labels)
	}
	msg := b.String()
	return msg
}

// StatementError is the failure of one statement a resource ran on its
// provider, as the database or the scan of its rows reported it. Statement
// names it: a list's page, count, facets, include <field> or expand
// <field>; a query; an update's current, conflict, lock, owner, relations
// or reread; a step of the transaction an update runs in: begin,
// savepoint, release savepoint, rollback to savepoint, rollback or commit;
// or a step of the read a list asking for one snapshot runs in
// (OneSnapshot): begin, snapshot (the check that a transaction holds one),
// commit or rollback; or the read of the database's catalog that checks
// what the resources declare (Provider.Check): catalog. A provider with a
// pool names its wait for a connection acquire. Every provider names its
// statements so, for a log attribute or a metric label. Table is the table
// of the resource whose statement it is; empty for a transaction's own
// begin, commit or rollback (Provider.Begin, Tx), and for a read of the
// catalog that checks several resources. Err is the statement's error.
type StatementError = backend.StatementError

// BodyReadError is a request body that could not be read to its end,
// usually a client that went away or sent less than it declared. It is no
// *core.Error, since no body arrived to be judged, and no defect of the
// server: a handler answers it as a bad request, or not at all when the
// client is gone. Err is the reader's error.
type BodyReadError struct {
	// Table is the resource's table.
	Table string
	// Request is the body's request: "list" or "patch".
	Request string
	Err     error
}

func (e *BodyReadError) Error() string {
	msg := fmt.Sprintf("quarry: %s: reading %s body: %v", e.Table, e.Request, e.Err)
	return msg
}

func (e *BodyReadError) Unwrap() error { return e.Err }
