/**
 * API client for servers built with the quarry package.
 * Provides typed list, filter, sort, facet, search, and patch operations
 * with optional client-side schema validation, and a typed request method
 * for the routes a server serves beside quarry's.
 * @module
 */

import { Code } from "./core/codes.js";
import { ApiError, type Payload, ResponseError, ResponseTooLargeError, SchemaResourceError, SchemaValidationError, SchemaVersionError } from "./core/errors.js";
import { encodeJSON, type JSONText } from "./core/json.js";
import { hasProblemMembers, isProblemMediaType, isRecord, PROBLEM_MEDIA_TYPE, type Problem, readProblem } from "./core/problem.js";
import type { CreateRequestOptions, ErrorBody, KeyValue, ListRequestOptions, RequestOptions, ResourceKey, ResourceSendOptions, SendOptions, WriteRequestOptions } from "./core/types.js";
import { trimSpace, wireNames } from "./core/wire.js";
import type { CreateInput, FacetableField, ReplaceInput } from "./filter/capabilities.js";
import type { FacetOptions, FacetResult, FilterSchema, ListOptions, ListResult, SortField } from "./filter/types.js";
import type { RelatedSchemas } from "./filter/validate.js";
import type { PatchInput, PatchResult } from "./patch/types.js";
import type { CreateResult, DeleteResult, GetOptions, Row } from "./rows.js";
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
// sendsNames reports whether either transport sends names: whether they
// join to any text (wireNames).
function sendsNames(names: readonly string[] | undefined): names is readonly string[] {
  return names !== undefined && wireNames(names).length > 0;
}

// checkRows throws the server's refusal of a list for no rows before
// anything is sent (Go quarry's checkNoRows, client.ListParams): beside a
// member that shapes rows, the first in the server's order, then one
// asking for neither facets nor a total. It needs no schema, so it holds
// whatever validateBeforeSend; testdata/no_rows_conformance.json holds it
// to the server's verdict.
function checkRows<T>(opts: ListOptions<T>): void {
  if (!opts.noRows) return;
  const sort = opts.sort === undefined ? "" : encodeSort(opts.sort);
  const shaping: [string, boolean][] = [
    ["page_size", Boolean(opts.pageSize)],
    ["cursor", Boolean(opts.cursor)],
    ["sort", sort !== ""],
    ["include", sendsNames(opts.include)],
    ["fields", sendsNames(opts.fields)],
    ["expand", sendsNames(opts.expand) || expandMasks(opts).length > 0],
  ];
  for (const [param, named] of shaping) {
    if (named) {
      throw new SchemaValidationError(param, Code.InvalidListParam, `page_size=0 asks for no rows, and ${param} shapes rows`);
    }
  }
  if (!sendsNames(opts.facets) && !opts.includeTotal) {
    throw new SchemaValidationError("page_size", Code.InvalidListParam, "page_size=0 asks for no rows, and needs facets or include_total to answer anything");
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
    params.set("include_total", opts.includeTotal);
  }
  if (opts.includeDeleted) {
    params.set("include_deleted", "true");
  }
  if (opts.search) {
    params.set("search", opts.search);
  }
  if (sendsNames(opts.facets)) {
    params.set("facets", opts.facets.join(","));
  }
  for (const [param, names] of projectionParams(opts)) {
    params.set(param, names.join(","));
  }
  return query(params);
}

// The projection a list or a get names of its rows: the relations it
// includes, its field mask, the relations it expands and their masks.
interface Projection {
  readonly include?: readonly string[] | undefined;
  readonly fields?: readonly string[] | undefined;
  readonly expand?: readonly string[] | undefined;
  readonly expandFields?: Readonly<Record<string, readonly string[] | undefined>> | undefined;
}

// projectionParams are p's parameters (Go filter.ParamInclude, ParamFields,
// ParamExpand and ExpandFieldsParam), each with the names it lists: those
// either transport sends (sendsNames), so the server applies its defaults
// to the others.
function projectionParams(p: Projection): [string, readonly string[]][] {
  const params: [string, readonly string[]][] = [];
  if (sendsNames(p.include)) {
    params.push(["include", p.include]);
  }
  if (sendsNames(p.fields)) {
    params.push(["fields", p.fields]);
  }
  if (sendsNames(p.expand)) {
    params.push(["expand", p.expand]);
  }
  for (const [relation, fields] of expandMasks(p)) {
    params.push([expandFieldsParam(relation), fields]);
  }
  return params;
}

// A get's query: its projection's parameters (Go client.GetParams).
function buildGetQuery(p: Projection): string {
  const params = new URLSearchParams();
  for (const [param, names] of projectionParams(p)) {
    params.set(param, names.join(","));
  }
  return query(params);
}

// expandFieldsParam is the parameter naming the field mask of an expanded
// relation's rows (Go filter.ExpandFieldsParam).
function expandFieldsParam(relation: string): string {
  return `fields[${relation}]`;
}

// expandMasks are the expanded relations' masks a request sends: those
// either transport sends (sendsNames), as for the other name lists.
function expandMasks(p: Projection): [string, readonly string[]][] {
  // The names by relation, as the wire carries them whatever X types them by.
  const masks: Readonly<Record<string, readonly string[] | undefined>> = p.expandFields ?? {};
  const sent: [string, readonly string[]][] = [];
  for (const [relation, fields] of Object.entries(masks)) {
    if (sendsNames(fields)) sent.push([relation, fields]);
  }
  return sent;
}

// The same request as one JSON document, the body of a POST or a QUERY, which
// the server reads with Resource.ParseListBody: the query parameters as members, the filter as a
// document and the name lists as arrays of the names the query lists
// (wireNames); zero members are left out, and noRows is page_size 0.
function buildListBody<T>(opts: ListOptions<T>, filter: Encoded<unknown> | undefined): Record<string, unknown> {
  const body: Record<string, unknown> = {};
  if (filter) body["filter"] = filter.value;
  const sort = opts.sort === undefined ? "" : encodeSort(opts.sort);
  if (sort) body["sort"] = sort;
  if (opts.cursor) body["cursor"] = opts.cursor;
  if (opts.pageSize) body["page_size"] = opts.pageSize;
  if (opts.noRows) body["page_size"] = 0;
  if (opts.includeTotal) body["include_total"] = opts.includeTotal;
  if (opts.includeDeleted) body["include_deleted"] = true;
  if (opts.search) body["search"] = opts.search;
  if (sendsNames(opts.facets)) body["facets"] = wireNames(opts.facets);
  for (const [param, names] of projectionParams(opts)) body[param] = wireNames(names);
  return body;
}

// trimSlashes is a URL path segment, or several, without the slashes that
// would double or end it.
function trimSlashes(s: string): string {
  return s.replace(/^\/+|\/+$/g, "");
}

// A "%" that is not the start of an escaped byte, which percent-decoding
// refuses.
const MALFORMED_ESCAPE = /%(?![0-9a-fA-F]{2})/;

// controlCharacter is the first ASCII control character in s, which URL
// parsing strips or refuses, or undefined.
function controlCharacter(s: string): string | undefined {
  for (const c of s) {
    const code = c.charCodeAt(0);
    if (code < 0x20 || code === 0x7f) return c;
  }
  return undefined;
}

// isDotSegment reports whether URL parsing resolves segment as "." or "..":
// either spelt with dots or with their escape, %2e, in any case.
function isDotSegment(segment: string): boolean {
  const dots = segment.replace(/%2e/gi, ".");
  return dots === "." || dots === "..";
}

// pathBelow is p, a path below a URL the client builds (named by what in
// its refusals), as escaped path text without the slashes at either end,
// as Go quarryclient's pathBelow takes one. A query or fragment would
// change the URL's structure, and a "." or ".." segment, escaped or not,
// which URL parsing resolves, its target: "items/../admin" is "/admin". A
// control character and a "%" that escapes no byte are refused rather than
// left to the URL parser.
function pathBelow(p: string, what: string): string {
  const trimmed = trimSlashes(p);
  if (trimmed === "") return "";
  const refuse = (reason: string) => new RangeError(`${what} ${JSON.stringify(p)} ${reason}`);
  if (trimmed.includes("?") || trimmed.includes("#")) {
    throw refuse("holds a query or fragment; send parameters in query");
  }
  const control = controlCharacter(trimmed);
  if (control !== undefined) {
    throw refuse(`holds the control character ${JSON.stringify(control)}; escape it`);
  }
  for (const segment of trimmed.split("/")) {
    if (segment === "") {
      throw refuse("has an empty segment");
    }
    if (isDotSegment(segment)) {
      throw refuse(`has the segment ${JSON.stringify(segment)}, which URL parsing resolves to another path`);
    }
    if (MALFORMED_ESCAPE.test(segment)) {
      throw refuse(`has the segment ${JSON.stringify(segment)}, whose "%" escapes no byte`);
    }
  }
  return trimmed;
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

// readText is res's body decoded as UTF-8, as Response.text() decodes it,
// read up to limit bytes, or undefined past them: the rest is cancelled, so
// a body larger than the client reads holds neither memory nor the
// connection (Go httpx.ReadAtMost).
async function readText(res: Response, limit: number): Promise<string | undefined> {
  if (res.body === null) return "";
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let read = 0;
  let text = "";
  for (;;) {
    const chunk = await reader.read();
    if (chunk.done) break;
    read += chunk.value.byteLength;
    if (read > limit) {
      await reader.cancel().catch(() => undefined);
      return undefined;
    }
    text += decoder.decode(chunk.value, { stream: true });
  }
  return text + decoder.decode();
}

// A body in quarry's shape keeps its own code, message and details, and is
// also read as a problem when it is one. A body in neither shape (a proxy's
// HTML error page, an empty body, unrelated JSON) keeps only the status, as
// does one past limit, which is the error's cause.
async function readApiError(res: Response, url: string, limit: number): Promise<ApiError> {
  const statusMessage = res.statusText || `HTTP ${String(res.status)}`;
  const text = await readText(res, limit);
  if (text === undefined) {
    const cause = new ResponseTooLargeError(res.status, url, limit);
    return new ApiError(res.status, { code: "", message: statusMessage }, undefined, { cause });
  }
  let doc: unknown;
  try {
    doc = JSON.parse(text);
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

const createShape: Shape = (doc) =>
  isRecord(doc) && Array.isArray(doc["created"]) ? undefined : "the create answer has no created array";

// The answer of a create that names a conflict target: created, updated
// and existing arrays, and an indexes object of an array each.
const upsertShape: Shape = (doc) => {
  const parts = ["created", "updated", "existing"];
  if (!isRecord(doc) || !parts.every((part) => Array.isArray(doc[part]))) return "the create answer has no created, updated and existing arrays";
  const indexes = doc["indexes"];
  if (!isRecord(indexes) || !parts.every((part) => Array.isArray(indexes[part]))) return "the create answer has no indexes of its rows";
  return undefined;
};

// conflictQuery is the query string a create's conflict handling sends,
// "" for none; an empty target or another action is a RangeError.
function conflictQuery(reqOpts: CreateRequestOptions | undefined): string {
  const conflict = reqOpts?.onConflict;
  if (conflict === undefined) return "";
  // A caller in plain JavaScript can send any action; the type is no check.
  const action: string = conflict.action;
  if (conflict.target === "" || (action !== "merge" && action !== "skip")) {
    throw new RangeError("onConflict names a target and an action, merge or skip");
  }
  const query = new URLSearchParams([["on_conflict", conflict.target], ["resolution", conflict.action]]);
  return `?${query.toString()}`;
}

const deleteShape: Shape = (doc) =>
  isRecord(doc) && Array.isArray(doc["deleted"]) ? undefined : "the delete answer has no deleted array";

// A get's row: an object, whose projection members, when present, have
// the forms readRow splits off.
const rowShape: Shape = (doc) => {
  if (!isRecord(doc)) return "the row is not a JSON object";
  const relations = doc["_relations"];
  if (relations !== undefined && !isRecord(relations)) return "the row's _relations is not an object";
  const truncated = doc["_truncated"];
  if (truncated !== undefined && !Array.isArray(truncated)) return "the row's _truncated is not an array";
  const expanded = doc["_expanded"];
  if (expanded !== undefined && !isRecord(expanded)) return "the row's _expanded is not an object";
  return undefined;
};

// An answer's body, as its shape admits it, and its header.
interface Answer<B> {
  body: B;
  headers: Headers;
}

// headerField is an answer's header field, or undefined when it has none.
function headerField(headers: Headers, name: string): string | undefined {
  const value = headers.get(name);
  return value === null || value === "" ? undefined : value;
}

// tagged is answer, a write's, with the ETag its header carries; the
// body never carries one.
function tagged<A extends { etag?: string }>(answer: A, headers: Headers): A {
  const etag = headerField(headers, "ETag");
  if (etag !== undefined) answer.etag = etag;
  return answer;
}

// created is a create's answer with the ETag and Location its header
// carries.
function created<T>(answer: CreateResult<T>, headers: Headers): CreateResult<T> {
  const location = headerField(headers, "Location");
  if (location !== undefined) answer.location = location;
  return tagged(answer, headers);
}

// readRow splits a get's answer into the row's members and what the
// request projects of it, with the answer's ETag. The members keep the
// order the server sent them in.
function readRow<T>(doc: Record<string, unknown>, headers: Headers): Row<T> {
  const { _relations: relations, _truncated: truncated, _expanded: expanded, ...item } = doc;
  const row: Row<T> = { item: item as T };
  if (relations !== undefined) row._relations = relations as Record<string, string[]>;
  if (truncated !== undefined) row._truncated = truncated as string[];
  if (expanded !== undefined) row._expanded = expanded as Record<string, Record<string, Record<string, unknown>>>;
  return tagged(row, headers);
}

// preconditioned is reqOpts as a write of one row sends them: with the
// If-Match field ifMatch names, each tag as the server sent it, never
// parsed or quoted again. It throws before anything is sent for a tag
// that names no state, or a precondition named twice.
function preconditioned(reqOpts: WriteRequestOptions | undefined): RequestOptions | undefined {
  const ifMatch = reqOpts?.ifMatch;
  if (reqOpts === undefined || ifMatch === undefined) {
    return reqOpts;
  }
  const tags: readonly string[] = typeof ifMatch === "string" ? [ifMatch] : ifMatch;
  if (tags.length === 0 || tags.includes("")) {
    throw new RangeError("ifMatch names the ETags a get or a write of the row answered: an empty tag, or none, names no state the row could be in");
  }
  const headers: Record<string, string> = { ...reqOpts.headers };
  if (Object.keys(headers).some((header) => header.toLowerCase() === "if-match")) {
    throw new RangeError("ifMatch and an If-Match header both name the row's state; give one");
  }
  headers["If-Match"] = tags.join(", ");
  const sent: RequestOptions = { headers };
  if (reqOpts.signal) sent.signal = reqOpts.signal;
  return sent;
}

// batchQuery is the id[] query a batch write names its rows by, each the
// one value of a key of one column. method names the write in its
// refusals.
function batchQuery(method: string, ids: readonly KeyValue[]): string {
  if (ids.length === 0) {
    throw new RangeError(`${method} needs at least one id: a batch without one targets no row`);
  }
  // The type admits no tuple here; an untyped caller's still has no id[] form.
  if (ids.some((id) => Array.isArray(id))) {
    throw new RangeError(`${method} names each row by one id[] value, which cannot hold a key of several columns; write each such row by its key`);
  }
  const params = new URLSearchParams();
  for (const id of ids) params.append("id[]", keyText(id));
  return query(params);
}

// checkBatchKey refuses a batch write, method, of a resource whose key has
// several columns, which id[] cannot name.
function checkBatchKey(method: string, resource: string, columns: readonly string[]): void {
  if (columns.length > 1) {
    throw new RangeError(`${method} cannot address ${resource}: its key is (${columns.join(", ")}) and id[] holds one value per row; write each row by its key`);
  }
}

// A list for no rows that asked for facets: a page beside its facets.
const facetsShape: Shape = (doc) => pageShape(doc) ?? (isRecord(doc) && isRecord(doc["facets"]) ? undefined : "the page has no facets object");

const schemaShape: Shape = (doc) =>
  isRecord(doc) && typeof doc["resource"] === "string" ? undefined : "the schema document is not an object naming its resource";

const schemaListShape: Shape = (doc) =>
  isRecord(doc) && Array.isArray(doc["schemas"]) && doc["schemas"].every((s) => schemaShape(s) === undefined)
    ? undefined
    : "the schema list has no schemas array of schema documents";

// A 2xx is read as text once, up to limit bytes, so a body that is past
// them, empty, not JSON or not of the answer's shape is a ResponseError
// carrying the status, never a bare SyntaxError or a TypeError where a
// caller reads a member.
async function parseResponse<R>(res: Response, url: string, limit: number, shape?: Shape): Promise<R> {
  if (!res.ok) {
    throw await readApiError(res, url, limit);
  }
  const text = await readText(res, limit);
  if (text === undefined) {
    throw new ResponseTooLargeError(res.status, url, limit);
  }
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
async function discardResponse(res: Response, url: string, limit: number): Promise<void> {
  if (!res.ok) {
    throw await readApiError(res, url, limit);
  }
  await res.body?.cancel().catch(() => undefined);
}

const MAX_TIMEOUT_MS = 2 ** 32 - 1;

const LIST_BODY_METHODS: ReadonlySet<string> = new Set(["POST", "QUERY"]);

// checkListMethod throws for a method no list is sent by. Methods are
// case-sensitive, and another one to the collection could write.
function checkListMethod(method: string | undefined): void {
  if (method === undefined || method === "GET" || LIST_BODY_METHODS.has(method)) return;
  throw new RangeError(`a list's method must be "GET", "POST" or "QUERY", got ${JSON.stringify(method)}`);
}

const DEFAULT_SCHEMA_MAX_AGE_MS = 60_000;

// Go quarryclient's max_response_bytes default (httpx.DefaultMaxResponseBytes).
const DEFAULT_MAX_RESPONSE_BYTES = 10 * 1024 * 1024;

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
   *  slashes are ignored; a prefix {@link Client.request} would refuse as a
   *  path throws a `RangeError` from `createClient`. */
  schemaPrefix?: string;
  /** Validate filters, sorts, and patches against the server schema before sending. */
  validateBeforeSend?: boolean;
  /** Per-request timeout in milliseconds: a positive integer up to
   *  2^32 - 1. Defaults to 30000. The deadline is enforced with
   *  `AbortSignal.timeout()` and combined with any caller-provided signal,
   *  so whichever fires first wins. */
  timeout?: number;
  /** Opts `list`, `listAll` and `facets` into a body transport: the longest
   *  list URL sent as a GET, in characters, past which the same request is
   *  sent as a JSON body by {@link ClientConfig.listBodyMethod}. Proxies and
   *  load balancers in front of a server cap URL length (8 KB is common)
   *  below what a filter may hold. Unset, every list is a GET unless a call
   *  passes a `method`. `patchMany` always sends in the URL. Must be a
   *  positive integer. */
  maxURLLength?: number;
  /** The method of a list past {@link ClientConfig.maxURLLength}: `"POST"`,
   *  the default, to `{collection}/query`, or `"QUERY"` (RFC 10008) to the
   *  collection itself. quarry's routes serve both (Go `exchange.Routes`);
   *  a server of its own routes them with `Resource.ParseListPost`. A
   *  browser sends a QUERY to another origin only when the server's CORS
   *  preflight answer allows the method, and a proxy on the way may refuse
   *  it: the call fails with that answer, and is not sent again as a POST.
   *  Without `maxURLLength` it has no effect. */
  listBodyMethod?: "POST" | "QUERY";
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
  /** The most bytes of a response body the client reads, a positive
   *  integer; defaults to 10485760 (10 MiB), as Go quarryclient's
   *  `max_response_bytes`. A 2xx body past it is a
   *  {@link ResponseTooLargeError}; a refused request's is read as no body,
   *  the {@link ApiError} carrying its status and that error as its
   *  `cause`. The client reads no more of such a body and cancels it. */
  maxResponseBytes?: number;
}

// ---------------------------------------------------------------------------
// Resource handle
// ---------------------------------------------------------------------------

/**
 * A typed handle to a single REST resource collection, with a method per
 * route quarry serves for it (Go `exchange.Routes`): list (with filter,
 * sort, facets, search, includes, pagination) and facets; get, create,
 * replace, patch, delete and restore of a row, and the batch create, patch
 * and delete; schema discovery, client-side validation, and a request
 * method for the resource's other routes.
 *
 * `K` is the type of a row's key: one value by default, a tuple of a value
 * per key column, in key order, for a key of several (`[string, string]`
 * for the schema `key` `["warehouse_id", "sku"]`), so a key of another
 * arity does not compile.
 *
 * `C` describes what a request may name and a body write: the row type
 * `T` by default, which takes any member with any operator, creates any
 * part of a row and replaces it with a whole `T`, or a declaration of the
 * resource's capabilities (`ResourceCapabilities`, as a generated SDK emits
 * it from the schema document), which takes the declared fields with their
 * operators, the sortable fields, the includable relations, the facetable
 * fields and the maskable fields alone, and types a create and a replace
 * body by its `create` and `replace` sections ({@link CreateInput},
 * {@link ReplaceInput}). `T` types the rows and patches either way.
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
   * selects a body transport, a POST or a QUERY. Each answers the same
   * page, and a cursor from one continues on another.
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
   * Read the row `key` names (`GET {collection}/{value}/…`), with what
   * `opts` projects of it: its includes, field mask and expansions, as a
   * list's of its items. The key is a path segment per value, escaped and
   * refused as {@link Resource.patch} does it. Under `validateBeforeSend`
   * the projection is validated as a list's of one row. A row the scope
   * does not reach is an {@link ApiError} of 404 (E2101).
   */
  get(this: void, key: K, opts?: GetOptions<C>, reqOpts?: RequestOptions): Promise<Row<T>>;

  /**
   * Create one row from `body` (`POST {collection}`): each member it
   * leaves out takes its default, or NULL. An array throws `RangeError`
   * before sending: a batch is {@link Resource.createMany}'s. Under
   * `validateBeforeSend` the body is validated against the schema
   * document's `create` section ({@link SchemaValidator.validateCreate}),
   * and `onConflict` against its `unique` and `operations`
   * ({@link SchemaValidator.validateConflict}). The answer carries the row
   * as created, with its ETag and Location; under `onConflict` a row that
   * conflicts is answered in `updated` or `existing`, with its ETag and no
   * Location.
   */
  create(this: void, body: CreateInput<C, T>, reqOpts?: CreateRequestOptions): Promise<CreateResult<T>>;

  /**
   * Create a row from each of `bodies` in one request (`POST {collection}`
   * of an array), all or none. A batch of no rows throws `RangeError`
   * before sending; under `validateBeforeSend` each row is validated as
   * {@link Resource.create} validates it, and the batch held to the
   * document's `write.max_rows` ({@link SchemaValidator.validateCreateMany}),
   * a refusal naming its row by `index`, and `onConflict` as
   * {@link Resource.create} holds it. Two rows of one value of the
   * conflict target are refused by the server (E2097).
   */
  createMany(this: void, bodies: readonly CreateInput<C, T>[], reqOpts?: CreateRequestOptions): Promise<CreateResult<T>>;

  /**
   * Replace the row `key` names with `row`, written whole
   * (`PUT {collection}/{value}/…`): each member the replace writes takes
   * its value, and one `row` leaves out its default, or NULL. Send the row
   * as a get read it, changed: a member the replace does not write (the
   * key, a create-only, server or read-only field) is compared with the
   * stored value (409, E2092 for another), and a row read under a field
   * mask would reset what it leaves out. Under `validateBeforeSend` the
   * body is validated against the document's `replace` section
   * ({@link SchemaValidator.validateReplace}). `reqOpts.ifMatch` holds the
   * write to the row's state a get answered.
   */
  replace(this: void, key: K, row: ReplaceInput<C, T>, reqOpts?: WriteRequestOptions): Promise<PatchResult<T>>;

  /**
   * Partially update the row `key` names with a JSON Merge Patch (RFC
   * 7396): set a field to replace it (objects merge), set it to null to
   * remove it. The request is `PATCH {collection}/{value}/…`, a path segment
   * per key value in key order, each escaped on its own
   * (`encodeURIComponent`), so `["w1", "a/b"]` is `/w1/a%2Fb`. A key of no
   * value, or a value no path segment can carry (`""`, `"."`, `".."`), throws
   * `RangeError` before sending; so does, under `validateBeforeSend`, a key
   * whose number of values is not the schema's number of `key` columns.
   * `reqOpts.ifMatch` holds the patch to the row's state a get answered.
   */
  patch(this: void, key: K, input: PatchInput<T>, reqOpts?: WriteRequestOptions): Promise<PatchResult<T>>;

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
   * Delete the row `key` names (`DELETE {collection}/{value}/…`), the key
   * sent as {@link Resource.patch} sends it. The answer carries the row as
   * it stood. `reqOpts.ifMatch` holds the delete to the row's state a get
   * answered.
   */
  delete(this: void, key: K, reqOpts?: WriteRequestOptions): Promise<DeleteResult<T>>;

  /**
   * Delete several rows (`DELETE ?id[]=…`), each named by the one value of a
   * key of one column, refused as {@link Resource.patchMany} refuses its
   * ids. An id that matches no row is in the answer's `failed`.
   */
  deleteMany(this: void, ids: readonly Extract<K, KeyValue>[], reqOpts?: RequestOptions): Promise<DeleteResult<T>>;

  /**
   * Restore the soft-deleted row `key` names (`POST {collection}/{value}/…/restore`).
   * It takes no precondition: a deleted row is outside every read, so no
   * tag a client holds names its state.
   */
  restore(this: void, key: K, reqOpts?: RequestOptions): Promise<PatchResult<T>>;

  /**
   * Facet counts for facetable fields, optionally under a filter: the list
   * for no rows (`page_size=0`), which the server answers with the facets
   * alone, on the transport {@link Resource.list} would take.
   */
  facets(this: void, fields: FacetableField<C>[], opts?: FacetOptions<C>, reqOpts?: ListRequestOptions): Promise<FacetResult>;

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
   * `opts.path` below it: a route the server serves beside quarry's, or one
   * of quarry's with a header field the methods do not send (a `Prefer`).
   * The key is a path segment per value, escaped and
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
   *  `K` is its rows' key type and `C` the declaration of its
   *  capabilities, the row type unless given ({@link Resource}). An empty
   *  path, or one {@link Client.request} would refuse, throws a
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
   * beside quarry's, any a generated SDK binds. A path with a query or
   * fragment, an empty segment, a `.` or `..` segment spelt with dots or
   * escaped (`%2e`), which URL parsing resolves to another path, a control
   * character or a `%` that escapes no byte throws `RangeError` before
   * sending.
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
  const schemaPrefix = pathBelow(cfg.schemaPrefix ?? "", "schemaPrefix");
  const validate = cfg.validateBeforeSend ?? false;
  const timeoutMs = cfg.timeout ?? 30_000;
  const maxURLLength = cfg.maxURLLength;
  const listBodyMethod = cfg.listBodyMethod ?? "POST";
  const schemaMaxAge = cfg.schemaMaxAge ?? DEFAULT_SCHEMA_MAX_AGE_MS;
  const maxResponseBytes = cfg.maxResponseBytes ?? DEFAULT_MAX_RESPONSE_BYTES;
  // AbortSignal.timeout throws on each request for a delay outside this
  // range, and fires at once for 0: refuse both here, once.
  if (!(Number.isSafeInteger(timeoutMs) && timeoutMs > 0 && timeoutMs <= MAX_TIMEOUT_MS)) {
    throw new RangeError(`timeout must be a positive integer of milliseconds up to ${String(MAX_TIMEOUT_MS)}, got ${String(timeoutMs)}`);
  }
  // NaN or Infinity would silently keep every list a GET, and zero or less
  // silently send every list as a body.
  if (maxURLLength !== undefined && !(Number.isSafeInteger(maxURLLength) && maxURLLength > 0)) {
    throw new RangeError(`maxURLLength must be a positive integer, got ${String(maxURLLength)}`);
  }
  if (!LIST_BODY_METHODS.has(listBodyMethod)) {
    throw new RangeError(`listBodyMethod must be "POST" or "QUERY", got ${JSON.stringify(listBodyMethod)}`);
  }
  // NaN or a negative age would silently fetch on every use, which 0 asks
  // for on purpose.
  if (!(schemaMaxAge === Infinity || (Number.isSafeInteger(schemaMaxAge) && schemaMaxAge >= 0))) {
    throw new RangeError(`schemaMaxAge must be a non-negative integer of milliseconds or Infinity, got ${String(schemaMaxAge)}`);
  }
  // NaN would read no body, and Infinity none bounded.
  if (!(Number.isSafeInteger(maxResponseBytes) && maxResponseBytes > 0)) {
    throw new RangeError(`maxResponseBytes must be a positive integer, got ${String(maxResponseBytes)}`);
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
    return (await fetchAnswer<R>(method, url, body, reqOpts, shape)).body;
  }

  // fetchAnswer is fetchJSON's answer with its header, whose ETag and
  // Location the body does not carry.
  async function fetchAnswer<R>(method: string, url: string, body: JSONText | undefined, reqOpts: RequestOptions | undefined, shape: Shape): Promise<Answer<R>> {
    const res = await send(method, url, body, reqOpts);
    const doc = await parseResponse<R>(res, url, maxResponseBytes, shape);
    return { body: doc, headers: res.headers };
  }

  // sendRequest is the request methods' call. Its query and body are encoded
  // before anything is sent.
  async function sendRequest<R>(method: string, url: string, opts: SendOptions<unknown, R>, reqOpts?: RequestOptions): Promise<R> {
    const target = opts.query === undefined ? url : `${url}${query(new URLSearchParams(opts.query))}`;
    const body = opts.body === undefined ? undefined : encodeJSON(opts.body, "request body");
    const res = await send(method, target, body, reqOpts);
    if (opts.response === "none") {
      await discardResponse(res, target, maxResponseBytes);
      // SendOptions takes "none" only for an R that undefined is.
      return undefined as R;
    }
    return parseResponse<R>(res, target, maxResponseBytes);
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
  // name's schema, related schemas included, in the order quarry's list
  // route parses them (quarry/list.go), so a request with several faults is
  // refused with the server's first: include_total, include_deleted, search,
  // the filter, sort, include, facets, the field mask, the expansions, then
  // whether the resource serves facets at all.
  async function validateRequest<T>(name: string, opts: ListOptions<T>, filter: Encoded<Record<string, unknown>> | undefined, reqOpts: RequestOptions | undefined, reads: SchemaReads): Promise<void> {
    const v = validatorFor(await fetchSchema(name, reqOpts, reads));
    // A document that predates totals or deleted_rows says nothing of that
    // parameter: the server judges it. include_total is checked when it is
    // sent, as listQuery and listBody send it.
    const totals = v.answeredTotals();
    if (opts.includeTotal && totals !== undefined && !totals.includes(opts.includeTotal)) {
      throw new SchemaValidationError("include_total", Code.InvalidListParam, `include_total must be ${totals.join(" or ")} on this resource, got ${JSON.stringify(opts.includeTotal)}`);
    }
    if (opts.includeDeleted === true && v.keepsDeletedRows() === false) {
      throw new SchemaValidationError("include_deleted", Code.InvalidListParam, "this resource has no deleted rows");
    }
    if (opts.search !== undefined && trimSpace(opts.search) !== "" && !v.isSearchEnabled()) {
      throw new SchemaValidationError("search", Code.InvalidListParam, "this resource has no search fields");
    }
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
      v.validateExpand(opts.expand ?? [], masks.map(([relation]) => relation));
      // A mask names the target's response fields, in the target's schema.
      await Promise.all(masks.map(async ([relation, fields]) => {
        const target = v.relationTarget(relation);
        if (target !== undefined) {
          validatorFor(await fetchSchema(target, reqOpts)).validateExpandFields(relation, fields);
        }
      }));
    }
    if (opts.facets) {
      v.validateFacetsServed(opts.facets);
    }
  }

  return {
    resource<T, K extends ResourceKey = KeyValue, C = T>(path: string, resourceOpts: ResourceOptions = {}): Resource<T, K, C> {
      const collection = pathBelow(path, "resource path");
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
        checkListMethod(reqOpts?.method);
        const filter = encodeFilter(opts.filter);
        if (validate) {
          await validated((reads) => validateRequest(name, opts, filter, reqOpts, reads), reqOpts?.signal);
        }
        const r = listRequest(opts, filter, reqOpts);
        return { page: await fetchJSON<ListResult<T>>(r.method, r.url, r.body, reqOpts, pageShape), url: r.url };
      }

      // listRequest is the request that lists opts: a GET of the collection,
      // or its body, by the method reqOpts asks for or, when the GET's URL is
      // past maxURLLength, by listBodyMethod. A POST goes to
      // {collection}/query, as POST {collection} is the create route.
      function listRequest(opts: ListOptions<C>, filter: Encoded<unknown> | undefined, reqOpts: ListRequestOptions | undefined): { method: "GET" | "POST" | "QUERY"; url: string; body: JSONText | undefined } {
        const target = `${collectionURL}${buildListQuery(opts, filter)}`;
        const tooLong = maxURLLength !== undefined && target.length > maxURLLength;
        const method = reqOpts?.method ?? (tooLong ? listBodyMethod : "GET");
        if (method === "GET") {
          return { method, url: target, body: undefined };
        }
        const url = method === "POST" ? queryURL : collectionURL;
        return { method, url, body: encodeJSON(buildListBody(opts, filter), "list body") };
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

      // checkKey refuses, under validateBeforeSend, a key of values whose
      // number is not the schema's key columns', with what else check
      // refuses of the request against the validator.
      async function checkKey(values: readonly KeyValue[], reqOpts: RequestOptions | undefined, check?: (v: SchemaValidator, reads: SchemaReads) => void | Promise<void>): Promise<void> {
        if (!validate) return;
        await validated(async (reads) => {
          const v = validatorFor(await fetchSchema(name, reqOpts, reads));
          checkKeyArity(name, v.keyColumns(), values.length);
          await check?.(v, reads);
        }, reqOpts?.signal);
      }

      // The schema is fetched with reqOpts' own headers, never the write's
      // If-Match, which names the row's state and not the document's.
      async function get(key: K, opts: GetOptions<C> = {}, reqOpts?: RequestOptions): Promise<Row<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        await checkKey(values, reqOpts, (_, reads) => validateRequest(name, opts, undefined, reqOpts, reads));
        const url = `${collectionURL}/${item}${buildGetQuery(opts)}`;
        const answer = await fetchAnswer<Record<string, unknown>>("GET", url, undefined, reqOpts, rowShape);
        return readRow<T>(answer.body, answer.headers);
      }

      async function create(input: CreateInput<C, T>, reqOpts?: CreateRequestOptions): Promise<CreateResult<T>> {
        const body = encode(input, "create body");
        if (Array.isArray(body.value)) {
          throw new RangeError("create sends one row, an object; send a batch with createMany");
        }
        const query = conflictQuery(reqOpts);
        if (validate) {
          await validated(async (reads) => {
            const validator = validatorFor(await fetchSchema(name, reqOpts, reads));
            validator.validateCreate(body.value);
            if (reqOpts?.onConflict !== undefined) validator.validateConflict(reqOpts.onConflict);
          }, reqOpts?.signal);
        }
        const shape = query === "" ? createShape : upsertShape;
        const answer = await fetchAnswer<CreateResult<T>>("POST", collectionURL + query, body.text, reqOpts, shape);
        return created(answer.body, answer.headers);
      }

      async function createMany(inputs: readonly CreateInput<C, T>[], reqOpts?: CreateRequestOptions): Promise<CreateResult<T>> {
        if (inputs.length === 0) {
          throw new RangeError("createMany needs at least one row: a batch of none creates nothing");
        }
        const body = encode(inputs, "create body");
        const query = conflictQuery(reqOpts);
        if (validate) {
          await validated(async (reads) => {
            const validator = validatorFor(await fetchSchema(name, reqOpts, reads));
            validator.validateCreateMany(body.value as unknown[]);
            if (reqOpts?.onConflict !== undefined) validator.validateConflict(reqOpts.onConflict);
          }, reqOpts?.signal);
        }
        const shape = query === "" ? createShape : upsertShape;
        const answer = await fetchAnswer<CreateResult<T>>("POST", collectionURL + query, body.text, reqOpts, shape);
        return created(answer.body, answer.headers);
      }

      async function replace(key: K, row: ReplaceInput<C, T>, reqOpts?: WriteRequestOptions): Promise<PatchResult<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        const sent = preconditioned(reqOpts);
        const body = encode(row, "replace body");
        await checkKey(values, reqOpts, (v) => {
          v.validateReplace(body.value);
        });
        const answer = await fetchAnswer<PatchResult<T>>("PUT", `${collectionURL}/${item}`, body.text, sent, patchShape);
        return tagged(answer.body, answer.headers);
      }

      async function patch(key: K, input: PatchInput<T>, reqOpts?: WriteRequestOptions): Promise<PatchResult<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        const sent = preconditioned(reqOpts);
        const body = encode(input, "patch");
        await checkKey(values, reqOpts, (v) => {
          v.validatePatch(body.value as Record<string, unknown>);
        });
        const answer = await fetchAnswer<PatchResult<T>>("PATCH", `${collectionURL}/${item}`, body.text, sent, patchShape);
        return tagged(answer.body, answer.headers);
      }

      async function patchMany(ids: readonly Extract<K, KeyValue>[], input: PatchInput<T>, reqOpts?: RequestOptions): Promise<PatchResult<T>> {
        const targets = batchQuery("patchMany", ids);
        const body = encode(input, "patch");
        if (validate) {
          await validated(async (reads) => {
            const v = validatorFor(await fetchSchema(name, reqOpts, reads));
            checkBatchKey("patchMany", name, v.keyColumns());
            v.validatePatch(body.value as Record<string, unknown>);
          }, reqOpts?.signal);
        }
        return fetchJSON<PatchResult<T>>("PATCH", `${collectionURL}${targets}`, body.text, reqOpts, patchShape);
      }

      async function deleteRow(key: K, reqOpts?: WriteRequestOptions): Promise<DeleteResult<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        const sent = preconditioned(reqOpts);
        await checkKey(values, reqOpts);
        return fetchJSON<DeleteResult<T>>("DELETE", `${collectionURL}/${item}`, undefined, sent, deleteShape);
      }

      async function deleteMany(ids: readonly Extract<K, KeyValue>[], reqOpts?: RequestOptions): Promise<DeleteResult<T>> {
        const targets = batchQuery("deleteMany", ids);
        if (validate) {
          await validated(async (reads) => {
            checkBatchKey("deleteMany", name, validatorFor(await fetchSchema(name, reqOpts, reads)).keyColumns());
          }, reqOpts?.signal);
        }
        return fetchJSON<DeleteResult<T>>("DELETE", `${collectionURL}${targets}`, undefined, reqOpts, deleteShape);
      }

      async function restore(key: K, reqOpts?: RequestOptions): Promise<PatchResult<T>> {
        const values = keyValues(key);
        const item = itemPath(values);
        await checkKey(values, reqOpts);
        const answer = await fetchAnswer<PatchResult<T>>("POST", joinURL(collectionURL, item, "restore"), undefined, reqOpts, patchShape);
        return tagged(answer.body, answer.headers);
      }

      async function facets(fields: FacetableField<C>[], opts: FacetOptions<C> = {}, reqOpts?: ListRequestOptions): Promise<FacetResult> {
        checkListMethod(reqOpts?.method);
        const filter = encodeFilter(opts.filter);
        const listOpts: ListOptions<C> = { facets: fields, noRows: true };
        checkRows(listOpts);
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
        const below = pathBelow(opts.path ?? "", "request path");
        return sendRequest(method, joinURL(collectionURL, item, below), opts, reqOpts);
      }

      return { list, listAll, get, create, createMany, replace, patch, patchMany, delete: deleteRow, deleteMany, restore, facets, schema, validator, request };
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
      return sendRequest(method, joinURL(cfg.baseURL, pathBelow(path, "request path")), opts, reqOpts);
    },
  };
}
