# quarry/quarrypgx

quarry's PostgreSQL provider, a module of its own: `github.com/ashtonian/pkg/quarry/quarrypgx`, which brings `github.com/jackc/pgx/v5` into the module graph of an application that requires it, and no other driver. `Open` opens a pgx pool from `Config`, with the limits its settings give, and returns the provider on it (`Database`). `New` opens a `*quarry.Provider` over a `*pgxpool.Pool` the application opened itself. Every resource built on the provider (`quarry.New`) compiles for `filter.PostgresDialect` and runs its lists, facets, queries and updates on that pool, the statements of each step in one pgx batch. `Tx` wraps a transaction of the application's own for a resource to run in (`Resource.In`).

The provider's API is the one every quarry provider has: [`quarrysql`](../quarrysql/README.md) is SQLite's, and [`quarryprovider`](../quarryprovider/README.md) opens whichever an application's configuration names among those its binary links (`Choice`). Providers are alternatives chosen at startup: quarry never moves data between them or runs one beside another.

## Quick Start

```sh
go get github.com/ashtonian/pkg/quarry@latest github.com/ashtonian/pkg/quarry/quarrypgx@latest
```

```go
db, err := quarrypgx.Open(ctx, cfg) // cfg quarrypgx.Config: its DSN, and the pool's limits
defer db.Close()                   // after the HTTP server has drained
products, err := quarry.New[Product](db.Provider(), "products", quarry.TenantColumn("tenant_id"), quarry.PageSize(25, 100),
	quarry.Operations(quarry.OperationList, quarry.OperationFacets, quarry.OperationUpdate))
err = db.Provider().Check(ctx) // every resource built, before serving: refuses a declaration the schema contradicts

// scopeOf scopes each request to the tenant its verified credential names, never the request's own.
routes, err := exchange.Routes(products, scopeOf)
binding, err := quarryhttp.New(quarryhttp.WithErrorHandler(s.fail)) // what no route answers: 401, a deadline, a 500
err = binding.Mount(mux, "/api/products", routes) // GET /api/products, POST /api/products/query, PATCH /api/products/{id}, …
```

The complete recipe — the resources' declaration, an authenticated tenant scope, the list, facet and Merge Patch routes, their error handling — is the [example server](../examples/server/README.md), which serves it on PostgreSQL through `Open` (`quarrypgx.Choice`) and runs its walkthrough there in CI. On a pool the application opens itself, with its own tracer or `pgxpool.Config` hooks, hand it to `New`:

```go
pool, err := pgxpool.NewWithConfig(ctx, poolConfig) // the application's pool, its limits set
p, err := quarrypgx.New(ctx, pool)                   // checks the server has pg_c_utf8
```

## Architecture

```mermaid
sequenceDiagram
    participant H as HTTP handler
    participant R as quarry.Resource (on the provider)
    participant E as SQL executor (quarry/internal/sqlexec)
    participant P as quarrypgx provider
    participant PG as PostgreSQL (pgx pool)
    H->>R: ParseList(query), List(ctx, req, Scope)
    R->>E: the composed list, with its sink
    E->>P: Send: page, count, facets
    P->>PG: one batch
    PG-->>P: rows, total, facet rows (batch closed)
    P-->>R: rows scanned through the row contract, into the sink
    E->>R: the page's keys (sink)
    E->>P: Send: one include read per relation, for the page's keys
    P->>PG: one batch
    PG-->>P: (owner, target) pairs
    R-->>H: *filter.Page[T]: items, page_info, _relations, facets
```

**Entry points**
- `Open(ctx, cfg, opts...)` — a pool from `Config` and the provider on it; `Choice(cfg, opts...)` is the same for `quarryprovider.Open`.
- `New(ctx, pool, opts...)` — the provider over a pool; `Collation`, `ContainmentMaxValues`, `SettleTimeout`, `CatalogTimeout`, `SkipCatalogCheck` and `Observer` configure it.
- `Tx(tx)` — the application's own `pgx.Tx` as a `*quarry.Tx` for `Resource.In`.
- Every call on a resource built on the provider: `List`, `Facets`, `Get`, `GetPartial`, `GetMany`, `QueryStatement`, `Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore`, and `Provider.Begin`.
- `Provider.Check(ctx, tables...)` — the resources' declared column types and unique constraints against PostgreSQL's catalog, in one batch for every resource not yet checked (a statement of the columns, `catalog`, and one of the unique indexes, `constraints`), and the catalog of `tables`, a policy's lookup tables no resource names; a resource's first request checks it when `Check` has not ([the catalog check](../docs/operations.md#the-catalog-check)).

**Exit points**
- Statements to the pool through `SendBatch`, and for a write through `Begin` (a transaction of its own) or `Exec` of a savepoint (in a transaction the resource runs in). Statement text and arguments come only from the resource's plans.
- Rows scan through the resource's row contract (`quarry.RowScanner`): each column into the field the resource compiled it from — the column tag `core.WithColumnTag` names (default `db`), else the column convention over the field's JSON name, with embedded structs promoted as encoding/json promotes them and nil embedded pointers allocated. Columns omitted by `quarry.ReadColumns` stay zero; a `quarry.ReadExpr` column scans its expression's value under its column name; declared JSON storage and the columns PostgreSQL types json or jsonb (`quarry.ScanJSON`, from the result's type OIDs) use the checked JSON decoder described below. A `timestamptz`, which pgx reads in the process's local zone, lands in UTC ([timestamps](../docs/schema-configuration.md#timestamps)).

**Failure modes**
- `Open`: a setting out of its range, an empty DSN, one of another database (a `cockroach://`, `cockroachdb://` or `crdb://` URL is refused naming [`quarrycrdb`](../quarrycrdb/README.md), CockroachDB's provider), one pgx does not read, and one that sets the pool's limits (`pool_*`) are refused before connecting, naming the setting and never quoting the DSN: `quarrypgx: dsn: empty`, `quarrypgx: max_conns: 0: must be at least 1`. A pool configuration pgx refuses is `quarrypgx: opening the pool: …`, which the checks before it leave for a rule a later pgx adds; pgx opens connections lazily, so an unreachable server is `New`'s. Then whatever `New` refuses, with the pool closed.
- `New`: a nil pool, a settle or catalog timeout that is not positive or a collation that is no `filter.PostgresCollation` is refused before any statement; a CockroachDB server, which answers PostgreSQL's protocol and would run the provider's SQL with other results, is `quarrypgx: the server is CockroachDB, not PostgreSQL; open it with quarrycrdb`; a server without the collation is `quarrypgx: collation pg_c_utf8: …; on PostgreSQL 14 to 16 open the provider with Collation(filter.CollationC)`, and an unreachable one `quarrypgx: reading the server's version: …`.
- A declaration the schema contradicts: `Provider.Check`, or the resource's first request, refuses a column PostgreSQL declares an enum (directly or through a domain) that the resource declares none of, an enum the resource declares of a column that is none, and an enum of other labels or another order, each a `*quarry.EnumMismatchError` (`quarry: devices.level: enum labels (low, high) differ from the database's device_level (low, medium, high) in members or order`), cached for the resource's life; a declared `quarry.Unique` no unique index of the table holds, under its name and over its columns, without a predicate or an expression, is a `*quarry.DeclarationError` (`quarry: gadgets: declares Unique("gadgets_sku_key", "sku"), which table gadgets does not hold: its unique index gadgets_sku_key is over (sku, name)`), cached alike; a table the catalog lacks is `quarry.ErrTableNotFound`, and a column the resource's statements name that its table lacks `quarry.ErrColumnNotFound` (`quarry: devices: table devices: column version: the table has no such column`, the name compared exactly, as statements quote it), neither cached. A read of the catalog that fails is the `catalog` or `constraints` statement's, or its `acquire`'s, error below, and is read again by the next `Check` or request.
- A statement error: a `*quarry.StatementError` naming the table and the statement (`page`, `count`, `facets`, `include <field>`, `expand <field>`, `query`, `current`, `conflict`, `lock`, `owner`, `relations`, `reread`, a create's `insert`, a delete's `delete`, the wait for a pool's connection, `acquire`, the reads of the catalog, `catalog` and `constraints`, or the transaction's `begin`, `snapshot` (a one-snapshot list's isolation check), `savepoint`, `release savepoint`, `rollback to savepoint`, `rollback`, `commit`): `quarry: devices: owner: …`; `errors.As` reaches it and the pgx/PostgreSQL error under it (`*pgconn.PgError`). In pgx's default mode a batch prepares every statement first, so a bad column fails there.
- Invalid or lossy stored JSON: the decoding or key-validation error, inside the statement's `StatementError` with the column it names. No partial page or returned row slice is exposed, and a write whose returned row fails to scan is rolled back: a write's error means nothing it wrote is kept, unless it is `quarry.ErrCommitUnknown`. A `json` or `text` column holding text that is not JSON also fails an update's change predicate (`SkipUnchanged`), which reads the column as `jsonb`, with `invalid input syntax for type json` (`22P02`), and so does a merge or member write into it; an update that writes the document whole without skipping unchanged rows replaces it. A document number outside `numeric`'s range in such a column, stored or written (`1e200000`), fails the same way with `value overflows numeric format` (`22003`).
- A write a constraint refuses: a `*quarry.ConstraintError` under the statement's `*quarry.StatementError`, classified by SQLSTATE: `23505` a unique constraint or the key (`quarry.ConstraintUnique`, matching `quarry.ErrConflict`), named by the declared `quarry.Unique` whose name PostgreSQL reports, or as the key by the key's constraint the catalog check read; `23503` a foreign key (`quarry.ConstraintReference`) and `23514` a check (`quarry.ConstraintCheck`), named as PostgreSQL names them. A `NOT NULL` violation (`23502`) stays PostgreSQL's error. A statement of several rows reports no row (`Index` `-1`). Nothing the write wrote is kept, and a transaction it runs in stays usable.
- Any failure inside a write (`Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore`), a cancellation included: the transaction (or savepoint) rolls back everything the write wrote, and a transaction the resource runs in stays usable.
- A `COMMIT` sent and never answered — the connection lost, or the settle timeout run out, while it was in flight, or a `FATAL` that ended the session: `quarry: devices: commit: commit outcome unknown: …`, which matches `quarry.ErrCommitUnknown` (`errors.Is`), and the update may have been applied. Read the rows back before retrying a write that is not idempotent. A one-snapshot list's (`quarry.OneSnapshot`) `COMMIT`, which ends its last batch, is marked the same way, but the list wrote nothing: only its reads went unconfirmed, and running it again as it is is sound. A `COMMIT` PostgreSQL refused with an `ERROR` (a deferred constraint, a serialization failure), or one pgx never sent, rolled back: an ordinary error. A serialization failure (`40001`, under `REPEATABLE READ` or `SERIALIZABLE`) or a deadlock (`40P01`), at a statement or at `COMMIT`, also matches `quarry.ErrSerialization`: nothing was kept, and running the whole transaction again may succeed. The provider never runs an update or a list again itself.
- A panic while the update runs — a type's own `UnmarshalJSON` as a row is read: the rest of the batch is read, the transaction (or savepoint) rolls back, and the panic goes on to the caller, leaving the connection idle and a transaction the resource runs in usable.
- A batch chunk whose targets are not exactly its keys: `quarry.ErrUpdateBatchTargets`, before any owner statement; the transaction rolls back.
- Context cancelled or past its deadline: pgx's context error; nothing is retried. Once every statement of a write has run and its rows have scanned, the write commits (or releases its savepoint) whatever the context does since, and reports success: a write's error never hides an applied one, so a retry never applies it twice. Each settling statement — `COMMIT`, `ROLLBACK`, `RELEASE SAVEPOINT`, `ROLLBACK TO SAVEPOINT` — runs under the context's values without its cancellation, bounded by the settle timeout.

**Dependencies**
- *Imports*: `quarry`, `quarry/filter`, `quarry/quarryprovider`, `quarry/internal/backend`, `quarry/internal/sqlexec`, `quarry/internal/dialect`, `quarry/internal/pgxconn` (the pgx transport it shares with `quarrycrdb`), `github.com/jackc/pgx/v5`
- *Imported by*: applications serving quarry resources on PostgreSQL, through `Open`, `Choice` or `New`
- *Module boundary*: the PostgreSQL provider, released with quarry at one version ([versions](#versions)); quarry's own module requires no driver

## Configuration

`Config` is what `Open` opens, loaded through [`github.com/ashtonian/pkg/config`](../../config/README.md) (its `koanf` names and defaults) or built in code. `Open` checks every setting whichever way it was built, and refuses one out of range naming it; its errors never quote a DSN. The pool settings, `max_conns` to `connect_timeout`, are fields of an embedded struct both pgx providers share: configuration reads them as keys of `Config` itself, as below, and code sets them by assignment (`cfg.MaxConns = 20`), since a composite literal outside quarry cannot name the embedded type. The reader's, under `reader`, are its DSN and the same pool settings, its own: configuration defaults them as the pool's, and code built without configuration sets each (`cfg.Reader.DSN`, `cfg.Reader.MaxConns`, …), or `Open` refuses the first it finds out of range.

| Setting | Type | Default | Description |
|---|---|---|---|
| `dsn` | string (sensitive) | none | A `postgres://` or `postgresql://` URL or a keyword/value string, without `pool_*` parameters, which the pool settings set. It has no default and no `validate` tag, so an application that links this provider beside another loads its settings without one while configuration chooses the other; `Open` refuses it empty. Redacted in every config printout |
| `settle_timeout` | duration | `10s` (`quarry.DefaultSettleTimeout`) | Bounds each statement that settles a write, and the `ROLLBACK` of a one-snapshot list that failed; `SettleTimeout`, below. Must be positive |
| `catalog_timeout` | duration | `5s` (`quarry.DefaultCatalogTimeout`) | Bounds each read of the catalog that checks the resources' declared column types or reads the lookup tables `Check` names, its wait for a connection included; `CatalogTimeout`, below. Must be positive |
| `skip_catalog_check` | bool | `false` | Read no constraint from the catalog, for a role that may not read `pg_index`, `pg_class` or `pg_constraint`: no declared unique constraint or has-many's `OnDelete` is checked; `SkipCatalogCheck`, below |
| `collation` | string | `pg_c_utf8` | `Collation`, below: `pg_c_utf8` (PostgreSQL 17+) or `C` (PostgreSQL 14 to 16) |
| `containment_max_values` | int | `0` | `ContainmentMaxValues`, below |
| `max_conns` | int | `10` | Most connections the pool opens; at least 1 |
| `min_conns` | int | `0` | Connections the pool keeps open while idle; 0 to `max_conns` |
| `max_conn_lifetime` | duration | `1h` | Age at which the pool closes a connection once it is released; positive |
| `max_conn_lifetime_jitter` | duration | `5m` | Most time past `max_conn_lifetime` the pool adds at random to each connection's age limit, in whole seconds, so connections opened together, as after a restart or failover, do not all close and reconnect at once; `0` adds none. Not negative |
| `max_conn_idle_time` | duration | `30m` | Idle time after which the pool closes a connection; positive |
| `health_check_period` | duration | `1m` | How often the pool checks idle connections and closes expired ones; positive |
| `connect_timeout` | duration | `5s` | Bound on opening one connection, TLS and authentication included; positive |
| `reader.dsn` | string (sensitive) | none | A read replica's DSN, or a pooler's that routes to one, read as `dsn` is: the [reader](#read-replicas) `Open` opens beside the pool, which lists, facets and gets outside a transaction read on. Empty opens none, and every read runs on the pool. Redacted in every config printout |
| `reader.max_conns` | int | `10` | Most connections the reader's pool opens; at least 1 |
| `reader.min_conns` | int | `0` | Connections the reader's pool keeps open while idle; 0 to `reader.max_conns` |
| `reader.max_conn_lifetime` | duration | `1h` | As `max_conn_lifetime`, for the reader's pool |
| `reader.max_conn_lifetime_jitter` | duration | `5m` | As `max_conn_lifetime_jitter`, for the reader's pool |
| `reader.max_conn_idle_time` | duration | `30m` | As `max_conn_idle_time`, for the reader's pool |
| `reader.health_check_period` | duration | `1m` | As `health_check_period`, for the reader's pool |
| `reader.connect_timeout` | duration | `5s` | As `connect_timeout`, for the reader's pool |

`New` takes these options:

| Option | Type | Default | Description |
|---|---|---|---|
| `Collation(c)` | `filter.PostgresCollation` | `filter.CollationPgCUTF8` | The code-point collation string sorts, keyset seeks and string ranges compile under: `pg_c_utf8` (PostgreSQL 17+) or `filter.CollationC` (`"C"`, PostgreSQL 14–16). `New` checks that the database compares strings under it. Index the sorted text columns with the same collation. |
| `ContainmentMaxValues(n)` | int | `0` (`filter.DefaultContainmentMaxValues`, 256) | The largest `$in` set a jsonb path compares by containment, which `GIN (doc jsonb_path_ops)` serves; a negative value compares none so. |
| `SettleTimeout(d)` | `time.Duration` | `10s` (`quarry.DefaultSettleTimeout`) | Bounds each statement that settles a write (`COMMIT`, `ROLLBACK`, `RELEASE SAVEPOINT`, `ROLLBACK TO SAVEPOINT`), and the `ROLLBACK` of a one-snapshot list (`quarry.OneSnapshot`) that failed with its transaction still open, each of which runs past the caller's cancellation. A `COMMIT` still in flight when it runs out is `quarry.ErrCommitUnknown`; a list whose `ROLLBACK` runs out leaves its connection in the transaction, and the pool discards it. Must be positive. |
| `CatalogTimeout(d)` | `time.Duration` | `5s` (`quarry.DefaultCatalogTimeout`) | Bounds each read of the catalog (`pg_attribute`, `pg_type`, `pg_enum`; `pg_index`, `pg_class`) that checks what the resources declare of their columns and unique constraints, `quarry.Provider.Check`'s or a resource's first request's, or reads the lookup tables `Check` names ([the catalog check](../docs/operations.md#the-catalog-check)). It is the read's only bound, the wait for a pool connection inside it: one read answers every request waiting on it, so a caller whose context ends returns that error while the read goes on for the others. A read it ends is not cached: the next `Check` or request reads again. Must be positive. |
| `SkipCatalogCheck()` | — | the check reads the unique indexes and foreign keys | Reads no constraint from the catalog (the `constraints` statement is not sent), for a role that may not read the schema's indexes. The check still reads the columns and judges the enums, but judges no declared unique constraint (`quarry.Unique`), so one the migrations do not hold goes unnoticed until a write violates the index the database does hold, nor any has-many's `OnDelete` against the foreign keys; and a violation of the key is not told from one of another unique index: its `*quarry.ConstraintError` has `Key` unset and the database's name of the key's constraint. A violation of a declared constraint is still named by it. |
| `Observer(o)` | `quarry.Observer` | none: nothing is reported | Reports each stage the provider runs to `o`: every wait for a pool connection (`acquire`), every statement of a resource's requests and every one that begins or settles their transaction or savepoint, and each read of the catalog (`catalog` and `constraints`, of operation `check`) ([observing stages](../docs/operations.md#observing-stages)). The `COMMIT` and `ROLLBACK` of a transaction the application began and wrapped (`Tx`) are the application's and are not reported; the requests run in it are. `o`'s methods must not panic; a typed nil pointer is an observer whose methods are called. |
| `Reader(pool)` | `*pgxpool.Pool` | none: every read runs on `New`'s pool | Runs the reads outside a transaction on `pool`, a read replica's or a pooler's that routes to one ([read replicas](#read-replicas)). `New` checks its server and collation as its own, and refuses a nil pool and its own before any statement. `pool` stays the application's to close. |

`Open` and `Choice` take the same options after `Config`, applied after the collation, containment bound, settle timeout and catalog timeout `Config` sets, and the reader `reader.dsn` opens.

With `New`, the pool, its limits and its connections' settings (`MaxConns`, `MaxConnLifetime`, `MaxConnIdleTime`, `ConnConfig.ConnectTimeout`, `DefaultQueryExecMode`) belong to the application's `pgxpool.Config`; `Open` sets the limits from `Config` and leaves the rest at pgx's defaults and the DSN's.

## Execution modes

Every argument that carries a field's value binds as a `string`: its canonical text, or for a set or an array one array literal of its elements' canonical text, written as PostgreSQL writes an array (`{a,"b c","d\"e"}`: an element quoted where it is empty, spells NULL or holds a delimiter, a brace, a quote, a backslash or white space), typed by the column it is compared with or written to, or by the cast the statement gives it where no column types it (`::jsonb` for a document, `::numeric` for a decimal path or a range facet's bound, `::double precision` for a geo coordinate). pgx sends a string in the text format, which every type reads, without trying the binary format first: a `[]string` bound to an array of another type (`bigint[]`, `uuid[]`) it would encode in binary, fail, and format the whole slice into the error it discards before sending the text. Under the simple protocol the literal is written into the statement untyped, so an update's change predicate (`SkipUnchanged`) compares a text array column's text with the literal's own, which is the column's when it holds those elements. So every pgx `QueryExecMode` runs them, and the column's own input reads each value as `$eq` and a write bind it in every mode: a date or an integer a text column holds is found and written as its text, a float as the shortest text that reads back as the same float64, NaN and the infinities as `float8` spells them, and a timestamp at the microsecond PostgreSQL rounds its text to. `TestEveryExecMode` runs a list walk and an update in each, `TestListPartial_WalksInEveryExecMode` a list under a field mask, and `TestTypedValues_EveryExecMode` an update writing a column of each type, a date into a text column among them, which `$eq` and `$in` then find as they find an integer a text column holds, and a walk over a float key whose cursors carry NaN and the infinities, every statement sent again through database/sql. A set (`$in`, `$nin`, a lookup's `WhereIn`) and a key set of one column bind their members' canonical text as one array, which `= ANY` types as the column's array. A key set of several columns, an include's or an expansion's owners and a pair table's insert without a target table bind each key column as one array typed as the column (`COALESCE($n, ARRAY[(NULL::<table>).<column>])`), an enum's, a domain's or citext's array among them, which pgx holds no codec for and sends as text: each key binds as its canonical text, which the column reads. `TestKeyTypes_EveryExecMode` runs each relation kind's include and expansion, pair writes with and without a target table, and an update by keys of two columns writing their pairs, which a list includes, over uuid, uuid NOT NULL domain, citext, varchar and int2 keys in each mode, the pair writes and an update by one key over enum keys, which a list or an include refuses to order (see Troubleshooting), and every statement it sent again through database/sql (pgx's `stdlib`). A list under a field mask (`ListPartial`) selects the columns that mask needs, so each set of masked columns is a statement text of its own: under the two caching modes each is one more prepared statement or description in the connection's cache, which pgx bounds by `StatementCacheCapacity` and `DescriptionCacheCapacity` (512 by default), evicting the least recently used.

| `ConnConfig.DefaultQueryExecMode` | Use |
|---|---|
| `QueryExecModeCacheStatement` (default) | Recommended: prepared once per connection, binary protocol |
| `QueryExecModeCacheDescribe` | Behind PgBouncer in transaction mode with statement caching off |
| `QueryExecModeDescribeExec` | No cache; one extra round trip per statement |
| `QueryExecModeExec`, `QueryExecModeSimpleProtocol` | Poolers or proxies that cannot prepare; text encoding |

What each path needs of the connection, and so of a pooler between the provider and the server:

| Path | Runs as | Needs | PgBouncer statement mode |
|---|---|---|---|
| `List`, `ListPartial`, `Facets`, `QueryStatement` | One batch, or two for a list with includes; no transaction | Nothing: each statement reads its own snapshot | Runs |
| `List` with `quarry.OneSnapshot()` | `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` leading the first batch, `COMMIT` ending the last | One server connection for the transaction | Refused before anything is sent (`quarry.ErrUnsupported`) |
| `Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore` | `BEGIN`, its batches, `COMMIT` | One server connection for the transaction: an update's `Current` and a delete's `lock` hold every target through the later sends, which keeps an update's changed and unchanged split exact | Refused at `begin` |

Use a direct connection or a pooler in transaction (or session) mode for the second and third rows; PgBouncer in transaction mode runs all three in every execution mode, prepared statements included. PgBouncer in statement mode holds a server connection only until the end of a batch, so neither path can run behind it, and nothing is written:

- A write's `BEGIN` is refused by PgBouncer, which closes the client connection (`quarry: devices: begin: FATAL: transaction blocks not allowed in statement pooling mode (SQLSTATE 08P01)`); the pool discards it.
- A one-snapshot list is refused by the provider before it sends anything, whether it would take one batch or two: `quarry: devices: the postgres provider does not support one snapshot (quarry.OneSnapshot) behind PgBouncer in statement pooling mode`, which `errors.Is` matches to `quarry.ErrUnsupported`. It reads the mode PgBouncer 1.26 and later report to each connection at login (`pgbouncer.pool_mode`), so it detects statement mode only on 1.26 and later. An older PgBouncer reports none: a list of one batch, which holds its `BEGIN` and `COMMIT`, then runs in one snapshot, and one with includes is refused by PgBouncer at its first batch's `BEGIN`, as an update is (`quarry: devices: begin: FATAL: transaction blocks not allowed in statement pooling mode (SQLSTATE 08P01)`, measured on PgBouncer 1.25.1 in every execution mode), and the pool discards the connection.

`TestPgBouncer_TransactionModeRunsEveryPath` and `TestPgBouncer_StatementModeRefusesTransactions` run these against PgBouncer 1.26.1 in each mode (`QUARRY_PGBOUNCER_TRANSACTION_DSN`, `QUARRY_PGBOUNCER_STATEMENT_DSN`; [build, run and test](#build-run-and-test)). `TestUpdate_CurrentLocksHoldAcrossItsSends` holds the update's requirement: while a guarded update's membership changes wait, the target its owner statement left unchanged is still locked by `Current`.

`pgx.NamedArgs` rewrites whole statements and cannot compose with the plans' positional placeholders; it is not used.

## Read replicas

A provider opened with a reader (`Reader`, or `reader.dsn` through `Open`) runs every read outside a transaction on the reader's pool: `List`, `ListPartial`, `Facets`, `Get`, `GetPartial` and `GetMany`, their includes and expansions, and a one-snapshot list's `REPEATABLE READ READ ONLY` transaction (`quarry.OneSnapshot`), which a hot standby serves. Everything else runs on the pool `New` was given: every write, every request in a transaction the resource runs in (`In`, `Provider.Transact`), the application's own statements (`QueryStatement`), the catalog check, and a read that asks for the writer with `quarry.Primary()`. A write is therefore never sent to the reader, whose sessions may refuse every write (`default_transaction_read_only`), as a standby's do.

A replica applies the primary's commits after they return, so a read on it may miss a write committed a moment before, the caller's own included. Read what must follow a write with `quarry.Primary()` (`devices.Get(ctx, req, key, scope, quarry.Primary())`), or in the write's transaction. The reader's lag is the replica's (`pg_stat_replication.replay_lag` on the primary); quarry neither measures nor bounds it.

A long read on a hot standby can be cancelled by the replay of a change its snapshot still needs: `canceling statement due to conflict with recovery` (SQLSTATE `40001`, which the error carries as `quarry.ErrSerialization`). Turn on `hot_standby_feedback` on the standby, or raise `max_standby_streaming_delay`, or read that request with `quarry.Primary()`. Every stage run on the reader reports `quarry.Stage.Reader`, its `acquire` included, so the reader's pool saturation and failures are told apart from the writer's ([observing stages](../docs/operations.md#observing-stages)). `TestCorpus/Reader_ServesReadsOutsideATransaction` holds the split on a reader whose sessions refuse every write; `TestOpen_OpensTheReadersPool`, `Open`'s pools and their limits.

## JSON storage

Declared JSON columns and inferred PostgreSQL JSON/JSONB results decode as typed Go values: a stored JSON string becomes a Go string, and JSON-encoded bytes become the decoded byte slice. Native text, bytea and array columns retain pgx's normal codecs.

SQL NULL leaves the destination field zero. A present JSON document decodes into its field once the row's scan has returned, with custom JSON decoders called once, and its canonical map keys and recognized struct-member names are checked; pgx hands the column's bytes over without copying them first (`pgtype.BytesScanner`), and the scan holds them in a buffer it reuses from row to row. Lossy spellings such as `{"01":1}` into `map[int]int` are rejected. Custom JSON subtrees, interfaces and `json.RawMessage` retain their documented opaque representation.

A present JSON `null` cannot be represented by a nil map, slice, pointer or interface without losing its distinction from SQL NULL; use `json.RawMessage` to retain that document. A row whose document fails to decode or its key check is not returned: the read fails with an error naming the column. Lists, empty-patch reads and update results use the same decoding boundary.

## Search

A resource searches its `quarry:"search"` fields by substring unless it is built with `quarry.SearchLanguage` ([search and facets](../docs/queries.md#search-and-facets)).

- **Substring**, the default: each field compiles as `$ilike` compiles, `"products"."name" ILIKE $2 ESCAPE '\'` with the query escaped between `%` signs, the fields ORed. `ILIKE` lower-cases by the column's collation, the database's default unless the column declares one. Under `en_US.utf8` and `pg_c_utf8` it finds what every other provider finds; under `"C"` it folds ASCII letters alone, so `éclair` misses `Éclair`, and under an ICU collation by Unicode's full mapping ([search folds](../docs/capabilities.md#search-folds)). A trigram index on each searched field serves it, the fields' indexes combined for the OR (`BitmapOr` in the plan):

  ```sql
  CREATE EXTENSION IF NOT EXISTS pg_trgm;
  CREATE INDEX products_name_trgm ON products USING gin (name gin_trgm_ops);
  ```

  Without one, a search reads every row its filter leaves.
- **Stemmed full text**, `quarry.SearchLanguage("english")`: `to_tsvector('english', coalesce("products"."name", '') || ' ' || coalesce("products"."description", '')) @@ plainto_tsquery('english', $2)`, the fields in the order the struct declares them. One GIN index on that expression serves it, written as the statement writes it, with the configuration and the fields in that order:

  ```sql
  CREATE INDEX products_search ON products USING gin (to_tsvector('english', coalesce(name, '') || ' ' || coalesce(description, '')));
  ```

## Estimated totals

`include_total=estimated` ([totals](../docs/queries.md#totals)) sends `EXPLAIN (FORMAT JSON) SELECT 1 FROM <table> WHERE …`, the count's `WHERE` with its bound values, in the page's batch, in the count's place, and reads the top plan node's `Plan Rows`. An estimate at or above the resource's `EstimateThreshold` (10,000 by default) is the page's `total_count`, flagged `total_count_estimated`; below it the count runs in the next batch, beside the includes when the list has any, and the total is exact. `EXPLAIN` plans the statement without running it, so the estimate costs one planning, whatever the table holds. It runs wherever the count does: in every execution mode and behind PgBouncer in either pooling mode (`TestEveryExecMode`, `TestPgBouncer_StatementModeRefusesTransactions`), and, reading nothing, on a reader.

The planner estimates from the table's statistics, which `ANALYZE` gathers and autovacuum refreshes once enough of the table has changed (`autovacuum_analyze_scale_factor`, 10% of its rows by default).

- *After a bulk load*, run `ANALYZE <table>`: until then the estimate can be far off, and a table never analyzed is estimated from its size on disk alone.
- *A stale estimate* is an estimated total that drifts from `SELECT COUNT(*)` over the same filter by more than the share of rows changed since the last analyze. Check `pg_stat_user_tables` (`last_analyze`, `last_autoanalyze`, `n_mod_since_analyze`) for the table, and analyze it, or lower its `autovacuum_analyze_scale_factor`, if it changes faster than autovacuum keeps up.
- *Correlated conditions* (`category` and `brand`, where one implies the other) multiply their selectivities and underestimate; `CREATE STATISTICS … (dependencies) ON category, brand FROM products` and an `ANALYZE` correct that. A condition the planner has no statistics for (a JSON path, a function of a column, a relation's `EXISTS`) takes a default selectivity, so its estimate tells the order of magnitude at best.

The estimate is never a count: show it as one ("about 1.2M"), and ask for `exact` where a client compares totals.

## Consistency

The page, count (or estimate) and facet statements run in one batch, the includes and expansions in a second once the page's keys are known. On a pool each statement sees its own snapshot, so a write that commits between them can make the total, a facet, an include or an expansion disagree with the page; an expansion's keys and rows are one statement and agree with each other. `devices.List(ctx, req, scope, quarry.OneSnapshot())` reads every part from one snapshot: on the pool, in a `REPEATABLE READ READ ONLY` transaction whose `BEGIN` leads the first batch and whose `COMMIT` ends the last, so it costs no extra round trip (an empty page that asks for includes sends the `COMMIT` alone); the connection is held from the first batch to the last. A list whose batch fails — the first, the last or the only one — rolls its transaction back under the settle timeout before the connection returns to the pool; a connection whose rollback goes unconfirmed is discarded by the pool, which ends the transaction with the server's backend. A cancelled list ends its transaction either way pgx handles a cancellation: under pgx's default the connection closes, and the pool discards it; under `pgconn.CancelRequestContextWatcherHandler` the server cancels the statement (`57014`, which the error carries rather than `context.Canceled`), and the transaction is rolled back and the connection kept. In a transaction the resource runs in (`In`), it reads there when the transaction is `REPEATABLE READ` or `SERIALIZABLE`, whose snapshot is the transaction's own; at `READ COMMITTED`, which `Provider.Begin` and pgx's `Begin` give, it is refused with `quarry.ErrSnapshotIsolation` (`quarry: devices: snapshot: the transaction takes a snapshot per statement, not one for the list (READ COMMITTED)`) before any row is returned, and the transaction stays usable. The isolation check (`SELECT current_setting('transaction_isolation')`) leads the list's first batch. `TestList_OneSnapshot` holds it: a writer that deletes a row and adds a label between the list's total and its facets changes the facets and the includes without the option, and nothing with it.

`Update` returns a `quarry.UpdateResult`: `Changed`, the target rows whose columns the update wrote, stamped and counted; `Unchanged`, the target rows it left — every row of a plan that assigns no column (an empty patch reads its targets, a relation-only patch locks them) and, under `SkipUnchanged`, the rows the patch already described; and `RelationRows`, the junction rows its membership changes deleted and inserted, zero when none changed. Emit a per-row event for `Changed` and a membership event when `RelationRows` is not zero. No row in either slice means not found.

Every write runs in a transaction of its own on a pool or connection — `BEGIN`, its batches, then `COMMIT` once every returned row has scanned, so an update of columns alone is three round trips — and under a savepoint (`quarrypgx_update`) in a transaction the resource runs in (`In`), so that transaction can still roll it back. It changes the relation memberships of the rows the owner statement returned only (changed, then unchanged), never the requested keys. For a resource with [computed columns](../docs/queries.md#computed-columns) it then reads those rows again, in the batch that changes the memberships and after the changes, so a column over a relation's pairs returns them as the update left them rather than as the owner statement read them; the changed and the unchanged rows are read again apart, so each keeps its side of the split.

A [`SkipUnchanged`](../docs/patches.md#skipping-unchanged-rows) plan sends `plan.Current` and then the guarded `UPDATE` in one batch of the update's transaction: `Current` locks every target first, the update writes only the rows it changes, and the rows `Current` read and the update did not return are exactly `Unchanged`.

`UpdateBatch` runs in one transaction (a savepoint in a transaction the resource runs in): every chunk's `Current` in one batch, locking its targets in key order, each checked against its keys; then every `Owner` in a second batch. `Changed` are the rows the owners wrote, chunk by chunk; `Unchanged` the locked rows a `SkipUnchanged` owner left.

What runs, in what order, and what the result holds is the SQL executor's (`quarry/internal/sqlexec`), shared with [`quarrysql`](../quarrysql/README.md); the resource composes each request and scans the rows it gets back. What is pgx's — the batches the statements are pipelined in, the rows' JSON column types, the transaction or savepoint and how each is settled, and which failures are `quarry.ErrSerialization` or `quarry.ErrCommitUnknown` — is [`quarry/internal/pgxconn`](../internal/pgxconn/README.md), shared with [`quarrycrdb`](../quarrycrdb/README.md). This package holds PostgreSQL's dialect and settings, and the server and collation checks.

## Versions

quarry and its provider modules release together, at one version: require `quarry` and `quarry/quarrypgx` at the same one, as `go get` of both `@latest` does, and as each release of this module requires its own release of quarry. The provider runs on quarry's internal contract, which no other module implements and which changes between releases, so a build that pairs this module with another release of quarry fails to compile at this module's `contract.go`, naming this module's release and then quarry's as `[major][minor][patch]` arrays:

```text
quarrypgx/contract.go:21:84: cannot use [releaseMajor][releaseMinor][releasePatch]struct{}{} (value of type [0][18][0]struct{}) as [0][19][0]struct{} value in variable declaration
```

Here quarrypgx 0.18.0 meets quarry 0.19.0: move both to one release. Dependabot updates them as one group.

## Operations

- *Health*: `Database.Ping` for readiness, which pings the reader's pool too when one is open (`quarrypgx: pinging the reader: …`): a reader that is down fails every read outside a transaction while writes succeed. The pools' health checks close expired connections every `health_check_period` and `reader.health_check_period`.
- *Shutdown*: close the `Database` (or the application's pools) after the HTTP server has drained; its `Close` closes the reader's pool too, each blocking until every connection in use is released.
- *Timeouts*: every statement of a list, and of a write up to its settle, takes the caller's context, as does `Begin`'s wait for a pool's connection; give the request a deadline. The settle runs past the caller's cancellation, each statement bounded by `SettleTimeout` (default `10s`). Pool limits and lifetimes are `Config`'s, or with `New` the application's `pgxpool.Config`'s.
- *Cancellation*: a call whose context is cancelled, or whose deadline passes, mid-statement returns an error that `errors.Is` matches to `context.Canceled` or `context.DeadlineExceeded`. Under pgx's default context handling the connection is closed and its statement cancelled on the server, so an update's transaction rolls back and writes none of its rows or memberships; the pool opens a new connection for the next call.
- *Concurrent updates*: updates of one owner's relations serialize on the owner's row lock, taken by the owner statement before any membership change, so two replacements of one owner's set leave exactly one of them. Every update of a target that can hold several rows (`ByIDs`, `ByKeys`, `ByFilter`) locks them in key order before it writes one: `Current` when the plan has one, else `Lock` ahead of a plain `UPDATE`, which would otherwise lock rows in the order its plan reads them; a relation-only patch's owner; and every batch's `Current`. Two updates over overlapping rows therefore cannot deadlock on each other, whatever order they name the keys in or their plans read the rows in. A `40P01` that remains involves another writer of those rows that locks in its own order; PostgreSQL aborts one, and it is safe to retry.
- *Observability*: the package emits no metrics or logs of its own. `Observer` reports each statement as a stage under its name and relation, whose `Statement()` is the name its failure carries, with its parameters' types, the rows it read or changed and its error ([observing stages](../docs/operations.md#observing-stages)). The stages of a batch of several statements start as it is sent and end as each result is read, and its statements run under the request's context; a batch of one statement, and a `BEGIN`, `COMMIT` or `ROLLBACK` sent alone, run under their stage's, so a span the observer starts there is the parent of the tracer's. A statement whose result was never read, because another statement of its batch failed or pgx refused the batch before sending it, ends with `quarry.ErrStageNotRun`; a refused batch fails at the statement whose SQL pgx's refusal names (`pgx.ErrPreprocessingBatch.SQL()`). The pool's wait for a connection is the `acquire` stage, and in no other: one for each batch a request sends outside a transaction, and one for the life of an update, a one-snapshot list or a `Provider.Begin` transaction, so pool saturation shows there. A `COMMIT` whose outcome is unknown ends its stage with `quarry.ErrCommitUnknown`, as the caller's error wraps it. The `COMMIT` and `ROLLBACK` of the application's own transaction (`Tx`) are not reported. For the wire, instrument the pool with a pgx `QueryTracer` / `BatchTracer` (for example an OpenTelemetry tracer on `ConnConfig.Tracer`); each list is one or two batches (a one-snapshot list's `BEGIN` and `COMMIT`, or in a transaction its isolation check, ride in them), each update a transaction of one batch, or two; the batch of a `SkipUnchanged` plan, and of a plain update of a target that can hold several rows (`Lock`, then the `UPDATE`), holds two statements; a batch plan is two batches in a transaction.
- *Troubleshooting*: `quarrypgx: dsn: a sqlite connection string` or `quarrypgx: dsn: a cockroachdb connection string; open CockroachDB with quarrycrdb` names a DSN of another database, and `quarrypgx: the server is CockroachDB, not PostgreSQL; open it with quarrycrdb` a `postgres://` DSN that reaches a CockroachDB cluster: configure [`quarrycrdb`](../quarrycrdb/README.md) for it; `quarrypgx: dsn: not a PostgreSQL connection string pgx reads` is a malformed one (a port that is no number, an unclosed quote), which the error does not quote: check it by hand. `quarrypgx: dsn: pool_max_conns: the pool is set by …`: remove the parameter and use the setting. `quarrypgx: collation pg_c_utf8: …`: set `collation` to `C` on PostgreSQL 14 to 16, or upgrade to 17; a database whose encoding is not UTF8 lacks `pg_c_utf8` on any release. `quarrypgx: reading the server's version: failed to connect to …`: the server is unreachable within `connect_timeout`, or refused the credentials; `quarrypgx: reader: …` is the same of the reader's server (`reader.dsn`, `reader.connect_timeout`), and `quarrypgx: reader: the server is CockroachDB, …` a reader DSN that reaches a CockroachDB cluster. `quarrypgx: reader.dsn: …` and `quarrypgx: reader.max_conns: …` name the reader's settings as the pool's are named. A read that misses a write the caller just made is a replica behind the primary: read it with `quarry.Primary()` ([read replicas](#read-replicas)). A `quarry.ErrCommitUnknown` means the `COMMIT` went unanswered: look for a dropped connection, a server restart or failover, or a commit slower than the settle timeout (synchronous replication waiting on a standby); the update may have been applied, so read before retrying. A `quarry.ErrProviderMismatch` means a resource was given a transaction another provider began or of another kind (`In`), or related to a target built on another provider; build every resource of the database on its one provider. A `*quarry.StatementError`'s `Table` and `Statement` say which statement failed; log them as attributes. A `quarry.ErrUpdateBatchTargets` means a batch named a key that is missing, deleted, another tenant's, outside the policy or at another revision; nothing was written. A `55P03` or a lock wait on an update is another transaction holding the target rows (`Current`, `Lock` and relation-only owners lock them); keep those transactions short. `no such savepoint` / `25P01` on `quarrypgx_update`: the transaction the resource runs in ended under the update (a `COMMIT` or `ROLLBACK` from another goroutine on the same transaction). A `42703` (undefined column) means the table and the columns `T`'s fields compile to (the column tag, else the column convention over the JSON name) disagree. A `42804` `collations are not supported by type <name>` is a string field or key held in an enum column where quarry orders strings by code point (`COLLATE pg_c_utf8`, or `"C"`): a sort, a range comparison, a keyset, an include's owners or targets, the key order an update of several rows locks in. Equality, `$in` and writes take an enum's labels; to order them, hold them in a text column with a `CHECK`, or a domain over text. A list whose total, facets or includes disagree with its page under load is the per-statement snapshot; list with `quarry.OneSnapshot()`. A `quarry.ErrSnapshotIsolation` is that list in a `READ COMMITTED` transaction: run it outside the transaction, or begin the transaction `REPEATABLE READ`. `transaction blocks not allowed in statement pooling mode` at `begin` is a transaction behind PgBouncer in statement mode: an update's, or a one-snapshot list's with includes behind a PgBouncer older than 1.26, which reports no pooling mode. Behind PgBouncer 1.26 or later the provider detects statement mode and refuses a one-snapshot list before it sends anything, with `does not support one snapshot (quarry.OneSnapshot) behind PgBouncer in statement pooling mode`. Use transaction mode or a direct connection, or list without `OneSnapshot`. A `22021` (`invalid byte sequence for encoding "UTF8"`) or `22P05` (`unsupported Unicode escape sequence`) is text holding invalid UTF-8 or U+0000 that quarry never read as request text: quarry refuses both in request values, keys and patches (`core.CheckText`), so look at the values the server supplies, such as a policy constraint, a stamp or an `AcceptParams` parameter the handler binds itself.

## Security

`Config.DSN` and `Config.Reader.DSN` are `sensitive`: config printouts, diffs and usage tables redact them, and no error `Open` returns quotes either (pgx's own parse errors, which can, are replaced). Give the reader a role that may only read: quarry never writes on it. TLS is the DSN's (`sslmode`). The tenant, authorization policy and deleted-row visibility come only from the `quarry.Scope` the server passes; the provider adds no predicates and takes none from the request. Includes read junction rows in the plan's tenant. SQL text comes from the plan, never from request strings, and every value is a bound argument.

## Build, run and test

From this module's directory (the repository's `go.work` builds it against the working tree's quarry):

```bash
go test -tags=unit ./...                                                     # without a database
QUARRY_POSTGRES_DSN=postgres://… go test -tags=integration -count=1 ./...     # TestCorpus and every pgx execution mode, against PostgreSQL
QUARRY_POSTGRES_DSN=postgres://… go test -tags=integration -run '^$' -bench BenchmarkListPartial -benchmem .   # a wide row's page, whole and under a field mask
QUARRY_POSTGRES_DSN=postgres://… QUARRY_PGBOUNCER_TRANSACTION_DSN=postgres://… QUARRY_PGBOUNCER_STATEMENT_DSN=postgres://… \
  go test -tags=integration -count=1 -run TestPgBouncer .                      # every path behind PgBouncer in each pool mode
```

`make test-quarry-unit` and `make test-quarry-integration` run them with quarry's other modules. `TestNew_RefusesACockroachDBServer` needs a CockroachDB server too (`QUARRY_COCKROACH_DSN`, `make quarry-cockroach-up`) and skips without it unless `QUARRY_REQUIRE_COCKROACH=1`; `make test-quarry-cross-server` runs it with quarrycrdb's counterpart, as CI's `quarry-example` job does with both servers up.

`make quarry-postgres-up` starts the PostGIS server the integration suite uses, and a PgBouncer in transaction and one in statement pool mode in front of it, and prints the exports of all four variables ([verification](../docs/operations.md#verification)). Each PostgreSQL test's deadline is `QUARRY_TEST_TIMEOUT`, a Go duration (default `30s`); raise it on a contended host. A PgBouncer DSN names a PgBouncer that pools `QUARRY_POSTGRES_DSN`'s server and serves every database of it under its own name (a `*` entry in `[databases]`): each PgBouncer test creates a database of its own and connects to it both directly and through the PgBouncer, replacing the DSN's database. A PgBouncer test skips while its variable is unset, unless `QUARRY_REQUIRE_PGBOUNCER=1`, which CI's `quarry-postgres` job sets.

## API Reference

- `Open(ctx, cfg Config, opts ...Option) (*Database, error)` — checks `cfg`, opens a pool on `cfg.DSN` with its limits, one on `cfg.Reader.DSN` with its own when it is set, and the provider on them (`New` and `Reader`, configured by `cfg` and then `opts`) under `ctx`; a failure closes the pools.
- `Database` — `Provider()` (the provider to build resources on), `Pool()` (the `*pgxpool.Pool`, for the application's schema, its own statements and a transaction it shares with quarry), `Reader()` (the reader's pool, nil without one), `Ping(ctx)` (a readiness probe of both), `Close()`: the pgx transport's, the same on `quarrycrdb.Database`.
- `Choice(cfg Config, opts ...Option) quarryprovider.Choice` — this provider by its name, opened from `cfg` and `opts` (`Open`), for `quarryprovider.Open` to choose among the providers a binary links.
- `New(ctx, pool *pgxpool.Pool, opts ...Option) (*quarry.Provider, error)` — the PostgreSQL provider over pool, which stays the application's to close.
- `Tx(tx pgx.Tx) *quarry.Tx` — the application's own transaction on the provider's pool, for `Resource.In`; commit or roll back tx itself, or through the returned `Tx`.
- `Option`: `Collation`, `ContainmentMaxValues`, `SettleTimeout`, `CatalogTimeout`, `SkipCatalogCheck`, `Observer`, `Reader` (the table above).
- `Name` — `"postgres"`, the provider's `quarry.Provider.Name` and its name in configuration.

## Key Files

| File | Responsibility |
|------|----------------|
| `go.mod`, `contract.go` | The module, which requires quarry at its own release, and the compile-time check that the quarry it builds against is that release ([versions](#versions)) |
| `open.go` | `Config`, `Open` and its checks, the pools' configuration, the reader's included, `Database`, `Choice` |
| `quarrypgx.go` | `New` and its server and collation checks, the reader's (`Reader`), `Option`s, `Tx`, over the pgx transport ([`internal/pgxconn`](../internal/pgxconn/README.md)) |
| `export_test.go` | `NewBackend`: the provider's `backend.Provider`, which the corpus drives below the root package |
| `imports_test.go` | No HTTP stack linked (`net/http`) |
| `corpus_integration_test.go` | `TestCorpus`: quarry's database corpus (`internal/corpus`) on PostgreSQL, as `quarrysql`'s runs it on SQLite |
| `workload_integration_test.go` | `TestWorkload` and `BenchmarkWorkload`: the corpus's database workload on PostgreSQL, its plans, custom and from the plan cache, and its requests' allocations held to their budgets ([database workload](../docs/operations.md#database-workload)) |
| `new_test.go` | What `New` refuses before any statement, a nil reader and one on its own pool included |
| `open_test.go`, `open_integration_test.go` | `Config`'s defaults against the provider's, every refusal of `Open` naming its setting, the reader's included, `Choice`; a pool `Open` opens on the test server with the configured limits, running a resource, and the reader's pool beside it, with its own limits, read-only, pinged and closed with it; `New` and `Open` refusing a CockroachDB server as the writer or the reader (`make test-quarry-cross-server`) |
| `internal/pgtest` | The test servers' fresh schemas (`QUARRY_POSTGRES_DSN`, `QUARRY_POSTGIS_DSN`, `QUARRY_REQUIRE_PG`, `QUARRY_TEST_TIMEOUT`); a fresh database reached directly and through PgBouncer (`PgBouncer`: `QUARRY_PGBOUNCER_TRANSACTION_DSN`, `QUARRY_PGBOUNCER_STATEMENT_DSN`, `QUARRY_REQUIRE_PGBOUNCER`) |
| `pgbouncer_integration_test.go` | Every path in every execution mode behind PgBouncer in transaction mode; in statement mode plain lists served, a one-snapshot list refused up front and an update refused at its `BEGIN` with nothing written |
| `plans_integration_test.go` | The plans PostgreSQL gives the set renderings the builder chooses, custom and generic: a GIN index or the column's index serves them |
| `partial_integration_test.go` | A list under a field mask (`ListPartial`) selecting only the mask's columns and the page's own, read off a pgx tracer, in every exec mode, and its partial items |
| `bench_integration_test.go` | `BenchmarkListPartial`: a 100-row page of wide rows through `List` and `ListPartial`, whole and under a two-field mask, encoded ([field mask](../docs/queries.md#field-mask)); `BenchmarkListExpand`: a page of owners with their children as keys, as a second list, and expanded, whole and under a mask; `BenchmarkStages`: a list and an update on a provider without an observer and on one observed by a counter, the cost of reporting stages; `BenchmarkUpdateBatchTyped`: a batch of 100 merge patches over bigint, double precision, numeric, timestamptz, date, uuid and boolean columns, the cost of binding each value as its text |
| `include_integration_test.go` | An include of a native UUID key reads it back as its canonical text |
| `key_types_integration_test.go` | Keys of uuid, a uuid NOT NULL domain, enum, citext, varchar and int2 columns in every exec mode: each relation kind's include and expansion, pair writes beside a NOT NULL domain column left to its default, an update by keys of two columns writing and including their pairs, and every statement sent replayed through database/sql |
| `typed_values_integration_test.go` | Values of bigint, double precision, numeric, timestamptz, date, uuid and boolean columns, and a date and an integer text columns hold, in every exec mode: an update writing each, `$eq` and `$in` finding each, a walk over a float key holding NaN and the infinities, and every statement sent replayed through database/sql |
| `json_integration_test.go` | Typed JSON lists/updates, nulls, projections and failure isolation in every execution mode |
| `quarrypgx_integration_test.go` | Page walks, tenancy, every exec mode, snapshots, one-snapshot lists beside a committing writer, in each isolation, after a failed first, last or only batch and after a rollback that goes unconfirmed, updates (guarded ones, on the pool and in a transaction, with relations and rereads), rollback, `Provider.Begin` and `Tx`, both collations |
| `cancel_integration_test.go` | Concurrent relation replaces of one owner; `Current`'s locks held through an update's later sends; a list and an update cancelled mid-statement, a one-snapshot list cancelled while its includes wait under either cancellation handler, and an update past its deadline in a policy subquery: the error, the rollback and the pool's next call |
| `civil_date_integration_test.go`, `column_type_integration_test.go`, `sql_text_values_integration_test.go` | Native date, network, interval and text values read back through the row contract and cursors |

## References

- [Package overview](../README.md) · [Integrations](../docs/integrations.md#postgresql) · [Transactions](../docs/integrations.md#transactions) · [Resource updates](../docs/patches.md#resource-updates)
- [pgx](https://pkg.go.dev/github.com/jackc/pgx/v5) — batches, exec modes, tracers
