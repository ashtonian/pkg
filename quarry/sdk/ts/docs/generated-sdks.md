# Generated SDKs

[SDK README](../README.md) · [Go client for generated SDKs](../../../client/README.md#for-generated-sdks) · [Integrations](../../../docs/integrations.md)

A generator that emits a TypeScript SDK for a server built on quarry, from an OpenAPI document, the Go types or a schema of its own, keeps what is specific to that API: its types and a thin binding of each operation. It takes everything else from `@ashtonian/quarry`: the transport, the operations quarry defines, a request method for the server's own routes, the errors, cursor iteration and validation. The generated code then holds no second HTTP client, no second encoding of quarry's query grammar and no second error model, so nothing in it drifts from the server's contract, which this package is tested against.

## What the generated SDK keeps

- *Types*: a row type per resource (`T`), its key type (`K`: one value, or a tuple of a value per key column in key order), and the body and response types of the server's own routes: an action's input and answer.
- *Capabilities*: a declaration per resource (`C`, a type extending `ResourceCapabilities`), emitted from its schema document: each filter field's value type and `operators`, the `sort.fields`, the `includable`, `facetable` and `expandable` fields, the `mask.fields`, for a relation its target's declaration, and the `create` and `replace` sections: each member a body writes with its value type and whether it is `required`, the members it `refused`, and those a replace `held`; under `key_source` `client_or_generated` the key's members are written and not required, so a create body may leave them out for the key the server makes. Passed as the handle's third type parameter, it makes a filter, sort, include, facet, mask, create body or replace body the server would refuse a compile error ([typed resources](../README.md#typed-resources)).
- *A binding per operation*: one line per route, naming it and passing its types. A list, facet, get, create, replace, patch, delete or restore operation, or a batch of creates, patches or deletes, is the handle's own method; any other route is a `request` call.
- *Its configuration surface*: whatever the SDK exposes for the base URL, headers, timeout and authentication maps onto `ClientConfig`.

It keeps no fetch wrapper, URL joining, query-string encoding, key escaping, merge-patch typing, error classes, pagination loop or validator: the package owns each of them.

## What it takes from @ashtonian/quarry

| Concern | From `@ashtonian/quarry` | Generated code it replaces |
|---|---|---|
| Transport: base URL, default headers, timeout, abort | `createClient(config)` ([configuration](../README.md#configuration)) | A fetch wrapper, URL joining, timeout and signal plumbing |
| Authentication, retry | A wrapper passed as `fetch` ([below](#authentication-and-retry)) | Interceptors and per-call token handling |
| List, facets, schema | A handle's `list`, `facets` and `schema` ([server contract](../README.md#server-contract)) | List functions; the encoding of filters, sorts and masks |
| Get, create, replace, patch, delete, restore, and the batches | A handle's `get`, `create`, `createMany`, `replace`, `patch`, `patchMany`, `delete`, `deleteMany` and `restore`, with their `etag` and `ifMatch`, and the creates' `onConflict` ([reads and writes of a row](../README.md#reads-and-writes-of-a-row)) | A fetch call per operation; the encoding of `id[]`, key segments and `If-Match`, and the reading of `ETag` and `Location` |
| Actions on a row, the server's own routes | `request` on a handle or on the client ([other routes](../README.md#other-routes)) | A fetch call per operation |
| Filters and sorts | `filter`, `and`, `or`, `not`, `sort` and the typed `ListOptions` ([filtering](../README.md#filtering)), typed by the SDK's declarations ([typed resources](../README.md#typed-resources)) | Filter builders, and per-resource filter, sort and field-name types |
| Errors | `ApiError`, which reads quarry's error body and RFC 9457 problems alike, matched by its `code` against `Code`'s constants; `ResponseError`, `UnencodableValueError` (and its `NonFiniteNumberError`) and the schema errors ([errors](../README.md#errors)) | Error classes and response decoding, and an error type per condition |
| Iteration | `listAll`, a lazy async iterator over the pages by cursor | Cursor loops |
| Validation | `validateBeforeSend`, `validator()` and `SchemaValidator`, which read the server's schema document ([schema discovery and validation](../README.md#schema-discovery--validation)) | Generated validators of filters, sorts, patches and create and replace bodies |
| Merge-patch input | `PatchInput<T>`, `MergeDocument<T>` ([patching](../README.md#patching)) | Partial and nullable patch types |
| Create and replace input | `CreateInput<C, T>` and `ReplaceInput<C, T>`, from the declaration's `create` and `replace` sections ([typed resources](../README.md#typed-resources)) | Per-resource create and replace input types |

## A binding

```typescript
// devices.ts, generated from the API's description and the devices schema document.
import { type ClientConfig, createClient, type FieldCapability, type RequestOptions, type ResourceCapabilities, type WriteCapability } from "@ashtonian/quarry";

export interface Device {
  id: string;
  name: string;
  labels: Record<string, string>;
}

// What the devices schema document says the server takes.
export interface Devices extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, "eq" | "ne" | "in" | "nin">;
    name: FieldCapability<string, "eq" | "ne" | "like" | "ilike" | "in">;
    labels: FieldCapability<Record<string, string>, "eq" | "contains" | "has_key" | "exists">;
  };
  sort: "id" | "name";
  include: never;
  facet: "name";
  mask: "id" | "name" | "labels";
  expand: never;
  // The server generates the key (key_source "generated"), so a create may not name it.
  create: {
    fields: { name: WriteCapability<string, true>; labels: WriteCapability<Record<string, string>> };
    refused: "id";
  };
  replace: {
    fields: { name: WriteCapability<string, true>; labels: WriteCapability<Record<string, string>> };
    refused: never;
    held: "id";
  };
}

export function devicesAPI(config: ClientConfig) {
  const devices = createClient(config).resource<Device, string, Devices>("devices");
  return {
    // quarry's operations are the handle's own methods, which read no receiver.
    list: devices.list,
    listAll: devices.listAll,
    facets: devices.facets,
    get: devices.get,
    create: devices.create,
    replace: devices.replace,
    patch: devices.patch,
    remove: devices.delete,
    restore: devices.restore,
    // The server's own routes go through request.
    reboot: (id: string, reqOpts?: RequestOptions) =>
      devices.request<undefined>("POST", { key: id, path: "reboot", response: "none" }, reqOpts),
  };
}
```

`create` sends `POST /devices` with the body `Devices` declares, `{ name }` and optionally `labels`, `get` sends `GET /devices/{id}` and `reboot` sends `POST /devices/{id}/reboot`, each key value escaped into its own path segment as `patch` writes it. `get` resolves the row with its `etag`, which `replace`, `patch` and `remove` take as `ifMatch`. `reboot` answers 204, so it takes `response: "none"` and resolves `undefined`. Without it a 204 is a `ResponseError`, as it is for `list` and `patch`. A route that is not below a resource is `client.request(method, path, opts)`.

`R` and `B`, the response and body types the binding passes to `request`, are never checked at run time: the binding states them, so a generator emits them from the same description as the server's handlers. A request never reads the schema, so `validateBeforeSend` changes nothing it sends; the handle's methods validate their bodies, keys and projections against the document under it.

`Devices` types `list`, `listAll` and `facets`: `devices.list({ filter: { name: { $like: "edge-%" } }, sort: "-name" })` compiles, while a filter on `labels` with `$gt`, a sort by `labels` or the hand-written sort `"name,-id"` does not. Its `create` and `replace` sections type the bodies (`CreateInput<Devices, Device>`, `ReplaceInput<Devices, Device>`): `devices.create({ name: "edge-1" })` compiles, while a create naming `id` or leaving out `name` does not, and a `Device` a get read is a replace body, its `id` held. `Device` still types the items, rows and patches. A declaration states the document it was emitted from, so the generator emits it again when the server's grammar changes; `validateBeforeSend` checks each request against the document the server serves now.

## Authentication and retry

Static credentials go in `ClientConfig.headers`. Anything that changes per request is a `fetch` wrapper, which every request goes through, the schema fetches and `request` included:

```typescript
import { createClient } from "@ashtonian/quarry";

const authenticated: typeof fetch = async (input, init) => {
  const headers = new Headers(init?.headers);
  headers.set("Authorization", `Bearer ${await tokens.current()}`);
  return fetch(input, { ...init, headers });
};

const client = createClient({ baseURL: "https://api.example.com/api", fetch: authenticated });
```

A server whose grammar differs per user or tenant (Go `quarry.RegisterResourceViews`) serves the schema document of the view the credentials pick, and the client caches the documents its requests see ([the schema cache](../README.md#the-schema-cache)). When the wrapper starts authenticating as another user or tenant, call `client.invalidateSchemas()` so the next validation reads that view's documents, or give each its own client.

A retry wrapper is a `fetch` too. It decides which requests are safe to repeat: a GET is, a list over POST is, a write under `ifMatch` never lands twice (a repeat after it landed is 412 E2094), and a create is not unless the client gives its key (a repeat after it landed is 409 E2093) or its route takes an idempotency key, sent in the call's `headers`. It passes `init.signal` on to each attempt, so a retry stops when the call's signal or the client's `timeout` fires; that deadline covers the call, every attempt together.

## Migrating a generated SDK

1. Replace the generated HTTP layer with one `createClient`, mapping the SDK's configuration onto `ClientConfig`. Authentication and retry become a `fetch` wrapper.
2. Replace each list, facet, get, create, replace, patch, delete and restore operation, and each batch, with the handle's method and delete the generated query encoding. `list` sends quarry's parameters, and past `maxURLLength` the same request as a JSON body, by POST or by QUERY (`listBodyMethod`); `patch` sends the merge patch to the row's path. The create and replace inputs come from the declaration (step 5); pass an optimistic-concurrency token as `ifMatch`, the `etag` a get or a write answered.
3. Bind every other operation through `request`, with the response type as `R` and the input type as `B`. A route answered 204 takes `response: "none"` and `R` `undefined`.
4. Type a resource whose key has several columns with its key tuple, `resource<Stock, [string, string]>("stock")`, so `get`, the writes and `request` take that tuple and a key of another arity does not compile.
5. Replace generated per-resource filter, sort, create and replace types with a `ResourceCapabilities` declaration emitted from each schema document, passed as the handle's third type parameter (`resource<Device, string, Devices>("devices")`) and to `filter<Devices>()` and `sort<Devices>()`. Write a sort of several terms as sort fields or with `sort<Devices>()`: a typed sort string is one term.
6. Catch `ApiError` where the SDK had its own error types: its `status`, `code` (quarry's E-code, or the problem's), `message`, `problem` and `errors` (the problem's field errors). Match a condition by its code against `Code`'s constants (`PreconditionFailed` for a stale `ifMatch`), rather than by an error class per condition: an application's own codes need no new class.
7. Delete generated validators of filters, sorts, patches and create and replace bodies; turn on `validateBeforeSend` where a request should be checked against the server's schema before it is sent.
8. Replace cursor loops with `listAll`.

## A generated Go SDK

A generated Go SDK builds on [`quarry/client`](../../../client/README.md), this package's Go counterpart for the requests and answers, and [`quarry/client/quarryclient`](../../../client/quarryclient/README.md), its counterpart for the client and `request`. What such an SDK keeps and what it takes from there is in those READMEs' [For generated SDKs](../../../client/README.md#for-generated-sdks) sections ([resource client](../../../client/quarryclient/README.md#for-generated-sdks)).
