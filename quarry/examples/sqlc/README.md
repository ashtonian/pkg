# quarry/examples/sqlc

quarry and [sqlc](https://sqlc.dev) in one application, on one database, in one transaction where a write needs both. The `fleet` package keeps a tenant's devices, which quarry serves (the lists a client filters, sorts, pages and facets, and the creates and patches held to the client's scope), and an audit trail of who changed them, which sqlc's generated queries write and report on. Registering a device creates it through quarry and records the registration through sqlc in the same transaction, and an update does the same with a patch: the device and its audit entry are kept together or not at all. The same code runs on PostgreSQL through [`quarrypgx`](../../quarrypgx/README.md) and pgx, and on SQLite through [`quarrysql`](../../quarrysql/README.md) and `database/sql`.

It is the runnable form of the [sqlc guide](../../docs/sqlc.md): who owns which query, the shared transaction, the two ways of typing a resource, timestamps on each database, and keeping the generated code current. The guide explains each choice; this README says what the example runs and how to check it. The [grammar mapping](../../docs/grammar-mapping.md) sets each quarry operator against the SQL a fixed sqlc query writes for it.

## Architecture

```mermaid
flowchart LR
    app["Application code"] -->|"Register, Update, List, AuditTrail, Activity, UnchangedDevices"| fleet["fleet.Fleet<br/>quarry resource and sqlc queries"]
    fleet -->|"Lists, creates and patches a client shapes (quarry)"| db[("PostgreSQL or SQLite")]
    fleet -->|"Audit entries and reports (sqlc)"| db
```

**Entry points:** `fleet.NewPostgres` and `fleet.NewSQLite` build a `fleet.Fleet` on the handle the application opened: a `*pgxpool.Pool` or a `*sql.DB`. Both the quarry provider (`quarrypgx.New`, `quarrysql.New`) and sqlc's generated `New` run on that one handle. The devices resource is declared once with no database (`fleet.Define`) and bound to the provider with the clock the application passes. `Fleet.Register` and `Fleet.Update` begin one transaction on the handle and give it to both layers: quarry through `quarrypgx.Tx` or `quarrysql.Tx` and `Resource.In`, sqlc through its `New(tx)`. The transaction is committed through quarry's `Tx`. `Fleet.List` reads a client's query through quarry alone. `Fleet.AuditTrail`, `Fleet.Activity` and `Fleet.UnchangedDevices` run sqlc's fixed queries alone, each naming the scope's tenant in its `WHERE` clause.

**Exit points:** Parameterized SQL to PostgreSQL or SQLite: quarry's, compiled from each request, and sqlc's, fixed at generation. The example opens no listener and writes no logs. An application serves `Fleet` over its own transport.

**Failure modes:** See [Operations](#operations) for each error and what to check.

- `NewPostgres` refuses a pool that decodes `timestamptz` in `time.Local` (`fleet.ErrLocalTimestamps`), a server quarry's provider refuses, and an unreachable server.
- `NewSQLite` refuses a SQLite older than quarry needs.
- A write quarry refuses (a key another device holds, a body that leaves out a required member) writes no audit entry.
- An audit entry the database refuses (the `CHECK` on `device_audit` refuses an empty actor) rolls back the write quarry made before it.
- A scope without a tenant is `quarry.ErrTenantRequired` from both layers.
- A COMMIT that goes unanswered on PostgreSQL is `quarry.ErrCommitUnknown`.

**Dependencies:** The example is a module of its own, kept out of the workspace. It imports quarry, `quarrypgx` and `quarrysql`, each replaced by the working tree it sits in, pgx v5 for the pool and sqlc's PostgreSQL code, and the pure-Go SQLite driver (`modernc.org/sqlite`) for sqlc's SQLite code and the tests. sqlc itself is a build tool, not a dependency: the repository's `Makefile` runs the pinned release (`go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.31.1`) to generate `internal/pgdb`, `internal/litedb` and `internal/taggeddb`, which are committed.

## API

The `fleet` package is what an application's own package looks like when it combines the two layers. Nothing outside this module imports it.

- `fleet.NewPostgres(ctx, pool, now)`: a `Fleet` on a pgx pool opened with `fleet.DecodeTimestamptzInUTC` as its `AfterConnect`. It reads a `timestamptz` through the pool and refuses the pool unless the value comes back in UTC.
- `fleet.NewSQLite(ctx, db, now)`: a `Fleet` on a `*sql.DB` opened with the `sqlite` driver after `quarrysql.Register()`, with `_txlock=immediate` in its DSN.
- `fleet.DecodeTimestamptzInUTC`: the `AfterConnect` hook that registers pgx's `timestamptz` codec with a UTC scan location, so a device sqlc reads encodes as the one quarry reads.
- `fleet.ErrLocalTimestamps`: the pool `NewPostgres` refuses.
- `fleet.Define`: the devices resource with no database. It is tenant-scoped on `tenant_id`, stamped with its creation time, counts each write in `version`, and pages 25 rows by default and 100 at most.
- `fleet.Device`: the resource's type. Its tags are the API contract: the fields a client may filter, sort, facet, create and patch.
- `Fleet.Register(ctx, scope, actor, device)`: creates the device through quarry and inserts a `registered` entry through sqlc, at the device's creation time, in one transaction.
- `Fleet.Update(ctx, scope, actor, id, contentType, body)`: applies a JSON Merge Patch or a JSON Patch, as `contentType` names it, through quarry. When the patch changed the device it inserts an `updated` entry through sqlc at the clock's time, in the same transaction. A patch that changes nothing returns the device as it is and records nothing. A key the scope does not reach is `quarry.ErrNotFound`. The patch and the key are parsed before the transaction begins, so a malformed one holds no connection.
- `Fleet.List(ctx, scope, query)`: a page of devices, read from the query string as quarry reads it: `filter`, flat filters such as `kind=sensor` or `name_ilike`, `sort`, `cursor`, `page_size`, `facets` and the field mask.
- `Fleet.AuditTrail(ctx, scope, id)`: a device's entries, oldest first (`fleet.AuditEntry`).
- `Fleet.Activity(ctx, scope)`: each actor's number of changes and latest change, the most active first (`fleet.Activity`).
- `Fleet.UnchangedDevices(ctx, scope)`: the devices no one has updated since they were registered. It is a join over the audit trail, which the resource does not model, so sqlc owns it. Its rows are mapped from sqlc's model to `fleet.Device`.
- `fleet.ActionRegistered` and `fleet.ActionUpdated`: the actions the `CHECK` on `device_audit.action` allows.

`internal/taggeddb` is the one-struct alternative ([One struct](../../docs/sqlc.md#one-struct)). There, sqlc's generated `Device` carries quarry's tags through the `go_struct_tag` overrides in `sqlc.yaml` and is the resource's type. Only `TestOneStruct_SqlcModelIsTheResourceType` uses it.

An application wires its own package the same way. On PostgreSQL:

```go
config, err := pgxpool.ParseConfig(dsn)
if err != nil {
	return err
}
config.AfterConnect = fleet.DecodeTimestamptzInUTC
pool, err := pgxpool.NewWithConfig(ctx, config)
if err != nil {
	return err
}
defer pool.Close()
devices, err := fleet.NewPostgres(ctx, pool, time.Now)
if err != nil {
	return err
}
scope := quarry.Scope{Tenant: "acme"}
device, err := devices.Register(ctx, scope, "ops@acme", fleet.Device{ID: "d1", Name: "Boiler sensor", Kind: "sensor", Firmware: "1.0.0"})
```

## Configuration

The example reads no settings of its own. Its configuration is what the application hands it and the constants it declares, plus the test environment.

| Setting | Type | Default | Purpose |
|---|---|---|---|
| `NewPostgres` `pool` | `*pgxpool.Pool` | none, required | The pool quarry's provider and sqlc's queries share. Its `AfterConnect` must be `fleet.DecodeTimestamptzInUTC`, or `NewPostgres` returns `fleet.ErrLocalTimestamps`. The server must be PostgreSQL 17 or later, for the `pg_c_utf8` collation `quarrypgx.New` uses by default |
| `NewSQLite` `db` | `*sql.DB` | none, required | The database quarry's provider and sqlc's queries share, opened with the `sqlite` driver after `quarrysql.Register()` |
| SQLite DSN `_txlock` | string | `deferred` (the driver's) | Set it to `immediate`, so a transaction the application begins takes SQLite's write lock at `BEGIN`, as quarry's own transactions do ([SQLite configuration](../../quarrysql/README.md#sqlite-configuration)) |
| SQLite DSN `_busy_timeout` | milliseconds | 0 (the driver's) | How long a writer waits for another connection's write lock before failing with `SQLITE_BUSY`. At 0 it fails at once. The tests use `5000` |
| SQLite DSN `_journal_mode` | string | `DELETE` (SQLite's) | The tests use `WAL`, so a reader's transaction does not hold a writer's `COMMIT` |
| SQLite DSN `_pragma=foreign_keys(1)` | pragma | off (SQLite's) | Enforces the schema's foreign keys. The example's schema declares none; on a connection without it, quarry's catalog check refuses every has-many whose `OnDelete` is not `Orphan` |
| `now` | `func() time.Time` | none, required | The clock quarry stamps `created_at` with, and `Update` stamps its audit entries with. Pass `time.Now` in production and a fixed clock in tests |
| `defaultPageSize` | int | 25 | Rows in a page whose request names no `page_size` (`device.go`) |
| `maxPageSize` | int | 100 | The largest `page_size` a request may name (`device.go`) |
| `tenantColumn` | string | `tenant_id` | The column quarry holds each statement to the scope's tenant by. sqlc's queries name it themselves |
| `sqlc.yaml` `timestamptz` override | `go_type` | `time.Time` | Makes a non-nullable `timestamptz` column `time.Time` in sqlc's PostgreSQL models, as quarry reads it, instead of `pgtype.Timestamptz` |
| sqlc release | version | `v1.31.1` | The release `make quarry-sqlc-generate` and `make quarry-sqlc-generate-check` run (`SQLC` in the repository's `Makefile`) |
| `QUARRY_POSTGRES_DSN` | environment, tests | unset | A PostgreSQL 17+ server the tests run every case on again, each test on a schema of its own that it drops after. Unset, the PostgreSQL subtests skip |
| `QUARRY_REQUIRE_PG` | environment, tests | unset | `1` fails the PostgreSQL subtests when `QUARRY_POSTGRES_DSN` is unset, instead of skipping them. CI sets it |

## Build, run and test

The example is a library package with tests, not a program. Everything runs with `GOWORK=off`, against the quarry working tree its `go.mod` replaces. From this directory:

```bash
GOWORK=off go test -tags=integration -race ./...
QUARRY_POSTGRES_DSN='postgres://postgres:example@127.0.0.1:5432/postgres?sslmode=disable' \
QUARRY_REQUIRE_PG=1 \
  GOWORK=off go test -tags=integration -race ./...
```

From the repository root:

```bash
eval "$(make -s quarry-postgres-up)"   # start PostgreSQL and export QUARRY_POSTGRES_DSN
make quarry-sqlc-example-check         # tidy -diff, vet, go fix -diff, staticcheck, golangci-lint (every issue), race tests
make quarry-sqlc-generate              # regenerate internal/pgdb, internal/litedb and internal/taggeddb with the pinned sqlc
make quarry-sqlc-generate-check        # fail when the committed code differs from what sqlc generates
make quarry-postgres-down
```

sqlc's PostgreSQL parser is cgo, so the two generate targets need a C compiler. After editing `sqlc.yaml` or anything under `sql/`, run `make quarry-sqlc-generate` and commit the generated code with the SQL.

In CI, the `quarry-example` job runs `make quarry-example-check`, which runs `quarry-sqlc-example-check`, with PostgreSQL started and `QUARRY_REQUIRE_PG=1`, on every change to quarry. The `quarry-sqlc` job runs `make quarry-sqlc-generate-check` when `sqlc.yaml`, the SQL or the generated code change.

The integration tests run every case on SQLite, on a file of the test's own, and on PostgreSQL when `QUARRY_POSTGRES_DSN` is set. They create each database's tables from the same `sql/<dialect>/schema.sql` sqlc generates from. They cover:

- **Both layers commit together.** A registration keeps the device and its entry.
- **A refused entry rolls the write back.** The database's `CHECK` refusing an audit entry with no actor rolls back the device quarry created, and the patch quarry applied, in the same transaction. The key registers afterwards as if the first attempt never ran.
- **A refused write records nothing.** A device quarry refuses (`quarry.ErrConflict`) writes no entry.
- **Updates record what changed.** A patch that changes the device bumps its version and adds an `updated` entry. One that changes nothing adds none. Another tenant's update is `quarry.ErrNotFound`.
- **What a client shapes is quarry's.** Flat filters, a sort, keyset pages through the cursor, an `$or` JSON filter and facets.
- **Reports are sqlc's.** Each actor's activity, and the unchanged devices mapped from sqlc's rows to `Device`, each encoding to the same JSON as the device quarry returned.
- **Tenants are isolated through both layers.** Another tenant reaches none of the devices through either layer, and a scope without a tenant is `quarry.ErrTenantRequired` from both.
- **PostgreSQL only:** a pool without the UTC hook is refused (`fleet.ErrLocalTimestamps`), and the one-struct form round-trips: quarry creates and lists sqlc's generated `taggeddb.Device`, sqlc's `GetDevice` reads the same row, and both encode to the same JSON.

## Operations

The example has no logs, metrics or health checks of its own: it returns errors, each wrapped with the operation and the device's key, and the application logs them and runs its own readiness probe on the pool or database it opened.

- **`fleet: the pool decodes timestamptz in time.Local`** (`fleet.ErrLocalTimestamps`): the pool was opened without `fleet.DecodeTimestamptzInUTC` as its `AfterConnect`. Set it on the `pgxpool.Config` before `NewWithConfig`. A host whose zone is UTC is refused too, since the next host may not be.
- **`reading a timestamptz: …` from `NewPostgres`:** the server is unreachable or refused the credentials. Check the DSN and that the server answers.
- **`opening quarry's PostgreSQL provider: quarrypgx: collation pg_c_utf8: …`:** the server is older than PostgreSQL 17, or its database's encoding is not UTF8. The example opens the provider with its default collation, so it needs PostgreSQL 17. An application on PostgreSQL 14 to 16 passes `quarrypgx.Collation(filter.CollationC)` to `quarrypgx.New`. `quarrypgx: the server is CockroachDB, not PostgreSQL` means the DSN reaches CockroachDB, which this example does not run on ([CockroachDB](../../docs/sqlc.md#one-pool-one-transaction)).
- **`opening quarry's SQLite provider: quarrysql: SQLite 3.x.y is older than 3.47.0`:** the driver links an older SQLite. Move to a driver release that bundles a newer one.
- **`registering device <id>: … quarry.ErrConflict`:** another device holds the key. The primary key is `id` alone, so a key another tenant's device holds conflicts too. Nothing was written, and no audit entry either.
- **A `*pgconn.PgError` with code `23514`, or a `*sqlite.Error` with `SQLITE_CONSTRAINT_CHECK`, from `Register` or `Update`:** the database refused the audit entry: the actor is empty, or the action is not `registered` or `updated`. The device write in the same transaction was rolled back. Check the actor the caller passes.
- **`updating device <id>: … quarry.ErrNotFound`:** no device of the scope's tenant has that key. The device may belong to another tenant.
- **`… quarry.ErrCommitUnknown`** (PostgreSQL): the COMMIT went unanswered, through a dropped connection, a failover or a commit slower than the provider's settle timeout. The device and its entry may both be stored. Read the device back before sending the write again.
- **`… quarry.ErrTenantRequired`:** the scope has no tenant. quarry refuses it for its statements, and the example refuses it before running a fixed query.
- **A quarry list error, such as `E2061` (the filter's cost exceeds the resource's budget):** the client's query is refused before any SQL runs. The error's code and message say which parameter. See [the error contract](../../docs/http-errors.md).
- **`make quarry-sqlc-generate-check` fails:** the committed code differs from what sqlc generates. Someone edited the SQL or `sqlc.yaml` without regenerating, or edited the generated code by hand. Run `make quarry-sqlc-generate` and commit the result. `cgo: C compiler … not found` means the host has no C compiler, which sqlc's PostgreSQL parser needs.
- **The PostgreSQL subtests skip:** `QUARRY_POSTGRES_DSN` is unset. Start a server with `eval "$(make -s quarry-postgres-up)"`, or set `QUARRY_REQUIRE_PG=1` to make the omission fail.

Each fixed query is bounded by an index: `device_audit_device` on `(tenant_id, device_id, id)` serves the audit trail and the unchanged-devices join, and `devices_tenant_created` on `(tenant_id, created_at)` the tenant's devices. `ActivityByActor` reads all of a tenant's audit entries. An application keeping a long trail adds a retention policy for `device_audit` (deleting entries older than its period) and bounds the report by time.

## Security

- **Each layer enforces only its own scope.** quarry holds every statement it builds to the scope's tenant. A sqlc query holds only what its SQL says, so every fixed query here takes the tenant as its first parameter and names it in its `WHERE` clause, and the `Fleet` method refuses a scope without one before calling it. An application adding a fixed query does the same, and adds `deleted_at IS NULL` where the resource soft-deletes.
- **Every statement is parameterized.** quarry binds each request value as a parameter, and sqlc's queries take their values as parameters. Neither builds SQL from text a client sends.
- **The tenant column is not in the API.** `Device.TenantID` is `json:"-"`, and the one-struct form's override keeps it so.
- **The example handles no credentials.** The DSN is the application's, and the tests read it from `QUARRY_POSTGRES_DSN`. Keep it out of logs and command lines.
- **The audit trail is only as trustworthy as the actor the caller passes.** The example records the actor string it is given. An application derives it from the authenticated principal, never from the request body.

## Key Files

| File | Responsibility |
|---|---|
| `go.mod`, `go.sum` | The example's own module: pgx, the SQLite driver and testify, with quarry, `quarrypgx` and `quarrysql` replaced by this working tree |
| `sqlc.yaml` | sqlc's configuration: the PostgreSQL (pgx v5) and SQLite (`database/sql`) packages of the fixed queries, the `timestamptz` → `time.Time` override, and the one-struct package whose model carries quarry's tags |
| `sql/postgres/schema.sql` | The PostgreSQL tables: `devices`, which quarry serves, and `device_audit`, whose `CHECK` constraints refuse an empty actor and an unknown action, with their indexes. sqlc generates from it, and the tests create their tables from it |
| `sql/postgres/queries.sql` | The fixed queries sqlc owns, each naming the tenant: `InsertAudit`, `AuditTrail`, `ActivityByActor` and `UnchangedDevices` |
| `sql/sqlite/schema.sql` | The same tables in SQLite's types: booleans as `INTEGER`, timestamps as quarry's canonical text |
| `sql/sqlite/queries.sql` | The same fixed queries in SQLite's dialect |
| `sql/tagged/queries.sql` | `GetDevice`, the one-struct form's read of a device into sqlc's tagged model |
| `internal/pgdb/db.go`, `internal/pgdb/models.go`, `internal/pgdb/queries.sql.go` | Generated by sqlc, not edited: the PostgreSQL queries on pgx, their models and parameters |
| `internal/litedb/db.go`, `internal/litedb/models.go`, `internal/litedb/queries.sql.go` | Generated by sqlc, not edited: the SQLite queries on `database/sql`, their models and parameters |
| `internal/taggeddb/db.go`, `internal/taggeddb/models.go`, `internal/taggeddb/queries.sql.go` | Generated by sqlc, not edited: the one-struct form, whose `Device` carries quarry's tags |
| `fleet/doc.go` | The package comment: the two layers, the shared transaction, and the pointer to the guide |
| `fleet/device.go` | `Device`, the resource's type and API contract; the audit actions, `AuditEntry` and `Activity`; `Define`, the resource with no database |
| `fleet/fleet.go` | `Fleet`: `Register` and `Update` (quarry's write and sqlc's audit entry in one transaction, committed through quarry's `Tx`), `List`, the fixed-query reports, the tenant check before them, and the `store` interface each database implements |
| `fleet/postgres.go` | `NewPostgres`, `DecodeTimestamptzInUTC` and the check behind `ErrLocalTimestamps`; the PostgreSQL store, which begins a pgx transaction and gives it to `quarrypgx.Tx` and `pgdb.New`, and maps sqlc's `pgdb.Device` to `Device` |
| `fleet/sqlite.go` | `NewSQLite`; the SQLite store, which begins a `database/sql` transaction and gives it to `quarrysql.Tx` and `litedb.New`, writes timestamps as quarry's canonical text, and maps sqlc's `litedb.Device` to `Device` |
| `fleet/database_integration_test.go` | The databases every test runs on: SQLite on a file of its own, and PostgreSQL on a fresh schema when `QUARRY_POSTGRES_DSN` is set; the schema loaded from `sql/`; each database's `CHECK` violation matched by its code |
| `fleet/fleet_integration_test.go` | Registration and update with their audit entries, the rollback when the database refuses an entry, a refused write recording nothing, the lists a client shapes, the reports, tenant isolation through both layers, and the refusal of a pool decoding local time |
| `fleet/onestruct_integration_test.go` | The one-struct form on PostgreSQL: quarry creates and lists sqlc's tagged `Device`, and sqlc's `GetDevice` reads the same row and encodes it to the same JSON |
