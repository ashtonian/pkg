# parse/internal/pgxconn

> **Deprecated: parse is renamed quarry.** Import `github.com/ashtonian/pkg/quarry/internal/pgxconn` in place of `github.com/ashtonian/pkg/parse/internal/pgxconn`, which has no further release; [parse's notice](../../README.md) lists what else moved.

## Overview

The pgx transport parse's two pgx providers share, [`parsepgx`](../../parsepgx/README.md) (PostgreSQL) and [`parsecrdb`](../../parsecrdb/README.md) (CockroachDB): a pgx pool, or a transaction on one, as the connection the SQL executor ([`internal/sqlexec`](../sqlexec/)) sends a resource's statements on. The two databases speak one wire protocol and answer these statements alike, so the providers differ only in their dialect, their settings, whether they run a transaction of their own again (CockroachDB's retries, `Config.Retry`) and what they wrap around the executor (CockroachDB's follower reads); everything pgx-specific is here, once.

- The statements of one step go in one pgx batch, one round trip, and every result is read through its step, even past a step or an observer that panics, so the connection is left idle (`send`, `batchRead`).
- Every statement is a stage of the request it serves, reported to the provider's observer (`backend.Request`): each step's stage starts as its batch is sent and ends as its result is read; a step whose result was never read, because another of its batch failed or pgx refused the batch before sending it, ends with `parse.ErrStageNotRun`, and one a panic ran in with `parse.ErrStagePanicked`. A batch of one step is sent under its stage's context, so a span the observer starts there parents pgx's tracer's.
- The pool's wait for a connection is the `acquire` stage, and in no other: once for each batch a request sends outside a transaction (`DB.Send`), and once for each attempt of an update or a one-snapshot list, and for the life of a `Provider.Begin` transaction. A connection the observer's panic keeps from the caller goes back to the pool as the panic unwinds.
- An update runs in a transaction of its own (`DB.Transact`: `BEGIN`, its batches, then `COMMIT` once every returned row has scanned) or, in a transaction the caller began, under a savepoint the provider names, released once the update succeeds and rolled back to otherwise (`transaction.Transact`). Each settling statement runs under `sqlexec.Settle`, past the caller's cancellation and bounded by the provider's settle timeout, as a settle stage of the request (`backend.Request.Settle`).
- A one-snapshot list reads on one connection in a `REPEATABLE READ READ ONLY` transaction whose `BEGIN` leads its first batch and whose `COMMIT` ends its last (`DB.Snapshot`), rolled back where a failure leaves it open; behind PgBouncer in statement pooling mode it is refused before anything is sent (`statementPooled`). In a caller's transaction the list reads there when the transaction holds one snapshot for its life, an isolation check leading its first batch (`transaction.Snapshot`), and is refused with `parse.ErrSnapshotIsolation` at `READ COMMITTED`.
- A provider that runs a transaction of its own again (`Config.Retry`) runs each attempt of an update or a one-snapshot list from its acquire to its settle, on a connection and in a transaction of its own; the attempt's request carries its number (`backend.Request.Attempt`), which its stages report and from which the executor discards what an earlier attempt kept. Which failures may run again is the transport's to say, since it knows what the transaction does (`Attempt`'s `again`): an update's after `parse.ErrSerialization` alone, never after `parse.ErrCommitUnknown`, as it may have been applied (`updateAgain`); a one-snapshot list's after `parse.ErrSerialization` at any statement, its `COMMIT` included, since its reads hold only once it commits, and after `parse.ErrCommitUnknown` too, as a read-only transaction has nothing to apply twice (`snapshotAgain`). How often and how soon is the `Retry`'s. A transaction the caller began is never run again.
- Every failure is reported as the stage it is (`parse.StatementFailed`), marked with the parse sentinel its SQLSTATE means: `40001` and `40P01` are `parse.ErrSerialization` (`classify`); a `COMMIT` that may have taken — `40003`, CockroachDB's ambiguous result, a lost connection, a settle timeout or a `FATAL` while it was in flight — is `parse.ErrCommitUnknown` (`commitOutcome`), whether it was sent alone or ends a one-snapshot list's batch (`mark`). A stage's end carries the cause, not the `*parse.StatementError`, so an observer sees the outcome as the caller's error wraps it.
- `DB.ReadCatalog` reads what the catalog declares of the tables the resources name, and of a policy's lookup tables, for `parse.Provider.Check` and a resource's first request ([the catalog check](../../docs/operations.md#the-catalog-check)): one statement over `pg_attribute`, `pg_type` and `pg_enum` for every table at once, each table found as parse names it (`to_regclass` of the name with each part quoted on its own, `pgx.Identifier`, so `authz.grants` is schema-qualified and a bare name is found on the search path), each column's type with the base type a domain, or a domain over a domain, is over, and an enum's labels in their order. It is a `catalog` stage of operation `check`, after its own `acquire`, bounded by `Config.CatalogTimeout` alone: one read answers every request waiting on it, so parse runs it under the starting caller's context without its cancellation (`context.WithoutCancel`), keeping its values. A table the catalog lacks is absent from the result, for parse to refuse. `QueryCatalog` is the same statement and decoding sent on an application's pool, connection or transaction (`Querier`), reporting no stage and bounded by its context alone, which `parsecrdb.ReadCatalog` exports.
- `PoolSettings` is the pool's settings, held once and embedded in both providers' `Config` (`koanf:",squash"`), so they are keys of each provider's configuration; `PoolConfig` reads a DSN into a `pgxpool.Config` with them, refusing a setting out of range or a DSN that sets them itself (`pool_*`), and never quoting the DSN.
- `Open` opens the pool and a provider on it, closing the pool if the provider refuses it, as both providers' `Open` returns it (`Database`: `Provider`, `Pool`, `Ping`, `Close`).
- `CheckServer` reads the database product a pool's server runs (`ServerProduct`: `ProductPostgreSQL`, `ProductCockroachDB`) and refuses the other pgx provider's, naming the package that opens it, so each provider refuses the other's server when it opens.

It is a module of its own because it imports pgx, which parse's root module must not require, and it is internal: only parse's provider modules import it. It releases with parse at one version ([release-please](../../../tools/release-please/README.md)), its `contract.go` refusing another release of parse as each provider's does.

## Configuration

None of its own to load. The settle and catalog timeouts, the savepoint's name and the retry are the providers' settings, passed in by `parsepgx` and `parsecrdb`; the pool's settings are `PoolSettings`, which both providers' `Config` embeds, their `koanf` keys, defaults and checks held here once and documented in each provider's `Config` table.

| Input | Type | Set by | Description |
|---|---|---|---|
| `Config.Provider` (`NewDB`) | string | the provider | The provider's name, which a capability the database refuses names (`parse.UnsupportedError`): `postgres`, `cockroachdb` |
| `Config.Savepoint` (`NewDB`), `savepoint` (`NewTx`) | string | the provider | The savepoint an update takes in a caller's transaction: `parsepgx_update`, `parsecrdb_update` |
| `Config.Retry` (`NewDB`) | `Retry` | `parsecrdb`'s `RetryPolicy` | Runs each transaction of the database's own, an update's or a one-snapshot list's, until an attempt succeeds, fails in a way the transport says may not run again, or the policy decides to stop; nil (`parsepgx`) runs each once |
| `settle` (`Transact`, `Snapshot`) | `time.Duration` | the provider's `settle_timeout` | Bound on each `COMMIT`, `ROLLBACK`, `RELEASE SAVEPOINT` and `ROLLBACK TO SAVEPOINT`, and on a failed one-snapshot list's `ROLLBACK` |
| `Config.CatalogTimeout` (`NewDB`) | `time.Duration` | the provider's `catalog_timeout` | Bound on each `ReadCatalog`, its wait for a connection included, and its only bound: its context carries no cancellation; positive |
| `PoolSettings` (`PoolConfig`) | struct, embedded in each provider's `Config` | `max_conns` (`10`), `min_conns` (`0`), `max_conn_lifetime` (`1h`), `max_conn_lifetime_jitter` (`5m`), `max_conn_idle_time` (`30m`), `health_check_period` (`1m`), `connect_timeout` (`5s`) | The pool's settings, each refused out of range by its configuration key |

## External Dependencies

- `github.com/jackc/pgx/v5` — the pool, batches, transactions and `*pgconn.PgError`.
- `github.com/ashtonian/pkg/parse` — the sentinels and `parse.StatementFailed`, and its internal `backend` and `sqlexec` contracts.

## API

- `NewDB(pool, Config) DB` — the pool as a SQL provider's database (`sqlexec.DB`): `Send`, `Transact`, `Snapshot`, `Begin`, `BeginTx` (with `pgx.TxOptions`, such as a follower read's `BeginQuery`; an unobserved request for a transaction the application begins without the provider), and `ReadCatalog(ctx, op, tables) (backend.Catalog, error)`, the executor's catalog reader (`sqlexec.Catalog`).
- `Config{Provider, Savepoint, Retry, CatalogTimeout}` — how the provider runs its database; `Retry func(ctx, op, attempt Attempt) error` runs an attempt again with `op.Attempt` numbering each, while `Attempt func(op) (again bool, err error)` reports that its failure may run again.
- `NewTx(tx pgx.Tx, savepoint) sqlexec.Tx` — the application's transaction on the pool as the executor's transaction: `Send`, `Transact` under the savepoint, `Snapshot` after its isolation check, `Commit`, `Rollback`; its connection stays the application's.
- `PoolConfig(dsn, PoolSettings) (*pgxpool.Config, error)` — the pool configuration for a DSN with the providers' settings.
- `Open(ctx, name, *pgxpool.Config, newProvider) (Database, error)` — a pool and the provider `newProvider` opens on it, for the provider package `name` its errors start with (`<name>: opening the pool: …`); the pool is closed if `newProvider` fails. `Database` has `Provider()`, `Pool()`, `Ping(ctx)` (`<name>: pinging the database: …`) and `Close()`, which each provider's `Database` embeds.
- `ServerProduct(ctx, pool) (string, error)` — `version()`'s first word: `ProductPostgreSQL` or `ProductCockroachDB`.
- `CheckServer(ctx, pool, name, want) (string, error)` — `ServerProduct`, refusing the product the other pgx provider compiles for: `<name>: the server is CockroachDB, not PostgreSQL; open it with parsecrdb`. Any other product is returned for the provider to judge.
- `pgxtest` (tests only, build tag `integration`) — the test servers' environment variables (`PostgresDSNEnv`, `PostGISDSNEnv`, `RequirePostgresEnv`, `CockroachDSNEnv`, `RequireCockroachEnv`), named once for both providers' tests; `NewServer(dsnEnv, requireEnv, setup)`: a test server named by an environment variable, each test on a fresh schema first on the search path (`Server.Pool`, `Server.PoolConfig`) or on a fresh database (`Server.Database`, for a connection through PgBouncer), skipped while the variable is unset unless `requireEnv` is `1`; `Context` and `Timeout` bound each test by `PARSE_TEST_TIMEOUT`; `ClosePool` closes a pool at cleanup, failing the test after a minute rather than waiting forever on a connection a request kept; `CallerTx(wrap)` is the corpus's caller transaction for a provider whose `Tx` is `wrap`, each statement it sends announced to `dbtest.OnStatement`'s hook; `SimpleQuery(ctx, conn, query, args)` runs a statement over the simple protocol on a `database/sql` connection of pgx's stdlib driver and returns each row's first column as text, `args` written into the text as literals or, with none, the text sent as written, its placeholders left to the server (the corpus's workload reads CockroachDB's plans and every prepared statement's through it).

## Build, Run and Test

From this module's directory:

```bash
go test -tags=unit ./...                                                       # classification of failed statements and commits; the product check
PARSE_POSTGRES_DSN=postgres://… go test -tags=integration -count=1 ./...       # pgxtest's fixture against PostgreSQL
```

`make test-parse-unit` and `make test-parse-integration` run them with parse's other modules. Every statement this package sends, and every stage it reports, is exercised by the providers' corpora (`TestCorpus` in `parsepgx` and `parsecrdb`), whose observer cases hold each request's stages to the ones expected for PostgreSQL ([observing stages](../../docs/operations.md#observing-stages)).

## Operations

- *Health and metrics*: none of its own; the providers' `Database.Ping`, their `Observer` and a pgx tracer on the pool observe it.
- *Failure modes*: a statement error is a `*parse.StatementError` naming the table and the stage (`acquire`, `page`, `owner`, `begin`, `snapshot`, `savepoint`, `release savepoint`, `rollback to savepoint`, `rollback`, `commit`, `catalog`, …), the pgx error under it. A catalog read past `CatalogTimeout` fails at `acquire` (no connection came free) or `catalog` (the statement ran past it), each with `context.DeadlineExceeded`; a role that may not read `pg_catalog` fails at `catalog` with SQLSTATE `42501`. A transaction the database aborted whole (`parse.ErrSerialization` on CockroachDB) refuses the rollback to the savepoint too, and the error joins that refusal: the caller's transaction must then be rolled back. A panic while rows are read, or in the observer, leaves the batch read to its end, the transaction rolled back and the connection released, and goes on to the caller; a connection still in a transaction (a rollback that failed) goes back to the pool, which discards it.
- *Troubleshooting*: `dsn: not a PostgreSQL connection string pgx reads` replaces pgx's parse error, which can quote the DSN: check the DSN by hand. `dsn: pool_max_conns: …`: remove the parameter and use the provider's setting. Requests slow at `acquire` are waiting on the pool: raise `max_conns`, or look for transactions held open (`Provider.Begin`, `Tx`). A one-snapshot list refused with `one snapshot (parse.OneSnapshot) behind PgBouncer in statement pooling mode` reaches the database through PgBouncer in statement mode: use transaction mode or a direct connection.

## Security

No error quotes a DSN or a password. Statement text comes only from the executor's plans, every value a bound argument; a stage reports its parameters' types to the observer, never their values. The package reads no environment and holds no credentials; `pgxtest` reads its server's DSN from the variable a provider's tests name.

## Code Map

| File | Responsibility |
|------|----------------|
| `pgxconn.go` | `DB`, `NewDB`, `Config`, `Retry`, `Attempt`, `NewTx`: the acquire stage, batches and their stages (`send`, `batchRead`, `failedAt`, `mark`), the transaction-or-savepoint and its settle, the one-snapshot read and its isolation check, `classify` and `commitOutcome`, which failures run again (`updateAgain`, `snapshotAgain`), the json/jsonb columns a result reports |
| `catalog.go` | `DB.ReadCatalog` and its statement (`catalogSQL`): the tables' columns, a domain's base type and an enum's labels, scanned into a `core.Catalog`; `QueryCatalog`, the same read on a `Querier` |
| `pool.go` | `PoolSettings`, its checks, `PoolConfig` |
| `database.go` | `Open`, `Database` |
| `server.go` | `ServerProduct`, `CheckServer`, `ProductPostgreSQL`, `ProductCockroachDB` |
| `contract.go` | The compile-time check that the parse it builds against is its own release |
| `commit_test.go` | Which failed statements are `parse.ErrSerialization`, and which failed `COMMIT`s `parse.ErrCommitUnknown` |
| `again_test.go` | Which failures an update and a one-snapshot list run again, that the retry hears so from a failed attempt alone, and a batch's `COMMIT` marked by its outcome, a hand-rolled batch standing in for a connection lost while it is in flight |
| `server_test.go` | Each provider refusing the other's product, and leaving an unknown one to its provider |
| `pgxtest/` | The test servers' fresh schemas and databases, their deadline and their refusals (`pgxtest_test.go`), the pool's close and the corpus's caller transaction |
