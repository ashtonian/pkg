# @ashtonian/quarry

TypeScript client for APIs built on the Go `quarry` package: type-safe filter and sort builders, schema discovery, client-side validation for the shared schema contract, cursor pagination, facets, and JSON Merge Patch updates, plus one typed request method for the routes a server serves beside quarry's (create, get, delete). Its request and response shapes are the server's wire format, verified against fixtures the Go package emits. A generated SDK keeps its types and a thin binding and takes the rest from here: [generated SDKs](docs/generated-sdks.md). The wire it reads changes only by adding, and its exports follow quarry's [stability policy](../../docs/stability.md).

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
  includeTotal: true,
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
| `schemaPrefix` | string | none: schemas beside the collections | Path below `baseURL` of the schema endpoints, for a server that serves them elsewhere: `{schemaPrefix}/{name}/schema`, `{schemaPrefix}/schemas`. Slashes at either end are ignored |
| `validateBeforeSend` | boolean | `false` | Validate filters, sorts, includes, expansions and their masks, facets, field masks, search and patches against the server schema before sending |
| `timeout` | positive integer (ms), at most 2^32 - 1 | `30000` | Per-request deadline, combined with any caller `AbortSignal`. `createClient` throws `RangeError` for any other value, `0` included |
| `maxURLLength` | positive integer | none: every list is a GET | Opts `list` and `listAll` into the [POST body transport](#large-filters): the longest list URL sent as a GET, past which the same request is sent as a JSON body in a POST to the same path. Set it only once the server routes POST lists, through Go `quarryhttp.ParseList` or `Resource.ParseListPost`. `createClient` throws `RangeError` for any other value |
| `schemaMaxAge` | non-negative integer (ms), or `Infinity` | `60000` | How long a cached schema document is fresh ([the schema cache](#the-schema-cache)): past it, `schema()` and `validator()` fetch it again and wait, and a validating call validates against it while it is fetched again in the background; `0` fetches it again on every use, `Infinity` keeps it until `invalidateSchemas`. `createClient` throws `RangeError` for any other value |

## Server Contract

`client.resource<T>(path, { schema? })` is a collection at `{baseURL}/{path}`. Its schema document is `{baseURL}/{schemaPrefix}/{name}/schema`, where `name` is the resource's registry name (Go: its table, the document's `resource`): `schema` when given, else the path's last segment. Relation targets are fetched by registry name too, and the [schema cache](#the-schema-cache) is keyed by it, so `schemas()` followed by any handle's `schema()` sends nothing while the documents are fresh. A collection served under another name than its table, `/api/work-orders` over `work_orders`, is `client.resource("work-orders", { schema: "work_orders" })`. A schema document for another resource than the one requested is `SchemaResourceError`. An empty path throws `RangeError`.

The client calls the routes a server built on the Go module serves; the [example server](../../examples/server/) serves every one, with `baseURL` set to its origin and `/api`. `request` alone sends to routes quarry does not define, the server's own beside quarry's ([other routes](#other-routes)). Every public method has a row:

| Client call | Request | Served in Go by |
|---|---|---|
| `list(opts)` | `GET /{resource}?filter=&sort=&cursor=&page_size=&include_total=&include_deleted=&search=&include=&facets=&fields=&expand=&fields[<relation>]=` | `quarryhttp.ParseList` (or `Resource.ParseList` over `quarryhttp.Query`), `Resource.BuildList`, `Resource.Page` |
| `list(opts, { method: "POST" })`, or a list URL past `maxURLLength` | `POST /{resource}` with `{"filter": {…}, "sort", "cursor", "page_size", "include_total", "include_deleted", "search", "include": […], "facets": […], "fields": […], "expand": […], "fields[<relation>]": […]}` as `application/json` ([HTTP contract](../../docs/http-errors.md#the-same-request-as-a-post-body)) | The same handler: `quarryhttp.ParseList` reads either transport |
| `listAll(opts)` | `list` repeated with `cursor = page_info.end_cursor` while `page_info.has_next_page`, each page on the transport `list` would take; a next page without an `end_cursor`, or with the cursor just sent, is a `ResponseError` | The list route |
| `patch(key, input)` | `PATCH /{resource}/{value}/…` with a JSON Merge Patch body (`application/json`): a path segment per key column, in key order, each escaped on its own with `encodeURIComponent`, so the key `["w1", "a/b"]` is `/stock/w1/a%2Fb` and a one-column key one segment (`/products/p01`) | The route `"PATCH /{resource}/" + quarryhttp.ItemPattern(res)`, `quarryhttp.ItemKey` (the key, each segment read as its column's text by `Resource.ParseKey`), `quarryhttp.ParsePatch` (or `Resource.ParsePatchRequest`), `Resource.BuildUpdate(…, quarry.ByKey(key), …)` |
| `patchMany(ids, input)` | `PATCH /{resource}?id[]=…&id[]=…` with a JSON Merge Patch body (`application/json`), each `id[]` the one value of a key of one column | `quarryhttp.Query`, `quarryhttp.ParsePatch`, `Resource.BuildUpdate(…, quarry.ByIDs(ids…), …)`; a key that updated no row is an item of `failed` |
| `facets(fields, opts)` | `OPTIONS /{resource}?facets=a,b&filter=` → `facets` | `quarryhttp.ParseFacets` (or `Resource.ParseFacets`), `Resource.BuildFacets`; `cursor`, `sort`, `page_size`, `include_total`, `include`, `expand`, `fields` or `fields[<relation>]` is E2067 |
| `schema()` | `GET /{schemaPrefix}/{name}/schema` | `quarryhttp.SchemaHandler` |
| `schemas()` | `GET /{schemaPrefix}/schemas` → `{ schemas: […] }` | `quarryhttp.SchemaListHandler` |
| `validator()` | `schema()`'s request; one validator per cached document | The schema route |
| `invalidateSchemas(name?)` on the client | Nothing: the next use of the document, or of every document, sends `schema()`'s request | — |
| `resource(path, opts)` | Nothing: a handle whose calls send the requests above | — |
| `request(method, path, opts)` on the client | `{method} /{path}?{query}`, below `baseURL`, with `opts.body` as `application/json` when set | The server's own handler: quarry serves no create, get or delete |
| `request(method, { key, path, query, body })` on a handle | `{method} /{resource}/{value}/…/{path}?{query}`: the collection, or the row `key` names with a path segment per key value as `patch` sends it, then `path` below either | The server's own handler |

A handle's methods close over the handle, and the client's over the client, so none reads its receiver (each is declared `this: void`, which typescript-eslint's `unbound-method` accepts). A method destructured from its handle (`const { list, patch } = products`) or passed to a query library, iterator consumer or retry wrapper sends the requests and gives the answers and errors a call through the handle does, with `validateBeforeSend` on or off, sharing the handle's schema fetch. `listAll` sends nothing until its first page is asked for.

Members a list leaves zero (an empty `sort`, `include`, `facets`, `fields`, `expand` or `expandFields` mask, `pageSize: 0`) are not sent, so the server applies its defaults. `fields` is the response field mask, the members each item carries; the schema document lists the names it may hold (`mask.fields`), and `validateBeforeSend` refuses any other with E2071, as the server does. A server that reads the list with `Resource.ListPartial` selects only the columns the mask and the page need. `patch` throws `RangeError` before sending for a key of no value, and for a value no path segment carries: `""` is no segment, and URL parsing drops `"."` and `".."` from a path, escaped or not, so each would `PATCH` another path than the row's. `patchMany([])` throws `RangeError` too: it would `PATCH` the collection itself. A request carries `Content-Type: application/json` only when it has a body. `expand` names relations whose schema field is `expandable`: the page carries their keys in `_relations` and their rows, one hop away, in `_expanded`. `expandFields` is each expanded relation's own mask, sent as `fields[<relation>]`, names of the target resource's `mask.fields`; `validateBeforeSend` fetches the target's schema to check them, and refuses an unknown relation (E2071), one that is not expandable (E2083) and a mask of a relation the list does not expand (E2067). The server caps the rows per item and per page, and the schema states both: each expandable field's `expand_limit` (the relation's `ExpandLimit`) and the document's `list` bounds (`default_page_size`, `max_page_size`, and `max_expand_rows`, shared evenly among a page's expansions). `validateBeforeSend` reads the page size as the server does (0 is the default, a larger one is clamped to the maximum) and refuses a page too large to carry one row of each expansion per item with the server's E2067 on `page_size`; `v.expandPerItem(relation, expand, pageSize)` is the most rows each item then carries, and throws the server's refusal of `expand` as `validateExpand` does, in the server's order: a name of no field (E2071) or of no expandable relation (E2083), then a page too large (E2067). More than three relations included and expanded together (E2083) is the server's to refuse, and it refuses them before a page too large. A document whose `list` bounds no page, a page size or `max_expand_rows` that is not a positive integer or a default page size past the maximum, is refused with a `RangeError` as it is fetched and by `new SchemaValidator`.

`search` is matched in the resource's search mode, which its schema document states (`search.mode`, typed `SearchMode`): `"substring"`, a row one of whose searched fields holds the query as one string, each character compared lower-cased, so `CORDLESS` and `rill` find "cordless drill" and `drills` does not; or `"language"`, stemmed words under the text search configuration `search.language`, every query word required in any order, so `drills` and `drill cordless` find it and `rill` does not. The client sends the query as written and matches nothing itself.

A list page is `{ items, page_info: { has_next_page, has_prev_page, start_cursor?, end_cursor?, total_count? }, _relations?, _truncated?, _expanded?, facets? }` — Go `filter.Page`. `_relations` carries `include` and `expand` projections: relation field → owner key → related keys (at most 100 per owner by default), each key its text: a one-column key's value, a key of several columns the compact JSON array of its columns' texts (`["1","a"]`); `_truncated` lists, per relation field, the owners whose ids were cut at that cap (an expansion's cap is the relation's `ExpandLimit`, 20 by default, and the owner's share of the page's `MaxExpandRows`). `_expanded` carries, per `expand` relation, each related row once by the key `_relations` names it by, under the relation's mask. `facets` carries the counts a list's `facets` option asked for, over the matched rows: field → buckets, a terms facet's by count with ties in the field's type order (numbers by value), a range facet's as declared. A server answers them when it reads the list through `Resource.List`, which runs the list plan's facet statement, as the example server does; one that does not serves facets through `facets(fields, opts)` only. A patch returns `{ updated, failed? }`: `failed` lists the keys of a `patchMany` that updated no row, each with the server's `code` and `error`.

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

A resource's schema document says what the server takes: each filter field's `operators`, the sortable fields, the includable and facetable relations and fields, the field mask's names. A generated SDK declares that per resource as a type extending `ResourceCapabilities`, and the same builders, combinators and list options, given the declaration where they take the row type, compile only what it declares:

```typescript
import { createClient, type FieldCapability, filter, type ResourceCapabilities, sort } from "@ashtonian/quarry";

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

// None of these compiles:
products.list({ filter: { price: 10 } });                 // price declares no eq, so no bare value
products.list({ filter: { name: { $gt: "m" } } });        // name declares no gt
products.list({ filter: { labels: { tier: "gold", $has_key: "env" } } }); // a document member beside an operator
products.list({ sort: "name,-price" });                   // a comma list: write sort<Products>().asc("name").desc("price")
products.list({ include: ["category"] });                 // category is no includable relation
products.list({ expand: ["category"] });                  // category is no expandable relation
products.list({ expand: ["reviews"], expandFields: { reviews: ["name"] } }); // name is no field Reviews masks
products.facets(["name"]);                                 // name is not facetable
```

`client.resource<T, K, C>(path)` takes the declaration as `C`: it types the options of `list` and `listAll` and the fields and options of `facets`, while `T` still types the items a page carries and the patches. Without `C` a handle is its row type's, and every untyped call compiles as it does without declarations. The type parameter `X` of `filter`, `sort`, `and`, `or`, `not`, `Filterable`, `FilterExpression`, `ListOptions`, `FacetOptions` and `SortField` is a row type or a declaration: a type that extends `ResourceCapabilities` is a declaration, any other type (`any` included) a row type.

| Declaration member | Schema document | What it types |
|---|---|---|
| `filter` | `filter.fields`, each entry's `operators` | The fields a filter names and each one's condition |
| `sort` | `sort.fields` | `SortField.field`, `sort<X>().asc` / `desc`, a sort string's term |
| `include` | the `includable` fields | `ListOptions.include` |
| `facet` | the `facetable` fields | `ListOptions.facets`, `facets(fields)` |
| `mask` | `mask.fields` | `ListOptions.fields`, and on the target's declaration the names of an expanded relation's `ListOptions.expandFields` |
| `expand` | the `expandable` relations | `ListOptions.expand` and the relations of `ListOptions.expandFields` (`ExpandableField<X>`, `ExpandFields<X>`) |

Each of `sort`, `include`, `facet`, `mask` and `expand` is a union of names, `never` for none; a member a declaration leaves out keeps the base's `string`, which takes any name, so a declaration states all six. `filter` is a type literal (`{ … }`, not an interface, which has no index signature to extend the base's with) of `FieldCapability<V, Op, N>` by field name: `V` the value its operands take, `Op` the union of its operators, and `N` what its `$some`, `$none`, `$is` and `$is_not` filter. A relation's `N` is its target's declaration, a JSON array of documents' a type literal of `FieldCapability` by element path (the document's `elements`); without `N` those operators take what they take on a row type's member (`ElementCondition<E>` on a scalar array).

A typed filter takes:

- only declared fields, at every level of `$and`, `$or` and `$not`, which take the same typed expression;
- a bare value, which is `$eq`, only on a field that declares `eq`;
- an operator object holding only the field's declared operators, each with the operand it takes on a row type's member (`$in` a list of `V`, `$like` a string, `$exists` a boolean);
- on a JSON field, a bare document without `$` members; a document holding them is compared with `{ $eq: doc }`;
- under `$some`, `$none`, `$is` and `$is_not`, the typed filter of `N`.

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

`facets` sends `OPTIONS`, the method of a CORS preflight too: the server's handler must receive an `OPTIONS` that is not a preflight (one without `Access-Control-Request-Method`), so a layer in front of the application that answers every `OPTIONS` itself breaks `facets`. A facets request has no body form, so `maxURLLength` does not apply to it; counts under a filter too large for a URL come from `list` over `POST` with `facets`.

## Large filters

A filter travels in the list URL, and the proxies, CDNs and load balancers in front of a server cap URL length, commonly at 8 or 16 KB. A filter by a large set of keys passes that cap long before the server's own limits. The same list request can instead travel as a JSON body in a `POST` to the collection path, which the Go server reads with `quarryhttp.ParseList` (one handler for both transports) or `Resource.ParseListPost`.

The client sends every list as a `GET` until you opt in, because a server that does not route `POST /{resource}` to its list handler answers 405, or hands the list to its create handler. Once the server routes it:

```typescript
// Every list whose URL would pass 2000 characters is sent as a POST body.
const client = createClient({ baseURL: "https://api.example.com", maxURLLength: 2000 });
const products = client.resource<Product>("products");

const page = await products.list({ filter: { id: { $in: ids } }, pageSize: 100 });

// Or choose the transport per call, whatever maxURLLength says.
const viaPost = await products.list({ filter: { id: { $in: ids } } }, { method: "POST" });
```

`listAll` takes the same option and follows cursors on either transport: a cursor from one continues on the other. Only `list` and `listAll` have the body transport. `facets` always sends its filter in the `OPTIONS` URL and `patchMany` its ids in the `PATCH` URL, past `maxURLLength` or not; the server contract has no body form for either. For facet counts under a filter too large for a URL, ask `list` for `facets` over `POST`: every page carries the counts of the whole matched population.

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

`null` follows the server's rules for removal. On a field of the row it clears the field, which the server takes where the schema marks the path `nullable` (checked by `validateBeforeSend`). Within a document it removes a member, and compiles only on a member the type says may be absent: one declared optional (`label?: string`, a Go member with `omitempty`) or an index-signature entry (`Record<string, V>`, a Go map's key). A member the type always carries (`units: string`, even when typed `string | null`) is one the server's Go type writes back on every encode, so the server refuses its removal (E2077) and the type takes no `null` for it. A merge into an optional member or a map entry the stored document lacks must carry every member that type requires, which only the server can judge (E2077) ([typed document behavior](../../docs/patches.md#typed-document-behavior)).

`patch` takes the row's key: one value for a key of one column, a tuple of a value per column, in key order, for a key of several (the schema document's `key`). The handle's second type parameter is the key's type (`ResourceKey`), one value (`KeyValue`) by default, so a key of another arity does not compile. A key value is a string, a finite number, a bigint or a boolean, sent as its text: the server reads each segment as its column's text (Go `Resource.ParseKey`), an integer column's as decimal digits, so pass a 64-bit integer past 2^53 as a bigint or a string. With `validateBeforeSend`, a key of another number of values than the schema's `key` columns throws `RangeError` before sending, since the server's item route has a segment per column and would not route it.

`patchMany` names each row by one `id[]` value, which has no form for a key of several columns: a tuple throws `RangeError`, as does, with `validateBeforeSend`, any `patchMany` on a resource whose schema `key` has several columns, and the handle's type takes no tuple. Patch such rows one by one with `patch`.

`JSON.stringify` writes some values that are not `null` as `null`: `NaN`, `Infinity` and `-Infinity`; an invalid `Date` (its `toJSON` is `null`) and any other `toJSON` that returns `null`; and `undefined`, a function or a symbol in an array. A merge patch reads `null` as removing the member: `{ score: NaN }` or `{ seen: new Date("") }` would clear a nullable field exactly as `null` does, and inside a JSON document the server cannot tell it from an intended deletion; in a filter it is a NULL comparison. The client encodes every JSON payload it sends (a patch body, a list's or a facet request's filter, a POST list body, a `request` body) through one encoder that refuses such a value with `UnencodableValueError` before anything is sent, whether or not `validateBeforeSend` is set and before any schema fetch, as Go's `encoding/json` refuses one; a number is its subclass `NonFiniteNumberError`. Its `pointer` is the member's JSON Pointer within the payload (`/prefs/readings/2`), its `payload` which payload (`"patch"`, `"filter"`, `"list body"` or `"request body"`), its `value` the value as passed. Explicit `null`, finite numbers and every other JSON value are sent as `JSON.stringify` writes them; an object member that is `undefined` is left out, as `JSON.stringify` leaves it. A caller that used `NaN` to clear a field sends `null` instead.

## Other routes

quarry's operations are lists, facets, patches and schemas. A server serves its other routes beside them (create, get, replace, delete, an action on a row), and `request` sends to them with the client's own transport: its base URL, headers, timeout and `fetch`, the payload encoder, and the error decoding of the resource methods. It is how a generated SDK binds those routes without a second HTTP client.

```typescript
interface NewProduct {
  name: string;
  price: number;
}

// POST /api/products
const created = await products.request<Product, NewProduct>("POST", { body: { name: "Lamp", price: 30 } });
// GET /api/products/prod-123?expand=labels
const one = await products.request<Product>("GET", { key: "prod-123", query: { expand: "labels" } });
// POST /api/products/prod-123/archive, answered 204
await products.request<undefined>("POST", { key: "prod-123", path: "archive", response: "none" });
// DELETE /api/stock/w1/a%2Fb, answered 204
await stock.request<undefined>("DELETE", { key: ["w1", "a/b"], response: "none" });
// Any path below baseURL
const status = await client.request<{ status: string }>("GET", "status");
```

`client.request(method, path, opts?, reqOpts?)` sends to `path` below `baseURL`, slashes at either end ignored. A handle's `request(method, opts?, reqOpts?)` sends to its collection, or to the row `opts.key` names: a path segment per key value, in key order, written, escaped and refused as `patch` does it (a key of no value, or a value spelt `""`, `"."` or `".."`, is `RangeError` before sending), with `opts.path` below either. A `path` is sent as given, so escape a dynamic segment of it with `encodeURIComponent`; query parameters go in `opts.query`, a `URLSearchParams` or a record of strings. `opts.body` is the JSON body, sent as `application/json`; unset, the request has no body and no `Content-Type` (`null` is a body). `reqOpts` carries the call's `headers` and `signal`, as for every method, and the method is sent as given.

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
v.fieldsByGroup();          // Map of sidebar group → fields, ordered
v.includableFields();       // relation fields a list can `include`
v.expandableFields();       // relation fields a list can `expand`
v.relationTarget("reviews"); // the resource whose rows an expansion of reviews returns
v.expandPerItem("reviews", ["reviews"], 50); // the most reviews each item of a 50-row page carries
v.maskableFields();         // the names a `fields` mask may hold
v.keyColumns();             // ["id"]: the key columns, in key order
```

The document lists every name the server's filter accepts, the resource's key included whether or not it is tagged, and for each the operators the server takes on it: a field that declares one NULL test (`null`, `not_null`, `exists`) lists all three. `filterableFields()` and `operatorsFor()` read them as listed.

The document also says how the resource's rows are written: `operations`, the verbs the server serves (`ResourceOperation`), so a UI offers only those; `key_source` (`KeySource`: `client`, `generated` or `database`), where a created row's key comes from; `create` and `replace` (`BodySchema`), the members of each body, each a `BodyFieldSchema` with its value's `ValueSchema`, `required` and constant `default`; and each filter field's `writable`, the verbs (`WriteOperation`) that take it from a client.

The schema document carries its format version; the client reads version `SCHEMA_VERSION` and refuses any other with `SchemaVersionError`, so a document whose members changed meaning never validates a request. With `validateBeforeSend: true` the schema is fetched from the [cache](#the-schema-cache) and every filter, sort, include, expansion, facet, field mask, search and patch is validated first, by `list` and `facets` alike. Validation reads the JSON the request sends, encoded once and read by the transport too: a `Date` is checked as the RFC 3339 text it travels as, and an `undefined` member, which the wire never carries, is neither refused nor counted against `max_operations`; a search on a resource whose schema has no search enabled is E2067, as the server answers. A patch path is looked up as the server looks it up: its exact key, else the most specific `*` / `**` pattern that matches it. A filter's relation predicates (`$some`, `$none`, `$is`, `$is_not` on a field whose `relation.target` names another resource) validate against that resource's schema, which the client fetches the same way, two levels deep; a JSON array of objects' element filters validate against its `elements`, and a scalar array's element conditions (`{"$some": {"$gte": 5, "$lt": 10}}`, typed by `ElementCondition<E>`) against its `element`, as do its `$contains` members. A membership patch path whose relation targets a key of several columns lists them in `key` (`RelationKeyColumn`: `data_type`, `wire`, `number_kind`), and each of its values is an array of a value per column, in key order, validated as that column, repeats counted once. `validateFilter` (with an optional `RelatedSchemas` lookup), `relatedTargets`, `validateSort` and `validatePatch` are also exported for direct use.

Concurrent calls that need a resource's schema share one request, sent with the first call's headers. It runs under the client's `timeout`, not any one call's `signal`: a call whose signal aborts rejects with the signal's reason while the others keep waiting, and the request is cancelled once every waiting call has aborted. A call with no signal always waits for the result. A failed, cancelled or refused fetch is retried by the next call; only a schema the client reads is cached.

### The schema cache

The client caches one document per registry name, with the time the server last served it. A document is fresh for `schemaMaxAge` (a minute by default). The next `schema()` or `validator()` after that fetches it again and waits for the answer. A validating call after that validates against the cached document and fetches it again in the background (stale-while-revalidate), so the request waits on no schema request; when that fetch fails, the cached document stays (stale-if-error) and the next validating call tries again. A document is fetched once at a time per registry name, whoever asks; a caller that joins a background fetch and aborts does not cancel it. A document's identity is its `resource` and `revision`, a hash of its content the server computes: a document fetched again with the cached one's revision keeps the cached object, frozen as before, and with it the validator built from it, while another revision replaces both. `schemas()` caches each document it lists the same way, and caches none of a listing it refuses a document of.

A server whose grammar differs per request (Go `quarry.RegisterResourceViews`, a tenant's declared fields) serves each request the document of its view, with that view's revision. The cache holds the documents this client's requests see: a client is one view, its `headers` and its `fetch`'s credentials picking it. `client.invalidateSchemas(name)` drops one document and `client.invalidateSchemas()` every one, so the next use fetches it; call it when what picks the view changes, such as the user or tenant a `fetch` wrapper authenticates as. A fetch in flight at the call still answers its callers, and caches nothing.

A cached document can be out of date: for up to `schemaMaxAge`, and past it until its background fetch brings back the current one. So with `validateBeforeSend`, a request refused against a document the call took from the cache is validated once more against the documents the server serves now, the resource's and its relation targets', fetched again: a field the view has just gained is sent rather than refused. The request is refused only when that second pass refuses it too, at the cost of one schema request per refusal. The second pass waits for its fetch, joining one in flight. When that fetch fails, the request is sent as it is: the server validates every request, so a refusal the cached document had right comes back from the server with the same code, and one it had wrong does not fail a request because the schema route is down. A call whose `signal` aborts during the fetch still rejects with the abort's reason and sends nothing. A request admitted, or refused against a document the call itself fetched, sends no extra request.

The client sends no `If-None-Match` of its own: in a browser that header would make a cross-origin schema request a preflighted one, which a server's CORS policy may refuse. A browser's HTTP cache that has stored the document revalidates it with the server's `ETag` itself, without a preflight, so a 304 saves the body there; elsewhere each fetch reads the whole document, a few kilobytes once per `schemaMaxAge`.

Two Go-emitted corpora pin client to server: `testdata/filter_conformance.json` records the server's verdict and error code on filters, sort strings and list requests, and `testdata/patch_conformance.json` on merge patches, each with the schema documents the registry serves; the client validates every input against those documents and must give the same answer. A schema document without a filter, patch or sort section validates as one with no fields, as the server answers: each name is E2071, E2076 or E2079 (E2078 is the schema route's 404 for a resource the server does not register, read as an `ApiError`). Patch validation checks what the server checks per path — patchable, null only where `nullable`, the value's type, an integer within its Go kind (`number_kind`, exactly for kinds of 32 bits or fewer, and for every kind when the path's `wire` is `"string"`), the enum, the bounds (`min_length` / `max_length` in code points; `minimum` / `maximum`, exact decimal text compared exactly with an integer or decimal and at the kind's precision with a float), an array's element type and element counts (`min_items` / `max_items`) with each element's enum and bounds, a relation's list of keys and their count once repeats are removed (`max_relation_values`, E2119), and the operation count. A field or path whose schema `wire` is `"string"` (Go `json:",string"`) takes its value as a JSON string holding it (`"9007199254740993"`, never a bare number), which the client checks as the server reads it; a 64-bit integer is then compared exactly, so declare such fields `string` in generated types. Left to the server: timestamp and UUID spellings, 64-bit integer ranges of filter operands, values inside JSON documents, the `$contains` members of an array whose schema names no `element`, geo operand shapes in filters, nesting and cost bounds, and server-specific policy.

## Errors

| Error | When | Fields |
|---|---|---|
| `ApiError` | Non-2xx response | `status` (the response's), `code`, `message`, `body` (`{code, message, path?, index?, details?}`: `path` is the JSON Pointer of the patch member and `index` the JSON Patch operation a patch error is about), `problem` (the RFC 9457 document, or `undefined`), `errors` (its field errors, or `[]`) |
| `ResponseError` (an `ApiError`) | A 2xx without the JSON body the call reads: a 204, an empty 200, a proxy's HTML 200 (a `request` with `response: "none"` reads none); a body without the members the call reads (a page's `items` array and `page_info.has_next_page`, a patch answer's `updated`, a schema's `resource`, a schema list's `schemas`); and from `listAll`, a page that says it has a next page without an `end_cursor`, or repeats the cursor it was asked with | `status`, `url`, `code` `""`, `message` naming the status, URL and reason |
| `UnencodableValueError` (a `RangeError`) | A payload holds a value `JSON.stringify` would write as `null` though it is not `null` ([above](#patching)); nothing was sent | `payload` (`"patch"`, `"filter"`, `"list body"`, `"request body"`), `pointer` (the member's JSON Pointer within it, `""` for the payload itself), `value` |
| `NonFiniteNumberError` (an `UnencodableValueError`) | The value is `NaN`, `Infinity` or `-Infinity` | as `UnencodableValueError`, `value` a number |
| `SchemaResourceError` | The schema endpoint answered another resource's document than the registry name requested | `requested`, `resource` |
| `SchemaValidationError` | Client-side validation failed | `code` (the E-code the server would return), `field`, `detail`, optional `constraint` / `limit` |
| `SchemaValidationErrors` | Multiple merge-patch members or values failed | `errors` (ordered individual failures); inherited `code`, `field`, `detail` and constraint metadata identify the first |
| `SchemaVersionError` | The server's schema document is in a format version this client does not read | `resource`, `version` (as served), `supported` (`SCHEMA_VERSION`) |
| `RangeError` | A schema document, fetched or passed to `new SchemaValidator`, whose `list` bounds no page: a page size or `max_expand_rows` that is not a positive integer, or a default page size past the maximum | `message` naming the resource and the three bounds |

`validatePatch` reports every independent member/value failure in sorted member order. Declared rules set `constraint` to `enum`, `minlen`, `maxlen`, `min`, `max`, `minitems` or `maxitems`, and `limit` to the schema bound text (comma-separated enum allowlist). Type failures leave both undefined. Single failures remain `SchemaValidationError`; the aggregate extends that class, so `instanceof SchemaValidationError` and its first field/code remain useful. [Go error contract](../../docs/patches.md#validation).

`ApiError` reads two error bodies. A JSON object with string `code` and `message` is quarry's error body and is kept as `body`. An RFC 9457 problem document is kept as `problem`. It is one when sent as `application/problem+json`, and otherwise only when its `type` is an absolute URI or it has a string `title` and an integer HTTP `status`; a lone `status` or a bare-word `type` belongs to other error envelopes. The problem holds `type` (resolved against the response URL, `"about:blank"` when absent or empty), `title`, `status`, `detail`, `instance` and every other member under `extensions`. A standard member of the wrong type is dropped, as RFC 9457 requires; `problem.status` is advisory and never replaces `ApiError.status`. A problem that is not also in quarry's shape sets `code` from its `code` extension, else its `type` (`""` for `about:blank`), and `message` from `detail`, else `title`. `errors` holds the object entries of the problem's `errors` extension (RFC 9457 §3) as `FieldError`s, with the `pointer`, `detail` and `code` members each sends as strings; everything else stays in `problem.extensions`. Any other body (an HTML error page, an empty body, other JSON) gives `code` `""` and the status text as `message`. The client sends `Accept: application/json, application/problem+json`.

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

Validation codes match the Go parser: E2071 unknown field, E2072 operator not allowed, E2073 value type mismatch, E2062 non-array membership value, E2086 malformed `$and` / `$or` / `$not`, E2087 value outside the enum, E2116 non-string UUID, E2079 / E2081 sort field (unknown, or named twice) / count (blank items count toward none), E2064 / E2066 / E2076 patch operation / size / path, E2118 / E2119 a null relation key / too many relation keys, E2067 a search on a resource without one, a mask of a relation the list does not expand, or a page too large for its expansions (`page_size`).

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

Four Go-emitted fixtures keep the client on the server's contract; each fails its Go test when stale:

| Fixture | Consumed by | Regenerate |
|---|---|---|
| `testdata/filter_conformance.json` — `{schemas, cases, sort, list}`: the schema documents of the corpus's resources, and filters, sort strings and list query strings with the server's verdict and E-code | `src/filter/conformance.test.ts`; `src/filter/capabilities.test.ts`, whose declarations must equal its schema documents' operators, sort fields, includable, facetable and expandable fields, `mask.fields` and relation targets | `go test -tags=unit -run TestEmitFilterConformance ./quarry/ -update` |
| `testdata/patch_conformance.json` — merge patches with the Go parser's verdict and E-code, and the schema document they are checked against | `src/patch/conformance.test.ts` | `go test -tags=unit -run TestEmitPatchConformance ./quarry/ -update` |
| `testdata/expand_conformance.json` — `{cases}`: a resource's list bounds and expandable relations, a list's expansions and page size, and the server's verdict: the rows each expanded relation's items carry, or the refusal with its E-code, message and field or parameter | `src/validation.test.ts` (`expandPerItem`, `validateExpand`); quarry/client's `TestSchema_ExpandPerItem` reads it too | `go test -tags=unit -run TestEmitExpandConformance ./quarry/ -update` |
| `testdata/sdk_wire.json` — requests as quarry's Go client builds them (`quarry/client`'s tests hold each one equal, and `quarry/client/quarryclient`'s send each one) and the answers `quarryhttp`'s handlers gave them: a keyset walk, a backward page, a total, a list that matches nothing (`items` `[]`), a POST list, facets, patches (one of a row keyed by two columns, `/wire_stock/w1/a%2Fb`, routed by `quarryhttp.ItemPattern` and read by `quarryhttp.ItemKey`), the schema routes and their 404, a 422 parse error | `src/client.test.ts`, which sends each request and must equal the recorded one; it also sends the composite-key patch, a list, the 422 and the schema 404 through `request`, which holds its key segments, body and answers to the same records (quarry serves no create, get or delete, so none is recorded). `src/filter/capabilities.test.ts` sends the lists, expansions and facets through a typed handle and holds its declarations to the recorded documents. Both replay through `src/wire.testing.ts`, test code the build leaves out | `go test -tags=integration -run 'TestCorpus/SDKWire' ./quarry/quarrysql -update` |

## Operations

- *Deadlines*: every request runs under `timeout` (30 s by default), combined with the call's `AbortSignal`. The client does not retry; a caller that retries decides which failures are safe to repeat (a list is, a patch is not unless the server makes it so, and a `request` as its method and route are), in a wrapper passed as `fetch`.
- *Connections*: a `request` with `response: "none"` cancels the body of a 2xx it does not read, so the connection is released at once rather than when the response is collected.
- *Encoding*: a JSON payload without `null` is written by `JSON.stringify` alone. One holding `null` (a removal, a NULL filter) may hide a value written as `null`, so it is written again with a replacer that checks every member, several times `JSON.stringify`'s cost on that payload: microseconds for a patch, tens of microseconds for a 1000-element document.
- *Schema cache*: a resource's document is fetched on first use and cached by registry name for `schemaMaxAge` ([the schema cache](#the-schema-cache)); concurrent calls share one request, and a failed fetch is not cached. Each fetch after the first is one schema request per resource per `schemaMaxAge` in use, plus one per request a cached document refuses under `validateBeforeSend`; while the schema route fails, one per validating call past `schemaMaxAge`, each in the background and at most one in flight per resource. A document fetched again with its revision unchanged keeps its object and validator. A server whose schemas change is read within `schemaMaxAge`, at once by `invalidateSchemas()` or `schemas()`. A cached document is frozen (`Object.freeze`, all the way down): `schema()` and `schemas()` hand out the document validation reads, so changing it throws `TypeError` rather than changing what later requests are validated against.
- *Troubleshooting*: a `ResponseError` is a 2xx without the JSON the call reads, usually a proxy or a route that is not quarry's. A `SchemaResourceError` means `schemaPrefix` or the resource's registry name points at another resource's document. A 414 from a proxy on a long filter means the list needs `maxURLLength` set, so it goes as a POST body. An `UnencodableValueError` names the member (`err.pointer`): for a `NonFiniteNumberError`, find the arithmetic that produced `NaN` or an infinity; for an invalid `Date`, the text it was parsed from; send `null` where a removal is meant. A `ResponseError` from `listAll` naming `end_cursor` is a server whose cursors do not advance. A validating call refused for a field the server has just added to the view: check that the server's schema route serves the view the list route parses with (one view function for both), and that the client's requests carry what picks it; a client whose user or tenant changed needs `invalidateSchemas()`. A `ResponseError` with status 204 from `request` means the route answers no body: pass `response: "none"` and type the call `request<undefined>`. A `request` that reaches the wrong URL: compare `ResponseError.url` or the 404's route with the binding's `path` and `key`; a dynamic segment of `path` needs `encodeURIComponent`, which the `key` segments already have.

## Security

Credentials go in `headers` (`Authorization`), sent with every request to `baseURL` and nowhere else. Filters, sorts, patch values and `request` bodies and queries are encoded as JSON and query parameters with `URLSearchParams`, and each key value is escaped into its own path segment, so a value never changes a request's structure; a number JSON cannot carry is refused rather than sent as `null`, so it never changes a request's meaning. A `request` path is sent as given: a binding that builds one from caller text escapes it. `validateBeforeSend` checks a request against the server's schema before it leaves; the server validates it again whatever the client does, so client-side validation is a convenience, not a control. `ApiError.message` is the server's text: whether to show it to a user is the application's decision.

## Package Structure

| Import | Contents |
|---|---|
| `@ashtonian/quarry` | `createClient`, `SchemaValidator`, `SCHEMA_VERSION`, builders and combinators, validators, all types |
| `@ashtonian/quarry/core` | `ApiError`, `ResponseError`, `UnencodableValueError`, `NonFiniteNumberError`, `SchemaResourceError`, `SchemaValidationError`, `SchemaValidationErrors`, `SchemaVersionError`, `ConstraintName`, `ConstraintFailure`, `ErrorBody`, `Payload`, `Problem`, `FieldError`, `FieldType`, `KeyValue`, `ResourceKey`, `RequestOptions`, `ListRequestOptions`, `SendOptions`, `ResourceSendOptions`, `ResourceOperation`, `WriteOperation` |
| `@ashtonian/quarry/filter` | `filter`, `and`, `or`, `not`, `sort`, `validateFilter`, `validateSort`, list / facet / schema types, `ResourceCapabilities`, `FieldCapability` and the types they derive |
| `@ashtonian/quarry/patch` | `validatePatch`, patch schema and result types, `PatchInput`, `MergeDocument`, `MergeValue`, `ValueSchema`, `BodySchema`, `BodyFieldSchema` |

## Key Files

| File | Responsibility |
|---|---|
| `src/client.ts` | `createClient` — requests, schema cache, pagination, patch, facets, and `request` for the server's other routes |
| `src/validate.ts` | `SchemaValidator` — validation + schema introspection per resource |
| `src/filter/builder.ts` | `FilterBuilder` (immutable field conjunctions), `and` / `or` / `not`, `SortBuilder` |
| `src/filter/validate.ts` | `validateFilter` / `validateSort`, mirroring the Go parser |
| `src/filter/types.ts` | Filter, list, page, facet and search schema wire types (`SearchSchema`, `SearchMode`) |
| `src/filter/capabilities.ts` | `ResourceCapabilities` and `FieldCapability`, the declarations of [typed resources](#typed-resources), and the filter, sort, include, facet, mask and expand types each `X` derives, row type or declaration |
| `src/patch/validate.ts` | `validatePatch` — merge-patch semantics (null = remove) |
| `src/patch/pattern.ts` | Patch path lookup: exact key, else the most specific `*` / `**` pattern, as `quarry/patch` resolves it |
| `src/patch/types.ts` | Patch schema, result and input types: `PatchInput`, and the merge documents of JSON object fields (`MergeDocument`, `MergeValue`); `ValueSchema`, what a patch path's or a body member's value must be, and the create and replace bodies (`BodySchema`, `BodyFieldSchema`) |
| `src/schema.ts` | `ResourceSchema` (the schema document), `SCHEMA_VERSION`, `KeySource` |
| `src/core/errors.ts` | `ApiError`, `ResponseError`, `UnencodableValueError`, `NonFiniteNumberError`, `SchemaResourceError`, `SchemaValidationError`, `SchemaValidationErrors`, `SchemaVersionError` |
| `src/core/json.ts` | `encodeJSON`, the one encoder of every JSON payload the client sends, refusing every value it would write as `null` that is not `null`; RFC 6901 pointer tokens |
| `src/core/problem.ts` | RFC 9457 `Problem` and `FieldError`: recognition and normalization |
| `src/core/wire.ts` | `Wire` and `fromWire`, a string-wire operand's value as Go's `core.FromWire` reads it; `trimSpace`, text trimmed as the server's `strings.TrimSpace` trims an include, expand or fields name and a search (U+0085 trimmed, U+FEFF kept, unlike `String.prototype.trim`) |
| `src/core/types.ts` | Shared types: `ErrorBody`, `FieldType`, `KeyValue`, `ResourceKey`, `RequestOptions`, `ListRequestOptions`, `SendOptions` and `ResourceSendOptions` (a `request`'s query, body and response), `ResourceOperation` and `WriteOperation` (the verbs a schema document names) |
| `docs/generated-sdks.md` | What a generated SDK keeps and what it takes from this package |

## References

- [Go package](../../README.md)
- [HTTP and error contract](../../docs/http-errors.md)
- [Integration responsibilities and numeric limits](../../docs/integrations.md#typescript-client)
- [Generated SDKs: what they keep and what they take from this package](docs/generated-sdks.md)
