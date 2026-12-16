// The client ⇔ server wire contract the tests replay. testdata/sdk_wire.json
// records requests as the Go client builds them and the answers quarry's
// handlers gave them on every engine (quarry/internal/corpus/wire.go).
// replay serves those answers only to a request equal to the recorded one,
// so a test holds the SDK to the server's requests and shapes rather than
// to its own types. Test code only: the build leaves *.testing.ts out.

import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import type { FilterFieldSchema, ListResult } from "./filter/types.js";
import { type ListSchema, type ResourceSchema, SCHEMA_VERSION } from "./schema.js";

// The fixture's wire_items rows.
export interface WireItem {
  id: string;
  name: string;
  labels: Record<string, unknown>;
}

// The fixture's wire_stock rows, keyed (warehouse_id, sku).
export interface WireStock {
  warehouse_id: string;
  sku: string;
  qty: number;
}

// The fixture's wire_notes rows, whose create may name the key or leave it
// to the server.
export interface WireNote {
  id: string;
  text: string;
}

// A request as the server received it: every value of each query
// parameter, the headers the exchange is about beside Content-Type (the
// view it asks for), and the body as JSON.
export interface WireRequest {
  method: string;
  path: string;
  query?: Record<string, string[]>;
  header?: Record<string, string>;
  content_type?: string;
  body?: unknown;
}

// An answer: a schema document's ETag in header, and no body for a 304.
export interface WireCall<R = unknown> {
  request: WireRequest;
  response: { status: number; header?: Record<string, string>; content_type?: string; body: R };
}

export interface Wire {
  params: Record<string, string>;
  // The server's include_total values, and the members its page_info
  // encodes.
  totals: string[];
  page_info: string[];
  page_size: number;
  sort: string;
  list: WireCall<ListResult<WireItem>>[];
  exchanges: Record<string, WireCall>;
}

export const wire = JSON.parse(
  readFileSync(new URL("../../../testdata/sdk_wire.json", import.meta.url), "utf8"),
) as Wire;

export function exchange<R>(name: string): WireCall<R> {
  const call = wire.exchanges[name];
  if (!call) throw new Error(`sdk_wire.json records no exchange ${name}`);
  return call as WireCall<R>;
}

export function page(i: number): ListResult<WireItem> {
  const call = wire.list[i];
  if (!call) throw new Error(`sdk_wire.json records no list page ${String(i)}`);
  return call.response.body;
}

// The request headers any exchange records: a request is the recorded one
// only with each of them as the recording has it, absent where it has none.
const recordedHeaders = [...new Set([...wire.list, ...Object.values(wire.exchanges)].flatMap((c) => Object.keys(c.request.header ?? {})))];

// The wire_items schema document, and every document the list route serves
// by its registry name.
export const schema = exchange<ResourceSchema>("schema").response.body;
export const related = Object.fromEntries(
  exchange<{ schemas: ResourceSchema[] }>("schemas").response.body.schemas.map((s) => [s.resource, s]),
) as Record<string, ResourceSchema>;

// A case of testdata/expand_conformance.json, what quarry's list parser
// makes of a list's expansions: the bounds the resource's schema document
// states, those of the endpoint where it has its own, the rows of the page
// it reads, and each expanded relation's rows an item or the refusal, which
// names a field, or the parameter page_size for a page too large.
export interface ExpandCase {
  name: string;
  list: ListSchema;
  page_bounds?: { default: number; max: number };
  relations: Record<string, number>;
  expand: string[];
  page_size: number;
  page_rows: number;
  per_item?: Record<string, number>;
  error?: { code: string; message: string; field?: string; parameter?: string };
}

export const expandCases = (JSON.parse(
  readFileSync(new URL("../../../testdata/expand_conformance.json", import.meta.url), "utf8"),
) as { cases: ExpandCase[] }).cases;

// expandSchema is the schema document of c's resource.
export function expandSchema(c: ExpandCase): ResourceSchema {
  const fields: Record<string, FilterFieldSchema> = { id: { name: "id", data_type: "string", operators: ["eq"] } };
  for (const [name, limit] of Object.entries(c.relations)) {
    fields[name] = { name, data_type: "string", operators: ["eq"], relation: { kind: "has_many", target: "items" }, expandable: true, expand_limit: limit };
  }
  return { version: SCHEMA_VERSION, resource: "owners", list: c.list, filter: { fields } };
}

export interface Call {
  method: string;
  url: URL;
  headers: Headers;
  body: unknown;
}

// fakeServer answers from handler and records every request.
export function fakeServer(handler: (call: Call) => Response) {
  const calls: Call[] = [];
  const fetchFn: typeof globalThis.fetch = (input, init) => {
    const call: Call = {
      method: init?.method ?? "GET",
      url: new URL(input instanceof Request ? input.url : String(input)),
      headers: new Headers(init?.headers),
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
    };
    calls.push(call);
    return Promise.resolve(handler(call));
  };
  return { calls, fetch: fetchFn };
}

// noRows is a list for no rows that asked for facets, as the server answers
// it: a page of no items beside facets.
export function noRows(facets: Record<string, unknown> = {}) {
  return { items: [], page_info: { has_next_page: false, has_prev_page: false }, facets };
}

// isNoRows reports whether call is a list for no rows, page_size=0 in its
// query or its body: what facets() sends.
export function isNoRows(call: Call): boolean {
  const body = call.body as Record<string, unknown> | undefined;
  return call.url.searchParams.get("page_size") === "0" || body?.["page_size"] === 0;
}

export function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

// received is the request call is, in the recording's shape.
function received(call: Call): WireRequest {
  const query: Record<string, string[]> = {};
  for (const [name, value] of call.url.searchParams) (query[name] ??= []).push(value);
  const req: WireRequest = { method: call.method, path: call.url.pathname };
  if (Object.keys(query).length > 0) req.query = query;
  for (const name of recordedHeaders) {
    const value = call.headers.get(name);
    if (value !== null) (req.header ??= {})[name] = value;
  }
  const contentType = call.headers.get("Content-Type");
  if (contentType !== null) req.content_type = contentType;
  if (call.body !== undefined) req.body = call.body;
  return req;
}

// replay answers a request equal to one of calls' with its recorded answer,
// and fails any other.
export function replay(...calls: WireCall[]) {
  return fakeServer((call) => {
    const req = received(call);
    const recorded = calls.find((c) => isDeepStrictEqual(c.request, req));
    if (!recorded) {
      throw new Error(`unrecorded request ${JSON.stringify(req)}; recorded ${JSON.stringify(calls.map((c) => c.request))}`);
    }
    const { status, header, content_type, body } = recorded.response;
    const headers = new Headers(header);
    if (content_type !== undefined) headers.set("Content-Type", content_type);
    return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
  });
}
