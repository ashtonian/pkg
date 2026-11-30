# Generated SDKs

[SDK README](../README.md) · [Go client for generated SDKs](../../../client/README.md#for-generated-sdks) · [Integrations](../../../docs/integrations.md)

A generator that emits a TypeScript SDK for a server built on quarry, from an OpenAPI document, the Go types or a schema of its own, keeps what is specific to that API: its types and a thin binding of each operation. It takes everything else from `@ashtonian/quarry`: the transport, the operations quarry defines, a request method for the routes quarry does not, the errors, cursor iteration and validation. The generated code then holds no second HTTP client, no second encoding of quarry's query grammar and no second error model, so nothing in it drifts from the server's contract, which this package is tested against.

## What the generated SDK keeps

- *Types*: a row type per resource (`T`), its key type (`K`: one value, or a tuple of a value per key column in key order), and the body and response types of the routes quarry does not define: a create input, a replacement, an action's answer.
- *Capabilities*: a declaration per resource (`C`, a type extending `ResourceCapabilities`), emitted from its schema document: each filter field's value type and `operators`, the `sort.fields`, the `includable`, `facetable` and `expandable` fields, the `mask.fields`, and for a relation its target's declaration. Passed as the handle's third type parameter, it makes a filter, sort, include, facet or mask the server would refuse a compile error ([typed resources](../README.md#typed-resources)).
- *A binding per operation*: one line per route, naming it and passing its types. A list, facet or patch operation is the handle's own method; any other route is a `request` call.
- *Its configuration surface*: whatever the SDK exposes for the base URL, headers, timeout and authentication maps onto `ClientConfig`.

It keeps no fetch wrapper, URL joining, query-string encoding, key escaping, merge-patch typing, error classes, pagination loop or validator: the package owns each of them.

## What it takes from @ashtonian/quarry

| Concern | From `@ashtonian/quarry` | Generated code it replaces |
|---|---|---|
| Transport: base URL, default headers, timeout, abort | `createClient(config)` ([configuration](../README.md#configuration)) | A fetch wrapper, URL joining, timeout and signal plumbing |
| Authentication, retry | A wrapper passed as `fetch` ([below](#authentication-and-retry)) | Interceptors and per-call token handling |
| List, facets, patch one, patch many, schema | A handle's `list`, `facets`, `patch`, `patchMany` and `schema` ([server contract](../README.md#server-contract)) | List and patch functions; the encoding of filters, sorts, `id[]` and key segments |
| Create, get, replace, delete, actions on a row | `request` on a handle or on the client ([other routes](../README.md#other-routes)) | A fetch call per operation |
| Filters and sorts | `filter`, `and`, `or`, `not`, `sort` and the typed `ListOptions` ([filtering](../README.md#filtering)), typed by the SDK's declarations ([typed resources](../README.md#typed-resources)) | Filter builders, and per-resource filter, sort and field-name types |
| Errors | `ApiError`, which reads quarry's error body and RFC 9457 problems alike; `ResponseError`, `UnencodableValueError` (and its `NonFiniteNumberError`) and the schema errors ([errors](../README.md#errors)) | Error classes and response decoding |
| Iteration | `listAll`, a lazy async iterator over the pages by cursor | Cursor loops |
| Validation | `validateBeforeSend`, `validator()` and `SchemaValidator`, which read the server's schema document ([schema discovery and validation](../README.md#schema-discovery--validation)) | Generated validators of filters, sorts and patches |
| Merge-patch input | `PatchInput<T>`, `MergeDocument<T>` ([patching](../README.md#patching)) | Partial and nullable patch types |

## A binding

```typescript
// devices.ts, generated from the API's description and the devices schema document.
import { type ClientConfig, createClient, type FieldCapability, type RequestOptions, type ResourceCapabilities } from "@ashtonian/quarry";

export interface Device {
  id: string;
  name: string;
  labels: Record<string, string>;
}

export interface NewDevice {
  name: string;
  labels?: Record<string, string>;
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
}

export function devicesAPI(config: ClientConfig) {
  const devices = createClient(config).resource<Device, string, Devices>("devices");
  return {
    // quarry's operations are the handle's own methods, which read no receiver.
    list: devices.list,
    listAll: devices.listAll,
    facets: devices.facets,
    patch: devices.patch,
    // The server's other routes go through request.
    create: (input: NewDevice, reqOpts?: RequestOptions) =>
      devices.request<Device, NewDevice>("POST", { body: input }, reqOpts),
    get: (id: string, reqOpts?: RequestOptions) =>
      devices.request<Device>("GET", { key: id }, reqOpts),
    remove: (id: string, reqOpts?: RequestOptions) =>
      devices.request<undefined>("DELETE", { key: id, response: "none" }, reqOpts),
    reboot: (id: string, reqOpts?: RequestOptions) =>
      devices.request<undefined>("POST", { key: id, path: "reboot", response: "none" }, reqOpts),
  };
}
```

`create` sends `POST /devices` with the input as its JSON body, `get` sends `GET /devices/{id}` and `reboot` sends `POST /devices/{id}/reboot`, each key value escaped into its own path segment as `patch` writes it. `remove` and `reboot` answer 204, so they take `response: "none"` and resolve `undefined`. Without it a 204 is a `ResponseError`, as it is for `list` and `patch`. A route that is not below a resource is `client.request(method, path, opts)`.

`R` and `B`, the response and body types the binding passes, are never checked at run time: the binding states them, so a generator emits them from the same description as the server's handlers. A request never reads the schema, so `validateBeforeSend` changes nothing it sends.

`Devices` types `list`, `listAll` and `facets`: `devices.list({ filter: { name: { $like: "edge-%" } }, sort: "-name" })` compiles, while a filter on `labels` with `$gt`, a sort by `labels` or the hand-written sort `"name,-id"` does not. `Device` still types the items and patches. A declaration states the document it was emitted from, so the generator emits it again when the server's grammar changes; `validateBeforeSend` checks each request against the document the server serves now.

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

A retry wrapper is a `fetch` too. It decides which requests are safe to repeat: a GET is, a list over POST is, and a create is not unless its route takes an idempotency key, sent in the call's `headers`. It passes `init.signal` on to each attempt, so a retry stops when the call's signal or the client's `timeout` fires; that deadline covers the call, every attempt together.

## Migrating a generated SDK

1. Replace the generated HTTP layer with one `createClient`, mapping the SDK's configuration onto `ClientConfig`. Authentication and retry become a `fetch` wrapper.
2. Replace each list, facet and patch operation with the handle's method and delete the generated query encoding. `list` sends quarry's parameters, and past `maxURLLength` the same request as a POST body; `patch` sends the merge patch to the row's path.
3. Bind every other operation through `request`, with the response type as `R` and the input type as `B`. A route answered 204 takes `response: "none"` and `R` `undefined`.
4. Type a resource whose key has several columns with its key tuple, `resource<Stock, [string, string]>("stock")`, so `patch` and `request` take that tuple and a key of another arity does not compile.
5. Replace generated per-resource filter and sort types with a `ResourceCapabilities` declaration emitted from each schema document, passed as the handle's third type parameter (`resource<Device, string, Devices>("devices")`) and to `filter<Devices>()` and `sort<Devices>()`. Write a sort of several terms as sort fields or with `sort<Devices>()`: a typed sort string is one term.
6. Catch `ApiError` where the SDK had its own error types: its `status`, `code` (quarry's E-code, or the problem's), `message`, `problem` and `errors` (the problem's field errors).
7. Delete generated validators of filters, sorts and patches; turn on `validateBeforeSend` where a request should be checked against the server's schema before it is sent.
8. Replace cursor loops with `listAll`.

## A generated Go SDK

A generated Go SDK builds on [`quarry/client`](../../../client/README.md), this package's Go counterpart for the requests and answers, and [`quarry/client/quarryclient`](../../../client/quarryclient/README.md), its counterpart for the client and `request`. What such an SDK keeps and what it takes from there is in those READMEs' [For generated SDKs](../../../client/README.md#for-generated-sdks) sections ([resource client](../../../client/quarryclient/README.md#for-generated-sdks)).
