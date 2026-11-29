# parse/parsecrdb

parse's CockroachDB provider, a module of its own: `github.com/ashtonian/pkg/parse/parsecrdb`, which brings `github.com/jackc/pgx/v5` into the module graph of an application that requires it, and no other driver. `Open` opens a pgx pool on a CockroachDB cluster from `Config`, with the limits its settings give, and returns the provider on it (`Database`). `New` opens a `*parse.Provider` over a `*pgxpool.Pool` the application opened itself. Every resource built on the provider (`parse.NewResource`) compiles for `filter.CockroachDialect` and runs its lists, facets, queries and updates on that pool, the statements of each step in one pgx batch. `Tx` wraps a transaction of the application's own for a resource to run in (`Resource.In`), and `FollowerRead` begins a read-only one at a snapshot a little in the past, which the replicas nearest the client serve.

The provider's API is the one every parse provider has: [`parsepgx`](../parsepgx/README.md) is PostgreSQL's, over the same pgx transport (`parse/internal/pgxconn`), and [`parseprovider`](../parseprovider/README.md) opens whichever an application's configuration names among those its binary links (`Choice`). Providers are alternatives chosen at startup: parse never moves data between them or runs one beside another. CockroachDB is the provider for horizontal scale: what it does differently from PostgreSQL, and why each difference is not a defect, is [below](#differences-from-postgresql).

## Quick Start

```sh
go get github.com/ashtonian/pkg/parse@latest github.com/ashtonian/pkg/parse/parsecrdb@latest
```

```go
db, err := parsecrdb.Open(ctx, cfg) // cfg parsecrdb.Config: its DSN, the retry bound, the pool's limits
defer db.Close()                    // after the HTTP server has drained
devices, err := parse.NewResource[Device](db.Provider(), "devices", parse.TenantColumn("tenant_id"), parse.PageSize(25, 100))
err = db.Provider().Check(ctx) // every resource built, before serving: refuses a declaration the schema contradicts

page, err := devices.List(ctx, req, parse.Scope{Tenant: tenant})  // req from parsehttp.ParseList
res, err := devices.Update(ctx, patch, parse.ByID(id), parse.Scope{Tenant: tenant}) // retried on 40001 within the bound
```

The handlers are the ones every provider serves: the [example server](../examples/server/README.md) is the complete list, facet and Merge Patch API, unchanged on this provider, whose walkthrough CI runs on CockroachDB. On a pool the application opens itself, with its own tracer or `pgxpool.Config` hooks, hand it to `New`:

```go
pool, err := pgxpool.NewWithConfig(ctx, poolConfig) // the application's pool, its limits set
p, err := parsecrdb.New(ctx, pool)                  // checks the server is CockroachDB
```

## Architecture

```mermaid
sequenceDiagram
    participant H as HTTP handler
    participant R as parse.Resource (on the provider)
    participant D as parsecrdb database (retry policy)
    participant E as SQL executor (parse/internal/sqlexec)
    participant C as pgx transport (parse/internal/pgxconn)
    participant DB as CockroachDB (pgx pool)
    H->>R: Update(ctx, patch, target, Scope), or List(…, OneSnapshot())
    R->>E: the composed update or list, with its sink
    E->>C: Transact or Snapshot
    loop until it commits, fails otherwise, or runs out of attempts
        C->>D: an attempt (pgxconn.Config.Retry), its number in each stage
        D->>C: acquire, BEGIN, the batches, COMMIT
        C->>DB: statements
        DB-->>C: rows, or 40001 (restart transaction)
        C-->>D: ErrSerialization: jittered wait, the next attempt's sink reset
    end
    R-->>H: UpdateResult[T] (Changed, Unchanged, RelationRows), or the page
```

**Entry points**
- `Open(ctx, cfg, opts...)` — a pool from `Config` and the provider on it, `opts` applied after the settings `Config` gives; `Choice(cfg, opts...)` is the same for `parseprovider.Open`.
- `New(ctx, pool, opts...)` — the provider over a pool; `ContainmentMaxValues`, `SettleTimeout`, `CatalogTimeout`, `Retries` and `Observer` configure it.
- `Provider.Check(ctx)` — the resources' declared column types against CockroachDB's catalog, as on [PostgreSQL](../parsepgx/README.md#architecture) ([the catalog check](../docs/operations.md#the-catalog-check)).
- `Tx(tx)` — the application's own `pgx.Tx` as a `*parse.Tx` for `Resource.In`.
- `FollowerRead(ctx, pool, staleness)`, `Database.FollowerRead(ctx)` — a read-only snapshot in the past as a `*parse.Tx` for `Resource.In`.
- Every call on a resource built on the provider: `List`, `Facets`, `Query`, `Update`, `UpdateBatch`, and `Provider.Begin`.

**Exit points**
- Statements over the pgx transport (`parse/internal/pgxconn`), which `parsepgx` shares: a connection taken from the pool (`Acquire`, the `acquire` stage) for each batch sent outside a transaction, and once per attempt of an update or a one-snapshot list; batches through `SendBatch`; an update's `Begin` (a transaction of its own, once per attempt) or `Exec` of a savepoint (in a transaction the resource runs in); a one-snapshot list's `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` leading its first batch and its `COMMIT` ending its last. Statement text and arguments come only from the resource's plans.
- Rows scan through the resource's row contract (`parse.RowScanner`), as on PostgreSQL ([parsepgx's exit points](../parsepgx/README.md#architecture)); a `JSONB` result column decodes through the checked JSON decoder.

**Failure modes**
- `Open`: a setting out of its range, an empty DSN, a SQLite DSN or a URL of another scheme, one pgx does not read, and one that sets the pool's limits (`pool_*`) are refused before connecting, naming the setting and never quoting the DSN: `parsecrdb: dsn: empty`, `parsecrdb: max_attempts: 0: must be at least 1`. A pool configuration pgx refuses is `parsecrdb: opening the pool: …`, which the checks before it leave for a rule a later pgx adds; pgx opens connections lazily, so an unreachable server is `New`'s. Then whatever `New` refuses, with the pool closed.
- `New`: a nil pool, a settle or catalog timeout that is not positive or a retry policy out of range is refused before any statement (`parsecrdb: retry backoff max 1ms: must be at least the backoff (1s)`); a PostgreSQL server is `parsecrdb: the server is PostgreSQL, not CockroachDB; open it with parsepgx`, a server of any other product `parsecrdb: the server is "<product>", not CockroachDB` (`version()`'s first word), and an unreachable one `parsecrdb: reading the server's version: …`.
- A resource whose schema declares a terms facet of `float32` values: `NewResource` refuses it with a `*parse.UnsupportedError` (`the cockroachdb provider does not support the facets the schema declares`), naming the field ([float32 facets](#differences-from-postgresql)).
- A declaration the schema contradicts — an enum column, or a domain over an enum, the resource declares no enum of, an enum declared of a column that is none, or other labels or another order: `Provider.Check`, or the resource's first request, refuses it with a `*parse.EnumMismatchError`, cached for the resource's life, as on [PostgreSQL](../parsepgx/README.md#architecture); a table the catalog lacks is `parse.ErrTableNotFound`, not cached.
- A statement error: a `*parse.StatementError` naming the table and the statement, with the pgx error under it (`*pgconn.PgError`), as on [PostgreSQL](../parsepgx/README.md#architecture).
- An update in a transaction of its own that CockroachDB aborts to keep transactions serializable (`40001`, at a statement or at `COMMIT`): run again from its start, up to `max_attempts` attempts; the last one's failure is `parsecrdb: 5 attempts: parse: devices: <statement>: transaction aborted to keep transactions serializable: …`, which matches `parse.ErrSerialization`. Nothing an aborted attempt wrote is kept, and the result is the committed attempt's alone. A one-snapshot list on the pool (`parse.OneSnapshot`) that CockroachDB aborts, as it may abort a read-only `SERIALIZABLE` transaction, at any of its statements or at its `COMMIT`, is run again the same way, and its page is the committed attempt's: a `SERIALIZABLE` read holds only once its `COMMIT` succeeds, so an attempt aborted there is discarded whole. One whose every attempt is aborted fails as an update does, with no page.
- A one-snapshot list in a transaction at `READ COMMITTED`, the application's or one `Provider.Begin` began on sessions that default to it: refused before any row reaches the page, `parse: devices: snapshot: the transaction takes a snapshot per statement, not one for the list (READ COMMITTED)`, which matches `parse.ErrSnapshotIsolation`; the transaction stays usable.
- An update in a transaction the resource runs in (`Tx`, `Provider.Begin`) that CockroachDB aborts: returned at once, never retried, matching `parse.ErrSerialization`. Once the transaction has read or written, CockroachDB has aborted it whole, which its savepoint cannot recover: the error joins `parse: devices: rollback to savepoint: … cannot rollback to savepoint after a transaction restart (SQLSTATE 40001)`. Roll the transaction back and run it again from its start. An update that is the transaction's first statement is the exception: the rollback to its savepoint succeeds, the error joins no refusal, and the transaction stays usable ([transactions](#transactions-and-retries)).
- A `COMMIT` whose outcome is unknown — CockroachDB's ambiguous result (`40003`), the connection lost or the settle timeout run out while it was in flight: `parse: devices: commit: commit outcome unknown: …`, which matches `parse.ErrCommitUnknown`. An update's is never retried, since the update may have been applied, even when the error matches `parse.ErrSerialization` too. A one-snapshot list's is retried as a serialization failure is: the list wrote nothing, so another attempt applies nothing twice, and only its reads went unconfirmed.
- An update or update batch in a follower read: refused before anything is sent with a `*parse.UnsupportedError` (`parse: devices: the cockroachdb provider does not support updates in a follower read`), which matches `parse.ErrUnsupported`.
- A follower read whose `BEGIN` fails, the pool unable to connect among other causes: `parsecrdb: follower read: …`. One whose snapshot is older than the table's garbage-collection threshold (`gc.ttlseconds`, 4h by default) begins, and its first statement fails with CockroachDB's `batch timestamp … must be after replica GC threshold …` (SQLSTATE `XXUUU`), a `*parse.StatementError`.
- A context done before a retry's wait: `parsecrdb: waiting to retry after attempt 2: context canceled: …`, the serialization failure under it, and a context cancelled during the wait the same; no further attempt runs.

**Dependencies**
- *Imports*: `parse`, `parse/core`, `parse/filter`, `parse/parseprovider`, `parse/internal/backend`, `parse/internal/sqlexec`, `parse/internal/dialect`, `parse/internal/pgxconn`, `github.com/jackc/pgx/v5`
- *Imported by*: applications serving parse resources on CockroachDB, through `Open`, `Choice` or `New`
- *Module boundary*: the CockroachDB provider, released with parse at one version ([versions](#versions)); parse's own module requires no driver

## Configuration

`Config` is what `Open` opens, loaded through [`github.com/ashtonian/pkg/config`](../../config/README.md) (its `koanf` names and defaults) or built in code. `Open` checks every setting whichever way it was built, and refuses one out of range naming it; its errors never quote the DSN. The pool settings, `max_conns` to `connect_timeout`, are fields of an embedded struct both pgx providers share: configuration reads them as keys of `Config` itself, as below, and code sets them by assignment (`cfg.MaxConns = 20`), since a composite literal outside parse cannot name the embedded type.

| Setting | Type | Default | Description |
|---|---|---|---|
| `dsn` | string (sensitive) | none | A `postgresql://`, `postgres://`, `cockroach://`, `cockroachdb://` or `crdb://` URL (the last three read as the `postgresql://` URL pgx reads) or a keyword/value string, without `pool_*` parameters, which the pool settings set. It has no default and no `validate` tag, so an application that links this provider beside another loads its settings without one while configuration chooses the other; `Open` refuses it empty. Redacted in every config printout |
| `settle_timeout` | duration | `10s` (`parse.DefaultSettleTimeout`) | `SettleTimeout`, below. Must be positive |
| `catalog_timeout` | duration | `5s` (`parse.DefaultCatalogTimeout`) | Bounds each read of the catalog that checks the resources' declared column types, its wait for a connection included; `CatalogTimeout`, below. Must be positive |
| `containment_max_values` | int | `0` | `ContainmentMaxValues`, below |
| `max_attempts` | int | `5` (`DefaultMaxAttempts`) | The most times an update or a one-snapshot list in a transaction of its own runs, its first attempt included: again after a serialization failure (`40001`), and a one-snapshot list after a `COMMIT` whose outcome is unknown (`40003`, or the connection lost while it was in flight) too; `1` never retries. At least 1 |
| `retry_backoff` | duration | `10ms` (`DefaultRetryBackoff`) | The bound on the random wait before a second attempt; each later bound doubles. Positive |
| `retry_backoff_max` | duration | `1s` (`DefaultRetryBackoffMax`) | The largest bound on a wait between attempts; at least `retry_backoff` |
| `follower_read_staleness` | duration | `0s` | How far in the past `Database.FollowerRead` reads: `0` is `follower_read_timestamp()`, the newest time CockroachDB expects every replica to serve (4.2s ago at the cluster's default settings); a positive value reads that long ago, truncated to whole microseconds, as CockroachDB reads an interval, and 1µs at least. Not negative |
| `max_conns` | int | `10` | Most connections the pool opens; at least 1 |
| `min_conns` | int | `0` | Connections the pool keeps open while idle; 0 to `max_conns` |
| `max_conn_lifetime` | duration | `1h` | Age at which the pool closes a connection once it is released; positive. Keep it below the load balancer's idle timeout and the cluster's drain window, so connections move to restarted nodes |
| `max_conn_lifetime_jitter` | duration | `5m` | Most time past `max_conn_lifetime` the pool adds at random to each connection's age limit, in whole seconds, so connections opened together, as after a rolling restart, do not all close and reconnect at once; `0` adds none. Not negative |
| `max_conn_idle_time` | duration | `30m` | Idle time after which the pool closes a connection; positive |
| `health_check_period` | duration | `1m` | How often the pool checks idle connections and closes expired ones; positive |
| `connect_timeout` | duration | `5s` | Bound on opening one connection, TLS and authentication included; positive |

`New` takes these options, and `Open` and `Choice` apply them after the settings `Config` gives (a `Retries` among them replaces the retry settings):

| Option | Type | Default | Description |
|---|---|---|---|
| `ContainmentMaxValues(n)` | int | `0` (`filter.DefaultContainmentMaxValues`, 256) | The largest `$in` set a JSONB path compares by JSON equality (`doc -> 'k' = ANY(…)`), or a `$some` of its array's elements by an `OR` of containments (`@>`), forms an inverted index on the document serves; a negative value compares none so. |
| `SettleTimeout(d)` | `time.Duration` | `10s` (`parse.DefaultSettleTimeout`) | Bounds each statement that settles an update (`COMMIT`, `ROLLBACK`, `RELEASE SAVEPOINT`, `ROLLBACK TO SAVEPOINT`), and the `ROLLBACK` of a one-snapshot list that failed, which runs past the caller's cancellation. A `COMMIT` still in flight when it runs out is `parse.ErrCommitUnknown`. Must be positive. |
| `CatalogTimeout(d)` | `time.Duration` | `5s` (`parse.DefaultCatalogTimeout`) | Bounds each read of the catalog (`pg_catalog.pg_attribute`, `pg_type`, `pg_enum`) that checks what the resources declare of their columns: `parse.Provider.Check`'s, or a resource's first request's ([the catalog check](../docs/operations.md#the-catalog-check)). It runs under the caller's context, and the wait for a pool connection is inside it. A read it ends is not cached: the next `Check` or request reads again. Must be positive. |
| `Observer(o)` | `parse.Observer` | none | Reports every stage the provider runs to `o` ([observing stages](../docs/operations.md#observing-stages)): each statement, each that begins or settles a transaction or savepoint, each wait for a pool connection (`acquire`) and each read of the catalog (`catalog`, of operation `check`), as `parsepgx` reports them. Each attempt `Retries` runs reports its stages anew, its number in `parse.Stage.Attempt`. The begin, commit and rollback of the application's `Tx` and of a `FollowerRead` are not reported. Without one a stage costs one nil check. |
| `Retries(p)` | `RetryPolicy` | `DefaultMaxAttempts` attempts, `DefaultRetryBackoff` to `DefaultRetryBackoffMax` | How an update or a one-snapshot list in a transaction of its own runs again after a serialization failure, and a one-snapshot list after a `COMMIT` whose outcome is unknown too: `RetryPolicy.MaxAttempts` attempts at most, the first included; before each later one a random wait from zero to a bound that starts at `RetryPolicy.Backoff` and doubles up to `RetryPolicy.MaxBackoff` (full jitter), so conflicting updates spread out instead of meeting again. `RetryPolicy.Jitter` picks each wait from a bound (nil: `math/rand/v2`'s uniform `N`) and `RetryPolicy.Sleep` waits it (nil: a timer bound to the context), so a test controls both. `New` refuses fewer than one attempt, a backoff that is not positive and a maximum below it. |

With `New`, the pool, its limits and its connections' settings belong to the application's `pgxpool.Config`; `Open` sets the limits from `Config` and leaves the rest at pgx's defaults and the DSN's. Every pgx `QueryExecMode` runs the plans, as on [PostgreSQL](../parsepgx/README.md#execution-modes), but for two statements CockroachDB refuses in some of them: a `$in` on a `CITEXT` column under the simple protocol, and an update assigning a domain-typed column in every other mode ([query execution modes](#differences-from-postgresql)).

## Transactions and retries

The provider's transactions run at the session's isolation level, `default_transaction_isolation`, as parsepgx's do on PostgreSQL: it sets none of its own. That is `SERIALIZABLE` unless the application chooses `READ COMMITTED`, which CockroachDB has enabled by default since v24.1 (`sql.txn.read_committed_isolation.enabled`), in the DSN (`default_transaction_isolation=read%20committed`, which pgx sends as a session parameter), the pool's `RuntimeParams`, or the role's or database's defaults. An update keeps its guarantees at either level: its `Current` and `Lock` reads lock the rows they read (`FOR UPDATE`), and its counters and change predicate are evaluated in the `UPDATE` itself, against the row it writes, so concurrent updates of one row lose no write ([`TestUpdate_ReadCommittedKeepsEveryWrite`](isolation_integration_test.go), which also stamps the update's own `transaction_isolation` to show it is not raised).

When CockroachDB cannot order a transaction among concurrent ones it aborts it with `40001` (`restart transaction`), at a statement or at `COMMIT`, and running the whole transaction again usually succeeds. Under `READ COMMITTED` it retries a conflicting statement itself, up to `max_retries_for_read_committed` times (100 by default), so `40001` reaches the provider rarely. parse marks that failure `parse.ErrSerialization`, on both pgx providers (PostgreSQL's `40001` and `40P01` too), and this provider retries on it alone, but for a one-snapshot list's `COMMIT` whose outcome is unknown, which it retries too.

| Where the update runs | On `40001` | What is kept | Tested by |
|---|---|---|---|
| A transaction of its own (`Update`, `UpdateBatch` on a pool) | Run again from its `acquire`, on a connection and in a transaction of its own, up to `max_attempts`, after a jittered wait; the result is the committed attempt's, its `RelationRows` included, and an observer sees each attempt's stages under its number | Nothing of an aborted attempt | [`TestUpdate_RetriesSerializationFailuresToSuccess`, `TestUpdate_RetriesRelationMembershipPatches`, `TestUpdateBatch_RetriesSerializationFailuresToSuccess`, `TestUpdate_RetriesReportEachAttemptsStages`, `TestUpdate_StopsAtItsAttempts`, `TestUpdateBatch_StopsAtItsAttempts`](retry_integration_test.go) |
| A one-snapshot list on a pool (`List` with `parse.OneSnapshot`) | Run again as an update is, after `40001` at any statement, its `COMMIT` included, and after a `COMMIT` whose outcome is unknown, which an update never runs again; its page, total, facets and includes are the committed attempt's, read at that attempt's timestamp | Nothing: the list writes nothing, and the next attempt reads into an empty page | [`TestList_OneSnapshotRetriesSerializationFailures`, `TestList_OneSnapshotStopsAtItsAttempts`](snapshot_integration_test.go) |
| A transaction the resource runs in (`Tx`, `Provider.Begin`) that has read or written before the update | Returned at once as `parse.ErrSerialization`; never retried | Nothing of the transaction: CockroachDB aborted it whole, and refuses `ROLLBACK TO SAVEPOINT` after a restart, so the transaction is unusable (`25P02`) and its `COMMIT` rolls back | [`TestUpdate_InTheCallersTransactionReturnsTheSentinel`](retry_integration_test.go) |
| A transaction the resource runs in, the update its first statement | Returned at once as `parse.ErrSerialization`; never retried | The transaction, usable: CockroachDB restarts it at the savepoint the update took before anything was read or written, so the rollback to it succeeds and the update's writes are undone | [`TestUpdate_FirstInTheCallersTransactionRecoversAtItsSavepoint`](retry_integration_test.go) |

The third row is where CockroachDB departs from the savepoint contract the other providers keep (an update's error leaves the transaction it ran in usable, its own writes undone): only `ErrSerialization` breaks it, and the error says so, joining the refused `ROLLBACK TO SAVEPOINT`. The fourth row shows the contract holding where CockroachDB can keep it; session settings (`SET`) before the update do not count as reads. On both rows the caller owns its transaction, so only the caller can run it again: roll it back and rerun it from its start, its reads included, under a bounded retry of its own. On the fourth, running the update again in the same transaction is also sound, since nothing in it was read before. A `40003` at an update's `COMMIT` (`result is ambiguous`) is `parse.ErrCommitUnknown` and never retried, on any row: the update may have been applied, so read the rows back before running a write that is not idempotent again. A one-snapshot list's unknown `COMMIT` is the exception, retried on the second row: a read-only transaction has nothing to apply twice. A `40003` before `COMMIT` leaves nothing kept, since the rollback that follows settles it.

The retry runs the whole composed update again, its locking reads (`Current`, `Lock`) and membership changes included, so its `Changed` and `Unchanged` describe the attempt that committed. A `StampSQL` stamp and an `Increment` counter are evaluated by the committed attempt alone. A list in a transaction the resource runs in is never retried, as an update there is not.

### One snapshot per list

A list that asks for one snapshot (`parse.OneSnapshot`) reads its page, total, facets and includes at one timestamp, so a write committed between its batches is in none of them ([`TestList_OneSnapshot`](snapshot_integration_test.go)). On the pool it sends the `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY` `parsepgx` sends, in its first batch, and its `COMMIT` in its last. CockroachDB runs that `BEGIN` `SERIALIZABLE`, whatever isolation the session defaults to, unless the cluster enables `REPEATABLE READ` (`sql.txn.repeatable_read_isolation.enabled`), which reads at one timestamp too; either way the read-only transaction can still fail with `40001`, so the list is retried as an owned update is.

In a transaction the resource runs in, the list's first batch begins with an isolation check (the `snapshot` stage, `current_setting('transaction_isolation')`), which costs no round trip. A `SERIALIZABLE` transaction, the default, and a follower read, which CockroachDB reports as `serializable`, are served; one at `READ COMMITTED`, the application's or `Provider.Begin`'s on sessions that default to it, is refused with `parse.ErrSnapshotIsolation` before any row reaches the page, and stays usable ([`TestList_OneSnapshotRefusedAtReadCommitted`](snapshot_integration_test.go)).

## Follower reads

`FollowerRead(ctx, pool, staleness)` begins a read-only transaction `AS OF SYSTEM TIME`, for resources to list, count, facet and include in (`Resource.In`): every statement in it reads one snapshot, `staleness` in the past, so a row written since is not seen. Once the snapshot is older than the cluster's closed timestamp (`kv.closed_timestamp.target_duration`, 3s by default), the replica nearest the client serves it, without a round trip to the range's leaseholder; a staleness of `0` reads at `follower_read_timestamp()`, the newest time every replica is expected to serve (4.2s ago at the default settings), and a positive staleness shorter than the closed timestamp is served by the leaseholder. `Database.FollowerRead(ctx)` begins one at `follower_read_staleness`.

An `Update` or `UpdateBatch` in it is refused before anything is sent, with a `*parse.UnsupportedError` naming the capability (`updates in a follower read`); CockroachDB itself refuses every write and locking read in it (`25006`). Lists take no locks, and a one-snapshot list (`parse.OneSnapshot`) is served in it ([one snapshot per list](#one-snapshot-per-list)). A table created since the snapshot is not there (`42P01`), nor a database (`3D000`). The transaction is not bound to `ctx`'s cancellation: roll it back, or commit it, when the reads are done. Tested by [`TestFollowerRead_ReadsOneSnapshot`, `TestFollowerRead_RefusesUpdates`, `TestDatabase_FollowerReadReadsAtTheConfiguredStaleness`](open_integration_test.go).

## Differences from PostgreSQL

The corpus (`internal/corpus`) runs every case on CockroachDB as on PostgreSQL ([`TestCorpus`](corpus_integration_test.go)), with the same assertions. Where CockroachDB's own answer differs, `filter.CockroachDialect` renders SQL that gives PostgreSQL's (and the memory provider's, `filter.Evaluate`), or refuses the request. What remains different is listed here; [choosing a provider](../docs/providers.md#capabilities) puts it beside the other providers.

| Area | CockroachDB | How parse renders or refuses it, and why it is not a defect |
|---|---|---|
| String order | No `pg_c_utf8` collation; a `STRING` orders by its UTF-8 bytes, so by code point | Sorts, keyset seeks and string ranges read the column as a plain `STRING` (`filter.CockroachDialect.CodePointOrder`), the code-point order every provider walks. A column of a linguistic collation (`STRING COLLATE de`) is read by code point too, so its index does not serve the sort: give a sorted column no collation ([`KeysetWalk_LinguisticCollationWalksByCodePoint`](../internal/corpus/keyset.go)) |
| `$ilike` | `ILIKE` folds case as Unicode does (`ſ` matches `s`) | Both sides are lower-cased as `filter.MatchLike` folds them, so it matches what the other providers match; no index serves it |
| Case-insensitive columns | No nondeterministic collation | Declare `STRING COLLATE "und-u-ks-level2"`, the ICU strength PostgreSQL's nondeterministic `ci` collation is created with: an update's change predicate compares it case-insensitively, as on PostgreSQL ([change predicate cases](../internal/corpus/patch.go)) |
| NaN | A float's and a decimal's NaN orders before every number | Sorts and keyset seeks order by `(x = 'NaN', x)`, ranges add the NaN clause, so NaN is greater than `+Infinity` as on PostgreSQL. A list's page reads the numbers and the NaNs as separate index segments ([sort indexes](#differences-from-postgresql), below) ([`NonFiniteWalk`, `NonFiniteFilterAndFacet`](../internal/corpus/walks.go), [`SegmentedWalks`](../internal/corpus/sort_segments.go)) |
| Query execution modes | pgx's simple protocol writes a set as an untyped array literal (`'{bob,CAROL}'`), which CockroachDB does not type as `CITEXT[]`; in the other modes it types an assigned parameter (`SET code = $1`) as the column's domain, and reads a domain parameter in no format pgx sends | Not rendered around yet, so both fail: a `$in` on a `CITEXT` column under `QueryExecModeSimpleProtocol` with `22023`, and an update assigning a domain-typed column without `SkipUnchanged` in every other mode with `XX000` (`unsupported OID … with format code FormatText`). Filters, sorts and seeks on either column, and a `SkipUnchanged` update, whose change predicate types the parameter as the base type, run in every mode ([`TestEveryExecMode_CitextAndDomainColumns`](exec_mode_integration_test.go)) |
| `float32` terms facets | A `FLOAT4` is a `FLOAT8` in every expression, cast and text, rounded only on the wire | Refused: `NewResource` refuses a schema declaring one, and `BuildFacetQuery` one requested (`filter.ErrUnsupportedDialect`), since no key would match the other providers' `0.1` for `0.1f`. A `float32` field filters and sorts as elsewhere; declare it `float64` to facet it ([`NumberKeys`](../internal/corpus/facets.go)) |
| JSON documents | `JSON` is `JSONB`; numbers keep the spelling they were written in (`1E+2`, `-0`); exponents are bounded to ±100000 | A change predicate (`SkipUnchanged`) compares documents in PostgreSQL's canonical form, each number's value and display scale, so `100` and `1E+2` are one value as on PostgreSQL; the walk costs one recursive pass over each compared document. A document number outside ±100000 fails the predicate with `exponent out of range`, as PostgreSQL's outside `numeric`'s range fails it ([`ComposedPatch_ApplyAgreesWithTheDatabase`](../internal/corpus/patch_storage.go)) |
| JSONB containment | No `jsonb_path_ops` GIN index; no index serves `doc @> ANY(fragments)`, and a semi-join of `@>` over an unnested set plans as an inverted join whatever the set's selectivity | `$eq` on a path compares by `doc @> fragment` as on PostgreSQL; `$in` by JSON equality of the member with one bound array of values, `doc -> 'k' = ANY($1::JSONB[])`, which on a scalar member holds exactly where containment does; an array path's `$some` of elements `$in` a set by `doc @> ($1::JSONB[])[1] OR … OR doc @> ($1::JSONB[])[n]`, one bound array of fragments. An inverted index (`CREATE INVERTED INDEX … (doc)`) serves all three, and CockroachDB estimates them from its statistics, so a rare set reads the index and a common one walks the sort's index ([database workload](../docs/operations.md#database-workload)) |
| MAC addresses | No `MACADDR` type | Store a `STRING`: parse writes the canonical `08:00:2b:01:02:03`, filters compare that text, and a change predicate compares the canonical form, so another spelling of one address is unchanged ([change predicate cases](../internal/corpus/patch.go)) |
| CIDR | No `CIDR` type | Store an `INET`; a network value reads back as its text |
| Network keys | An `INET` orders by family, then prefix length, then address (`10.0.0.0/8` before `9.255.0.0/16`, every /31 before every host), where PostgreSQL orders by the network address before the prefix length; no `network()` function to order by | Refused: `NewResource` refuses a resource keyed by an inet or cidr column, and `filter.NewListQuery` such a key, with `filter.ErrUnsupportedDialect` naming the column, since its pages would walk another order than the other providers'. Filters on a network column, and a network column that is not the key, run as elsewhere; key such a table by another column ([`KeyTypeWalks`](../internal/corpus/key_walks.go), [`CanonicalOrder`](../internal/corpus/order.go), [network keys](../docs/schema-configuration.md#network-keys)) |
| Intervals | No infinite interval | Read as canonical ISO 8601 text, its seconds exact |
| Timestamps | Rounds nanoseconds to the microsecond half up (PostgreSQL rounds half to even) | Key values are held as CockroachDB stores them (`filter.CockroachDialect.StoredKeyValue`), so a cursor resumes at the stored instant |
| Geo filters | Its `ST_CoveredBy` and `ST_Intersects` miss points on some polygon vertices; its geography refuses a latitude beyond a pole | `$within`, `$intersects` and `$near` on a JSONB point are decided in SQL arithmetic CockroachDB evaluates exactly, giving PostGIS's answers and `filter.Evaluate`'s ([`GeoFilters_CockroachDecidesAsGo`](../internal/corpus/geo.go)). Native `geometry` / `geography` storage is refused (E2115) |
| Sort indexes | An index serves `ORDER BY` only over plain columns: no index takes `NULLS LAST` (`CREATE INDEX … (x ASC NULLS LAST)` is unimplemented), and the optimizer takes no ordering from an expression index or an index on a virtual computed column ([cockroachdb/cockroach#98681](https://github.com/cockroachdb/cockroach/issues/98681)) | parse orders as every provider does — a nullable key's NULLs last ascending and first descending, a float's or decimal's NaN after `+Infinity`, an expression key (a `ColumnMapper`, a computed `CursorKey.Expr`, a document member) by its expression. A list whose sort keys are the table's columns reads its page as segments an index does order: a nullable key's values (`IS NOT NULL`) apart from its NULLs, a float's or decimal's numbers (`>= '-Infinity'`) apart from its NaNs, one segment per combination of the keys' classes, each the first page of its rows in index order, seeking past the cursor within it. The page is the first of those rows in the walk's order: `ListResult.Fragment` selects them as `(key) IN ((SELECT key … LIMIT n) UNION ALL …)` under the list's `WHERE … ORDER BY … LIMIT n`, so `EXPLAIN` shows a `top-k` of at most a page per segment over limited index spans, and a lookup join by the primary key. A sort past nine segments (three nullable float keys), or with an expression key, sorts the rows its filter selects on every page (`EXPLAIN` shows a `top-k` over a scan), and its seek bounds no index span. A sort of non-nullable columns of other types (a string read as plain `STRING`) is served by an index on its columns and the key, and its seek is an index span. Give each sort an index on its columns and the key, as on PostgreSQL (the workload's `list/rating`, `list/price-range`, `list/name` and `list/name-next`, [database workload](../docs/operations.md#database-workload)) |
| Transactions | `SERIALIZABLE` by default, `READ COMMITTED` where the session chooses it; aborts with `40001`, after which a savepoint recovers a transaction only if nothing was read or written before it; `40003` for an ambiguous commit | Transactions run at the session's level, as on PostgreSQL. Owned updates and one-snapshot lists retry on `40001`; a caller's transaction gets `parse.ErrSerialization` and is aborted, unless the update was its first statement ([transactions](#transactions-and-retries)). A one-snapshot list's `REPEATABLE READ` runs `SERIALIZABLE`, at one timestamp ([one snapshot per list](#one-snapshot-per-list)) |
| Follower reads | `AS OF SYSTEM TIME` | `FollowerRead`; one-snapshot lists served in one, updates refused ([follower reads](#follower-reads)) |

## Versions

parse and its provider modules release together, at one version: require `parse` and `parse/parsecrdb` at the same one, as `go get` of both `@latest` does, and as each release of this module requires its own release of parse and of `parse/internal/pgxconn`. A build that pairs this module with another release of parse fails to compile at this module's `contract.go`, naming this module's release and then parse's as `[major][minor][patch]` arrays, as [parsepgx's](../parsepgx/README.md#versions) does. Dependabot updates them as one group.

The CI job `parse-cockroach` runs the integration tests and the corpus on CockroachDB v26.4.1, the release `make parse-cockroach-up` pins by digest.

## Operations

- *Health*: `Database.Ping` for readiness; the pool's health check closes expired connections every `health_check_period`.
- *Shutdown*: close the `Database` (or the application's pool) after the HTTP server has drained; the pool's `Close` blocks until every connection in use is released.
- *Timeouts*: every statement of a list, and of an update up to its settle, takes the caller's context, as does each retry's wait and each wait for a pool connection; give the request a deadline that covers `max_attempts` attempts and their waits. The settle runs past the caller's cancellation, each statement bounded by `SettleTimeout` (default `10s`).
- *Retries*: at the defaults an update or a one-snapshot list runs at most 5 times and waits at most 10ms, 20ms, 40ms and 80ms (each a random fraction) between attempts. A workload that exhausts its attempts is contended on the same rows: shorten its transactions, or spread its keys, before raising `max_attempts`.
- *Observability*: the package emits no metrics or logs of its own. Open the provider with `Observer` for a stage per statement, per transaction settle and per pool wait ([observing stages](../docs/operations.md#observing-stages)): a retried attempt's stages carry its number (`parse.Stage.Attempt`), the aborted attempt's last one ending with `parse.ErrSerialization`, and pool saturation shows in the `acquire` stage alone. A pgx `QueryTracer` / `BatchTracer` on the pool sees a statement sent alone, and a batch of one, under its stage's context, so a span the observer starts is its parent; a batch of several runs under the request's. Count `parse.ErrSerialization` errors returned to handlers as the retries that ran out.
- *Troubleshooting*:
  - `parsecrdb: dsn: a sqlite connection string` or `parsecrdb: dsn: parse: unsupported DSN: scheme "mysql": …` names a DSN of another database; `parsecrdb: dsn: not a PostgreSQL connection string pgx reads` is a malformed one, which the error does not quote: check it by hand. `parsecrdb: dsn: pool_max_conns: the pool is set by …`: remove the parameter and use the setting.
  - `parsecrdb: the server is PostgreSQL, not CockroachDB; open it with parsepgx`: the DSN reaches a PostgreSQL server; configure `parsepgx` for it, or point the DSN at the cluster.
  - `parsecrdb: reading the server's version: failed to connect to …`: the cluster is unreachable within `connect_timeout`, or refused the credentials (an insecure cluster's user is `root`, with `sslmode=disable`).
  - `parsecrdb: 5 attempts: … transaction aborted to keep transactions serializable`: every attempt conflicted. Look for long transactions, or many writers of the same rows; CockroachDB's contention insights (the DB Console's Insights page) name the transactions that conflicted.
  - `parse.ErrSerialization` from an update in a `Tx`, with `cannot rollback to savepoint after a transaction restart`: the transaction is aborted; roll it back and run it again from its start. Without that text, the update was the transaction's first statement and the transaction is still usable.
  - `parsecrdb: the server is "<product>", not CockroachDB`: the DSN reaches a server that answers the PostgreSQL protocol but is neither PostgreSQL nor CockroachDB (`SELECT version()` names it); point the DSN at the cluster.
  - `parsecrdb: opening the pool: …`: pgx refused the pool configuration `Open` built; the text after it is pgx's, naming the rule. Connection failures are never this error: they are `reading the server's version`.
  - `parsecrdb: follower read: …`: the follower read's `BEGIN` failed; the text after it is pgx's or CockroachDB's, a connection failure as for `reading the server's version`.
  - A follower read's list failing with `batch timestamp … must be after replica GC threshold …` (`XXUUU`): the snapshot is older than what the table keeps (`gc.ttlseconds`, `SHOW ZONE CONFIGURATION FROM TABLE …`); lower `follower_read_staleness` well below it.
  - `parse.ErrSnapshotIsolation` (`snapshot: the transaction takes a snapshot per statement, not one for the list (READ COMMITTED)`): a one-snapshot list in a `READ COMMITTED` transaction. List outside it, where the list reads in a transaction of its own, or begin the transaction `SERIALIZABLE` (the session's `default_transaction_isolation`, or `pgx.TxOptions`).
  - Many `acquire` stages that take long, beside fast statements: the pool is saturated; raise `max_conns`, or find the requests that hold connections (long transactions, a slow `Provider.Begin` caller).
  - `parse.ErrCommitUnknown` with `result is ambiguous` (`40003`): a node failed or a range moved while the commit was in flight; the update may have been applied, so read before retrying. From a one-snapshot list, which the provider runs again on it, it is under `parsecrdb: <n> attempts:` and means the last attempt's `COMMIT` went unanswered too: look for a failing node or network between the client and the cluster.
  - `the cockroachdb provider does not support the facets the schema declares: facet <name>: float32 values …`: declare the field `float64`, or drop `facet` from it.
  - `the cockroachdb provider does not support updates in a follower read`: run the update on the pool or in a `Tx`, not in a `FollowerRead`.
  - A list in a follower read failing with `42P01` (relation does not exist) or `3D000` (database does not exist): the snapshot predates the table or its database; lower the staleness, or read after they are older than it.
  - A list reading every row its filter selects on each page (`EXPLAIN` shows a `top-k` over a scan, `spans: FULL SCAN`): its sort includes an expression key, or more than nine segments' worth of nullable, float or decimal keys, which no CockroachDB index serves ([sort indexes](#differences-from-postgresql)); sort by fewer such keys, or narrow the filter. A segmented page (`union all` of limited scans) that still scans whole: no index leads with the sort's columns after the filter's equalities; add one ending in the key.

## Security

`Config.DSN` is `sensitive`: config printouts, diffs and usage tables redact it, and no error `Open` returns quotes it (pgx's own parse errors, which can, are replaced). TLS is the DSN's (`sslmode`, with `sslrootcert` for a secure cluster's CA); an insecure cluster accepts any client as `root`, so run one only for tests. The tenant, authorization policy and deleted-row visibility come only from the `parse.Scope` the server passes; the provider adds no predicates and takes none from the request. SQL text comes from the plan, never from request strings, and every value is a bound argument. A follower read serves data up to its staleness old: do not use one where a client must see its own just-committed write, such as an authorization check after a revocation.

## Build, run and test

From this module's directory (the repository's `go.work` builds it against the working tree's parse):

```bash
go test -tags=unit ./...                                                                # without a database
PARSE_COCKROACH_DSN=postgresql://root@127.0.0.1:56257/parse?sslmode=disable \
  go test -tags=integration -count=1 ./...                                              # TestCorpus, retries, one-snapshot lists, follower reads
```

From the repository root, `eval "$(make -s parse-cockroach-up)"` starts a single insecure node, its memory bounded (`PARSE_CRDB_MEMORY`, `2g`), and exports `PARSE_COCKROACH_DSN`; `make test-parse-cockroach` runs these tests under the race detector, and `make parse-cockroach-down` removes the node ([CONTRIBUTING](../../CONTRIBUTING.md#parse-sql-matrix)). With `PARSE_REQUIRE_COCKROACH=1` an unset DSN fails the tests instead of skipping them, as CI runs them. `TestNew_RefusesAPostgreSQLServer` needs a PostgreSQL server too (`PARSE_POSTGRES_DSN`, `make parse-postgres-up`) and skips without it unless `PARSE_REQUIRE_PG=1`; `make test-parse-cross-server` runs it with parsepgx's counterpart, as CI's `parse-example` job does with both servers up. Each test's deadline is `PARSE_TEST_TIMEOUT`, a Go duration (default `30s`).

## API Reference

- `Open(ctx, cfg Config, opts ...Option) (*Database, error)` — checks `cfg`, opens a pool on `cfg.DSN` with its limits, and the provider on it (`New`) under `ctx`, configured by `cfg` and then by `opts`; a failure closes the pool.
- `Database` — `Provider()` (the provider to build resources on), `Pool()` (the `*pgxpool.Pool`, for the application's schema, its own statements and a transaction it shares with parse), `FollowerRead(ctx)` (a follower read at `follower_read_staleness`), `Ping(ctx)` (a readiness probe), `Close()`; all but `FollowerRead` are the pgx transport's, the same on `parsepgx.Database`.
- `Choice(cfg Config, opts ...Option) parseprovider.Choice` — this provider by its name, opened from `cfg` and `opts` (`Open`), for `parseprovider.Open` to choose among the providers a binary links.
- `New(ctx, pool *pgxpool.Pool, opts ...Option) (*parse.Provider, error)` — the CockroachDB provider over pool, which stays the application's to close.
- `Tx(tx pgx.Tx) *parse.Tx` — the application's own transaction on the provider's pool, for `Resource.In`; commit or roll back tx itself, or through the returned `Tx`.
- `FollowerRead(ctx, pool *pgxpool.Pool, staleness time.Duration) (*parse.Tx, error)` — a read-only transaction at a snapshot `staleness` in the past (`0`: `follower_read_timestamp()`); a negative staleness is refused.
- `Option`: `ContainmentMaxValues`, `SettleTimeout`, `CatalogTimeout`, `Observer`, `Retries` (the table above); `RetryPolicy` (`MaxAttempts`, `Backoff`, `MaxBackoff`, and the `Jitter` and `Sleep` seams, nil for random waits on a timer) and its defaults `DefaultMaxAttempts`, `DefaultRetryBackoff`, `DefaultRetryBackoffMax`.
- `Name` — `"cockroachdb"`, the provider's `parse.Provider.Name` and its name in configuration.

## Key Files

| File | Responsibility |
|------|----------------|
| `go.mod`, `contract.go` | The module, which requires parse and pgxconn at its own release, and the compile-time check that the parse it builds against is that release ([versions](#versions)) |
| `open.go` | `Config` (the pool settings embedded from `parse/internal/pgxconn`), `Open` and its checks, the pool configuration with CockroachDB's URL schemes, `Database`, `Choice` |
| `parsecrdb.go` | `New` and its server check, `Option`s, `RetryPolicy` and its jittered run, which the pgx transport runs each owned transaction's attempts under (`pgxconn.Config.Retry`), `Tx`; the database that joins follower reads read-only |
| `follower.go` | `FollowerRead`: the `AS OF SYSTEM TIME` transaction and the executor that refuses its writes |
| `snapshot_integration_test.go` | One-snapshot lists: on the pool beside a write committed between their batches, on sessions at `READ COMMITTED`, in a `SERIALIZABLE` transaction and a follower read, refused at `READ COMMITTED` with the transaction usable, and retried on injected `40001`s, at a statement or at `COMMIT`, with the committed attempt's page and each attempt's stages, or failing once every attempt is aborted |
| `corpus_integration_test.go` | `TestCorpus`: parse's database corpus (`internal/corpus`) on CockroachDB |
| `workload_integration_test.go` | `TestWorkload` and `BenchmarkWorkload`: the corpus's database workload on CockroachDB, its plans, custom and from the plan cache, and its requests' allocations held to their budgets ([database workload](../docs/operations.md#database-workload)) |
| `retry_integration_test.go` | Owned updates, membership patches and batches retrying to success on injected `40001`s, at a statement and at `COMMIT`, each attempt counted as a `BEGIN` and observed under its number; updates and batches running out of attempts; in a caller's transaction, the sentinel, the refused rollback after a read, and the recovery when the update is the first statement |
| `exec_mode_integration_test.go` | A `CITEXT` column and a domain-typed one filtered, sought and updated in every pgx `QueryExecMode`, the two statements CockroachDB refuses pinned to the modes and `SQLSTATE`s it refuses them in |
| `isolation_integration_test.go` | Updates and batches at `READ COMMITTED`: the session's level kept, and concurrent writers of one row losing no write |
| `open_integration_test.go` | A pool `Open` opens from a `cockroach://` URL running a resource, its pool settings applied; `New` and `Open` refusing a PostgreSQL server (`make test-parse-cross-server`); follower reads' snapshot, staleness and refusals |
| `open_test.go`, `retry_test.go` | `Config`'s defaults against the provider's, CockroachDB's URL schemes, every refusal of `Open` and `New`, `Choice`, the refusal of an unknown product; the retry policy's attempts while the transport says each may run again, the jitter's waits within each bound, no attempt or wait under a done context, the bound and refusals |
| `internal/crdbtest` | The test server's fresh schemas (`PARSE_COCKROACH_DSN`, `PARSE_REQUIRE_COCKROACH`, `PARSE_TEST_TIMEOUT`), and the provider on one |

## References

- [Package overview](../README.md) · [Choosing a provider](../docs/providers.md) · [Transactions](../docs/integrations.md#transactions) · [Resource updates](../docs/patches.md#resource-updates)
- [CockroachDB transaction retry errors](https://www.cockroachlabs.com/docs/stable/transaction-retry-error-reference) · [Follower reads](https://www.cockroachlabs.com/docs/stable/follower-reads) · [pgx](https://pkg.go.dev/github.com/jackc/pgx/v5)
