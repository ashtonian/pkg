# parse/internal/pgxconn

## Overview

The pgx transport parse's two pgx providers share, [`parsepgx`](../../parsepgx/README.md) (PostgreSQL) and [`parsecrdb`](../../parsecrdb/README.md) (CockroachDB): a pgx pool, or a transaction on one, as the connection the SQL executor ([`internal/sqlexec`](../sqlexec/)) sends a resource's statements on. The two databases speak one wire protocol and answer these statements alike, so the providers differ only in their dialect, their settings and what they wrap around the executor (CockroachDB's retries and follower reads); everything pgx-specific is here, once.

- The statements of one step go in one pgx batch, one round trip, and every result is read through its step, even past a step that panics, so the connection is left idle (`send`).
- An update runs in a transaction of its own (`DB.Transact`: `BEGIN`, its batches, then `COMMIT` once every returned row has scanned) or, in a transaction the caller began, under a savepoint the provider names, released once the update succeeds and rolled back to otherwise (`NewTx`). Each settling statement runs under `sqlexec.Settle`, past the caller's cancellation and bounded by the provider's settle timeout.
- Every failure is reported as the statement it is (`parse.StatementFailed`), marked with the parse sentinel its SQLSTATE means: `40001` and `40P01` are `parse.ErrSerialization` (`classify`); a `COMMIT` that may have taken — `40003`, CockroachDB's ambiguous result, a lost connection, a settle timeout or a `FATAL` while it was in flight — is `parse.ErrCommitUnknown` (`commitFailed`).
- `PoolSettings` is the pool's settings, held once and embedded in both providers' `Config` (`koanf:",squash"`), so they are keys of each provider's configuration; `PoolConfig` reads a DSN into a `pgxpool.Config` with them, refusing a setting out of range or a DSN that sets them itself (`pool_*`), and never quoting the DSN.
- `Open` opens the pool and a provider on it, closing the pool if the provider refuses it, as both providers' `Open` returns it (`Database`: `Provider`, `Pool`, `Ping`, `Close`).
- `CheckServer` reads the database product a pool's server runs (`ServerProduct`: `ProductPostgreSQL`, `ProductCockroachDB`) and refuses the other pgx provider's, naming the package that opens it, so each provider refuses the other's server when it opens.

It is a module of its own because it imports pgx, which parse's root module must not require, and it is internal: only parse's provider modules import it. It releases with parse at one version ([release-please](../../../tools/release-please/README.md)), its `contract.go` refusing another release of parse as each provider's does.

## Configuration

None of its own to load. The settle timeout and the savepoint's name are the providers' settings, passed in by `parsepgx` and `parsecrdb`; the pool's settings are `PoolSettings`, which both providers' `Config` embeds, their `koanf` keys, defaults and checks held here once and documented in each provider's `Config` table.

| Input | Type | Set by | Description |
|---|---|---|---|
| `savepoint` (`NewDB`, `NewTx`) | string | the provider | The savepoint an update takes in a caller's transaction: `parsepgx_update`, `parsecrdb_update` |
| `settle` (`Transact`) | `time.Duration` | the provider's `settle_timeout` | Bound on each `COMMIT`, `ROLLBACK`, `RELEASE SAVEPOINT` and `ROLLBACK TO SAVEPOINT` |
| `PoolSettings` (`PoolConfig`) | struct, embedded in each provider's `Config` | `max_conns` (`10`), `min_conns` (`0`), `max_conn_lifetime` (`1h`), `max_conn_lifetime_jitter` (`5m`), `max_conn_idle_time` (`30m`), `health_check_period` (`1m`), `connect_timeout` (`5s`) | The pool's settings, each refused out of range by its configuration key |

## External Dependencies

- `github.com/jackc/pgx/v5` — the pool, batches, transactions and `*pgconn.PgError`.
- `github.com/ashtonian/pkg/parse` — the sentinels and `parse.StatementFailed`, and its internal `backend` and `sqlexec` contracts.

## API

- `NewDB(pool, savepoint) DB` — the pool as a SQL provider's database (`sqlexec.DB`): `Send`, `Transact`, `Begin`, `BeginTx` (with `pgx.TxOptions`, such as a follower read's `BeginQuery`).
- `NewTx(tx pgx.Tx, savepoint) sqlexec.Tx` — a transaction on the pool as the executor's transaction: `Send`, `Transact` under the savepoint, `Commit`, `Rollback`.
- `PoolConfig(dsn, PoolSettings) (*pgxpool.Config, error)` — the pool configuration for a DSN with the providers' settings.
- `Open(ctx, name, *pgxpool.Config, newProvider) (Database, error)` — a pool and the provider `newProvider` opens on it, for the provider package `name` its errors start with (`<name>: opening the pool: …`); the pool is closed if `newProvider` fails. `Database` has `Provider()`, `Pool()`, `Ping(ctx)` (`<name>: pinging the database: …`) and `Close()`, which each provider's `Database` embeds.
- `ServerProduct(ctx, pool) (string, error)` — `version()`'s first word: `ProductPostgreSQL` or `ProductCockroachDB`.
- `CheckServer(ctx, pool, name, want) (string, error)` — `ServerProduct`, refusing the product the other pgx provider compiles for: `<name>: the server is CockroachDB, not PostgreSQL; open it with parsecrdb`. Any other product is returned for the provider to judge.
- `pgxtest` (tests only, build tag `integration`) — the test servers' environment variables (`PostgresDSNEnv`, `PostGISDSNEnv`, `RequirePostgresEnv`, `CockroachDSNEnv`, `RequireCockroachEnv`), named once for both providers' tests; `NewServer(dsnEnv, requireEnv, setup)`: a test server named by an environment variable, each test on a fresh schema first on the search path (`Server.Pool`, `Server.PoolConfig`), skipped while the variable is unset unless `requireEnv` is `1`; `Context` and `Timeout` bound each test by `PARSE_TEST_TIMEOUT`; `SimpleQuery(ctx, conn, query, args)` runs a statement over the simple protocol on a `database/sql` connection of pgx's stdlib driver and returns each row's first column as text, `args` written into the text as literals or, with none, the text sent as written, its placeholders left to the server (the corpus's workload reads CockroachDB's plans and every prepared statement's through it).

## Build, Run and Test

From this module's directory:

```bash
go test -tags=unit ./...                                                       # classification of failed statements and commits; the product check
PARSE_POSTGRES_DSN=postgres://… go test -tags=integration -count=1 ./...       # pgxtest's fixture against PostgreSQL
```

`make test-parse-unit` and `make test-parse-integration` run them with parse's other modules. Every statement this package sends is exercised by the providers' corpora (`TestCorpus` in `parsepgx` and `parsecrdb`).

## Operations

- *Health and metrics*: none of its own; the providers' `Database.Ping` and a pgx tracer on the pool observe it.
- *Failure modes*: a statement error is a `*parse.StatementError` naming the table and the statement (`page`, `owner`, `begin`, `savepoint`, `release savepoint`, `rollback to savepoint`, `rollback`, `commit`, …), the pgx error under it. A transaction the database aborted whole (`parse.ErrSerialization` on CockroachDB) refuses the rollback to the savepoint too, and the error joins that refusal: the caller's transaction must then be rolled back. A panic while rows are read leaves the batch read to its end and the transaction rolled back, and goes on to the caller.
- *Troubleshooting*: `dsn: not a PostgreSQL connection string pgx reads` replaces pgx's parse error, which can quote the DSN: check the DSN by hand. `dsn: pool_max_conns: …`: remove the parameter and use the provider's setting.

## Security

No error quotes a DSN or a password. Statement text comes only from the executor's plans, every value a bound argument. The package reads no environment and holds no credentials; `pgxtest` reads its server's DSN from the variable a provider's tests name.

## Code Map

| File | Responsibility |
|------|----------------|
| `pgxconn.go` | `DB`, `NewDB`, `NewTx`: batches, the transaction-or-savepoint and its settle, `classify` and `commitFailed`, the json/jsonb columns a result reports |
| `pool.go` | `PoolSettings`, its checks, `PoolConfig` |
| `database.go` | `Open`, `Database` |
| `server.go` | `ServerProduct`, `CheckServer`, `ProductPostgreSQL`, `ProductCockroachDB` |
| `contract.go` | The compile-time check that the parse it builds against is its own release |
| `commit_test.go` | Which failed statements are `parse.ErrSerialization`, and which failed `COMMIT`s `parse.ErrCommitUnknown` |
| `server_test.go` | Each provider refusing the other's product, and leaving an unknown one to its provider |
| `pgxtest/` | The test servers' fresh schemas, their deadline and their refusals (`pgxtest_test.go`) |
