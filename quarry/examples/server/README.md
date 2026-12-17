# quarry/examples/server

Serve a seeded, tenant-scoped product API from the database its settings name: an in-memory SQLite database by default, PostgreSQL or CockroachDB. The example exercises Resource lists over each transport (a GET query string, or, for a filter too large for a URL, the same request as a JSON body in a POST to the collection's `/query` or a QUERY of the collection), relation filters (`{"supplier":{"$is":{"country":"DE"}}}`), keyset pages, schema discovery and facets; the get, replace, Merge Patch, soft delete and restore of one product, each answer naming the product's state in an `ETag` that a write's `If-Match` holds it to; and the create, Merge Patch and delete of one product or a batch. Each request is held to the tenant its bearer token names, and each create, replace and patch body to its holder's role. [`quarryprovider`](../../quarryprovider/README.md) opens the provider the `db` settings name, once at startup, among the three the binary links ([`quarrysql`](../../quarrysql/README.md) for SQLite, [`quarrypgx`](../../quarrypgx/README.md) for PostgreSQL, [`quarrycrdb`](../../quarrycrdb/README.md) for CockroachDB), and the resources run every request on it; the handlers, the resources and the answers are the same on each. It serves every route the TypeScript SDK calls ([server contract](../../sdk/ts/README.md#server-contract)) and the Go resource client [`quarry/client/quarryclient`](../../client/quarryclient/README.md) sends, a readiness probe, and the API's [OpenAPI 3.1 document](#openapi), from which a client in any language is generated.

It is also the complete recipe for serving a quarry resource over `net/http`: shared resource definitions (`internal/catalogmodel`) and their provider binding (`catalog.go`), an authenticated tenant scope (`auth.go`), and the routes [`quarry/exchange`](../../exchange/README.md) builds from them, mounted by [`quarryhttp`](../../quarryhttp/README.md) behind the bearer token check, with the application's error handling (`server.go`). The example writes no handler of its own but the readiness probe. Its [walkthrough](#walkthrough) is the README's and the tests' alike: `TestWalkthrough` runs every step on every provider.

## Architecture

```mermaid
flowchart LR
    client["HTTP client"] -->|"Send a list, schema, read or write request with a bearer token"| server["examples/server [Service]<br/>Resource API on a quarry provider"]
    server -->|"Return JSON or MessagePack, or a native error envelope"| client
    server -->|"Parameterized SQL"| db[("SQLite (embedded), PostgreSQL or CockroachDB")]
    scraper["Prometheus"] -->|"Scrape GET /metrics on the metrics address"| server
```

**Entry points:** `main` reads the command line: `serve`, the command run when none is named, loads settings and runs the HTTP server; `token` prints a bearer token. `openDB` opens the configured database through `quarryprovider.Open`, handing it `quarrysql.Choice`, `quarrypgx.Choice` and `quarrycrdb.Choice`, each with the metrics' stage observer, builds the resources on its provider once (`newCatalog` binds the model `catalogmodel.Define` declares: suppliers, and products related to them), seeds them, and checks them against the database's catalog (`Provider.Check`) before anything is served; `newServer` builds the products' routes (`exchange.Routes`, every verb the products serve: list, facets, get, create, replace, update, delete and restore, each one-row answer tagged with the product's version by `rowtag.Version`) and the schema routes (`exchange.SchemaRoutes`), and mounts them through a `quarryhttp.Binding`, each behind the bearer token check (`authenticate`); `serve` binds the API's address and the metrics endpoint's (`--metrics-addr`), then serves both ([Metrics](#metrics)).

**Exit points:** Parameterized SQL goes to SQLite, PostgreSQL or CockroachDB; JSON pages, schema documents, facets and native error envelopes go to the HTTP client, in MessagePack where its `Accept` prefers it; the stages, verdicts and pool statistics go to a Prometheus scrape of `GET /metrics`.

**Failure modes:** Invalid settings fail startup, and so does an API or metrics address already in use, before either listens, a database setting the chosen provider refuses (`quarrysql: <setting>: …`, `quarrypgx: <setting>: …`, `quarrycrdb: <setting>: …`, never quoting the DSN), an `auth.signing_key` that is not hex of at least 32 bytes, a database that does not answer, a SQLite older than 3.47.0, a PostgreSQL without the configured collation (`pg_c_utf8` before 17: set `db.postgres.collation` to `C`), or a CockroachDB older than the provider supports, and so do resources the PostgreSQL or CockroachDB catalog contradicts (`*quarry.EnumMismatchError`), a table without a column a resource names (`quarry.ErrColumnNotFound`, such as a `products` table from before `version` and `deleted_at`), or a catalog read that times out or is denied ([the catalog check](../../docs/operations.md#the-catalog-check)); without `auth.signing_key` the server starts, logs a WARN, and refuses every `/api` request. A request without a bearer token, or with one that does not verify or has expired, is 401 `E4010` with a `WWW-Authenticate: Bearer` challenge; invalid requests return quarry E-codes, and a create, replace or patch writing a path its role may not is 422 `E2084`; a create body that leaves out a required member is 422 `E2090`, and one naming a member quarry writes (`version`, `created_at`, `deleted_at`) 422 `E2091`; a create of a key another product holds is 409 `E2093`, and one naming a supplier its tenant does not have 409 `E2099`, refused by the foreign key on SQLite, PostgreSQL and CockroachDB; a replace that names another supplier, or another value of a member quarry writes, is 409 `E2092`; a write whose `If-Match` names a state the product has left is 412 `E2094`, with nothing written; a get, replace, patch, delete or restore of a missing product, another tenant's included, or of a key its columns cannot hold, is 404 `E2101`, and a batch's missing keys, and those its column cannot hold, are its `failed` items, each `E2101`; a batch patch or delete that names no `id[]` key, or a write given a query parameter its route does not read, is 422 `E2067`, a batch create of more than 100 rows is 422 `E2096`, and a batch patch or delete of more than 100 keys 422 `E2098`; a request body the client did not finish sending is 400 `E4001`, logged at WARN; a request that outlives `--request-timeout` is 504 `E5004`, logged at WARN, and a request whose client left is not answered and is logged at DEBUG; a request whose transaction the database aborted to keep transactions serializable (`quarry.ErrSerialization`: PostgreSQL's `40001` or deadlock `40P01`, or CockroachDB's `40001` once its retries are spent) is 503 `E5005` with `Retry-After: 1`, logged at WARN: nothing was kept, and it may be sent again; a write whose COMMIT went unanswered (`quarry.ErrCommitUnknown`) is 500 `E5002`, logged at ERROR: it may have been applied, so read before sending it again; any other database failure is 500 `E5001`, logged at ERROR; a database that stops answering makes `GET /readyz` 503 `E5003`, logged at WARN; response failures are observed by the handler; an expired shutdown grace forces connections closed.

**Dependencies:** The example is a module of its own. It imports quarry and its provider modules `quarrysql`, `quarrypgx` and `quarrycrdb`, each replaced by the working tree it sits in, and the released `httpx/codec/msgpack`, the MessagePack codec its binding speaks, and its tests the Go client modules `quarry/client` and `quarry/client/quarryclient`, replaced the same way (with the released `httpx` they require), the released `pkg/config` and Kong provider, Kong, pgx for the PostgreSQL and CockroachDB seed and their pools' statistics, and Prometheus' Go client (`github.com/prometheus/client_golang`) for the metrics endpoint; through the provider modules it links the pure-Go SQLite driver and pgx's pool. Quarry itself requires no database driver and none of the CLI and configuration modules: a binary that links only `quarrysql` carries no pgx. The bearer token is the standard library's HMAC-SHA256; a service verifies its identity provider's credentials instead.

## Typed server queries

The generator and the running server use the same product and supplier definitions. From this module, run `GOWORK=off go run ./cmd/generate` to refresh the sibling catalogs. The example CI job regenerates both catalogs into a temporary directory and diffs them against the tracked files.

```go
books := products.Query().Where(productsq.Category.Eq("books")).OrderBy(productsq.Price.Desc())
type Summary struct {
	Name string `json:"name"`
}
page, err := books.Take(2).Into[Summary]().Page(ctx, scope)
```

The integration test runs this projection, exact count, terms and range facets, and an update using the generated patch on each provider. Its supplier predicate uses the generated relation from the same model, for example `productsq.Supplier.Is(suppliersq.Country.Eq("DE"))`.

## Quick Start

From this directory (`quarry/examples/server` in a repository checkout), a module outside the repository's Go workspace, so with `GOWORK=off`. Every `/api` route takes a bearer token, which the server signs with `auth.signing_key` and its `token` command prints:

```bash
GOWORK=off go build -o server .
export QUARRY_SERVER_AUTH_SIGNING_KEY=$(openssl rand -hex 32)
./server --addr 127.0.0.1:8080 &
TOKEN=$(./server token --tenant acme --user ana --role editor)
curl -H "Authorization: Bearer $TOKEN" 'http://127.0.0.1:8080/api/products?category=books&sort=-price&page_size=2'
curl -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"filter":{"category":"books"},"sort":"-price","page_size":2}' \
  http://127.0.0.1:8080/api/products/query
```

The second request sends the same list as a POST body. The equivalent [QUERY](../../docs/http-errors.md#http-query) goes to the collection directly.

```sh
curl -X QUERY -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"filter":{"category":"books"},"sort":"-price","page_size":2}' \
  http://127.0.0.1:8080/api/products
```

On PostgreSQL 17 or later, the database selected by the environment (the `db` and `auth` settings have no flags, so a DSN's password and the signing key stay out of the process list and shell history):

```bash
docker run -d --name quarry-example-pg -e POSTGRES_PASSWORD=example -p 127.0.0.1:5432:5432 postgres:18
QUARRY_SERVER_DB_PROVIDER=postgres \
QUARRY_SERVER_DB_POSTGRES_DSN='postgres://postgres:example@127.0.0.1:5432/postgres?sslmode=disable&statement_timeout=6s&idle_in_transaction_session_timeout=6s' \
./server --addr 127.0.0.1:8080
```

On CockroachDB, one insecure node for a local trial:

```bash
docker run -d --name quarry-example-crdb -p 127.0.0.1:26257:26257 cockroachdb/cockroach:v26.4.1 start-single-node --insecure
QUARRY_SERVER_DB_PROVIDER=cockroachdb \
QUARRY_SERVER_DB_COCKROACHDB_DSN='postgresql://root@127.0.0.1:26257/defaultdb?sslmode=disable&statement_timeout=6s&idle_in_transaction_session_timeout=6s' \
./server --addr 127.0.0.1:8080
```

Each DSN bounds the server's side of a request just above `request_timeout` (`5s`): `statement_timeout` ends a statement the server is still running for a request the client has given up on, and `idle_in_transaction_session_timeout` ends a session left in an open transaction, releasing its locks ([server-side bounds](../../docs/operations.md#server-side-bounds)). Raise them with `request_timeout`. The settle timeout (`settle_timeout`, `10s`) bounds each `COMMIT` on both databases. PostgreSQL lifts `statement_timeout` before it commits, so it never cuts a `COMMIT` short. CockroachDB times a `COMMIT` by it too and answers one it cuts short with `57014` whether or not the commit took effect, which the server answers as `E5002` (the outcome unknown), as it answers a `COMMIT` the settle timeout cuts short: the client reads the rows back before it sends the request again.

Startup creates the `suppliers` and `products` tables when they are missing, with indexes that lead with the tenant (on PostgreSQL a GIN index and on CockroachDB an inverted index on `labels`, the index its `indexed` tag declares), checks the resources against the tables (`Provider.Check`), and then inserts the demonstration rows they do not hold, so a database that persists — PostgreSQL, CockroachDB, or SQLite at a file path such as `QUARRY_SERVER_DB_SQLITE_DSN=./products.db` — keeps the changes made to them across restarts. It alters no table it finds: a `products` table from before the `version` and `deleted_at` columns stops startup, before any row is written, with `quarry: products: table products: column version: the table has no such column` and the same for `deleted_at` (`quarry.ErrColumnNotFound`); drop the table, or add the two columns, and start again. On PostgreSQL 14 to 16 add `QUARRY_SERVER_DB_POSTGRES_COLLATION=C`.

The seed holds two tenants. `acme` has ten products from three suppliers: `s01` in Germany (`p01`, `p03`, `p05`, `p09`), `s02` in France and `s03` in the United States. `globex` has three products, `p11` to `p13`, from a German and a Japanese supplier; no request of `acme`'s reaches them.

## Walkthrough

A session against a fresh server, the same on every database: `TestWalkthrough` reads this section and runs it, the setup through the server's own entry point and token command, then every step in order, holding each answer to the status in the step's comment and the body below it. A step changes what the next ones see. Add `-i` to a command to see its status line and headers.

```bash
GOWORK=off go build -o server .
export QUARRY_SERVER_AUTH_SIGNING_KEY=$(openssl rand -hex 32)
./server --addr 127.0.0.1:8080 &
API=http://127.0.0.1:8080
ACME_EDITOR=$(./server token --tenant acme --user ana --role editor)
ACME_PRICING=$(./server token --tenant acme --user pat --role pricing)
GLOBEX_EDITOR=$(./server token --tenant globex --user gus --role editor)
```

**A relation filter, with facets and the total.** `acme`'s products from German suppliers, two to a page, newest first (the `created_at` default). The `supplier` relation filters by the supplier's own fields; globex's German supplier is not `acme`'s, so its products are not among them. The facets count the whole match, not the page.

```bash
curl -sS -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/json' \
  -d '{"filter":{"supplier":{"$is":{"country":"DE"}}},"facets":["category"],"include_total":"exact","page_size":2}' \
  "$API/api/products/query" # 200
```

```json
{
  "items": [
    {"id": "p09", "supplier_id": "s01", "name": "Desk Lamp", "category": "home", "price": 55, "labels": {}, "created_at": "2026-01-01T08:00:00Z", "version": 1, "deleted_at": null},
    {"id": "p05", "supplier_id": "s01", "name": "Running Shoes", "category": "clothing", "price": 120, "labels": {"sizes": [40, 41, 42]}, "created_at": "2026-01-01T04:00:00Z", "version": 1, "deleted_at": null}
  ],
  "page_info": {
    "has_next_page": true,
    "has_prev_page": false,
    "end_cursor": "gqFnzgAAAAOhcIGhZpKDoW6qY3JlYXRlZF9hdKF2vjIwMjYtMDEtMDFUMDQ6MDA6MDAuMDAwMDAwMDAwWqFkpGRlc2ODoW6iaWShdqNwMDWhZKRkZXNj",
    "total_count": 4
  },
  "facets": {
    "category": [
      {"key": "electronics", "count": 2},
      {"key": "clothing", "count": 1},
      {"key": "home", "count": 1}
    ]
  }
}
```

**The next page.** The same filter and the page's `end_cursor`: a keyset seek past `p05`, the same on every database, so the cursor above is the one each answers.

```bash
curl -sS -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/json' \
  -d '{"filter":{"supplier":{"$is":{"country":"DE"}}},"page_size":2,"cursor":"gqFnzgAAAAOhcIGhZpKDoW6qY3JlYXRlZF9hdKF2vjIwMjYtMDEtMDFUMDQ6MDA6MDAuMDAwMDAwMDAwWqFkpGRlc2ODoW6iaWShdqNwMDWhZKRkZXNj"}' \
  "$API/api/products/query" # 200
```

```json
{
  "items": [
    {"id": "p03", "supplier_id": "s01", "name": "USB-C Hub", "category": "electronics", "price": 45, "labels": {"brand": "volt"}, "created_at": "2026-01-01T02:00:00Z", "version": 1, "deleted_at": null},
    {"id": "p01", "supplier_id": "s01", "name": "Gaming Laptop", "category": "electronics", "price": 1299.99, "labels": {"brand": "zephyr", "refurb": false}, "created_at": "2026-01-01T00:00:00Z", "version": 1, "deleted_at": null}
  ],
  "page_info": {
    "has_next_page": false,
    "has_prev_page": true,
    "start_cursor": "gqFnzgAAAAOhcIKhZpKDoW6qY3JlYXRlZF9hdKF2vjIwMjYtMDEtMDFUMDI6MDA6MDAuMDAwMDAwMDAwWqFkpGRlc2ODoW6iaWShdqNwMDOhZKRkZXNjoXLD"
  }
}
```

**Facets alone.** A list for no rows, `page_size=0`, counts without reading a page: its `items` are empty. A belongs-to relation facets through its foreign key: `acme`'s products by supplier.

```bash
curl -sS -H "Authorization: Bearer $ACME_EDITOR" "$API/api/products?facets=supplier_id&page_size=0" # 200
```

```json
{
  "items": [],
  "page_info": {"has_next_page": false, "has_prev_page": false},
  "facets": {
    "supplier_id": [
      {"key": "s01", "count": 4},
      {"key": "s02", "count": 3},
      {"key": "s03", "count": 3}
    ]
  }
}
```

**A patch.** The `pricing` role writes a price; the answer is the product as the update left it, one version on.

```bash
curl -sS -X PATCH -H "Authorization: Bearer $ACME_PRICING" -H 'Content-Type: application/merge-patch+json' \
  -d '{"price":17.5}' "$API/api/products/p04" # 200
```

```json
{
  "updated": [
    {"id": "p04", "supplier_id": "s02", "name": "Cotton T-Shirt", "category": "clothing", "price": 17.5, "labels": {}, "created_at": "2026-01-01T03:00:00Z", "version": 2, "deleted_at": null}
  ]
}
```

**A value the field refuses.** `category` is an enum; the patch is refused before any statement runs.

```bash
curl -sS -X PATCH -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/merge-patch+json' \
  -d '{"category":"toys"}' "$API/api/products/p04" # 422
```

```json
{
  "code": "E2077",
  "message": "invalid value for path '/category': value \"toys\" is not one of: electronics, clothing, books, home",
  "path": "/category",
  "details": {"field": "category"}
}
```

**No credential.** Every `/api` route needs a bearer token; the answer carries `WWW-Authenticate: Bearer realm="quarry-example"`.

```bash
curl -sS "$API/api/products" # 401
```

```json
{"code": "E4010", "message": "a bearer token is required"}
```

**Another tenant's product.** `globex`'s editor names `acme`'s `p04`: the tenant floor reaches no such row, so it is not found, as a product that does not exist; the answer names neither tenant.

```bash
curl -sS -X PATCH -H "Authorization: Bearer $GLOBEX_EDITOR" -H 'Content-Type: application/merge-patch+json' \
  -d '{"price":1}' "$API/api/products/p04" # 404
```

```json
{"code": "E2101", "message": "the scope reaches no row with this key"}
```

**A path the role may not write.** The `pricing` role's policy forbids every path but `/price`.

```bash
curl -sS -X PATCH -H "Authorization: Bearer $ACME_PRICING" -H 'Content-Type: application/merge-patch+json' \
  -d '{"name":"Linen Shirt"}' "$API/api/products/p04" # 422
```

```json
{
  "code": "E2084",
  "message": "path '/name' is forbidden by policy",
  "path": "/name",
  "details": {"field": "name"}
}
```

**A product created.** The body names the key, the supplier, set once, and every required member; the labels it leaves out take their default. Quarry writes the creation time from the server's clock (the test runs the walkthrough at `2026-06-01T12:00:00Z`, so a session of your own answers its own time here and in the deletion below), the first version and the live row's NULL deletion time. The answer's `Location` is `/api/products/p14` and its `ETag` `"1"`, the product's version.

```bash
curl -sS -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/json' \
  -d '{"id":"p14","supplier_id":"s02","name":"Linen Shirt","category":"clothing","price":35}' \
  "$API/api/products" # 201
```

```json
{
  "created": [
    {"id": "p14", "supplier_id": "s02", "name": "Linen Shirt", "category": "clothing", "price": 35, "labels": {}, "created_at": "2026-06-01T12:00:00Z", "version": 1, "deleted_at": null}
  ]
}
```

**A replace that names the state it read.** The product written whole: every member a replace writes takes the body's value, and one it leaves out its default. The members it does not write, the key, the supplier and those quarry writes, may be left out, as here, or carry the stored values, so a row a get answered can be put back as it was read with one value changed. `If-Match` holds the write to version 1; the answer's `ETag` is `"2"`.

```bash
curl -sS -X PUT -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/json' -H 'If-Match: "1"' \
  -d '{"name":"Linen Shirt","category":"clothing","price":32}' \
  "$API/api/products/p14" # 200
```

```json
{
  "updated": [
    {"id": "p14", "supplier_id": "s02", "name": "Linen Shirt", "category": "clothing", "price": 32, "labels": {}, "created_at": "2026-06-01T12:00:00Z", "version": 2, "deleted_at": null}
  ]
}
```

**A write of a state the product has left.** The same `If-Match` again: the product is at version 2, so the patch is refused under the row's lock and nothing is written.

```bash
curl -sS -X PATCH -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/merge-patch+json' -H 'If-Match: "1"' \
  -d '{"price":30}' "$API/api/products/p14" # 412
```

```json
{"code": "E2094", "message": "a precondition the request names does not hold for the target's state"}
```

**A supplier set once.** A replace naming another supplier than the stored one is refused, naming the member.

```bash
curl -sS -X PUT -H "Authorization: Bearer $ACME_EDITOR" -H 'Content-Type: application/json' \
  -d '{"supplier_id":"s01","name":"Linen Shirt","category":"clothing","price":32}' \
  "$API/api/products/p14" # 409
```

```json
{
  "code": "E2092",
  "message": "member \"supplier_id\" is not written by a replace, and its value is not the stored one",
  "path": "/supplier_id",
  "details": {"field": "supplier_id"}
}
```

**A soft delete.** The answer is the product as the delete left it: its deletion time stamped, one version on. Lists and gets no longer reach it.

```bash
curl -sS -X DELETE -H "Authorization: Bearer $ACME_EDITOR" -H 'If-Match: "2"' "$API/api/products/p14" # 200
```

```json
{
  "deleted": [
    {"id": "p14", "supplier_id": "s02", "name": "Linen Shirt", "category": "clothing", "price": 32, "labels": {}, "created_at": "2026-06-01T12:00:00Z", "version": 3, "deleted_at": "2026-06-01T12:00:00Z"}
  ]
}
```

```bash
curl -sS -H "Authorization: Bearer $ACME_EDITOR" "$API/api/products/p14" # 404
```

```json
{"code": "E2101", "message": "the scope reaches no row with this key"}
```

**A restore.** The deleted product comes back as the delete left it, live again.

```bash
curl -sS -X POST -H "Authorization: Bearer $ACME_EDITOR" "$API/api/products/p14/restore" # 200
```

```json
{
  "updated": [
    {"id": "p14", "supplier_id": "s02", "name": "Linen Shirt", "category": "clothing", "price": 32, "labels": {}, "created_at": "2026-06-01T12:00:00Z", "version": 4, "deleted_at": null}
  ]
}
```

Stop the server with `kill %1`.

## Routes

Every route but `GET /readyz` and `GET /openapi.json` takes `Authorization: Bearer <token>` and serves the tenant the token names alone; without a token that verifies, it is 401 `E4010`.

`quarryhttp.Binding.Mount` mounts `exchange.Routes` at `/api/products`. The server enables OPTIONS discovery with `quarryhttp.WithQueryDiscovery()`. It mounts `exchange.SchemaRoutes` at `/api`. The binding speaks JSON and MessagePack (`quarryhttp.WithCodec(msgpack.Codec)`, httpx's codec, which carries the JSON data model): an answer is MessagePack where `Accept` prefers `application/msgpack` (`Vary: Accept`), but JSON, by its `Content-Type`, where it holds a number MessagePack does not (an integer beyond 64 bits in `labels`; [encodings](../../quarryhttp/README.md#encodings)), and a body may be sent as `application/msgpack`, `application/merge-patch+msgpack` or `application/json-patch+msgpack`, read as the JSON it carries; one the codec does not decode is 422 `E2086`.

| Route | SDK call | Served by |
|---|---|---|
| `GET /api/products` | `list` | `Resource.ParseList`, then `Resource.List` under the principal's tenant: the page, with the count and facets when asked; under a `fields` mask `Resource.ListPartial` selects only the masked columns and the page's own, and each product carries the masked members ([field mask](../../docs/queries.md#field-mask)) |
| `QUERY /api/products` | `list` with the `QUERY` method | `Resource.ParseListRequest` with the GET scope and cursors. Send `If-None-Match` with the page ETag to revalidate |
| `OPTIONS /api/products` | none | 204 with `Allow` and `Accept-Query` for JSON and MessagePack |
| `POST /api/products/query` | `list` with the `POST` method | Same document and page as QUERY |
| `GET /api/products?page_size=0&facets=…` | `facets` | The list for no rows: a page with `"items": []` and the facets of the whole match (the total too with `include_total`); `cursor`, `sort`, `fields` or another page parameter beside it is 422 `E2067`, and so is `page_size=0` without facets or the total |
| `GET /api/products/{id}` | `get` | A path parameter per key column; `Resource.ParseKey` reads the key, then `Resource.Get` under the principal's tenant, with the row's `include`, `fields`, `expand` and `fields[<relation>]` as a list's items take them: the product, its `ETag` its version, 304 for an `If-None-Match` that names it, or 404 `E2101` for a key that names no live product of the tenant |
| `POST /api/products` | `create` | `Resource.ParseCreate` reads one product's body under the role's write policy, then `Resource.Create`: 201 `{"created": [product]}`, its `ETag` and its `Location`, `/api/products/{id}`; a required member left out is 422 `E2090`, a member quarry writes 422 `E2091`, a key another product holds 409 `E2093` |
| `POST /api/products` | `createMany` | The same route given an array: 1 to 100 products created together, or none, 201 `{"created": [...]}` in the body's order with no `ETag` or `Location`; a refusal names its row by `index`, and more than 100 rows is 422 `E2096` |
| `PUT /api/products/{id}` | `replace` | `Resource.ParseReplace` reads the product written whole under the role's write policy, then `Resource.Replace(…, key, …)` under the `If-Match` the request names, held to the version under the row's lock: `{"updated": [product]}` and its `ETag`; a member the replace does not write (the key, the supplier, those quarry writes) may be left out or carry the stored value, and is 409 `E2092` with another; a stale `If-Match` is 412 `E2094` |
| `PATCH /api/products/{id}` | `patch` | `Resource.ParseKey` reads the key, `Resource.ParsePatchRequest` the patch under the role's write policy, then `Resource.Update(…, quarry.ByKey(key), …)` under the request's `If-Match`: `{"updated": [product]}` and its `ETag`, or 404 `E2101` for a key that names no product of the tenant, one its columns cannot hold included |
| `PATCH /api/products?id[]=…` | `patchMany` | `Resource.ParseKey` per `id[]`, `Resource.ParsePatchRequest`, `Resource.Update(…, quarry.ByKeys(…), …)` for 1 to 100 keys: `{"updated": [...], "failed": [{"id", "code": "E2101", "error"}]}`; no key is 422 `E2067`, more than 100 422 `E2098` |
| `DELETE /api/products/{id}` | `delete` | `Resource.Delete(…, quarry.ByKey(key), …)` under the request's `If-Match`: the soft delete stamps `deleted_at` and moves the version, `{"deleted": [product]}` as it left the row, which lists and gets no longer reach |
| `DELETE /api/products?id[]=…` | `deleteMany` | `Resource.ParseKey` per `id[]`, `Resource.Delete(…, quarry.ByKeys(…), …)` for 1 to 100 keys: `{"deleted": [...], "failed": [{"id", "code": "E2101", "error"}]}`; no key is 422 `E2067`, more than 100 422 `E2098` |
| `POST /api/products/{id}/restore` | `restore` | `Resource.Restore(…, quarry.ByKey(key), …)`: the soft-deleted product live again as the delete left it, `{"updated": [product]}` and its `ETag`; a live product is answered as it is, and a key no product of the tenant holds, deleted or live, is 404 `E2101` |
| `GET /api/schemas/{resource}` | `schema` | The document of `products` or `suppliers`, the relation's target, with its `ETag`, 304 for an `If-None-Match` that names it, or 404 `E2078` |
| `GET /api/schemas` | `schemas` | `{"schemas": [...]}`, every registered resource's document |
| `GET /openapi.json` | none: the API's description | `quarryopenapi.Handler` serving the document `quarryopenapi.Build` describes the routes above by ([OpenAPI](#openapi)), with no credential: `application/vnd.oai.openapi+json;version=3.1`, its `ETag`, and 304 for an `If-None-Match` that names it |
| `GET /readyz` | none: the readiness probe | The opened provider's `Ping` (`quarryprovider.Database`), its reader's too when one is configured, under the request timeout, with no credential: 200 `{"status": "ready"}`, or 503 `E5003` while the database does not answer |

The write routes read no query parameter but a batch's `id[]`, and answer any other with 422 `E2067`: a parameter a write ignored, a filter meant to narrow it, would let it write rows the client did not mean to. A get reads only the projection parameters a list's items take.

The item route derives from the resource's key: products, keyed by `id`, are `/api/products/{id}`, and a resource keyed by several columns, `quarry.PrimaryKey("warehouse_id", "sku")`, would be `/api/stock/{warehouse_id}/{sku}` from the same code. Each key value is a path segment escaped on its own, so the SKU `a/b` travels as `a%2Fb` and stays in its segment: `PATCH /api/stock/w1/a%2Fb`, as the TypeScript SDK's `patch(["w1", "a/b"], …)` sends it, and so on for the get, replace, delete and restore of the row. The binding unescapes each segment, and the route reads it as its column's text (`Resource.ParseKey`, an integer column's as decimal digits). A batch's `id[]` holds one value per row, so `exchange.Routes` builds the batch route only for a key of one column.

Suppliers have no route: they are registered for schema discovery, so a client reads the relation target's fields to build a `supplier` filter, and declare `quarry.Operations()`, so their document offers no verb.

`E4001` (a request body the client did not finish sending), `E4010` (no bearer token, or one that does not verify or has expired), `E5001` (internal error), `E5002` (the COMMIT's outcome is unknown, so it may have been applied), `E5003` (the database does not answer), `E5004` (the request timeout expired) and `E5005` (the database aborted the request's transaction to keep transactions serializable; nothing was kept) are the example's own codes: quarry's catalog holds the codes its routes answer, and whether a request is authenticated, or the server failed, is the application's to say. Every other code is quarry's ([HTTP contract](../../docs/http-errors.md)).

## OpenAPI

`GET /openapi.json` serves the routes as an OpenAPI 3.1 document, which [`quarryopenapi`](../../quarryopenapi/README.md) builds once at startup from the route tables the server mounts and the registry's schema documents (`openAPIDocument` in `server.go`): the products' routes at `/api/products`, the schema routes at `/api`, and the example's own refusals beside quarry's (`apiRefusals`: 401 `E4010` with its `WWW-Authenticate` challenge, 400 `E4001`, 500 `E5001` and `E5002`, 503 `E5005` with `Retry-After`, 504 `E5004`), which its authentication and error handler answer and no route table states. The example adds the bearer security scheme and requires it on every operation; the document is served without one, since it describes the API's shape, which every tenant shares. `openapi.json` in this directory is the document as served.

`internal/productsapi` is a Go client [oapi-codegen](https://github.com/oapi-codegen/oapi-codegen) generates from `openapi.json` (`go tool oapi-codegen`, run by `go generate ./internal/productsapi`): the client a language quarry has no SDK for gets from the document alone. Its integration test lists, pages by the query string and by a body, filters by the JSON filter and the flat parameters, creates, merge-patches and gets a product on each database through it, and reads a 404's code from the generated problem type.

The generated client uses POST for body lists. The 3.1 QUERY extension becomes a native operation through `UseOpenAPI32` for exchange validation. Both document versions are validated.

- **The served document is the committed one.** `TestOpenAPI_TheDocumentIsRendered` compares what `GET /openapi.json` serves with `openapi.json`; after a change to the routes, regenerate it with `GOWORK=off go test -tags=integration -run TestOpenAPI_TheDocumentIsRendered . -update`, then the client with `GOWORK=off go generate ./internal/productsapi`. `make quarry-openapi-client-check` from the repository root regenerates the client into a temporary directory and fails on any difference.
- **Every exchange of the integration tests validates.** Each test's server sends its HTTP client's traffic through a validator of the document it serves ([libopenapi-validator](https://github.com/pb33f/libopenapi-validator), independent of quarry): every answer, and every request the server accepted, sent as JSON. A query parameter or header the document does not declare fails, as does a body or answer its schema refuses. `TestOpenAPI_ValidationRefusesWhatTheDocumentDoesNot` shows the check is not vacuous: the same exchanges fail against a document that types an answer's member otherwise, or leaves out a parameter the server reads.
- **quarry's recorded wire exchanges validate.** Every exchange of quarry's SDK wire fixture (`testdata/sdk_wire.json`), the one its SDKs are held to, validates against the document of the routes it was recorded through (`testdata/sdk_wire_openapi.json`), and a tampered copy of each does not.

The document describes the JSON encoding alone: a MessagePack request or answer (`Accept: application/msgpack`) is the same data model in another encoding, which neither the document nor the validator covers.

## Authentication and authorization

The token is the example's own minimal scheme, there to show how an authenticated identity becomes quarry's `Scope`: the seam, not a product. A real service uses its own authentication, verifying its identity provider's credentials (OIDC tokens, mTLS, API keys) where `authenticate` verifies these, and keeps the rest.

- **The token** is `v1.<claims>.<mac>`: the claims `{"tenant", "sub", "role", "exp"}` as base64url JSON, and the HMAC-SHA256 of `v1.<claims>` under `auth.signing_key`, compared in constant time (`hmac.Equal`). A token is at most 1 KiB; its claims are read strictly, an unknown claim refused; the tenant and user are 1 to 64 of `a-z`, `0-9`, `-` and `_`; it is refused from its `exp` on. `token` prints one, valid for `--ttl` (an hour by default).
- **The tenant** is the token's alone, never the request's: `authenticate` puts the verified principal on the request's context, and every list, facet and patch runs under the `quarry.Scope{Tenant: …}` `scopeOf` reads from it, so no route runs without one, the tenant floor of both resources (`quarry.TenantColumn("tenant_id")`), the `supplier` relation's included, and a create's tenant column, which the scope fills and no body names. Another tenant's product is not found, for a read and every write alike, and no request names a tenant.
- **The role** decides what a create, replace or patch body may write: `editor` every writable path, `pricing` `/price` alone, through `quarry.WithPatchConstraints`, which `exchange.WithPatchOptions` hands each body, with a policy `patch.PatchPolicyFromWritableFields` builds from the resource's patch schema (`writePolicies`), so a path added to `Product` is forbidden to `pricing` until it is granted. A forbidden path is 422 `E2084`, refused before any statement runs, so `pricing` changes prices and neither creates nor replaces a product. A delete and a restore carry no body, and any role sends them.
- **The answer** to a request that is not authenticated is 401 `E4010` with `WWW-Authenticate: Bearer realm="quarry-example"`, adding `error="invalid_token"` when the request carried a token that did not verify (RFC 6750 §3), with a message that says only whether the token was missing, invalid or expired.

The `token` command:

| Flag | Type | Default | Purpose |
|---|---|---|---|
| `--tenant` | string, required | none | Tenant every request with the token is held to |
| `--user` | string, required | none | The token's holder, which the request log names as `user_id` |
| `--role` | `editor` or `pricing` | `editor` | What the holder's create, replace and patch bodies may write |
| `--ttl` | duration, positive | `1h` | How long the token is valid |
| `--config` | path | none | Settings file holding `auth.signing_key`, read beneath the environment |

## Logging and shutdown

The process writes JSON logs to stderr. Its first entry, `starting`, is written at any level: the service, its version, the effective log level and the settings, with secrets redacted (`db.sqlite.dsn`, `db.postgres.dsn` and `db.cockroachdb.dsn`, which may hold a password, and `auth.signing_key`). At the default level, `warn`, a healthy process writes nothing else. Each level below adds detail:

| Level | Adds |
|---|---|
| `warn` | `auth.signing_key is unset: every /api request is refused`, at startup when the key is unset |
| `info` | `database opened` with the `provider`, `listening` for each endpoint, `api` then `metrics` (its `endpoint`), with the address bound (after binding both, so a port in use fails startup without either), one `request` entry per answered request (`method`, `route` template, `status`, `duration_seconds`, `request_id`, and for an authenticated request its `tenant`, `user_id` and `role`), `shutting down` and `stopped` |
| `debug` | On each `request` entry: `request_bytes`, `response_bytes`, `client_addr` and the `query_params` names; `request not authenticated` with why (`no bearer token`, `invalid bearer token: signature`, `expired bearer token`, …); a cancelled request's `request cancelled` |
| `trace` | On each `request` entry: the request and response bodies, each capped at 4 KiB with a `…_truncated` flag; the `request` entries of schema discovery (`GET /api/schemas/{resource}`, `GET /api/schemas`), of the OpenAPI document (`GET /openapi.json`) and of the readiness probe (`GET /readyz`), which clients and orchestrators poll |

Every entry logged while serving a request carries its `request_id`: the `X-Request-ID` header a proxy sent, when it is 1 to 128 letters, digits, `-`, `_` or `.`, or one the server mints; the answer carries it in `X-Request-ID` too. Once the request's token verifies, every entry after carries its `tenant`, `user_id` and `role`, the request's own entry included. No entry carries a token or the signing key. The example's bodies hold no credentials or personal data; a service whose bodies do redacts them before they reach the trace entry.

With `--config`, the settings file is watched, and SIGHUP reloads the settings too: a new `log_level` applies at once and logs `log level changed` at any level. Every other setting takes a restart: the reloader's `config reloaded` entry (at `info`) lists a change to one under `pending_restart`, and a reload that fails validation logs `config reload failed` at ERROR and keeps the settings it had. A flag or environment variable that sets `log_level` pins it, since those sources do not change.

SIGINT or SIGTERM stops new requests and drains active requests for the configured grace period, the API's first and then the metrics endpoint's, so a scrape still reads the drain; a second signal during the drain ends the process at once. Connections close if that deadline expires; the database then closes (a PostgreSQL or CockroachDB pool waits for its connections to be released).

## Metrics

The server serves Prometheus metrics on `GET /metrics` at `--metrics-addr` (`127.0.0.1:2112` by default), a listener of its own, so a scrape needs no token, is never in the request log, and stays off the address the API is published on. Every label takes its values from a bounded set; none names a tenant, user, key or request.

- `quarry_example_stage_duration_seconds` (histogram): each stage the provider runs, timed by the observer it was opened with ([observing stages](../../docs/operations.md#observing-stages)). `operation` is the request (`list`, `get`, `update`, `create`, `check`, …), `stage` the statement (`page`, `count`, `acquire`, `begin`, `commit`, …), `pool` is `writer`, or `reader` for a stage on the provider's reader handle, and `outcome` is `ok`, `error`, `not_run` (a statement of a PostgreSQL or CockroachDB batch whose result was never read because another failed) or `panicked`. The buckets run from 100µs to 10s in half-decades.
- `quarry_example_transaction_verdicts_total` (counter): requests the database answered with `verdict="serialization_failure"` (`503` E5005) or `verdict="commit_unknown"` (`500` E5002), counted whether or not the client was still there to answer; both start at 0.
- `quarry_example_pgxpool_*`, on PostgreSQL and CockroachDB: `pgxpool`'s statistics of the writer's pool (`pool="writer"`) and the reader's when one is configured (`pool="reader"`), read at each scrape. Gauges: `acquired_connections`, `idle_connections`, `constructing_connections`, `total_connections` and `max_connections` (`max_conns`). Counters: `acquires_total` and `acquire_seconds_total`; `empty_acquires_total` and `empty_acquire_wait_seconds_total`, the acquires that waited for a connection to be released or opened, none being idle; `canceled_acquires_total`, those whose context ended before a connection was free.
- `go_sql_*`, on SQLite: `database/sql`'s statistics of the writer's pool (`db_name="writer"`) and the reader's when one is open (`db_name="reader"`), from the Prometheus client's `DBStatsCollector`: `go_sql_max_open_connections` (`max_open_conns`), `go_sql_open_connections`, `go_sql_in_use_connections`, `go_sql_idle_connections`, `go_sql_wait_count_total` and `go_sql_wait_duration_seconds_total` (requests that waited because every connection was in use), and the closed-connection counters.
- `quarry_example_sqlite_statements_total` and `quarry_example_sqlite_statement_cache_evictions_total`, on SQLite: how the statement cache served the statements run on both pools' connections (`quarrysql.Database.Statements`), `cache="hit"`, `"miss"` or `"busy"`.
- The Go runtime's `go_*`, the process's `process_*`, and `promhttp_metric_handler_errors_total`, the scrapes a collector failed. A collector that fails is left out of the scrape and logged as `serving metrics` at ERROR, and the rest are served; a scrape is bounded by `--request-timeout`.

Pool saturation shows as follows:

- **PostgreSQL and CockroachDB:** in the `acquire` stage alone, the wait for a pool's connection. Read `histogram_quantile(0.99, sum by (le, pool) (rate(quarry_example_stage_duration_seconds_bucket{stage="acquire"}[5m])))` against `--request-timeout`, with `quarry_example_pgxpool_acquired_connections` at `quarry_example_pgxpool_max_connections` and `rate(quarry_example_pgxpool_canceled_acquires_total[5m])` above zero, requests whose deadline passed waiting.
- **SQLite:** there is no `acquire` stage. The wait for the pool's connection, one by default, is inside `begin` for a write or a one-snapshot list, and inside the statement's own stage for any other read; `rate(go_sql_wait_duration_seconds_total{db_name="writer"}[5m])` is that wait alone.

## Configuration

`pkg/config` owns defaults, the settings file, environment decoding, validation and reloads; Kong supplies explicit command-line overrides. Each source sits above the one before: defaults, the `--config` file, the environment, then the flags given. An omitted flag preserves the environment value. Environment variables use the `QUARRY_SERVER_` prefix. The file's keys are the settings' names below the prefix, lowercased, the `db` and `auth` settings nested under theirs: `log_level: debug`, `db: {provider: postgres}`. With no settings at all the server listens on `127.0.0.1:8080` over an in-memory SQLite database, and refuses every `/api` request until `auth.signing_key` is set.

| Flag | Environment | Type | Default | Purpose |
|---|---|---|---|---|
| `--config` | none | path | none | Settings file, YAML (`.yaml`, `.yml`) or JSON (`.json`); it must exist when named. A change to it, or SIGHUP, reloads the settings, and `log_level` applies live |
| `--log-level` | `QUARRY_SERVER_LOG_LEVEL` | string | `warn` | Minimum log level: `trace`, `debug`, `info`, `warn` or `error`; the `starting` and `log level changed` entries are written at any level |
| `--addr` | `QUARRY_SERVER_ADDR` | string | `127.0.0.1:8080` | HTTP listen address |
| `--metrics-addr` | `QUARRY_SERVER_METRICS_ADDR` | string | `127.0.0.1:2112` | Listen address of the Prometheus metrics endpoint (`GET /metrics`), a listener apart from the API's ([Metrics](#metrics)) |
| `--request-timeout` | `QUARRY_SERVER_REQUEST_TIMEOUT` | duration, positive | `5s` | Deadline on each request's context, which its database work runs under; a request that outlives it is 504 `E5004`, unless the database answered its transaction first: a commit whose outcome is unknown is still 500 `E5002`, and an abort to keep transactions serializable 503 `E5005`, since a COMMIT settles past the deadline (`settle_timeout`). It bounds the client's wait: set the database's `statement_timeout` just above it in the DSN, as the [Quick Start](#quick-start)'s DSNs do |
| `--shutdown-grace` | `QUARRY_SERVER_SHUTDOWN_GRACE` | duration, positive | `10s` | Drain active requests before forced connection closure |
| `--read-header-timeout` | `QUARRY_SERVER_READ_HEADER_TIMEOUT` | duration, positive | `5s` | Bound header reads |
| `--read-timeout` | `QUARRY_SERVER_READ_TIMEOUT` | duration, positive | `10s` | Bound request reads |
| `--write-timeout` | `QUARRY_SERVER_WRITE_TIMEOUT` | duration, positive | `10s` | Bound response writes |
| `--idle-timeout` | `QUARRY_SERVER_IDLE_TIMEOUT` | duration, positive | `60s` | Bound idle keep-alive connections |

The authentication and database settings have no flags: set them in the environment or the settings file. Each takes a restart.

| Setting | Environment | Type | Default | Purpose |
|---|---|---|---|---|
| `auth.signing_key` | `QUARRY_SERVER_AUTH_SIGNING_KEY` | string, secret | none | HMAC-SHA256 key bearer tokens are signed and verified with, as hex: at least 32 bytes (64 digits), as `openssl rand -hex 32` prints. Unset, the server starts and refuses every `/api` request, and `token` refuses to mint. Redacted in the startup entry |

The database settings sit under `db`: the provider's name, then each provider's own settings, `quarrysql.Config` under `db.sqlite`, `quarrypgx.Config` under `db.postgres`, and `quarrycrdb.Config` under `db.cockroachdb`. Only the named provider's settings are used, so a DSN with no default may stay unset on another provider. The provider checks its settings again at startup and names the one it refuses.

| Setting | Environment | Type | Default | Purpose |
|---|---|---|---|---|
| `db.provider` | `QUARRY_SERVER_DB_PROVIDER` | string | `sqlite` | The database quarry runs on: `sqlite`, `postgres` or `cockroachdb` |
| `db.sqlite.dsn` | `QUARRY_SERVER_DB_SQLITE_DSN` | string, secret | `:memory:` | A file path (absolute, `./` or `../`, ending `.db`, `.sqlite` or `.sqlite3`), a `file:` URI or `:memory:`, without `_txlock` or `_busy_timeout`. Redacted in the startup entry |
| `db.sqlite.settle_timeout` | `QUARRY_SERVER_DB_SQLITE_SETTLE_TIMEOUT` | duration, positive | `10s` | Bound on each statement that settles an update in a transaction the application holds: savepoint release and rollback |
| `db.sqlite.max_open_conns` | `QUARRY_SERVER_DB_SQLITE_MAX_OPEN_CONNS` | int, at least 1 | `1` | Connections the SQLite database holds open, never recycled; an in-memory database without `cache=shared` needs 1 |
| `db.sqlite.busy_timeout` | `QUARRY_SERVER_DB_SQLITE_BUSY_TIMEOUT` | duration, not negative | `5s` | How long a SQLite statement waits for another connection's write lock before `SQLITE_BUSY` |
| `db.sqlite.catalog_timeout` | `QUARRY_SERVER_DB_SQLITE_CATALOG_TIMEOUT` | duration, positive | `5s` | Bound on the startup read of the catalog that checks the resources' tables, unique constraints and has-many rules |
| `db.sqlite.skip_catalog_check` | `QUARRY_SERVER_DB_SQLITE_SKIP_CATALOG_CHECK` | bool | `false` | Read no catalog: no table, declared unique constraint or has-many rule is checked |
| `db.sqlite.no_foreign_keys` | `QUARRY_SERVER_DB_SQLITE_NO_FOREIGN_KEYS` | bool | `false` | Open connections that enforce no foreign key; the catalog check then refuses every has-many whose `OnDelete` is not `Orphan` |
| `db.sqlite.reader_max_open_conns` | `QUARRY_SERVER_DB_SQLITE_READER_MAX_OPEN_CONNS` | int, at least 0 | `0` | Connections of a read-only pool on the database's file that lists, facets and gets outside a transaction read on; 0 opens none. Pays off on a file in WAL mode; refused for an in-memory database |
| `db.sqlite.statement_cache_size` | `QUARRY_SERVER_DB_SQLITE_STATEMENT_CACHE_SIZE` | int, at least 0 | `128` | Prepared statements each SQLite connection, the writer's and the reader's, keeps for the next run of the same SQL, the least recently run finalized to keep another; 0 keeps none |
| `db.postgres.dsn` | `QUARRY_SERVER_DB_POSTGRES_DSN` | string, secret | none | A `postgres://` URL or a keyword/value string, without `pool_*` parameters; required on `postgres`. Set `statement_timeout` and `idle_in_transaction_session_timeout` in it just above `request_timeout`, as the [Quick Start](#quick-start)'s does; PostgreSQL's `statement_timeout` does not bound a `COMMIT`, which `settle_timeout` alone bounds. Redacted in the startup entry |
| `db.postgres.settle_timeout` | `QUARRY_SERVER_DB_POSTGRES_SETTLE_TIMEOUT` | duration, positive | `10s` | Bound on each statement that settles an update's transaction, or a transaction the provider began (`Provider.Begin`, `Provider.Transact`): commit, rollback, savepoint release. PostgreSQL's `statement_timeout` never cuts a `COMMIT` short, so this alone bounds it |
| `db.postgres.catalog_timeout` | `QUARRY_SERVER_DB_POSTGRES_CATALOG_TIMEOUT` | duration, positive | `5s` | Bound on the startup read of the catalog that checks the resources' declared column types, unique constraints and has-many rules, its wait for a connection included |
| `db.postgres.skip_catalog_check` | `QUARRY_SERVER_DB_POSTGRES_SKIP_CATALOG_CHECK` | bool | `false` | Read no constraint, for a role that may not read `pg_index`, `pg_class` or `pg_constraint`: no declared unique constraint or has-many rule is checked |
| `db.postgres.collation` | `QUARRY_SERVER_DB_POSTGRES_COLLATION` | string | `pg_c_utf8` | Code-point collation strings sort and compare under: `pg_c_utf8` (PostgreSQL 17+) or `C` (14 to 16) |
| `db.postgres.containment_max_values` | `QUARRY_SERVER_DB_POSTGRES_CONTAINMENT_MAX_VALUES` | int | `0` | Largest `$in` set a jsonb path compares by containment; 0 is quarry's default, negative compares none |
| `db.postgres.max_attempts` | `QUARRY_SERVER_DB_POSTGRES_MAX_ATTEMPTS` | int, at least 1 | `1` | Most times a write, one-snapshot list or `Transact` function PostgreSQL aborts (`40001`, `40P01`) runs, its first attempt included; `1` returns the abort, which the server answers `503` E5005 |
| `db.postgres.retry_backoff` | `QUARRY_SERVER_DB_POSTGRES_RETRY_BACKOFF` | duration, positive | `10ms` | Bound on the random wait before a retried write's second attempt; each later bound doubles |
| `db.postgres.retry_backoff_max` | `QUARRY_SERVER_DB_POSTGRES_RETRY_BACKOFF_MAX` | duration, at least `retry_backoff` | `1s` | Largest bound on the wait between a write's attempts |
| `db.postgres.max_conns` | `QUARRY_SERVER_DB_POSTGRES_MAX_CONNS` | int, at least 1 | `10` | Most connections the pool opens |
| `db.postgres.min_conns` | `QUARRY_SERVER_DB_POSTGRES_MIN_CONNS` | int, 0 to `max_conns` | `0` | Connections the pool keeps open while idle |
| `db.postgres.max_conn_lifetime` | `QUARRY_SERVER_DB_POSTGRES_MAX_CONN_LIFETIME` | duration, positive | `1h` | Age at which the pool closes a connection once it is released |
| `db.postgres.max_conn_lifetime_jitter` | `QUARRY_SERVER_DB_POSTGRES_MAX_CONN_LIFETIME_JITTER` | duration, not negative | `5m` | Most time the pool adds at random to each connection's age limit, so connections opened together do not all reconnect at once |
| `db.postgres.max_conn_idle_time` | `QUARRY_SERVER_DB_POSTGRES_MAX_CONN_IDLE_TIME` | duration, positive | `30m` | Idle time after which the pool closes a connection |
| `db.postgres.health_check_period` | `QUARRY_SERVER_DB_POSTGRES_HEALTH_CHECK_PERIOD` | duration, positive | `1m` | How often the pool checks idle connections |
| `db.postgres.connect_timeout` | `QUARRY_SERVER_DB_POSTGRES_CONNECT_TIMEOUT` | duration, positive | `5s` | Bound on opening one connection, TLS and authentication included |
| `db.postgres.reader.dsn` | `QUARRY_SERVER_DB_POSTGRES_READER_DSN` | string, secret | none | A read replica's DSN, or a pooler's that routes to one, read as `dsn` is: lists, facets and gets outside a transaction read there, writes and the reads that must see them on `dsn`; empty opens none. Redacted in the startup entry |
| `db.postgres.reader.max_conns` | `QUARRY_SERVER_DB_POSTGRES_READER_MAX_CONNS` | int, at least 1 | `10` | Most connections the reader's pool opens |
| `db.postgres.reader.min_conns` | `QUARRY_SERVER_DB_POSTGRES_READER_MIN_CONNS` | int, 0 to `reader.max_conns` | `0` | Connections the reader's pool keeps open while idle |
| `db.postgres.reader.max_conn_lifetime` | `QUARRY_SERVER_DB_POSTGRES_READER_MAX_CONN_LIFETIME` | duration, positive | `1h` | Age at which the reader's pool closes a connection once it is released |
| `db.postgres.reader.max_conn_lifetime_jitter` | `QUARRY_SERVER_DB_POSTGRES_READER_MAX_CONN_LIFETIME_JITTER` | duration, not negative | `5m` | Most time the reader's pool adds at random to each connection's age limit |
| `db.postgres.reader.max_conn_idle_time` | `QUARRY_SERVER_DB_POSTGRES_READER_MAX_CONN_IDLE_TIME` | duration, positive | `30m` | Idle time after which the reader's pool closes a connection |
| `db.postgres.reader.health_check_period` | `QUARRY_SERVER_DB_POSTGRES_READER_HEALTH_CHECK_PERIOD` | duration, positive | `1m` | How often the reader's pool checks idle connections |
| `db.postgres.reader.connect_timeout` | `QUARRY_SERVER_DB_POSTGRES_READER_CONNECT_TIMEOUT` | duration, positive | `5s` | Bound on opening one of the reader's connections, TLS and authentication included |
| `db.cockroachdb.dsn` | `QUARRY_SERVER_DB_COCKROACHDB_DSN` | string, secret | none | A `postgresql://`, `cockroach://`, `cockroachdb://` or `crdb://` URL or a keyword/value string, without `pool_*` parameters; required on `cockroachdb`. Set `statement_timeout` and `idle_in_transaction_session_timeout` in it just above `request_timeout`, as the [Quick Start](#quick-start)'s does; CockroachDB's `statement_timeout` bounds a `COMMIT` too, and a `COMMIT` it cuts short is answered `E5002` (the outcome unknown), as one `settle_timeout` cuts short is. Redacted in the startup entry |
| `db.cockroachdb.settle_timeout` | `QUARRY_SERVER_DB_COCKROACHDB_SETTLE_TIMEOUT` | duration, positive | `10s` | Bound on each statement that settles an update's transaction, or a transaction the provider began (`Provider.Begin`, `Provider.Transact`): commit, rollback, savepoint release. CockroachDB's `statement_timeout` bounds a `COMMIT` too, so whichever of the two is shorter ends a slow `COMMIT`, which is answered `E5002` (the outcome unknown) either way |
| `db.cockroachdb.catalog_timeout` | `QUARRY_SERVER_DB_COCKROACHDB_CATALOG_TIMEOUT` | duration, positive | `5s` | Bound on the startup read of the catalog that checks the resources' declared column types, unique constraints and has-many rules, its wait for a connection included |
| `db.cockroachdb.skip_catalog_check` | `QUARRY_SERVER_DB_COCKROACHDB_SKIP_CATALOG_CHECK` | bool | `false` | Read no constraint, for a role that may not read `pg_index`, `pg_class` or `pg_constraint`: no declared unique constraint or has-many rule is checked |
| `db.cockroachdb.containment_max_values` | `QUARRY_SERVER_DB_COCKROACHDB_CONTAINMENT_MAX_VALUES` | int | `0` | Largest `$in` set a JSONB path compares in a form an inverted index serves; 0 is quarry's default, negative compares none |
| `db.cockroachdb.max_attempts` | `QUARRY_SERVER_DB_COCKROACHDB_MAX_ATTEMPTS` | int, at least 1 | `5` | Most times a write runs after serialization failures (`40001`), its first attempt included; 1 never retries |
| `db.cockroachdb.retry_backoff` | `QUARRY_SERVER_DB_COCKROACHDB_RETRY_BACKOFF` | duration, positive | `10ms` | Bound on the random wait before a write's second attempt; each later bound doubles |
| `db.cockroachdb.retry_backoff_max` | `QUARRY_SERVER_DB_COCKROACHDB_RETRY_BACKOFF_MAX` | duration, at least `retry_backoff` | `1s` | Largest bound on the wait between a write's attempts |
| `db.cockroachdb.follower_read_staleness` | `QUARRY_SERVER_DB_COCKROACHDB_FOLLOWER_READ_STALENESS` | duration, not negative | `0s` | How far in the past `quarrycrdb.Database.FollowerRead` reads; the example's routes read the current state and begin no follower read |
| `db.cockroachdb.max_conns` | `QUARRY_SERVER_DB_COCKROACHDB_MAX_CONNS` | int, at least 1 | `10` | Most connections the pool opens |
| `db.cockroachdb.min_conns` | `QUARRY_SERVER_DB_COCKROACHDB_MIN_CONNS` | int, 0 to `max_conns` | `0` | Connections the pool keeps open while idle |
| `db.cockroachdb.max_conn_lifetime` | `QUARRY_SERVER_DB_COCKROACHDB_MAX_CONN_LIFETIME` | duration, positive | `1h` | Age at which the pool closes a connection once it is released; keep it below the load balancer's idle timeout |
| `db.cockroachdb.max_conn_lifetime_jitter` | `QUARRY_SERVER_DB_COCKROACHDB_MAX_CONN_LIFETIME_JITTER` | duration, not negative | `5m` | Most time the pool adds at random to each connection's age limit, so connections opened together, as after a rolling restart, do not all reconnect at once |
| `db.cockroachdb.max_conn_idle_time` | `QUARRY_SERVER_DB_COCKROACHDB_MAX_CONN_IDLE_TIME` | duration, positive | `30m` | Idle time after which the pool closes a connection |
| `db.cockroachdb.health_check_period` | `QUARRY_SERVER_DB_COCKROACHDB_HEALTH_CHECK_PERIOD` | duration, positive | `1m` | How often the pool checks idle connections |
| `db.cockroachdb.connect_timeout` | `QUARRY_SERVER_DB_COCKROACHDB_CONNECT_TIMEOUT` | duration, positive | `5s` | Bound on opening one connection, TLS and authentication included |
| `db.cockroachdb.reader.dsn` | `QUARRY_SERVER_DB_COCKROACHDB_READER_DSN` | string, secret | none | The DSN of another cluster serving this one's data for reads, read as `dsn` is: lists, facets and gets outside a transaction read there, writes and the reads that must see them on `dsn`; empty opens none. Redacted in the startup entry |
| `db.cockroachdb.reader.max_conns` | `QUARRY_SERVER_DB_COCKROACHDB_READER_MAX_CONNS` | int, at least 1 | `10` | Most connections the reader's pool opens |
| `db.cockroachdb.reader.min_conns` | `QUARRY_SERVER_DB_COCKROACHDB_READER_MIN_CONNS` | int, 0 to `reader.max_conns` | `0` | Connections the reader's pool keeps open while idle |
| `db.cockroachdb.reader.max_conn_lifetime` | `QUARRY_SERVER_DB_COCKROACHDB_READER_MAX_CONN_LIFETIME` | duration, positive | `1h` | Age at which the reader's pool closes a connection once it is released |
| `db.cockroachdb.reader.max_conn_lifetime_jitter` | `QUARRY_SERVER_DB_COCKROACHDB_READER_MAX_CONN_LIFETIME_JITTER` | duration, not negative | `5m` | Most time the reader's pool adds at random to each connection's age limit |
| `db.cockroachdb.reader.max_conn_idle_time` | `QUARRY_SERVER_DB_COCKROACHDB_READER_MAX_CONN_IDLE_TIME` | duration, positive | `30m` | Idle time after which the reader's pool closes a connection |
| `db.cockroachdb.reader.health_check_period` | `QUARRY_SERVER_DB_COCKROACHDB_READER_HEALTH_CHECK_PERIOD` | duration, positive | `1m` | How often the reader's pool checks idle connections |
| `db.cockroachdb.reader.connect_timeout` | `QUARRY_SERVER_DB_COCKROACHDB_READER_CONNECT_TIMEOUT` | duration, positive | `5s` | Bound on opening one of the reader's connections, TLS and authentication included |

## Request flow

```mermaid
sequenceDiagram
    participant C as HTTP client
    participant H as examples/server
    participant R as quarry.Resource
    participant DB as SQLite, PostgreSQL or CockroachDB
    C->>H: GET /api/products?…, QUERY /api/products or POST /api/products/query with a JSON body, and a bearer token
    H->>H: authenticate: the token's principal (tenant, user, role), or 401 E4010
    H->>R: exchange's list route: ParseList or ParseListRequest
    H->>R: List(ctx, request, Scope{Tenant})
    R->>DB: page, count and facet statements under the tenant floor, then include statements
    DB-->>R: Rows, scanned through the resource's row contract
    R-->>H: Page
    H-->>C: JSON page
```

**Entry points:** An HTTP list request supplies its parameters in a GET's query string or an `application/json` body on QUERY or POST; the scope comes from the verified token alone.

**Exit points:** Database rows become a typed page and cursor metadata.

**Failure modes:** A request whose token is missing, invalid or expired is 401 `E4010` before anything is parsed. Query validation returns the native Parse error. A POST with list parameters in its query string is E2067, and one whose body is not `application/json` 415 E2123; a body over the resource's list body limit (80 KiB at the default limits) is E2063, read no further. Database execution and page construction errors reach the HTTP error boundary.

**Dependencies:** The request's context, carrying `--request-timeout`, flows to database execution; the Resource compiles the request for its provider's dialect, runs the statements on the provider's database (an update in one transaction, on SQLite begun IMMEDIATE, as `quarrysql.Open` opens it, and run again after a serialization failure or deadlock within `db.cockroachdb.max_attempts` on CockroachDB and `db.postgres.max_attempts`, 1 by default, on PostgreSQL), and owns grammar and page construction. A write of one product runs in one transaction that reads the row under its lock, holds it to the request's `If-Match`, writes it, and tags the answer with the version it left. A patch answers every target row it matched: those it wrote and those it left as they were.

## Security and operation

The default listener is loopback, and the example serves no TLS: put it behind a proxy that terminates TLS before a bearer token crosses a network. Every `/api` route is authenticated and tenant-scoped, and create, replace and patch bodies are held to the role's policy ([Authentication and authorization](#authentication-and-authorization)); the token scheme is an example, without revocation or key rotation, and a service replaces it with its identity provider's. With the default DSN the data is in memory and disappears when the process exits. The secrets are the DSNs and `auth.signing_key`: set them in the environment or a settings file readable only by the service, never on the command line (they have no flags); they are redacted from the startup entry, the providers' errors name a DSN's setting without quoting it, and no entry carries a token. Anyone holding the signing key mints tokens for any tenant. `GET /openapi.json` needs no token: it holds no row, tenant or credential, but it lists every route, parameter, field and error code the API serves, so a service that must not publish its surface mounts it behind authentication. The metrics endpoint needs no token either: it carries no row, tenant or credential, and only bounded labels, but it shows the API's load and failures, so it listens apart from the API, on loopback by default.

JSON logs report startup at any level, request and response failures at WARN and ERROR, and, at `info`, the database opened, every request and the shutdown. To follow one request, filter the entries by its `request_id`, the `X-Request-ID` of its answer; to follow one tenant or user, by `tenant` or `user_id`. Every `/api` request answering 401 with the server's own tokens: check that the server started with `auth.signing_key` set (the `auth.signing_key is unset` WARN), then that the token was minted with the same key and has not expired; the `request not authenticated` DEBUG entry says which. `request deadline exceeded` (WARN) means a request's queries outlived `--request-timeout`: when ordinary requests log it, check the filter and sort in the entry's path against the indexed fields, then the timeout; a request waiting for a connection spends its deadline too, so check the pool's saturation ([Metrics](#metrics)): on PostgreSQL and CockroachDB the `acquire` stage of `quarry_example_stage_duration_seconds` and `quarry_example_pgxpool_canceled_acquires_total`, and if the acquired connections sit at `quarry_example_pgxpool_max_connections`, raise `db.postgres.max_conns` or `db.cockroachdb.max_conns` (`reader.max_conns` for `pool="reader"`) or look in the same histogram for the stages holding connections; on SQLite `go_sql_wait_duration_seconds_total` and the `begin` stage, and if the wait grows, keep writes short or open a reader (`db.sqlite.reader_max_open_conns`) on a file in WAL mode. `request failed` (ERROR) is a server fault: its `error` names the table and the statement (`quarry: products: page: …`). `transaction aborted to keep transactions serializable` (WARN, answered `503` E5005 with `Retry-After`, or nothing when the entry has `client_left`) is a write the database aborted on every attempt it was given, nothing kept: on CockroachDB all `db.cockroachdb.max_attempts`, which points at hot rows or long transactions writing the same keys; on PostgreSQL `db.postgres.max_attempts`, 1 by default, so look for another writer locking the same rows out of key order, or sessions at `REPEATABLE READ` or `SERIALIZABLE`, and raise it there. `commit outcome unknown` (ERROR, `500` E5002) is a `COMMIT` that went unanswered: the write may have been applied, so the client reads before sending it again. It is logged, and answered E5002, even when the request's deadline passed while the `COMMIT` settled, which it does for up to the provider's `settle_timeout`; when the client had already left, the entry has `client_left` and no answer is written, so the client cannot know whether its write was kept: check the row before acting on a retry from it. `database not ready` (WARN) is `GET /readyz` failing its ping: check that the database is up and reachable at the provider's DSN (`db.sqlite.dsn`, `db.postgres.dsn`, `db.cockroachdb.dsn`), then the pool's connections. `serving metrics` (ERROR) is a collector that failed during a scrape: its metrics are missing from it, and its `error` names it. A scrape of `--metrics-addr` that is refused means the endpoint listens on loopback by default: set it to an address the scraper reaches, and keep it off the network the API is published on, since it needs no token. HTTP and database deadlines bound active work.

## Verification

From this directory:

```bash
GOWORK=off go test -tags=unit ./...
GOWORK=off go test -tags=integration -race ./...
QUARRY_POSTGRES_DSN='postgres://postgres:example@127.0.0.1:5432/postgres?sslmode=disable' \
QUARRY_COCKROACH_DSN='postgresql://root@127.0.0.1:26257/defaultdb?sslmode=disable' \
  GOWORK=off go test -tags=integration -race ./...
```

`make quarry-example-check` from the repository root runs both tags, after the query catalogs' and the generated OpenAPI client's checks ([OpenAPI](#openapi)), `go mod tidy -diff`, `go vet`, `go fix -diff`, staticcheck and golangci-lint with the repository's configuration over every issue; CI's `quarry-example` job runs it whenever quarry, the example or the lint toolchain's configuration changes, with PostgreSQL and CockroachDB servers and `QUARRY_REQUIRE_PG=1` and `QUARRY_REQUIRE_COCKROACH=1`, so the walkthrough runs on all three providers. Locally, `eval "$(make -s quarry-postgres-up)"` and `eval "$(make -s quarry-cockroach-up)"` start the servers and export the variables. The integration checks run every case on in-memory SQLite and, when `QUARRY_POSTGRES_DSN` names a PostgreSQL 17+ server and `QUARRY_COCKROACH_DSN` a CockroachDB cluster, again on each, every test on a schema or database of its own that it drops after; without a variable its subtests skip, and `QUARRY_REQUIRE_PG=1` or `QUARRY_REQUIRE_COCKROACH=1` fails them instead.

`TestWalkthrough` runs the [walkthrough](#walkthrough) as this README writes it on each database: the setup's server through `run`, the binary's entry point, on the database the environment names, its tokens through the `token` command, then each step's curl command, its variables substituted, held to the step's status and body. A setup line or a curl flag it does not run fails it, so the walkthrough cannot drift from what it runs. The unit checks cover explicit flags over environment values, omitted-flag precedence, the settings file beneath both, rejection of an unbounded shutdown and of an unknown log level, a reload changing the log level live, the startup entry at any level, the TRACE level's name, the request entry at each level with its request ID, schema discovery at trace, each endpoint's bound address logged after binding both, a port in use, the API's or the metrics', failing before either `listening` and releasing the other, the shutdown entry, and the request timeout on every request's context; the database settings' defaults (in-memory SQLite), the environment selecting PostgreSQL, the refusal of an unknown provider, the database having no flags, the DSNs and the signing key redacted from the startup entry; and the tokens: one minted verifies to its principal, and a token past its expiry, signed with another key, altered, of another version or format, holding an unknown claim or an invalid tenant, user or role, or longer than its bound is refused, as is a signing key that is short or not hex. The integration checks request every route of the Routes table, on each database, each request authenticated as `acme`'s editor, and send the same routes through the Go resource client with that credential: page walks over GET and POST, facets, merge patches and JSON Patches of a product and a batch, the schema routes, coded errors, the readiness probe through its `Do`, and its `Config` loaded through `pkg/config`; a request with no token, an invalid one or an expired one is 401 `E4010` with its challenge, on every authenticated route, and `GET /readyz` needs none; another tenant reaches none of `acme`'s products, by list, facet, relation filter or patch; the `pricing` role writes the price and nothing else; the request entry names the tenant, user and role. `run` serves on the database the settings select (with none set, in-memory SQLite) to the holders of tokens its `token` command prints, and closes it after the drain; the seed keeps a persisted database's changes and holds each row once; the readiness probe follows the database's ping. A list answers in MessagePack where `Accept` prefers it, and a list body and a merge patch sent in MessagePack read as their JSON, a document that does not decode 422 `E2086`. A list under a field mask, over GET and POST, answers only the masked members of each product, with the unmasked list's cursors, total and facets, a cursor that continues the walk, `[]` for no match and 422 `E2071` for a name that is no field. The integration checks include an expired deadline (504 `E5004`, no ERROR entry) and a cancelled request (nothing written, a DEBUG entry) on every route that reaches the database, and on PostgreSQL a patch whose transaction a trigger aborts with `40001`: 503 `E5005` with `Retry-After`, a WARN entry and nothing kept, then the same route succeeding. The unit checks hold each verdict of the database to its answer: a serialization failure 503 `E5005` at WARN, an unanswered COMMIT 500 `E5002` and any other failure 500 `E5001` at ERROR, none carrying the cause's text, and each of the first two counted once. After one list on SQLite the metrics endpoint serves its `page` stage, timed on the metrics' clock, the pool's `go_sql_*` statistics, the statement cache's counts and both verdicts at zero; the integration checks serve the `acquire` stage and the `quarry_example_pgxpool_*` statistics after one list on PostgreSQL and CockroachDB, and `run` serves the stages of its requests on its metrics address. See [the module overview](../../README.md), [query guide](../../docs/queries.md) and [error contract](../../docs/http-errors.md).

## Key Files

| File | Responsibility |
|---|---|
| `go.mod` | The example's own module: Kong, the released config modules, `httpx/codec/msgpack`, pgx and the Prometheus Go client, quarry, its provider modules and its Go client modules replaced by this working tree; oapi-codegen as a tool and its runtime, and libopenapi-validator and goccy/go-json for the tests |
| `main.go` | The command line (`serve`, the default, and `token`), configuration and its reloads (the `db` settings name the provider and hold `quarrysql.Config`, `quarrypgx.Config` and `quarrycrdb.Config`; the `auth` settings hold the signing key), the live log level, the HTTP lifecycle of the API and metrics endpoints (`serve`), and the database: `openDB` opens it through `quarryprovider.Open`, builds the resources on it, has the seeder create the missing tables in the opened provider's SQL, checks the resources against them (`Provider.Check`), and only then has the seeder insert the rows |
| `cmd/generate/main.go` | The application-owned generator: writes the query catalogs under `internal/catalog` (or `-dir`) from the model the server binds (`quarrygen.WriteModel`), each relation's handle among them; `make quarry-catalog-check` regenerates them into a temporary directory and fails on any added, missing or changed file |
| `internal/catalogmodel/definition.go` | The resources, declared once with no database (`Define`, returning `Definitions`): `Product` and `Supplier`, both tenant-scoped, who writes each product field, the products' lifecycle columns (creation time, version, soft delete), the labels' default, the batch bound (`MaxBatchRows`), and the model relating products to their `supplier`; the server binds them and the generator reads them |
| `internal/catalog/productsq/catalog_gen.go`, `internal/catalog/suppliersq/catalog_gen.go` | Generated, not edited: each resource's typed field handles and its `Patch` struct |
| `catalog.go` | `newCatalog`, which binds the model `catalogmodel.Define` declares on a provider with the clock it is given; `Product` and `Supplier` as the server names them, and the batch bound |
| `auth.go` | The bearer token (`tokens`: mint, verify), the principal and its roles, the principal on a request's context (`withPrincipal`, `principalOf`), and each role's write policy (`writePolicies`) |
| `metrics.go` | The metrics: the registry with the Go runtime's and the process's collectors, the stage histogram the providers' observer (`stageTimer`) feeds, the verdicts `fail` counts, the pools' collectors by provider (`registerDatabase`: `pgxpool`'s, `database/sql`'s and the SQLite statement cache's), and the `GET /metrics` handler |
| `log.go` | The JSON logger: the TRACE level, the request's facts (its ID, then its principal) on every entry, entries written past the level |
| `request_log.go` | The request ID and the one entry per request, with its detail by level |
| `server.go` | The routes: the products' and the schema routes `quarry/exchange` builds, the products' tagged by version (`rowtag.Version`), mounted by a `quarryhttp.Binding` behind authentication (`authenticate`, the 401 challenge), the scope and patch policy each runs under (`scopeOf`, `patchOptions`), the error handler that answers what the routes leave to the application (`fail`: a deadline, a cancelled request, a body not finished, a server fault), the readiness probe, the OpenAPI document and the example's refusals it states (`openAPIDocument`, `apiRefusals`), the example's error codes |
| `openapi.json` | The OpenAPI document `GET /openapi.json` serves, rendered by `TestOpenAPI_TheDocumentIsRendered` |
| `internal/productsapi/doc.go`, `internal/productsapi/oapi-codegen.yaml` | The generated client's package and its `go:generate` line, and oapi-codegen's configuration: models and a client, generated from `openapi.json` |
| `internal/productsapi/client.gen.go` | Generated, not edited: the client oapi-codegen writes |
| `settings_test.go` | Configuration source precedence, bounded shutdown, the log level, its live change, the database and authentication settings and the startup entry |
| `auth_test.go` | Tokens: minting, verification and every refusal, the signing key's checks, the bearer header |
| `server_test.go` | The request timeout on every request's context, the request log, listening and shutdown |
| `tokens_fixture_test.go` | The test signing key, clock and tokens both lanes share |
| `server_integration_test.go` | Requests against the HTTP server, one per row of the Routes table, on each database, in JSON and MessagePack |
| `writes_integration_test.go` | The writes of one product and of a batch on each database: the `ETag` each one-row answer names the version by, `If-None-Match` and a stale `If-Match`, `Location`, the creation and deletion times on the clock, the restore, a batch all or none, and the tenant, role and member refusals |
| `auth_integration_test.go` | Authentication on every route, tenant isolation, the roles' write policies and the principal on the request log, on each database |
| `cors_integration_test.go` | A CORS middleware in front of the server: the preflight of a `QUERY` from an allowed page and from another, and the `QUERY` itself |
| `walkthrough_integration_test.go` | `TestWalkthrough`: the README's walkthrough, parsed and run on each database, and the shell splitting it relies on |
| `client_integration_test.go` | The Go resource client against the routes on each database, its requests carrying the editor's bearer token, and its settings loaded through `pkg/config`: lists and facets by GET, POST and QUERY, a cursor of each continued on the others, schemas, and each read and write of a row through the typed methods (`Get`, `Create`, `CreateMany`, `Replace` and `Patch` under `IfMatch`, `Delete`, `DeleteMany`, `Restore`), the create body a type of its own (`newProduct`), each refusal matched by its code |
| `json_library_integration_test.go` | Another JSON library held to quarry's checks, `github.com/goccy/go-json`: its decoder refused by default and accepted under strict options (`core.WithJSONDecoder`), and its encoder (`quarryhttp.WithJSONEncoder`) replaying exchanges recorded with the default one |
| `openapi_integration_test.go` | The served document against `openapi.json`; the validating transport every test's exchanges pass through, and the proof it refuses what the document does not describe; quarry's recorded wire exchanges replayed against their document, and tampered ones refused |
| `generated_client_integration_test.go` | The client generated from the document against the server on each database: a filtered, paged list, a page by a list body, a create, a merge patch, a get and a 404 |
| `backend_integration_test.go` | The databases the integration checks run on (in-memory SQLite; PostgreSQL on a fresh schema when `QUARRY_POSTGRES_DSN` is set; CockroachDB on a fresh database when `QUARRY_COCKROACH_DSN` is set), `run` serving on each, the seed on a persisted database, the readiness probe, the bearer-token HTTP client the Go resource client sends through, its exchanges validated against the served OpenAPI document |
