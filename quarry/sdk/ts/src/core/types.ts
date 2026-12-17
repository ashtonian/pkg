// Shared types used by both filter and patch sub-packages.

/** Field data type (mirrors Go core.FieldType). */
export type FieldType =
  | "string"
  | "int"
  | "float"
  | "decimal"
  | "bool"
  | "timestamp"
  | "date"
  | "time"
  | "interval"
  | "inet"
  | "cidr"
  | "macaddr"
  | "uuid"
  | "json"
  | "array"
  | "object"
  | "any"
  | "geo";

/**
 * A verb the server serves a client for a resource (mirrors Go
 * `quarry.Operation`), as a schema document's `operations` lists them.
 */
export type ResourceOperation = "list" | "facets" | "get" | "create" | "replace" | "update" | "delete" | "restore";

/** A verb that takes a field's value from a client, as a filter field's `writable` lists them. */
export type WriteOperation = "create" | "replace" | "update";

/**
 * Error body a quarry-backed server returns (Go `client.Error`): an E-code, a
 * message, the JSON Pointer of the patch member (`path`) and the position of
 * the JSON Patch operation (`index`) a patch error is about, and optional
 * structured details.
 */
export interface ErrorBody {
  code: string;
  message: string;
  path?: string;
  index?: number;
  details?: Record<string, unknown>;
}

/** One key column's value: a string as itself, a finite number, a bigint
 *  or a boolean as its text. */
export type KeyValue = string | number | bigint | boolean;

/**
 * A row's key: one value for a key of one column, or a tuple of a value per
 * key column, in key order, for a key of several (the schema document's
 * `key`). An item URL carries a path segment per value.
 */
export type ResourceKey = KeyValue | readonly [KeyValue, ...KeyValue[]];

/** Per-request options. */
export interface RequestOptions {
  headers?: Record<string, string>;
  signal?: AbortSignal;
}

/** A create's conflict target and what it does with a row that conflicts
 *  on it (mirrors Go `quarryclient.OnConflict`). */
export interface ConflictOptions {
  /** A unique constraint the schema document lists (`unique[].name`), or
   *  `"$key"` for the key. */
  target: string;
  /** `"merge"` writes the row's members into the existing row, as a merge
   *  patch of them would, and needs the resource's `update` operation;
   *  `"skip"` leaves the existing row as it stands. */
  action: "merge" | "skip";
}

/** Options for a create: a request's, and its conflict handling. */
export interface CreateRequestOptions extends RequestOptions {
  /**
   * Resolve a row that conflicts on `onConflict.target` as
   * `onConflict.action` says rather than fail (`on_conflict` and
   * `resolution`). The answer then holds, beside the rows created, the
   * existing rows merged into (`updated`) or left (`existing`), and each
   * row's position among the bodies (`indexes`). An empty target or
   * another action throws `RangeError` before sending.
   */
  onConflict?: ConflictOptions;
}

/** Options for a write of one row: a request's, and the state of the row
 *  it is held to. */
export interface WriteRequestOptions extends RequestOptions {
  /**
   * `If-Match`: the ETag a get or a write of the row answered (`Row.etag`,
   * `CreateResult.etag`, `PatchResult.etag`), sent as the server sent it;
   * several name several states, one field listing them all. The server
   * writes nothing unless the row is in one of them (412, E2094). An empty
   * tag, or a list of none, throws `RangeError` before sending, as does an
   * `If-Match` in `headers` beside it.
   */
  ifMatch?: string | readonly string[];
}

/**
 * What a request method sends besides its method and path, and what it reads
 * back. `B` is the body's type and `R` the response's, both the caller's: no
 * schema checks either.
 */
export interface SendOptions<B = unknown, R = unknown> {
  /** Query parameters, appended to the URL as `URLSearchParams` writes them. */
  query?: URLSearchParams | Record<string, string>;
  /** The JSON body, sent as `application/json` through the encoder of every
   *  payload the client sends, so a value JSON would write as null (a
   *  non-finite number, an invalid Date) is an `UnencodableValueError`
   *  before anything is sent. Unset, the request has
   *  no body and no `Content-Type`. */
  body?: B;
  /** What a 2xx answer carries. `"json"`, the default: a JSON body, read as
   *  `R`; a 2xx without one (a 204, an empty 200) is a `ResponseError`, as
   *  for the resource methods. `"none"`: nothing the call reads; any 2xx
   *  resolves `undefined`, its body discarded. `"none"` is open only to an
   *  `R` that `undefined` is (`void`, `undefined`), since that is what the
   *  call resolves. */
  response?: undefined extends R ? "json" | "none" : "json";
}

/** {@link SendOptions} for a resource handle's request: the row it names and a path below it. */
export interface ResourceSendOptions<K extends ResourceKey = KeyValue, B = unknown, R = unknown> extends SendOptions<B, R> {
  /** The row: a path segment per key value below the collection, in key
   *  order, each escaped on its own, as `patch` sends it. Unset, the request
   *  is the collection's. */
  key?: K;
  /** A path below the collection, or below the row `key` names: one or more
   *  segments, sent as given, so escape a dynamic one with
   *  `encodeURIComponent`, which leaves `.` and `..` as they are. Slashes at
   *  either end are ignored; a path {@link Client.request} refuses is a
   *  `RangeError` before sending. */
  path?: string;
}

/** Options for one list request. */
export interface ListRequestOptions extends RequestOptions {
  /** The list's transport: `"GET"` sends its parameters in the query
   *  string, `"POST"` the same request as a JSON body to
   *  `{collection}/query`, and `"QUERY"` (RFC 10008) that body to the
   *  collection itself. quarry's routes serve all three (Go
   *  `exchange.Routes`; a server of its own reads the body with
   *  `Resource.ParseListPost`), and each answers the same page. Any other
   *  method is a `RangeError` before sending. Unset, a list is a GET unless
   *  `ClientConfig.maxURLLength` is set and its URL would be longer, and
   *  then a `ClientConfig.listBodyMethod`. */
  method?: "GET" | "POST" | "QUERY";
}
