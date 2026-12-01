# Choosing a provider

[Package overview](../README.md)

A provider is the database every resource built on it runs on, chosen once at startup. The providers are alternatives with one API for different runtime requirements: an application opens one, builds its resources on it, and serves every request from it. Nothing in quarry layers one provider over another, runs two side by side for one resource, or moves data between them; an application that needs its data in another provider moves it itself. Each provider is a module of its own, released with quarry at one version, so a binary carries only the drivers of the providers it links; [`quarryprovider`](../quarryprovider/README.md) opens the one a configuration names among those.

## Which provider serves which requirement

| | Memory | SQLite | PostgreSQL | CockroachDB |
|---|---|---|---|---|
| Module | [`quarrymem`](../quarrymem/README.md) | [`quarrysql`](../quarrysql/README.md) | [`quarrypgx`](../quarrypgx/README.md) | [`quarrycrdb`](../quarrycrdb/README.md) |
| Opened by | `quarrymem.Open(ctx, quarrymem.Config)` | `quarrysql.Open(ctx, quarrysql.Config)`, or `quarrysql.New` on a `*sql.DB` | `quarrypgx.Open(ctx, quarrypgx.Config)`, or `quarrypgx.New` on a `*pgxpool.Pool` | `quarrycrdb.Open(ctx, quarrycrdb.Config)`, or `quarrycrdb.New` on a `*pgxpool.Pool` |
| Serves | A process whose data lives and dies with it: tests, embedded tools, WebAssembly, demonstrations | One process with its own database: in memory, or a file | A service on a database server, several replicas on one database | A service on a distributed SQL cluster: data replicated across nodes or regions, writes that scale past one server |
| Data outlives the process | No | With a file DSN | Yes | Yes |
| Schema | Declared by the resources from their types | The application's | The application's | The application's |
| Runs without a filesystem or driver | Yes: `GOOS=wasip1 GOARCH=wasm`, no directory preopened | No | No | No |
| Concurrency | Reads never wait; one writer at a time | One writer at a time (`_txlock=immediate`) | Row locks | `SERIALIZABLE` transactions and row locks; a write in a transaction of its own runs again after a serialization failure |
| Bound on its size | `max_rows` per table | The disk | The server | The cluster |
| Driver linked | None | `modernc.org/sqlite` (pure Go) | `github.com/jackc/pgx/v5` | `github.com/jackc/pgx/v5` |

## Capabilities

Every provider runs the same requests through the same resource API, and quarry's database corpus ([`internal/corpus`](../internal/corpus/)) holds each to the same assertions: `TestCorpus` in [`quarrymem`](../quarrymem/corpus_integration_test.go), [`quarrysql`](../quarrysql/corpus_integration_test.go), [`quarrypgx`](../quarrypgx/corpus_integration_test.go) and [`quarrycrdb`](../quarrycrdb/corpus_integration_test.go). Its database workload, `TestWorkload` in the same four, holds them to the same answers on a seeded catalog, and the SQL providers' plans to structural budgets ([database workload](operations.md#database-workload)). The memory provider runs every case that does not need SQL and skips each that does, naming why. An operation a provider does not support is refused before anything runs, with an `*quarry.UnsupportedError` naming the provider and the operation (`errors.Is(err, quarry.ErrUnsupported)`).

The [capability matrix](capabilities.md) lists what each provider runs and refuses: the filters of each type, a list's capabilities, each update and patch operation, scopes and policies, transactions and the operations that need SQL, every cell linking the corpus cases that execute it on that provider. How each provider runs them, and what the corpus does not hold:

| | Memory | SQLite | PostgreSQL | CockroachDB |
|---|---|---|---|---|
| Lists, facets and includes | Evaluated in Go (`filter.Evaluate`), relations resolved through lookups of the related tables | Compiled to SQL in its dialect | Compiled to SQL in its dialect | Compiled to SQL in its dialect, which orders as PostgreSQL does ([differences](#cockroachdbs-differences-from-postgresql)) |
| Creates, replaces, updates, deletes, restores and their batches | Applied to the stored tables under the one writer: a patch through `patch.ComposedPatch.Apply`, a hard delete's has-many rules carried out by the provider, as no foreign key does | Compiled to SQL in its dialect, run in one transaction | Compiled to SQL in its dialect, run in one transaction | Compiled to SQL in its dialect, run in one transaction, run again after a serialization failure |
| A key the database generates (`quarry.DatabaseKeys`) or a column it fills (`quarry.DatabaseDefault`) | Refused: memory tables hold no defaults | Read back by `RETURNING` | Read back by `RETURNING` | Read back by `RETURNING` |
| Terms facets of `float32` values | Yes | Yes | Yes | Refused when the resource is built: [`TestNew_RefusesFacetsTheDialectCannotKey`](../capability_test.go); facet a `float64` field |
| A primary key of inet or cidr values, paged in PostgreSQL's network order ([network keys](schema-configuration.md#network-keys)) | Yes | Yes, through `parse_network_key`; index it | Yes, served by the primary key | Refused when the resource is built: [`KeyTypeWalks`](../internal/corpus/key_walks.go); key the table by another column |
| Interval filters, by value as PostgreSQL compares intervals: `P30D` matches `1 mon` ([interval equality](schema-configuration.md#interval-equality)) | Yes, by `core.IntervalKey` | Yes, through `parse_interval_key`; index it | Yes, the column's own `=`, served by its index, custom and generic | Yes, as an exact `DECIMAL` of seconds, since CockroachDB's own `=` disagrees; index the expression, `(v::DECIMAL)`: [`IntervalGridSQL`, `IntervalPlans`](../internal/corpus/intervals.go) |
| A database enum column or key (`storage:"enum"`), ordered by label position ([database enums](schema-configuration.md#database-enums)) | Yes, by the tag's labels | Yes, through a `CASE` of the labels on `TEXT`; index it | Yes, the enum type's own order, served by its index | Yes, the enum type's own order: [`EnumKeys`, `EnumColumns`](../internal/corpus/enum.go) |
| Declared column types checked against the database (`Provider.Check`, or a resource's first request; [the catalog check](operations.md#the-catalog-check)) | Nothing to check: the resource declares the table ([`CatalogCheck_NothingToCheckWithoutACatalog`](../internal/corpus/catalog.go)) | No column type to check: the tag's labels are the order; each table is checked present ([`CatalogCheck_FindsATableCreatedLater`](../internal/corpus/catalog.go)), read in a request's transaction when that holds the pool's only connection, which a read on the pool would wait for ([`CatalogCheck_ReadInTheRequestsTransaction`](../internal/corpus/catalog.go)), and on another connection of a larger pool | Each enum column, directly or through a domain, against the type's labels, one catalog read for every pending resource: [`CatalogCheck_RefusesWhatTheSchemaContradicts`](../internal/corpus/catalog.go) | As PostgreSQL: [`CatalogCheck_RefusesWhatTheSchemaContradicts`](../internal/corpus/catalog.go) |
| Declared columns found in their tables (`Provider.Check`, or a resource's first request) | Nothing to check: the resource declares the table | Each column a statement names, by name as SQLite compares it, ignoring ASCII case, generated columns included (`pragma_table_xinfo`): [`CatalogCheck_FindsAColumnAddedLater`](../internal/corpus/catalog.go), [`CatalogCheck_FindsAColumnAsSQLiteNamesIt`](../internal/corpus/catalog.go) | Each column a statement names, by its exact name: [`CatalogCheck_FindsAColumnAddedLater`](../internal/corpus/catalog.go) | As PostgreSQL: [`CatalogCheck_FindsAColumnAddedLater`](../internal/corpus/catalog.go) |
| Declared unique constraints (`quarry.Unique`) checked against the database | Nothing to check: the provider keeps an index of each declaration itself | Any unique index over its columns, since SQLite keeps no name of a `UNIQUE` clause's index; a named `CREATE UNIQUE INDEX` by its name: [`CatalogCheck_RefusesAUniqueTheSchemaLacks`](../internal/corpus/writes.go) | A unique index of its name over its columns, from `pg_index`, in the round trip of the columns' read; none under `SkipCatalogCheck`: [`CatalogCheck_RefusesAUniqueTheSchemaLacks`](../internal/corpus/writes.go) | As PostgreSQL: [`CatalogCheck_RefusesAUniqueTheSchemaLacks`](../internal/corpus/writes.go) |
| A unique conflict (`quarry.ErrConflict`, `*quarry.ConstraintError`) | The provider's own indexes, NULLs distinct, checked row by row; names the batch row | SQLite's result code and message; the declared constraint found by its columns | SQLSTATE `23505`; the declared constraint found by its name, the key by the catalog's name of its constraint | As PostgreSQL: [`Insert_Conflicts`, `Update_UniqueConflicts`](../internal/corpus/writes.go) |
| SQL builders before `Provider.Check` | Unsupported: no SQL | Built: SQLite types every parameter itself ([`CatalogCheck_BuildersOnCockroachDBWaitForIt`](../internal/corpus/catalog.go)) | Built: PostgreSQL types every parameter itself ([`CatalogCheck_BuildersOnCockroachDBWaitForIt`](../internal/corpus/catalog.go)) | Refused with `quarry.ErrCatalogUnchecked` until a read has found every table the resource's statements name, its own and its relations', and the scope's policy lookup tables (`Provider.Check(ctx, tables...)`): the parameters it binds are typed by the catalog ([`CatalogCheck_BuildersOnCockroachDBWaitForIt`](../internal/corpus/catalog.go), [`TestPolicyLookup_OnATableNoResourceNames`](../quarrycrdb/exec_mode_integration_test.go)) |
| Geo filters on a JSONB point | Yes (`filter.Evaluate`) | Yes, through `quarrysql`'s functions | Yes, with PostGIS | Yes, decided in exact SQL arithmetic, no spatial extension: [`GeoFilters_CockroachDecidesAsGo`](../internal/corpus/geo.go) |
| Native `geography` / `geometry` storage | Refused, E2115: [`TestEvaluateRefusals`](../filter/evaluate_test.go) | Refused, E2115: [`TestGeoSQL_NativeStorageNeedsPostGIS`](../filter/geo_test.go) | Yes, with PostGIS | Refused, E2115: [`TestGeoSQL_NativeStorageNeedsPostGIS`](../filter/geo_test.go) |
| One snapshot per list (`quarry.OneSnapshot`): page, total, facets and includes | Every list, asked or not ([`TestConcurrentUpdates_ListsReadOneState`](../quarrymem/concurrency_test.go)) | A read transaction on one connection, or any transaction the resource runs in ([`TestOnDisk_OneSnapshot`](../quarrysql/ondisk_integration_test.go)) | `REPEATABLE READ READ ONLY` in the list's own batches, or a transaction at `REPEATABLE READ` or `SERIALIZABLE`; refused at `READ COMMITTED` with `quarry.ErrSnapshotIsolation` ([`TestList_OneSnapshot`](../quarrypgx/quarrypgx_integration_test.go)), and behind PgBouncer in statement pooling mode with `quarry.ErrUnsupported` ([`TestPgBouncer_StatementModeRefusesTransactions`](../quarrypgx/pgbouncer_integration_test.go)) | The same `BEGIN`, which CockroachDB runs `SERIALIZABLE`, at one timestamp, run again after a serialization failure; in a transaction at `SERIALIZABLE` or a follower read; refused at `READ COMMITTED` with `quarry.ErrSnapshotIsolation` ([`TestList_OneSnapshot`](../quarrycrdb/snapshot_integration_test.go)) |
| `quarry.ErrCommitUnknown` (a commit that went unanswered) | Never: the commit runs in the process | Never: SQLite's commit always answers | Possible ([`commit_test.go`](../internal/pgxconn/commit_test.go)) | Possible, and on an ambiguous result (`40003`) ([`commit_test.go`](../internal/pgxconn/commit_test.go)) |
| `quarry.ErrSerialization` (a write aborted to keep transactions serializable) | Never: one writer at a time | Never: one writer at a time | Under `REPEATABLE READ` or `SERIALIZABLE`, or a deadlock; returned, never run again | Any write or one-snapshot list: one in a transaction of its own runs again, up to `max_attempts`; one in the application's transaction returns it, and the transaction is aborted ([transactions and retries](../quarrycrdb/README.md#transactions-and-retries)) |
| Follower reads (a snapshot in the past, served by the nearest replica) | No | No | No | `quarrycrdb.FollowerRead`; a write in one refused: [`TestFollowerRead_RefusesWrites`, `TestFollowerRead_RefusesInsertsAndDeletes`](../quarrycrdb/open_integration_test.go) |
| Reads outside a transaction on a reader ([reader handles](#reader-handles)) | No: one store in the process | A read-only pool of the same file (`reader_max_open_conns`, `quarrysql.Reader`), which sees every commit; beside one writer in WAL mode | A replica's pool (`reader.dsn`, `quarrypgx.Reader`), which may lag the primary; `quarry.Primary()` reads on the writer | Another cluster's pool, or a gateway's (`reader.dsn`, `quarrycrdb.Reader`); a stale read of the cluster itself needs none (follower reads). Held by [`Reader_ServesReadsOutsideATransaction`](../internal/corpus/reader.go) on the three |

On every provider a write (a create, replace, update, delete or restore) that fails in the application's transaction leaves the transaction usable, its own writes undone by its savepoint ([`Writes_InTheCallersTransaction`](../internal/corpus/writes.go)), with one exception: on CockroachDB a write's `quarry.ErrSerialization`, once the transaction has read or written, means the database aborted the whole transaction, which no savepoint recovers, so the application rolls it back and runs it again from its start ([`TestUpdate_InTheCallersTransactionReturnsTheSentinel`](../quarrycrdb/retry_integration_test.go)). A write that is the transaction's first statement keeps the contract there too: CockroachDB restarts the transaction at its savepoint ([`TestUpdate_FirstInTheCallersTransactionRecoversAtItsSavepoint`](../quarrycrdb/retry_integration_test.go)).

## CockroachDB's differences from PostgreSQL

CockroachDB reads PostgreSQL's SQL, and `filter.CockroachDialect` renders what it answers differently so that a request returns what it returns on PostgreSQL, or refuses it. Each difference, how quarry renders or refuses it, and the test that holds it, is in [`quarrycrdb`'s table](../quarrycrdb/README.md#differences-from-postgresql):

- string order by code point, a linguistic-collation column read by code point too, and case-insensitive columns declared `STRING COLLATE "und-u-ks-level2"`;
- each of a row's spellings in a junction column of a case-insensitive relation key's own type (`CITEXT` or that collation) takes a place of the include's cap;
- `$ilike` and substring search lower-case both sides as the other providers fold them, served by a trigram index on the lowered column;
- NaN orders after `+Infinity`;
- a sort that includes a nullable, float, decimal or expression key is served by no CockroachDB index, so each page sorts the rows its filter selects;
- `float32` terms facets refused;
- JSON documents compared in PostgreSQL's canonical number form, with exponents bounded to ±100000;
- containment served by an inverted index;
- MAC addresses stored as `STRING`, networks as `INET`, intervals read as ISO 8601 text, timestamps at microseconds rounded half up;
- intervals compared as an exact `DECIMAL` of seconds, since CockroachDB's own interval `=` disagrees with PostgreSQL's on fields of mixed signs, and indexed on that expression;
- a key of inet or cidr values refused, since CockroachDB orders an `INET` by its prefix length before its network;
- geo filters decided in exact SQL, native geo storage refused;
- `SERIALIZABLE` transactions with retries, and follower reads;
- the parameters CockroachDB cannot type itself in some pgx execution modes, an array compared with a `CITEXT` column and a value written to a domain-typed or a `CITEXT[]` column, cast to the types the catalog check read, so every mode runs every statement;
- an append to a `CITEXT[]` column, which CockroachDB serves through no function, made to it as `STRING[]` and cast back;
- a `CITEXT` key column equated with a `STRING` one, which CockroachDB does not compare, read as a `STRING`, so it pairs as PostgreSQL's `text = text` does;
- not rendered around yet: a membership change on a junction of domain-typed columns, which CockroachDB refuses in some pgx execution modes; and an include's or expansion's read of each owner's pairs, which CockroachDB does not stop at the cap.

## Reader handles

A SQL provider opened with a reader runs every read outside a transaction there: `List`, `ListPartial`, `Facets`, `Get`, `GetPartial` and `GetMany`, their includes and expansions, and a one-snapshot list's transaction (`quarry.OneSnapshot`). The rest runs on the provider's database, the writer: every write, every request in a transaction the resource runs in (`Resource.In`, `Provider.Transact`), the application's own statements (`Resource.Query`), the catalog check, and a read that asks for the writer with `quarry.Primary()`. Writes are never sent to the reader, so its sessions can refuse every write, and the split is per request, never per statement: a list's page, total, facets and includes read on one handle.

```go
db, err := quarrypgx.Open(ctx, cfg) // cfg.Reader.DSN names the replica; reader.dsn in configuration
page, err := devices.List(ctx, req, scope)                       // on the replica
_, err = devices.Update(ctx, patch, quarry.ByKey(key), scope)    // on the primary
row, err := devices.Get(ctx, nil, key, scope, quarry.Primary())  // on the primary: sees the update
```

- **SQLite** opens a second pool on the same file, `query_only` and `DEFERRED` (`reader_max_open_conns`, or `quarrysql.Reader` on a pool the application opens). It reads what the writer committed, so it never lags; in WAL mode its reads and the writer's transactions never wait for each other ([reader pool](../quarrysql/README.md#sqlite-configuration)).
- **PostgreSQL** opens a pool on a read replica, or a pooler that routes to one (`reader.dsn` and its own pool limits, or `quarrypgx.Reader`). A replica applies commits after they return, so a read there may miss the caller's own write: read it with `quarry.Primary()` ([read replicas](../quarrypgx/README.md#read-replicas)).
- **CockroachDB** opens a pool on another cluster that serves this one's data for reads, or a gateway (`reader.dsn`, or `quarrycrdb.Reader`), its one-snapshot lists retried as the writer's are ([reader](../quarrycrdb/README.md#reader)). Reads of the cluster itself that may be a little stale need no reader: a follower read is served by the nearest replica.
- **Memory** has none: its reads never wait for its writer.

Every stage run on the reader reports `quarry.Stage.Reader`, its `acquire` included ([observing stages](operations.md#observing-stages)). `New` checks the reader as it checks the database, its server or SQLite version, and refuses a nil reader and the writer's own handle before any statement; SQLite's also refuses a pool of another file. `Database.Ping` covers both handles, and `Database.Close` closes both.

## Integer storage

Every provider stores an integer within the 64-bit signed range, int64: SQLite's `INTEGER` is a 64-bit signed value, the memory provider stores an `int64` (`core.StorageValue`), and on PostgreSQL and CockroachDB declare an integer field's column `smallint`, `integer` or `bigint`, the widest its Go kind needs. A `uint64` field holds `0` to `math.MaxInt64` on every provider; a `numeric(20)` column under it gains nothing, since quarry refuses a value above int64 before any statement runs (`core.ErrIntegerBeyondStorage`), as a value no row holds:

| Where the value comes from | Refusal |
|---|---|
| A filter operand, alone or in a set | E2073 naming the field, the request's; an integer array's `$contains` operand is E2073 when the filter is parsed, since an array's elements read as JSON's portable integers |
| A patch value, an array element or an appended one included | E2077 naming the path, the request's |
| A cursor's bound | E2082, the invalid cursor: every bound is a stored value, so quarry minted no cursor holding it |
| A target key (`ByID`, `ByKeys`, a batch row's key) | `quarry.ErrKeyInvalid`, the caller's |
| An item route's key text (`ParseKey`) | `quarry.ErrNoSuchKey`: no row has that key |
| `Scope.Tenant` | `quarry.ErrTenantInvalid`, the server's |

A JSON path's number is a document member, which no integer column holds: PostgreSQL and CockroachDB compare it as `numeric` and `filter.Evaluate` exactly, so a `uint64` path operand above int64 filters there, while SQLite's driver binds no integer above int64, so on SQLite it is E2073 too. [`IntegersBeyondStorage`](../internal/corpus/values.go) holds a filter, a write and a cursor to these refusals on every provider.

## Reserved column names

Column names beginning with `quarry__` (`filter.ComputedColumnPrefix`), in any case, are reserved on every provider: the SQL providers' include and expansion statements name the columns they compute with it (`quarry__target`, `quarry__owner`, `quarry__rank`, `quarry__more`, `quarry__pair`), and a resource declares the same columns on whichever provider it runs. `New` refuses a field whose column begins with the prefix, naming the field and the column ([`TestNew_RefusesTheComputedColumnPrefix`](../resource_test.go)), and `filter.BuildExpandQuery` refuses to read a column of such a name. quarry never reads the catalog, so it cannot refuse a column of the table that no field declares; such a column, unread, never reaches an include or an expansion, which read the related rows' columns the resource reads and nothing else ([`ExpandReads_TableColumnsOfComputedNames`](../internal/corpus/pair_reads.go)).

An expansion computes the related rows' columns, a computed column (`ReadExpr`) among them, as the target's own statements do: its bare column names, a system column (`"<table>".xmin`) and the whole row (`to_jsonb("<table>")`) read the related table, whichever relation reaches it and whatever columns the owner's table or the junction share with it ([`ExpandReads_TermsReadTheTableAlone`](../internal/corpus/pair_reads.go)). On PostgreSQL every relation's columns are computed in the subquery that reads each owner's first pairs: a has-many's from its table alone, a many-to-many's and a belongs-to's from the target rows the pairs join, beside a junction that passes on its key columns alone, under reserved names; on SQLite beside the pairs, whose computed columns alone stand beside the table there. A computed column that reads a table column of a reserved name bare (`quarry__more`, `quarry__pair`) can be ambiguous (SQLSTATE 42702 on PostgreSQL), which is one more reason not to name a column with the prefix.

## Choosing

- The data must outlive the process, or several processes share it: PostgreSQL, or SQLite at a file path for one process.
- The process has no filesystem or may load no driver (a WebAssembly module under WASI, a sandbox), or every test should run without a database: memory. Its tables hold at most `max_rows` rows each, so size it from the largest table the process holds.
- Requests need stemmed full-text search (`quarry.SearchLanguage`): PostgreSQL or CockroachDB. Substring search runs on every provider, the memory provider's included.
- Requests need computed columns, the application's own SQL or SQL a handler composes (`ListQuery`, the builders): SQLite, PostgreSQL or CockroachDB.
- Reads outgrow the server that takes the writes: PostgreSQL with a reader on a read replica, or SQLite in WAL mode with a reader pool for one process ([reader handles](#reader-handles)); read what must follow a write with `quarry.Primary()`.
- The data must survive a node's or a region's failure, or writes must scale past one server: CockroachDB. Its writes retry serialization failures themselves, but a handler that runs writes in its own transaction must be able to run that transaction again (`Provider.Transact`).
- One binary that runs on any of them, chosen by its configuration: link each provider's module and pass each `Choice` to `quarryprovider.Open` (the [server example](../examples/server/README.md) links all three).

Where the providers differ in what a request returns — text order, timestamps, empty facets, isolation — the [memory provider's semantics](../quarrymem/README.md#semantics), [backend semantics](queries.md#type-capabilities) and each provider's README say how, and why it is not a defect.
