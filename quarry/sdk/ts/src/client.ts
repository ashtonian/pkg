/**
 * API client for servers built with the quarry package.
 * Provides typed list, filter, sort, facet, search, and patch operations
 * with optional client-side schema validation, and a typed request method
 * for the routes a server serves beside quarry's.
 * @module
 */

import { ApiError, type Payload, ResponseError, SchemaResourceError, SchemaValidationError, SchemaVersionError } from "./core/errors.js";
import { encodeJSON, type JSONText } from "./core/json.js";
import { hasProblemMembers, isProblemMediaType, isRecord, PROBLEM_MEDIA_TYPE, type Problem, readProblem } from "./core/problem.js";
import type { ErrorBody, KeyValue, ListRequestOptions, RequestOptions, ResourceKey, ResourceSendOptions, SendOptions } from "./core/types.js";
import { trimSpace } from "./core/wire.js";
import type { FacetableField } from "./filter/capabilities.js";
import type { FacetOptions, FacetResult, FilterSchema, ListOptions, ListResult, SortField } from "./filter/types.js";
import type { RelatedSchemas } from "./filter/validate.js";
import type { PatchInput, PatchResult } from "./patch/types.js";
import { checkListBounds, type ResourceSchema, SCHEMA_VERSION } from "./schema.js";
import { SchemaValidator } from "./validate.js";

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// A document in another format could rename or redefine a member the
// validators read, so it would validate requests wrongly rather than fail,
// and list bounds no quarry server sends bound no page. The document the
// cache keeps is frozen: every caller and validator reads the same one, so
// none can change what the others see.
function checkDocument(schema: ResourceSchema): ResourceSchema {
  if (schema.version !== SCHEMA_VERSION) {
    throw new SchemaVersionError(schema.resource, schema.version, SCHEMA_VERSION);
  }
  checkListBounds(schema);
  return deepFreeze(schema);
}

function deepFreeze<V>(value: V): V {
  if (typeof value === "object" && value !== null && !Object.isFrozen(value)) {
    Object.freeze(value);
    for (const member of Object.values(value)) deepFreeze(member);
  }
  return value;
}

// A payload as it travels: its JSON text and the value that text parses
// to. Validation reads the value, so it judges the JSON the server will
// read (a Date as its text, no undefined members), and the transports send
// the text.
interface Encoded<V> {
  readonly text: JSONText;
  readonly value: V;
}

function encode(value: unknown, payload: Payload): Encoded<unknown> {
  const text = encodeJSON(value, payload);
  return { text, value: JSON.parse(text) as unknown };
}

// A list's or a facet request's filter as it travels, or undefined for one
// whose JSON has no member (`{}`, `{ name: undefined }`): the server reads no
// filter as matching every row.
function encodeFilter(f: object | undefined): Encoded<Record<string, unknown>> | undefined {
  if (f === undefined) return undefined;
  const encoded = encode(f, "filter");
  if (!isRecord(encoded.value) || Object.keys(encoded.value).length === 0) return undefined;
  return { text: encoded.text, value: encoded.value };
}

function encodeSort<T>(sort: SortField<T>[] | string): string {
  if (typeof sort === "string") return sort;
  return sort
    .map((s) => (s.order === "desc" ? `-${s.field}` : s.field))
    .join(",");
}

// Query parameters the server's list handler reads (filter.Param*). Zero
// members (an empty sort or name list, page size 0) are left out, so the
// server applies its defaults, as the Go client does.
// checkRows throws when opts asks for rows and for none.
function checkRows<T>(opts: ListOptions<T>): void {
  if (opts.noRows && opts.pageSize) {
    throw new RangeError(`a list for no rows (noRows) has no pageSize, got ${String(opts.pageSize)}`);
  }
}

function buildListQuery<T>(opts: ListOptions<T>, filter: Encoded<unknown> | undefined): string {
  const params = new URLSearchParams();
  if (filter) {
    params.set("filter", filter.text);
  }
  const sort = opts.sort === undefined ? "" : encodeSort(opts.sort);
  if (sort) {
    params.set("sort", sort);
  }
  if (opts.cursor) {
    params.set("cursor", opts.cursor);
  }
  if (opts.pageSize) {
    params.set("page_size", String(opts.pageSize));
  }
  if (opts.noRows) {
    params.set("page_size", "0");
  }
  if (opts.includeTotal) {
    params.set("include_total", "true");
  }
  if (opts.includeDeleted) {
    params.set("include_deleted", "true");
  }
  if (opts.search) {
    params.set("search", opts.search);
  }
  if (opts.include && opts.include.length > 0) {
    params.set("include", opts.include.join(","));
  }
  if (opts.facets && opts.facets.length > 0) {
    params.set("facets", opts.facets.join(","));
  }
  if (opts.fields && opts.fields.length > 0) {
    params.set("fields", opts.fields.join(","));
  }
  if (opts.expand && opts.expand.length > 0) {
    params.set("expand", opts.expand.join(","));
  }
  for (const [relation, fields] of expandMasks(opts)) {
    params.set(expandFieldsParam(relation), fields.join(","));
  }
  return query(params);
}

// expandFieldsParam is the parameter naming the field mask of an expanded
// relation's rows (Go filter.ExpandFieldsParam).
function expandFieldsParam(relation: string): string {
  return `fields[${relation}]`;
}

// expandMasks are the expanded relations' masks a request sends: those
// naming a field, as the other name lists are sent only when they do.
function expandMasks<T>(opts: ListOptions<T>): [string, readonly string[]][] {
  // The names by relation, as the wire carries them whatever T types them by.
  const masks: Readonly<Record<string, readonly string[] | undefined>> = opts.expandFields ?? {};
  const sent: [string, readonly string[]][] = [];
  for (const [relation, fields] of Object.entries(masks)) {
    if (fields !== undefined && fields.length > 0) sent.push([relation, fields]);
  }
  return sent;
}

// The same request as one JSON document, a POST body the server reads with
// Resource.ParseListBody: the query parameters as members, the filter as a
// document and the name lists as arrays; zero members are left out, and
// noRows is page_size 0.
function buildListBody<T>(opts: ListOptions<T>, filter: Encoded<unknown> | undefined): Record<string, unknown> {
  const body: Record<string, unknown> = {};
  if (filter) body["filter"] = filter.value;
  const sort = opts.sort === undefined ? "" : encodeSort(opts.sort);
  if (sort) body["sort"] = sort;
  if (opts.cursor) body["cursor"] = opts.cursor;
  if (opts.pageSize) body["page_size"] = opts.pageSize;
  if (opts.noRows) body["page_size"] = 0;
  if (opts.includeTotal) body["include_total"] = true;
  if (opts.includeDeleted) body["include_deleted"] = true;
  if (opts.search) body["search"] = opts.search;
  if (opts.include && opts.include.length > 0) body["include"] = [...opts.include];
  if (opts.facets && opts.facets.length > 0) body["facets"] = [...opts.facets];
  if (opts.fields && opts.fields.length > 0) body["fields"] = [...opts.fields];
  if (opts.expand && opts.expand.length > 0) body["expand"] = [...opts.expand];
  for (const [relation, fields] of expandMasks(opts)) body[expandFieldsParam(relation)] = [...fields];
  return body;
}

// trimSlashes is a URL path segment, or several, without the slashes that
// would double or end it.
function trimSlashes(s: string): string {
  return s.replace(/^\/+|\/+$/g, "");
}

// joinURL joins a base URL and path segments with exactly one slash between
// each, leaving out empty segments.
function joinURL(base: string, ...segments: string[]): string {
  const parts = segments.map(trimSlashes).filter((p) => p !== "");
  const root = base.replace(/\/+$/, "");
  return parts.length === 0 ? root : `${root}/${parts.join("/")}`;
}

function query(params: URLSearchParams): string {
  const qs = params.toString();
  return qs ? `?${qs}` : "";
}

// keyValues are a key's values, one per key column.
function keyValues(key: ResourceKey): readonly KeyValue[] {
  return isCompositeKey(key) ? key : [key];
}

function isCompositeKey(key: ResourceKey): key is readonly [KeyValue, ...KeyValue[]] {
  return Array.isArray(key);
}

// keyText is a key value as the server reads its column's text (Go
// Resource.ParseKey). A type check guards untyped callers, whose object
// would otherwise travel as "[object Object]".
function keyText(value: KeyValue): string {
  switch (typeof value) {
    case "string":
      return value;
    case "number":
      if (!Number.isFinite(value)) {
        throw new RangeError(`a key value must be a finite number, got ${String(value)}`);
      }
      return String(value);
    case "bigint":
    case "boolean":
      return String(value);
    default:
      throw new TypeError(`a key value is a string, number, bigint or boolean, got ${typeof value}`);
  }
}

// keySegment is a key value as one path segment, escaped on its own so a
// "/" in it stays in its segment. URL parsing drops "." and ".." from a path,
// escaped or not, and an empty segment is no segment, so no URL addresses a
// value spelt so.
function keySegment(value: KeyValue): string {
  const text = keyText(value);
  if (text === "" || text === "." || text === "..") {
    throw new RangeError(`a key value cannot be the path segment ${JSON.stringify(text)}`);
  }
  return encodeURIComponent(text);
}

// itemPath is the path of a row below its collection: a segment per key
// value, in key order. A key of no value names no row, only the collection.
function itemPath(values: readonly KeyValue[]): string {
  if (values.length === 0) {
    throw new RangeError("a key needs a value per key column: one of none addresses the collection, not a row");
  }
  return values.map(keySegment).join("/");
}

// The server's item route has a segment per key column, so a key of another
// arity names a path it does not route.
function checkKeyArity(resource: string, columns: readonly string[], values: number): void {
  if (columns.length > 0 && columns.length !== values) {
    throw new RangeError(`the key of ${resource} is (${columns.join(", ")}), a value per column; got ${String(values)}`);
  }
}

function isErrorBody(v: Record<string, unknown>): v is Record<string, unknown> & ErrorBody {
  return typeof v["code"] === "string" && typeof v["message"] === "string";
}

// A problem's code is its `code` extension, else its type; about:blank
// states nothing beyond the HTTP status, so it is no code.
function problemBody(problem: Problem, fallbackMessage: string): ErrorBody {
  const extension = problem.extensions["code"];
  let code = "";
  if (typeof extension === "string" && extension !== "") {
    code = extension;
  } else if (problem.type !== "about:blank") {
    code = problem.type;
  }
  return { code, message: problem.detail || problem.title || fallbackMessage };
}

// A body in quarry's shape keeps its own code, message and details, and is
// also read as a problem when it is one. A body in neither shape (a proxy's
// HTML error page, an empty body, unrelated JSON) keeps only the status.
async function readApiError(res: Response): Promise<ApiError> {
  const statusMessage = res.statusText || `HTTP ${String(res.status)}`;
  let doc: unknown;
  try {
    doc = JSON.parse(await res.text());
  } catch {
    doc = undefined;
  }
  if (!isRecord(doc)) {
    return new ApiError(res.status, { code: "", message: statusMessage });
  }
  const isProblem = isProblemMediaType(res.headers.get("Content-Type")) || hasProblemMembers(doc);
  const problem = isProblem ? readProblem(doc, res.url) : undefined;
  if (isErrorBody(doc)) {
    return new ApiError(res.status, doc, problem);
  }
  if (problem) {
    return new ApiError(res.status, problemBody(problem, statusMessage), problem);
  }
  return new ApiError(res.status, { code: "", message: statusMessage });
}

// An answer's shape: what a 2xx body lacks that the call reads, or
// undefined when it has it. The members checked are the ones a call or its
// caller dereferences; the rest of the document is the server's to fill.
type Shape = (doc: unknown) => string | undefined;

const pageShape: Shape = (doc) => {
  if (!isRecord(doc)) return "the page is not a JSON object";
  if (!Array.isArray(doc["items"])) return "the page has no items array";
  const info = doc["page_info"];
  if (!isRecord(info) || typeof info["has_next_page"] !== "boolean") return "the page has no page_info with has_next_page";
  const end = info["end_cursor"];
  if (end !== undefined && typeof end !== "string") return "page_info.end_cursor is not a string";
  return undefined;
};

const patchShape: Shape = (doc) =>
  isRecord(doc) && Array.isArray(doc["updated"]) ? undefined : "the patch answer has no updated array";

// A list for no rows that asked for facets: a page beside its facets.
const facetsShape: Shape = (doc) => pageShape(doc) ?? (isRecord(doc) && isRecord(doc["facets"]) ? undefined : "the page has no facets object");

const schemaShape: Shape = (doc) =>
  isRecord(doc) && typeof doc["resource"] === "string" ? undefined : "the schema document is not an object naming its resource";

const schemaListShape: Shape = (doc) =>
  isRecord(doc) && Array.isArray(doc["schemas"]) && doc["schemas"].every((s) => schemaShape(s) === undefined)
    ? undefined
    : "the schema list has no schemas array of schema documents";

// A 2xx is read as text once, so a body that is empty, not JSON or not of
// the answer's shape is a ResponseError carrying the status, never a bare
// SyntaxError or a TypeError where a caller reads a member.
async function parseResponse<R>(res: Response, url: string, shape?: Shape): Promise<R> {
  if (!res.ok) {
    throw await readApiError(res);
  }
  const text = await res.text();
  if (text.trim() === "") {
    throw new ResponseError(res.status, url, "the response has no body");
  }
  let doc: unknown;
  try {
    doc = JSON.parse(text);
  } catch {
    throw new ResponseError(res.status, url, `the body is not JSON (Content-Type ${res.headers.get("Content-Type") ?? "unset"})`);
  }
  const lacks = shape?.(doc);
  if (lacks !== undefined) {
    throw new ResponseError(res.status, url, lacks);
  }
  return doc as R;
}

// A call that reads no body takes any 2xx as its answer. The body is
// cancelled rather than left unread, which would hold the connection until
// the response is collected; the status is the answer, so a body the call
// never reads cannot fail it.
async function discardResponse(res: Response): Promise<void> {
  if (!res.ok) {
    throw await readApiError(res);
  }
  await res.body?.cancel().catch(() => undefined);
}

const MAX_TIMEOUT_MS = 2 ** 32 - 1;

const DEFAULT_SCHEMA_MAX_AGE_MS = 60_000;

// Two documents of one revision are one document; one without a revision
// is never the same as another.
function sameRevision(a: ResourceSchema, b: ResourceSchema): boolean {
  return typeof a.revision === "string" && a.revision !== "" && a.revision === b.revision;
}

// ---------------------------------------------------------------------------
// Client configuration
// ---------------------------------------------------------------------------

/** Configuration for {@link createClient}. */
export interface ClientConfig {
  /** Base URL of the API: origin and prefix, such as
   *  `"https://api.example.com/api"`. A resource's path is relative to it. */
  baseURL: string;
  /** Default headers sent with every request (e.g. Authorization). Names
   *  are case-insensitive; a request's own headers replace them. */
  headers?: Record<string, string>;
  /** Custom fetch implementation. Defaults to `globalThis.fetch`. */
  fetch?: typeof globalThis.fetch;
  /** Path below `baseURL` under which the server serves schema documents:
   *  `{schemaPrefix}/schemas/{resource}` and `{schemaPrefix}/schemas`.
   *  Unset, they are beside the collections, `{baseURL}/schemas/{resource}`,
   *  where quarry's example server mounts them. Leading and trailing
   *  slashes are ignored. */
  schemaPrefix?: string;
  /** Validate filters, sorts, and patches against the server schema before sending. */
  validateBeforeSend?: boolean;
  /** Per-request timeout in milliseconds: a positive integer up to
   *  2^32 - 1. Defaults to 30000. The deadline is enforced with
   *  `AbortSignal.timeout()` and combined with any caller-provided signal,
   *  so whichever fires first wins. */
  timeout?: number;
  /** Opts `list`, `listAll` and `facets` into the POST body transport: the
   *  longest list URL sent as a GET, in characters, past which the same
   *  request is sent as a JSON body in a POST to `{collection}/query`.
   *  Proxies and load balancers in front of a server cap URL length (8 KB
   *  is common) below what a filter may hold. Unset, every list is a GET
   *  unless a call passes `{ method: "POST" }`. quarry's routes serve the
   *  POST (Go `exchange.Routes`); a server of its own routes it with
   *  `Resource.ParseListPost`. `patchMany` always sends in the URL. Must be
   *  a positive integer. */
  maxURLLength?: number;
  /** How long, in milliseconds, a cached schema document is fresh: a
   *  non-negative integer, `0` to fetch it again on every use, or
   *  `Infinity` to keep it until {@link Client.invalidateSchemas}. Defaults
   *  to 60000. Past it, `schema()` and `validator()` fetch the document
   *  again and wait for it; a validating call validates against the cached
   *  document and fetches it again in the background, keeping the cached
   *  one when that fetch fails. A document fetched again with the cached
   *  one's `revision` keeps the cached object, and with it the validator
   *  built from it. */
  schemaMaxAge?: number;
}

// ---------------------------------------------------------------------------
// Resource handle
// ---------------------------------------------------------------------------

/**
 * A typed handle to a single REST resource collection.
 * Provides list (with filter, sort, facets, search, includes, pagination), patch,
 * schema discovery, client-side validation, and a request method for the
 * resource's other routes.
 *
 * `K` is the type of a row's key: one value by default, a tuple of a value
 * per key column, in key order, for a key of several (`[string, string]`
 * for the schema `key` `["warehouse_id", "sku"]`), so a key of another
 * arity does not compile.
 *
 * `C` describes what a list and a facets request may name: the row type
 * `T` by default, which takes any member with any operator, or a
 * declaration of the resource's capabilities (`ResourceCapabilities`, as a
 * generated SDK emits it from the schema document), which takes the
 * declared fields with their operators, the sortable fields, the includable
 * relations, the facetable fields and the maskable fields alone. `T` types
 * the items and patches either way.
 *
 * Its methods do not depend on their receiver (`this: void`): a method
 * destructured from the handle, or passed as a callback, makes the requests
 * a call through the handle makes, with validation on or off.
 */
export interface Resource<T, K extends ResourceKey = KeyValue, C = T> {
  /**
   * Fetch a filtered, sorted, paginated list with optional facets and count.
   * When `validateBeforeSend` is enabled, validates filter and sort against the schema.
   * A GET, unless `reqOpts.method` or {@link ClientConfig.maxURLLength}
   * selects the POST body transport.
   */
  list(this: void, opts?: ListOptions<C>, reqOpts?: ListRequestOptions): Promise<ListResult<T>>;

  /**
   * Auto-paginate through all pages. Yields one {@link ListResult} per page.
   * Follows cursors automatically until no more pages. Each page takes the
   * transport {@link Resource.list} would. Nothing is sent until the first
   * page is asked for.
   */
  listAll(this: void, opts?: Omit<ListOptions<C>, "cursor">, reqOpts?: ListRequestOptions): AsyncIterableIterator<ListResult<T>>;

  /**
   * Partially update the row `key` names with a JSON Merge Patch (RFC
   * 7396): set a field to replace it (objects merge), set it to null to
   * remove it. The request is `PATCH {collection}/{value}/…`, a path segment
   * per key value in key order, each escaped on its own
   * (`encodeURIComponent`), so `["w1", "a/b"]` is `/w1/a%2Fb`. A key of no
   * value, or a value no path segment can carry (`""`, `"."`, `".."`), throws
   * `RangeError` before sending; so does, under `validateBeforeSend`, a key
   * whose number of values is not the schema's number of `key` columns.
   */
  patch(this: void, key: K, input: PatchInput<T>, reqOpts?: RequestOptions): Promise<PatchResult<T>>;

  /**
   * Apply one JSON Merge Patch to several rows (`PATCH ?id[]=…`), each named
   * by the one value of a key of one column. `id[]` has no form for a key of
   * several columns: a tuple key throws `RangeError` before sending, as does,
   * under `validateBeforeSend`, any call on a resource whose schema `key` has
   * several columns; patch such rows one by one with {@link Resource.patch}.
   * The ids always travel in the URL: {@link ClientConfig.maxURLLength} does
   * not apply, and the server contract has no body form for them.
   */
  patchMany(this: void, ids: readonly Extract<K, KeyValue>[], input: PatchInput<T>, reqOpts?: RequestOptions): Promise<PatchResult<T>>;

  /**
   * Facet counts for facetable fields, optionally under a filter: the list
   * for no rows (`page_size=0`), which the server answers with the facets
   * alone. A GET, or past {@link ClientConfig.maxURLLength} a POST of its
   * body to `{collection}/query`.
   */
  facets(this: void, fields: FacetableField<C>[], opts?: FacetOptions<C>, reqOpts?: RequestOptions): Promise<FacetResult>;

  /**
   * Fetch the server-side schema for this resource, cached for
   * {@link ClientConfig.schemaMaxAge}. Concurrent calls share one request,
   * sent with the first call's headers under the client's timeout; a call's
   * `signal` ends only that call's wait, and the request is cancelled once
   * every waiting call has aborted.
   */
  schema(this: void, reqOpts?: RequestOptions): Promise<ResourceSchema>;

  /** Get the {@link SchemaValidator} of the cached schema document, for
   *  client-side validation and introspection: the same object while the
   *  document's `revision` holds. */
  validator(this: void, reqOpts?: RequestOptions): Promise<SchemaValidator>;

  /**
   * Send `method` to the collection, or to the row `opts.key` names, with
   * `opts.path` below it: one of quarry's routes the handle has no method
   * for (a create, a get, a replace, a delete, a restore), or a route the
   * server serves beside them. The key is a path segment per value, escaped and
   * refused as {@link Resource.patch} does it. It is {@link Client.request}
   * on the handle's URL: the client's transport, body encoder and error
   * decoding, and no schema, whatever `validateBeforeSend`.
   */
  request<R = unknown, B = unknown>(this: void, method: string, opts?: ResourceSendOptions<K, B, R>, reqOpts?: RequestOptions): Promise<R>;
}

// ---------------------------------------------------------------------------
// Client
// ---------------------------------------------------------------------------

/** Options for {@link Client.resource}. */
export interface ResourceOptions {
  /** The resource's registry name: the server's name for its schema
   *  document (Go: its table), which relation targets name too. Its schema
   *  is fetched from `{baseURL}/{schemaPrefix}/schemas/{schema}`. Defaults
   *  to the path's last segment, for a collection served under its
   *  registry name. */
  schema?: string;
}

/** Top-level API client. Use {@link createClient} to create one. Its
 *  methods, like a {@link Resource}'s, do not depend on their receiver. */
export interface Client {
  /** Create a typed resource handle for a collection path below `baseURL`;
   *  `K` is its rows' key type and `C` the declaration of its capabilities,
   *  the row type unless given ({@link Resource}). An empty path throws a
   *  `RangeError`. */
  resource<T, K extends ResourceKey = KeyValue, C = T>(this: void, path: string, opts?: ResourceOptions): Resource<T, K, C>;

  /** Fetch schemas for all registered resources. Populates the schema
   *  cache, keyed by each document's registry name. */
  schemas(this: void, reqOpts?: RequestOptions): Promise<ResourceSchema[]>;

  /**
   * Drop the cached schema document of the resource registered as `name`,
   * or, without one, every cached document: the next use fetches it again.
   * A fetch in flight still answers its callers but is not cached. The
   * cache holds the documents this client's requests see, so call it when
   * what picks a server's view changes, such as the user or tenant a
   * `fetch` wrapper authenticates as.
   */
  invalidateSchemas(this: void, name?: string): void;

  /**
   * Send `method` to `path` below `baseURL` (slashes at either end ignored,
   * dynamic segments escaped by the caller) for a route the server serves
   * beside quarry's: create, get, delete, or any other a generated SDK binds.
   * The request takes the client's headers, timeout and `fetch`; its body is
   * encoded as every payload is, refusing a value JSON would write as null before
   * anything is sent; a non-2xx is an {@link ApiError} read as the resource
   * methods read one. `R` and `B` are the response and body types the
   * caller states; nothing checks them, and `validateBeforeSend` does not
   * apply. A 2xx resolves its JSON body, or `undefined` under
   * `response: "none"` ({@link SendOptions}).
   */
  request<R = unknown, B = unknown>(this: void, method: string, path: string, opts?: SendOptions<B, R>, reqOpts?: RequestOptions): Promise<R>;
}

/**
 * Create an API client for servers built with the quarry package.
 *
 * @example
 * ```ts
 * const client = createClient({
 *   baseURL: "https://api.example.com",
 *   headers: { Authorization: `Bearer ${token}` },
 *   validateBeforeSend: true,
 * });
 * const products = client.resource<Product>("products");
 * const page = await products.list({ filter: { status: "active" }, pageSize: 25 });
 * ```
 */
export function createClient(cfg: ClientConfig): Client {
  const fetchFn = cfg.fetch ?? globalThis.fetch;
  const schemaPrefix = trimSlashes(cfg.schemaPrefix ?? "");
  const validate = cfg.validateBeforeSend ?? false;
  const timeoutMs = cfg.timeout ?? 30_000;
  const maxURLLength = cfg.maxURLLength;
  const schemaMaxAge = cfg.schemaMaxAge ?? DEFAULT_SCHEMA_MAX_AGE_MS;
  // AbortSignal.timeout throws on each request for a delay outside this
  // range, and fires at once for 0: refuse both here, once.
  if (!(Number.isSafeInteger(timeoutMs) && timeoutMs > 0 && timeoutMs <= MAX_TIMEOUT_MS)) {
    throw new RangeError(`timeout must be a positive integer of milliseconds up to ${String(MAX_TIMEOUT_MS)}, got ${String(timeoutMs)}`);
  }
  // NaN or Infinity would silently keep every list a GET, and zero or less
  // silently send every list as a POST.
  if (maxURLLength !== undefined && !(Number.isSafeInteger(maxURLLength) && maxURLLength > 0)) {
    throw new RangeError(`maxURLLength must be a positive integer, got ${String(maxURLLength)}`);
  }
  // NaN or a negative age would silently fetch on every use, which 0 asks
  // for on purpose.
  if (!(schemaMaxAge === Infinity || (Number.isSafeInteger(schemaMaxAge) && schemaMaxAge >= 0))) {
    throw new RangeError(`schemaMaxAge must be a non-negative integer of milliseconds or Infinity, got ${String(schemaMaxAge)}`);
  }

  // Headers' set is case-insensitive, so a caller's content-type replaces
  // the default rather than joining it. Content-Type goes only with a body:
  // on a bodiless GET it would make a cross-origin list a preflighted one.
  function requestHeaders(hasBody: boolean, extra?: Record<string, string>): Headers {
    const headers = new Headers({ Accept: `application/json, ${PROBLEM_MEDIA_TYPE}` });
    if (hasBody) headers.set("Content-Type", "application/json");
    for (const layer of [cfg.headers, extra]) {
      if (!layer) continue;
      for (const [name, value] of Object.entries(layer)) headers.set(name, value);
    }
    return headers;
  }

  // The caller's signal, if any, and the per-request timeout: whichever
  // fires first aborts the fetch.
  function combineSignals(callerSignal?: AbortSignal): AbortSignal {
    const timeoutSignal = AbortSignal.timeout(timeoutMs);
    if (!callerSignal) return timeoutSignal;
    return AbortSignal.any([callerSignal, timeoutSignal]);
  }

  // send is every request the client makes: its headers, its deadline and
  // the configured fetch.
  async function send(method: string, url: string, body: JSONText | undefined, reqOpts?: RequestOptions): Promise<Response> {
    const hasBody = body !== undefined;
    const init: RequestInit = {
      method,
      headers: requestHeaders(hasBody, reqOpts?.headers),
      signal: combineSignals(reqOpts?.signal),
    };
    if (hasBody) {
      init.body = body;
    }
    return fetchFn(url, init);
  }

  async function fetchJSON<R>(method: string, url: string, body: JSONText | undefined, reqOpts: RequestOptions | undefined, shape: Shape): Promise<R> {
    return parseResponse<R>(await send(method, url, body, reqOpts), url, shape);
  }

  // sendRequest is the request methods' call. Its query and body are encoded
  // before anything is sent.
  async function sendRequest<R>(method: string, url: string, opts: SendOptions<unknown, R>, reqOpts?: RequestOptions): Promise<R> {
    const target = opts.query === undefined ? url : `${url}${query(new URLSearchParams(opts.query))}`;
    const body = opts.body === undefined ? undefined : encodeJSON(opts.body, "request body");
    const res = await send(method, target, body, reqOpts);
    if (opts.response === "none") {
      await discardResponse(res);
      // SendOptions takes "none" only for an R that undefined is.
      return undefined as R;
    }
    return parseResponse<R>(res, target);
  }

  function schemaURL(name: string): string {
    return joinURL(cfg.baseURL, schemaPrefix, "schemas", encodeURIComponent(name));
  }

  // Keyed by registry name: a handle's, a relation target's and a listed
  // document's `resource` are the same name. checkedAt is when the server
  // last served the document, on the monotonic clock.
  interface CachedSchema {
    readonly doc: ResourceSchema;
    readonly checkedAt: number;
  }
  const schemaCache = new Map<string, CachedSchema>();
  // A validator per cached document, so a document replaced by another
  // revision takes its validator with it.
  const validators = new WeakMap<ResourceSchema, SchemaValidator>();

  function fresh(entry: CachedSchema): boolean {
    return performance.now() - entry.checkedAt < schemaMaxAge;
  }

  // Each invalidateSchemas call starts an epoch. A fetch caches its
  // document only if no invalidation of its name came after it began, so a
  // fetch already in flight cannot cache what the caller has declared stale.
  let epoch = 0;
  let allInvalidatedAt = 0;
  const invalidatedAt = new Map<string, number>();

  function invalidatedSince(name: string, start: number): boolean {
    return Math.max(allInvalidatedAt, invalidatedAt.get(name) ?? 0) > start;
  }

  // keep caches doc, already version-checked, as name's document, and
  // returns the document its callers get: the cached one when doc has its
  // revision, so the validator built from it is kept.
  function keep(name: string, doc: ResourceSchema, start: number): ResourceSchema {
    const held = schemaCache.get(name)?.doc;
    const kept = held !== undefined && sameRevision(held, doc) ? held : doc;
    if (!invalidatedSince(name, start)) {
      schemaCache.set(name, { doc: kept, checkedAt: performance.now() });
    }
    return kept;
  }

  function validatorFor(doc: ResourceSchema): SchemaValidator {
    let v = validators.get(doc);
    if (!v) {
      v = new SchemaValidator(doc);
      validators.set(doc, v);
    }
    return v;
  }

  // One schema request shared by every concurrent caller for a resource.
  interface SharedSchemaFetch {
    readonly schema: Promise<ResourceSchema>;
    readonly cancel: AbortController;
    waiters: number;
  }
  const schemaInflight = new Map<string, SharedSchemaFetch>();

  // How one validation pass reads the schema cache. A pass that refuses a
  // request against a document it took from the cache runs again with
  // refetch set, against the documents the server serves now: the refusal
  // may be the cached document's age, a field the server's view has gained.
  interface SchemaReads {
    readonly refetch: boolean;
    fromCache: boolean;
    // Set when a schema fetch the pass waited for failed, which ends the
    // pass with that fetch's error.
    fetchFailed: boolean;
  }

  // Concurrent callers share one fetch; only a successful schema is cached,
  // so a failed fetch is retried by the next call. The shared request runs
  // under the client's timeout, never one caller's signal: a caller's abort
  // ends only its own wait, and the request is cancelled once no caller is
  // left waiting.
  //
  // A validation pass past schemaMaxAge reads the cached document and
  // fetches it again in the background (stale-while-revalidate), so the
  // request waits on no schema request; a refresh that fails keeps the
  // stale document (stale-if-error), and the next such read tries again.
  // A request the stale document refuses is still validated against a
  // fetched one (validated). schema() and validator() wait for the fetch.
  async function fetchSchema(name: string, reqOpts?: RequestOptions, reads?: SchemaReads): Promise<ResourceSchema> {
    const cached = schemaCache.get(name);
    if (cached && reads && !reads.refetch) {
      reads.fromCache = true;
      if (!fresh(cached)) refreshSchema(name, reqOpts?.headers);
      return cached.doc;
    }
    if (cached && !reads && fresh(cached)) {
      return cached.doc;
    }
    const signal = reqOpts?.signal;
    signal?.throwIfAborted();
    const shared = schemaInflight.get(name) ?? startSchemaFetch(name, reqOpts?.headers);
    const schema = waitForSchema(name, shared, signal);
    if (!reads) return schema;
    return schema.catch((err: unknown) => {
      reads.fetchFailed = true;
      throw err;
    });
  }

  // refreshSchema fetches name's document in the background, unless a fetch
  // is in flight. The refresh waits as a caller that never leaves, so a
  // caller that joins it and aborts does not cancel it; its failure is
  // handled by startSchemaFetch and reaches only callers that joined it.
  function refreshSchema(name: string, headers: Record<string, string> | undefined): void {
    if (schemaInflight.has(name)) return;
    startSchemaFetch(name, headers).waiters++;
  }

  // The first caller's headers go with the shared request; the schema cache
  // is the client's, not any one caller's.
  function startSchemaFetch(name: string, headers: Record<string, string> | undefined): SharedSchemaFetch {
    const cancel = new AbortController();
    const opts: RequestOptions = { signal: cancel.signal };
    if (headers) opts.headers = headers;
    const start = epoch;
    const fetched = fetchJSON<ResourceSchema>("GET", schemaURL(name), undefined, opts, schemaShape);
    const shared: SharedSchemaFetch = {
      schema: fetched.then((doc) => {
        const schema = checkDocument(doc);
        if (schema.resource !== name) throw new SchemaResourceError(name, schema.resource);
        return keep(name, schema, start);
      }),
      cancel,
      waiters: 0,
    };
    const forget = () => {
      if (schemaInflight.get(name) === shared) schemaInflight.delete(name);
    };
    shared.schema.then(forget, forget);
    schemaInflight.set(name, shared);
    return shared;
  }

  async function waitForSchema(name: string, shared: SharedSchemaFetch, signal: AbortSignal | undefined): Promise<ResourceSchema> {
    shared.waiters++;
    // A caller without a signal never leaves, so the request is never cancelled under it.
    if (!signal) return shared.schema;
    // Whichever happens first decides, as with fetch: a schema that settled
    // before the abort is this caller's even if the abort follows at once.
    const abortedFirst = await new Promise<boolean>((resolve) => {
      const aborted = () => {
        resolve(true);
      };
      const settled = () => {
        signal.removeEventListener("abort", aborted);
        resolve(false);
      };
      signal.addEventListener("abort", aborted, { once: true });
      shared.schema.then(settled, settled);
    });
    if (abortedFirst) {
      shared.waiters--;
      if (shared.waiters === 0) {
        // A later call starts a fresh request rather than joining a cancelled one.
        if (schemaInflight.get(name) === shared) schemaInflight.delete(name);
        shared.cancel.abort(signal.reason);
      }
      signal.throwIfAborted();
    }
    return shared.schema;
  }

  // validated runs check, a validation pass, and once more with every
  // document fetched anew when it refuses the request against a document
  // it took from the cache. The second pass's verdict is the request's.
  // A second pass that cannot fetch a document gives none, and the request
  // is sent: the server validates it whatever the client does, so a right
  // refusal comes back from it, and a stale one does not fail a request
  // because the schema route is down. The caller's abort still ends it.
  async function validated(check: (reads: SchemaReads) => Promise<void>, signal: AbortSignal | undefined): Promise<void> {
    const first: SchemaReads = { refetch: false, fromCache: false, fetchFailed: false };
    try {
      await check(first);
    } catch (err) {
      if (!(err instanceof SchemaValidationError) || !first.fromCache) throw err;
      const second: SchemaReads = { refetch: true, fromCache: false, fetchFailed: false };
      try {
        await check(second);
      } catch (refetchErr) {
        if (refetchErr instanceof SchemaValidationError || !second.fetchFailed || signal?.aborted) throw refetchErr;
      }
    }
  }

  // relatedSchemas fetches the schemas of the relation targets a filter's
  // nested relation filters name, two levels deep as the server allows.
  async function relatedSchemas(v: SchemaValidator, f: Record<string, unknown>, reqOpts: RequestOptions | undefined, reads: SchemaReads): Promise<RelatedSchemas> {
    const known = new Map<string, FilterSchema>();
    const lookup: RelatedSchemas = (name) => known.get(name);
    for (let level = 0; level < 2; level++) {
      const missing = v.relatedTargets(f, lookup).filter((name) => !known.has(name));
      if (missing.length === 0) break;
      const schemas = await Promise.all(missing.map((name) => fetchSchema(name, reqOpts, reads)));
      missing.forEach((name, i) => {
        const fs = schemas[i]?.filter;
        if (fs) known.set(name, fs);
      });
    }
    return lookup;
  }

  // validateRequest checks a list's or a facet request's members against
  // name's schema, related schemas included, as the server would.
  async function validateRequest<T>(name: string, opts: ListOptions<T>, filter: Encoded<Record<string, unknown>> | undefined, reqOpts: RequestOptions | undefined, reads: SchemaReads): Promise<void> {
    const v = validatorFor(await fetchSchema(name, reqOpts, reads));
    if (filter) {
      v.validateFilter(filter.value, await relatedSchemas(v, filter.value, reqOpts, reads));
    }
    const sort = opts.sort === undefined ? "" : encodeSort(opts.sort);
    if (sort) {
      v.validateSort(sort);
    }
    if (opts.include) {
      v.validateInclude(opts.include);
    }
    if (opts.facets) {
      v.validateFacets(opts.facets);
    }
    if (opts.fields) {
      v.validateFields(opts.fields);
    }
    const masks = expandMasks(opts);
    if (opts.expand || masks.length > 0) {
      v.validateExpand(opts.expand ?? [], masks.map(([relation]) => relation), opts.pageSize ?? 0);
      // A mask names the target's response fields, in the target's schema.
      await Promise.all(masks.map(async ([relation, fields]) => {
        const target = v.relationTarget(relation);
        if (target !== undefined) {
          validatorFor(await fetchSchema(target, reqOpts)).validateExpandFields(relation, fields);
        }
      }));
    }
    if (opts.search !== undefined && trimSpace(opts.search) !== "" && !v.isSearchEnabled()) {
      throw new SchemaValidationError("search", "E2067", "this resource has no search fields");
    }
  }

  return {
    resource<T, K extends ResourceKey = KeyValue, C = T>(path: string, resourceOpts: ResourceOptions = {}): Resource<T, K, C> {
      const collection = trimSlashes(path);
      if (collection === "") {
        throw new RangeError(`resource path must name a collection, got ${JSON.stringify(path)}`);
      }
      // A registry name is one segment (Go: a table), so a nested path's
      // last segment is its default.
      const name = resourceOpts.schema ?? collection.slice(collection.lastIndexOf("/") + 1);
      if (name === "" || name.includes("/")) {
        throw new RangeError(`resource schema name must be one non-empty segment, got ${JSON.stringify(name)}`);
      }
      const collectionURL = joinURL(cfg.baseURL, collection);
      // A list's body form, POST {collection}/query: POST {collection} is
      // the create route.
      const queryURL = joinURL(collectionURL, "query");

      // The operations close over the handle rather than reading `this`, so
      // a destructured method, or one passed as a callback, makes the calls
      // the handle does.
      async function schema(reqOpts?: RequestOptions): Promise<ResourceSchema> {
        return fetchSchema(name, reqOpts);
      }

      // The validator of the document the cache holds now, so one that
      // another revision replaced is never read again.
      async function validator(reqOpts?: RequestOptions): Promise<SchemaValidator> {
        return validatorFor(await fetchSchema(name, reqOpts));
      }

      // Each operation encodes its payloads before validating, so a value
      // JSON cannot carry is refused alike with validation on or off, and
      // before the schema is fetched; validation reads the encoded JSON.
      // The answer comes with the URL it answered, which listAll names when
      // the server's cursors would page forever.
      async function listPage(opts: ListOptions<C>, reqOpts: ListRequestOptions | undefined): Promise<{ page: ListResult<T>; url: string }> {
        checkRows(opts);
        const filter = encodeFilter(opts.filter);
        if (validate) {
          await validated((reads) => validateRequest(name, opts, filter, reqOpts, reads), reqOpts?.signal);
        }
        const r = listRequest(opts, filter, reqOpts);
        return { page: await fetchJSON<ListResult<T>>(r.method, r.url, r.body, reqOpts, pageShape), url: r.url };
      }

      // listRequest is the request that lists opts: a GET of the collection,
      // or a POST of its body to {collection}/query when reqOpts asks for
      // one or the GET's URL is past maxURLLength.
      function listRequest(opts: ListOptions<C>, filter: Encoded<unknown> | undefined, reqOpts: ListRequestOptions | undefined): { method: "GET" | "POST"; url: string; body: JSONText | undefined } {
        const target = `${collectionURL}${buildListQuery(opts, filter)}`;
        const tooLong = maxURLLength !== undefined && target.length > maxURLLength;
        const method = reqOpts?.method ?? (tooLong ? "POST" : "GET");
        if (method === "POST") {
          return { method, url: queryURL, body: encodeJSON(buildListBody(opts, filter), "list body") };
        }
        return { method, url: target, body: undefined };
      }

      async function list(opts: ListOptions<C> = {}, reqOpts?: ListRequestOptions): Promise<ListResult<T>> {
        return (await listPage(opts, reqOpts)).page;
      }

      // A page that says there is a next page names its cursor, and never
      // the one it was asked with: either would end the walk early or page
      // forever, so it is the server's ResponseError.
      async function* listAll(opts: Omit<ListOptions<C>, "cursor"> = {}, reqOpts?: ListRequestOptions): AsyncIterableIterator<ListResult<T>> {
        let cursor: string | undefined;
        for (;;) {
          const { page, url } = await listPage(cursor === undefined ? opts : { ...opts, cursor }, reqOpts);
          yield page;
          if (!page.page_info.has_next_page) return;
          const next = page.page_info.end_cursor;
          if (!next) {
            throw new ResponseError(200, url, "page_info.has_next_page is true without an end_cursor to fetch it with");
          }
          if (next === cursor) {
            throw new ResponseError(200, url, "page_info.end_cursor repeats the cursor the request sent, so the next page would be this one");
          }
          cursor = next;
        }
      }

      async function patch(key: K, input: PatchInput<T>, reqOpts?: RequestOptions): Promise<PatchResult<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        const body = encode(input, "patch");
        if (validate) {
          await validated(async (reads) => {
            const v = validatorFor(await fetchSchema(name, reqOpts, reads));
            checkKeyArity(name, v.keyColumns(), values.length);
            v.validatePatch(body.value as Record<string, unknown>);
          }, reqOpts?.signal);
        }
        return fetchJSON<PatchResult<T>>("PATCH", `${collectionURL}/${item}`, body.text, reqOpts, patchShape);
      }

      async function patchMany(ids: readonly Extract<K, KeyValue>[], input: PatchInput<T>, reqOpts?: RequestOptions): Promise<PatchResult<T>> {
        if (ids.length === 0) {
          throw new RangeError("patchMany needs at least one id: PATCH without one targets no row");
        }
        // The type admits no tuple here; an untyped caller's still has no id[] form.
        if (ids.some((id) => Array.isArray(id))) {
          throw new RangeError("patchMany names each row by one id[] value, which cannot hold a key of several columns; patch each such row with patch(key)");
        }
        const params = new URLSearchParams();
        for (const id of ids) params.append("id[]", keyText(id));
        const body = encode(input, "patch");
        if (validate) {
          await validated(async (reads) => {
            const v = validatorFor(await fetchSchema(name, reqOpts, reads));
            const columns = v.keyColumns();
            if (columns.length > 1) {
              throw new RangeError(`patchMany cannot address ${name}: its key is (${columns.join(", ")}) and id[] holds one value per row; patch each row with patch(key)`);
            }
            v.validatePatch(body.value as Record<string, unknown>);
          }, reqOpts?.signal);
        }
        return fetchJSON<PatchResult<T>>("PATCH", `${collectionURL}${query(params)}`, body.text, reqOpts, patchShape);
      }

      async function facets(fields: FacetableField<C>[], opts: FacetOptions<C> = {}, reqOpts?: RequestOptions): Promise<FacetResult> {
        const filter = encodeFilter(opts.filter);
        const listOpts: ListOptions<C> = { facets: fields, noRows: true };
        if (opts.search !== undefined) listOpts.search = opts.search;
        if (validate) {
          await validated((reads) => validateRequest(name, listOpts, filter, reqOpts, reads), reqOpts?.signal);
        }
        if (opts.includeDeleted) listOpts.includeDeleted = true;
        const r = listRequest(listOpts, filter, reqOpts);
        const page = await fetchJSON<{ facets: FacetResult }>(r.method, r.url, r.body, reqOpts, facetsShape);
        return page.facets;
      }

      // Not a quarry operation, so it never reads the schema: validation on
      // or off, it sends the same request.
      async function request<R = unknown, B = unknown>(method: string, opts: ResourceSendOptions<K, B, R> = {}, reqOpts?: RequestOptions): Promise<R> {
        const item = opts.key === undefined ? "" : itemPath(keyValues(opts.key));
        return sendRequest(method, joinURL(collectionURL, item, opts.path ?? ""), opts, reqOpts);
      }

      return { list, listAll, patch, patchMany, facets, schema, validator, request };
    },

    // Every document is checked before any is cached, so a listing the
    // client refuses changes no cached document.
    async schemas(reqOpts?: RequestOptions): Promise<ResourceSchema[]> {
      const start = epoch;
      const resp = await fetchJSON<{ schemas: ResourceSchema[] }>("GET", joinURL(cfg.baseURL, schemaPrefix, "schemas"), undefined, reqOpts, schemaListShape);
      const docs = resp.schemas.map(checkDocument);
      return docs.map((doc) => keep(doc.resource, doc, start));
    },

    invalidateSchemas(name?: string): void {
      epoch++;
      if (name === undefined) {
        allInvalidatedAt = epoch;
        invalidatedAt.clear();
        schemaCache.clear();
        schemaInflight.clear();
        return;
      }
      invalidatedAt.set(name, epoch);
      schemaCache.delete(name);
      schemaInflight.delete(name);
    },

    async request<R = unknown, B = unknown>(method: string, path: string, opts: SendOptions<B, R> = {}, reqOpts?: RequestOptions): Promise<R> {
      return sendRequest(method, joinURL(cfg.baseURL, path), opts, reqOpts);
    },
  };
}
