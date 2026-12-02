# quarry/quarrysql

quarry's SQLite provider, a module of its own: `github.com/ashtonian/pkg/quarry/quarrysql`, which brings `modernc.org/sqlite` into the module graph of an application that requires it, and no other driver. `Open` opens a SQLite database from `Config` through modernc.org/sqlite, with the SQL functions quarry's SQLite plans call registered, and returns the provider on it (`Database`). `New` opens a `quarry.Provider` over a `*sql.DB` the application opened itself, on any SQLite driver that has the functions. Every resource built on the provider (`quarry.New(p, …)`) compiles its statements for `filter.SQLiteDialect` and runs its lists, facets, queries and updates on that database, scanning rows into the resource's type through its row contract (`quarry.RowScanner`). `Tx` wraps a transaction of the application's own for a resource to run in (`quarry.Resource.In`).

The provider's API is the one every quarry provider has: [`quarrypgx`](../quarrypgx/README.md) is PostgreSQL's, and [`quarryprovider`](../quarryprovider/README.md) opens whichever an application's configuration names among those its binary links (`Choice`). Providers are alternatives chosen at startup: quarry never moves data between them or runs one beside another.

SQLite has no exact decimal type: a `NUMERIC` column converts text past 64-bit integers to a double, and `json_extract` reads a JSON number as one. `filter.SQLiteDialect` therefore reads every decimal column and decimal path member through deterministic functions this package registers, so equality, sets, ranges, sorts, keyset seeks and facets on SQLite agree with PostgreSQL's `numeric` and with `filter.Evaluate` to `core.MaxDecimalDigits` (1000) digits. A numeric facet keys its values through them too, as canonical decimal text. SQLite has no geometry either: geo filters on a JSONB point call functions that decide them as PostGIS does, `$near` by the WGS 84 geodesic distance and `$within` / `$intersects` a box or polygon with its boundary, so SQLite, PostgreSQL with PostGIS and `filter.Evaluate` select the same rows ([functions](#functions)).

## Quick Start

```sh
go get github.com/ashtonian/pkg/quarry@latest github.com/ashtonian/pkg/quarry/quarrysql@latest
```

```go
db, err := quarrysql.Open(ctx, cfg) // cfg quarrysql.Config: DSN "./app.db", or the default ":memory:"
defer db.Close()
devices, err := quarry.New[Device](db.Provider(), "devices", quarry.TenantColumn("tenant_id"))

page, err := devices.List(ctx, req, quarry.Scope{Tenant: tenantID})
res, err := devices.Update(ctx, patch, quarry.ByID(id), scope, quarry.SkipUnchanged())
// res.Changed: written, stamped, counted — emit events for these.
// res.Unchanged: matched and left as they were. Neither: not found.

// Several operations, with the application's own SQL, in one transaction:
tx, err := db.DB().BeginTx(ctx, nil)
scoped, err := devices.In(quarrysql.Tx(tx))
_, err = scoped.Update(ctx, patch, quarry.ByID(id), scope) // under a savepoint of tx
err = tx.Commit()
```

`Example_quickStart` (`example_test.go`) is the quarry README's complete program, and `Example_updateMembership` a membership update; both run in the unit lane. On a database the application opens itself, register the functions before its first connection, open it with the settings [SQLite configuration](#sqlite-configuration) lists, and hand it to `New`:

```go
if err := quarrysql.Register(); err != nil { // modernc.org/sqlite: quarry's SQL functions
	return err
}
sqlDB, err := sql.Open("sqlite", "./app.db?_journal_mode=WAL&_txlock=immediate&_busy_timeout=5000")
p, err := quarrysql.New(ctx, sqlDB) // refuses a SQLite older than MinSQLiteVersion
```

## Architecture

```mermaid
flowchart LR
    res["quarry.Resource (List / Facets / Get / Query / Create / Update / UpdateBatch)"] -->|"composed request, sink"| exec["SQL executor (quarry/internal/sqlexec)"]
    exec -->|"steps: SQL, args, how to read the rows"| conn["database / transaction (this package)"]
    conn -->|"QueryContext / ExecContext, one statement after another"| db[("*sql.DB / *sql.Tx")]
    db -->|"rows, to the sink"| res
    res --> out["filter.Page[T] / quarry.UpdateResult[T]"]
```

What runs, in what order, and what the result holds is the SQL executor's, `quarry/internal/sqlexec`, the same on both SQL providers ([`quarry` code map](../README.md#api-and-code-map)): a list's page, count and facets, then its includes; a create's inserts, then its pairs and its reread; an update's `Current`, `Conflict`, `Lock` and `Owner`, then its relation statements and rereads; a batch's every `Current`, then every `Owner`. The resource composes each request and scans the rows it gets back. This package supplies what is `database/sql`'s: sending each step's statement, handing its rows back to the executor, and holding the transaction.

**Statements.** The statements of one step run one after another on the provider's `*sql.DB` (each on a connection the pool hands out) or on the transaction's connection. A step's failure stops the rest and is reported as that step (`quarry.StatementError`).

**Lists.** A list's page, count and facets, and its includes and expansions once the page's keys are known, each read the database as they find it, so on a pool a write that commits between them can make the total, a facet, an include or an expansion disagree with the page; an expansion's keys and rows are one statement and agree with each other. `devices.List(ctx, req, scope, quarry.OneSnapshot())` reads every part on one connection in a read transaction (`BEGIN DEFERRED`), whose first read takes the snapshot the rest read, committed once every row has been read and rolled back when one fails, both past the caller's cancellation. In WAL mode a writer commits beside it, unseen; in rollback-journal mode the transaction holds the database's shared lock from its first read to its commit, so a writer's `COMMIT` waits for the whole list, up to the busy timeout, rather than for one statement. In a transaction the resource runs in (`In`) the list reads there: any SQLite transaction reads one snapshot. Held by `TestOnDisk_OneSnapshot`: in WAL mode another writer adds a row and a tag between the list's page and its total, which the total, the facets and the includes read without the option and none of them read with it.

**Writes.** A write on the provider (a create, replace, update, delete or restore, or a batch) runs in a transaction of its own, begun on a connection taken under the caller's context, so the wait for one keeps its deadline. The provider begins it (`BEGIN IMMEDIATE`) and settles it (`COMMIT`, `ROLLBACK`) itself, each without the context's cancellation, which could report a statement that took effect as failed. On a resource scoped to a transaction (`In`) it runs under a savepoint (`quarrysql_update`) of that transaction, released once it succeeds and rolled back to otherwise, so a failed write leaves the caller's transaction as it was and usable. Either way it settles only once every returned row has scanned: an error — a failed statement, a row that fails to scan, a cancellation — means nothing the write wrote is kept. Once every statement has run the write commits (or releases its savepoint) whatever its context does since, and reports success, so an error never hides an applied write. SQLite's commit always answers, so `quarry.ErrCommitUnknown` is `quarrypgx`'s alone. A panic while the write runs — a type's own `UnmarshalJSON` as a row is read — rolls the transaction or savepoint back on its way to the caller, so no transaction stays open on the connection. A statement can end the whole transaction itself (a trigger's `RAISE(ROLLBACK)`, `SQLITE_FULL`, an interrupt), leaving nothing to roll back: the write reports that statement's error alone, and its connection goes back to the pool outside any transaction, an in-memory database on it intact. A connection a failed `ROLLBACK` leaves inside a transaction is closed rather than returned holding the write lock. `Provider.Begin` begins and settles its transaction the same way, on a connection it holds until `Commit` or `Rollback`.

**Write transactions.** SQLite has no row lock: a write that reads before it writes (a `SkipUnchanged` plan's `Current`, a batch's preimages, a replace's held members, a delete's `lock`) holds its targets only while it holds the write lock from its read to its write, so no other writer commits between `Current` and `Owner`. The transactions the provider begins take the lock as they begin (`BEGIN IMMEDIATE`), whatever the connection string says; a `*sql.Tx` of the application's own takes it only on a connection that begins transactions `IMMEDIATE` ([transaction mode](#sqlite-configuration)).

**Rows.** A statement over a resource reads `Resource.Columns()`, so every row holds `Resource.ColumnNames()` in order, scanned with `rows.Scan`:

- Each column lands in the field the resource compiled it from: the column tag `core.WithColumnTag` names (default `db`), else the column convention over the field's JSON name; embedded structs are promoted as encoding/json promotes them, and nil embedded pointers are allocated. A field of a column the resource does not read (`quarry.ReadColumns`) stays zero.
- SQLite stores documents and arrays as JSON text: a document or array field (`core.TypeOf`) whose type is not an `sql.Scanner`, and any column declared JSON (`quarry.ColumnType`), is decoded into its field, its presence and member spelling checked: a row whose document fails either is not returned. The decode runs once `rows.Scan` has returned, so a type's own `UnmarshalJSON` runs outside it. SQL NULL leaves the field zero; a JSON `null` is refused for a field that cannot keep it (use `json.RawMessage`).
- A timestamp is the canonical UTC text quarry writes (`core.FormatTimestamp`), parsed into `time.Time` or `*time.Time`; a driver that reads a `DATETIME` column as a `time.Time` hands that over, converted to UTC as on every provider ([timestamps](../docs/schema-configuration.md#timestamps)).
- Every other column, and any `sql.Scanner` field (quarry's value types, decimals, UUIDs, `sql.Null*`), is scanned by the driver.

A row that fails to scan fails its statement, and the call returns no rows; in a write it rolls the write back.

**Catalog check.** SQLite declares no column type a resource could contradict, so the check ([the catalog check](../docs/operations.md#the-catalog-check)) reads which of the resources' tables are present, their columns' names and their unique indexes, one statement through `pragma_table_list`, `pragma_table_xinfo` (generated and hidden columns included) and `pragma_index_list` and `pragma_index_info` (the stage `catalog` of operation `check`), and their foreign keys and whether the connection enforces them, a second through `pragma_foreign_key_list` and `pragma_foreign_keys` (the stage `constraints`), the two sent together and bounded by `CatalogTimeout`. A table no schema holds is `quarry.ErrTableNotFound`, and a column the resource's statements name that its table lacks `quarry.ErrColumnNotFound`, the name compared as SQLite compares it, ignoring ASCII case; a declared `quarry.Unique` no unique index holds over its columns, and a has-many's `OnDelete` the foreign keys do not carry out, the default included, are `*quarry.DeclarationError`s. SQLite keeps no name of a foreign key either, so a refusal names it by its columns; and a connection that enforces no foreign key carries out no rule, so every rule but `Orphan` is refused on one. SQLite keeps no name of an index a `UNIQUE` or `PRIMARY KEY` clause made, so any unique index over a declared constraint's columns holds it; one `CREATE UNIQUE INDEX` named must carry the declared name. A partial index, or one over an expression, holds none. A request in a transaction (`In`) whose resource is unchecked reads the catalog in that transaction, under its own context, when the transaction holds the pool's only connection (`max_open_conns` 1, the default), which a read on the pool would wait for; on a larger pool it reads on another connection, so a `DEFERRED` transaction's snapshot begins at its own first statement. On a pool of one the read is a deferred transaction's first, where it takes its snapshot: call `Provider.Check` before serving and no request reads the catalog. `SkipCatalogCheck` reads no catalog at all.

**Constraint violations.** A write's violation is classified from the driver's error: the kind from the extended result code (`SQLITE_CONSTRAINT_UNIQUE` and `_PRIMARYKEY`, `_FOREIGNKEY`, `_CHECK`) where the driver reports one, as `modernc.org/sqlite` does, so a trigger's `RAISE` of the same text is no violation, and from SQLite's message otherwise; the columns, or the name of an index over an expression or of a check, from the message, without the code the driver appends. A unique violation is named by the declared `quarry.Unique` over its columns, or as the key, a `*quarry.ConstraintError` matching `quarry.ErrConflict`; a `NOT NULL` violation is none, and stays the driver's error.

## Supported SQLite

quarry's SQLite statements need **SQLite 3.47.0** or later (`MinSQLiteVersion`), with its JSON functions, which are built in unless a build omits them. The JSON functions decide the release. From 3.45.0 they compare a path's label with a member's name as decoded, so a member encoding/json wrote escaped (`"a<b"`) is the one `$."a<b"` names, where an older release finds none and `json_set` appends a second member. From 3.47.0 they read an escaped double quote inside a quoted label, where an older release ends the label there: `$."x\".y"` reads as the members `x\` and `y"`, and `json_set` creates them. The statements also use the `->` operator (3.38.0), which reads a document member's JSON text, row values (3.15.0: a keyset seek over several keys, `(a, b) > (?1, ?2)`, and a key set of several columns, `(a, b) IN (SELECT … FROM json_each(?1))`), `ON CONFLICT DO NOTHING` (3.24.0), window functions (3.25.0), `NULLS FIRST` / `NULLS LAST` (3.30.0), a materialized common table expression (`AS MATERIALIZED`, 3.35.0: an include's and an expansion's owners, read once each) and `unhex` (3.41.0: a decimal key of an owner's listed pairs, which JSON carries as its hex). An older SQLite refuses those when it prepares a statement; quarry has no fallback SQL for any of them.

`New` enforces the minimum: it reads `sqlite_version()` once and refuses an older library with a `*VersionError` (`Have`, `Need`; `errors.As`): `quarrysql: SQLite 3.46.1 is older than 3.47.0, the oldest release quarry's plans run on`. Every connection of a `*sql.DB` comes from one driver, and so from one library, so the one check covers them all, and a statement never meets a library that misreads a member name: a JSON Patch writes any document member, `"` and `\` in its name included. `CheckVersion(version)` is the same check on a release string.

| Driver | SQLite it runs |
|---|---|
| `modernc.org/sqlite` | the release it bundles, at the version this module requires |
| `github.com/mattn/go-sqlite3` | the release it bundles: 3.54.1 in v1.14.53 (`SQLITE_VERSION` in its `sqlite3-binding.c`); built with the `libsqlite3` tag, the system's library, which must meet the minimum itself |

`TestDriver_MeetsTheSQLiteMinimum` opens `modernc.org/sqlite` at the version this module requires, checks that the release above is `MinSQLiteVersion` and that the bundled library passes `CheckVersion`, and runs each construct it lists, a label compared as decoded and one holding an escaped double quote included. `TestNew_RefusesAnOlderSQLite` opens the provider over the bundled library with the release it needs raised past the bundled one, and gets the `*VersionError`. The functions run on any release.

## Configuration

`Config` is what `Open` opens, loaded through [`github.com/ashtonian/pkg/config`](../../config/README.md) (its `koanf` names and defaults) or built in code. `Open` checks every setting whichever way it was built, and refuses one out of range naming it (`quarrysql: max_open_conns: 0: must be at least 1`); its errors never quote the DSN.

| Setting | Type | Default | Description |
|---|---|---|---|
| `dsn` | string (sensitive) | `:memory:` | The database: a file path (absolute, `./` or `../`, ending `.db`, `.sqlite` or `.sqlite3`), a `file:` URI, or `:memory:`, with any parameter of modernc.org/sqlite but the ones `Open` sets. Refused: a connection string of another database, a `sqlite://` URL (the driver would open it as a file name), an extended-length path (`\\?\`, which the driver splits at its `?`), and the parameters `_txlock`, `_busy_timeout`, `_timeout` and `_pragma=foreign_keys(…)` |
| `max_open_conns` | int | `1` | Connections the database holds open, all kept idle and never recycled (an in-memory database lives only while a connection to it is open). An in-memory database without `cache=shared` is a database per connection: `Open` refuses more than 1 for one. A file database in WAL mode reads concurrently on more |
| `busy_timeout` | duration | `5s` | How long a statement waits for another connection's write lock before failing with `SQLITE_BUSY` (`_busy_timeout`); 0 fails at once, negative is refused |
| `settle_timeout` | duration | `10s` (`quarry.DefaultSettleTimeout`) | Bounds each statement that settles a write in a transaction the resource is scoped to (`RELEASE SAVEPOINT`, `ROLLBACK TO SAVEPOINT`), which runs past the caller's cancellation. The `COMMIT` or `ROLLBACK` of a transaction the provider begins itself takes no deadline, since an interrupted `COMMIT` could have taken effect; SQLite runs it in process, and its wait for a lock is the busy timeout's. Must be positive |
| `catalog_timeout` | duration | `5s` (`quarry.DefaultCatalogTimeout`) | Bounds each read of the catalog that checks the resources' tables, unique constraints and has-many rules (`Provider.Check`, or a resource's first request), and is its only bound outside a transaction, since the read answers every request waiting on it; in a transaction the request's context bounds it too. Must be positive |
| `skip_catalog_check` | bool | `false` | Read no catalog, for a database whose schema the connection cannot inspect: no table, declared unique constraint or has-many's `OnDelete` is checked, and `Provider.Check` returns nil (`SkipCatalogCheck`) |
| `reader_max_open_conns` | int | `0` | Connections of a read-only pool on the database's file that lists, facets and gets outside a transaction read on ([reader pool](#sqlite-configuration)), all kept idle and never recycled; `0` opens none, and every read runs on the database's own connections. Refused above 0 for an in-memory database, which no other pool shares as a file, and below 0 |
| `no_foreign_keys` | bool | `false` | Open connections that enforce no foreign key (`_pragma=foreign_keys(0)`), for a schema whose foreign keys the application does not want enforced. The catalog check then refuses every has-many whose `OnDelete` is not `Orphan`, since no rule would be carried out |

`Open` puts `_busy_timeout` (from `busy_timeout`), `_txlock=immediate` and `_pragma=foreign_keys(1)` (`foreign_keys(0)` under `no_foreign_keys`) in the DSN, so every transaction on its database begins `IMMEDIATE` and every connection enforces the schema's foreign keys, the application's own on `DB()` included. The journal mode is the DSN's ([SQLite configuration](#sqlite-configuration)). With `reader_max_open_conns` above 0, `Open` opens a second pool on the same file, its [reader](#sqlite-configuration): its connections take the DSN's parameters and the busy timeout, `_txlock=deferred` and `_pragma=query_only(1)`, so they never take the write lock and refuse every write.

`New` takes these options:

| Option | Type | Default | Description |
|---|---|---|---|
| `SettleTimeout(d)` | `time.Duration` | `10s` (`quarry.DefaultSettleTimeout`) | As `settle_timeout` above. Must be positive. |
| `CatalogTimeout(d)` | `time.Duration` | `5s` (`quarry.DefaultCatalogTimeout`) | As `catalog_timeout` above. Must be positive. |
| `SkipCatalogCheck()` | — | the check reads the catalog | As `skip_catalog_check` above. A table the database lacks then fails the statements that name it (`no such table`) rather than the check, a declared unique constraint no index holds goes unnoticed until a write violates the index the database does hold, and no has-many's `OnDelete` is held to the foreign keys; violations are named alike either way. |
| `Reader(db)` | `*sql.DB` | none: every read runs on `New`'s database | Runs the reads outside a transaction on `db`, a read-only pool of `New`'s database file ([reader pool](#sqlite-configuration)). `New` reads `db`'s SQLite version as its own and refuses a nil `db` and its own database, before any statement; a pool whose main database is not `New`'s file; and any beside a database in memory. `db` stays the caller's to close. |
| `RequireTenancy()` | — | a resource may declare neither | Every resource bound on the provider declares `quarry.TenantColumn` or `quarry.Global`: `quarry.New`, `Definition.Bind` and `Model.Bind` refuse one that declares neither with `quarry.ErrTenancyUndeclared` naming its table, so a multi-tenant application fails at startup rather than at a scoped request (500 E2122). It is the application's declaration, so `Config` has no key for it. Leave it out in a single-tenant application, whose resources declare neither ([tenancy](../docs/schema-configuration.md#tenancy)). |
| `Observer(o)` | `quarry.Observer` | none: nothing is reported | Reports each stage the provider runs to `o`: every statement of a resource's requests and every one that begins or settles their transaction or savepoint ([observing stages](../docs/operations.md#observing-stages)). The `COMMIT` and `ROLLBACK` of a transaction the application began and wrapped (`Tx`) are the application's and are not reported; the requests run in it are. `o`'s methods must not panic; a typed nil pointer is an observer whose methods are called. |

`Open` and `Choice` take the same options after `Config`, applied after the settle timeout, catalog timeout and catalog check `Config` sets. The connection, its pool limits, its journal mode and its transaction mode belong to the caller's `*sql.DB`, set as [SQLite configuration](#sqlite-configuration) lists. The functions take no configuration: they are pure and deterministic.

## SQLite configuration

What a SQLite database needs to serve quarry, whether `Open` opens it or the application opens it for `New`, and how to back it up. Each setting names the test that holds it: the on-disk tests (`ondisk_integration_test.go`) run in the integration lane on a database file in the test's temporary directory, `Open`'s refusals (`open_test.go`) in the unit lane.

```go
// Open: the journal mode in the DSN; the busy timeout, IMMEDIATE transactions and foreign keys are Open's.
db, err := quarrysql.Open(ctx, quarrysql.Config{DSN: "./app.db?_journal_mode=WAL", MaxOpenConns: 4,
	BusyTimeout: 5 * time.Second, SettleTimeout: quarry.DefaultSettleTimeout})

// New: all four in the DSN of a database the application opens (modernc.org/sqlite's names; mattn/go-sqlite3 reads _foreign_keys=1).
sqlDB, err := sql.Open("sqlite", "./app.db?_journal_mode=WAL&_txlock=immediate&_busy_timeout=5000&_pragma=foreign_keys(1)")
```

| Setting | Set it to | Default | Without it | Test |
|---|---|---|---|---|
| Journal mode: `_journal_mode` in the DSN, or `_pragma=journal_mode(WAL)` | `WAL` on a file database | SQLite's rollback journal (`DELETE`) | A reader's transaction holds a writer's `COMMIT` until the reader ends | `TestOnDisk_AWriterBesideAReader`, `TestOnDisk_AReopenKeepsRowsStoredResultsAndCursors` |
| Busy timeout: `Open`'s `busy_timeout`, `_busy_timeout` (ms) in the DSN | How long a writer may wait for another's write lock | `Open`: `5s`; modernc.org/sqlite: `0`; mattn/go-sqlite3: `5000` | A writer that finds the lock held fails at once with `SQLITE_BUSY` | `TestOnDisk_AWriterWaitsForTheWriteLockUpToTheBusyTimeout` |
| Transaction mode: `_txlock` in the DSN | `immediate` | `Open`: `immediate`; both drivers: `deferred` | A write in the application's own `*sql.Tx` that reads before it writes fails with `SQLITE_BUSY_SNAPSHOT` once another writer commits between | `TestOnDisk_UpdatesHoldTheWriteLockFromTheirReadToTheirWrite`, `TestOnDisk_AnUpdateInADeferredTransactionFailsWhenAnotherWriterCommitsBetweenItsReadAndWrite` |
| Connections: `max_open_conns`, `SetMaxOpenConns` | `1` for `:memory:`; more for a file in WAL mode | `Open`: `1` | Each connection to `:memory:` is a database of its own | `TestOpen_RefusesNamingTheSetting`, `TestOpen_SharedInMemoryOnSeveralConnections` |
| Reader pool: `Open`'s `reader_max_open_conns`, `quarrysql.Reader` | Above 0 on a file database in WAL mode, for reads beside a writer | none | Every read outside a transaction takes one of the database's own connections, which a writer's transaction holds while it writes | `TestOpen_ReaderReadsTheFileAndWritesNothing`, `TestNew_RefusesAReaderOfAnotherDatabase`, `TestCorpus/Reader_ServesReadsOutsideATransaction` |
| Foreign keys: `Open`'s `no_foreign_keys`, `_pragma=foreign_keys(1)` in the DSN | On | `Open`: on; SQLite: off | The schema's foreign keys are not enforced, so a has-many's `OnDelete` is not carried out, and the catalog check refuses every rule but `Orphan` | `TestOpen_EnforcesForeignKeys`, `TestCorpus/CatalogCheck_HoldsTheDeleteRules` |

**Journal mode.** In SQLite's default rollback-journal mode a writer commits only once no reader holds the database: while a reader's transaction is open, a write's `COMMIT` waits up to the busy timeout and then fails (`quarry: devices: commit: database is locked (5)`), keeping nothing, and its connection is left outside any transaction for the next. In WAL mode readers and one writer run at once: a reader's transaction keeps the snapshot its first read took while the writer commits, without waiting. WAL is a property of the database file, set once and kept across a close and reopen. It keeps a `-wal` and a `-shm` file beside the database, and every process that opens the database shares the `-shm` file's memory, so they run on one host, never over a network filesystem. An in-memory database has no WAL. Held by `TestOnDisk_AWriterBesideAReader` (both modes, with a busy timeout of 0, so any wait fails) and `TestOnDisk_AReopenKeepsRowsStoredResultsAndCursors` (the mode kept across a reopen).

**Busy timeout.** SQLite has one write lock per database. A transaction that finds it held waits up to its connection's busy timeout, then fails with `SQLITE_BUSY` (`database is locked (5)`): `quarry: devices: begin: database is locked (5)` for an update. `Open` sets it from `busy_timeout`; a database the application opens sets `_busy_timeout`, since modernc.org/sqlite's default, 0, fails at once (mattn/go-sqlite3's is 5000). Keep write transactions short: every other writer waits behind one. Held by `TestOnDisk_AWriterWaitsForTheWriteLockUpToTheBusyTimeout`: with no timeout the update fails at once, having written nothing; with one it writes once the other writer commits.

**Transaction mode.** A write that reads before it writes needs the write lock from its read to its write. The provider begins the transactions it settles itself — a write's own, and `Provider.Begin`'s — with `BEGIN IMMEDIATE`, which takes the lock as the transaction begins, whatever `_txlock` the DSN names. `database/sql` begins the application's own `*sql.Tx`, the one `Tx` wraps, in the DSN's mode: `_txlock=immediate` makes it a write transaction from its start (`Open` sets it). Begun `DEFERRED`, the drivers' default, it holds only a read snapshot once a write in it has read, and when another writer commits before the write writes, it fails at once, whatever the busy timeout, with `database is locked (517)` (`SQLITE_BUSY_SNAPSHOT`): the write keeps nothing, and the application rolls the transaction back and retries it. An update that writes without reading first (no `SkipUnchanged`, no batch) waits for the lock as any writer does. Held by `TestOnDisk_UpdatesHoldTheWriteLockFromTheirReadToTheirWrite` — an update skipping unchanged rows, a batch, and an update in `Provider.Begin`'s transaction, on a DSN without `_txlock`, and one in the application's transaction begun `IMMEDIATE`: another writer, with no busy timeout, fails at the update's write — and by `TestOnDisk_AnUpdateInADeferredTransactionFailsWhenAnotherWriterCommitsBetweenItsReadAndWrite`.

**Connections.** Each connection to `:memory:` without `cache=shared` is a database of its own, so it takes one connection, and `Open` refuses more. A file database takes several: in WAL mode they read at once, and their writes take turns on the write lock. Every connection stays open (no lifetime or idle timeout): a connection is an in-process handle with nothing to refresh.

**Reader pool.** A provider opened with a reader (`Reader`, or `reader_max_open_conns` through `Open`) runs every read outside a transaction on the reader's connections: `List`, `ListPartial`, `Facets`, `Get`, `GetPartial` and `GetMany`, their includes and expansions, and a one-snapshot list's deferred read transaction (`quarry.OneSnapshot`). Everything else runs on the database `New` was given: every write, every request in a transaction the resource runs in (`In`, `Provider.Transact`), the application's own statements (`QueryStatement`), the catalog check, and a read that asks for the writer with `quarry.Primary()`. The reader reads the same file, so it sees every write the database committed; unlike a replica's, its reads never miss one. In WAL mode its reads and the database's one writer run at once, neither waiting for the other, so a single writer connection (`max_open_conns` 1, which keeps every write transaction strictly ordered) serves beside several readers; in rollback-journal mode a reader's open transaction holds off the writer's `COMMIT`, as any reader's does, so a reader pool pays off in WAL mode alone. A database the application opens for `Reader` takes quarry's functions (`Register`), `_pragma=query_only(1)` so nothing writes on it, `_txlock=deferred` so a read transaction takes no write lock, and the busy timeout. A reader that keeps a transaction open holds back the WAL's checkpoint, so the `-wal` file grows until it ends: keep read transactions short. Every stage run on the reader reports `quarry.Stage.Reader` ([observing stages](../docs/operations.md#observing-stages)).

**Backup.** Copy a live database with `VACUUM INTO` or SQLite's online backup API, not by copying its file: in WAL mode committed transactions sit in the `-wal` file until a checkpoint moves them into the database file. Either runs beside a writer in WAL mode and copies what is committed: the rows, and index entries that agree with quarry's functions. Open the copy as the original was opened, with the functions registered; it resumes the original's keyset cursors.

- `VACUUM INTO 'path'` (on `Database.DB()`, or a database the application opened) writes a compacted copy in rollback-journal mode, rebuilding every index, so an index on quarry's functions needs them on the connection that runs it: on a connection without them it fails with `no such function: parse_decimal_key`. Open the copy with `_journal_mode=WAL` to serve it in WAL mode.
- The online backup API copies the database page by page, WAL mode included, and calls no function. modernc.org/sqlite offers it on its connection, through `sql.Conn.Raw`:

  ```go
  conn, err := db.DB().Conn(ctx)
  defer conn.Close()
  err = conn.Raw(func(driverConn any) error {
  	source := driverConn.(interface{ NewBackup(string) (*sqlite.Backup, error) })
  	backup, err := source.NewBackup("/backups/app.db")
  	if err != nil {
  		return err
  	}
  	_, err = backup.Step(-1) // every page in one step
  	return errors.Join(err, backup.Finish())
  })
  ```

  The copy holds the connection, one of the pool's, while it runs. mattn/go-sqlite3 offers the API on the destination's connection: `(*SQLiteConn).Backup("main", source, "main")`.

Held by `TestOnDisk_ABackupCopiesRowsStoredResultsAndCursors` (each way, beside a writer holding an uncommitted change, the online backup also on a connection without the functions) and `TestOnDisk_VacuumIntoNeedsQuarrysFunctions`.

## External Dependencies

- `modernc.org/sqlite`, the driver `Open` opens databases through and `Register` registers the functions with, at the version this module's `go.mod` requires (a pure-Go SQLite; no cgo).
- `github.com/ashtonian/pkg/quarry` at this module's own version: quarry and its provider modules release together at one version ([versions](#versions)).
- For `New` on another driver: `database/sql` and that driver, running at least `MinSQLiteVersion`, with every function `Functions()` lists registered. Statements that compare decimals, filter, sort or facet an int or float path, decide geo predicates, or skip unchanged rows need them.

## API Reference

- `Open(ctx, cfg Config, opts ...Option) (*Database, error)`: registers the functions, opens `cfg.DSN` through modernc.org/sqlite with the settings above, a read-only pool of its file when `cfg.ReaderMaxOpenConns` is above 0, and the provider on them (`New` and `Reader`, configured by `cfg` and then `opts`) under `ctx`; a failure closes what it opened.
- `Database`: `Provider()` (the provider to build resources on), `DB()` (the `*sql.DB`, for the application's schema, its own statements and a transaction it shares with quarry), `Reader()` (the reader's `*sql.DB`, nil without one), `Ping(ctx)` (a readiness probe of both), `Close()`.
- `Choice(cfg Config, opts ...Option) quarryprovider.Choice`: this provider by its name, opened from `cfg` and `opts` (`Open`), for `quarryprovider.Open` to choose among the providers a binary links.
- `New(ctx, db *sql.DB, opts ...Option) (*quarry.Provider, error)`: the provider over `db`, after the version check, which runs under `ctx`. `db` stays the caller's to close. Refuses a nil `db` and a non-positive settle timeout.
- `Tx(tx *sql.Tx) *quarry.Tx`: a transaction the application began on the provider's database, for `quarry.Resource.In`. Commit or roll it back through `tx` or the returned `*quarry.Tx`.
- `Name` (`"sqlite"`): the provider's name in configuration, `quarry.Provider.Name()`.
- `SettleTimeout(d)`, `CatalogTimeout(d)`, `SkipCatalogCheck()`, `RequireTenancy()`, `Observer(o)`, `Reader(db)`, `Option`: the options of `New`, `Open` and `Choice`.
- `MinSQLiteVersion`, `CheckVersion(version)`, `VersionError{Have, Need, Reader}`: the minimum, its check, its refusal, `Reader` set when the library refused is the reader's.
- `Register()`: registers the ten functions with modernc.org/sqlite's `"sqlite"` driver, once per process; it returns its first result on every call. `RegisterOn(d *sqlite.Driver)`: registers them on a `sqlite.Driver` the caller constructs, which then carries them on its own connections only; package-level registrations, `Register`'s included, never reach a constructed driver. Register before the database opens its first connection: modernc.org/sqlite installs registered functions on each connection it opens afterwards.
- `Functions()`: the table both install, as `Function{Name, NArgs, Call}`, for registering with another SQLite driver ([below](#another-sqlite-driver)). `Decimal(v)`, `DecimalKey(v)`, `DecimalFloat32(v)`, `NetworkKey(v)`, `IntervalKey(v)`, `GeoNear(…)`, `GeoInBox(…)`, `GeoCoveredBy(…)`, `Canonical(v, kind)`, `Fold(v)`: the functions over one SQLite value, and the constants `DecimalFunc`, `DecimalKeyFunc`, `DecimalFloat32Func`, `NetworkKeyFunc`, `IntervalKeyFunc`, `GeoNearFunc`, `GeoInBoxFunc`, `GeoCoveredByFunc`, `CanonicalFunc` and `FoldFunc` their SQL names.

The resource methods (`List`, `Facets`, `Get`, `QueryStatement`, `Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore`, `In`) are the root package's, run by the SQL executor. A statement's failure is a `*quarry.StatementError` naming it, wrapped once with the table: `quarry: devices: owner: …`, `… current: …`, `… conflict: …`, `… lock: …`, `… relations: …`, `… reread: …`, `… page: …`, `… count: …`, `… facets: …`, `… include tags: …`, `… query: …`, and the transaction's `begin`, `savepoint`, `release savepoint`, `rollback to savepoint`, `rollback` and `commit`. `errors.As` reaches it and the driver's error under it; `quarrypgx` names its statements the same way.

## Functions

**When a function fails**
- A connection opened before `Register`, or a database whose driver never registered the functions: every statement on a decimal field or an int or float path, and every facet of a number, fails with SQLite's `no such function: parse_decimal` (or `parse_decimal_key`, `parse_decimal_float32`), every geo filter with `no such function: parse_geo_near` (or `parse_geo_in_box`, `parse_geo_covered_by`), every list of a resource keyed by an inet or cidr with `no such function: parse_network_key`, every interval filter with `no such function: parse_interval_key`, every search and `$ilike` filter with `no such function: quarry_fold`, every update of a resource that declares `UpdatedAt` with `no such function: quarry_stamp`, and an update that skips unchanged rows (`SkipUnchanged`) and writes a column [compared by value](#change-comparison) with `no such function: parse_canonical`. quarry never falls back to a rounded comparison or key, a spherical distance, or a comparison of stored text.
- `Register` failing: `quarrysql: registering parse_decimal: a function named "parse_decimal" is already registered` means another package registered that name with modernc.org/sqlite first. The functions before the taken name in `Functions()` are registered and the rest are not, so fix the conflict rather than retrying: `Register` returns its first result on every call. `RegisterOn` fails the same way on a driver that already has a name, and is not memoized: call it once per driver.
- A value that holds no decimal (a JSON boolean, a string with an exponent, text that is no number, a BLOB): NULL, so a filter treats it as missing, as `filter.PathValue` does.
- An interval column's value that holds no interval's ISO 8601 text (PostgreSQL's `1 mon`, a number, a BLOB, `infinity`): `parse_interval_key` is NULL, so no interval filter matches the row, `$ne` and `$nin` included, as for a NULL. Find such rows with `SELECT … WHERE col IS NOT NULL AND parse_interval_key(col) IS NULL` and store each value's canonical text (`core.Interval`'s `String`).
- `parse_network_key: invalid inet "…"` or `parse_network_key: want an inet or cidr value's text, got …`: a list of a resource keyed by an inet or cidr met a key another writer stored as something other than a network value's text, and failed. The function never reads such a key as NULL, which would order its row apart from PostgreSQL and the memory provider. Find the rows by the text the error quotes, or with `SELECT key FROM t WHERE typeof(key) <> 'text'`, and store each value's text.
- A point member that holds no coordinate (missing, JSON `null`, a boolean, an object or array, text float8 rejects such as `1_0`, a value beyond float8's range): the point is NULL, so the geo filter is unknown and `$not` does not select the row. PostgreSQL refuses the query on any of these but a missing or null member; check the stored documents when the two disagree. A member holding `NaN` or `Infinity` is a coordinate on both, and its point is near, in and on nothing.
- `parse_canonical: want the comparison kind as text, got …` or `parse_canonical: no comparison kind "…"`: hand-written SQL called the function with a kind `filter.SQLiteDialect` never passes; the error comes on the first row.
- `parse_canonical: document: decoding the stored document: …` (or `array:<type>: …`): a statement with the change predicate (`SkipUnchanged`, `patch.WithChangePredicate`) met a row whose document or array column another writer filled with text that is not JSON, or not valid UTF-8; nothing was written. A resource's update that skips unchanged rows of an untyped document usually fails first, reading its targets (`quarry: <table>: current: column <col>: …`). Find the rows with `SELECT … WHERE json_valid(col) = 0`, then repair the value, or write it with an update that does not skip unchanged rows, which replaces it. PostgreSQL fails the same statement with `invalid input syntax for type json`.
- `parse_geo_near: geo: decode point: …`: the stored point is not JSON (`json()` in the plan reports malformed JSON first). `want the point's member names as text`, `want the point as JSON text`, `want a number for operand n`, `parse_geo_covered_by: want the polygon as a WKB blob` or `geo: want a little-endian one-ring polygon WKB`: hand-written SQL called a geo function with arguments `filter.SQLiteDialect` never binds. The operands are checked before the point, so the error comes on the first row, a NULL point's included. The dialect passes `json(column)`, the member names as text, numbers, and the polygon `geo.AppendPolygonWKB` writes.

The constants `DecimalFunc`, `DecimalKeyFunc`, `DecimalFloat32Func`, `NetworkKeyFunc`, `IntervalKeyFunc`, `GeoNearFunc`, `GeoInBoxFunc`, `GeoCoveredByFunc` and `CanonicalFunc` hold the SQL names below, as `filter.SQLiteDialect` calls them.

| SQL | Returns | Used for |
|---|---|---|
| `parse_decimal(x)` | `x`'s canonical decimal text (`core.DecimalText`): plain notation, no exponent, no leading or trailing zeros, `0` for either zero; NULL when `x` holds no decimal | facet terms, a decimal field's value as a statement reads it (`filter.FieldExpr`), whether an int or float path's member written with an exponent or more than 1000 characters is a number member |
| `parse_decimal_key(x)` | a BLOB whose bytes order as `x`'s value, equal exactly where the values are; NULL exactly where `parse_decimal(x)` is | equality, `$ne`, `$in` / `$nin` against each member's key, ranges, `ORDER BY`, keyset seeks, range facets |
| `parse_decimal_float32(x)` | the canonical decimal text of `x` rounded to float32 (an INTEGER, a REAL or TEXT holding a JSON number literal); NULL for anything else or a value beyond float32's range | facet terms of a `float32` field, whose REAL column holds the double of the float32 (`0.10000000149011612` for `0.1`) |
| `parse_network_key(x)` | for `x` the text of an inet or cidr value, a BLOB whose bytes order as PostgreSQL orders the values (`core.NetworkKey`): the family (IPv4 first; an IPv4-mapped IPv6 address is IPv6), the network address, the prefix length, then the address, so `10.0.0.0/8` comes before `10.0.0.0/16` and `9.255.0.0/16` before `10.0.0.0/7`; equal exactly where the values are; NULL for NULL; an error for anything else | `ORDER BY` and keyset seeks of a resource keyed by an inet or cidr column |
| `parse_interval_key(x)` | for `x` an interval's ISO 8601 text, a 16-byte BLOB equal exactly where PostgreSQL holds the intervals equal, a month as 30 days and a day as 24 hours (`core.IntervalKey`: `P1M`, `P30D` and `PT720H` share one), and ordered bytewise as PostgreSQL orders them: the whole days (months·30 + days + ⌊µs/86400e6⌋) as a big-endian int64 with its sign bit flipped, then the microseconds within the day; NULL for NULL and for anything that holds no interval's text | an interval's `$eq`, `$ne`, `$in` / `$nin` against each member's key, and an interval array's element conditions ([interval equality](../docs/schema-configuration.md#interval-equality)) |

`x` is read as:

| SQLite value | Decimal |
|---|---|
| INTEGER | its digits |
| REAL | its shortest decimal form |
| TEXT holding a JSON number literal (`10.50`, `1.05e1`) | its value: a `TEXT` column's exact decimal, or a document member's number as `->` returns it |
| TEXT holding a JSON string literal (`"9.50"`) | its content, if it is a decimal in plain notation of at most 1000 characters: a document member's string, as `filter.PathValue` reads a decimal member |
| anything else (NULL, a BLOB, JSON `null` / `true` / an object, other text) | none: NULL |

The key is a sign byte (negative, zero, positive), then for a nonzero value `0.d₁…dₙ × 10^e` the exponent `e` biased to two big-endian bytes and the digits; a negative's exponent and digits are complemented and end with `0xFF`, so a greater magnitude orders lower.

### Geo functions

| SQL | Returns | Used for |
|---|---|---|
| `parse_geo_near(point, latKey, lonKey, lat, lon, meters)` | 1 when the stored point lies within `meters` of `(lat, lon)` by the geodesic distance on the WGS 84 ellipsoid, as PostGIS's `ST_DWithin` measures geography (Karney's algorithm, to nanometres), else 0; a stored latitude beyond a pole is coerced as geography coerces it; NULL when the point is | `$near` |
| `parse_geo_in_box(point, latKey, lonKey, south, north, west, east)` | 1 when the stored point lies in the box or on its edge, else 0; NULL when the point is | `$within` and `$intersects` a box |
| `parse_geo_covered_by(point, latKey, lonKey, polygon)` | 1 when the stored point lies in the polygon or on its boundary (the ring's winding number, as PostGIS's point-in-polygon test), else 0; NULL when the point is. `polygon` is a little-endian one-ring polygon WKB in lon/lat order | `$within` and `$intersects` a polygon |

`point` is the column's JSON text (`json(column)` in the plan); it is NULL when the column is NULL, is not an object, or lacks a coordinate under `latKey` or `lonKey`. A duplicated member reads its last value, as jsonb keeps it. Each member is read as PostgreSQL reads `(doc->>'lat')::float8`:

| Member | Coordinate |
|---|---|
| a JSON number (`10`, `1e1`) | its value |
| a JSON string float8 accepts: decimal (`"10"`, `" 10 "`, `"1e1"`, `".5"`), hexadecimal (`"0x10"`, `"0x1.8"`, `"0x1p3"`), `"NaN"`, `"Infinity"`, `"-inf"` | its value; a point holding NaN or an infinity is near, in and on nothing |
| missing, JSON `null`, a boolean, an object, an array, a string float8 rejects (`"1_0"`, `"1e"`, `"ten"`), a value beyond float8's range (`1e400`, `"1e-400"`) | none: the point is NULL |

### Change comparison

| SQL | Returns | Used for |
|---|---|---|
| `parse_canonical(x, kind)` | The form two stored values of one value share, as text: the form `ComposedPatch.Apply` compares too (`internal/canonical`); NULL when `x` is; `x` itself when it is a scalar that holds no value of `kind`; an error when it is a document or array that holds no JSON value | The change predicate of an update that skips unchanged rows (`SkipUnchanged`, [skipping unchanged rows](../docs/patches.md#skipping-unchanged-rows)): `(col COLLATE BINARY IS NOT ? AND parse_canonical(col, kind) IS NOT parse_canonical(?, kind))` |

`kind` is the column's comparison kind, as `filter.SQLiteDialect` passes it from the type the patch's path declares:

| `kind` | Columns | Form of `x` |
|---|---|---|
| `document` | A JSON document, a column declared `json` or `jsonb`, a document whose members a patch writes | The document as PostgreSQL's `jsonb` text compares: members sorted and unspaced, a duplicated member by its last value, and each number in the one spelling of its value and display scale, the literal's fractional digits less its exponent — its coefficient without leading zeros, trailing zeros folded into the exponent where it has no display scale (`1e2`, `100` and `10e1` as `1e2`; `1.50e1` and `15.0` as `150e-1`; `-0` as `0`; `1.0` as `10e-1`), never padded out, so `1e100000` stays seven characters |
| `array:<type>`, `array` | A native array of elements of `<type>` (`array:uuid`, `array:float`), or of no scalar type | The array unspaced, each element in its type's canonical value (`core.NormalizeStored`): a UUID in lower case, a timestamp at its instant, a float by its value keeping its zero's sign; an element that holds no value of its type, and every element of `array`, as written |
| `decimal` | A decimal | Its canonical decimal text, as `parse_decimal` reads `x` |
| `uuid`, `timestamp`, `date`, `time`, `interval`, `inet`, `cidr`, `macaddr` | A column of that type | The canonical text of the value `x` holds (`core.NormalizeStored`): `0190a5b4-…` for `{0190A5B4-…}`, `2026-01-01T00:00:00.000000000Z` for `2025-12-31T19:00:00-05:00`; an interval's fields, so `P30D` written over a stored `P1M` is a change, as PostgreSQL's stored text is, though a filter finds them equal |

A scalar `x` holds no value of its kind when it is a BLOB (as `parse_decimal` reads one) or text that does not parse as the kind, such as a legacy midnight timestamp in a date column. Such an `x` is returned as it is, which no form of another value equals, so the predicate compares it as stored, as `Apply` does, and never reports a false "unchanged": the write stores quarry's text. A document or array `x` — text or a BLOB — that is not one JSON value, or not valid UTF-8, is an error, which fails the statement: no form decides whether a write changes it, PostgreSQL's cast to `jsonb` refuses a `text` column's alike, and `Apply` refuses it. Text, an integer, a float and a boolean column compare as stored, with no call.

### Search fold

| SQL | Returns | Used for |
|---|---|---|
| `quarry_fold(x)` | `x`'s text, or a BLOB's bytes read as text, lower-cased by Unicode's simple mapping, one code point to one (`core.FoldText`; `İ` to `i`, `Σ` to `σ`), each byte that is not UTF-8 kept; NULL for NULL; an INTEGER or REAL as it is | `$ilike`: `quarry_fold(<field>) LIKE ? ESCAPE '\'`, and substring search: `instr(quarry_fold(<field>), ?) > 0` for each searched field, the pattern or query folded in Go by the same mapping, so each finds on SQLite what it finds on the memory provider and CockroachDB, where SQLite's own `lower()` and `LIKE` fold ASCII letters alone ([search folds](../docs/capabilities.md#search-folds)) |

### Update stamp

| SQL | Returns | Used for |
|---|---|---|
| `quarry_stamp(at, stored, step)` | The later of `at`, the stamp's time, and `stored`, the stamp the row holds, plus `step` microseconds, as canonical text (`core.StampAfter`); `at` for a NULL `stored`. A `stored` or `at` that is not RFC 3339 text, or a BLOB of it, and a `step` that is not a positive INTEGER, is an error, which fails the statement | `quarry.UpdatedAt` on every update, batch row, replace, soft delete and restore: `"updated_at" = quarry_stamp(?n, "updated_at", 1)`, so each write of a row stamps it later than the last under SQLite's write lock ([update stamps](../docs/schema-configuration.md#update-stamps)) |

The newer functions' names take quarry's prefix; the older functions keep `parse_`, the prefix expression indexes in existing databases name them by.

### Another SQLite driver

`Functions()` is the registration contract for a database the application opens on another driver and hands to `New`: each entry's `Name` is what `filter.SQLiteDialect` calls, `NArgs` how many arguments it passes, and `Call` the implementation over the `database/sql/driver` values a scalar function receives. Register every entry, as a deterministic function: SQLite uses an index on an expression only when its functions are deterministic. `New` checks the release the database runs ([supported SQLite](#supported-sqlite)).

| Name | Arguments |
|---|---|
| `parse_decimal` | 1 |
| `parse_decimal_key` | 1 |
| `parse_decimal_float32` | 1 |
| `parse_network_key` | 1 |
| `parse_interval_key` | 1 |
| `parse_geo_near` | 6 |
| `parse_geo_in_box` | 7 |
| `parse_geo_covered_by` | 4 |
| `parse_canonical` | 2 |
| `quarry_fold` | 1 |
| `quarry_stamp` | 3 |

Every interval filter calls `parse_interval_key`, every search and `$ilike` filter `quarry_fold`, and every update of a resource that declares `UpdatedAt` `quarry_stamp`. A program that registers each entry of `Functions()` gets them with the others; one that registers the functions by name must add them, or each interval filter fails with `no such function: parse_interval_key`, each search and `$ilike` filter with `no such function: quarry_fold` and each such update with `no such function: quarry_stamp`.

The functions need nothing from modernc.org/sqlite, but this package registers them with it and opens its databases through it, so a program on another driver that imports it links modernc.org/sqlite too.

## Versions

quarry and its provider modules release together, at one version: require `quarry` and `quarry/quarrysql` at the same one, as `go get` of both `@latest` does, and as each release of this module requires its own release of quarry. The provider runs on quarry's internal contract, which no other module implements and which changes between releases, so a build that pairs this module with another release of quarry fails to compile at this module's `contract.go`, naming this module's release and then quarry's as `[major][minor][patch]` arrays:

```text
quarrysql/contract.go:21:84: cannot use [releaseMajor][releaseMinor][releasePatch]struct{}{} (value of type [0][18][0]struct{}) as [0][19][0]struct{} value in variable declaration
```

Here quarrysql 0.18.0 meets quarry 0.19.0: move both to one release. Dependabot updates them as one group.

## Build and test

From this module's directory (the repository's `go.work` builds it against the working tree's quarry):

```sh
go test -tags=unit -race ./...           # the version check, Open's settings, the functions, the examples
go test -tags=integration ./...          # TestCorpus: quarry's database corpus on SQLite; the on-disk tests
go test -tags=integration -run 'TestCorpus/ExecutorContract' .   # one case
go test -tags=unit -run '^$' -bench BenchmarkListPartial -benchmem .   # a wide row's page, whole and under a field mask
```

`make test-quarry-unit` and `make test-quarry-integration` run them with quarry's other modules. `TestCorpus` (`corpus_integration_test.go`) runs quarry's database corpus (`internal/corpus`) on SQLite through this package, as `quarrypgx`'s runs it on PostgreSQL: the executor contract (changed and unchanged rows, junction counts, rollback, savepoints, batches, pages, transactions), the row contract over every row shape, and the list, filter, patch, key, value, update, policy, relation and tenancy cases, the decimal and geo matrices among them (`TestCorpus/(DecimalMatrix|NumberKeys|GeoMatrix|FilterMatrix)$`). This package's own tests cover `Open`'s settings, the version check, transactions and savepoints, a connection wait under the caller's context, and the functions. The on-disk tests (`TestOnDisk_*`, `ondisk_integration_test.go`) run on a database file in the test's temporary directory and hold each setting of [SQLite configuration](#sqlite-configuration): a reopen, a reader beside a writer in each journal mode, the busy timeout, the write lock each update path takes, and backups. They coordinate the connections through channels, a statement hook (`HookedFileDB`, `dbtest.OnStatement`) and SQLite's own locks, never sleeps, so they are deterministic under `-race`. Of the functions, `TestDecimalKey_EqualExactlyWhereTextIsEqual` compares every pair of stored forms in SQL (INTEGER, REAL, TEXT in plain and exponent notation, a member's JSON string, either zero, BLOB, NULL and text that is no number), and each with the canonical text a filter binds: two keys are equal exactly where `parse_decimal`'s texts are, and NULL together; `TestDecimalKey_AgreesWithDecimal` holds `Decimal` and `DecimalKey`, called directly, to the same rule over Go values a driver hands them (zero of either sign, an integer and a REAL around 2^63, REALs that are not finite), and pins each one's text; `TestCanonical` calls `parse_canonical` in SQL over each kind's stored forms, a BLOB, NULL and the kinds it refuses. `internal/canonical` checks that two stored forms share a form exactly where they are one value, and that a form's form is itself; `TestCorpus/ComposedPatch_ApplyAgreesWithTheDatabase` checks that SQLite's change predicate reaches `Apply`'s verdict over values another writer stored in other forms. `internal/decimals` checks over generated literals that the key orders as `core.CompareDecimals` does; `internal/geo` checks the distance against GeographicLib's test set, and with PostGIS (`QUARRY_POSTGIS_DSN`) thousands of seeded distances and points on polygons' vertices and edges against PostGIS.

## Operations

- *Timeouts*: every statement of a list, and of a write up to its settle, takes the caller's context, as does a write's or `Provider.Begin`'s wait for a connection; give the request a deadline. The `BEGIN IMMEDIATE`, a one-snapshot list's `BEGIN DEFERRED`, and the settle run past the caller's cancellation: in a scoped transaction each settling statement is bounded by `SettleTimeout` (default `10s`); the `COMMIT` or `ROLLBACK` of a transaction the provider began takes no deadline, and the busy timeout bounds its wait for a lock.
- *Transactions*: a write holds a write transaction from its first statement (an update's `Current` or `Owner`, a delete's `lock`, a create's first `insert`) to its last; a batch holds one for every chunk. Keep batches bounded (`quarry.WriteLimits`, `quarry.WithLimits`) so the write lock is short. A one-snapshot list (`quarry.OneSnapshot`) holds a read transaction and a connection from its page to its last include; in rollback-journal mode every writer's `COMMIT` waits for it ([lists](#architecture)).
- *Health*: `Database.Ping(ctx)` answers a readiness probe, pinging the reader too when one is open (`quarrysql: pinging the reader: …`). `Database.Close` closes both.
- *Backups*: `VACUUM INTO` or the online backup API, beside the running service in WAL mode ([backup](#sqlite-configuration)); never a copy of the database file alone.
- *Observability*: the package emits no metrics or logs of its own. `Observer` reports each statement as a stage, under its name and relation, whose `Statement()` is the name its failure carries (`quarry.StatementError.Statement`), with its parameters' types, the rows it read or changed and its error ([observing stages](../docs/operations.md#observing-stages)): every statement of a resource's requests (a create's `insert` and a delete's `lock` and `delete` among them), the catalog check's `catalog`, and the `begin` (taking a connection and its `BEGIN` together), `commit`, `rollback`, `savepoint`, `release savepoint` and `rollback to savepoint` that hold them, and the `begin`, `commit` and `rollback` of a transaction `Provider.Begin` began. The `COMMIT` and `ROLLBACK` of the application's own transaction (`Tx`) are its own, and are not reported. Without an observer a stage costs one nil check and no allocation. A missing function registration surfaces as the statement error under [functions](#functions).
- *Cost*: one Go call per row for each decimal expression a statement evaluates, and for each number a facet keys. An update that skips unchanged rows makes two `parse_canonical` calls per row for each by-value column whose stored text differs from the written one, each decoding and re-encoding a document or array, linear in its text, and none for a row that holds that text. A key is one byte for zero; otherwise the value's significant digits plus three bytes, and one more for a negative, which ends with a terminator. A list of a resource keyed by an inet or cidr makes one `parse_network_key` call per row it orders or seeks over, each parsing the key's text, unless an index on the key serves it; the key is 10 bytes for an IPv4 value and 34 for an IPv6 one. An interval filter makes one `parse_interval_key` call per row it compares, each parsing the stored text, unless an index on the key serves it, and one per operand or set member; the key is 16 bytes. A geo filter is one call per row, which decodes the point's JSON text: a distance then iterates a handful of times (more near the antipode), a polygon test is linear in its points (at most 100).
- *Indexes*: no index serves a geo filter, a search or an `$ilike` filter on SQLite; each reads every row its other predicates leave, calling `quarry_fold` once per row for each searched or matched field, so it costs O(rows × text). SQLite indexes an expression of deterministic functions. `CREATE INDEX … ON t (parse_decimal_key(amount), id)`, the key and then the keyset's tiebreaker, serves decimal equality, sets, ranges, sorts and keyset seeks. Beside it, `CREATE INDEX … ON t (parse_interval_key(retention))` serves an interval column's `$eq` and `$in`, which compare `parse_interval_key` of the column ([plan](../internal/corpus/intervals.go)); an interval array is JSON text, which no index reads. A resource keyed by an inet or cidr column orders and seeks its pages by `parse_network_key(key)`, which the primary key's own index on the text does not hold: `CREATE INDEX … ON t (parse_network_key(key))` serves its pages, forwards and backwards, without a sort ([plan](../internal/corpus/plans.go)); equality on the key still uses the primary key. An index on them needs the functions on every connection that writes the table, the `sqlite3` shell included, since its maintenance calls them. A [database enum](../docs/schema-configuration.md#database-enums) column holds its label as text and orders and seeks by its label's position, a `CASE` naming the labels in the tag's order from 0, which no index on the text holds: `CREATE INDEX … ON t (CASE level WHEN 'low' THEN 0 WHEN 'medium' THEN 1 WHEN 'high' THEN 2 END, id)`, the `CASE` as quarry writes it and then the keyset's tiebreaker, serves its sorts and keyset seeks without a sort ([plan](../internal/corpus/plans.go)), and an enum key's pages take the `CASE` alone; equality and sets compare the text, which an index on the column serves. The `CASE` calls no function. Recreate the index when the tag's labels change, since the `CASE` changes with them. A text that is no label orders as NULL: `CHECK (level IN ('low', 'medium', 'high'))` keeps it out of the column.
- *Stored results*: what `parse_canonical` returns is compared within one statement and is no persisted format: do not index it. What `parse_decimal`, `parse_decimal_key`, `parse_decimal_float32`, `parse_network_key` and `parse_interval_key` return for a stored value is a persisted format, held by every index on them; the bytes of `parse_decimal_key` are pinned by golden vectors in `internal/decimals`, those of `parse_network_key` in `core` (`network_key_test.go`), and those of `parse_interval_key` in `core` (`interval_key_test.go`). Any change in what one of them returns for a value already stored is a breaking change, whether it changes a key's bytes or which values have a result at all: 0.15.0 reads a BLOB as no decimal (NULL), where 0.14.0 read the decimal text a BLOB held. SQLite trusts a deterministic function to return what it returned when an index entry was written, so after such a release an index built before it answers equality, ranges, sorts and keyset seeks with other rows than a scan finds, without an error, until it is rebuilt: see [upgrading across a change in results](#upgrading-across-a-change-in-results).
- *Troubleshooting*:
  - `quarrysql: SQLite 3.x.y is older than 3.47.0`: the driver links, or with mattn's `libsqlite3` tag loads, an older SQLite. Move to a driver release that bundles a newer one, or upgrade the system library; `SELECT sqlite_version()` shows what it runs.
  - `quarrysql: dsn: …`, `quarrysql: max_open_conns: …`, `quarrysql: busy_timeout: …`, `quarrysql: settle_timeout: …`, `quarrysql: catalog_timeout: …`, `quarrysql: reader_max_open_conns: …`: `Open` refused that setting; the message says why, and never quotes the DSN.
  - `quarrysql: reader: its main database is not the writer's file` or `quarrysql: reader: the writer's database is in memory, …`: the `*sql.DB` given to `Reader` opens another file than `New`'s, or `New`'s is in memory; open the reader on the writer's file path, or open no reader. Neither quotes a path: compare `SELECT file FROM pragma_database_list WHERE name = 'main'` on both. `quarrysql: reader: SQLite …` and `quarrysql: reader: reading …` are the version check's and the file read's, on the reader.
  - `attempt to write a readonly database (8)` from the application's own statement on `Database.Reader()`: the reader is `query_only`; write on `DB()`.
  - A `-wal` file that keeps growing: a transaction stays open, often a read on the reader that is never ended, and the checkpoint cannot move past it; end it.
  - `quarry: items: table items: the database has no such table` (`quarry.ErrTableNotFound`): the catalog check found no schema holding the resource's table. Run the migrations, or fix the table's name (`main.items` names its schema); the next request reads again.
  - `quarry: items: table items: column version: the table has no such column` (`quarry.ErrColumnNotFound`): the table predates a column the resource declares, or the tag misnames it. `PRAGMA table_xinfo(items)` lists what the table has; add the column in a migration (`ALTER TABLE items ADD COLUMN …`), or fix the tag; the next request reads again.
  - `quarry: owners: declares OnDelete(Restrict) of relation "kids" (the default), which table kids does not hold: …` (`*quarry.DeclarationError`): the has-many's rule is not what the related table's foreign keys do. `no foreign key of its references …`: add the foreign key in a migration, or declare `quarry.OnDelete(quarry.Orphan)` when the rows are meant to outlive their owner. `the connection enforces no foreign key`: the database was opened without `_pragma=foreign_keys(1)` (or with `no_foreign_keys`). `its foreign key (…) … ON DELETE X`: declare the rule the key carries out, or change the key's `ON DELETE`. `PRAGMA foreign_key_list(kids)` shows what the table holds.
  - `quarry: items: declares Unique("items_sku", "sku"), which table items does not hold: …` (`*quarry.DeclarationError`): no unique index over the declared columns, or a `CREATE UNIQUE INDEX` of another name. `PRAGMA index_list(items)` and `PRAGMA index_info(<index>)` show what the table holds; make the migration and the declaration agree, and restart: the refusal holds for the resource's life.
  - `quarry: items: catalog: context deadline exceeded`: the read waited past `catalog_timeout` for a connection transactions held (outside a transaction, or in one on a pool of more than one); raise `max_open_conns` on a WAL database, or call `Provider.Check` before serving.
  - `quarry: items: owner: database is locked (517)` (`SQLITE_BUSY_SNAPSHOT`) from a write-only update in a `DEFERRED` transaction: on a pool of one, the resource's first request in it read the catalog there, which began the transaction's snapshot, and another process committed before the update wrote. Call `Provider.Check` before serving, or begin the transaction `IMMEDIATE` (`_txlock=immediate`, as `Open`'s database does).
  - `quarrysql: reading sqlite_version(): …`: `New` could not reach the database: the DSN names a path the process cannot open, or the driver is not registered under the name `sql.Open` used.
  - `begin: database is locked (5)` / `SQLITE_BUSY`: another writer held the write lock past the busy timeout. Check the busy timeout (`busy_timeout`; `_busy_timeout` on a database the application opened, which modernc.org/sqlite leaves at 0), then what holds the lock: a long batch, or a transaction the application left open.
  - `commit: database is locked (5)`: the database is in rollback-journal mode and a reader's transaction held it past the busy timeout. Nothing was kept. Open it in WAL mode (`_journal_mode=WAL`).
  - `owner: database is locked (517)` (`SQLITE_BUSY_SNAPSHOT`): a write in the application's own transaction, begun `DEFERRED`, read and then lost the race to write to another writer, whatever the busy timeout. Begin the application's transactions `IMMEDIATE` (`_txlock=immediate`, as `Open` does) and retry after a rollback ([transaction mode](#sqlite-configuration)).
  - A call that hangs where it should have panicked (a goroutine dump shows it in `(*sql.Rows).close`): the panic came from inside `rows.Scan` — an `sql.Scanner` field's own `Scan` — where `database/sql` holds the rows' lock without releasing it, so closing the rows as the panic unwinds waits forever and the connection is lost. Fix the scanner. A panic anywhere else, a document's `UnmarshalJSON` included, rolls the update back and frees the connection.
  - `no such savepoint: quarrysql_update`: the caller's transaction ended under the update (a `COMMIT` or `ROLLBACK` from another goroutine on the same `*sql.Tx`).
  - `quarry.ErrUpdateBatchTargets`: a batch named a key that is missing, deleted, another tenant's, outside the policy or at another revision; nothing was written.
  - `quarry.ErrProviderMismatch` from `In`: the transaction is another provider's (a `quarrypgx.Tx`); scope the resource to a transaction on its own provider.
  - `no such column` means the table and the columns `T`'s fields compile to disagree. `JSON scan source must be string or []byte` means a document column holds a number or a blob: store JSON text. `timestamp text` errors mean a timestamp column holds text quarry did not write; write `core.FormatTimestamp` or declare the column `DATETIME` for a driver that parses it. `no such function: parse_decimal` means `Register` ran after a database the application opened itself opened a connection, or not at all; `Open` registers first.
  - A build that fails at `contract.go`: quarry and this module are at different releases ([versions](#versions)).

### Upgrading across a change in results

Run these on a connection with the functions registered, through the application's driver: maintaining an index on them calls them, and the `sqlite3` shell has none of them. For each table `t` with an index on a decimal function of a column `amount`:

1. Find the values whose result changed; for 0.15.0, BLOBs: `SELECT count(*) FROM t WHERE typeof(amount) = 'blob'`. quarry writes a decimal as canonical TEXT, so only rows the application wrote itself, from a Go `[]byte`, hold one.
2. Convert them to TEXT: `UPDATE t SET amount = CAST(amount AS TEXT) WHERE typeof(amount) = 'blob'`.
3. Rebuild the indexes: `REINDEX t`, or each index by name. A value left unconverted is then NULL in the index as in a scan.
4. Check: `PRAGMA integrity_check(t)` returns `ok`. Before the rebuild it names each index that disagrees with its rows: `row 1 missing from index t_amount`.

Converting before the upgrade, on the release that wrote the BLOBs, keeps the indexes consistent throughout, since that release reads the converted text as it read the BLOB; steps 3 and 4 after the upgrade cost a rebuild and confirm it.

## Security

SQL text comes from the resource's compiled plans, never from request strings, and every value is a bound argument. The tenant, policy and deleted-row visibility come only from the `quarry.Scope` the call is given; the provider adds no predicate. Relation statements are keyed by the rows the owner statement returned, never by the keys the request named, so a request cannot change memberships of rows its scope does not admit. A stored document's member names are checked against its Go type when it is decoded, so a row whose document does not match is never returned. The DSN is a secret (`sensitive`): `Open`'s errors never quote it. The functions read only their arguments and have no side effects. The decimal functions allocate at most the value's digits (bounded by `core.MaxDecimalDigits`); `parse_canonical` allocates in proportion to the stored text, and pads a document number's scale only within that bound. A decimal string member longer than 1000 characters is NULL before it is parsed. A polygon blob must hold exactly the points its header counts, at least four of them with the last repeating the first, and its points must be finite, before it is read.

## Code Map

| File | Responsibility |
|------|----------------|
| [`open.go`](open.go) | `Config`, `Open`, `Database`, `Choice`: the database opened from configuration, its DSN checked and its connection limits set, and the reader's pool and DSN |
| [`quarrysql.go`](quarrysql.go) | `New`, `Tx`, `Name`, `SettleTimeout`, `Observer`, `Reader` and its checks of the reader's file; the database and transactions the SQL executor's steps run on (`internal/sqlexec`'s `Conn`, `DB` and `Tx`): statements one after another, the write transactions the provider begins (`BEGIN IMMEDIATE`) on a connection taken under the caller's context and settles itself, a one-snapshot list's read transaction (`BEGIN DEFERRED`), the application's transaction (`Tx`), the savepoint in a scoped transaction, and their settle, each statement a stage of the request's operation |
| [`functions.go`](functions.go) | `Function` and the `Functions` table, `Register`, `RegisterOn`, `Decimal`, `DecimalKey`, `DecimalFloat32`, `IntervalKey`, `GeoNear`, `GeoInBox`, `GeoCoveredBy`, `Canonical`, `Fold` and the function names |
| [`catalog.go`](catalog.go) | The catalog the root package's check reads (`internal/sqlexec`'s `Catalog`): the tables present and their unique indexes, one statement through SQLite's pragma functions, on the database or a request's transaction holding the pool's only connection |
| [`violation.go`](violation.go) | A statement's constraint violation as the executor names it (`backend.Violation`): its kind by the extended result code, its columns or name by SQLite's message |
| [`version.go`](version.go) | `MinSQLiteVersion`, `CheckVersion`, `VersionError`, and the `sqlite_version()` read `New` checks |
| [`contract.go`](contract.go) | The compile-time check that quarry is at this module's release ([versions](#versions)) |
| [`../internal/decimals`](../internal/decimals/decimals.go) | `Value` (a SQLite value as a decimal), `Float32Value` (as a float32), `Member` (a document member as a decimal), `Key`, the function names |
| [`../internal/canonical`](../internal/canonical/canonical.go) | `Kind`, `KindOf`, `ParseKind`, `Text` (a stored value's comparison form, which `ComposedPatch.Apply` compares), `Value` (the form, or a value that holds none as itself), `Decode`, the function name |
| [`../internal/geo`](../internal/geo/geo.go) | `Distance` (WGS 84 geodesic, ported from GeographicLib), `Geodetic`, `Box`, `CoveredBy`, `Near`, `ReadPoint` / `ReadPointJSON` and `Coordinate` (a stored point, its members read as float8), the polygon WKB, the function names |
| [`example_test.go`](example_test.go) | The quarry README's quick start and a membership update, run with their output checked |
| [`corpus_integration_test.go`](corpus_integration_test.go) | `TestCorpus`: quarry's database corpus on SQLite |
| [`workload_integration_test.go`](workload_integration_test.go) | `TestWorkload` and `BenchmarkWorkload`: the corpus's database workload on SQLite, its query plans and its requests' allocations held to their budgets ([database workload](../docs/operations.md#database-workload)) |
| [`sqlite_test.go`](sqlite_test.go) | `MemoryDB`, `HookedMemoryDB`, `HookedFileDB`, `ReaderFileDB`: the in-memory and file databases this module's tests open, the last a WAL file with a `query_only` reader |
| [`ondisk_integration_test.go`](ondisk_integration_test.go) | The on-disk tests that hold [SQLite configuration](#sqlite-configuration), and a one-snapshot list beside another writer |
| [`partial_integration_test.go`](partial_integration_test.go) | A list under a field mask (`ListPartial`) selecting only the mask's columns and the page's own, in the statement text, and its partial items |
| [`bench_test.go`](bench_test.go) | `BenchmarkListPartial`: a 100-row page of wide rows from an in-memory database through `List` and `ListPartial`, whole and under a two-field mask, encoded ([field mask](../docs/queries.md#field-mask)); `BenchmarkListExpand`: a page of owners with their children as keys, as a second list, and expanded, whole and under a mask; `BenchmarkStages`: a list and an update on a provider without an observer and on one observed by a counter, the cost of reporting stages |
| [`connection_integration_test.go`](connection_integration_test.go) | A connection wait under the caller's context, and a connection left usable by a statement that ended its transaction |
| [`drivers_test.go`](drivers_test.go) | The [supported SQLite](#supported-sqlite) check: the required driver's release and the constructs the minimum is for |
| [`violation_internal_test.go`](violation_internal_test.go) | The violations `modernc.org/sqlite`'s errors report, and SQLite's messages without a result code, classified |
| [`export_test.go`](export_test.go) | `NewBackend`: the provider's `backend.Provider`, which the corpus drives below the root package |
| [`imports_test.go`](imports_test.go) | No HTTP stack linked (`net/http`) |
