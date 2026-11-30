# Security, concurrency, and performance

[Package overview](../README.md)

## Trust boundaries

| Input or component | Responsibility |
|---|---|
| Filter and patch values | Parsed against exposed fields/operators and passed as bound arguments |
| Table/column/relation tags | Trusted schema; generated identifiers are validated at construction |
| Custom column expressions and timestamp SQL | Trusted application code; never accept these from a request |
| Base-row authorization | Supply server-side policy on every query, count, facet, and write |
| Relation tenant scope | Bind the trusted tenant separately for junction operations; never derive it from the client's filter |
| HTTP body/query limits | Bound reads at the HTTP server as well as using parser limits |
| SQL/driver errors | Handle at the application boundary without leaking private data |

`filter.ListPolicy` ANDs server constraints with the caller's filter, so a caller can narrow but cannot replace those predicates. Relation tenant options scope junction rows; they do not automatically add the base resource's tenant predicate. Unscoped relation options are explicit tools for trusted platform code, not request-controlled switches.

A cursor is a position, not a permission. Always reapply authorization, soft-delete policy, and tenant scope after decoding it. Schema discovery describes capabilities, not per-user write permission. `parse:"server"` belongs only on fields written through trusted `ParseServerMergePatch` calls.

### Server errors

Errors the root package returns read `parse: <table>: <operation or field>: <cause>`, naming the package and the table once; a sentinel (`ErrTenantRequired`, `ErrTenantInvalid`, `ErrKeyInvalid`, `ErrNoTarget`, `ErrUpdateScope`, `ErrForeign`, `ErrRegistered`, `ErrUpdateBatchTargets`, `ErrUnsupported`, `ErrSerialization`, `ErrSnapshotIsolation`, `ErrTableNotFound`) carries no prefix of its own, so branch on it with `errors.Is`. These are the server's mistakes, never the request's: none is a `core.ParseError`, and none should reach a client as a 4xx. `ErrNoSuchKey` is the exception, the request's: `ParseKey` (`parsehttp.ItemKey`) read an item route's segment that no key column can hold (`parse: devices: no key of the key columns has this text: key column id: "abc" is not a decimal integer`), so no row has that key; answer it 404.

- `ErrCommitUnknown`, `parse: devices: commit: commit outcome unknown: …`: the PostgreSQL or CockroachDB provider sent an update's `COMMIT` and the connection failed, or the settle timeout (`parsepgx.SettleTimeout`, `parsecrdb.SettleTimeout`, each `Config`'s `settle_timeout`) ran out, before the database answered, or CockroachDB answered that the result is ambiguous (`40003`). The update may have been applied: read the rows back before retrying a write that is not idempotent. Every other update error means nothing was written. A one-snapshot list's (`parse.OneSnapshot()`) unknown `COMMIT` wrote nothing and leaves only its reads unconfirmed: CockroachDB's provider runs the list again on it, as on `ErrSerialization`, so it reaches the caller under `parsecrdb: <n> attempts:` once they run out, and PostgreSQL's returns it, after which the list may be run again as it is. SQLite's commit never leaves its outcome unknown.
- `ErrSerialization`, for example `parse: devices: owner: transaction aborted to keep transactions serializable: … (SQLSTATE 40001)`: the database aborted the update's transaction because it could not order it among concurrent ones (`40001`), or to break a deadlock (`40P01`). Nothing was kept, and running the whole transaction again may succeed. On CockroachDB an update or a one-snapshot list in a transaction of its own has already run again up to `max_attempts` times (`parsecrdb: 5 attempts: …`), the list after a failure at any of its statements or at its `COMMIT`: look for hot rows or long transactions writing the same keys. In the application's transaction it is returned at once; on CockroachDB the transaction is aborted and must be rolled back and run again from its start ([`parsecrdb` transactions](../parsecrdb/README.md#transactions-and-retries)).
- `*StatementError`, for example `parse: devices: page: context deadline exceeded` or `parse: devices: owner: column name: …`: a statement the database failed, or whose rows did not scan. `Table` and `Statement` name it for a log attribute or a metric label, and the cause is the driver's error: check the request's deadline, the pool, and that the table's columns are the ones the resource reads.
- `*EnumMismatchError`, for example `parse: devices.level: enum labels (low, high) differ from the database's device_level (low, medium, high) in members or order`: the resource and the database's catalog declare a column's enum differently, and `Provider.Check` or the resource's first request refused it. The resource is refused for the process's life, with no further catalog read. Correct the struct tag to the labels the error lists, in their order (where the resource declares none, the error gives the whole tag), or migrate the type, then restart ([the catalog check](#the-catalog-check)).
- `ErrCatalogUnchecked`, for example `parse: devices: tables commands, devices: not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements`: a SQL builder (`BuildList`, `BuildFacets`, `IncludeQueries`, `ListQuery`, `BuildUpdate`, `BuildUpdateBatch`) on CockroachDB was called before a catalog read found the tables named, the resource's own or a relation's, or a table the scope's policy looks up that no resource names, which the error names (`… table grants: not yet read by a catalog check: …`). Call `Provider.Check` in `main` once every resource is built and related, and after any later `Relate`, before building, naming the policies' lookup tables (`Provider.Check(ctx, policy.LookupTables()...)`, `filter.PolicyConstraints.LookupTables`) ([the catalog check](#the-catalog-check)). A request never returns it: it checks its resource, and reads its lookup tables' catalog, before it compiles. From SQL the application compiles for `filter.CockroachDialect` itself, for example `field name: table people: not yet read by a catalog check: …` or `write for /code: column code: table people: …`, it is a render that may need the column's type, a set of text (which a `CITEXT` column's values may be), a value written whole (to what may be a domain-typed or `CITEXT[]` column) or an array append, for a dialect without the table's catalog: read it with `parsecrdb.ReadCatalog(ctx, pool, tables...)` and compile for `dialect.WithCatalog(catalog)`, and name the table of a patch with `patch.WithTable`.
- `*CatalogPanicError`, `parse: postgres: reading the catalog: panicked: <value>` and the read's stack: the catalog check's read panicked, as an observer's panic in it does. Every request waiting on the read returns it, and the one that started the read panics with it ([when the catalog read fails](#when-the-catalog-read-fails)). `errors.Is` matches `ErrStagePanicked` under it.
- `ErrTableNotFound`, for example `parse: devices: table devices: the database has no such table` or `parse: devices: relation tags: table device_tags: …`: the catalog has no table of that name on the connection's search path. Check the DSN's database, the role's `search_path` and its `USAGE` on the table's schema, and that the migration ran; it is not cached, so the next `Check` or request finds a table created since.
- `ErrSnapshotIsolation`, `parse: devices: snapshot: the transaction takes a snapshot per statement, not one for the list (READ COMMITTED)`: a list that asks for one snapshot (`parse.OneSnapshot()`) ran in a PostgreSQL transaction at `READ COMMITTED`, the isolation `Provider.Begin` and pgx's `Begin` give, where its statements would each read their own. It is refused before any row returns, and the transaction stays usable. Run the list outside the transaction, or begin the transaction with `pgx.TxOptions{IsoLevel: pgx.RepeatableRead}` and wrap it with `parsepgx.Tx`.
- `ErrProviderMismatch`, `parse: devices: sqlite transaction for a resource on postgres: …`: `In` was given a transaction of another provider, or `Relate` a target built on another. Build every resource of one database on its one provider.
- `ErrUnsupported`, for example `parse: devices: the <name> provider does not support search`: the resource's provider lacks the operation (`*UnsupportedError` names the provider and the operation: SQL builders, `Query`, search, computed columns or `StampSQL`). It is refused before anything runs and never approximated. The SQL providers support every operation, so this comes only from a provider that compiles no SQL: serve the operation on a SQL provider, or leave it out of the requests that provider serves. The one exception is a one-snapshot list on PostgreSQL through PgBouncer in statement pooling mode, which holds no transaction (`does not support one snapshot (parse.OneSnapshot) behind PgBouncer in statement pooling mode`): connect directly or through transaction mode, or list without `OneSnapshot` ([poolers](../parsepgx/README.md#execution-modes)).
- `ErrTenantRequired`, `parse: devices: a tenant-scoped resource needs Scope.Tenant`: a list (without `Scope.Governance` either) or an update of a resource with a tenant column was built without the server's tenant. Check the middleware that sets `Scope.Tenant`.
- `ErrKeyInvalid`, for example `parse: devices: target key: not a value of the key column's type: expected string, got int`, or `update batch row 2 key: …` from `BuildUpdateBatch`: the key `ByID`, `ByIDs`, `ByKey`, `ByKeys` or a batch row named is not of the key column's Go type, or not a UUID for a UUID key, or a `parse.Key` has another number of values than the resource has key columns (`… 1 values for the 2 key columns (warehouse_id, sku)`). Convert the route parameter to the key's type before building; nothing was sent to the database.

- `filter.ErrPolicyInvalid`, for example `filter: invalid policy constraint: field "owner_org" is not a field of devices`: a `Scope.Policy`, `Scope.Related` or `Scope.Governance` constraint does not compile against the schema. It is the server's policy, so the list fails closed and the handler answers 500; fix the policy builder for the field, operator or value it names.
- `filter.ErrRelatedPolicyRequired`, `relation type on device_types: filter: a policy-scoped relation is built without the target's policy`: the request used a `PolicyScoped()` relation and `Scope.Related` has no entry for the target table. Add the target's policy to the scope the handler builds.
- `filter.ErrRelationTenantRequired`, `relation table board_labels (tenant column tenant_id): filter: a tenant-scoped pair table is joined without a tenant…`: a resource without a tenant column joined or looked up a pair table with one, and the scope named no tenant. Set `Scope.Tenant`, or `RelationScope.Unscoped` for platform tooling only.

### Tenant key errors

- `ErrTenantInvalid`, for example `parse: devices: Scope.Tenant is not a value of the tenant column's type: commands.tenant_id: 3000000000 overflows int32`: the server's tenant does not fit the named column, which the resource reaches through a relation (a bare column name is the resource's own). Check where the server reads the tenant. If the tenant is right, the named field is narrower than the tenant keys: widen it in Go and in the database. Nothing was sent to the database.
- A `Relate` error naming two tenant columns that "hold different types": one request would bind its tenant to a string or UUID column and an integer one. Give them one type (strings and UUIDs agree, as do integers of any width). The error names the resource that reaches both when it is not the one being related.
- A pair table's tenant column binds the tenant as the type of the typed tenant columns its resource reaches ([Tenant key](relations.md#tenant-key)). A driver error comparing it means the database column is of another type.

## Concurrency and ownership

Construct a resource once and share it. Its schemas are fixed when `NewResource` returns: customize them in `parse.CustomizeSchemas`, which runs before the read-set and column checks, so a customized field over a column `ReadColumns` withholds fails construction as a generated one does. `FilterSchema`, `SortSchema`, `SearchSchema`, `PatchSchema` and `ServerPatchSchema` return deep copies, as do the registry's `FilterSchema`, `PatchSchema` and `SortSchema`; changing a copy changes nothing the resource parses. `Relate` is the one change after construction; declare relations before serving. Registry `SchemaFor` discovery responses are independent metadata snapshots. The field walks schemas are built from (`core.StructFieldsOf`, `core.JSONFieldsOf`, `SchemaGenerator.StructFields`), and the document shapes stored documents are checked against, are shared by the whole process and read-only: their accessors return shared handles or copies the caller owns, so nothing a caller does with them reaches another generator, resource or stored-document check. `ListQuery.WithFilterConfig` and `WithSearchSchema` configure a builder: do not mutate a shared builder while requests are using it.

A resource compiles and applies only what it parsed itself. `ListRequest` and `filter.ParsedFilter` hold their fields behind methods and carry the schema that parsed them; `patch.ParsedPatch` carries its patch schema. `BuildList`, `BuildUpdate` (its patch and a `ByFilter` target), `BuildUpdateBatch` and `ApplyValidatedPatch` return `parse.ErrForeign` for a value another resource parsed, over the same table or not, and for one assembled by hand. A `WithPaths` view has its own filter schema, so a view and its base each refuse the other's list requests and filters; they share patch schemas, so each accepts the other's patches. Server code that makes a request without a transport parses it with the typed entry points: `ParseListInput`, `ParseFilterMap`, `MergePatchMap`, `ValidateOperations`. To compile a request whose memberships were resolved (`filter.ResolveMemberships`, which keeps the filter's schema), use `ListRequest.WithFilter`.

Treat parsed filters, patch operations, policies, and user-supplied maps as request-owned values. Do not mutate them during compilation/application. Custom codecs, clocks, validators, and column mappers must be safe for the concurrency with which the caller uses them.

`ApplyValidatedPatch` does not mutate the input with the built-in codec. That does not make the result a general deep-clone API; unchanged reference-valued fields can remain shared. Synchronize access to shared application state separately.

For read/modify/write patches (`test`, `copy`, `move`, nested pointers), protect the read and subsequent persistence with a transaction/lock or optimistic version check. A successful test against a Go value does not establish that the database row is still unchanged. Relation replacements likewise require transaction-level serialization where concurrent updates can conflict.

### Varied native update batches

`Resource.UpdateBatch(ctx, []RowUpdate, scope, UpdateBatchLimits, options...)`
applies distinct column patches to unique primary keys. Each `RowUpdate` has
`Key`, `Patch` and an optional narrowing `Policy` for its exact revision and
authorization predicate. The common scope's tenant, live-row and policy floors
apply to every item. The scope is checked before any item: a missing tenant
(`ErrTenantRequired`) or one the resource's tenant columns cannot hold
(`ErrTenantInvalid`) refuses the batch, empty or not, and the tenant is
normalized once for every item. It grants no authority; `BuildUpdateBatch`
returns the statements without running them.

The batch runs in one transaction (a savepoint inside the resource's, under
`In`): every chunk's `Current` first, each required to hold exactly its
chunk's keys, then every `Owner` in chunk order. A target that is missing,
stale, inaccessible or invalid returns `ErrUpdateBatchTargets` and writes
nothing. PostgreSQL locks the targets in key order; on SQLite the batch's
transaction holds the write lock from its start (`BEGIN IMMEDIATE`; an
application's own transaction needs `_txlock=immediate`, see
[SQLite configuration](../parsesql/README.md#sqlite-configuration)). The
returned `UpdateResult` holds the owners' changed postimages in `Changed` and,
with `SkipUnchanged`, the targets they left — which keep their stamps and
counters — in `Unchanged`.

`UpdateBatchPlan.Chunks` holds each chunk's canonical `Keys`, its `Current`
statement and an optional `Owner` statement: what `UpdateBatch` runs, in that
order, for a log or a review of a batch before it runs.

`UpdateBatchLimits` defaults to 500 total rows and a parameter budget
of 999 for SQLite or 65535 for PostgreSQL. Positive overrides configure these
bounds; negative values refuse. Chunks contain batched statements, not one
UPDATE per item. A single item exceeding the parameter budget refuses the whole
plan. Empty input has no statements. Keys normalize by the one key rule
(`core.NormalizeKey`), each value as its column's type; duplicate normalized
keys refuse.
`UpdateBatch`'s exact check of the keys `Current` returns also rejects rows a
database collation matched under another spelling. All validation finishes
before any statement runs.

A batch takes the column patches the ordinary SQL compiler takes. It refuses
relation mutations and primary-key/tenant-column assignments. Typed JSON, arrays, nulls, change predicates, timestamps and increments
use the same canonical patch expression builder. `patch.PatchSQLResult.Assignments`
exposes those structured column expressions alongside its rendered SET
fragment; consumers never split SQL strings to recover them.

## The catalog check

A resource declares its columns' types in its struct tags, and PostgreSQL and CockroachDB declare them in the schema. Where the two disagree a statement still runs, and answers wrongly: a database enum sorts by its labels' order, so a resource that declares no enum of the column, or other labels, orders, seeks and compares cursors by an order the database does not keep. The PostgreSQL and CockroachDB providers check each resource against the catalog once and keep the verdict for the resource's life. SQLite and the memory provider read no catalog, and `Check` returns nil on them.

`Provider.Check(ctx, tables...)` checks every resource built on the provider that no read has answered: one built, or related (`Relate`), since the last `Check`, and reads the catalog of `tables`, tables no resource names that a policy looks up (below). It reads the catalog for all of them in one statement (`pg_attribute`, `pg_type` and `pg_enum`, each domain resolved to its base type), bounded by the catalog timeout (`catalog_timeout`, `5s` by default; `parsepgx.CatalogTimeout`, `parsecrdb.CatalogTimeout`). Call it in `main` once every resource is built and related, and before serving, as `database/sql`'s `Ping` checks a connection, so a misdeclared resource fails startup rather than a request; the [example server](../examples/server/README.md) does:

```go
products, err := parse.NewResource[Product](db.Provider(), "products", parse.TenantColumn("tenant_id"))
if err != nil {
	return err
}
err = products.Relate("supplier", parse.BelongsTo(suppliers, "supplier_id"))
if err != nil {
	return err
}
err = db.Provider().Check(ctx)
if err != nil {
	err = fmt.Errorf("checking the resources against the database: %w", err)
	return err
}
```

It judges the columns the resource reads from its table, but for those it computes (`ReadExpr`), and each relation's key columns in its pair table and in its target's table. It refuses a column:

- the database declares an enum, directly or through a domain, and the resource declares no enum of (`storage:"enum"`);
- the resource declares an enum of, and the database's column is none;
- whose enum's labels differ between the two, in members or order.

A column the table lacks is not judged: the statements that name it fail, naming it.

| Outcome | Error | Cached | The next `Check` or request |
|---|---|---|---|
| The resource agrees | none | Yes | Reads nothing: a request's check is one atomic load |
| A column refused | `*EnumMismatchError`, one per column, joined | Yes, for the resource's life | Refused without a read |
| A table the catalog lacks | `ErrTableNotFound` | No | Reads again |
| The read failed | the `catalog` or `acquire` stage's `*StatementError` | No | Reads again |
| The read panicked, an observer's panic | `*CatalogPanicError`; the request that started the read panics with it | No | Reads again |

`Check` returns every refusal the provider holds, an earlier `Check`'s included, so a second call fails as the first did.

A resource no read has answered checks itself on its first request (`List`, `Facets`, `Query`, `Update`, `UpdateBatch`, and a list's expansion checks its target), before any of the request's statements, so an application that never calls `Check` is held to the same verdict. The requests that arrive while that read runs share it: one statement, whose failure each of them returns. The catalog timeout is its only bound: the read runs under the context of the request that started it without that context's cancellation (`context.WithoutCancel`), keeping its values, so the observer sees its ids and trace. Each request waits as long as its own context allows and returns that context's error once it ends (`parse: devices: awaiting the catalog check: context canceled`), while the read goes on and answers the others, which start no read of their own. The read is reported to the provider's observer as the stage `catalog` of the operation `check`, after its wait for a connection (`acquire`), each naming the resource's table, or no table when the read covers several resources ([observing stages](#observing-stages)).

What a read finds types the provider's statements too: the provider keeps the columns of every table its reads found, each table as its latest read found it, and compiles each request for the dialect they type (`filter.Dialect.WithCatalog`). PostgreSQL types every parameter itself, so its statements are unchanged; on CockroachDB an array compared with a `CITEXT` column, and a value written to a domain-typed or a `CITEXT[]` column, are cast to the catalog's type, so every pgx execution mode runs them, and a `CITEXT` key equated with a `STRING` one is read as a `STRING` ([CockroachDB's differences](../parsecrdb/README.md#differences-from-postgresql)). A request is checked before it is compiled, so it is always typed.

A scope's policy may look up a table no resource names (a membership's `filter.Lookup`, at any depth: `filter.PolicyConstraints.LookupTables`), whose columns its comparisons need on CockroachDB just as a resource's. A request whose dialect lacks one reads its catalog on demand, before it compiles, with the same machinery as a resource's check: one read of the tables no read is reading, shared by every request that needs one of them while it runs, under the context of the request that started it without its cancellation, and bounded by the catalog timeout (`catalog_timeout`) alone; each request waits as long as its own context allows (`parse: devices: awaiting the catalog of tables grants: context canceled`). The read is the `catalog` stage of operation `check`, naming the table when it reads one. A table it finds is kept for the provider's life, so the next request reads nothing; a table the database lacks (`parse: devices: table grants: the database has no such table`, `ErrTableNotFound`) and a read that fails are not kept, and the request fails with that error while the next one reads again. What the provider keeps is bounded by the tables the database has: its resources', and the lookup tables requests named that the database holds. A lookup may name its table's schema (`authz.grants`), which the read resolves as the statement does. PostgreSQL's dialect needs no column's type, so its requests read no lookup table.

A SQL builder (`BuildList`, `BuildFacets`, `IncludeQueries`, `ListQuery`, `BuildUpdate`, `BuildUpdateBatch`) compiles for what the reads so far found, and on CockroachDB it refuses, with `ErrCatalogUnchecked`, a resource whose tables, its own or a relation's, no read has found yet, rather than build a statement binding parameters CockroachDB types itself. Call `Check` once every resource is built and related, and again after a later `Relate` to a table no read has found, then build. A builder does no I/O, so it reads no lookup table either: on CockroachDB it refuses one no read has found the same way. Name the policies' lookup tables to `Check`, which reads them as it checks the resources (`Provider.Check(ctx, policy.LookupTables()...)`); a table `Check` names that the database lacks is `ErrTableNotFound`. PostgreSQL and SQLite type every parameter themselves, so their builders need no check.

The verdict is the catalog as it was read. A schema change the resources must see, such as an enum label added or reordered or a column retyped to or from an enum, or to or from a domain or `CITEXT`, takes a restart, as a change of provider does.

### When the catalog read fails

- **It timed out.** `parse: devices: acquire: context deadline exceeded` or `parse: devices: catalog: context deadline exceeded`; from a `Check` covering several resources, `parse: postgres: catalog: …`. `acquire` means no pool connection came free within the catalog timeout: check the `acquire` stage's duration in the observer and `max_conns`. A request run in a transaction (`In`) reads the catalog on another of the pool's connections, not the transaction's, so while transactions hold every connection the read waits out its timeout: call `Check` before serving, or raise `max_conns` above the transactions held at once. `catalog` means the statement itself ran past the bound: check the database's load, and raise `catalog_timeout` if it is slow to answer. Each request the read failed returns the failure, and the next one reads again.
- **It was denied.** The database's permission error (SQLSTATE `42501`) under the `catalog` stage. PostgreSQL lets every role read `pg_catalog` unless that grant was revoked: grant the provider's role `SELECT` on `pg_catalog.pg_attribute`, `pg_catalog.pg_type` and `pg_catalog.pg_enum`. Until then every first request of a resource fails the same way.
- **A table is not found.** `ErrTableNotFound` ([server errors](#server-errors)): the catalog has no table of that name on the role's search path.
- **A column is refused.** `*EnumMismatchError` ([server errors](#server-errors)): correct the declaration or migrate the type, then restart.
- **It panicked.** `parse: postgres: reading the catalog: panicked: <value>` followed by the read's stack, as a `*CatalogPanicError` from every request that waited on the read and as the panic of the one that started it. If the stack's panicking frame is the provider's observer, it panicked in the read's `acquire` or `catalog` stage: fix it ([observing stages](#observing-stages)); any other frame is a parse defect to report with the stack. Nothing was cached, so the next request reads again.

## Observing stages

parse writes no logs or metrics of its own. A provider opened with an observer reports to it each stage it runs: every statement a SQL provider sends, every part of a request the memory provider does, and every statement that begins or settles a transaction or a savepoint. The observer belongs to the provider, so every resource on it, every transaction it begins (`Provider.Begin`) and every request run in a transaction (`In`) is reported; no resource can be left out.

```go
p, err := parsepgx.New(ctx, pool, parsepgx.Observer(o))
db, err := parsecrdb.Open(ctx, cfg.Cockroach, parsecrdb.Observer(o))
db, err := parsesql.Open(ctx, cfg.SQLite, parsesql.Observer(o))
choice := parsememory.Choice(cfg.Memory, parsememory.Observer(o))
```

`parse.Observer` has two methods. `StageStart(ctx, stage)` runs before the stage and returns the context it runs under: `ctx`, or `ctx` holding a span or a start time. `StageEnd(ctx, stage, end)` runs once, with that context, whether the stage succeeded, failed or panicked. Both run on the request's goroutine, but for the catalog check's read (operation `check`), which runs on a goroutine of its own since it answers every request waiting on it ([the catalog check](#the-catalog-check)), and the stages of concurrent requests are reported concurrently, so an observer must be safe for concurrent use and must not block: the request waits for it. A statement a provider sends alone runs under its stage's context, so a span the observer starts there is the parent of whatever the driver traces for it (a pgx tracer, a hooked `database/sql` driver), and the pool's wait for a connection runs under the `acquire` stage's. A stage of a PostgreSQL batch of several statements starts when the batch is sent and ends as its result is read, so the stages of one batch overlap, and their statements run under the request's context rather than each stage's; a batch of one statement runs under its stage's.

Neither method may panic. One that does panics the request, as a panic in a row's decoder would, and the provider still leaves nothing held: a transaction the request began is rolled back, and a connection, the memory provider's writer or a transaction's lock goes back as the panic unwinds, so the next request proceeds. A panic in the catalog check's read is a `*parse.CatalogPanicError`, which holds the panic's value and the read's stack and matches `parse.ErrStagePanicked`. Every request waiting on the read returns it as soon as the read ends, nothing is cached, so the next request reads again, and the request that started the read panics with it; once that request has stopped waiting, its context ended, no request remains to take the panic, and it ends the process as any goroutine's unrecovered panic does. A nil observer is none; a typed nil pointer, such as `parsepgx.Observer((*tracer)(nil))`, is an observer whose methods are called, which is a programming error unless they are written for a nil receiver.

A `parse.Stage` carries the provider's name (`sqlite`, `postgres`, `cockroachdb`, `memory`), the resource's table, the operation, the attempt (1; `parsecrdb`, which runs an update or a one-snapshot list in a transaction of its own again after a serialization failure, and the list after a `COMMIT` whose outcome is unknown too, reports each retry's stages, its `acquire` and `begin` included, with the next attempt, so the stages of an aborted attempt end with its failure and the next attempt's start afresh), the stage's name, the relation an include or an expansion reads, and its `Params`: the Go type of each value the statement binds (`string`, `[]string`, `int64`, `nil`), never the value. The operation is a `parse.Operation`, one of `OperationList`, `OperationFacets`, `OperationQuery`, `OperationUpdate`, `OperationUpdateBatch`, `OperationTransaction` and `OperationCheck` (`list` … `check`: `transaction` for the begin, commit and rollback of a transaction `Provider.Begin` began, whose table is empty, and `check` for a read of the catalog ([the catalog check](#the-catalog-check)), whose table is empty when it checks several resources). The name is a `parse.StageName`, one of `StagePage` (`page`), `StageCount` (`count`), `StageFacets` (`facets`), `StageInclude` (`include`), `StageExpand` (`expand`), `StageQuery` (`query`), `StageCurrent` (`current`), `StageConflict` (`conflict`), `StageLock` (`lock`), `StageOwner` (`owner`), `StageRelations` (`relations`), `StageReread` (`reread`), `StageAcquire` (`acquire`), `StageBegin` (`begin`), `StageSnapshot` (`snapshot`), `StageSavepoint` (`savepoint`), `StageReleaseSavepoint` (`release savepoint`), `StageRollbackToSavepoint` (`rollback to savepoint`), `StageRollback` (`rollback`), `StageCommit` (`commit`) and `StageCatalog` (`catalog`), which the table below sets out per provider; `Relation` is the relation field of a `StageInclude` or `StageExpand` stage and empty on every other, so each label an observer takes from a stage has a bounded set of values. A `parse.StageEnd` carries the rows the stage read (a query) or changed (an `INSERT`, `UPDATE` or `DELETE` sent without `RETURNING`), and its failure. The failure is the cause, never the `*StatementError` the request's failure names the stage with, and the request's error wraps it, so `errors.Is(requestErr, end.Err)` holds. It is one of:

- the driver's or the store's error, or a row that did not scan;
- for a `COMMIT` whose outcome is unknown, such as a connection lost as it was sent, that error wrapped with `parse.ErrCommitUnknown` inside the stage, so the stage and the caller agree whether the commit may have taken;
- `parse.ErrStageNotRun` for a statement of a PostgreSQL batch whose result was never read because another statement of the batch failed: one sent after the statement that failed or panicked, or any statement of a batch pgx refused before sending any of it. After the database's failure the batch ran none of its later statements; after the request's own, such as a row that did not scan, it may have, and an update's transaction rolls them back;
- `parse.ErrStagePanicked` for the stage a panic unwound, such as a row's decoder panicking, or for every stage of a batch a panic unwound before any of its results was read, such as a parameter's `driver.Valuer` panicking as pgx sent it. The panic goes on to the caller.

A batch pgx refuses before sending it (`pgx.ErrPreprocessingBatch`: a statement that did not prepare, or a value that did not encode) fails at the statement whose SQL the refusal names (`SQL()`), not at the batch's first; where several of the batch's statements share that SQL, at the first of them. The request's `*StatementError` names that statement too.

CockroachDB's stages are PostgreSQL's (the column below): both providers send their statements over one pgx transport (`internal/pgxconn`), in the same batches. CockroachDB runs a one-snapshot list's `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` as `SERIALIZABLE` unless `sql.txn.repeatable_read_isolation.enabled` is set, reading at one timestamp either way, and its isolation check in a transaction passes for `SERIALIZABLE`, a follower read's included, and refuses `READ COMMITTED`.

| Stage | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| `page`, `count`, `facets`, `include`, `expand`, `query` | One statement each; an include and an expansion one for each relation | One statement each, a list's first three in one batch and its includes and expansions in a second | The page is one pass over the rows that counts too, so there is no `count` stage; `facets`, `include` and `expand` read from the same snapshot; no `query` |
| `current`, `conflict`, `lock`, `owner` | One statement each; no `lock`, since the write transaction holds every row | One statement each | `current` (a batch's targets) and `owner` (the targets found, written and scanned) |
| `relations`, `reread` | A statement each: a relation change is often a `DELETE` and an `INSERT` | As SQLite's, in one batch | One `relations` stage for each relation a patch changes; no `reread` |
| `acquire` | — | The wait for a pool connection: one for each batch a request sends outside a transaction, and one for the life of an update, a one-snapshot list or a transaction `Provider.Begin` begins. Pool saturation shows here and in no other stage | — |
| `begin`, `commit`, `rollback` | Taking a connection and its `BEGIN IMMEDIATE` (an update) or `BEGIN DEFERRED` (a one-snapshot list) together, and its `COMMIT` or `ROLLBACK` | An update's or a `Provider.Begin` transaction's `BEGIN`, `COMMIT` and `ROLLBACK`, each sent alone on the connection `acquire` took; a one-snapshot list's `BEGIN` and `COMMIT` ride in its first and last batches, and a `ROLLBACK` after a failure is sent alone | `begin` is the wait for the writer; `commit` publishes, `rollback` drops |
| `savepoint`, `release savepoint`, `rollback to savepoint` | The update's savepoint in a transaction it runs in (`In`) | As SQLite's | `savepoint` and `rollback to savepoint`; the savepoint is a copy, which needs no release |
| `snapshot` | — | The isolation check of a one-snapshot list in a transaction | — |
| `catalog` | — | The read of the catalog that checks the resources (`Provider.Check`, or a resource's first request), one statement sent alone after its own `acquire` | — |

A stage's `Statement()` is the name its failure carries (`StatementError.Statement`): its name, then its relation (`include tags`), so a log line can name a stage that failed as the error the request returned does. The commit and rollback of a transaction the application began and wrapped (`parsesql.Tx`, `parsepgx.Tx`, `parsecrdb.Tx`, `parsememory.Tx`), and of a follower read (`parsecrdb.FollowerRead`), are the application's, and no provider reports them; the requests run in it are reported.

An observer that times each stage by provider, table, operation, stage name and relation, each label a bounded set, since a relation is a field of the schema:

```go
type stageTimer struct{ seconds *prometheus.HistogramVec }

type stageStartKey struct{}

func (o stageTimer) StageStart(ctx context.Context, _ parse.Stage) context.Context {
	return context.WithValue(ctx, stageStartKey{}, time.Now())
}

func (o stageTimer) StageEnd(ctx context.Context, s parse.Stage, end parse.StageEnd) {
	start, _ := ctx.Value(stageStartKey{}).(time.Time)
	outcome := "ok"
	if end.Err != nil {
		outcome = "error"
	}
	o.seconds.WithLabelValues(s.Provider, s.Table, string(s.Operation), string(s.Name), s.Relation, outcome).Observe(time.Since(start).Seconds())
}
```

A plan describes itself for a log line or a trace attribute without its SQL or its values: `ListPlan.Describe`, `UpdatePlan.Describe` and `UpdateBatchPlan.Describe` return a `parse.PlanDescription`, its operation, its `Table` (as a `Stage` names it) and its stages in the order the provider runs them, each a `StageDescription` (`Name`, `Relation`, `Params`) as the observer sees it. An include, a relation change and a reread are compiled once the owners' keys are known, so a plan names each once, without parameters. The SQL is left out because it inlines numbers taken from the request, such as a page's `LIMIT`.

<!-- output of ExampleListPlan_Describe -->
```json
{"operation":"list","table":"devices","stages":[{"name":"page","params":["string","string"]},{"name":"count","params":["string","string"]}]}
```

Without an observer a stage costs one nil check and no allocation. With one, each stage allocates its state (160 bytes), the slice of its parameters' types when it binds any, and the wrapper that counts the rows it reads, when it reads rows; beside whatever the observer does, that measured 0.1 to 0.25 µs a stage with an observer that only counts (`BenchmarkStages` in each provider).

## Query costs and limits

Parser cost is a rejection heuristic, not a database execution-time estimate. The default `MaxCost` is 50; an indexed relation condition costs 8, an unindexed one 80. `indexed:"true"` describes an actual index you created; it does not create one or make a scan cheap. A filter on the resource's key costs as indexed without a tag, since a primary key is an index.

Set limits deliberately for your endpoint. [Configuration](schema-configuration.md) covers nesting, input size, filter condition/array sizes, and cumulative copied-source bytes. List limits default to 50 with a maximum of 1000; patch schemas default to 50 operations. Keep database deadlines and resource limits independently of parser limits.

## Index and query design

- Match indexes to frequently filtered columns and the stable sort plus unique tie-breaker used by keyset pagination. A keyset whose keys all walk one direction and none is nullable seeks with a row value on both dialects, `("price", "id") < (?1, ?2)`, which an index on the sort columns and then the key serves as a search from the cursor (on SQLite, `EXPLAIN QUERY PLAN` shows `SEARCH … USING INDEX`). SQLite seeks a row value only from a bare leading column, so a seek led by an expression — a decimal key's `parse_decimal_key("amount")` on SQLite, a `ColumnMapper`'s or computed column's expression, a path — also bounds that key on its own on both dialects, `parse_decimal_key("amount") >= parse_decimal_key(?1) AND (…) > (…)`, which an index on the expression and then the remaining keys serves (`CREATE INDEX … (parse_decimal_key(amount), id)`); PostgreSQL's index condition takes both. Mixed directions or a nullable key take an OR chain of the keys instead, which SQLite answers by scanning the index from its start. Text keys walk by code point: SQLite collates the cursor's value BINARY, so a text sort column's index serves the seek only when it is BINARY-collated (the default; a column declared `COLLATE NOCASE` needs `CREATE INDEX … ("name" COLLATE BINARY, "id")`). A key read through an expression (`ColumnMapper`, a computed `CursorKey.Expr`) is collated BINARY on the expression instead, which an index on that expression serves.
- Index junction owner/target columns and the tenant scope used by the emitted correlated queries.
- On CockroachDB an index orders a nullable key's NULLs first and a float's or decimal's NaN before every number, and has no `NULLS LAST` index, so a list sorted by such a key reads its page as the segments an index does order, a page from each, through an index on the sort's columns and then the key, as on PostgreSQL. A sort with an expression key, which no index orders there, or of more than nine segments sorts every row the filter selects on each page ([`parsecrdb` sort indexes](../parsecrdb/README.md#differences-from-postgresql)). A path's `$eq`, its `$in` and an array path's `$some` of elements there are served by an inverted index (`CREATE INVERTED INDEX … (doc)`), for sets of at most `parsecrdb.ContainmentMaxValues` members.
- PostgreSQL JSON containment can use GIN indexes; choose an index/operator class for the predicates actually issued. Path `$eq` and `$in` sets of at most `parsepgx.ContainmentMaxValues` members (256 by default) on `jsonb` columns compile to containment outside `$not`, so `GIN (doc jsonb_path_ops)` serves them.
- A `$in` / `$nin` set, and a lookup's `WhereIn` list, binds as one parameter. On PostgreSQL a column's set compares with `= ANY($1)`: index columns that large sets filter, since under a generic plan an unindexed column probes the array member by member for each row. A path's set joins its members unnested, which a hash serves in any plan.
- SQLite JSON comparisons traverse document structure; measure representative document sizes and filter complexity.
- SQLite compares and orders decimals through `parse_decimal_key` ([`parsesql`](../parsesql/README.md#functions)), one Go call per row and expression: equality, `$ne`, `$in` and `$nin` compare the column's key with each operand's, as ranges, sorts and keyset seeks do. One expression index, the key and then the keyset's tiebreaker, serves them all: `CREATE INDEX prices_amount_key ON prices (parse_decimal_key(amount), id)`, if every connection that writes the table has the functions registered, since the index's maintenance calls them. Two keys are equal exactly where the canonical texts `parse_decimal` returns are, for every value a column holds (`TestDecimalKey_EqualExactlyWhereTextIsEqual`). A decimal path's key is `parse_decimal_key(doc -> '$.price')`. Facet terms key decimal and float values through `parse_decimal` (a `float32` field's through `parse_decimal_float32`), one call per row. An int or float path's member is a number only within 1000 digits in plain notation: a literal of at most 1000 characters with no exponent is, without a call, and `parse_decimal` reads any other, one call per such member.
- A resource keyed by an inet or cidr column pages in PostgreSQL's network order ([network keys](schema-configuration.md#network-keys)). PostgreSQL orders and seeks by the column itself, so the primary key's index serves each page, forwards and backwards (`TestKeyPlans_NetworkKeysReadThePrimaryKey` in `parsepgx`). SQLite orders and seeks by `parse_network_key(key)`, one Go call per row it compares, which the TEXT primary key's index does not hold: `CREATE INDEX hosts_key ON hosts (parse_network_key(key))` serves the pages, under the same registration rule as a decimal key's index, and equality on the key still compares its text through the primary key (`KeysetSeek_SQLiteNetworkKeySearchesItsIndex`).
- An interval filter compares by value ([interval equality](schema-configuration.md#interval-equality)), each provider through its own expression, which is what to index: PostgreSQL the column, `CREATE INDEX events_retention ON events (retention)` and `CREATE INDEX events_spans ON events USING GIN (spans)` for an array; CockroachDB the exact `DECIMAL`, `CREATE INDEX events_retention ON events ((retention::DECIMAL))` and `CREATE INVERTED INDEX events_spans ON events ((spans::DECIMAL[]))`, which an index on the bare column does not serve; SQLite `CREATE INDEX events_retention ON events (parse_interval_key(retention))`, under the same registration rule as a decimal key's index. Each serves `$eq` and `$in`, and on PostgreSQL and CockroachDB an array's `$contains`, custom and generic, but for CockroachDB's generic plan of `$in` and `$contains` under `plan_cache_mode = force_generic_plan`, which reads the table whole (`IntervalPlans`, [parsecrdb](../parsecrdb/README.md#intervals)).
- A [database enum](schema-configuration.md#database-enums) orders by its label's position. PostgreSQL and CockroachDB order and seek by the column itself, so an index on the column and then the keyset's tiebreaker serves a sort by it, and a key's primary key index each of its pages, forwards and backwards (`TestKeyPlans_EnumKeysReadThePrimaryKey` in `parsepgx`). SQLite holds the label as text and orders and seeks by a `CASE` that names the labels, in the tag's order from position 0, one Go-free expression per row, which no index on the text holds. One expression index, the `CASE` as parse writes it and then the keyset's tiebreaker, serves the sorts and keyset seeks: `CREATE INDEX tickets_priority_order ON tickets (CASE priority WHEN 'low' THEN 0 WHEN 'medium' THEN 1 WHEN 'high' THEN 2 END, id)`; an enum key's index is the `CASE` alone. It calls no function, so it needs no registration. A label added to or moved in the tag changes the `CASE`, and the index must be recreated with it, or the sort reads the table and sorts it. Equality and sets compare the column's text, which an index on the column serves (`KeysetSeek_SQLiteEnumOrderSearchesItsIndex`).
- A list under a field mask (`ListPartial`) reads only the masked columns and the page's own: the key and the sort's columns. On a wide row the read, decode and copy of the columns a mask leaves out is most of a list's cost. On a 100-row page of rows of about 3 KiB, sixteen fields masked to two (`BenchmarkListPartial` in `parsesql` and `parsepgx`, an Apple M2 Pro), `ListPartial` took 0.62 ms and 145 KiB where `List` and `parsehttp.MaskPage` took 4.84 ms and 831 KiB on in-memory SQLite, and 0.71 ms and 142 KiB where they took 2.31 ms and 817 KiB on a local PostgreSQL. What remains of the masked list is fixed per statement: on SQLite most of its CPU samples are thread wakeups for the goroutine the driver starts to watch each call's context and the channel it closes, and on PostgreSQL the process is idle two thirds of the time, waiting on the round trip. The saving shrinks as the mask widens toward the whole row, and a row of small columns saves little. An unmasked `ListPartial` measures as `List` does.
- Facets and exact counts can scan a much larger population than the returned page. Request them only when needed.
- Includes cap targets per owner, but the caller still executes and assembles them. Avoid loading an unbounded related object graph.
- An expansion is one statement after the page: the include's pairs, read through the relation's index and ranked per owner, joined to the related rows by their key. Index what the include reads (a has-many's foreign key then the related key, a junction's owner column); the related rows are read by their primary key. The rows are capped at `MaxExpandRows` a page however large the relation. On a page of 50 owners with five 250-byte children each (`BenchmarkListExpand` in `parsesql` and `parsepgx`, an Apple M2 Pro), expanding the children took 1.04 ms on in-memory SQLite and 1.79 ms on a local PostgreSQL 18, against 0.58 ms and 0.80 ms to include their keys, and 0.50 ms and 0.89 ms to list the page and then the children by `owner_id` `$in`, which caps the children per page rather than per owner. The per-owner ranking (`ROW_NUMBER()` over the pairs) is about 0.32 ms of the 0.62 ms SQLite statement; on PostgreSQL it is 0.29 ms and reading the related rows about 0.7 ms of 1.28 ms. A mask on the related rows (`fields[relation]`) shrinks the page's encoding, here from 74 KiB to 12 KiB, more than its time. A related row several owners name is read once per owner and encoded once.
- The memory provider has no index to design: a page sorted by the table's key, with no facet and no count of a filter, seeks from its cursor in O(log n + page size); an include reads each owner's pairs by a range of the pair table's key; every other list, count and facet reads every row of the table once ([parsememory costs](../parsememory/README.md#operations)).

Inspect real query plans and benchmark with production-like cardinalities. The package does not choose indexes, cache plans, pool connections, or promise a throughput figure.

## Verification

From the Parse module directory (`parse/` in a repository checkout):

```bash
go test -tags=unit -race ./...
go test -tags=integration -race ./...
go test -tags=unit -run '^$' -bench . ./...
```

`./...` stops at each provider module ([`parsesql`](../parsesql/), [`parsepgx`](../parsepgx/), [`parsecrdb`](../parsecrdb/), [`parsememory`](../parsememory/)), the transport they share ([`internal/pgxconn`](../internal/pgxconn/)) and the [example server](../examples/server/), modules of their own: run the same commands from each provider's directory, or `make test-parse-unit`, `make test-parse-race` and `make test-parse-integration` from the repository root for every parse module but `parsecrdb`, whose integration tests `make test-parse-cockroach` runs; `make parse-example-check` tests the example against this working tree, and `make test-parse-wasip1` runs the memory provider's unit tests under `GOOS=wasip1` on wazero.

`go test` writes a CPU or memory profile for one package at a time. From the repository root, `tools/bench-parse.sh <dir>` runs each package's benchmarks on its own and writes `benchmarks.txt`, `cpu.pprof` and `allocs.pprof` under `<dir>/<package directory>/` for the unit-tagged benchmarks and under `<dir>/integration/<package directory>/` for the integration-tagged ones, the [database workload](#database-workload) on every provider, beside the plans it judged (`plans/`), as CI does for main and nightly; `BENCH_COUNT` and `BENCH_TIME` set `-count` (default 3) and `-benchtime` (default 1s). The integration lane reads the servers `PARSE_POSTGRES_DSN` and `PARSE_COCKROACH_DSN` name, and with `PARSE_REQUIRE_PG=1` and `PARSE_REQUIRE_COCKROACH=1`, as CI sets them, a missing one fails its provider instead of skipping it.

`go test -tags=concurrency -race ./...` is the quick race check: it builds only the tests that run parse code on several goroutines (files tagged `concurrency`). Parse starts no goroutines of its own, so the race detector can fail no other unit test.

SQLite cases run locally. PostgreSQL and PostGIS tests run against the servers `PARSE_POSTGRES_DSN` and `PARSE_POSTGIS_DSN` name, each a URL or keyword/value DSN as pgx reads it, and skip when the variable is unset; see [database test helpers](../internal/dbtest/). From a repository checkout, `make parse-postgres-up` starts one PostGIS server that serves both, and a PgBouncer in transaction and one in statement pool mode in front of it for `parsepgx`'s pooler tests (`PARSE_PGBOUNCER_TRANSACTION_DSN`, `PARSE_PGBOUNCER_STATEMENT_DSN`), and prints the four exports. A named server that is unavailable fails the test within `PARSE_TEST_TIMEOUT` of the first fixture call: a Go duration, 30 seconds by default, that also bounds each PostgreSQL test of `parsepgx`; raise it on a contended host. Skipped backend tests are not a backend verification result: with `PARSE_REQUIRE_PG=1` an unset variable fails each test that asks for its server instead, which is how CI's PostgreSQL jobs run, and `PARSE_REQUIRE_PGBOUNCER=1` does the same for the PgBouncer variables. CockroachDB tests run against `PARSE_COCKROACH_DSN`, which `make parse-cockroach-up` exports for a single insecure node it starts, and `PARSE_REQUIRE_COCKROACH=1` fails them when it is unset, as CI's CockroachDB job runs them ([`parsecrdb` tests](../parsecrdb/README.md#build-run-and-test)).

| Source | What it exercises |
|---|---|
| [Main example](../example_test.go) | Public typed parser/list/patch flow |
| [SQL examples](../example_guides_test.go) | Request-to-SQL examples across dialects |
| [parsepgx suite](../parsepgx/parsepgx_integration_test.go) | Page walks with totals, facets and includes; tenancy; every pgx exec mode; snapshots, one-snapshot lists beside a committing writer and in each isolation; update rollback; guarded updates |
| [parsepgx cancellation](../parsepgx/cancel_integration_test.go) | Concurrent relation updates of one owner; lists and updates cancelled or past their deadline mid-statement |
| [Change predicate cases](../internal/corpus/patch.go) | `SkipUnchanged`'s comparisons per column kind, executed on SQLite, PostgreSQL and CockroachDB |
| [Composed update cases](../internal/corpus/patch_storage.go) | `ComposedPatch.Apply` over a row's stored values against each engine's `UPDATE`: the values written, the change verdict and the refusals, for every operation kind and column type |
| [parsecrdb retries](../parsecrdb/retry_integration_test.go) | Owned updates and batches retrying injected `40001`s to success, at a statement and at `COMMIT`, each attempt's stages observed under its number; the attempt bound; the application's transaction returning `ErrSerialization`, aborted |
| [parsecrdb one-snapshot lists](../parsecrdb/snapshot_integration_test.go) | One snapshot per list beside a write committed between its batches: on the pool, on sessions at `READ COMMITTED`, in a `SERIALIZABLE` transaction and in a follower read; refused at `READ COMMITTED`; retried on injected `40001`s, at a statement or at `COMMIT`, with the committed attempt's page; failing with `ErrSerialization` once every attempt is aborted |
| [parsecrdb follower reads](../parsecrdb/open_integration_test.go) | One snapshot per follower read, its staleness, updates in one refused |
| [parsememory suite](../parsememory/parsememory_test.go) | The memory provider: declarations, writes, `max_rows`, transactions, refusals, key-ordered pages against a full pass, updates, a done context running nothing |
| [parsememory concurrency](../parsememory/concurrency_test.go) | Under the race detector: one snapshot per list while batches commit, a failed update writing nothing, the writer's wait |
| [HTTP server](../examples/server/) | The complete HTTP recipe on SQLite, PostgreSQL, CockroachDB and the memory provider: its README's walkthrough (`TestWalkthrough`), relation filters, pagination, facets, patching, and refused requests (no credential, another tenant, a role's policy) |
| [Filter conformance](../filter/filtertest/) | Shared operator/type behavior for backend implementers |
| [Database corpus](../internal/corpus/) | Every database-backed case, run by `parsesql`'s, `parsepgx`'s and `parsecrdb`'s `TestCorpus` on their engine, and by `parsememory`'s on its tables but for the cases that need SQL, each skipped naming why: executor contract, observed stages (on CockroachDB, each attempt of a retried one-snapshot list and update too), lists, keysets, facets, filters, keys, values, updates, policies, relations, expansions, tenancy, reserved identifiers, SQLite query plans, filter's builders on the database, patch SQL, string literals, PostGIS geo measures |
| [Database workload](../internal/corpus/workload.go) | A seeded catalog's list, facet, include and patch requests on every provider (`TestWorkload`, `BenchmarkWorkload`): answers against `testdata/workload.json` and hand-written SQL, every statement's plan against its structural budget, and each request's allocations against its allocation budget ([database workload](#database-workload)) |
| [SDK fixtures](../testdata/) | Go-to-TypeScript schema/filter/page contracts; `sdk_wire.json`'s recorded exchanges, expanded lists included |

For the SDK, run `make test-parse-sdk` from the repository root, which first checks the pinned pnpm, or run `pnpm install --frozen-lockfile`, `pnpm run check`, `pnpm run check:compat`, `pnpm run lint`, `pnpm test`, and `pnpm run build` from `sdk/ts`. Regenerate shared fixtures only when the contract change is intentional; the [SDK guide](../sdk/ts/README.md#testing) lists the commands.

## Database workload

The corpus's workload ([`internal/corpus/workload*.go`](../internal/corpus/)) holds parse's SQL to the plans each engine runs it with, on a dataset large enough that a planner prefers an index where one serves. `TestWorkload` runs it on every provider (`parsesql`, `parsepgx`, `parsecrdb`, `parsememory`), in the integration jobs CI runs on every change to them (PostgreSQL 17 and 18, CockroachDB), and `BenchmarkWorkload` times it in the benchmark job.

**The catalog** ([`workload_data.go`](../internal/corpus/workload_data.go)): 4 tenants, each with 6,000 products, 50 suppliers and 20 tags; a product belongs to a supplier, has none to two tags through `wl_product_tags`, and carries a document of attributes (a color, a size, labels and its own sku, so every document is distinct). Every value derives from a hash of the row's id, so every run on every engine holds the same rows. The indexes are those the [index guidance](#index-and-query-design) leads to: a tenant-led index per sort with the key last, the foreign keys, the pair table both ways, and the document's GIN (`jsonb_path_ops`, PostgreSQL) or inverted (CockroachDB) index; PostgreSQL's text sort index takes `pg_c_utf8` and its nullable sort index `NULLS LAST`. Seeding ends with `ANALYZE` (`VACUUM (ANALYZE)` on PostgreSQL, so index-only scans skip the heap).

**The cases** ([`workload_cases.go`](../internal/corpus/workload_cases.go)) are what a catalog API serves: pages by creation time, by name, by rating (nullable float), by price over a range, the next page by cursor, by a supplier's country (belongs-to), by a tag (many-to-many), by a document member's set and an array member's elements, each a common set and one no row holds, the key order with its total, facets by status, supplier and tag, the tags included on a page, a patch of one product and a patch of twenty. Lists and facets read tenant 2, patches write tenant 3.

For every case, on every provider:

1. parse's answer (page ids, whether more follow, the total, includes, facet buckets, the rows an update left) equals the one in [`testdata/workload.json`](../testdata/workload.json): every provider answers alike.
2. On a SQL engine, hand-written statements for that engine, as a developer writes them against these indexes, answer the same.
3. On a SQL engine, every statement parse sends for it (page, count, facets, include, lock, owner) has its plan read and judged against the case's budget on that engine.
4. parse's request makes no more allocations than the case's [allocation budget](#allocation-budgets) on that engine.

The memory provider has no SQL and no planner, so there is no plan to judge: it checks the answers and the allocations, and its benchmark times them.

### Plans and budgets

| Engine | Plans read | Rows read |
|---|---|---|
| SQLite | `EXPLAIN QUERY PLAN`: `SEARCH` reads through an index, `SCAN` reads a table or index whole (a co-routine's, a materialized view's or a virtual table's reads none), `USE TEMP B-TREE` sorts | Not reported |
| PostgreSQL | `EXPLAIN (ANALYZE, BUFFERS OFF, FORMAT JSON)`, twice: `custom`, as the statement's first runs plan it for their arguments, and the plan the plan cache runs once the statement has run prepared five times, `cached` or `cached-generic` (`pg_prepared_statements.generic_plans`), as on a pgx connection that caches its statements | The rows each table scan produced and filtered out, times its loops |
| CockroachDB | `EXPLAIN ANALYZE`, `custom` and the plan cache's under `plan_cache_mode` `auto` (`plan type: generic` names a generic plan); arguments are written as literals of the parameter types the prepared statement declares, since CockroachDB's `EXPLAIN` takes no placeholder | KV rows decoded, but those of a join that fetches again the rows its input read (an index join, or a generic plan's lookup join into the same table) |

A budget ([`wlBudget`](../internal/corpus/workload_plans.go)) is what one statement's plan may do on one engine; CockroachDB takes PostgreSQL's unless the case names its own. The zero budget reads every table through an index, never sorts, and bounds no rows:

| Field | Meaning |
|---|---|
| `indexes` | Indexes the plan must read through |
| `full` | Tables (or aliases) it may read whole, each with why. `wl_suppliers` and `wl_tags`, a page or two each, may always be |
| `sorted` | Why it may sort; empty, an index order must serve it |
| `rows` | The most rows it may read, on an engine that reports them |
| `estimates` | Why a node's estimate may stray more than 10x from the rows it produced (counts under 10 compare as 10); empty, none may. Nodes a limit may stop early, and generic plans, are not judged |

A budget is structural: index use, whole reads, sorts and row counts, never timings. A plan that gets worse changes one of them.

### Allocation budgets

Each case names, for every engine, the most allocations parse's request may make (`wlCase.allocating`), counted with `testing.AllocsPerRun` as the fewest of five runs, each after one that warms the request's caches; CockroachDB takes PostgreSQL's unless the case names its own. A request allocates for what it parses and answers — its page, its count, its facet buckets — so its count is flat in the table's size; one that allocates for each row it reads, of the 6,000 a tenant holds, overruns its budget many times over. Each budget is the most a case allocated with and without the race detector (every integration target runs with it, and it adds allocations), plus a quarter, rounded up to 50: a request's own variation stays under it, a cost per row read never does. `testing.AllocsPerRun` counts the whole process's allocations, so a pool's health check or another goroutine's work that lands in a run adds to that run's count; such work only ever adds, so the fewest of the five is the request's own, where an average would carry it. The one budget that grows with the data is the memory provider's facets: it counts a relation facet's owners outside SQL, pair by pair (`filter.ResolveRelationFacet`), so its allocations grow with the pairs of the rows the filter selects.

Every run logs each case's count (`<case>: N allocations a request on <engine>`), with `-v` or on failure.

### Running and reading

```bash
# from parse/, for each provider (PostgreSQL and CockroachDB read their DSN variables)
go test -tags=integration -run TestWorkload ./parsesql/
PARSE_WORKLOAD_PLANS=/tmp/plans go test -tags=integration -run TestWorkload ./parsepgx/   # keep every plan
go test -tags=integration -run '^$' -bench BenchmarkWorkload -benchmem ./parsecrdb/
```

- `PARSE_WORKLOAD_PLANS=<dir>` writes every plan judged to `<dir>/<engine>/<case>.<statement>.<kind>.txt`: a first line `rows read: N, sorts: n, generic: bool`, a summary a line a node, then the plan as the engine printed it. The benchmark job keeps them in its artifact under `integration/<package>/plans/`.
- `BenchmarkWorkload` judges each case as `TestWorkload` does, so a plan regression fails the benchmark job too, then times `BenchmarkWorkload/<case>/parse` (parsing the request and answering it through the resource, as a handler does) and, on a SQL engine, `BenchmarkWorkload/<case>/sql` (the hand-written statements, scanned with `database/sql`). `benchstat old/benchmarks.txt new/benchmarks.txt` compares two runs case by case; `/parse` beside `/sql` in one run is parse's cost over the statements a developer writes, on the same database.
- Each timed run carries the pprof labels `case` and `path`: `go tool pprof -tagfocus=path=parse cpu.pprof` keeps parse's requests, `-tagfocus=case=list/tag` one case, `-tagfocus=path=sql` the hand-written statements. Seeding and plan judging carry no label, so `-tagfocus` leaves them out.
- Allocation profiles carry no labels: `go tool pprof -sample_index=alloc_space -focus='corpus\.BenchWorkload\.func' allocs.pprof` keeps the timed requests' allocations; `allocs/op` in `benchmarks.txt` is per request.

### When it fails

- **`reads no row through <index>`, `reads <table> whole`, `sorts its rows`, `reads more rows than its budget`, or `<node> estimated N rows, produced M`**: a plan regression; the message prints the plan. Check, in order, whether the SQL parse renders for the case changed (`git log` on `filter/` and the provider's dialect), whether the engine changed (CI's image, the Makefile's `PARSE_CRDB_IMAGE`), and whether the dataset or its statistics changed (`wlSeed`). A plan that is right and different takes a new budget in `workload_cases.go` with its reason (`sorted`, `full`, `estimates`); a plan that is worse is a defect in what parse renders, fixed there. A plan that flips between runs sits on a cost boundary: change the case so it does not, never loosen the budget to cover both.
- **`parse's answer`** differs: parse's semantics changed. If intended, `go test -tags=integration -run TestWorkload ./parsesql/ -update` rewrites `testdata/workload.json` from SQLite's answers, and every other provider must then answer alike.
- **`the hand-written statements answer otherwise than parse`**: one of the two is wrong; find which before anything else, and never rewrite the golden answers for it.
- **`has no golden answer`**: a new case; record it with `-update` as above.
- **`parse's allocations a request on <engine>`**: the request allocates more than its budget. Profile that case alone, every allocation counted: `go test -tags=integration -run 'TestWorkload/<case>$' -memprofile mem.pprof -memprofilerate 1 -o p.test ./<provider>/`, then `go tool pprof -sample_index=alloc_objects -focus=wlAllocations -top p.test mem.pprof`. An allocation in every row read (a value decoded, boxed or copied per row, a set searched by text) is a defect in that code; a cost the request rightly gained (a new facet, a wider page) takes a new budget, measured with and without `-race` as above.
- **`names no allocation budget on <engine>`**: a case without `.allocating(…)`, or one without that engine's.
- **`the cockroachdb engine reads plans through SimpleQuery`**: the provider's test wires no `SimpleQuery` ([`pgxtest.SimpleQuery`](../internal/pgxconn/README.md#api)).

### Adding a case

Add it to `wlCases` with its parse request, the hand-written statements for each SQL engine, a budget per engine and an [allocation budget](#allocation-budgets) per engine. A list or facet reads the reader tenant, which nothing writes; an update writes the writer tenant's rows that no other case reads or writes, since the benchmark leaves a timed update's rows as its last run wrote them. Run `TestWorkload` on SQLite with `-update`, then on every other provider, and read each plan (`PARSE_WORKLOAD_PLANS`) before writing its budget: a budget records a plan someone read and accepted, with the reason for anything it allows.
