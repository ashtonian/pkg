# Choosing a provider

[Package overview](../README.md)

A provider is the database every resource built on it runs on, chosen once at startup. The providers are alternatives with one API for different runtime requirements: an application opens one, builds its resources on it, and serves every request from it. Nothing in parse layers one provider over another, runs two side by side for one resource, or moves data between them; an application that needs its data in another provider moves it itself. Each provider is a module of its own, released with parse at one version, so a binary carries only the drivers of the providers it links; [`parseprovider`](../parseprovider/README.md) opens the one a configuration names among those.

## Which provider serves which requirement

| | Memory | SQLite | PostgreSQL | CockroachDB |
|---|---|---|---|---|
| Module | [`parsememory`](../parsememory/README.md) | [`parsesql`](../parsesql/README.md) | [`parsepgx`](../parsepgx/README.md) | [`parsecrdb`](../parsecrdb/README.md) |
| Opened by | `parsememory.Open(ctx, parsememory.Config)` | `parsesql.Open(ctx, parsesql.Config)`, or `parsesql.New` on a `*sql.DB` | `parsepgx.Open(ctx, parsepgx.Config)`, or `parsepgx.New` on a `*pgxpool.Pool` | `parsecrdb.Open(ctx, parsecrdb.Config)`, or `parsecrdb.New` on a `*pgxpool.Pool` |
| Serves | A process whose data lives and dies with it: tests, embedded tools, WebAssembly, demonstrations | One process with its own database: in memory, or a file | A service on a database server, several replicas on one database | A service on a distributed SQL cluster: data replicated across nodes or regions, writes that scale past one server |
| Data outlives the process | No | With a file DSN | Yes | Yes |
| Schema | Declared by the resources from their types | The application's | The application's | The application's |
| Runs without a filesystem or driver | Yes: `GOOS=wasip1 GOARCH=wasm`, no directory preopened | No | No | No |
| Concurrency | Reads never wait; one writer at a time | One writer at a time (`_txlock=immediate`) | Row locks | `SERIALIZABLE` transactions and row locks; an update in a transaction of its own runs again after a serialization failure |
| Bound on its size | `max_rows` per table | The disk | The server | The cluster |
| Driver linked | None | `modernc.org/sqlite` (pure Go) | `github.com/jackc/pgx/v5` | `github.com/jackc/pgx/v5` |

## Capabilities

Every provider runs the same requests through the same resource API, and parse's database corpus ([`internal/corpus`](../internal/corpus/)) holds each to the same assertions: `TestCorpus` in [`parsememory`](../parsememory/corpus_integration_test.go), [`parsesql`](../parsesql/corpus_integration_test.go), [`parsepgx`](../parsepgx/corpus_integration_test.go) and [`parsecrdb`](../parsecrdb/corpus_integration_test.go). Its database workload, `TestWorkload` in the same four, holds them to the same answers on a seeded catalog, and the SQL providers' plans to structural budgets ([database workload](operations.md#database-workload)). The memory provider runs every case that does not need SQL and skips each that does, naming why. An operation a provider does not support is refused before anything runs, with an `*parse.UnsupportedError` naming the provider and the operation (`errors.Is(err, parse.ErrUnsupported)`). Each refusal below links the test that holds it.

| Capability | Memory | SQLite | PostgreSQL | CockroachDB |
|---|---|---|---|---|
| Lists: filters, sorts, keyset pages both ways, counts, terms and range facets, includes, field masks | Yes, evaluated in Go (`filter.Evaluate`) | Yes | Yes | Yes, in SQL that orders as PostgreSQL does ([differences](#cockroachdbs-differences-from-postgresql)) |
| Relation and membership filters, relation facets, governed lists by row tenant | Yes, resolved through lookups of the related tables | Yes | Yes | Yes |
| Server policies of field constraints | Yes | Yes | Yes | Yes |
| Server policies holding raw SQL (`filter.PolicyConstraint.RawSQL`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes | Yes |
| Updates and batches: JSON Patch, Merge Patch, `SkipUnchanged`, stamps and counters, membership changes | Yes, applied to the stored values (`patch.ComposedPatch.Apply`) | Yes | Yes | Yes |
| `StampSQL` (a stamp the database's clock sets) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes | Yes |
| Full-text search (`search`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Phrase search, ASCII case folding | Full-text search | Full-text search, PostgreSQL's SQL |
| Computed columns (`parse.ReadExpr`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes, an expression its dialect reads ([`TestReadExpr_RefusedDialect`](../read_expr_test.go)) | Yes, likewise | Yes, likewise |
| SQL builders (`BuildList`, `BuildFacets`, `IncludeQueries`, `Page`, `PagePointers`, `ListQuery`, `BuildUpdate`, `BuildUpdateBatch`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes ([`TestCapabilities_SQLProvidersSupportEvery`](../capability_test.go)) | Yes | Yes |
| `Resource.Query` (the application's own statement) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes | Yes |
| Terms facets of `float32` values | Yes | Yes | Yes | Refused when the resource is built: [`TestNewResource_RefusesFacetsTheDialectCannotKey`](../capability_test.go); facet a `float64` field |
| Geo filters on a JSONB point | Yes (`filter.Evaluate`) | Yes, through `parsesql`'s functions | Yes, with PostGIS | Yes, decided in exact SQL arithmetic, no spatial extension: [`GeoFilters_CockroachDecidesAsGo`](../internal/corpus/geo.go) |
| Native `geography` / `geometry` storage | Refused, E2115: [`TestEvaluateRefusals`](../filter/evaluate_test.go) | Refused, E2115: [`TestGeoSQL_NativeStorageNeedsPostGIS`](../filter/geo_test.go) | Yes, with PostGIS | Refused, E2115: [`TestGeoSQL_NativeStorageNeedsPostGIS`](../filter/geo_test.go) |
| One snapshot per list (`parse.OneSnapshot`): page, total, facets and includes | Every list, asked or not ([`TestConcurrentUpdates_ListsReadOneState`](../parsememory/concurrency_test.go)) | A read transaction on one connection, or any transaction the resource runs in ([`TestOnDisk_OneSnapshot`](../parsesql/ondisk_integration_test.go)) | `REPEATABLE READ READ ONLY` in the list's own batches, or a transaction at `REPEATABLE READ` or `SERIALIZABLE`; refused at `READ COMMITTED` with `parse.ErrSnapshotIsolation` ([`TestList_OneSnapshot`](../parsepgx/parsepgx_integration_test.go)), and behind PgBouncer in statement pooling mode with `parse.ErrUnsupported` ([`TestPgBouncer_StatementModeRefusesTransactions`](../parsepgx/pgbouncer_integration_test.go)) | The same `BEGIN`, which CockroachDB runs `SERIALIZABLE`, at one timestamp, run again after a serialization failure; in a transaction at `SERIALIZABLE` or a follower read; refused at `READ COMMITTED` with `parse.ErrSnapshotIsolation` ([`TestList_OneSnapshot`](../parsecrdb/snapshot_integration_test.go)) |
| The application's writes in parse's transaction | `parsememory.Tx` on a `Txn` | `parsesql.Tx` on a `*sql.Tx` | `parsepgx.Tx` on a `pgx.Tx` | `parsecrdb.Tx` on a `pgx.Tx` |
| `parse.ErrCommitUnknown` (a commit that went unanswered) | Never: the commit runs in the process | Never: SQLite's commit always answers | Possible ([`commit_test.go`](../internal/pgxconn/commit_test.go)) | Possible, and on an ambiguous result (`40003`) ([`commit_test.go`](../internal/pgxconn/commit_test.go)) |
| `parse.ErrSerialization` (an update aborted to keep transactions serializable) | Never: one writer at a time | Never: one writer at a time | Under `REPEATABLE READ` or `SERIALIZABLE`, or a deadlock; returned, never run again | Any update or one-snapshot list: one in a transaction of its own runs again, up to `max_attempts`; one in the application's transaction returns it, and the transaction is aborted ([transactions and retries](../parsecrdb/README.md#transactions-and-retries)) |
| Follower reads (a snapshot in the past, served by the nearest replica) | No | No | No | `parsecrdb.FollowerRead`; an update in one refused: [`TestFollowerRead_RefusesUpdates`](../parsecrdb/open_integration_test.go) |

On every provider an update that fails in the application's transaction leaves the transaction usable, the update's own writes undone by its savepoint, with one exception: on CockroachDB an update's `parse.ErrSerialization`, once the transaction has read or written, means the database aborted the whole transaction, which no savepoint recovers, so the application rolls it back and runs it again from its start ([`TestUpdate_InTheCallersTransactionReturnsTheSentinel`](../parsecrdb/retry_integration_test.go)). An update that is the transaction's first statement keeps the contract there too: CockroachDB restarts the transaction at its savepoint ([`TestUpdate_FirstInTheCallersTransactionRecoversAtItsSavepoint`](../parsecrdb/retry_integration_test.go)). The full matrix of every capability against every provider, each with the test that holds it, is #384.

## CockroachDB's differences from PostgreSQL

CockroachDB reads PostgreSQL's SQL, and `filter.CockroachDialect` renders what it answers differently so that a request returns what it returns on PostgreSQL, or refuses it. Each difference, how parse renders or refuses it, and the test that holds it, is in [`parsecrdb`'s table](../parsecrdb/README.md#differences-from-postgresql):

- string order by code point, a linguistic-collation column read by code point too, and case-insensitive columns declared `STRING COLLATE "und-u-ks-level2"`;
- `$ilike` lower-cases both sides as the other providers fold them;
- NaN orders after `+Infinity`;
- a sort that includes a nullable, float, decimal or expression key is served by no CockroachDB index, so each page sorts the rows its filter selects;
- `float32` terms facets refused;
- JSON documents compared in PostgreSQL's canonical number form, with exponents bounded to ±100000;
- containment served by an inverted index;
- MAC addresses stored as `STRING`, networks as `INET`, intervals read as ISO 8601 text, timestamps at microseconds rounded half up;
- geo filters decided in exact SQL, native geo storage refused;
- `SERIALIZABLE` transactions with retries, and follower reads.

## Choosing

- The data must outlive the process, or several processes share it: PostgreSQL, or SQLite at a file path for one process.
- The process has no filesystem or may load no driver (a WebAssembly module under WASI, a sandbox), or every test should run without a database: memory. Its tables hold at most `max_rows` rows each, so size it from the largest table the process holds.
- Requests need full-text search, computed columns, the application's own SQL or SQL a handler composes (`ListQuery`, the builders): SQLite, PostgreSQL or CockroachDB.
- The data must survive a node's or a region's failure, or writes must scale past one server: CockroachDB. Its updates retry serialization failures themselves, but a handler that runs updates in its own transaction must be able to run that transaction again.
- One binary that runs on any of them, chosen by its configuration: link each provider's module and pass each `Choice` to `parseprovider.Open` (the [server example](../examples/server/README.md) links all three).

Where the providers differ in what a request returns — text order, timestamps, empty facets, isolation — the [memory provider's semantics](../parsememory/README.md#semantics), [backend semantics](queries.md#type-capabilities) and each provider's README say how, and why it is not a defect.
