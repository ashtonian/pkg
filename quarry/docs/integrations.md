# Integrations

[Package overview](../README.md)

## Ownership

quarry validates requests, compiles them under the server's scope, and runs them on the provider the application opened. It does not create tables, migrations or indexes, authenticate callers, retry writes (but for the CockroachDB provider, which runs a write in a transaction of its own again after a serialization failure: [CockroachDB](#cockroachdb)), or emit audit events. Choose the smallest entry point your application needs.

| Existing application | Use |
|---|---|
| A resource API: lists, gets and writes | A provider (`quarrysql.Open`, `quarrypgx.Open`, `quarrycrdb.Open` or `quarrymem.Open`, or `quarryprovider.Open` to choose one by configuration), `quarry.New[T](provider, table)`, then `exchange.Routes` mounted by `quarryhttp`, or `List`, `Get`, `Create`, `Replace`, `Update`, `Delete` and `Restore` from handlers of its own ([Serving over HTTP](#serving-over-http)) |
| A router other than `net/http`'s, or an encoding beside JSON | A binding of its own over `exchange.Routes`, or `quarryhttp.WithCodec`, held to the contract by `exchangetest.Check` ([Another router](#another-router), [Another encoding](#another-encoding)) |
| Entity-tags and conditional writes | `exchange.WithTagger` with `rowtag.Version`, `rowtag.Digest` or a tagger of its own ([Entity-tags](#entity-tags)) |
| A typed repository with its own statements | `Resource.QueryStatement` with `Columns`, or `ListQuery` / `ListPlan.Fragment` to compose the request into its SQL |
| Writes of its own that must commit with quarry's | `Provider.Begin`, or its own transaction through `quarrysql.Tx` / `quarrypgx.Tx` / `quarrycrdb.Tx` / `quarrymem.Tx`, then `Resource.In` ([Transactions](#transactions)) |
| A read-modify-write that runs again when the database aborts it | `Provider.Transact`, with `ForUpdate` reads ([Concurrency](writes.md#concurrency)) |
| An existing SELECT or UPDATE builder | `filter.NewSQLBuilder` and placeholder offsets |
| Rows held in the process, with no database | The memory provider (`quarrymem.Open`): the resources declare its tables and every request is evaluated in Go ([Memory](#memory)) |
| A non-SQL store of its own | Parsed filters with `filter.Evaluate` ([evaluating outside SQL](queries.md#evaluating-outside-sql)); typed patch application where supported |
| A generated API | Generate tags/schemas once, then call the same public parser APIs |
| A UI that builds filters dynamically | Schema registry plus the TypeScript validator/client |
| A generated client SDK | Its types and a thin binding over the TypeScript SDK or `quarry/client` ([generated SDKs](../sdk/ts/docs/generated-sdks.md)) |

## Providers

A provider is the database every resource built on it runs on: SQLite, PostgreSQL, CockroachDB or the process's own memory, one API on each, chosen once at startup. They are alternatives for different runtime requirements — an embedded file or in-memory database, a server, a distributed cluster, or tables that live and die with the process — never layered or run side by side, and nothing moves data between them ([choosing a provider](providers.md)). Each provider is a module of its own, released with quarry at one version, that owns its settings and how it opens: [`quarrysql`](../quarrysql/README.md) (`quarrysql.Config`, `quarrysql.Open`), [`quarrypgx`](../quarrypgx/README.md) (`quarrypgx.Config`, `quarrypgx.Open`), [`quarrycrdb`](../quarrycrdb/README.md) (`quarrycrdb.Config`, `quarrycrdb.Open`) and [`quarrymem`](../quarrymem/README.md) (`quarrymem.Config`, `quarrymem.Open`). An application requires the module of each provider it runs on, so a binary carries only those drivers. One that runs on any of them, chosen by its configuration, links each and opens the one named through [`quarryprovider`](../quarryprovider/README.md):

```go
// settings loaded with github.com/ashtonian/pkg/config: the provider's name,
// and each provider's own settings.
db, err := quarryprovider.Open(ctx, settings.DB.Provider,
	quarrysql.Choice(settings.DB.SQLite), quarrypgx.Choice(settings.DB.Postgres),
	quarrycrdb.Choice(settings.DB.CockroachDB), quarrymem.Choice(settings.DB.Memory))
defer db.Close()
devices, err := quarry.New[Device](db.Provider(), "devices", quarry.TenantColumn("tenant_id"))
```

An application that opens its database itself hands it to the provider package instead: `quarrysql.New(ctx, *sql.DB, opts...)`, `quarrypgx.New(ctx, *pgxpool.Pool, opts...)` or `quarrycrdb.New(ctx, *pgxpool.Pool, opts...)`. Each checks the database once as it opens — SQLite's release (`quarrysql.MinSQLiteVersion`), PostgreSQL's product and collation, CockroachDB's product — so a database a plan cannot run on fails at startup rather than on the first request.

### PostgreSQL

[`quarrypgx`](../quarrypgx/README.md) is the PostgreSQL provider on a `*pgxpool.Pool`. The [example server](../examples/server/README.md) is the complete recipe on `net/http`, its resources declared once and served on PostgreSQL as on every provider; its walkthrough runs there in CI. Its options are the string collation (`quarrypgx.Collation`, `pg_c_utf8` by default, `filter.CollationC` on PostgreSQL 14–16), the largest `$in` set a jsonb path compares by containment (`quarrypgx.ContainmentMaxValues`), the settle timeout (`quarrypgx.SettleTimeout`), the bound on a read of the catalog (`quarrypgx.CatalogTimeout`), which `Provider.Check`, called in `main` once the resources are built, runs to hold each resource's declared column types to the schema ([the catalog check](operations.md#the-catalog-check)), and the retry policy (`quarrypgx.Retries`, `max_attempts`). By default a transaction PostgreSQL aborts (`40001` under `REPEATABLE READ` or `SERIALIZABLE`, or a deadlock's `40P01`) returns `quarry.ErrSerialization` at once; a policy of more than one attempt runs a write in a transaction of its own, a one-snapshot list and a `Provider.Transact` function again from its start, as `quarrycrdb` does by default ([retries](../quarrypgx/README.md#retries)).

Every plan argument that carries a field's value is a `string`: its canonical text, but a float as the shortest text that reads back as the same float64 (a `float32`'s widened value), or for a set or an array one array literal of its elements' texts, each as the value alone binds, written as PostgreSQL writes an array (`{a,"b c","d\"e"}`), which PostgreSQL reads as the type of the column it is compared with or written to, or as the cast the statement gives it where no column types it (`::jsonb`, `::numeric`, `::double precision`). So every pgx `QueryExecMode` the pool's configuration selects — including `QueryExecModeExec` and the simple protocol — runs them, and the column's own input reads each value, whatever type the column has (a date or an integer a text column holds). Arguments the application writes with its own SQL (a policy's `RawArgs`, `Resource.QueryStatement`'s) bind as given. Interpolating values into SQL defeats parameterization; `pgx.NamedArgs` rewrites whole statements and is not a replacement for the plans' positional arguments.

### CockroachDB

[`quarrycrdb`](../quarrycrdb/README.md) is the CockroachDB provider on a `*pgxpool.Pool`, over the pgx transport `quarrypgx` uses; the example server's handlers serve on it unchanged. Its options are the largest `$in` set a JSONB path compares by containment (`quarrycrdb.ContainmentMaxValues`), the settle timeout (`quarrycrdb.SettleTimeout`), the bound on a read of the catalog (`quarrycrdb.CatalogTimeout`, as on PostgreSQL) and the retry policy (`quarrycrdb.Retries`). CockroachDB runs every transaction `SERIALIZABLE` and aborts one it cannot order with `40001`: a write in a transaction of its own (a create, replace, update, delete or restore, or a batch) runs again from its start, up to `max_attempts` attempts with a jittered wait between them, and its result is the attempt that committed; a write in the application's transaction returns `quarry.ErrSerialization` at once, with the transaction aborted ([Transactions](#transactions)). `quarrycrdb.FollowerRead` begins a read-only transaction at a snapshot in the past that the nearest replica serves, for lists; a write in it is refused. Where CockroachDB answers differently from PostgreSQL, the dialect renders PostgreSQL's answer or refuses the request ([differences](../quarrycrdb/README.md#differences-from-postgresql)). Its plan arguments are PostgreSQL's: each field value a `string`, a set or an array one array literal.

### SQLite

[`quarrysql`](../quarrysql/README.md) is the SQLite provider on a `*sql.DB` of `modernc.org/sqlite`. The [example server](../examples/server/) runs on it by default: its [handlers](../examples/server/server.go) demonstrate combined and relation filters, list pages, schema discovery, facets, and merge patches under an authenticated tenant scope, and its tests execute the requests against SQLite and every other provider.

SQLite has no row lock, so a write that reads before it writes holds its targets only while it holds the write lock from its read to its write. The provider begins the transactions it settles itself with `BEGIN IMMEDIATE`; `database/sql` begins the application's own in the mode the connection string names, and `quarrysql.Open` opens the database with `_txlock=immediate` and a busy timeout, so a second writer waits for the first rather than failing with `SQLITE_BUSY`, and with foreign keys enforced (`_pragma=foreign_keys(1)`), which carry out a has-many's `OnDelete` and which SQLite leaves off. A database opened by hand needs all three, and a file database WAL mode (`sql.Open("sqlite", "./app.db?_journal_mode=WAL&_txlock=immediate&_busy_timeout=5000&_pragma=foreign_keys(1)")`), one connection for `:memory:`, which is a database per connection, and `quarrysql.Register()` before it opens one: SQLite plans compare decimals, bound an int or float path's number members and decide geo filters through the functions it registers ([`quarrysql` functions](../quarrysql/README.md#functions)). [SQLite configuration](../quarrysql/README.md#sqlite-configuration) covers the journal mode, the busy timeout, the transaction mode, foreign keys and backups, each with the test that holds it.

### Memory

[`quarrymem`](../quarrymem/README.md) is the provider that holds its tables in the process: no database, driver or file, so it runs under `GOOS=wasip1` and in any test without a server. Building a resource on it (`quarry.New`) declares the resource's table, its key, every column of its type and the pair table of each many-to-many relation it filters by or patches; the application then writes rows with `db.Put(ctx, table, rows...)` and `db.Delete(ctx, table, keys...)`, or in a transaction of its own (`db.Begin`, bound to its context as a `database/sql` `Tx` is, then `quarrymem.Tx(txn)` for `Resource.In`). The [example server](../examples/server/) runs on it with `QUARRY_SERVER_DB_PROVIDER=memory`, seeded through `Put`.

Each request is evaluated in Go over one published snapshot of the tables, under the rules the SQL dialects render (`filter.Evaluate`), and each update runs under the one writer, deciding what the SQL providers' statements decide in their order. A list's page, count, facets and includes come from one snapshot, as a REPEATABLE READ transaction would read them. What needs SQL is refused before it runs (`quarry.ErrUnsupported`): `QueryStatement`, the SQL builders, search, computed columns, `StampSQL` and raw SQL policies. Each table holds at most `max_rows` rows (`quarrymem.ErrRowLimit`), and nothing outlives the process. [Its semantics](../quarrymem/README.md#semantics) lists where it differs from the SQL providers.

Each provider has its own capabilities as well as its own SQL. Read [choosing a provider](providers.md) and [backend semantics](queries.md#type-capabilities), especially case folding ([search folds](capabilities.md#search-folds)), stemmed search, and geo differences. A custom SQL expression must be appropriate for the provider's database.

## Serving over HTTP

`exchange.Routes(devices, scopeOf)` builds the routes of every verb the resource declares (`quarry.Operations`), each run under the scope `scopeOf` gives the request, and a binding mounts them: `quarryhttp` on a `ServeMux` ([HTTP contract](http-errors.md)). Each route is the steps below, which a handler of the application's own takes the same way.

For lists:

1. The list route decodes the query string (`exchange.ParseQuery`), or reads the body of a `POST` to `{collection}/query`, and `devices.ParseList` (`ParseListPost`) validates the JSON and flat filters, sort, cursor, page size, total, facets and includes.
2. `devices.List(ctx, req, quarry.Scope{Tenant: tenant})` compiles it under the server's tenant, policy and deleted-row decision (`BuildList`), sends the page, count and facet statements together — one `pgx.Batch` on PostgreSQL — scans the rows through the [row contract](#row-contract), builds the page with its cursors, then reads the includes for the page's keys through `Page.SetInclude`. The page carries `page_info.total_count`, `facets` and `_relations` as the request asked. A list for no rows (`page_size=0`) answers its facets and total alone, reading no page; on the server, `devices.Facets(ctx, req, scope)` counts a facets request (`ParseFacets`) the same way.

On the SQL providers each statement reads its own snapshot, so a write that commits between them can make the total, a facet or an include disagree with the page. When they must describe exactly the page's rows, list with `devices.List(ctx, req, scope, quarry.OneSnapshot())`, which reads every part from one snapshot: a `REPEATABLE READ READ ONLY` transaction on PostgreSQL whose `BEGIN` and `COMMIT` ride in the list's own batches, a read transaction on one connection on SQLite, and the published snapshot every list reads on the memory provider. In a transaction ([Transactions](#transactions)) it reads there when the transaction holds one snapshot for its life — any SQLite or memory transaction, a PostgreSQL one at `REPEATABLE READ` or `SERIALIZABLE` — and is refused with `quarry.ErrSnapshotIsolation` at PostgreSQL's `READ COMMITTED`, which `Provider.Begin` gives, before any row returns. Give the request context a deadline.

For updates, the item route is `PATCH /api/devices/{id}`, a wildcard per key column in key order (`{warehouse_id}/{sku}` for a key of two). An item URL carries a path segment per key value, each escaped on its own (`/stock/w1/a%2Fb` for the key `("w1", "a/b")`), as `client.ItemPath(key...)` writes it, and the route reads each, unescaped, as its column's text (`devices.ParseKey(texts...)`); a text its column cannot hold is `quarry.ErrNoSuchKey`, a row not found (404 E2101). The batch route reads each `id[]` the same way and targets the rows with `quarry.ByKeys(keys...)`. Then `devices.ParsePatchRequest(contentType, body)` (the body bounded, its grammar named by its `Content-Type`: [reading a patch request](patches.md#reading-a-patch-request)) and `devices.Update(ctx, patch, quarry.ByKey(key), scope)` applies the scoped `UPDATE … RETURNING`. Its `quarry.UpdateResult` holds the target rows as the update left them: `Changed`, the rows whose columns it wrote, and `Unchanged`, the rows it left — every row of an empty or relation-only patch, and under `quarry.SkipUnchanged()` the rows the patch already described ([Skipping unchanged rows](patches.md#skipping-unchanged-rows)). Neither holding a row means not found. A patch that changes relations runs the owner statement and the membership changes for the rows it matched in one transaction (a savepoint in the resource's transaction, under `In`), and `RelationRows` counts the junction rows they deleted and inserted. `devices.UpdateBatch(ctx, rows, scope, limits)` applies a [varied batch](operations.md#varied-native-update-batches) in one transaction.

The other write routes read their body as the update route does, bounded by the resource's `WriteBodyLimit` and named by its `Content-Type`, and run under the same scope ([Writes](writes.md)):

- **Create**, `POST /api/devices` with one object or an array: `devices.ParseCreateRequest(contentType, body)`, then `devices.Create(ctx, reqs, scope)`, which composes each row with its defaults, key, tenant and stamps and inserts them in one transaction, all or none. One row's answer carries its `Location`, and its `ETag` under a tagger.
- **Replace**, `PUT /api/devices/{id}` with the row whole: `devices.ParseReplaceRequest(contentType, body)`, then `devices.Replace(ctx, req, key, scope)`, which writes every member the body writes and resets every member it leaves out. A member the replace holds (the key, the lifecycle columns, a read-only or create-only field) may be left out, or carry its stored value; another value is 409 E2092.
- **Delete**, `DELETE /api/devices/{id}` or the batch's `id[]`: `devices.Delete(ctx, target, scope)`, which stamps the deleted column on a resource that declares `DeletedColumn` and removes the rows otherwise, with their pairs.
- **Restore**, `POST /api/devices/{id}/restore`: `devices.Restore(ctx, quarry.ByKey(key), scope)`, which clears the deleted column.

A failed statement is a `*quarry.StatementError` naming the resource's table and the statement (`page`, `owner`, `commit`, …) with the driver's error as its cause. A write's error means nothing it wrote is kept, except `quarry.ErrCommitUnknown`: the `COMMIT` went unanswered and may have been applied, so read before retrying. `quarry.ErrSerialization` is a transaction the database aborted to keep transactions serializable (PostgreSQL's and CockroachDB's `40001`, PostgreSQL's deadlock `40P01`): nothing was kept, and running the whole transaction again may succeed.

### Another router

`exchange.Routes` and `exchange.SchemaRoutes` hold the contract without an HTTP stack: each `exchange.Route` is a method, a path below where it is mounted (`{id}`, `{warehouse_id}/{sku}/restore`), its parameters' names in order, the most body bytes it reads, and `Serve`, a function from an `exchange.Request` to an `exchange.Response`. `quarryhttp`'s `Binding.Mount` registers them on any router with `ServeMux`'s `Handle(pattern, handler)` and pattern syntax. A binding for another router registers each route under that router's syntax and, per request, does what `quarryhttp` does:

1. Read the request into `exchange.Request`: the method, the collection's path as the client spelled it, each path parameter unescaped on its own, the query through `exchange.ParseQuery` (refused whole as E2067, never partly dropped), the header fields, and the body, read to one byte past `Route.BodyLimit` so the route refuses a longer one, as JSON text with its JSON media type.
2. Call `route.Serve`. An answer with no error is sent; an error with no answer is the application's to answer (its scope function's 401 or 403); an answer and an error is a server failure the route answered without disclosing it, to send and report.
3. Send the `exchange.Response`: the contract's header fields (`ResponseHeader.All()`), then the status, then the body as `encoding/json` writes it, or as it is for `exchange.JSONText`.

`exchangetest.Check` replays the recorded exchanges of `testdata/sdk_wire.json` through the binding and compares each status, contract header field and decoded body with the recording; `exchangetest.Router` is the reference binding with no HTTP stack, and `exchangetest.Handler` adapts any `net/http` handler for it ([exchangetest](../exchange/exchangetest/README.md)).

### Another encoding

JSON is always spoken. `quarryhttp.WithCodec(codec)` adds an encoding whose codec carries the JSON data model: `Encode` writes what `encoding/json` writes for a value, field masks and `json:"-"` included, and decoding into a `*json.RawMessage` gives the document's JSON text. A request body in the codec's media type is carried to JSON text before the route reads it, `application/merge-patch+<subtype>` and `application/json-patch+<subtype>` with it; an answer is written in the encoding the request's `Accept` prefers, JSON winning a tie, with `Vary: Accept` ([encodings](../quarryhttp/README.md#encodings)). `httpx/codec/msgpack` is one such codec, which the [example server](../examples/server/README.md) speaks. `exchangetest.Check` in the codec holds it to the contract: a codec that reflects over Go structs, or carries a number through `float64`, fails it.

### Entity-tags

`exchange.WithTagger(tagger)` names each row's state: a get and a one-row create, replace, patch or restore send it as the `ETag`, a get whose `If-None-Match` names it is 304, and a one-row replace, patch or delete under `If-Match` reads the row under its lock in a transaction of its own, compares the tag, and only then writes, 412 E2094 otherwise ([conditional requests](../exchange/README.md#conditional-requests)). `exchange.RequirePreconditions()` refuses such a write without `If-Match` (428 E2095).

- `rowtag.Version(res)` tags a row by its `quarry.VersionColumn`, which every write that changes the row or its memberships counts, reading nothing beside the row. A key deleted and created again starts again at 1, so where keys are reused tag with `rowtag.Digest`.
- `rowtag.Digest(res, opts...)` tags a row by a digest of every column a get answers and of the keys each `Writable` many-to-many relation relates it to, read beside the row, and needs no column of its own. A row relating more than `rowtag.WithMaxKeys` keys of a relation has no tag. `rowtag.ExcludeServerFields()` leaves `quarry:"server"` fields out, for responses that leave them out too; behind exchange's routes, which send them, a change confined to them would answer 304 for a changed body.
- A tagger of the application's own implements `exchange.Tagger[T]`: `Reads`, the get options a row is read with for the tag to name it (none for the columns alone), and `Tag(row)`, the same text for every read of one state and another for another state, or `exchange.ErrNoTag` when the read does not hold what the tag needs. `exchange.TagFunc[T]` adapts a function of the row's columns. An application that already tags its rows returns its own, so the tags its clients and caches hold stay valid.

## Transactions

A resource runs each `List`, `Facets`, `Get` and `QueryStatement` in its own statements and each write (`Create`, `Replace`, `Update`, `UpdateBatch`, `Delete`, `Restore`) in a transaction of its own. To commit quarry's writes with the application's, run the resource in one transaction:

```go
tx, err := db.Provider().Begin(ctx) // or quarrysql.Tx(sqlTx), quarrypgx.Tx(pgxTx), quarrycrdb.Tx(pgxTx), quarrymem.Tx(txn): the application's own
defer tx.Rollback(ctx)              // nil once committed
scoped, err := devices.In(tx)
res, err := scoped.Update(ctx, patch, quarry.ByID(id), scope)
// … the application's own statements in the same transaction …
err = tx.Commit(ctx)
```

`In` returns a view of the resource for the transaction's life: it parses and builds as the resource does, and declares no relation. A write in it runs under a savepoint, so a failed write leaves the transaction as it was and usable, with one exception: on CockroachDB, `quarry.ErrSerialization` in a transaction that has read or written before the write means the database aborted the whole transaction, and refuses the rollback to the savepoint, which the error joins, so roll the transaction back and run it again from its start; a write that is the transaction's first statement leaves it usable there too ([`quarrycrdb` transactions](../quarrycrdb/README.md#transactions-and-retries)). No provider runs a write in the application's transaction again itself; `Provider.Transact` runs the application's whole transaction again instead, under the provider's retry policy ([transactions run again](writes.md#transactions-run-again)). A transaction another provider began, or a wrapped one of another kind of provider, is `quarry.ErrProviderMismatch`; a wrapped transaction of the right kind must be on the provider's database, which a SQL driver cannot tell; the memory provider refuses a `Txn` of another database. `Provider.Begin` waits under the context for what the transaction runs on, so the wait keeps the context's deadline: a pool connection and its `BEGIN` on `quarrypgx` and `quarrycrdb`; a connection on `quarrysql`, which then begins `BEGIN IMMEDIATE` past the context's cancellation, the busy timeout bounding its wait for the write lock ([SQLite configuration](../quarrysql/README.md#sqlite-configuration)); the writer on `quarrymem`. On every provider the transaction, once begun, is not bound to the context's cancellation: it lasts until `Commit` or `Rollback`, so the handler that settles it decides what it keeps, and each statement in it runs under the context its own call is given. The memory provider's `db.Begin` is the bound alternative: its `Txn` rolls back once its context ends, as `database/sql` rolls back a `BeginTx` transaction.

Generated query code joins the same way. sqlc's `New(tx)` takes the `pgx.Tx` or `*sql.Tx` the application wrapped with `quarrypgx.Tx` or `quarrysql.Tx`, so its statements and the resource's run on one connection and commit together. Commit through quarry's `Tx`: on PostgreSQL its `Commit` reports a COMMIT that went unanswered as `quarry.ErrCommitUnknown`, where pgx's own returns the driver's error alone. The [sqlc guide](sqlc.md#one-pool-one-transaction) covers the composition, and the [sqlc example](../examples/sqlc/README.md) runs it on PostgreSQL and SQLite.

## Row contract

A row scans into the resource's type by column, never by position or by a driver's name mapping, which can disagree with the column a field compiles to: each column into the field the resource compiled it from, a stored document decoded with presence and key checks, SQLite's JSON and timestamp text decoded; fields of columns `quarry.ReadColumns` leaves out stay zero, and a `quarry.ReadExpr` column scans its expression's value. A statement of the application's own over the table selects `devices.Columns()`, in that order, and reads its rows through `devices.Query(ctx, quarry.Statement{SQL: …, Args: …})`; one it runs on its own driver scans each row through `devices.RowScanner()`.

## TypeScript client

The [TypeScript SDK](../sdk/ts/README.md) provides `createClient`, `filter`, schema discovery, client-side validation, cursor pagination, facets, the reads and writes of a row (get, create, replace, Merge Patch, delete, restore, and their batches) with their ETags, and a typed request method for a server's own routes. See its README for package setup, every client option, endpoints, and complete examples.

```typescript
import { createClient, filter } from "@ashtonian/quarry";

interface Product {
  id: string;
  name: string;
  price: number;
}

const products = createClient({
  baseURL: "https://api.example.com",
  validateBeforeSend: true,
}).resource<Product>("products");

const page = await products.list({
  filter: filter<Product>().where("price", { $lt: 20 }).build(),
  sort: "name",
  pageSize: 25,
});
console.log(page.items);
```

The client needs a server that implements the [HTTP contract](http-errors.md). It does not turn arbitrary endpoints into that contract. Schema validation is a convenience, never authorization: the Go server remains authoritative. Client patch validation covers the advertised path, value, enum, bounds, numeric-kind, relation and element metadata. Server authorization and runtime constraints remain authoritative; JavaScript validation does not replace backend execution contracts. JavaScript numbers cannot represent every Go integer exactly; keep that limitation in mind when designing numeric identifiers and payloads. A `NaN` or infinite number anywhere in a patch or filter, a JSON document's members included, is refused before sending (`NonFiniteNumberError`, naming the member), as Go's `encoding/json` refuses one, rather than sent as the `null` a merge patch reads as a removal.

`patch(key, input)` takes a row's key: one value, or for a key of several columns a tuple of a value per column in key order, the handle typed `resource<Stock, [string, string]>("stock")` so a key of another arity does not compile. It sends `PATCH /stock/w1/a%2Fb`, the wire form the item routes read (`Resource.ParseKey`). `patchMany`'s `id[]` holds one value per row, so it addresses only a key of one column.

A row type types a filter by its members, any operator on any member. A handle given the resource's capabilities as well, `resource<Product, string, Products>("products")` with `Products` a `ResourceCapabilities` declaration emitted from the schema document, compiles only the operators each field declares, the sortable fields, the includable relations, the facetable fields, the field mask's names, and the create and replace bodies the document's `create` and `replace` sections state ([typed resources](../sdk/ts/README.md#typed-resources)). A refusal is an `ApiError` matched by its code against `Code`'s constants, as the Go client's errors are matched against `client.Code`. The declaration is a compile-time copy of the document; the server validates every request against the document it serves.

The SDK binds every route `exchange.Routes` and `exchange.SchemaRoutes` build. `get` resolves the row with its `etag`, the answer's `ETag`, and `replace`, `patch` and `delete` take it back as `ifMatch`, so a write lands only on the state it was decided on (412 otherwise); `create` and `replace` bodies are validated against the document's `create` and `replace` sections under `validateBeforeSend`, held to the same corpora as the Go parsers ([reads and writes of a row](../sdk/ts/README.md#reads-and-writes-of-a-row)). A server's own routes, an action on a row among them, are reached with `request`, through the client's transport, payload encoder and error decoding: `client.request(method, path, opts)` sends to any path below `baseURL`, a handle's `request(method, { key, path, query, body })` to its collection or to a row's path, a segment per key value as `patch` writes it. The caller states the response and body types, and `response: "none"` reads a 204 as `undefined` ([other routes](../sdk/ts/README.md#other-routes)). A generated TypeScript SDK keeps its types and a binding per operation and takes the client, the resource methods, `request`, the errors, iteration and validation from the package: [generated SDKs](../sdk/ts/docs/generated-sdks.md). A generated Go SDK's split is in `quarry/client`'s README, [For generated SDKs](../client/README.md#for-generated-sdks).

## Go client

[`quarry/client`](../client/README.md) builds requests from Go and decodes their answers. It is a module of its own (`go get github.com/ashtonian/pkg/quarry/client@latest`) that requires nothing beyond the standard library, so a Go SDK built on it carries no server code. A catalog of typed fields per resource, usually generated, fixes each field's name, operand type and row type, so a misspelt field, a wrongly typed value and a condition on another resource's field do not compile:

```go
var Products = struct {
	Name  client.SortableText[Product]
	Price client.SortableOrdered[Product, float64]
	Tags  client.Relation[Product, Tag, string]
}{client.NewSortableText[Product]("name"), client.NewSortableOrdered[Product, float64]("price"), client.NewRelation[Product, Tag, string]("tags")}

q, err := client.ListParams[Product]{
	Filter:   client.And(Products.Price.Lt(20), Products.Tags.In("sale")),
	Sort:     client.Sort[Product]{Products.Name.Asc()},
	PageSize: 25,
}.Values()
```

A handle builds conditions of its row, `client.Cond[Product]`; a relation's `Some` and `None` take conditions of its target's row (`Tag`), and an array's take conditions on its element. quarry's root package names the same types through type aliases (`quarry.Cond`, `quarry.Field`, `quarry.And` and the rest), so server code that builds a condition builds the value the Go client sends; a to-many relation's handle and a JSON Patch operation keep their `client` names there (`client.Relation`, `client.Operation`), since `quarry.Relation` is a declared relation and `quarry.Operation` a request's kind.

Patches are a struct of `client.Nullable` members with the `omitzero` option (a merge patch), or a `[]client.Operation` (a JSON Patch, which also adds and removes relation members). The client sends only what the grammar can express and leaves every other check to the server; its tests hold it to the same filter and patch corpora as the TypeScript SDK.

The answers decode into the client's types, generic over the row type: `client.Page[Product]` for a list, `client.FacetsAnswer` for its facets, `client.Row[Product]` for a get, `client.CreateAnswer[Product]`, `client.PatchAnswer[Product]` and `client.DeleteAnswer[Product]` for the writes of one row or a batch, `client.Schema` for the schema document. A refused request reads with `client.DecodeError(status, body)`, an `*client.Error` matched with `errors.As` whose code is an `errors.Is` target (`client.CodeUnknownField`). The client's tests decode every answer this package's handlers recorded on every engine (`testdata/sdk_wire.json`, regenerated with `go test -tags=integration -run 'TestCorpus/SDKWire' ./quarrysql -update`) and encode it back unchanged. The client README's [For generated SDKs](../client/README.md#for-generated-sdks) says what a generator emits per resource.

[`quarry/client/quarryclient`](../client/quarryclient/README.md) sends those requests and decodes the answers (`go get github.com/ashtonian/pkg/quarry/client/quarryclient@latest`), over an `*http.Client` built with [`httpx`](../../httpx/README.md), which carries the credentials, retries and deadlines. A `quarryclient.Client[Product, ProductCreate, ProductPatch]` is one collection: `List` (a GET, or the same request as a POST body once the URL passes `quarryclient.Config`'s `MaxURLLength`), `Pages` (an iterator that follows the cursors), `ListInto` and `PagesInto` (the same lists with the items decoded into a projection of the row, such as a field mask's), `Facets`, `Get`, `Create`, `CreateMany`, `Replace`, `Patch`, `PatchOps`, `PatchMany`, `PatchManyOps`, `Delete`, `DeleteMany`, `Restore` and `Schema`, and `Do` for the routes the application serves beside quarry's, as the TypeScript client's `request` is. A write of one row takes `quarryclient.IfMatch(etag)`, the `ETag` its get or last write answered, and is refused with `client.CodePreconditionFailed` once another writer has changed the row. `quarryclient.Config` carries `pkg/config` tags, so the base URL and the bounds load with the application's settings. A refused request is the same `*client.Error`; a 2xx answer that is not quarry's is a `*quarryclient.ResponseError`. The example server's tests drive it on every provider.

```go
api, err := quarryclient.NewAPI(quarryclient.Config{BaseURL: "https://api.example.com/api"}, httpClient)
products, err := quarryclient.NewClient[Product, ProductCreate, ProductPatch](api, "products")
for page, err := range products.Pages(ctx, client.ListParams[Product]{Filter: Products.Price.Lt(20), PageSize: 25}) {
	// page.Items are []Product.
}
p, err := products.Get(ctx, quarryclient.Key{"p01"}, client.GetParams{})
answer, err := products.Patch(ctx, quarryclient.Key{"p01"}, ProductPatch{Price: client.Set(19.99)}, quarryclient.IfMatch(p.ETag))
```

## Custom schemas and SQL expressions

Use `core.WithGeneratorOptions` to change table/column conventions or supply a `core.SQLColumnMapper`. For lower-level control, build `filter.ResourceSchema`, sort/search schemas, and patch paths explicitly. SQL expressions supplied by your mapper are trusted application code, never request text.

Declare a value the table holds in no column with `quarry.ReadExpr`, one SQL expression per dialect, rather than a hand-written projection ([computed columns](queries.md#computed-columns)). Declare typed document paths with `Resource.WithPaths` / `filter.PathDecl` to share filter, sort, facet and cursor semantics. A manual `FieldSchema.Expr` remains trusted application code and needs a matching type and backend interpretation. Prefer an indexed column when that is the intended storage model.
