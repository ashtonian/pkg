//go:build integration

package corpus

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/filter/filtertest"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/patch"
)

// Kind is the database an Engine is.
type Kind string

const (
	// SQLite is an in-memory SQLite database.
	SQLite Kind = "sqlite"
	// Postgres is a fresh schema of the PostgreSQL test server.
	Postgres Kind = "postgres"
	// Cockroach is a fresh schema of the CockroachDB test server, which
	// reads PostgreSQL's SQL with the differences filter.CockroachDialect
	// renders.
	Cockroach Kind = "cockroachdb"
	// Memory is a database of the memory provider, which holds its own
	// tables and runs no SQL.
	Memory Kind = "memory"
)

// kinds are the kinds of engine Run takes, each a column of the capability
// matrix.
func kinds() []Kind {
	all := []Kind{SQLite, Postgres, Cockroach, Memory}
	return all
}

// Engine is a database a provider package runs the corpus on: what kind of
// database it is, and how a case opens one. The corpus imports no provider
// and no driver; the provider's TestCorpus supplies the functions, Open and
// CallerTx on a SQL engine, OpenStore on Memory. A provider is opened as
// its backend (backend.Provider), which the corpus builds the provider its
// resources run on from (quarry.NewProvider), as the provider package's
// own constructor does, so a case can run a request through the executor
// itself (seam).
type Engine struct {
	Kind Kind
	// Open opens a fresh database for one case, as v asks: the backend of
	// the provider resources run on there, and a handle on the same
	// database for the case's own statements. A variant the engine cannot
	// honor fails t.
	Open func(t testing.TB, v Variant) (backend.Provider, *sql.DB)
	// CallerTx runs fn in a transaction of the application's own begun on
	// conn, as the provider takes one (quarrysql.Tx, quarrypgx.Tx), whose
	// statements are reported to dbtest.OnStatement's hook. query reads the
	// first column of a statement's rows as text in that transaction. The
	// transaction is rolled back after fn unless fn settled it, and fn's
	// error is returned.
	CallerTx func(ctx context.Context, conn *sql.Conn, fn func(tx *quarry.Tx, query func(stmt string) ([]string, error)) error) error
	// OpenStore opens a fresh Memory database for one case, as v asks: the
	// backend of the provider resources run on there, and the database's
	// own tables, which the case's fixtures are written to.
	OpenStore func(t testing.TB, v Variant) (backend.Provider, Store)
	// SimpleQuery runs query over PostgreSQL's simple protocol on conn and
	// returns the first column of each row as text: args written into the
	// text as literals by the driver, or, with none, the text as written,
	// its placeholders left to the server. The workload reads plans through
	// it on PostgreSQL and CockroachDB: a prepared statement's, and on
	// CockroachDB every plan, its EXPLAIN taking no parameter.
	SimpleQuery func(ctx context.Context, conn *sql.Conn, query string, args []any) ([]string, error)
	// ReadCatalog reads on conn what the database's catalog declares of
	// the columns of every table conn's schema holds
	// (quarrycrdb.ReadCatalog), which types the dialect a case compiles its
	// own statements for (sqlBackend.typed). Nil for an engine whose
	// dialect needs no catalog.
	ReadCatalog func(ctx context.Context, conn *sql.Conn) (core.Catalog, error)
	// matrix is the capability matrix, which Run builds once for its cases.
	matrix *capabilityMatrix
}

// Variant is what one case asks of the database an Engine opens.
type Variant struct {
	// Settle bounds each statement that settles an update's transaction.
	Settle time.Duration
	// Hooked, on SQLite, reports each statement the database runs to the
	// hook dbtest.OnStatement puts in its context.
	Hooked bool
	// Collation configures the PostgreSQL provider's dialect, and
	// ContainmentMaxValues the PostgreSQL and CockroachDB providers'.
	Collation            filter.PostgresCollation
	ContainmentMaxValues int
	// PostGIS opens PostgreSQL on the QUARRY_POSTGIS_DSN server, PostGIS
	// enabled.
	PostGIS bool
	// SessionParams are PostgreSQL or CockroachDB runtime parameters, such
	// as TimeZone, every connection starts with.
	SessionParams map[string]string
	// QueryExecMode selects pgx's parameter protocol; empty keeps its default.
	QueryExecMode string
	// Observer is told of every stage the provider runs (quarrysql.Observer,
	// quarrypgx.Observer, quarrycrdb.Observer, quarrymem.Observer); nil for
	// none.
	Observer quarry.Observer
	// MaxConns caps the PostgreSQL provider's pool at that many
	// connections; 0 for the pool's default. SQLite's in-memory database
	// is one connection whatever it says.
	MaxConns int32
	// CatalogTimeout bounds each read of the catalog by the SQL providers
	// (quarrysql.CatalogTimeout, quarrypgx.CatalogTimeout,
	// quarrycrdb.CatalogTimeout); 0 for their default.
	CatalogTimeout time.Duration
	// SkipCatalogCheck opens a SQL provider that reads no constraint
	// (quarrysql.SkipCatalogCheck, quarrypgx.SkipCatalogCheck,
	// quarrycrdb.SkipCatalogCheck).
	SkipCatalogCheck bool
	// RequireTenancy opens a provider that refuses a resource declaring
	// neither TenantColumn nor Global (quarrysql.RequireTenancy,
	// quarrypgx.RequireTenancy, quarrycrdb.RequireTenancy,
	// quarrymem.RequireTenancy).
	RequireTenancy bool
	// Reader opens a SQL provider with a reader handle on the same
	// database, one that refuses every write (quarrysql.Reader on a
	// query_only pool of a WAL file, quarrypgx.Reader and quarrycrdb.Reader
	// on a pool of default_transaction_read_only sessions).
	Reader bool
}

// sqlStateError is a database error that carries its SQLSTATE code, as
// pgx's *pgconn.PgError does.
type sqlStateError interface {
	error
	SQLState() string
}

// sqlDialect compiles for a backend and writes a value as its provider
// binds it.
type sqlDialect interface {
	filter.Dialect
	MarshalValue(value any, t core.TypeInfo) (any, error)
}

// sqlBackend is one database every family runs on: the engine that opens
// it, the dialect that compiles for it, what a case asks of it, and how a
// table there declares, binds and holds each kind of value, following
// core.TypeOf's storage model. A family's own variants (a collation, the
// PostGIS server, another column type for a kind) are sqlBackendOptions.
// The Memory engine has no dialect: its resources and fixtures declare its
// tables, and its fixtures are written through its Store, which a case
// reaches through the same calls.
type sqlBackend struct {
	engine  Kind
	opener  Engine
	dialect sqlDialect
	variant Variant
	// storage replaces the engine's column type for a field type.
	storage map[core.FieldType]string
}

// sqlBackendOption is a family's variant of a backend.
type sqlBackendOption func(*sqlBackend)

// sqlBackendOf is engine's backend with opts applied.
func sqlBackendOf(engine Engine, opts ...sqlBackendOption) sqlBackend {
	b := sqlBackend{engine: engine.Kind, opener: engine}
	switch engine.Kind {
	case SQLite:
		b.dialect = filter.SQLiteDialect{}
	case Postgres:
		b.dialect = filter.PostgresDialect{}
	case Cockroach:
		b.dialect = filter.CockroachDialect{}
	case Memory:
	default:
		panic("corpus: no engine " + string(engine.Kind))
	}
	backendOf := b.with(opts...)
	return backendOf
}

// runOn runs fn on engine's backend with opts applied.
func runOn(t *testing.T, engine Engine, fn func(t *testing.T, b sqlBackend), opts ...sqlBackendOption) {
	t.Helper()
	fn(t, sqlBackendOf(engine, opts...))
}

// runInExecModes holds parameter-sensitive cases to every pgx protocol.
func runInExecModes(t *testing.T, engine Engine, fn func(t *testing.T, b sqlBackend)) {
	t.Helper()
	if engine.Kind != Postgres && engine.Kind != Cockroach {
		runOn(t, engine, fn)
		return
	}
	for _, mode := range []string{"cache_statement", "cache_describe", "describe_exec", "exec", "simple_protocol"} {
		t.Run(mode, func(t *testing.T) {
			runOn(t, engine, fn, func(b *sqlBackend) { b.variant.QueryExecMode = mode })
		})
	}
}

// open opens a fresh database on b: the provider resources run on there,
// compiling for b's dialect, and a handle for the test's own statements.
func (b sqlBackend) open(t testing.TB) (*quarry.Provider, *sql.DB) {
	t.Helper()
	settling, bSettling := b.openSettling(t, quarry.DefaultSettleTimeout)
	return settling, bSettling
}

// openSettling is open with each statement that settles an update bounded
// by settle (quarrysql.SettleTimeout, quarrypgx.SettleTimeout).
func (b sqlBackend) openSettling(t testing.TB, settle time.Duration) (*quarry.Provider, *sql.DB) {
	t.Helper()
	s := b.openSeam(t, settle)
	return s.p, s.db
}

// openSeam opens a fresh database on b, each statement that settles an
// update bounded by settle: the provider resources run on there, built
// from the engine's backend, the executor under it, and a handle for the
// test's own statements.
func (b sqlBackend) openSeam(t testing.TB, settle time.Duration) *seam {
	t.Helper()
	var p backend.Provider
	var db *sql.DB
	if b.engine == Memory {
		require.False(t, b.variant.PostGIS || len(b.variant.SessionParams) > 0 || b.variant.Reader, "the memory engine has no PostGIS server, session parameters or reader")
		var store Store
		p, store = b.opener.OpenStore(t, b.variant)
		db = storeDB(t, store)
	} else {
		v := b.variant
		v.Settle = settle
		switch d := b.dialect.(type) {
		case filter.PostgresDialect:
			v.Collation, v.ContainmentMaxValues = d.Collation, d.ContainmentMaxValues
		case filter.CockroachDialect:
			v.ContainmentMaxValues = d.ContainmentMaxValues
		}
		p, db = b.opener.Open(t, v)
	}
	s := newSeam(p, db)
	return s
}

// typed is b compiling for its dialect typed by the catalog of every table
// in db, which holds the case's fixtures, as a provider's check types it
// (filter.Dialect.WithCatalog): what a case that renders its own
// statements compiles for once its tables exist. An engine that reads no
// catalog (Engine.ReadCatalog) compiles for b's dialect as it is.
func (b sqlBackend) typed(t testing.TB, db *sql.DB) sqlBackend {
	t.Helper()
	if b.opener.ReadCatalog == nil {
		return b
	}
	catalog := b.catalog(t, db)
	d, ok := b.dialect.WithCatalog(catalog).(sqlDialect)
	require.True(t, ok, "%T typed by a catalog marshals values", b.dialect)
	b.dialect = d
	return b
}

// catalog is the catalog of every table in db, as the engine reads it
// (Engine.ReadCatalog), which types a request a case hands an executor
// itself (backend.ListRequest.Catalog); nil for an engine whose dialect
// needs none.
func (b sqlBackend) catalog(t testing.TB, db *sql.DB) core.Catalog {
	t.Helper()
	if b.opener.ReadCatalog == nil {
		return nil
	}
	ctx := t.Context()
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	defer func() { require.NoError(t, conn.Close()) }()
	catalog, err := b.opener.ReadCatalog(ctx, conn)
	require.NoError(t, err)
	return catalog
}

// postgresFamily reports whether b reads PostgreSQL's SQL and holds each
// value in a type of its own: PostgreSQL and CockroachDB.
func (b sqlBackend) postgresFamily() bool {
	postgresFamily := b.engine == Postgres || b.engine == Cockroach
	return postgresFamily
}

// db opens a fresh database on b for statements the case writes itself.
func (b sqlBackend) db(t *testing.T) *sql.DB {
	t.Helper()
	_, db := b.open(t)
	return db
}

// with is b with opts applied.
func (b sqlBackend) with(opts ...sqlBackendOption) sqlBackend {
	b.storage = maps.Clone(b.storage)
	b.variant.SessionParams = maps.Clone(b.variant.SessionParams)
	for _, opt := range opts {
		opt(&b)
	}
	return b
}

// on applies opts to engine's backend alone.
func on(engine Kind, opts ...sqlBackendOption) sqlBackendOption {
	backendOption := func(b *sqlBackend) {
		if b.engine != engine {
			return
		}
		for _, opt := range opts {
			opt(b)
		}
	}
	return backendOption
}

// storing declares the columns holding values of ft as columnType.
func storing(ft core.FieldType, columnType string) sqlBackendOption {
	backendOption := func(b *sqlBackend) {
		if b.storage == nil {
			b.storage = map[core.FieldType]string{}
		}
		b.storage[ft] = columnType
	}
	return backendOption
}

// onPostGIS opens PostgreSQL on the QUARRY_POSTGIS_DSN server, PostGIS
// enabled.
func onPostGIS() sqlBackendOption {
	backendOption := on(Postgres, func(b *sqlBackend) { b.variant.PostGIS = true })
	return backendOption
}

// collation compiles PostgreSQL's code-point comparisons under c and
// declares its text columns with c.
func collation(c filter.PostgresCollation) sqlBackendOption {
	backendOption := on(Postgres, func(b *sqlBackend) {
		b.dialect = filter.PostgresDialect{Collation: c}
		storing(core.FieldTypeString, "TEXT COLLATE "+c.String())(b)
	})
	return backendOption
}

// sessionParams opens engine's connections with params, runtime parameters
// such as TimeZone, set as startup parameters so every connection the pool
// opens has them.
func sessionParams(engine Kind, params map[string]string) sqlBackendOption {
	backendOption := on(engine, func(b *sqlBackend) {
		if b.variant.SessionParams == nil {
			b.variant.SessionParams = map[string]string{}
		}
		maps.Copy(b.variant.SessionParams, params)
	})
	return backendOption
}

// observing reports every stage of the provider b opens to o.
func observing(o quarry.Observer) sqlBackendOption {
	backendOption := func(b *sqlBackend) { b.variant.Observer = o }
	return backendOption
}

// reading opens a SQL provider with a read-only reader handle (Variant.Reader).
func reading() sqlBackendOption {
	backendOption := func(b *sqlBackend) { b.variant.Reader = true }
	return backendOption
}

// oneConnection opens PostgreSQL's pool with one connection, as SQLite's
// in-memory database has, so a connection a request keeps from the pool
// wedges the next request.
func oneConnection() sqlBackendOption {
	connection := on(Postgres, func(b *sqlBackend) { b.variant.MaxConns = 1 })
	return connection
}

// onePooledConnection opens PostgreSQL's and CockroachDB's pools with one
// connection, which the test's own handle shares, so a connection it holds
// leaves the provider none.
func onePooledConnection() sqlBackendOption {
	option := func(b *sqlBackend) {
		if b.postgresFamily() {
			b.variant.MaxConns = 1
		}
	}
	return option
}

// catalogTimeout bounds each read of the catalog by the PostgreSQL and
// CockroachDB providers by d.
func catalogTimeout(d time.Duration) sqlBackendOption {
	option := func(b *sqlBackend) { b.variant.CatalogTimeout = d }
	return option
}

// hooked opens SQLite through the driver that reports each statement to the
// hook dbtest.OnStatement puts in its context.
func hooked() sqlBackendOption {
	backendOption := on(SQLite, func(b *sqlBackend) { b.variant.Hooked = true })
	return backendOption
}

// columnType is the column type b declares a column of kind with: SQLite
// holds integers and booleans as INTEGER, floats as REAL and every other
// value as text (decimals exactly, timestamps as their canonical text,
// documents and arrays as JSON); PostgreSQL holds each in its native type,
// and CockroachDB in PostgreSQL's but for the two it lacks: a network
// prefix in INET, which holds prefixes too, and a MAC address as its text.
func (b sqlBackend) columnType(kind core.TypeInfo) string {
	declared, ok := b.storage[kind.Type]
	if ok {
		return declared
	}
	if b.engine == SQLite {
		switch kind.Type {
		case core.FieldTypeInt, core.FieldTypeBool:
			return "INTEGER"
		case core.FieldTypeFloat:
			return "REAL"
		}
		return "TEXT"
	}
	switch kind.Type {
	case core.FieldTypeArray:
		columnType := b.columnType(core.TypeInfo{Type: kind.Elem, NumberKind: kind.NumberKind}) + "[]"
		return columnType
	case core.FieldTypeJSON, core.FieldTypeObject, core.FieldTypeGeo:
		return "JSONB"
	case core.FieldTypeInt:
		return "BIGINT"
	case core.FieldTypeFloat:
		if kind.NumberKind == reflect.Float32 {
			return "REAL"
		}
		return "DOUBLE PRECISION"
	case core.FieldTypeBool:
		return "BOOLEAN"
	case core.FieldTypeDecimal:
		return "NUMERIC"
	case core.FieldTypeTimestamp:
		return "TIMESTAMPTZ"
	case core.FieldTypeString:
		return "TEXT"
	}
	if b.engine == Cockroach {
		switch kind.Type {
		case core.FieldTypeCIDR:
			return "INET"
		case core.FieldTypeMACAddr:
			return "TEXT"
		}
	}
	// date, time, interval, inet, cidr, macaddr, uuid: PostgreSQL's type
	// of the name.
	columnType := strings.ToUpper(string(kind.Type))
	return columnType
}

// clock is the SQL expression for the database's current time, as a
// timestamp column on b holds it: on SQLite quarry's canonical text, UTC.
func (b sqlBackend) clock() string {
	if b.engine == SQLite {
		return `strftime('%Y-%m-%dT%H:%M:%fZ', 'now')`
	}
	return "now()"
}

// arg is v as a column of kind on b binds it: NULL for nil, a document's
// JSON text (raw JSON and strings as written, so a fixture keeps its key
// order and spacing), a decimal as its text at its own scale (a decimal's
// driver value drops trailing zeros), an array on PostgreSQL as the slice
// itself (a fixture's NULL elements included, which the executor's typed
// slices refuse), and anything else as the dialect's executor writes it: a
// timestamp as SQLite's canonical text, an array as JSON text on SQLite.
func (b sqlBackend) arg(t testing.TB, kind core.TypeInfo, v any) any {
	t.Helper()
	v, err := core.Deref(v)
	require.NoError(t, err)
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	matched := (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Map) && rv.IsNil()
	if matched {
		return nil
	}
	if core.IsDocument(kind.Type) || kind.Type == core.FieldTypeGeo {
		arg := documentText(t, v)
		return arg
	}
	if kind.Type == core.FieldTypeArray && b.postgresFamily() {
		return v
	}
	d, isDecimal := v.(interface {
		StringFixed(places int32) string
		Exponent() int32
	})
	if isDecimal && kind.Type == core.FieldTypeDecimal {
		arg := d.StringFixed(max(0, -d.Exponent()))
		return arg
	}
	out, err := b.dialect.MarshalValue(v, kind)
	require.NoError(t, err, "a %s value %v", kind.Type, v)
	return out
}

// documentText is a document's JSON text: raw JSON as written, anything
// else as encoding/json writes it.
func documentText(t testing.TB, v any) string {
	t.Helper()
	switch doc := v.(type) {
	case json.RawMessage:
		text := string(doc)
		return text
	case string:
		return doc
	}
	b, err := json.Marshal(v)
	require.NoError(t, err)
	text := string(b)
	return text
}

// sqlColumn is a column of a fixture table and the kind of value it holds,
// from which a backend declares it, binds its values and reads them.
type sqlColumn struct {
	name    string
	kind    core.TypeInfo
	notNull bool
	// as replaces the column type on the engines it names: a fixture that
	// holds this column's kind otherwise than its other columns.
	as map[Kind]string
}

// column is a column holding values of Go type T, classified by
// core.TypeOf.
func column[T any](name string) sqlColumn {
	c := sqlColumn{name: name, kind: core.TypeOf(reflect.TypeFor[T]())}
	return c
}

// holding is c declared as columnType on engine.
func (c sqlColumn) holding(engine Kind, columnType string) sqlColumn {
	c.as = maps.Clone(c.as)
	if c.as == nil {
		c.as = map[Kind]string{}
	}
	c.as[engine] = columnType
	return c
}

// required is c declared NOT NULL.
func (c sqlColumn) required() sqlColumn {
	c.notNull = true
	return c
}

// sqlTable is a fixture table: its name, its columns and its primary key's
// columns, none for a table without one.
type sqlTable struct {
	name    string
	columns []sqlColumn
	key     []string
	// unique are the table's unique constraints, created on a SQL engine
	// (CONSTRAINT name UNIQUE, or a partial unique index for one among the
	// live rows alone), held on Memory by the resources that declare them
	// (quarry.Unique, quarry.LiveUnique).
	unique []sqlUnique
	// foreign are the table's foreign keys, created on a SQL engine
	// (CONSTRAINT name FOREIGN KEY), whose ON DELETE the has-many
	// relations that reach the table carry out on Memory
	// (quarry.OnDelete).
	foreign []sqlForeign
}

// sqlUnique is a unique constraint of a fixture table; liveOn is the
// deleted column of one among the live rows alone, whose unique index is
// partial on it being NULL.
type sqlUnique struct {
	name    string
	columns []string
	liveOn  string
}

// sqlForeign is a foreign key of a fixture table: its columns reference
// the referenced columns of references, paired in order, and onDelete is
// its ON DELETE action, the SQL words.
type sqlForeign struct {
	name       string
	columns    []string
	references string
	referenced []string
	onDelete   string
}

// holding is table with its column name declared as columnType on engine.
func (table sqlTable) holding(name string, engine Kind, columnType string) sqlTable {
	i := slices.IndexFunc(table.columns, func(c sqlColumn) bool {
		ok := c.name == name
		return ok
	})
	if i < 0 {
		panic("table " + table.name + " has no column " + name)
	}
	table.columns = slices.Clone(table.columns)
	table.columns[i] = table.columns[i].holding(engine, columnType)
	return table
}

// schemaTable is the table schema's fields read: a column per field that
// reads a column of its own, keyed by schema's primary key or by id. A
// document declared held as json or text is a JSON or TEXT column on
// PostgreSQL.
func schemaTable(schema *filter.ResourceSchema) sqlTable {
	table := sqlTable{name: schema.Name, key: schema.PrimaryKey}
	if len(table.key) == 0 {
		table.key = []string{"id"}
	}
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(schema.Fields)) {
		f := schema.Fields[name]
		if f.Path != nil || f.Relation != nil || f.Expr != "" || f.Column == "" || seen[f.Column] {
			continue
		}
		seen[f.Column] = true
		c := sqlColumn{name: f.Column, kind: core.TypeInfo{Type: f.DataType, Elem: f.Elem, NumberKind: f.NumberKind}}
		switch f.Storage {
		case filter.StorageJSON:
			c = c.holding(Postgres, "JSON")
		case filter.StorageText:
			c = c.holding(Postgres, "TEXT")
		}
		table.columns = append(table.columns, c)
	}
	return table
}

// recordRows are records as rows of table: a row per record, its value per
// column the record's field of that db name.
func recordRows[T any](t testing.TB, table sqlTable, records []T) [][]any {
	t.Helper()
	fields := map[string]int{}
	rt := reflect.TypeFor[T]()
	for i := range rt.NumField() {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("db"), ",")
		fields[name] = i
	}
	rows := make([][]any, len(records))
	for r, record := range records {
		rv := reflect.ValueOf(record)
		row := make([]any, len(table.columns))
		for i, c := range table.columns {
			index, ok := fields[c.name]
			require.True(t, ok, "%s has no field for column %s", rt, c.name)
			row[i] = rv.Field(index).Interface()
		}
		rows[r] = row
	}
	return rows
}

// declared is c's column type on b. CockroachDB declares a column as
// PostgreSQL does unless the fixture names a type of its own there.
func (b sqlBackend) declared(c sqlColumn) string {
	declared, ok := onEngine(c.as, b.engine)
	if ok {
		return declared
	}
	columnType := b.columnType(c.kind)
	return columnType
}

// onEngine is m's entry for engine, an engine-keyed fixture: CockroachDB
// takes PostgreSQL's unless m names one of its own, as it reads
// PostgreSQL's SQL.
func onEngine[T any](m map[Kind]T, engine Kind) (T, bool) {
	v, ok := m[engine]
	if !ok && engine == Cockroach {
		v, ok = m[Postgres]
	}
	return v, ok
}

// placeholder is the nth parameter's placeholder in a value of c: on
// PostgreSQL and CockroachDB a document's casts to its json or jsonb
// column.
func (b sqlBackend) placeholder(n int, c sqlColumn) string {
	ph := b.dialect.Placeholder(n)
	declared := b.declared(c)
	if b.postgresFamily() && (declared == "JSONB" || declared == "JSON") {
		placeholder := ph + "::" + strings.ToLower(declared)
		return placeholder
	}
	return ph
}

// create creates tables in db: on the Memory engine, declares each no
// resource has declared to its store. A CockroachDB table gathers no
// statistics of its own (cockroachManualStatistics).
func (b sqlBackend) create(t testing.TB, db *sql.DB, tables ...sqlTable) {
	t.Helper()
	if b.engine == Memory {
		for _, table := range tables {
			require.NoError(t, storeOf(t, db).Declare(table.name, storeColumns(table), table.key), "declaring %s", table.name)
		}
		return
	}
	for _, table := range tables {
		defs := make([]string, 0, len(table.columns)+1)
		for _, c := range table.columns {
			def := b.dialect.QuoteIdent(c.name) + " " + b.declared(c)
			if c.notNull {
				def += " NOT NULL"
			}
			defs = append(defs, def)
		}
		if len(table.key) > 0 {
			defs = append(defs, "PRIMARY KEY ("+b.quoteIdents(table.key)+")")
		}
		var partial []string
		for _, u := range table.unique {
			if u.liveOn != "" {
				partial = append(partial, "CREATE UNIQUE INDEX "+b.dialect.QuoteIdent(u.name)+" ON "+b.dialect.QuoteIdent(table.name)+
					" ("+b.quoteIdents(u.columns)+") WHERE "+b.dialect.QuoteIdent(u.liveOn)+" IS NULL")
				continue
			}
			defs = append(defs, "CONSTRAINT "+b.dialect.QuoteIdent(u.name)+" UNIQUE ("+b.quoteIdents(u.columns)+")")
		}
		for _, fk := range table.foreign {
			defs = append(defs, "CONSTRAINT "+b.dialect.QuoteIdent(fk.name)+" FOREIGN KEY ("+b.quoteIdents(fk.columns)+") REFERENCES "+
				b.dialect.QuoteIdent(fk.references)+" ("+b.quoteIdents(fk.referenced)+") ON DELETE "+fk.onDelete)
		}
		stmt := "CREATE TABLE " + b.dialect.QuoteIdent(table.name) + " (" + strings.Join(defs, ", ") + ")"
		if b.engine == Cockroach {
			stmt += cockroachManualStatistics
		}
		dbtest.Exec(t, db, stmt)
		for _, index := range partial {
			dbtest.Exec(t, db, index)
		}
	}
}

// cockroachManualStatistics is the storage parameters of a CockroachDB
// fixture table: no automatic statistics collection, full or partial, so
// its statistics are those its fixture gathers with ANALYZE. CockroachDB
// also collects them in the background, and the newest collection wins: one
// that finishes after a fixture's ANALYZE can record the table as all but
// empty, and the plans a fixture judges after it read 1-row estimates.
const cockroachManualStatistics = " WITH (sql_stats_automatic_collection_enabled = false, sql_stats_automatic_partial_collection_enabled = false)"

// quoteIdents is names, each quoted, separated by commas.
func (b sqlBackend) quoteIdents(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = b.dialect.QuoteIdent(name)
	}
	quoteIdents := strings.Join(quoted, ", ")
	return quoteIdents
}

// insert writes rows into table, each a value per column in table's order:
// on the Memory engine, through its store.
func (b sqlBackend) insert(t testing.TB, db *sql.DB, table sqlTable, rows ...[]any) {
	t.Helper()
	if b.engine == Memory {
		require.NoError(t, storeOf(t, db).Put(t.Context(), table.name, storeRows(t, table, rows)...), "writing %s", table.name)
		return
	}
	b = b.typed(t, db)
	names := make([]string, len(table.columns))
	phs := make([]string, len(table.columns))
	for i, c := range table.columns {
		names[i] = c.name
		phs[i] = b.placeholder(i+1, c)
		var err error
		phs[i], err = b.dialect.AssignedParam(table.name, c.name, phs[i])
		require.NoError(t, err)
	}
	insert := "INSERT INTO " + b.dialect.QuoteIdent(table.name) + " (" + b.quoteIdents(names) + ") VALUES (" + strings.Join(phs, ", ") + ")"
	for _, row := range rows {
		require.Len(t, row, len(table.columns), "a row of %s", table.name)
		args := make([]any, len(row))
		for i, v := range row {
			args[i] = b.arg(t, table.columns[i].kind, v)
		}
		_, err := db.ExecContext(t.Context(), insert, args...)
		require.NoError(t, err, "%s %v", insert, row)
	}
}

// filterIDs is a filtertest backend over schema's table in db: the ids of
// the rows each filter's WHERE selects there, compiled for b's dialect
// typed by db's tables as they stand (sqlBackend.typed).
func (b sqlBackend) filterIDs(t testing.TB, db *sql.DB, schema *filter.ResourceSchema) filtertest.Backend {
	t.Helper()
	if b.engine == Memory {
		filterIDs := func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
			filterIDs, err := storeOf(t, db).Select(t.Context(), schema, f, filter.RelationScope{}, "id")
			return filterIDs, err
		}
		return filterIDs
	}
	filterIDs := b.selectedIDs(t, db, schema)
	return filterIDs
}

// scopedIDs is filterIDs with schema's relations held to scope.
func (b sqlBackend) scopedIDs(t testing.TB, db *sql.DB, schema *filter.ResourceSchema, scope filter.RelationScope) filtertest.Backend {
	t.Helper()
	if b.engine == Memory {
		scopedIDs := func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
			scopedIDs, err := storeOf(t, db).Select(t.Context(), schema, f, scope, "id")
			return scopedIDs, err
		}
		return scopedIDs
	}
	scopedIDs := b.selectedIDs(t, db, schema, filter.WithRelationScope(scope))
	return scopedIDs
}

// selectedIDs is the ids of the rows of schema's table in db each filter's
// WHERE selects, compiled with opts for b's dialect typed by db's tables.
func (b sqlBackend) selectedIDs(t testing.TB, db *sql.DB, schema *filter.ResourceSchema, opts ...filter.SQLBuilderOption) filtertest.Backend {
	t.Helper()
	typed := b.typed(t, db)
	selectedIDs := func(t *testing.T, f *filter.ParsedFilter) ([]string, error) {
		res, err := filter.NewSQLBuilder(schema, typed.dialect, opts...).Build(f.AST())
		if err != nil {
			return nil, err
		}
		ids := dbtest.QueryRows[string](t, db, "SELECT id FROM "+schema.Name+" WHERE "+res.Where, res.Args...)
		return ids, nil
	}
	return selectedIDs
}

// selectedInts is the integer column of each row of schema's table ast
// selects in db, in ascending order, nil for none: on a SQL engine, under
// the WHERE the SQL builder compiles from it; on the Memory engine, as its
// lists select rows.
func (b sqlBackend) selectedInts(t *testing.T, db *sql.DB, schema *filter.ResourceSchema, ast *filter.FilterAST, column string) []int64 {
	t.Helper()
	if b.engine != Memory {
		typed := b.typed(t, db)
		res, err := filter.NewSQLBuilder(schema, typed.dialect).Build(ast)
		require.NoError(t, err)
		selectedInts := dbtest.QueryRows[int64](t, db, "SELECT "+column+" FROM "+schema.Name+" WHERE "+res.Where+" ORDER BY "+column, res.Args...)
		return selectedInts
	}
	texts, err := storeOf(t, db).Select(t.Context(), schema, filter.NewParsedFilter(ast), filter.RelationScope{}, column)
	require.NoError(t, err)
	var out []int64
	for _, text := range texts {
		n, err := strconv.ParseInt(text, 10, 64)
		require.NoError(t, err, "column %s holds %q", column, text)
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// includeOf is the targets field's relation pairs owners with on db: the
// rows of the include statement on a SQL engine, as the Memory engine's
// lists include them on that engine.
func (b sqlBackend) includeOf(t *testing.T, db *sql.DB, field *filter.FieldSchema, owners []core.Key, opts ...filter.IncludeQueryOption) filter.IncludeRows {
	t.Helper()
	if b.engine == Memory {
		rows, err := storeOf(t, db).Include(t.Context(), field, owners, opts...)
		require.NoError(t, err)
		return rows
	}
	typed := b.typed(t, db)
	q, err := filter.BuildIncludeQuery(field, typed.dialect, owners, opts...)
	require.NoError(t, err)
	includeOf := includeRows(t, db, q)
	return includeOf
}

// columnOf is column, as text, of table's rows whose by column holds key
// on db, in text order.
func columnOf(t *testing.T, b sqlBackend, db *sql.DB, table, column, by, key string) []string {
	t.Helper()
	var out []string
	for _, row := range b.tableRows(t, db, table, by, column) {
		text := columnText(t, row[0])
		if text == key {
			out = append(out, columnText(t, row[1]))
		}
	}
	slices.Sort(out)
	return out
}

// columnText is a text or integer column's value, as a driver or the Memory
// engine's store returns it, as text.
func columnText(t *testing.T, v any) string {
	t.Helper()
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		text := string(s)
		return text
	case int64:
		text := strconv.FormatInt(s, 10)
		return text
	}
	require.Fail(t, fmt.Sprintf("not text: %T %v", v, v))
	return ""
}

// rowIDs is each row's first column, the id a statement selects first,
// which must be text.
func rowIDs(t testing.TB, rows [][]any) []string {
	t.Helper()
	iDs := quarrytest.ItemIDs(rows, func(row []any) string {
		id, ok := row[0].(string)
		require.True(t, ok, "an id is text: %T %v", row[0], row[0])
		return id
	})
	return iDs
}

// load creates table in db and writes rows into it.
func (b sqlBackend) load(t testing.TB, db *sql.DB, table sqlTable, rows [][]any) {
	t.Helper()
	b.create(t, db, table)
	b.insert(t, db, table, rows...)
}

// sortedIDs is quarrytest.ItemIDs sorted: the rows a statement returned, compared as a
// set whatever order they came back in.
func sortedIDs[T any, K cmp.Ordered](items []T, id func(T) K) []K {
	out := quarrytest.ItemIDs(items, id)
	slices.Sort(out)
	return out
}

// listPage lists req under s on r's provider (Resource.List). A page that
// carries its total is held to Count of the same request under the same
// scope, which is the list's total alone.
func listPage[T any](t testing.TB, r *quarry.Resource[T], req *quarry.ListRequest, s quarry.Scope) *filter.Page[T] {
	t.Helper()
	page, err := r.List(t.Context(), req, s)
	require.NoError(t, err)
	if page.PageInfo.TotalCount == nil {
		return page
	}
	count, err := r.Count(t.Context(), req, s)
	require.NoError(t, err)
	total := quarry.RowCount{N: *page.PageInfo.TotalCount, Estimated: page.PageInfo.TotalCountEstimated}
	assert.Equal(t, total, count, "Count of the list's request is its total")
	return page
}

// applyUpdate applies p to target under s on r's provider (Resource.Update),
// or with inTx in a transaction it rolls back after the call, the update
// under a savepoint of it (Resource.In).
func applyUpdate[T any](t testing.TB, r *quarry.Resource[T], inTx bool, p *patch.ParsedPatch, target quarry.Target, s quarry.Scope, opts ...quarry.UpdateOption) (quarry.UpdateResult[T], error) {
	t.Helper()
	if !inTx {
		updateResult, err := r.Update(t.Context(), p, target, s, opts...)
		return updateResult, err
	}
	tx, err := r.Provider().Begin(t.Context())
	require.NoError(t, err)
	defer func() { require.NoError(t, tx.Rollback(t.Context())) }()
	scoped, err := r.In(tx)
	require.NoError(t, err)
	updateResult, err := scoped.Update(t.Context(), p, target, s, opts...)
	return updateResult, err
}
