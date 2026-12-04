# quarry/quarrymem

quarry's in-memory provider, a module of its own: `github.com/ashtonian/pkg/quarry/quarrymem`. It holds every table in the process and needs no database, no file and no driver, so it runs wherever Go builds, `GOOS=wasip1 GOARCH=wasm` with no filesystem included. `Open` opens an empty database (`Database`) and the provider on it. Each resource built on the provider (`quarry.New(p, …)`) declares its table to the database: its key, every column of its type, and the pair table of each many-to-many relation it filters by or patches. The application writes rows with `Put` and `Delete`, alone or in a transaction of its own (`Begin`, `Txn`), and the resources list, facet, get, create, update, delete and restore them through the API every provider has, each request evaluated in Go under the rules the SQL providers render.

The provider's API is the one every quarry provider has: [`quarrysql`](../quarrysql/README.md) is SQLite's, [`quarrypgx`](../quarrypgx/README.md) PostgreSQL's, and [`quarryprovider`](../quarryprovider/README.md) opens whichever an application's configuration names among those its binary links (`Choice`). Providers are alternatives chosen at startup for different runtime requirements ([choosing a provider](../docs/providers.md)): quarry never moves data between them or runs one beside another. The memory provider serves a process whose data lives and dies with it — a test suite, an embedded tool, a WebAssembly module, a demonstration — and refuses what only SQL can do (`quarry.ErrUnsupported`): SQL builders, `QueryStatement`, full-text search, computed columns (`quarry.ReadExpr`), `StampSQL` and raw SQL policy constraints.

## Quick Start

```sh
go get github.com/ashtonian/pkg/quarry@latest github.com/ashtonian/pkg/quarry/quarrymem@latest
```

```go
db, err := quarrymem.Open(ctx, quarrymem.Config{MaxRows: 100_000})
defer db.Close()
devices, err := quarry.New[Device](db.Provider(), "devices", quarry.TenantColumn("tenant_id")) // declares the table

err = db.Put(ctx, "devices",
	quarrymem.Row{"id": "d1", "tenant_id": "t1", "name": "alpha", "updated_at": time.Now()},
	quarrymem.Row{"id": "d2", "tenant_id": "t1", "name": "beta", "updated_at": time.Now()})

page, err := devices.List(ctx, req, quarry.Scope{Tenant: "t1"})
res, err := devices.Update(ctx, patch, quarry.ByID("d1"), scope, quarry.SkipUnchanged())

// The application's writes and quarry's updates, committed together:
txn, err := db.Begin(ctx) // bound to ctx: it rolls back once ctx ends
defer txn.Rollback(ctx)   // after Commit, a no-op
err = txn.Delete(ctx, "devices", quarry.Key{"d2"})
scoped, err := devices.In(quarrymem.Tx(txn))
_, err = scoped.Update(ctx, patch, quarry.ByID("d1"), scope) // reads the delete, under a savepoint
err = txn.Commit(ctx)
```

A `Row` holds a value per column, each a Go value of the column's type as the application would bind it to SQL: a `time.Time` for a timestamp, a map, struct or `json.RawMessage` for a document. A column the row leaves out is NULL. The [server example](../examples/server/README.md) runs on this provider with `QUARRY_SERVER_DB_PROVIDER=memory`, seeded through `Put`.

## Architecture

```mermaid
flowchart LR
    app["Application: Put / Delete / Begin"] -->|"one writer at a time"| writer["write: copied trees"]
    res["quarry.Resource (List / Facets / Get / Create / Update / UpdateBatch)"] -->|"composed request, sink"| exec["executor (this package)"]
    exec -->|"reads"| snap["published snapshot: a B-tree per table"]
    exec -->|"updates"| writer
    writer -->|"commit: publish the next snapshot"| snap
    exec -->|"rows, through database/sql's conversion"| res
    res --> out["filter.Page[T] / quarry.UpdateResult[T]"]
```

**Tables.** A resource declares its table as it is built (`backend.Declarer`): its key and every column of its type, typed as the resource types them, and the pair table of each many-to-many relation its filters read or its patches write, keyed by every column of the pair: sources, targets, then the tenant. Resources on one table declare it together, each adding the columns it lacks after the others' (a row written before reads a column declared later as NULL); they must agree on its key and on every column both declare, or the later one is refused (`ErrTableMismatch`) and declares nothing. A write to a table or column no resource declared is an error.

**Store.** A table is a B-tree of rows (`github.com/tidwall/btree`, without its locks) ordered by key, each key column in its type's order (`core.CompareCanonical`). A row holds its key beside its values, each key column's value read once as it is written into the `core.Scalar` it compares as (`core.StoredScalarOf`), so a comparison of two keys in the tree, a seek and a sort of an update's targets compare Scalars (`core.OrderScalars`) and read no value: 32 bytes per key column and a 24-byte slice header per row, 56 bytes for a key of one column. A column no resource types, a pair table's tenant whose owner and target declare none, orders a number, a text and a boolean apart, by kind, rather than as one key. The set of trees is one immutable snapshot published through an atomic pointer: a read loads it once, so a list's page, count, facets and includes come from one state, and a read never waits. That is what `quarry.OneSnapshot()` asks of a list, so every list meets it, asked or not: on the database it reads the snapshot it loaded, and in a transaction (`Provider.Begin`) the transaction's own state, which no other write changes while the transaction holds the writer. There is one writer at a time, taken under the caller's context. A write copies each tree it changes the first time it changes it — an O(1) copy that shares the snapshot's nodes and copies each node as the write changes it, so readers of the snapshot never see the write — and its commit publishes the copies, with the snapshot's other trees, as the next snapshot. A write that fails publishes nothing.

**Values.** Each value is held in its storage form, exactly `core.StorageValue`'s, the form SQLite binds, so a filter selects the same rows of the same writes on either: a date or a timestamp as its canonical text (a timestamp in UTC at a fixed width, so text order is time order), a document, a geo shape or an array as its JSON text (a document's nil map as JSON `null`, which the row contract decodes only into a `json.RawMessage`), every other value as its `driver.Value`. Beside its text, a document or a geo shape is held read (`filter.DecodeDocumentString`: a `filter.Document`, which shares the text and indexes its values in fixed-size entries holding no pointer) and an array as a `filter.Document` of its elements (`filter.DecodeArray`: each the value `filter.ColumnValue` normalizes it to, held unboxed beside its canonical text), read once as the row is written: a filter, a sort key or a facet reads that, never decoding the text — a path's member found by binary search over its object's members, which the reading keeps sorted by key, and compared, sorted and counted from its entry without allocating — while a scan, a patch and a lookup read the text. A composed update's values are in that form too (`patch.ComposedPatch.Apply`), so a stored value and a written one compare as SQLite's change predicate compares them.

**Reads.** A get (`Get`, `GetPartial`, `GetMany`) reads the row of each key it names by its key, in O(log n), and holds it to the filter a list in its scope selects by, so it answers what the list would without reading the table; an existence check (`quarry.Resource.Exists`) is the same lookup, its row's key columns alone. A list is one pass over the rows its access path reaches, planned once from its filter's conjuncts, the scope's included (`accessFor`): a filter that holds every key column, every column of a declared `quarry.Unique` (of a `quarry.LiveUnique`, only where the read is held to the live rows) or the leading key columns, or every column of a foreign key's index, to values (`$eq`, `$in`, a key set), alone or under `$and`, reads only the rows those values name, each found in O(log n), in that order of preference; any other filter, a disjunction or a negation, a value its column cannot hold (`$eq null` among them), an index no write has built yet, and values so many that probing each costs more than reading the table, read every row. The path only narrows what is read: every row it reaches is decided by the whole filter, so a list finds what a scan finds. Each row the filter selects is counted and faceted, and, past the cursor, offered to a bounded top-k selection of the page size plus one in walk order. Each row's sort keys are read once, by an order compiled for each key (`filter.KeyValueOrder`), into the `core.Scalar`s they compare as: a value held in its canonical form, a timestamp's or a UUID's text, an int64, a float64, read as it is, and compared with `core.CompareScalars`, so a key is never parsed or boxed again. A page sorted by the table's key in one direction, with no facet, no count of a filter and no access path, reads the tree from its cursor and stops once it holds its rows; the count of no filter is the tree's size. A count alone (`quarry.Resource.Count`, a list for no rows that facets nothing) keeps no page: of no filter or search it is the tree's size, read without a row, and a count bounded by `quarry.UpTo(n)` stops its pass at the n-th matching row. Relation and membership predicates are resolved once per request (`filter.ResolveMemberships`) through lookups of the related tables; a governed list (`filter.RelationScope.RowTenant`) resolves them per row tenant. The resolved filter is compiled once for the table's rows (`filter.CompileFilterAt`), each column it reads found at its position in the row as it compiles, so a row is read by position without a lookup by name, and its operands, sets and key sets read once as `core.Scalar`s: a `$in`, `$nin` or key set of a key type — a resolved membership's among them — finds each row's value in O(1), without allocating, however many members it holds. A filter the SQL builders refuse is refused as it compiles, before any row is read, so an empty table refuses it as a SQL engine does. A lookup is compiled alike, its condition and its filter into one plan (`filter.CompileLookupAt`): each condition reads its column by position and compares it as its `LookupCond.Types` type it or, untyped, as the table declares the column, as SQL compares a column with a bound value — a column the table declares no type for, as the scalar each value is, as the tree keys it — so a lookup row is decided without typing its values or reading a column by name, and a lookup naming a column the table lacks is refused before any row is read. Includes are read once the page's keys are known (`backend.ListSink.Keys`, `filter.ResolveInclude`), and so are expansions: the include of the relation, then each kept key's target row by its key range in O(log n) (`filter.ResolveExpansion`); relation facets once per tenant of the population (`filter.ResolveRelationFacet`). A lookup plans its access path from its condition as a list does from its filter: one that holds a table's key, a unique constraint's columns, its leading key columns or a foreign key's columns to a set of values, as an include holds a pair table to the page's owners, reads each value's rows in O(log n), whether its condition types the columns as the table does or leaves them untyped, which compiles as the table's type; any other lookup, and one on a column of no declared type, reads the table.

**Rows.** A row reaches the resource's sink as `database/sql` would hand it over: each value converted into its destination with `sql.ConvertAssign`, a timestamp as a `time.Time` parsed from its canonical text, a document or an array as its JSON text, which the resource's row contract decodes as it decodes SQLite's (`Documents()` names no column).

**Updates.** `Update` and `UpdateBatch` run under the writer and decide what the SQL providers' statements decide, in their order:

1. The patch is composed (stamps and counters included) and refused if it assigns a key or the tenant, before the writer is waited for.
2. The targets are found: each key by an O(log n) lookup, or, for a filter, by one scan with its relations and memberships resolved once under the update's scope.
3. A batch finds every row's target, held to that row's filter, and refuses the batch unless every key found its row (`quarry.ErrUpdateBatchTargets`) before anything is written.
4. The composed patch is applied to each target's stored values, in key order; the first target a member operation does not apply to fails the update with that operation's error (a `*core.Error`), before anything is written.
5. Under `quarry.SkipUnchanged`, a target the patch's columns already describe is not written.
6. The rows go to the sink as changed and unchanged, then the membership changes are made for the keys of both as `patch.RenderRelationOp`'s statements make them: a replace removes the owner's pairs to other targets and pairs it with each value, an add pairs it with each value, a remove removes its pairs to the values; a pair already held is kept, as `ON CONFLICT DO NOTHING` keeps it, every pair is the update's tenant's when the pair table holds one, and through a target table only targets the update may relate are paired and unpaired (`filter.VisibleTargets`). A target key no store holds (`core.ErrIntegerBeyondStorage`) is refused with E2077 when the update composes the patch, before any pair changes.
7. The write commits, publishing every change at once.

A write in a transaction (`In`) runs under a savepoint of it, restored when the write fails or panics, so the transaction is left as it was and usable. A failure is a `*quarry.StatementError` naming the part as the SQL providers name their statements: `begin` (the writer's wait), `savepoint`, `owner`, `current`, `relations`, `commit`, `page`, `facets`, `include <field>`, `expand <field>`. A request whose context is already done runs nothing, whether or not the writer is free. Each part, and the `rollback` of a write and the `rollback to savepoint` of a savepoint that a write's failure undoes, is a stage reported to the provider's observer (`Observer`).

## Configuration

`Config` is what `Open` opens, loaded through [`github.com/ashtonian/pkg/config`](../../config/README.md) (its `koanf` names, defaults and validation) or built in code. `Open` checks the setting whichever way it was built and refuses one out of range, naming it (`quarrymem: max_rows: 0: must be at least 1`).

| Setting | Type | Default | Description |
|---|---|---|---|
| `max_rows` | int, at least 1 | `100000` | Rows one table may hold, pair tables included. A write that would leave a table holding more fails with `ErrRowLimit` and keeps nothing its transaction wrote: a `Put` or `Delete` of its own writes nothing, an update writes nothing, and in a `Txn` the transaction ends, rolled back. It bounds the process's memory: a database holds at most `max_rows` rows per declared table |

The provider has no other setting: no timeouts (nothing leaves the process; every wait is under the caller's context), no pool, no settle bound. `Open` and `Choice` take one option:

| Option | Type | Default | Description |
|---|---|---|---|
| `RequireTenancy()` | — | a resource may declare neither | Every resource bound on the provider declares `quarry.TenantColumn` or `quarry.Global`: `quarry.New`, `Definition.Bind` and `Model.Bind` refuse one that declares neither with `quarry.ErrTenancyUndeclared` naming its table, so a multi-tenant application fails at startup rather than at a scoped request (500 E2122). It is the application's declaration, so `Config` has no key for it. Leave it out in a single-tenant application, whose resources declare neither ([tenancy](../docs/schema-configuration.md#tenancy)). |
| `Observer(o)` | `quarry.Observer` | none: nothing is reported | Reports each part of a request the provider runs, and each that begins or settles its write, savepoint or transaction, to `o` as a stage ([observing stages](../docs/operations.md#observing-stages)). The commit and rollback of a transaction the application began and wrapped (`Tx`) are the application's and are not reported; the requests run in it are. `o`'s methods must not panic; a typed nil pointer is an observer whose methods are called. |

## External Dependencies

- `github.com/tidwall/btree` v1.8.2, the copy-on-write B-tree each table is held in. This module is the only one of quarry's that requires it.
- `github.com/ashtonian/pkg/quarry` at this module's own version: quarry and its provider modules release together at one version ([versions](#versions)).
- No database, driver, file or network: the module imports none of quarry's SQL packages (`internal/sqlplan`, `internal/sqlexec`, `internal/dialect`) and links no driver, which `TestLayout_LinksNoSQLExecutorOrDriver` holds; `tools/check-quarry-release.sh` holds that no SQL provider links it.

## API Reference

- `Name` (`"memory"`): the provider's name in configuration, `quarry.Provider.Name()`.
- `Config{MaxRows int}`: the setting above.
- `Open(ctx, cfg Config, opts ...Option) (*Database, error)`: an empty database and the provider on it, configured by `opts`; refuses `MaxRows` below 1.
- `Choice(cfg Config, opts ...Option) quarryprovider.Choice`: this provider by its name, opened from `cfg` and `opts`, for `quarryprovider.Open` to choose among the providers a binary links.
- `Option`, `Observer(o)`, `RequireTenancy()`: the options above.
- `Database`: safe for concurrent use.
  - `Provider() *quarry.Provider`: the provider to build resources on; each resource declares its tables as it is built.
  - `Ping(ctx) error`: nil while the database is open, `ErrClosed` after `Close`.
  - `Close() error`: drops every row; every later operation is `ErrClosed`, and a transaction still open commits nothing.
  - `Put(ctx, table string, rows ...Row) error`: writes rows, each replacing the row of its key, in one write — all of them or, on an error, none — waiting for the writer under `ctx`. A table or column no resource declared, a row without a value for a key column, a value its column cannot hold, a value a declared `quarry.Unique` holds for another row (a `*quarry.ConstraintError` matching `quarry.ErrConflict`, naming the row), and a table past `MaxRows` are errors.
  - `Delete(ctx, table string, keys ...quarry.Key) error`: deletes the rows of keys in one write; a key no row holds deletes nothing. A key holds a value per key column in key order; a pair table's key is every column of its relation: sources, targets, then the tenant.
  - `Begin(ctx) (*Txn, error)`: a transaction holding the writer from `Begin` until `Commit` or `Rollback`, waiting for it under `ctx`, and bound to `ctx` as `database/sql` binds a `Tx` to `BeginTx`'s context: once `ctx` ends, the transaction rolls back and releases the writer, and every later operation, `Commit` included, returns `ErrTxnDone` wrapping `ctx`'s cause (`context.Cause`). A transaction quarry begins (`Provider().Begin`) is bound to no context, as `quarry.Provider.Begin` documents for every provider: it waits for the writer under `ctx` and lasts until `Commit` or `Rollback`.
- `Row map[string]any`: one row to write, by column name.
- `Txn`: a transaction of the application's own, safe for concurrent use: its operations and the requests resources run in it (`Tx`) run one at a time, as a `database/sql` `Tx` runs them on its one connection, and `Commit` or `Rollback` waits for the operation in flight. Its reads see its own writes, which other reads see only once it commits. `Put` and `Delete` as `Database`'s; `Commit(ctx) error` publishes what it wrote and releases the writer; `Rollback(ctx) error` drops it, and on a transaction already settled does nothing and returns nil.
- `Tx(txn *Txn) *quarry.Tx`: `txn` as a transaction resources run in (`quarry.Resource.In`), so the application's writes and quarry's updates commit together. Commit or roll back through `txn` or the returned `*quarry.Tx`.
- Errors, matched with `errors.Is`: `ErrRowLimit` (a table past `MaxRows`), `ErrClosed` (an operation after `Close`), `ErrTxnDone` (an operation on a transaction already committed or rolled back, one `ErrRowLimit` ended and one its context's end rolled back included), `ErrTableMismatch` (a resource whose table disagrees with what another resource declared: its key, or a column's type).

The resource methods (`List`, `Facets`, `Get`, `Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore`, `In`) are the root package's. `QueryStatement` and the SQL builders (`BuildList`, `BuildFacets`, `BuildGet`, `BuildCount`, `BuildExists`, `IncludeQueries`, `Page`, `PagePointers`, `ListQuery`, `BuildCreate`, `BuildReplace`, `BuildUpdate`, `BuildUpdateBatch`, `BuildDelete`, `BuildRestore`), `quarry.SearchLanguage` (stemmed search), `quarry.ReadExpr`, `quarry.StampSQL` and the columns a database fills (`quarry.DatabaseKeys`, `quarry.DatabaseDefault`: memory tables hold no defaults) are refused with an `*quarry.UnsupportedError` naming the provider and the operation (`quarry: notes: the memory provider does not support SQL builders`; `errors.Is(err, quarry.ErrUnsupported)`), and so is a server policy holding raw SQL (`filter.PolicyConstraint.RawSQL`): `TestCapabilities_RefuseWhatNeedsSQL`.

## Semantics

Every database-backed case of quarry's corpus that does not need SQL runs on this provider (`TestCorpus`), with the same assertions as on SQLite and PostgreSQL; each case it skips names why. Where the provider differs from the SQL providers, it is by design:

| Behaviour | Memory provider | SQL providers | Why |
|---|---|---|---|
| Schema | Declared by the resources, from their types | The application's `CREATE TABLE` | No schema to migrate; the table is what its resources read |
| Constraints | Key columns are required and unique; each `quarry.Unique` a resource declares is a unique index the provider keeps, built from the table's rows the first time a write needs it, NULLs distinct, checked row by row as each row is written (an update's in key order); no `NOT NULL`, `CHECK`, foreign key or default, but a hard delete carries out each has-many's `OnDelete` as a foreign key would, and each enforced belongs-to is held as its foreign key would hold it: a write naming no target row, or another tenant's, and a hard delete of a row one names, refused ([references](../docs/writes.md#references)) | The migrations' unique indexes and foreign keys, which the catalog check holds to the declarations, and the application's other rules | A write a unique index or the key refuses is a `*quarry.ConstraintError` matching `quarry.ErrConflict`, as on SQL, naming the batch row that violated it (`Index`) where a SQL statement of several rows names none, and no driver error (`Err` nil); the provider stores what it is given otherwise |
| Keys | A NULL key value is refused; no key is generated | A database may generate one | A key orders the tree; a pair table keyed by a column no pair writes cannot take a membership change (`TestUpdate_RefusesPairsATableCannotKey`) |
| Text order | By code point | By code point (`pg_c_utf8`, `C`, SQLite's `BINARY`) | One order on every provider |
| Timestamps | Held as canonical UTC text, handed to the scan as `time.Time` | SQLite text, PostgreSQL `timestamptz` | The row contract reads either |
| Facets | A facet no row reaches is left out | No row for it | As a facet statement returns no row |
| Preconditions | The first target in key order that a member operation does not apply to is reported | The conflict statement's first row | One target named either way; nothing is written |
| A batch's per-row filter | Resolved for each row | Compiled per row | Same rows selected |
| Owner rows | In key order | In the statement's order | The sink orders what it returns |
| Isolation | Reads see one published snapshot; writes are serialized | The database's | Snapshot reads, one writer |
| One snapshot per list (`quarry.OneSnapshot`) | Every list, asked or not, in a transaction too | Only when asked; PostgreSQL refuses it in a `READ COMMITTED` transaction (`quarry.ErrSnapshotIsolation`) | A list loads one snapshot; a transaction holds the writer |
| `quarry.ErrCommitUnknown` | Never | PostgreSQL's | A commit in the process always answers |
| Settle | Nothing to settle past a cancellation: a write that has begun commits or aborts in the process | `SettleTimeout` | No statement runs past the request |
| Stages an observer sees | A list's page is its one pass, which counts too, so there is no `count` stage; one `relations` stage per relation a patch changes; no `reread`, `lock`, `conflict` or `release savepoint`; an insert is one `insert` stage of operation `create`; a hard delete is one `delete` stage of operation `delete`, which finds and removes the targets and carries out the has-many rules, then one `relations` stage per `Writable` many-to-many whose pairs it removes, and a soft delete or a restore an update's stages under `delete` or `restore`; `begin` is the wait for the writer | A stage per statement | The provider runs parts of a request, not statements, each named as the statement that does it on SQL |
| Search | By substring, each searched field matched as `$ilike` matches the query escaped between `%` signs (`filter.MatchLike`) | SQLite's `quarry_fold`, PostgreSQL's and CockroachDB's `$ilike` | The same rows; PostgreSQL under a `"C"` or ICU collation folds otherwise ([search folds](../docs/capabilities.md#search-folds)) |
| Refusals | SQL builders, `QueryStatement`, stemmed search (`SearchLanguage`), computed columns, `StampSQL`, columns the database fills (`DatabaseKeys`, `DatabaseDefault`), raw SQL policies | Supported, but SQLite refuses stemmed search too | They are SQL |

## Versions

quarry and its provider modules release together, at one version: require `quarry` and `quarry/quarrymem` at the same one, as `go get` of both `@latest` does, and as each release of this module requires its own release of quarry. The provider runs on quarry's internal contract, which no other module implements and which changes between releases, so a build that pairs this module with another release of quarry fails to compile at this module's `contract.go`, naming this module's release and then quarry's as `[major][minor][patch]` arrays:

```text
quarrymem/contract.go:21:84: cannot use [releaseMajor][releaseMinor][releasePatch]struct{}{} (value of type [0][18][0]struct{}) as [0][19][0]struct{} value in variable declaration
```

Here quarrymem 0.18.0 meets quarry 0.19.0: move both to one release. Dependabot updates them as one group.

## Build and test

From this module's directory (the repository's `go.work` builds it against the working tree's quarry):

```sh
go test -tags=unit ./...                          # the provider's own tests, the layout test among them
go test -tags=concurrency -race ./...             # concurrent updates and reads, the writer's wait, transactions
go test -tags=integration ./...                   # TestCorpus: quarry's database corpus on this provider
go test -tags=integration -run 'TestCorpus/ComposeConstraints' .   # one case
go test -tags=unit -run '^$' -bench . ./...       # BenchmarkList, BenchmarkRead, BenchmarkWrite
```

From the repository root, `make test-quarry-unit`, `make test-quarry-race`, `make test-quarry-race-all` and `make test-quarry-integration` run them with quarry's other modules, and `make test-quarry-wasip1` builds the unit tests for `GOOS=wasip1 GOARCH=wasm` and runs them under wazero (v1.12.0) with no directory preopened, so a test that reached the filesystem would fail; CI runs it in the test job. The repository's `core` benchmarks `BenchmarkKeysetWalk` and `BenchmarkKeysetWalkCanonical` compare a keyset's comparisons on stored values with those on values read to canonical once, as this provider's walk reads them.

The tests hold: the configuration's default and range; `Choice` through `quarryprovider`; every refusal of what needs SQL; resources declaring one table together, and the refusals of a disagreement; `Put` and `Delete` writing all or nothing; `MaxRows` keeping nothing a write or transaction wrote; a transaction's isolation, rollback and writer; `Close`; lists with their pages both ways, counts, facets, includes and expansions; an include and a relation facet allocating what their owners' pairs name, however many rows the target table holds; key-ordered pages agreeing with a full pass, forward and backward; updates writing all or nothing, in and out of a transaction; a relation only patches reach; a request whose context is done running nothing; and, under the race detector, a list's page, count and facets reading one state while batches commit, a failed update leaving the store as it was while others commit, a writer's wait ending with its context, a transaction running concurrent operations one at a time and settling after the one in flight, and a transaction rolled back by its context's end, releasing the writer.

## Operations

- *Health*: `Database.Ping(ctx)` answers a readiness probe: nil while open, `ErrClosed` once closed.
- *Observability*: the package emits no metrics or logs of its own, as quarry writes none; label failures by `quarry.StatementError.Statement`. `Observer` reports each part of a request as a stage under its name and relation, whose `Statement()` is that name, with the rows it read or changed and its error ([observing stages](../docs/operations.md#observing-stages)); the commit and rollback of the application's own `Txn` are its own and are not reported. Without an observer a part costs one nil check and no allocation.
- *Shutdown*: close the database after the HTTP server has drained. `Close` drops every row at once; a write still running when it closes publishes nothing (`ErrClosed`).
- *Memory*: every row of every table is in the process heap, a document or an array as its JSON text and its reading. `max_rows` bounds each table; size it from the largest table the process holds, pair tables included, and from its rows' documents and arrays (`BenchmarkRowMemory`, below: a document of four members, ~70 B of text, is read into ~240 B; an array of two strings into ~150 B). The garbage collector scans the pointers of every live row on every cycle. A document's reading is one array of pointer-free entries beside its text, so a document row costs the collector ~123 B, ~48 B more than a row of its key alone: the stored text's interface box (8 B, which a row holding only the text has too) and the 40 B of its holder up to its last pointer, which holds the stored value and points at the reading's text and entries. That 40 B remains because a record's values are interfaces: the reading needs a heap object of its own that points at both. With the workload's 24,000 documents held, an update of one row spends ~13.5% of its CPU marking (`runtime.gcDrain` in a CPU profile), as it does with the documents held as text alone. An array's reading is a `filter.Document` of its elements, the same pointer-free entries beside its text, so an array row costs the collector ~124 B, as a document row does. A process that holds many rows and allocates fast spends that CPU; raise `GOGC`, or set `GOMEMLIMIT`, to collect less often. Each index a table keeps, of a declared `quarry.Unique` or of a foreign key a has-many's `OnDelete` or an enforced belongs-to finds its rows by, holds an entry for each row whose indexed columns hold no NULL: those values and the row's key. A list holds at most the page size plus one rows beyond the snapshot, and the rows its expansions carry (at most the resource's `MaxExpandRows`); a list with relation facets holds its population's rows by tenant until it returns.
- *Concurrency*: reads never wait and never block a writer. Writes — `Put`, `Delete`, `Begin` until it settles, each `Update` and `UpdateBatch` — take the one writer in turn; a `Txn` holds it until `Commit` or `Rollback`, or until the context `Database.Begin` was given ends, so keep transactions short and always settle them (`defer txn.Rollback(ctx)`). A transaction from `Provider().Begin` has no context bounding it: only its `Commit` or `Rollback` releases the writer.
- *Cost*, for a table of n rows; measured on an Apple M2 Pro over 100,000 rows (`BenchmarkList`, `BenchmarkListArrays`, `BenchmarkRead`, `BenchmarkWrite`), a row's memory over 10,000 (`BenchmarkRowMemory`):

  | Operation | Cost | Measured |
  |---|---|---|
  | Key lookup (`Get`, `GetMany`, `ByID`, `ByKeys`, a batch's targets, `Put`, `Delete`) | O(log n) per key | `Put` of one row ~2.2 µs, 26 allocations; `Update` by key ~5 µs, 86 allocations |
  | A count alone (`quarry.Resource.Count`) | O(1) of no filter or search, the tree's size; otherwise one pass, stopped at the bound of `quarry.UpTo(n)` once n rows match | |
  | A page in key order, no facet, no count of a filter or a search | O(log n + page size) | ~40 µs for 50 rows, from the start, past a cursor or with the count of no filter |
  | A list, count or facet whose filter or scope holds the key, a unique constraint's columns, the leading key columns or a foreign key's columns to v values | O(v log n + m), m the rows those values name, then the page's top-k selection of them | Its reads do not grow with the table (`TestList_ReadsTheRowsAUniqueIndexNames`, `TestList_ReadsTheRowsAForeignKeyIndexNames`); `BenchmarkList_ByAUniqueColumn` against a column of no index |
  | Any other list, its count and its facets | One pass over every row: O(n) evaluations of the filter and of a search, each match linear in the row's searched text, and O(n log limit) comparisons at most for the page's top-k selection, each row's sort keys read to canonical once | ~11 ms by timestamp, ~10 ms by float, ~9 ms filtered with its count, ~17 ms with a terms facet |
  | Page memory | Bounded by the page size plus one | 33–70 KB allocated for a page of 50 rows, whatever n |
  | An include | O(k log n) for a page of k owners: each owner's pairs by a range of the pair table's key; a relation with a target table of t rows then reads the target row each of the p pairs names by its key, O(p log t) more (`filter.ResolveInclude`) | ~0.1 ms for 50 owners over 100,000 pairs, of a pair table alone |
  | A relation or membership filter | One read of each related table per request | |
  | A hard delete's has-many rules, and the enforced references to the rows it deletes | O(log n + r) per deleted row, for each has-many whose rule acts on rows and each enforced belongs-to naming the table, through the referencing table's index of its foreign key, r the rows naming it; a restrict stops at the first, and an `Orphan` relation reads nothing | A restricted delete allocates 76 values over 10 referencing rows and over 10,000 (`TestDelete_FindsTheRowsNamingItByIndex`) |
  | A write's copy | O(1) per table it changes, then O(log n) per row it writes, and O(log n) more per index of its table: each declared `quarry.Unique`, and each foreign key a relation finds its rows by | |
  | A row's memory | Its values and its share of the tree; a document or an array also held read, beside its text | ~90 B for a row of one integer key; ~410 B holding a document of four members, one a list of two strings (~70 B of text), ~240 B of it the document's reading; ~268 B holding an array of two strings, ~150 B of it the array's reading. The collector scans ~74 B, ~123 B and ~124 B of them |
  | A row's write with a document or an array | Its reading, once | ~0.65 µs a row for that document, ~1.2 µs for that array |
  | A list filtered or faceted by an array column (`BenchmarkListArrays`), with its count | One pass, each element compared unboxed without allocating | ~11 ms for a `$contains`, ~19 ms for a `$some` of an `$in`, ~15 ms for a `$none` of a range, ~18 ms for a terms facet, over rows of two labels and three scores |

  A filter, sort key or facet on a document, its paths or an array reads the reading its row was written with; none decodes JSON text. A context is checked every 1024 rows a scan reads.
- *Failure modes and troubleshooting*:
  - `quarrymem: max_rows: 0: must be at least 1`: `Open` refused the setting; set `max_rows` to a positive number.
  - `quarrymem: table "t": more than N rows: quarrymem: row limit` (`ErrRowLimit`): a write would leave table `t` past `max_rows`. Nothing the write, or its transaction, wrote is kept, and a `Txn` it happened in is over (`ErrTxnDone`): begin again. Raise `max_rows`, or delete rows first. In an update it is a membership change growing a pair table.
  - `quarrymem: putting into "t": no resource declares the table`, `quarrymem: putting into "t": row 0: no resource declares the column c` (`deleting from` for a `Delete`): the application wrote a table or column before building, or without, the resource that reads it. Build every resource at startup, before seeding.
  - `quarrymem: table "t": no resource declares it` on a list or update: the resource's table was declared to another database, or not at all; build the resource on this database's `Provider()`.
  - `quarrymem: table "t": no index of its foreign key (c): no declared relation finds its rows by it` on a hard delete: the delete's has-many, or a belongs-to naming its rows, reached a table whose resource never declared the relation's columns, so the provider keeps no index of them. Bind the model's resources, the related ones included, on this database's `Provider()`.
  - `quarry: t: declaring the table: quarrymem: resources disagree on a table: table "t": column "c" is declared as … and as …` (`ErrTableMismatch`): two resources on one table declare another key, or another type for one column, a database enum of other labels or of its labels in another order among them (`string (enum) of "low", "high"`); the message names both. Make the types agree, or use separate tables.
  - `quarrymem: putting into "t": row 0: key column id: NULL`: a row lacks a value for a key column; the provider generates no key.
  - Writes block, or fail with `quarrymem: waiting for the writer: context deadline exceeded`: a transaction is open and holds the writer. A `Database.Begin` transaction lasts at most as long as its context, so give that context the deadline the work should take; one from `Provider().Begin` lasts until its `Commit` or `Rollback`. Settle every transaction with a deferred `Rollback`.
  - `quarrymem: transaction already committed or rolled back` (`ErrTxnDone`): the transaction was settled, or `ErrRowLimit` ended it; `…: rolled back as its context ended: context canceled` (or `deadline exceeded`) is a `Database.Begin` transaction whose context ended first, with nothing it wrote kept: begin again under a context that outlives the work.
  - `quarrymem: database closed` (`ErrClosed`): the database was closed, usually during shutdown; a readiness probe then answers not ready.
  - `quarry: t: the memory provider does not support …` (`quarry.ErrUnsupported`): the request needs SQL. Remove `quarry.SearchLanguage` (substring search runs here), the computed column, the SQL stamp or the database default (`quarry.Default` and `quarry.GeneratedKeys` need no database), or run on a SQL provider ([choosing a provider](../docs/providers.md)).
  - `quarry: t: relations: quarrymem: relation tags: pair table "t_tags": key column seq: NULL`: a resource keys the pair table by a column of its own, which no pair writes; key it by the pair's columns.
  - A build that fails at `contract.go`: quarry and this module are at different releases ([versions](#versions)).

## Security

The provider runs no SQL: nothing a request carries is ever executed, and every predicate is evaluated in Go over stored values. The tenant, policy and deleted-row visibility come only from the `quarry.Scope` the call is given; the provider adds no predicate. Membership changes are made for the rows the update selected under its scope, never for the keys the request named, and pair and unpair only targets the update may relate. A request whose filter holds a raw SQL fragment is refused rather than ignored, so a policy written for SQL never admits rows it would refuse there. The rows are in the process's memory: anything that can read the process's memory reads them, and they are gone when it exits. `max_rows` bounds each table, so a client cannot grow a table past it through membership changes.

## Code Map

| File | Responsibility |
|------|----------------|
| [`quarrymem.go`](quarrymem.go) | `Name`, `Config`, `Option`, `Observer`, `Open`, `Choice`, `Database` (`Provider`, `Ping`, `Close`, `Put`, `Delete`, `Begin`), `Row`, `Txn` (its lock and its context's rollback), `Tx`, `ErrTxnDone`; a row checked against its table's definition, a key's probe |
| [`catalog.go`](catalog.go) | The tables the resources declare (`backend.Declarer`): each table's columns and key, the pair tables of the relations their filters read and their patches write, the enforced references into each table and the foreign keys each table is indexed by (`declaredForeignKeys`), declarations merged and refused (`ErrTableMismatch`), published as one state a write reads without a lock |
| [`store.go`](store.go) | A row's values, a document's or an array's held with its reading; the published snapshot, the one writer under the caller's context, the copy-on-write write, its savepoints, commit and abort; `ErrRowLimit`, `ErrClosed` |
| [`access.go`](access.go) | The access path a list or a lookup takes, planned from its condition's conjuncts (`accessFor`): whole keys, a unique constraint's index, a key prefix's ranges, a foreign key's index, or every row; the rows of a key prefix, found by the tree's order, as a pair table's pairs of one owner are |
| [`write.go`](write.go) | `Insert` (`backend.Executor`): an insert's rows checked against the key and the unique indexes and written in one stage, their references held, then its pairs |
| [`reference.go`](reference.go) | Each enforced belongs-to held as a foreign key holds it: the rows a write stored looked up in the target through its key or a declared `Unique`'s index, within the tenant where the reference holds it (`holdReferences`); a hard delete's rows, and an update's rewritten unique values, restricted while a row of a referencing table names them, unless an inverse has-many's `OnDelete` carries the delete out; a violation's `*core.ConstraintError` naming the relation |
| [`delete.go`](delete.go) | `Delete` (`backend.Executor`): a hard delete's targets found, bounded and removed in one stage with what each has-many's `OnDelete` does to the rows that reference them (refused, cascaded to every depth, set to NULL; an `Orphan` relation is not read), those rows found through the index of their foreign key (`eachReferencing`), then the pairs of each `Writable` many-to-many removed, a stage each |
| [`index.go`](index.go) | A table's indexes: of each declared `quarry.Unique` constraint, and of each foreign key a relation finds its rows by. Each is a tree of the indexed values and the row's key, built from the rows on the first write that needs it, copied on write as a table is, and kept as rows are written, replaced and removed (`removeAll`, a delete's rows and their index entries); the rows holding some values (`eachRow`), which a write checks and a read's access path probes; a unique violation's `*core.ConstraintError` |
| [`exec.go`](exec.go) | The executor (`backend.Executor`): reads on the snapshot or the transaction, updates under a write or a savepoint, each begin, commit, rollback, savepoint and restore a stage of the request; `Query` refused; the transaction resources join, and the stages of one the provider began |
| [`list.go`](list.go) | `List` and `Facets`: the one pass over the rows its access path reaches, its top-k page, a get's rows by their keys (`eachKeyed`), the key-ordered walk, the seek past the cursor, counts, facets, relation facets, includes, governed lists by row tenant |
| [`update.go`](update.go) | `Update` and `UpdateBatch`: targets, the composed patch applied to stored values, `SkipUnchanged`, the sinks |
| [`relate.go`](relate.go) | Membership changes on pair tables, as `patch.RenderRelationOp`'s statements make them; every pair of some owners (`eachPair`, `unpairAll`), by a range of the pair table's key where it leads with the owner columns, removed with their index entries |
| [`rows.go`](rows.go) | Rows handed to a sink (`backend.Rows`), a row read as a filter reads it, the lookups relation predicates, includes and relation facets read (`filter.RelationLookup`, `filter.IncludeLookup`), raw SQL refused |
| [`storage.go`](storage.go) | The storage form of a value (`backend.Storage`) |
| [`contract.go`](contract.go) | The compile-time check that quarry is at this module's release ([versions](#versions)) |
| [`quarrymem_test.go`](quarrymem_test.go) | The provider's behaviour: configuration, declarations, writes, transactions, refusals, lists, updates, cancellation |
| [`relation_reads_test.go`](relation_reads_test.go) | An include's and a relation facet's allocations over a target table of 10 rows and of 10,000 |
| [`concurrency_test.go`](concurrency_test.go) | Under the race detector: one state per read while batches commit, a failed update writing nothing, the writer's wait, a transaction's concurrent operations, a transaction bound to its context |
| [`corpus_integration_test.go`](corpus_integration_test.go) | `TestCorpus`: quarry's database corpus on this provider, through `corpus.Store` |
| [`workload_integration_test.go`](workload_integration_test.go) | `TestWorkload` and `BenchmarkWorkload`: the corpus's database workload on this provider, its answers and its requests' allocations held to their budgets, as it has no SQL or planner ([database workload](../docs/operations.md#database-workload)) |
| [`bench_test.go`](bench_test.go) | `BenchmarkList`, `BenchmarkRead` (a get by key, and of twenty keys) and `BenchmarkWrite` over 100,000 rows; `BenchmarkRowMemory`, the heap a row holds; `BenchmarkStages`: a list and an update on a provider without an observer and on one observed by a counter, the cost of reporting stages |
| [`bench_arrays_test.go`](bench_arrays_test.go) | `BenchmarkListArrays`: lists of 100,000 rows filtered and faceted by their array columns |
| [`layout_test.go`](layout_test.go) | No SQL package and no driver linked |
| [`imports_test.go`](imports_test.go) | No HTTP stack linked (`net/http`) |
