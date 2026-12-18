# @ashtonian/quarry

TypeScript client for APIs built on the Go `quarry` package: type-safe filter and sort builders, schema discovery, client-side validation for the shared schema contract, cursor pagination, facets, the reads and writes of a row (get, create, replace, JSON Merge Patch updates, delete, restore) with the `ETag` that holds a write to the state it read, plus one typed request method for the routes a server serves beside quarry's. Its request and response shapes are the server's wire format, verified against fixtures the Go package emits. A generated SDK keeps its types and a thin binding and takes the rest from here: [generated SDKs](docs/generated-sdks.md).

Zero runtime dependencies. Runs wherever `fetch` and `AbortSignal.any` exist: Node.js 22.13 or later (the `engines` floor, which CI tests exactly), current browsers, Deno and edge runtimes. The package is an ES module; its exports' `default` condition also serves `require`, which loads ES modules on every Node.js the `engines` floor admits.

## Install

Install the published package:

```bash
npm install @ashtonian/quarry
```

To build and package a local checkout from this directory:

```bash
pnpm install --frozen-lockfile
pnpm run build
pnpm pack
```

Install the resulting tarball in the consuming project with `npm install /path/to/tarball.tgz`, or use your workspace package setup. The import name is `@ashtonian/quarry` for both registry and local installations.

## Quick Start

```typescript
import { createClient, filter } from "@ashtonian/quarry";

interface Product {
  id: string;
  name: string;
  category: string;
  price: number;
  labels: Record<string, string>;
}

const client = createClient({ baseURL: "https://api.example.com/api", validateBeforeSend: true });
const products = client.resource<Product>("products");

const page = await products.list({
  filter: filter<Product>().where("category", "books").where("price", { $lt: 20 }).build(),
  sort: "-price,name",
  pageSize: 25,
  includeTotal: "exact",
});
console.log(page.items, page.page_info.total_count, page.page_info.end_cursor);
```

## Configuration

`createClient(cfg: ClientConfig)`:

| Option | Type | Default | Description |
|--------|------|---------|-------------|
| `baseURL` | string | — (required) | API origin and prefix (`https://api.example.com/api`); a resource's path and its schema are below it. A trailing slash is ignored |
| `headers` | `Record<string, string>` | none | Headers sent with every request (e.g. `Authorization`). Names are case-insensitive: a request's own `headers` replace them, and a `content-type` replaces the default rather than joining it |
| `fetch` | `typeof fetch` | `globalThis.fetch` | Fetch implementation every request goes through: the place for an authentication or retry wrapper ([generated SDKs](docs/generated-sdks.md#authentication-and-retry)) |
| `schemaPrefix` | string | none: schemas beside the collections | Path below `baseURL` of the schema endpoints, for a server that mounts them elsewhere: `{schemaPrefix}/schemas/{name}`, `{schemaPrefix}/schemas`. Slashes at either end are ignored; `createClient` throws `RangeError` for a prefix a [`request` path](#other-routes) may not be |
| `validateBeforeSend` | boolean | `false` | Validate filters, sorts, includes, expansions and their masks, facets, field masks, search, patches, create and replace bodies and the number of a key's values against the server schema before sending |
| `timeout` | positive integer (ms), at most 2^32 - 1 | `30000` | Per-request deadline, combined with any caller `AbortSignal`. `createClient` throws `RangeError` for any other value, `0` included |
| `maxURLLength` | positive integer | none: every list is a GET | Opts `list`, `listAll` and `facets` into a [body transport](#large-filters): the longest list URL sent as a GET, past which the same request is sent as a JSON body by `listBodyMethod`. Set it only once the server routes that method, as Go `exchange.Routes` does. `createClient` throws `RangeError` for any other value |
| `listBodyMethod` | `"POST"` or `"QUERY"` | `"POST"` | The method of a list past `maxURLLength`: `POST /{resource}/query`, or `QUERY /{resource}` ([RFC 10008](https://www.rfc-editor.org/rfc/rfc10008.html)), which a browser's preflight and every proxy on the way must allow ([large filters](#large-filters)). It has no effect without `maxURLLength`. `createClient` throws `RangeError` for any other value |
| `schemaMaxAge` | non-negative integer (ms), or `Infinity` | `60000` | How long a cached schema document is fresh ([the schema cache](#the-schema-cache)): past it, `schema()` and `validator()` fetch it again and wait, and a validating call validates against it while it is fetched again in the background; `0` fetches it again on every use, `Infinity` keeps it until `invalidateSchemas`. `createClient` throws `RangeError` for any other value |
| `maxResponseBytes` | positive integer | `10485760` (10 MiB) | The most bytes of a response body the client reads, as Go `quarryclient`'s `max_response_bytes`: past it the client reads no more and cancels the body; a 2xx is `ResponseTooLargeError`, and a refused request an `ApiError` of its status alone whose `cause` is that error. `createClient` throws `RangeError` for any other value |

## Server Contract

`client.resource<T>(path, { schema? })` is a collection at `{baseURL}/{path}`. Its schema document is `{baseURL}/{schemaPrefix}/schemas/{name}`, where `name` is the resource's registry name (Go: its table, the document's `resource`): `schema` when given, else the path's last segment. Relation targets are fetched by registry name too, and the [schema cache](#the-schema-cache) is keyed by it, so `schemas()` followed by any handle's `schema()` sends nothing while the documents are fresh. A collection served under another name than its table, `/api/work-orders` over `work_orders`, is `client.resource("work-orders", { schema: "work_orders" })`. A schema document for another resource than the one requested is `SchemaResourceError`. An empty path, and one a [`request` path](#other-routes) may not be, throw `RangeError`.

The client calls the routes Go `exchange.Routes` and `exchange.SchemaRoutes` build, which `quarryhttp` mounts on a `net/http` router; the [example server](../../examples/server/) serves every one, with `baseURL` set to its origin and `/api`. `request` sends to the server's own routes, and to quarry's with a header field the typed methods do not send ([other routes](#other-routes)). Every public method has a row:

| Client call | Request | Served in Go by |
|---|---|---|
| `list(opts)` | `GET /{resource}?filter=&sort=&cursor=&page_size=&include_total=&include_deleted=&search=&include=&facets=&fields=&expand=&fields[<relation>]=` | The list route: `Resource.ParseList`, then `Resource.List` (`Resource.ListPartial` under a `fields` mask) |
| `list(opts, { method: "POST" })`, or a list URL past `maxURLLength` | `POST /{resource}/query` with `{"filter": {…}, "sort", "cursor", "page_size", "include_total", "include_deleted", "search", "include": […], "facets": […], "fields": […], "expand": […], "fields[<relation>]": […]}` as `application/json` ([HTTP contract](../../docs/http-errors.md#the-same-request-as-a-post-body)) | The query route: `Resource.ParseListPost`, then as the GET; each transport's cursors continue the others' |
| `list(opts, { method: "QUERY" })`, or a list URL past `maxURLLength` with `listBodyMethod: "QUERY"` | `QUERY /{resource}` with the POST's body and media type ([HTTP contract](../../docs/http-errors.md#http-query)) | The list route's path: `Resource.ParseListPost`, then as the GET |
| `listAll(opts)` | `list` repeated with `cursor = page_info.end_cursor` while `page_info.has_next_page`, each page on the transport `list` would take; a next page without an `end_cursor`, or with the cursor just sent, is a `ResponseError` | The list route |
| `get(key, opts)` | `GET /{resource}/{value}/…?include=&fields=&expand=&fields[<relation>]=`, the key as `patch` sends it → the row, its `_relations`, `_truncated` and `_expanded` split off into `Row<T>`, and the answer's `ETag` | The item route: `Resource.ParseKey`, `Resource.ParseGet`, then `Resource.Get` (`GetPartial` under a mask); 304 for an `If-None-Match` naming the tag, a key that names no row 404 E2101, any other parameter E2067 |
| `create(body)` | `POST /{resource}` with one row's body (`application/json`) → `{ created }`, with the answer's `ETag` and `Location` | The collection's create route: `Resource.ParseCreateRequest`, then `Resource.Create`, answered 201; a key or unique value another row holds is 409 E2093, a reference that names no row 409 E2099 |
| `createMany(bodies)` | `POST /{resource}` with an array of row bodies → `{ created }` in the array's order, with no `ETag` or `Location` | The same route, all rows or none; past `write.max_rows` E2096, rows sharing a key E2097, a refusal naming its row by `index` |
| `create(body, { onConflict })`, `createMany(bodies, { onConflict })` | `POST /{resource}?on_conflict=<target>&resolution=merge\|skip` → `{ created, updated, existing, indexes }` | The create route with `quarry.OnConflict`: a row that conflicts on the target is written into the existing row, each member it names whole, or left as it stands; 201 when every row was created, else 200. An undeclared target, or `merge` on a resource that serves no update, E2067; a target that reaches past the tenant E2103; one the server fills E2104 |
| `replace(key, row, { ifMatch })` | `PUT /{resource}/{value}/…` with the row whole (`application/json`), under `If-Match` when given → `{ updated }` and the answer's `ETag` | The item route: `Resource.ParseReplaceRequest`, then `Resource.Replace` under the row's lock; a held member of another value 409 E2092, a stale `If-Match` 412 E2094, a server that requires preconditions 428 E2095 without one |
| `patch(key, input, { ifMatch })` | `PATCH /{resource}/{value}/…` with a JSON Merge Patch body (`application/json`), under `If-Match` when given: a path segment per key column, in key order, each escaped on its own with `encodeURIComponent`, so the key `["w1", "a/b"]` is `/stock/w1/a%2Fb` and a one-column key one segment (`/products/p01`) → `{ updated }` and the answer's `ETag` | The item route, a path parameter per key column: `Resource.ParseKey` reads each segment as its column's text, `Resource.ParsePatchRequest` the patch, then `Resource.Update(…, quarry.ByKey(key), …)`; a key that names no row is 404 E2101, a stale `If-Match` 412 E2094 |
| `patchMany(ids, input)` | `PATCH /{resource}?id[]=…&id[]=…` with a JSON Merge Patch body (`application/json`), each `id[]` the one value of a key of one column | The batch route: `Resource.ParseKey` per `id[]`, `Resource.ParsePatchRequest`, `Resource.Update(…, quarry.ByKeys(…), …)`; a key that updated no row is an item of `failed` (E2101) |
| `delete(key, { ifMatch })` | `DELETE /{resource}/{value}/…`, under `If-Match` when given → `{ deleted }`, the row as it stood | The item route: `Resource.Delete(…, quarry.ByKey(key), …)`, a soft delete on a resource with a deleted column; a key that names no row 404 E2101, a stale `If-Match` 412 E2094 |
| `deleteMany(ids)` | `DELETE /{resource}?id[]=…&id[]=…`, each `id[]` the one value of a key of one column → `{ deleted, failed? }` | The batch route: `Resource.ParseKey` per `id[]`, `Resource.Delete(…, quarry.ByKeys(…), …)`; a key that deleted no row is an item of `failed` (E2101) |
| `restore(key)` | `POST /{resource}/{value}/…/restore`, no body → `{ updated }` and the answer's `ETag` | The restore route of a resource with a deleted column: `Resource.Restore(…, quarry.ByKey(key), …)`; a key that names no row, deleted or not, 404 E2101 |
| `facets(fields, opts)` | `GET /{resource}?page_size=0&facets=a,b&filter=`, a list for no rows, or the same list's body on the transports `list` takes, with `"page_size": 0` → the page's `facets` | The list route, the page empty: `cursor`, `sort`, `include`, `expand`, `fields` or `fields[<relation>]` beside `page_size=0` is E2067, as are facets of a resource whose `operations` list no `facets`; the client refuses facets of no field as the server does, before sending |
| `schema()` | `GET /{schemaPrefix}/schemas/{name}` | `exchange.SchemaRoutes`'s document route: the document with its `ETag`, or 404 E2078 |
| `schemas()` | `GET /{schemaPrefix}/schemas` → `{ schemas: […] }` | `exchange.SchemaRoutes`'s list route |
| `validator()` | `schema()`'s request; one validator per cached document | The schema route |
| `invalidateSchemas(name?)` on the client | Nothing: the next use of the document, or of every document, sends `schema()`'s request | — |
| `resource(path, opts)` | Nothing: a handle whose calls send the requests above | — |
| `request(method, path, opts)` on the client | `{method} /{path}?{query}`, below `baseURL`, with `opts.body` as `application/json` when set | The route it names: one of `exchange.Routes`'s, or the server's own |
| `request(method, { key, path, query, body })` on a handle | `{method} /{resource}/{value}/…/{path}?{query}`: the collection, or the row `key` names with a path segment per key value as `patch` sends it, then `path` below either | The route it names: the server's own (an action on a row), or one of `exchange.Routes`'s sent with header fields of the caller's (`Prefer: return=minimal`) |

A handle's methods close over the handle, and the client's over the client, so none reads its receiver (each is declared `this: void`, which typescript-eslint's `unbound-method` accepts). A method destructured from its handle (`const { list, patch } = products`) or passed to a query library, iterator consumer or retry wrapper sends the requests and gives the answers and errors a call through the handle does, with `validateBeforeSend` on or off, sharing the handle's schema fetch. `listAll` sends nothing until its first page is asked for.

Members a list leaves zero (an empty `sort`, `include`, `facets`, `fields`, `expand` or `expandFields` mask, `pageSize: 0`) are not sent, so the server applies its defaults; a name list whose names join to nothing (`[""]`) is sent on neither transport. A list for no rows (`noRows`) beside a member that shapes rows (`pageSize`, `cursor`, `sort`, `include`, `fields`, `expand` or `expandFields`, the first in that order), or with neither `facets` nor `includeTotal`, throws the server's refusal before sending, a `SchemaValidationError` of E2067 naming the parameter (`page_size` for one asking for nothing), whatever `validateBeforeSend`. A GET joins a name list's elements by commas and the server splits them, so an element listing names apart by commas (`expand: ["a,b"]`) is those names: a POST body sends them split and `validateBeforeSend` checks them split, so both transports are the same request and the same verdict. `fields` is the response field mask, the members each item carries; the schema document lists the names it may hold (`mask.fields`), and `validateBeforeSend` refuses any other with E2071, as the server does. A server that reads the list with `Resource.ListPartial` selects only the columns the mask and the page need. `patch` throws `RangeError` before sending for a key of no value, and for a value no path segment carries: `""` is no segment, and URL parsing drops `"."` and `".."` from a path, escaped or not, so each would `PATCH` another path than the row's. `patchMany([])` throws `RangeError` too: it would `PATCH` the collection itself. A request carries `Content-Type: application/json` only when it has a body. `expand` names relations whose schema field is `expandable`: the page carries their keys in `_relations` and their rows, one hop away, in `_expanded`. `expandFields` is each expanded relation's own mask, sent as `fields[<relation>]`, names of the target resource's `mask.fields`; `validateBeforeSend` fetches the target's schema to check them, and refuses an unknown relation (E2071), one that is not expandable (E2083) and a mask of a relation the list does not expand (E2067). The server caps the rows per item and per page, and the schema states both: each expandable field's `expand_limit` (the relation's `ExpandLimit`) and the document's `list` bounds (`default_page_size`, `max_page_size`, and `max_expand_rows`, shared evenly among a page's expansions). Those page sizes are the resource's. An endpoint may set its own (`quarry.PageBounds`), which the document does not state, so `validateBeforeSend` does not judge the page size: a page too large to carry one row of each expansion per item is the server's to refuse, an `ApiError` of E2067 on `page_size`. `v.expandPerItem(relation, expand, pageSize)` computes the most rows each item carries under the resource's page sizes (0 is the default, a larger one is clamped to the maximum); pass the rows of the page the endpoint reads for the server's answer there. It throws the refusal of `expand` in the server's order: a name of no field (E2071) or of no expandable relation (E2083), then a page too large (E2067). More than three relations included and expanded together (E2083) is the server's to refuse, and it refuses them before a page too large. A document whose `list` bounds no page, a page size or `max_expand_rows` that is not a positive integer or a default page size past the maximum, is refused with a `RangeError` as it is fetched and by `new SchemaValidator`.

`search` is matched in the resource's search mode, which its schema document states (`search.mode`, typed `SearchMode`): `"substring"`, a row one of whose searched fields holds the query as one string, each character compared lower-cased, so `CORDLESS` and `rill` find "cordless drill" and `drills` does not; or `"language"`, stemmed words under the text search configuration `search.language`, every query word required in any order, so `drills` and `drill cordless` find it and `rill` does not. The client sends the query as written and matches nothing itself.

A list page is `{ items, page_info: { has_next_page, has_prev_page, start_cursor?, end_cursor?, total_count?, total_count_estimated?, total_count_at_least? }, _relations?, _truncated?, _expanded?, facets? }` — Go `filter.Page`. `total_count_estimated` flags a total that is the database's estimate, and `total_count_at_least` one the resource's bound on a count (the schema document's `list.totals_up_to`) stopped at: the list matches `total_count` rows or more. The document's `list.totals` are the `includeTotal` values the resource answers; another is E2067 on `include_total`. `_relations` carries `include` and `expand` projections: relation field → owner key → related keys (at most 100 per owner by default), each key its text: a one-column key's value, a key of several columns the compact JSON array of its columns' texts (`["1","a"]`); `_truncated` lists, per relation field, the owners whose ids were cut at that cap (an expansion's cap is the relation's `ExpandLimit`, 20 by default, and the owner's share of the page's `MaxExpandRows`). `_expanded` carries, per `expand` relation, each related row once by the key `_relations` names it by, under the relation's mask. `facets` carries the counts a list's `facets` option asked for, over the matched rows: field → buckets, a terms facet's by count with ties in the field's type order (numbers by value), a range facet's as declared. The list route answers them through `Resource.List`, which runs the list plan's facet statement; `facets(fields, opts)` asks the same route for a list for no rows. A patch returns `{ updated, failed? }`: `failed` lists the keys of a `patchMany` that updated no row, each with the server's `code` (E2101) and `error`.

## Filtering

```typescript
import { and, filter, not, or } from "@ashtonian/quarry";

// Gold-tier books and games titled "The …", or anything under 5.
const expr = or<Product>(
  filter<Product>()
    .where("category", { $in: ["books", "games"] })
    .where("name", { $like: "The %" })          // % any run, _ one character, \ escapes
    .where("labels", { $contains: { tier: "gold" } }), // JSON document containment
  { price: { $lt: 5 } },
);
const inRange = filter<Product>().where("price", { $gte: 1 }).where("price", { $lte: 5 }).build();
// { price: { $gte: 1, $lte: 5 } }
const notArchived = and<Product>(inRange, not<Product>({ category: "archive" }));
```

`filter<T>()` builds a conjunction of field conditions. It is immutable: each `where` returns a new builder, and copies its operand's plain data (objects, arrays, Dates), and `build()` returns a copy, so changing a value after passing it, or the expression `build()` returned, changes no builder. An operand that is not plain data, such as a class instance with a `toJSON`, is kept as the caller's value. A second `where` on a field merges its operators into the first; an operator the field already has, or a second condition beside a bare value, throws `RangeError`, so no call drops a condition already added. `and(...)`, `or(...)` and `not(...)` take expressions or builders and return expressions, as the Go client's `And`, `Or` and `Not` do: empty expressions match every row (`and()` is `{}`, an `or` holding one is `{}`), nested groups of the same kind flatten, and `or()` of nothing and `not({})`, which would match no row, throw `RangeError`.

Operator semantics are the server's: equality and ordering are case-sensitive (strings order by code point), `$contains` is a literal substring on strings, document containment on JSON fields and element containment on arrays, `$has_key` tests a JSON document for a top-level key (jsonb `?`), declared JSON paths are fields named `document.member`, and a predicate on a missing (NULL) value never matches, so `$ne` / `$nin` / `$not` exclude it. A plain object on a JSON field is document equality, unless it holds an operator or only `$` members: the server reads that object as operators, so compare such a document with `$eq`.

With a row type, `filter<T>()` takes any member with any operator, and a list sorts by, includes, counts and masks any name. [Typed resources](#typed-resources) narrow each to what the server takes.

## Typed resources

A resource's schema document says what the server takes: each filter field's `operators`, the sortable fields, the includable and facetable relations and fields, the field mask's names, and the members a create and a replace body write. A generated SDK declares that per resource as a type extending `ResourceCapabilities`, and the same builders, combinators, list options and write bodies, given the declaration where they take the row type, compile only what it declares:

```typescript
import { createClient, type FieldCapability, filter, type ResourceCapabilities, sort, type WriteCapability } from "@ashtonian/quarry";

interface Reviews extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, "eq" | "in">;
    stars: FieldCapability<number, "eq" | "gte" | "lte">;
  };
  sort: never;
  include: never;
  facet: never;
  mask: "id" | "stars";
  expand: never;
}

interface Products extends ResourceCapabilities {
  filter: {
    name: FieldCapability<string, "eq" | "ne" | "like" | "in">;
    category: FieldCapability<"books" | "games", "eq" | "in">;
    price: FieldCapability<number, "gt" | "gte" | "lt" | "lte">;
    labels: FieldCapability<Record<string, string>, "eq" | "contains" | "has_key">;
    reviews: FieldCapability<string, "some" | "none", Reviews>;
  };
  sort: "name" | "price";
  include: "reviews";
  facet: "category";
  mask: "id" | "name" | "price" | "category" | "labels";
  expand: "reviews";
  create: {
    fields: {
      id: WriteCapability<string, true>;
      name: WriteCapability<string, true>;
      category: WriteCapability<"books" | "games", true>;
      price: WriteCapability<number, true>;
      labels: WriteCapability<Record<string, string>>;
      reviews: WriteCapability<string[]>;
    };
    refused: never;
  };
  replace: {
    fields: {
      name: WriteCapability<string, true>;
      category: WriteCapability<"books" | "games", true>;
      price: WriteCapability<number, true>;
      labels: WriteCapability<Record<string, string>>;
      reviews: WriteCapability<string[]>;
    };
    refused: never;
    held: "id";
  };
}

const products = client.resource<Product, string, Products>("products");

const page = await products.list({
  filter: filter<Products>()
    .where("category", { $in: ["books", "games"] })
    .where("reviews", { $some: { stars: { $gte: 4 } } })
    .build(),
  sort: "-price",
  include: ["reviews"],
  facets: ["category"],
  fields: ["id", "name", "price"],
  expand: ["reviews"],
  expandFields: { reviews: ["id", "stars"] },
});

await products.create({ id: "p20", name: "Atlas", category: "books", price: 12, reviews: ["r1"] });

// None of these compiles:
products.list({ filter: { price: 10 } });                 // price declares no eq, so no bare value
products.list({ filter: { name: { $gt: "m" } } });        // name declares no gt
products.list({ filter: { labels: { tier: "gold", $has_key: "env" } } }); // a document member beside an operator
products.list({ sort: "name,-price" });                   // a comma list: write sort<Products>().asc("name").desc("price")
products.list({ include: ["category"] });                 // category is no includable relation
products.list({ expand: ["category"] });                  // category is no expandable relation
products.list({ expand: ["reviews"], expandFields: { reviews: ["name"] } }); // name is no field Reviews masks
products.facets(["name"]);                                 // name is not facetable
products.create({ name: "Atlas", category: "books", price: 12 }); // id is required
products.create({ id: "p20", name: "Atlas", category: "toys", price: 12 }); // toys is no category
products.replace("p20", { id: "p20", name: "Atlas", category: "books" }); // price is required
```

`client.resource<T, K, C>(path)` takes the declaration as `C`: it types the options of `list`, `listAll` and `get`, the fields and options of `facets`, and the bodies of `create`, `createMany` and `replace` (`CreateInput<C, T>`, `ReplaceInput<C, T>`), while `T` still types the items a page carries, the rows and the patches. Without `C` a handle is its row type's, and every untyped call compiles as it does without declarations. The type parameter `X` of `filter`, `sort`, `and`, `or`, `not`, `Filterable`, `FilterExpression`, `ListOptions`, `FacetOptions` and `SortField` is a row type or a declaration: a type that extends `ResourceCapabilities` is a declaration, any other type (`any` included) a row type.

| Declaration member | Schema document | What it types |
|---|---|---|
| `filter` | `filter.fields`, each entry's `operators` | The fields a filter names and each one's condition |
| `sort` | `sort.fields` | `SortField.field`, `sort<X>().asc` / `desc`, a sort string's term |
| `include` | the `includable` fields | `ListOptions.include` |
| `facet` | the `facetable` fields | `ListOptions.facets`, `facets(fields)` |
| `mask` | `mask.fields` | `ListOptions.fields`, and on the target's declaration the names of an expanded relation's `ListOptions.expandFields` |
| `expand` | the `expandable` relations | `ListOptions.expand` and the relations of `ListOptions.expandFields` (`ExpandableField<X>`, `ExpandFields<X>`) |
| `create` | the `create` section: its `fields`, each with `required`, and `refused` | The body of `create` and `createMany` (`CreateInput<X, T>`) |
| `replace` | the `replace` section: its `fields`, `refused` and `held` | The body of `replace` (`ReplaceInput<X, T>`) |

Each of `sort`, `include`, `facet`, `mask` and `expand` is a union of names, `never` for none; a member a declaration leaves out keeps the base's `string`, which takes any name, and a declaration without `create` or `replace` creates any part of a row (`Partial<T>`) and replaces with the row type, so a declaration states all eight. `filter` is a type literal (`{ … }`, not an interface, which has no index signature to extend the base's with) of `FieldCapability<V, Op, N>` by field name: `V` the value its operands take, `Op` the union of its operators, and `N` what its `$some`, `$none`, `$is` and `$is_not` filter. A relation's `N` is its target's declaration, a JSON array of documents' a type literal of `FieldCapability` by element path (the document's `elements`); without `N` those operators take what they take on a row type's member (`ElementCondition<E>` on a scalar array).

`create` and `replace` are the document's sections of the same names. `fields` is a type literal of `WriteCapability<V, R>` by member: `V` the value the body gives it (with `null` for a `nullable` member, a relation's keys for a relation), and `R` `true` when the body must name it (`required`), `false` by default. `refused` is the union of the members a response carries that the body may not name (E2091), `never` for none, and the replace section's `held` those it compares with the stored value (E2092 for another), typed as `T` carries them. A create body then takes each required member, each other member of `fields` optionally (left out, it takes its default or NULL) and no refused one; a replace body the same, each held member optionally, so the row a get read replaces it when its members agree with the declaration. An object literal naming a member the section does not list does not compile, as it would be E2076.

A typed filter takes:

- only declared fields, at every level of `$and`, `$or` and `$not`, which take the same typed expression;
- a bare value, which is `$eq`, only on a field that declares `eq`;
- an operator object holding only the field's declared operators, each with the operand it takes on a row type's member (`$in` a list of `V`, `$like` a string, `$exists` a boolean);
- on a JSON field, a bare document without `$` members; a document holding them is compared with `{ $eq: doc }`;
- under `$some`, `$none`, `$every`, `$is` and `$is_not`, the typed filter of `N`.

A typed sort string is one term, `"price"` or `"-price"`, or the text of a `sort<X>()` builder for the same declaration (`sort<Products>().desc("price").asc("name").toString()`). A comma list written by hand has no type that checks its terms, so it compiles only for a row type; write it as sort fields or with `sort<X>()`. `ExpandableField<X>` and `ExpandFields<X>`, the types of `ListOptions.expand` and `ListOptions.expandFields`, are the relations a declaration expands and, by relation, the field mask of its expanded rows (`fields[rel]`), each name one its target's declaration masks; a relation's target is the `N` its filter field declares.

Code generic over `X` cannot tell whether `X` is a declaration, so the types it derives stay unresolved there. A `FilterExpression<X>` parameter still takes an object literal at each call, and `filter<X>().where(field, value)` takes a `field` of `K extends FilterField<X>` and a `value` of `FilterValue<X, K>`:

```typescript
function byField<X, K extends FilterField<X>>(field: K, value: FilterValue<X, K>): FilterExpression<X> {
  return filter<X>().where(field, value).build();
}
```

A value typed from a row type, `T[K]` with `K extends keyof T & string`, is not a `FilterValue<T, K>` in generic code and does not compile as `where`'s operand: type it `FilterValue<T, K>`, as above.

The declarations check object literals as TypeScript checks any: an operator object or document held in a variable of a wider type (`Record<string, unknown>`) is checked by that type alone. A declaration states the schema document it was generated from; the server validates every request against the document it serves now, and `validateBeforeSend` checks that one before sending. Regenerate the declarations when the server's grammar changes. `src/filter/capabilities.test.ts` holds this package's fixture declarations to the recorded schema documents, every name list and relation target, and validates each name they type a mask or an expansion by against those documents, so its typed tests fail when the server's capabilities move.

## Facets

```typescript
const counts = await products.facets(["category"], { filter: { price: { $lt: 20 } } });
// { category: [{ key: "books", count: 89 }, …] }

const page = await products.list({ filter: { price: { $lt: 20 } }, facets: ["category"] });
// page.facets: the same counts beside every page of the list
```

`facets` sends a list for no rows (`page_size=0`): the list route counts the whole match and reads no page. It takes the transports `list` does, by `maxURLLength` and by `method`.

## Large filters

A filter travels in the list URL, and the proxies, CDNs and load balancers in front of a server cap URL length, commonly at 8 or 16 KB. A filter by a large set of keys passes that cap long before the server's own limits. The same list request can instead travel as a JSON body, in a `POST` to the collection's `/query` or in a [`QUERY`](../../docs/http-errors.md#http-query) of the collection itself. Go `exchange.Routes` serves both beside the list route (`Resource.ParseListPost`); `POST /{resource}` is the create route.

The client sends every list as a `GET` until you opt in, because a server that does not route the body answers 404 or 405. Once the server routes it:

```typescript
// Every list whose URL would pass 2000 characters is sent as a body, by POST
// unless listBodyMethod is "QUERY".
const client = createClient({ baseURL: "https://api.example.com", maxURLLength: 2000, listBodyMethod: "QUERY" });
const products = client.resource<Product>("products");

const page = await products.list({ filter: { id: { $in: ids } }, pageSize: 100 });

// Or choose the transport per call, whatever maxURLLength says.
const viaPost = await products.list({ filter: { id: { $in: ids } } }, { method: "POST" });
```

`QUERY` is safe and idempotent by its method, where a `POST` says nothing of being a read. It needs more of what lies between:

- **Browsers.** A page at another origin than the API's sends a `QUERY` only once a preflight allows it: the server's answer must name `QUERY` in `Access-Control-Allow-Methods`, and `Content-Type` and any credential header (`Authorization`) in `Access-Control-Allow-Headers`. Otherwise the call rejects with the `TypeError` `fetch` throws ([an example policy](../../docs/http-errors.md#http-query)). The `POST` needs `Content-Type` allowed, for its JSON, but no method.
- **Proxies.** A proxy, gateway or CDN may refuse a method it does not know. Try it on your deployment first.

A refused list is the call's error on every transport, a 405 or 501 of a `QUERY` included: the client does not send it again by another method.

`listAll` and `facets` take the same option, and a walk follows cursors on each transport: a cursor from one continues on another. `patchMany` always sends its ids in the `PATCH` URL, past `maxURLLength` or not: the batch route has no body form for its keys.

## Reads and writes of a row

A handle reads and writes one row by its key, as `patch` names it, and creates and deletes rows in batches. Each one-row answer of routes that tag rows (Go `exchange.WithTagger`) carries the row's state in its `ETag` field, and the client returns it as `etag`; a write names the state it was decided on with `ifMatch`, and the server writes it only while the row is still in that state, under the row's lock.

```typescript
// POST /api/products: one row; members it leaves out take their default, or NULL.
const made = await products.create({ id: "p14", name: "Linen Shirt", category: "clothing", price: 35 });
console.log(made.created[0], made.location); // the row as created, "/api/products/p14"

// GET /api/products/p14?fields=id,name,price: the members in item, the row's state in etag.
const { item, etag } = await products.get("p14", { fields: ["id", "name", "price"] });

// PUT /api/products/p14 under If-Match: the row whole, as a get read it (no mask), changed.
const whole = await products.get("p14");
if (whole.etag === undefined) throw new Error("the products routes tag no rows");
const replaced = await products.replace("p14", { ...whole.item, price: 32 }, { ifMatch: whole.etag });

// The tag the replace moved past is 412 E2094, and nothing is written.
try {
  await products.patch("p14", { price: 30 }, { ifMatch: whole.etag });
} catch (err) {
  if (!(err instanceof ApiError) || err.code !== Code.PreconditionFailed) throw err;
}

// DELETE /api/products/p14, then POST /api/products/p14/restore, on a resource with a deleted column.
await products.delete("p14", replaced.etag === undefined ? undefined : { ifMatch: replaced.etag });
await products.restore("p14");

// Batches: a POST of an array, all rows or none; DELETE ?id[]=p15&id[]=p99, a key that reached no row in failed.
await products.createMany([{ id: "p15", name: "Kettle", category: "home", price: 25 }]);
const { deleted, failed } = await products.deleteMany(["p15", "p99"]);
console.log(item, etag, deleted, failed);
```

`get(key, opts)` takes the projection a list takes of its items, `include`, `fields`, `expand` and `expandFields`, typed by the handle's declaration ([typed resources](#typed-resources)) and, under `validateBeforeSend`, validated as a list's. It resolves a `Row<T>`: the row's members in `item`, and `_relations`, `_truncated` and `_expanded` beside it, as a page carries them of its items. A row the caller's scope does not reach, deleted or never written, is an `ApiError` of 404 (E2101).

`create(body)` sends one row. Its body type is `CreateInput<C, T>`: on a handle whose declaration states its `create` section ([typed resources](#typed-resources)) the members that section writes, each required one required, and `Partial<T>` otherwise. It resolves `{ created }` with the answer's `etag` and `location`, the created row's URL as the server sent it. An array is `RangeError` before sending; `createMany(bodies)` sends one, written all or none, and its answer carries no `etag` or `location`, since no one row is its subject. An empty batch is `RangeError` too. A key or unique value another row holds is 409 E2093, two rows of the batch sharing one 422 E2097, a batch past the document's `write.max_rows` 422 E2096; a refusal of one row names it by `index`.

`onConflict: { target, action }` makes either resolve a row that conflicts on `target` rather than fail ([resolving conflicts](../../docs/writes.md#resolving-conflicts)): `target` is a unique constraint the document lists in `unique` or `KEY_CONFLICT` (`"$key"`) for the key, and `action` is `"merge"`, which writes each of the row's members into the existing row whole, as a replace writes it, keeps the members the row does not name, and needs the resource's `update` operation, or `"skip"`, which leaves it as it stands. The answer holds the rows created in `created`, the existing rows the merge changed, as it left them, in `updated`, those left as they stood in `existing`, and in `indexes` each one's position among the bodies, so `indexes.updated[i]` is the body `updated[i]` came from. A create of one row carries its `etag` whatever its outcome, and its `location` only when it was created. An empty target or another action is `RangeError` before sending. A row that conflicts with a row the caller's scope does not reach is 409 E2093, as without `onConflict`, so the answer tells nothing of rows outside the scope.

```ts
const res = await devices.createMany(rows, { onConflict: { target: "devices_serial", action: "merge" } });
// res.created, res.updated, res.existing; res.indexes?.created …
```

`replace(key, row)` writes the row whole: each member the replace writes takes `row`'s value, and one `row` leaves out its default, or NULL. Its body type is `ReplaceInput<C, T>`, the declaration's `replace` section, or the row type `T` without one. Send the row as a get read it, changed. A member the replace does not write, the key or a create-only, server or read-only field (the document's `replace.held`), is compared with the stored value, and another value is 409 E2092; a row read under a `fields` mask would reset every member the mask left out, so read it whole. `delete(key)` resolves `{ deleted }`, the row as it stood; on a resource with a deleted column it is a soft delete, which `restore(key)` reverses. `deleteMany(ids)` names each row by one `id[]` value and refuses a tuple as `patchMany` does; each key that deleted no row is an item of `failed`, with its code (E2101). A restore takes no precondition: a deleted row is outside every read, so no tag a client holds names its state.

`ifMatch` is the tag a get or a write of the row answered, or an array of them, any of which may hold: `replace`, `patch` and `delete` send it as `If-Match`, the tags joined by `", "` as the server sent each. A tag the row no longer has is an `ApiError` of 412 (E2094) with nothing written, so read the row again, reapply the change and send the new tag; on routes built with `exchange.RequirePreconditions` a write without one is 428 (E2095). An empty tag, an empty array, or `ifMatch` together with an `If-Match` in the call's `headers` is `RangeError` before sending. Each `etag` is absent from routes that tag no rows.

Under `validateBeforeSend`, `create` and `createMany` validate each body against the document's `create` section and `replace` against its `replace` section, as the server parses them (`validateCreate`, `validateCreateMany`, `validateReplace` on `SchemaValidator`): a member the body must name and leaves out is E2090, one the body does not write E2091, one no field has E2076, and each value is held to its field's type, enum and bounds, and a list, a column of structs included, to its element counts (E2077). The members of a typed document within a value, and the rules its `members` state, are the server's to judge. `onConflict` is validated against the document too (`validateConflict`): a target neither `KEY_CONFLICT` nor in `unique` is E2067 on `on_conflict`, and `merge` where `operations` lists no `update` E2067 on `resolution`. A key of another number of values than the document's `key` columns is `RangeError`, as for `patch`.

In a browser, `ETag` and `Location` are not CORS-safelisted response headers: a cross-origin page reads them, and so `etag` and `location`, only when the server lists them in `Access-Control-Expose-Headers`. A write with `ifMatch` sends a header that is not safelisted either, so the preflight's `Access-Control-Allow-Headers` must name `If-Match`.

## Patching

`patch` sends a JSON Merge Patch (RFC 7396): a field set to a value replaces it (objects merge recursively, their `null` members delete keys), a field set to `null` removes it.

```typescript
await products.patch("prod-123", { name: "Updated", labels: { tier: "gold", legacy: null } });
await products.patchMany(["id1", "id2"], { category: "archive" });

// prefs: { city: string; units: string; label?: string }: the city changes, units keeps its stored value.
await accounts.patch("one", { prefs: { city: "Bath" } }); // body {"prefs":{"city":"Bath"}}

// A key of several columns: the schema's key is ["warehouse_id", "sku"].
const stock = client.resource<Stock, [string, string]>("stock");
await stock.patch(["w1", "a/b"], { qty: 3 }); // PATCH /stock/w1/a%2Fb
```

The input type, `PatchInput<T>` (shared by `patch` and `patchMany`), takes any subset of the row's fields, and types a JSON object field as a merge document, `MergeDocument<T>`: any subset of its members at every depth, so a caller names only the members to change and never supplies a sibling's value just to satisfy the compiler (a value that, sent, would overwrite whatever another writer stored there). Each member keeps its leaf type (`MergeValue<T>`); an array replaces the stored array whole, so its elements need their full type, and a value with `toJSON` (a `Date`) replaces as itself. A complete object is still a valid merge document, as long as it holds no `null` for a member the type always carries (below). The body is the input as given; the server merges it into the stored document, leaving the members it does not name.

`null` follows the server's rules for removal. On a field of the row it clears the field, which the server takes where the schema marks the path `nullable`, its `allowed_ops` list `remove` and it is not marked `required`, a field required on patch, whose `null` is E2064 (checked by `validateBeforeSend`). Within a document it removes a member, and compiles only on a member the type says may be absent: one declared optional (`label?: string`, a Go member with `omitempty`) or an index-signature entry (`Record<string, V>`, a Go map's key). A member the type always carries (`units: string`, even when typed `string | null`) is one the server's Go type writes back on every encode, so the server refuses its removal (E2077) and the type takes no `null` for it. A merge into an optional member or a map entry the stored document lacks must carry every member that type requires, which only the server can judge (E2077) ([typed document behavior](../../docs/patches.md#typed-document-behavior)).

`patch` takes the row's key: one value for a key of one column, a tuple of a value per column, in key order, for a key of several (the schema document's `key`). The handle's second type parameter is the key's type (`ResourceKey`), one value (`KeyValue`) by default, so a key of another arity does not compile. A key value is a string, a finite number, a bigint or a boolean, sent as its text: the server reads each segment as its column's text (Go `Resource.ParseKey`), an integer column's as decimal digits, so pass a 64-bit integer past 2^53 as a bigint or a string. With `validateBeforeSend`, a key of another number of values than the schema's `key` columns throws `RangeError` before sending, since the server's item route has a segment per column and would not route it.

`patchMany` names each row by one `id[]` value, which has no form for a key of several columns: a tuple throws `RangeError`, as does, with `validateBeforeSend`, any `patchMany` on a resource whose schema `key` has several columns, and the handle's type takes no tuple. Patch such rows one by one with `patch`.

`JSON.stringify` writes some values that are not `null` as `null`: `NaN`, `Infinity` and `-Infinity`; an invalid `Date` (its `toJSON` is `null`) and any other `toJSON` that returns `null`; and `undefined`, a function or a symbol in an array. A merge patch reads `null` as removing the member: `{ score: NaN }` or `{ seen: new Date("") }` would clear a nullable field exactly as `null` does, and inside a JSON document the server cannot tell it from an intended deletion; in a filter it is a NULL comparison. The client encodes every JSON payload it sends (a patch body, a list's or a facet request's filter, a POST list body, a `request` body) through one encoder that refuses such a value with `UnencodableValueError` before anything is sent, whether or not `validateBeforeSend` is set and before any schema fetch, as Go's `encoding/json` refuses one; a number is its subclass `NonFiniteNumberError`. Its `pointer` is the member's JSON Pointer within the payload (`/prefs/readings/2`), its `payload` which payload (`"patch"`, `"filter"`, `"list body"` or `"request body"`), its `value` the value as passed. Explicit `null`, finite numbers and every other JSON value are sent as `JSON.stringify` writes them; an object member that is `undefined` is left out, as `JSON.stringify` leaves it. A caller that used `NaN` to clear a field sends `null` instead.

## Other routes

quarry's routes are the handle's methods. A server serves its own routes beside them (an action on a row, a report), and `request` sends to them with the client's own transport: its base URL, headers, timeout and `fetch`, the payload encoder, and the error decoding of the resource methods. It is how a generated SDK binds those routes without a second HTTP client. It also sends to quarry's routes with a header field the methods do not set, such as `Prefer: return=minimal`.

```typescript
interface Archive {
  reason: string;
}

// POST /api/products/prod-123/archive with a body
const archived = await products.request<Product, Archive>("POST", { key: "prod-123", path: "archive", body: { reason: "discontinued" } });
// POST /api/stock/w1/a%2Fb/recount, answered 204
await stock.request<undefined>("POST", { key: ["w1", "a/b"], path: "recount", response: "none" });
// PATCH /api/products/prod-123 with Prefer: return=minimal, answered 204
await products.request<undefined>("PATCH", { key: "prod-123", body: { price: 30 }, response: "none" }, { headers: { Prefer: "return=minimal" } });
// Any path below baseURL
const status = await client.request<{ status: string }>("GET", "status");
```

`client.request(method, path, opts?, reqOpts?)` sends to `path` below `baseURL`, slashes at either end ignored. A handle's `request(method, opts?, reqOpts?)` sends to its collection, or to the row `opts.key` names: a path segment per key value, in key order, written, escaped and refused as `patch` does it (a key of no value, or a value spelt `""`, `"."` or `".."`, is `RangeError` before sending), with `opts.path` below either. A `path` is sent as given, so escape a dynamic segment of it with `encodeURIComponent`, which leaves `.` and `..` as they are. A path with a query or fragment, an empty segment, a `.` or `..` segment, spelt with dots or escaped (`%2e`), an ASCII control character or a `%` that escapes no byte is `RangeError` before sending: URL parsing in the client, a proxy or the server's router resolves a dot segment, so `items/../admin` would reach `/admin`. Go's `quarryclient` refuses the same paths in `Call.Path`, and both hold to `testdata/request_paths.json`. Query parameters go in `opts.query`, a `URLSearchParams` or a record of strings. `opts.body` is the JSON body, sent as `application/json`; unset, the request has no body and no `Content-Type` (`null` is a body). `reqOpts` carries the call's `headers` and `signal`, as for every method, and the method is sent as given.

`R` is the response type and `B` the body's, both stated by the caller and checked by nothing at run time. A request never reads the schema, so `validateBeforeSend` changes nothing it sends; a handle's key type `K` still holds a key's arity at compile time. What a call resolves follows `opts.response`:

| `response` | 2xx with a JSON body | 204, empty or non-JSON 2xx | Non-2xx |
|---|---|---|---|
| `"json"` (default) | The body, as `R` | `ResponseError`, as `list` and `patch` read it | `ApiError`, as the resource methods read it: quarry's error body, an RFC 9457 problem, or the status |
| `"none"` | `undefined`; the body is discarded | `undefined` | The same `ApiError` |

`"none"` compiles only for an `R` that `undefined` is (`undefined`, `void`, or the default `unknown`), so a call that resolves nothing is typed so; a route answered 204 takes `"none"`. A body holding a value JSON would write as `null` (`NaN`, an invalid `Date`) is `UnencodableValueError` (`payload` `"request body"`) before anything is sent. Like every method, `request` does not read its receiver: a binding may destructure it.

## Schema Discovery & Validation

```typescript
const v = await products.validator();
v.filterableFields();       // ["category", "id", "labels", "name", "price"]
v.operatorsFor("price");    // ["eq", "ne", "gt", "gte", "lt", "lte", "in", "nin"]
v.enumValuesFor("category");
v.includableFields();       // relation fields a list can `include`
v.expandableFields();       // relation fields a list can `expand`
v.relationTarget("reviews"); // the resource whose rows an expansion of reviews returns
v.expandPerItem("reviews", ["reviews"], 50); // the most reviews each item of a 50-row page carries, under the resource's page sizes
v.maskableFields();         // the names a `fields` mask may hold
v.keyColumns();             // ["id"]: the key columns, in key order
v.serves("facets");         // whether the document's operations serve facets
```

The document lists every name the server's filter accepts, the resource's key included whether or not it is tagged, and for each the operators the server takes on it: a field that declares one NULL test (`null`, `not_null`, `exists`) lists all three. `filterableFields()` and `operatorsFor()` read them as listed.

The document also says how the resource's rows are written: `operations`, the verbs the server serves (`ResourceOperation`), so a UI offers only those, and `v.serves(operation)` reads them, a document that lists none (one no route of quarry's serves) serving every one; `key_source` (`KeySource`: `client`, `generated`, `client_or_generated` or `database`), where a created row's key comes from, the create body's key members optional under `client_or_generated`, where the server makes the key of a body that names none; `tenancy` (`Tenancy`: `tenant`, `global` or `none`), whose rows the resource holds, the server refusing a tenant-scoped request to a `none` resource with E2122; `create` and `replace` (`BodySchema`), the members of each body, each a `BodyFieldSchema` with its value's `ValueSchema`, `required` and constant `default`; in `create`, `replace` and `patch`, a typed document's `members` (`ValueSchema.members`, through a list's `element` and a map's `values`), each a `BodyFieldSchema` saying what that section's write does with the member left out, `required` where it refuses to and `default` where it gives the member more than its zero value, with the member's constraints; in `patch`, a path a patch may not clear marked `required`, its `allowed_ops` without `remove`; and each filter field's `writable`, the verbs (`WriteOperation`) that take it from a client.

The schema document carries its format version; the client reads version `SCHEMA_VERSION` and refuses any other with `SchemaVersionError`, so a document whose members changed meaning never validates a request. With `validateBeforeSend: true` the schema is fetched from the [cache](#the-schema-cache) and every filter, sort, include, expansion, facet, field mask, search, `includeTotal`, `includeDeleted` and patch is validated first, by `list` and `facets` alike. An `includeTotal` the document's `list.totals` leaves out, `"exact"` on a resource that answers estimated totals alone, throws the server's E2067 on `include_total`; a document without `totals`, from a server that predates it, leaves the parameter to the server. `includeDeleted` on a resource whose document says it keeps no deleted rows (`list.deleted_rows: false`) throws the server's E2067 on `include_deleted`; a document without `deleted_rows`, from a server that predates it, leaves the parameter to the server. A list is checked in the order the server parses it (`include_total`, `include_deleted`, search, the filter, sort, include, facets, the field mask, the expansions), so a list with several faults is refused with the server's first, naming the same field or parameter; `testdata/filter_conformance.json` holds a search beside an unknown filter field, `include_deleted` beside a search and an exact `include_total` beside `include_deleted`, each with what the server's refusal names. Validation reads the JSON the request sends, encoded once and read by the transport too: a `Date` is checked as the RFC 3339 text it travels as, and an `undefined` member, which the wire never carries, is neither refused nor counted against `max_operations`; a search on a resource whose schema has no search enabled is E2067, as the server answers, and so are facets of a resource whose `operations` list no `facets` (`validateFacetsServed`), after the list's other checks, as exchange's list route refuses them once the list parses and as its OpenAPI document leaves them out; `facetableFields()` is then empty. A patch path is looked up as the server looks it up: its exact key, else the most specific `*` / `**` pattern that matches it. A filter's relation predicates (`$some`, `$none`, `$is`, `$is_not` on a field whose `relation.target` names another resource) validate against that resource's schema, which the client fetches the same way, two levels deep; a JSON array of objects' element filters validate against its `elements`, and a scalar array's element conditions (`{"$some": {"$gte": 5, "$lt": 10}}`, typed by `ElementCondition<E>`) against its `element`, as do its `$contains` members. A membership patch path whose relation targets a key of several columns lists them in `key` (`RelationKeyColumn`: `data_type`, `wire`, `number_kind`), and each of its values is an array of a value per column, in key order, validated as that column, repeats counted once. `validateFilter` (with an optional `RelatedSchemas` lookup), `relatedTargets`, `validateSort` and `validatePatch` are also exported for direct use.

Concurrent calls that need a resource's schema share one request, sent with the first call's headers. It runs under the client's `timeout`, not any one call's `signal`: a call whose signal aborts rejects with the signal's reason while the others keep waiting, and the request is cancelled once every waiting call has aborted. A call with no signal always waits for the result. A failed, cancelled or refused fetch is retried by the next call; only a schema the client reads is cached.

### The schema cache

The client caches one document per registry name, with the time the server last served it. A document is fresh for `schemaMaxAge` (a minute by default). The next `schema()` or `validator()` after that fetches it again and waits for the answer. A validating call after that validates against the cached document and fetches it again in the background (stale-while-revalidate), so the request waits on no schema request; when that fetch fails, the cached document stays (stale-if-error) and the next validating call tries again. A document is fetched once at a time per registry name, whoever asks; a caller that joins a background fetch and aborts does not cancel it. A document's identity is its `resource` and `revision`, a hash of its content the server computes: a document fetched again with the cached one's revision keeps the cached object, frozen as before, and with it the validator built from it, while another revision replaces both. `schemas()` caches each document it lists the same way, and caches none of a listing it refuses a document of.

A server whose grammar differs per request (Go `quarry.RegisterResourceViews`, a tenant's declared fields) serves each request the document of its view, with that view's revision. The cache holds the documents this client's requests see: a client is one view, its `headers` and its `fetch`'s credentials picking it. `client.invalidateSchemas(name)` drops one document and `client.invalidateSchemas()` every one, so the next use fetches it; call it when what picks the view changes, such as the user or tenant a `fetch` wrapper authenticates as. A fetch in flight at the call still answers its callers, and caches nothing.

A cached document can be out of date: for up to `schemaMaxAge`, and past it until its background fetch brings back the current one. So with `validateBeforeSend`, a request refused against a document the call took from the cache is validated once more against the documents the server serves now, the resource's and its relation targets', fetched again: a field the view has just gained is sent rather than refused. The request is refused only when that second pass refuses it too, at the cost of one schema request per refusal. The second pass waits for its fetch, joining one in flight. When that fetch fails, the request is sent as it is: the server validates every request, so a refusal the cached document had right comes back from the server with the same code, and one it had wrong does not fail a request because the schema route is down. A call whose `signal` aborts during the fetch still rejects with the abort's reason and sends nothing. A request admitted, or refused against a document the call itself fetched, sends no extra request.

The client sends no `If-None-Match` of its own: in a browser that header would make a cross-origin schema request a preflighted one, which a server's CORS policy may refuse. A browser's HTTP cache that has stored the document revalidates it with the server's `ETag` itself, without a preflight, so a 304 saves the body there; elsewhere each fetch reads the whole document, a few kilobytes once per `schemaMaxAge`.

Go-emitted corpora pin client to server: `testdata/filter_conformance.json` records the server's verdict and error code on filters, sort strings and list requests, `testdata/patch_conformance.json` on merge patches, and `testdata/create_conformance.json` and `testdata/replace_conformance.json` on create bodies, create batches and replace bodies (with the batch row a refusal names), each with the schema documents the registry serves; the client validates every input against those documents and must give the same answer. A schema document without a filter, patch or sort section validates as one with no fields, as the server answers: each name is E2071, E2076 or E2079 (E2078 is the schema route's 404 for a resource the server does not register, read as an `ApiError`). Patch validation checks what the server checks per path — patchable, null only where `nullable`, the value's type, an integer within its Go kind (`number_kind`, exactly for kinds of 32 bits or fewer, and for every kind when the path's `wire` is `"string"`), the enum, the bounds (`min_length` / `max_length` in code points; `minimum` / `maximum`, exact decimal text compared exactly with an integer or decimal and at the kind's precision with a float), an array's element type and element counts (`min_items` / `max_items`) with each element's enum and bounds, a relation's list of keys and their count once repeats are removed (`max_relation_values`, E2119), and the operation count. A field or path whose schema `wire` is `"string"` (Go `json:",string"`) takes its value as a JSON string holding it (`"9007199254740993"`, never a bare number), which the client checks as the server reads it; a 64-bit integer is then compared exactly, so declare such fields `string` in generated types. Left to the server: timestamp and UUID spellings, 64-bit integer ranges of filter operands, values inside JSON documents, the `$contains` members of an array whose schema names no `element`, geo operand shapes in filters, nesting and cost bounds, and server-specific policy.

## Errors

| Error | When | Fields |
|---|---|---|
| `ApiError` | Non-2xx response | `status` (the response's), `code` (matched against `Code`), `message`, `body` (`{code, message, path?, index?, details?}`: `path` is the JSON Pointer of the patch member and `index` the JSON Patch operation a patch error is about), `problem` (the RFC 9457 document, or `undefined`), `errors` (its field errors, or `[]`), `cause` (a `ResponseTooLargeError` when the body was past `maxResponseBytes` and so not read) |
| `ResponseError` (an `ApiError`) | A 2xx without the JSON body the call reads: a 204, an empty 200, a proxy's HTML 200 (a `request` with `response: "none"` reads none); a body without the members the call reads (a page's `items` array and `page_info.has_next_page`, a get's row object, a create answer's `created`, a patch, replace or restore answer's `updated`, a delete answer's `deleted`, a schema's `resource`, a schema list's `schemas`); and from `listAll`, a page that says it has a next page without an `end_cursor`, or repeats the cursor it was asked with | `status`, `url`, `code` `""`, `message` naming the status, URL and reason |
| `ResponseTooLargeError` (a `ResponseError`) | A 2xx body past `maxResponseBytes`; the client read no more of it and cancelled the rest. A refused request's is the `cause` of its `ApiError` | as `ResponseError`, and `limit`, the bound in bytes |
| `UnencodableValueError` (a `RangeError`) | A payload holds a value `JSON.stringify` would write as `null` though it is not `null` ([above](#patching)); nothing was sent | `payload` (`"patch"`, `"filter"`, `"list body"`, `"create body"`, `"replace body"`, `"request body"`), `pointer` (the member's JSON Pointer within it, `""` for the payload itself), `value` |
| `NonFiniteNumberError` (an `UnencodableValueError`) | The value is `NaN`, `Infinity` or `-Infinity` | as `UnencodableValueError`, `value` a number |
| `SchemaResourceError` | The schema endpoint answered another resource's document than the registry name requested | `requested`, `resource` |
| `SchemaValidationError` | Client-side validation failed: under `validateBeforeSend`, or, whatever it, a list for no rows the server refuses | `code` (the E-code the server would return), `field`, `detail`, optional `constraint` / `limit`, and `index`, the create batch row it is about, as the server's error names it |
| `SchemaValidationErrors` | Multiple merge-patch members or values failed | `errors` (ordered individual failures); inherited `code`, `field`, `detail` and constraint metadata identify the first |
| `SchemaVersionError` | The server's schema document is in a format version this client does not read | `resource`, `version` (as served), `supported` (`SCHEMA_VERSION`) |
| `RangeError` | A schema document, fetched or passed to `new SchemaValidator`, whose `list` bounds no page: a page size or `max_expand_rows` that is not a positive integer, or a default page size past the maximum | `message` naming the resource and the three bounds |
| `RangeError` | Before sending: a key no path segment carries, or under `validateBeforeSend` of another number of values than the schema's `key`; a `request` path, resource path or `schemaPrefix` with a query, a fragment, an empty, `.` or `..` segment, a control character or a malformed escape; an `ifMatch` naming no tag, or beside an `If-Match` header; a batch of no row; an array passed to `create`; a tuple in a batch's `id[]` | `message` naming the call and the reason |

`validatePatch` reports every independent member/value failure in sorted member order. Declared rules set `constraint` to `enum`, `minlen`, `maxlen`, `min`, `max`, `minitems` or `maxitems`, and `limit` to the schema bound text (comma-separated enum allowlist). Type failures leave both undefined. Single failures remain `SchemaValidationError`; the aggregate extends that class, so `instanceof SchemaValidationError` and its first field/code remain useful. [Go error contract](../../docs/patches.md#validation).

`ApiError` reads two error bodies. A JSON object with string `code` and `message` is quarry's error body and is kept as `body`. An RFC 9457 problem document is kept as `problem`. It is one when sent as `application/problem+json`, and otherwise only when its `type` is an absolute URI or it has a string `title` and an integer HTTP `status`; a lone `status` or a bare-word `type` belongs to other error envelopes. The problem holds `type` (resolved against the response URL without its query and fragment, as `instance` is, so a fragment-only reference carries none of a list's filter or search text into `code`; `"about:blank"` when absent or empty), `title`, `status`, `detail`, `instance` and every other member under `extensions`. A standard member of the wrong type is dropped, as RFC 9457 requires; `problem.status` is advisory and never replaces `ApiError.status`. A problem that is not also in quarry's shape sets `code` from its `code` extension, else its `type` (`""` for `about:blank`), and `message` from `detail`, else `title`. `errors` holds the object entries of the problem's `errors` extension (RFC 9457 §3) as `FieldError`s, with the `pointer`, `detail` and `code` members each sends as strings; everything else stays in `problem.extensions`. Any other body (an HTML error page, an empty body, other JSON) gives `code` `""` and the status text as `message`. The client sends `Accept: application/json, application/problem+json`. Go's `quarry/client` reads every body alike (`client.DecodeErrorResponse`): both replay `testdata/error_bodies.json`, so one server's errors carry the same code, message, problem and field errors to either client.

```typescript
try {
  await products.patch("prod-123", { price: -1 });
} catch (err) {
  if (!(err instanceof ApiError)) throw err;
  console.warn(err.status, err.code, err.message, err.problem?.instance);
  for (const field of err.errors) console.warn(field.pointer, field.code, field.detail);
}
```

All of it is server-supplied text; treat it as untrusted.

A condition is matched by its code, not by an error class per condition: `Code` names every code quarry answers, as Go's `client.Code` constants do, without their prefix (its `NotFound` is E2101, `Conflict` E2093, `PreconditionFailed` E2094, `ReferenceViolated` E2099), and its tests hold it to the server's catalog (`testdata/error_codes.json`). `ApiError.code` stays a `string`, since an application may answer codes of its own, and is `""` for an answer that carries none.

```typescript
try {
  await products.create({ id: "p01", name: "Atlas", category: "books", price: 12 });
} catch (err) {
  if (!(err instanceof ApiError)) throw err;
  if (err.code === Code.Conflict) console.warn("p01 exists");
  else throw err;
}
```

Validation codes match the Go parser: E2071 unknown field, E2072 operator not allowed, E2073 value type mismatch, E2062 non-array membership value, E2086 malformed `$and` / `$or` / `$not`, E2087 value outside the enum, E2116 non-string UUID, E2079 / E2081 sort field (unknown, or named twice) / count (blank items count toward none), E2064 / E2066 / E2076 patch operation / size / path, E2086 a create or replace body that is not a JSON object, E2090 / E2091 a body that leaves out a member it must name / names one it does not write, E2077 a body member's value, E2096 a create batch past `write.max_rows`, E2118 / E2119 a null relation key / too many relation keys, E2067 a search on a resource without one or a mask of a relation the list does not expand.

## Testing

```bash
pnpm install --frozen-lockfile
pnpm run check        # TypeScript 7 native build-mode check over sources and tests
pnpm run check:compat # TypeScript 6 tooling API compatibility (tsc6)
pnpm run lint         # eslint, typescript-eslint strict type-checked
pnpm test             # vitest
pnpm run build        # emits dist/
```

Development requires Node.js 22.13 or later and pnpm 12 at the version `packageManager` pins; CI installs that version. `pnpm-workspace.yaml` sets `pmOnFail: ignore`, so another local pnpm runs as itself instead of switching: pinning would make pnpm write a second YAML document into `pnpm-lock.yaml`, which GitHub's dependency graph, its SBOM export and Dependabot alerts do not read. CI runs `make test-quarry-sdk`, the registry checks and the packed consumer on Node.js 22.13.0, exactly the `engines` floor, and on the newest LTS; that job fails when the floor leg's version and `engines.node` differ, so raise both together. `make test-quarry-sdk`, which CI and the release workflow run, starts with the repository's pnpm contract, `tools/check-pnpm.mjs`, which `make release-please-check` runs for `tools/release-please` too. It fails when the pnpm on `PATH` is not the pinned release (`npm install --global pnpm@X.Y.Z` installs it into the active Node.js), when the repository's pnpm projects pin different releases, when `pmOnFail: ignore` is missing, or when `pnpm-lock.yaml` has YAML document markers. pnpm keeps a leading `packageManagerDependencies` document once written, so delete it by hand (from the first `---` line through the second). Builds use TypeScript 7 through `@typescript/native`; typed ESLint uses the supported TypeScript 6 API through the `typescript` alias, Microsoft's `@typescript/typescript6` package, whose compiler command is `tsc6`. These are development dependencies; the published client has no runtime dependencies. The tarball includes compiled output and original library source for declaration-map navigation; test sources stay out. JavaScript maps include their source text.

From the repository root, `make quarry-sdk-release-check` installs the built tarball in a fresh consumer and verifies both TypeScript compilers, runtime subpath imports and packaged sourcemaps. To verify an existing public release, run `bash tools/check-quarry-sdk-release.sh --registry X.Y.Z`; it requires the SDK's development dependencies and installs that exact version from the public npm registry with a fresh pnpm store and cache, retrying for up to `QUARRY_SDK_REGISTRY_RETRY_SECONDS` (300) while the registry does not show the version yet, then checks that the integrity pnpm locked matches the registry's own version document. Its consumer program exercises this SDK's API, so an older release is checked with its tag's own script. `QUARRY_SDK_DIR` selects an alternate SDK source directory, including its compiler dependencies. See [the release procedure](../../../CONTRIBUTING.md#quarry-sdk-publication) for publication and authentication setup.

Seven Go-emitted fixtures keep the client on the server's contract; each fails its Go test when stale:

| Fixture | Consumed by | Regenerate |
|---|---|---|
| `testdata/filter_conformance.json` — `{schemas, cases, sort, list}`: the schema documents of the corpus's resources, and filters, sort strings and list query strings with the server's verdict and E-code | `src/filter/conformance.test.ts`; `src/filter/capabilities.test.ts`, whose declarations must equal its schema documents' operators, sort fields, includable, facetable and expandable fields, `mask.fields` and relation targets | `go test -tags=unit -run TestEmitFilterConformance ./quarry/ -update` |
| `testdata/schema_document.json` — the schema document quarry's registry builds with every member set, each section's typed document member rules and a path required on patch among them | `src/patch/member_rules.test.ts`, which reads it as a `ResourceSchema`; quarry/client and quarryclient read it too | `go test -tags=unit -run TestSchemaDocument_MatchesItsGoldenSnapshot ./quarry/ -update` |
| `testdata/patch_conformance.json` — merge patches with the Go parser's verdict and E-code, and the schema document they are checked against | `src/patch/conformance.test.ts` | `go test -tags=unit -run TestEmitPatchConformance ./quarry/ -update` |
| `testdata/create_conformance.json` and `testdata/replace_conformance.json` — create bodies and batches, and replace bodies, with the Go parsers' verdict, E-code and refused batch row (`errorIndex`), and the schema document whose `create`, `replace` and `write` sections they are checked against | `src/patch/body.conformance.test.ts` (`validateCreate`, `validateCreateMany`, `validateReplace`); quarry/client's `write_conformance_test.go` reads them too | `go test -tags=unit -run TestEmitWriteConformance ./quarry/ -update` |
| `testdata/expand_conformance.json` — `{cases}`: a resource's list bounds and expandable relations, a list's expansions and page size, the endpoint's own page bounds where it has them, and the server's verdict on the GET a client sends of them (an element listing names apart by commas among them): the rows of the page it reads, and the rows each expanded relation's items carry or the refusal with its E-code, message and field or parameter | `src/validation.test.ts` (`expandPerItem`, `validateExpand`); `src/client.test.ts` (which lists `validateBeforeSend` sends); quarry/client's `TestSchema_ExpandPerItem` reads it too | `go test -tags=unit -run TestEmitExpandConformance ./quarry/ -update` |
| `testdata/no_rows_conformance.json` — `{cases}`: a list's parameters as a client holds them, a list for no rows beside each parameter that shapes rows, with nothing to answer, and lists the server takes, with its verdict: the refusal's E-code, message and parameter | `src/client.test.ts`, which sends each over GET and POST and must refuse it before sending as the server does; quarry/client's `TestListParams_RefusesAListForNoRowsAsTheServerDoes` reads it too | `go test -tags=unit -run TestEmitNoRowsConformance ./quarry/ -update` |
| `testdata/sdk_wire.json` — requests as quarry's Go client builds them (`quarry/client`'s tests hold each one equal, and `quarry/client/quarryclient`'s send each one) and the answers `exchange.Routes` and `exchange.SchemaRoutes` gave them through `quarryhttp`: a keyset walk, a backward page, a total, a list that matches nothing (`items` `[]`), the same list over GET, POST and QUERY (a total, a field mask, a walk's second page, expansions, facets as a list for no rows), creates, gets (masked, missing, not modified), replaces (one stale), patches (one of a row keyed by two columns, `/wire_stock/w1/a%2Fb`), deletes, a restore, a refused preference, the schema routes and their 404 and 304, a 422 parse error | `src/client.test.ts`, which sends each request and must equal the recorded one: the typed gets, creates, replaces, patches, deletes and restore, their `If-Match` and the `etag` and `location` read from the recorded answers, and the same reads and writes through `request`, which holds its key segments, body and answers to the same records. `src/filter/capabilities.test.ts` sends the lists, expansions and facets through a typed handle and holds its declarations to the recorded documents. Both replay through `src/wire.testing.ts`, test code the build leaves out | `go test -tags=integration -run 'TestCorpus/SDKWire' ./quarry/quarrysql -update` |

`testdata/error_bodies.json` is written by hand rather than emitted, since no quarry route answers a problem document: `{cases}`, each a refused request's status, `Content-Type`, URL and body, and the `code`, `message`, quarry members, `problem` and field errors it reads as. `src/client.test.ts` reads each through a list's error path, and Go's `quarry/client` (`TestDecodeErrorResponse_ReadsTheErrorBodies`) through `DecodeErrorResponse`; httpx (`TestDecodeProblemReadsQuarrysErrorBodies`) reads each `problem` through `DecodeProblem` with `application/json` accepted. A `message` of `""` is a body that states none, which this client reads as the status text. Add a case when any of their readings of an error body changes. `testdata/request_paths.json`, also by hand, holds paths below a request's target and the path each sends, or that it is refused before sending: `src/client.test.ts` sends each through `client.request` and a handle's `request`, and Go's `quarryclient` (`TestClient_DoSendsAPathBelowItsTargetOrRefusesIt`) through `Do`.

## Operations

- *Deadlines*: every request runs under `timeout` (30 s by default), combined with the call's `AbortSignal`. The client does not retry; a caller that retries decides which failures are safe to repeat (a list and a get are; a write under `ifMatch` never lands twice, since a repeat after it landed is 412 E2094; a create of a key the client gives is 409 E2093 once it landed, while one of a key the server generates creates a second row; a patch without `ifMatch` is not, unless the server makes it so; a `request` as its method and route are), in a wrapper passed as `fetch`.
- *Connections*: a `request` with `response: "none"` cancels the body of a 2xx it does not read, so the connection is released at once rather than when the response is collected.
- *Memory*: every response body, an error body included, is read up to `maxResponseBytes` (10 MiB by default); past it the client stops reading and cancels the body, so one answer holds at most that much, beside the last chunk the platform delivered.
- *Encoding*: a JSON payload without `null` is written by `JSON.stringify` alone. One holding `null` (a removal, a NULL filter) may hide a value written as `null`, so it is written again with a replacer that checks every member, several times `JSON.stringify`'s cost on that payload: microseconds for a patch, tens of microseconds for a 1000-element document.
- *Schema cache*: a resource's document is fetched on first use and cached by registry name for `schemaMaxAge` ([the schema cache](#the-schema-cache)); concurrent calls share one request, and a failed fetch is not cached. Each fetch after the first is one schema request per resource per `schemaMaxAge` in use, plus one per request a cached document refuses under `validateBeforeSend`; while the schema route fails, one per validating call past `schemaMaxAge`, each in the background and at most one in flight per resource. A document fetched again with its revision unchanged keeps its object and validator. A server whose schemas change is read within `schemaMaxAge`, at once by `invalidateSchemas()` or `schemas()`. A cached document is frozen (`Object.freeze`, all the way down): `schema()` and `schemas()` hand out the document validation reads, so changing it throws `TypeError` rather than changing what later requests are validated against.
- *Troubleshooting*: a `ResponseError` is a 2xx without the JSON the call reads, usually a proxy or a route that is not quarry's. A `ResponseTooLargeError` is a body past `maxResponseBytes`: lower the page size, narrow a field mask, or raise the bound. A `SchemaResourceError` means `schemaPrefix` or the resource's registry name points at another resource's document. A 414 from a proxy on a long filter means the list needs `maxURLLength` set, so it goes as a body. A 405 or 501 without a code on a `QUERY`, or in a browser a `TypeError`, means something on the way does not take the method: allow it there ([large filters](#large-filters)), or set `listBodyMethod` to `"POST"`. An `UnencodableValueError` names the member (`err.pointer`): for a `NonFiniteNumberError`, find the arithmetic that produced `NaN` or an infinity; for an invalid `Date`, the text it was parsed from; send `null` where a removal is meant. A `ResponseError` from `listAll` naming `end_cursor` is a server whose cursors do not advance. A validating call refused for a field the server has just added to the view: check that the server's schema route serves the view the list route parses with (one view function for both), and that the client's requests carry what picks it; a client whose user or tenant changed needs `invalidateSchemas()`. A 412 E2094 is a row another write moved since its tag was read: get it again, reapply the change and send the new `etag`; a 428 E2095 is a server that requires `ifMatch` on every one-row write. An `etag` or `location` absent in a browser though the server sends it: the server's CORS policy does not list `ETag` and `Location` in `Access-Control-Expose-Headers`; a write with `ifMatch` refused at its preflight: `Access-Control-Allow-Headers` does not name `If-Match`. A `ResponseError` with status 204 from `request` means the route answers no body: pass `response: "none"` and type the call `request<undefined>`. A `request` that reaches the wrong URL: compare `ResponseError.url` or the 404's route with the binding's `path` and `key`; a dynamic segment of `path` needs `encodeURIComponent`, which the `key` segments already have. A `RangeError` naming a segment `".."` or `"%2e%2e"`: the path would resolve above its target; a value that may be a dot segment cannot be sent as a path segment at all.

## Security

Credentials go in `headers` (`Authorization`), sent with every request to `baseURL` and nowhere else. A response body is read to `maxResponseBytes` at most, so a server or proxy answering an unbounded body cannot exhaust the client's memory. Filters, sorts, patch values, create and replace bodies and `request` bodies and queries are encoded as JSON and query parameters with `URLSearchParams`, and each key value is escaped into its own path segment, so a value never changes a request's structure; a number JSON cannot carry is refused rather than sent as `null`, so it never changes a request's meaning. A `request` path is sent as given: a binding that builds one from caller text escapes it, and a path that would resolve to another target (a `.` or `..` segment, escaped or not) or change the URL's structure (a query, a fragment, a control character) is refused before sending. The server validates every request; these refusals are a convenience, not a control. `validateBeforeSend` checks a request against the server's schema before it leaves; the server validates it again whatever the client does, so client-side validation is a convenience, not a control. `ApiError.message` is the server's text: whether to show it to a user is the application's decision. An `etag` and a `location` are the server's text too, sent back as given: `ifMatch` puts a tag in `If-Match` and nowhere else, and the client never follows a `location`.

## Package Structure

| Import | Contents |
|---|---|
| `@ashtonian/quarry` | `createClient`, `SchemaValidator`, `SCHEMA_VERSION`, `KEY_CONFLICT`, builders and combinators, validators, all types, the row types (`GetOptions`, `Row`, `CreateResult`, `CreateIndexes`, `DeleteResult`) and the create options (`CreateRequestOptions`, `ConflictOptions`) among them |
| `@ashtonian/quarry/core` | `Code`, `ApiError`, `ResponseError`, `ResponseTooLargeError`, `UnencodableValueError`, `NonFiniteNumberError`, `SchemaResourceError`, `SchemaValidationError`, `SchemaValidationErrors`, `SchemaVersionError`, `ConstraintName`, `ConstraintFailure`, `ErrorBody`, `Payload`, `Problem`, `FieldError`, `FieldType`, `KeyValue`, `ResourceKey`, `RequestOptions`, `ListRequestOptions`, `WriteRequestOptions`, `SendOptions`, `ResourceSendOptions`, `ResourceOperation`, `WriteOperation` |
| `@ashtonian/quarry/filter` | `filter`, `and`, `or`, `not`, `sort`, `validateFilter`, `validateSort`, list / facet / schema types, `ResourceCapabilities`, `FieldCapability`, `WriteCapability`, `BodyCapabilities`, `ReplaceCapabilities` and the types they derive, `CreateInput` and `ReplaceInput` among them |
| `@ashtonian/quarry/patch` | `validatePatch`, `validateCreateBody`, `validateReplaceBody`, patch schema and result types, `PatchInput`, `MergeDocument`, `MergeValue`, `ValueSchema`, `BodySchema`, `BodyFieldSchema` |

## Key Files

| File | Responsibility |
|---|---|
| `src/client.ts` | `createClient` — requests, schema cache, pagination, the reads and writes of a row with their `etag` and `ifMatch`, facets, and `request` for the server's own routes |
| `src/rows.ts` | The row types: `GetOptions`, `Row`, `CreateResult`, `DeleteResult` |
| `src/validate.ts` | `SchemaValidator` — validation + schema introspection per resource |
| `src/filter/builder.ts` | `FilterBuilder` (immutable field conjunctions), `and` / `or` / `not`, `SortBuilder` |
| `src/filter/validate.ts` | `validateFilter` / `validateSort`, mirroring the Go parser |
| `src/filter/types.ts` | Filter, list, page, facet and search schema wire types (`SearchSchema`, `SearchMode`) |
| `src/filter/capabilities.ts` | `ResourceCapabilities`, `FieldCapability` and `WriteCapability`, the declarations of [typed resources](#typed-resources), and the filter, sort, include, facet, mask and expand types and the create and replace bodies (`CreateInput`, `ReplaceInput`) each `X` derives, row type or declaration |
| `src/patch/validate.ts` | `validatePatch` — merge-patch semantics (null = remove) |
| `src/patch/body.ts` | `validateCreateBody` / `validateReplaceBody`, a create or replace body judged as the Go parser judges it |
| `src/patch/pattern.ts` | Patch path lookup: exact key, else the most specific `*` / `**` pattern, as `quarry/patch` resolves it |
| `src/patch/types.ts` | Patch schema, result and input types: `PatchInput`, and the merge documents of JSON object fields (`MergeDocument`, `MergeValue`); `ValueSchema`, what a patch path's or a body member's value must be, and the create and replace bodies (`BodySchema`, `BodyFieldSchema`) |
| `src/schema.ts` | `ResourceSchema` (the schema document), `SCHEMA_VERSION`, `KEY_CONFLICT`, `KeySource`, `UniqueSchema` |
| `src/core/codes.ts` | `Code`, the codes quarry answers by name, held to the server's catalog (`testdata/error_codes.json`) |
| `src/core/errors.ts` | `ApiError`, `ResponseError`, `ResponseTooLargeError`, `UnencodableValueError`, `NonFiniteNumberError`, `SchemaResourceError`, `SchemaValidationError`, `SchemaValidationErrors`, `SchemaVersionError` |
| `src/core/json.ts` | `encodeJSON`, the one encoder of every JSON payload the client sends, refusing every value it would write as `null` that is not `null`; RFC 6901 pointer tokens |
| `src/core/problem.ts` | RFC 9457 `Problem` and `FieldError`: recognition and normalization |
| `src/core/wire.ts` | `Wire` and `fromWire`, a string-wire operand's value as Go's `core.FromWire` reads it; `trimSpace`, text trimmed as the server's `strings.TrimSpace` trims an include, expand or fields name and a search (U+0085 trimmed, U+FEFF kept, unlike `String.prototype.trim`) |
| `src/core/types.ts` | Shared types: `ErrorBody`, `FieldType`, `KeyValue`, `ResourceKey`, `RequestOptions`, `ListRequestOptions`, `WriteRequestOptions` (a write's `ifMatch`), `SendOptions` and `ResourceSendOptions` (a `request`'s query, body and response), `ResourceOperation` and `WriteOperation` (the verbs a schema document names) |
| `docs/generated-sdks.md` | What a generated SDK keeps and what it takes from this package |

## References

- [Go package](../../README.md)
- [HTTP and error contract](../../docs/http-errors.md)
- [Integration responsibilities and numeric limits](../../docs/integrations.md#typescript-client)
- [Generated SDKs: what they keep and what they take from this package](docs/generated-sdks.md)
