# Choosing a provider

[Package overview](../README.md)

A provider is the database every resource built on it runs on, chosen once at startup. The providers are alternatives with one API for different runtime requirements: an application opens one, builds its resources on it, and serves every request from it. Nothing in parse layers one provider over another, runs two side by side for one resource, or moves data between them; an application that needs its data in another provider moves it itself. Each provider is a module of its own, released with parse at one version, so a binary carries only the drivers of the providers it links; [`parseprovider`](../parseprovider/README.md) opens the one a configuration names among those.

## Which provider serves which requirement

| | Memory | SQLite | PostgreSQL | CockroachDB |
|---|---|---|---|---|
| Module | [`parsememory`](../parsememory/README.md) | [`parsesql`](../parsesql/README.md) | [`parsepgx`](../parsepgx/README.md) | Planned (#394) |
| Opened by | `parsememory.Open(ctx, parsememory.Config)` | `parsesql.Open(ctx, parsesql.Config)`, or `parsesql.New` on a `*sql.DB` | `parsepgx.Open(ctx, parsepgx.Config)`, or `parsepgx.New` on a `*pgxpool.Pool` | `parsepgx.Open` refuses `cockroach://` and `crdb://` |
| Serves | A process whose data lives and dies with it: tests, embedded tools, WebAssembly, demonstrations | One process with its own database: in memory, or a file | A service on a database server, several replicas on one database | A distributed SQL cluster |
| Data outlives the process | No | With a file DSN | Yes | Yes |
| Schema | Declared by the resources from their types | The application's | The application's | The application's |
| Runs without a filesystem or driver | Yes: `GOOS=wasip1 GOARCH=wasm`, no directory preopened | No | No | No |
| Concurrency | Reads never wait; one writer at a time | One writer at a time (`_txlock=immediate`) | Row locks | Decided in #394 |
| Bound on its size | `max_rows` per table | The disk | The server | The cluster |
| Driver linked | None | `modernc.org/sqlite` (pure Go) | `github.com/jackc/pgx/v5` | Decided in #394 |

## Capabilities

Every provider runs the same requests through the same resource API, and parse's database corpus ([`internal/corpus`](../internal/corpus/)) holds each to the same assertions: `TestCorpus` in [`parsememory`](../parsememory/corpus_integration_test.go), [`parsesql`](../parsesql/corpus_integration_test.go) and [`parsepgx`](../parsepgx/corpus_integration_test.go). The memory provider runs every case that does not need SQL and skips each that does, naming why. An operation a provider does not support is refused before anything runs, with an `*parse.UnsupportedError` naming the provider and the operation (`errors.Is(err, parse.ErrUnsupported)`). Each refusal below links the test that holds it.

| Capability | Memory | SQLite | PostgreSQL |
|---|---|---|---|
| Lists: filters, sorts, keyset pages both ways, counts, terms and range facets, includes, field masks | Yes, evaluated in Go (`filter.Evaluate`) | Yes | Yes |
| Relation and membership filters, relation facets, governed lists by row tenant | Yes, resolved through lookups of the related tables | Yes | Yes |
| Server policies of field constraints | Yes | Yes | Yes |
| Server policies holding raw SQL (`filter.PolicyConstraint.RawSQL`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes |
| Updates and batches: JSON Patch, Merge Patch, `SkipUnchanged`, stamps and counters, membership changes | Yes, applied to the stored values (`patch.ComposedPatch.Apply`) | Yes | Yes |
| `StampSQL` (a stamp the database's clock sets) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes |
| Full-text search (`search`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Phrase search, ASCII case folding | Full-text search |
| Computed columns (`parse.ReadExpr`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes, an expression its dialect reads ([`TestReadExpr_RefusedDialect`](../read_expr_test.go)) | Yes, likewise |
| SQL builders (`BuildList`, `BuildFacets`, `IncludeQueries`, `Page`, `PagePointers`, `ListQuery`, `BuildUpdate`, `BuildUpdateBatch`) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes ([`TestCapabilities_SQLProvidersSupportEvery`](../capability_test.go)) | Yes |
| `Resource.Query` (the application's own statement) | Refused: [`TestCapabilities_RefuseWhatNeedsSQL`](../parsememory/parsememory_test.go) | Yes | Yes |
| Geo filters on a JSONB point | Yes (`filter.Evaluate`) | Yes, through `parsesql`'s functions | Yes, with PostGIS |
| Native `geography` / `geometry` storage | Refused, E2115: [`TestEvaluateRefusals`](../filter/evaluate_test.go) | Refused, E2115: [`TestGeoSQL_SQLite_NativeStorage`](../filter/geo_test.go) | Yes, with PostGIS |
| One snapshot per list (`parse.OneSnapshot`): page, total, facets and includes | Every list, asked or not ([`TestConcurrentUpdates_ListsReadOneState`](../parsememory/concurrency_test.go)) | A read transaction on one connection, or any transaction the resource runs in ([`TestOnDisk_OneSnapshot`](../parsesql/ondisk_integration_test.go)) | `REPEATABLE READ READ ONLY` in the list's own batches, or a transaction at `REPEATABLE READ` or `SERIALIZABLE`; refused at `READ COMMITTED` with `parse.ErrSnapshotIsolation` ([`TestList_OneSnapshot`](../parsepgx/parsepgx_integration_test.go)), and behind PgBouncer in statement pooling mode with `parse.ErrUnsupported` ([`TestPgBouncer_StatementModeRefusesTransactions`](../parsepgx/pgbouncer_integration_test.go)) |
| The application's writes in parse's transaction | `parsememory.Tx` on a `Txn` | `parsesql.Tx` on a `*sql.Tx` | `parsepgx.Tx` on a `pgx.Tx` |
| `parse.ErrCommitUnknown` (a commit that went unanswered) | Never: the commit runs in the process | Never: SQLite's commit always answers | Possible ([`commit_test.go`](../parsepgx/commit_test.go)) |

CockroachDB is not a provider yet: `parsepgx.Open` refuses its URL schemes ([`TestOpen_RefusesNamingTheSetting`](../parsepgx/open_test.go)), and a `postgres://` URL to a CockroachDB cluster opens the PostgreSQL provider, whose collation check fails. Its provider is planned in #394. The full matrix of every capability against every provider, each with the test that holds it, is #384.

## Integer storage

Every provider stores an integer within the 64-bit signed range, int64: SQLite's `INTEGER` is a 64-bit signed value, the memory provider stores an `int64` (`core.StorageValue`), and on PostgreSQL declare an integer field's column `smallint`, `integer` or `bigint`, the widest its Go kind needs. A `uint64` field holds `0` to `math.MaxInt64` on every provider; a `numeric(20)` column under it gains nothing, since parse refuses a value above int64 before any statement runs (`core.ErrIntegerBeyondStorage`), as a value no row holds:

| Where the value comes from | Refusal |
|---|---|
| A filter operand, alone or in a set | E2073 naming the field, the request's; an integer array's `$contains` operand is E2073 when the filter is parsed, since an array's elements read as JSON's portable integers |
| A patch value, an array element or an appended one included | E2077 naming the path, the request's |
| A cursor's bound | E2082, the invalid cursor: every bound is a stored value, so parse minted no cursor holding it |
| A target key (`ByID`, `ByKeys`, a batch row's key) | `parse.ErrKeyInvalid`, the caller's |
| An item route's key text (`ParseKey`) | `parse.ErrNoSuchKey`: no row has that key |
| `Scope.Tenant` | `parse.ErrTenantInvalid`, the server's |

A JSON path's number is a document member, which no integer column holds: PostgreSQL compares it as `numeric` and `filter.Evaluate` exactly, so a `uint64` path operand above int64 filters there, while SQLite's driver binds no integer above int64, so on SQLite it is E2073 too. [`IntegersBeyondStorage`](../internal/corpus/values.go) holds a filter, a write and a cursor to these refusals on every provider.

## Reserved column names

Column names beginning with `parse__` (`filter.ComputedColumnPrefix`), in any case, are reserved on every provider: the SQL providers' include and expansion statements name the columns they compute with it (`parse__target`, `parse__owner`, `parse__rank`, `parse__more`), and a resource declares the same columns on whichever provider it runs. `NewResource` refuses a field whose column begins with the prefix, naming the field and the column ([`TestNewResource_RefusesTheComputedColumnPrefix`](../resource_test.go)), and `filter.BuildExpandQuery` refuses to read a column of such a name. parse never reads the catalog, so it cannot refuse a column of the table that no field declares; such a column, unread, never reaches an include or an expansion, which read the related rows' columns the resource reads and nothing else ([`ExpandReads_TableColumnsOfComputedNames`](../internal/corpus/pair_reads.go)).

An expansion computes the related rows' columns, a computed column (`ReadExpr`) among them, as the target's own statements do: its bare column names, a system column (`"<table>".xmin`) and the whole row (`to_jsonb("<table>")`) read the related table, whichever relation reaches it and whatever columns the owner's table or the junction share with it ([`ExpandReads_TermsReadTheTableAlone`](../internal/corpus/pair_reads.go)). On PostgreSQL a has-many's columns are computed in the subquery that reads each owner's first rows, from the table alone; a many-to-many's and a belongs-to's, and every relation's on SQLite, beside the pairs, whose computed columns alone stand beside the table there. A computed column of those that reads a table column of a reserved name bare (`parse__more`) is ambiguous (SQLSTATE 42702 on PostgreSQL), which is one more reason not to name a column with the prefix.

## Choosing

- The data must outlive the process, or several processes share it: PostgreSQL, or SQLite at a file path for one process.
- The process has no filesystem or may load no driver (a WebAssembly module under WASI, a sandbox), or every test should run without a database: memory. Its tables hold at most `max_rows` rows each, so size it from the largest table the process holds.
- Requests need full-text search, computed columns, the application's own SQL or SQL a handler composes (`ListQuery`, the builders): SQLite or PostgreSQL.
- One binary that runs on any of them, chosen by its configuration: link each provider's module and pass each `Choice` to `parseprovider.Open` (the [server example](../examples/server/README.md) links all three).

Where the providers differ in what a request returns — text order, timestamps, empty facets, isolation — the [memory provider's semantics](../parsememory/README.md#semantics), [backend semantics](queries.md#type-capabilities) and each provider's README say how, and why it is not a defect.
