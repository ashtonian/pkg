// Client ⇔ server wire contract, replayed from testdata/sdk_wire.json
// (wire.testing.ts): these tests hold the SDK to the server's requests and
// shapes rather than to its own types.

import { readFileSync } from "node:fs";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { afterEach, describe, expect, expectTypeOf, it, vi } from "vitest";
import { type Client, createClient } from "./client.js";
// ApiError and the problem types come through the package's public entry points.
import { ApiError, NonFiniteNumberError, ResponseError, ResponseTooLargeError, SchemaResourceError, SchemaValidationError, SchemaVersionError, UnencodableValueError } from "./core/index.js";
import type { FacetResult, IncludeTotal, ListOptions, ListResult, PageInfo } from "./filter/types.js";
import type { FieldError, Problem } from "./index.js";
import type { PatchInput, PatchResult } from "./patch/types.js";
import type { CreateResult } from "./rows.js";
import { KEY_CONFLICT, type ResourceSchema, SCHEMA_VERSION } from "./schema.js";
import { type Call, exchange, expandCases, expandSchema, fakeServer, isNoRows, json, noRows, page, related, replay, schema, wire, type WireCall, type WireItem, type WireNote, type WireStock } from "./wire.testing.js";

interface Held {
  signal: AbortSignal;
  release: () => void;
}

// heldServer answers each request with the schema only when released, and
// rejects one whose signal has aborted, or aborts first, with the signal's
// reason, as fetch does.
function heldServer() {
  const requests: Held[] = [];
  const fetchFn: typeof globalThis.fetch = (_input, init) => {
    const signal = init?.signal;
    if (!signal) throw new Error("request sent without a signal");
    return new Promise<Response>((resolve, reject) => {
      requests.push({ signal, release: () => { resolve(json(schema)); } });
      if (signal.aborted) {
        reject(signal.reason as Error);
        return;
      }
      signal.addEventListener("abort", () => {
        reject(signal.reason as Error);
      }, { once: true });
    });
  };
  return { requests, fetch: fetchFn };
}

function client(fetchFn: typeof globalThis.fetch, validateBeforeSend = false) {
  return createClient({ baseURL: "https://api.test", fetch: fetchFn, validateBeforeSend });
}

// The options the recorded keyset walk was requested with.
const walk = { sort: wire.sort, pageSize: wire.page_size, include: ["tags"], facets: ["name" as const] };

describe("listAll", () => {
  it("sends the recorded requests through the Go-served pages", async () => {
    const server = replay(...wire.list);
    const items = client(server.fetch).resource<WireItem>("wire_items");

    const names: string[] = [];
    for await (const p of items.listAll(walk)) {
      names.push(...p.items.map((i) => i.name));
    }

    expect(names).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
    expect(server.calls).toHaveLength(wire.list.length);
  });

  it("surfaces include projections, their truncation and facet counts", async () => {
    const items = client(replay(...wire.list).fetch).resource<WireItem>("wire_items");
    const first = await items.list(walk);
    expect(first).toEqual(page(0));
    expect(first._relations?.["tags"]?.["b"]).toHaveLength(100);
    expect(first._relations?.["tags"]?.["d"]).toEqual(["t001", "t002"]);
    expect(first._truncated?.["tags"]).toEqual(["b"]);
    expect(first.facets?.["name"]?.map((b) => b.key)).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
  });

  it("fetches the page before one by its start_cursor", async () => {
    const items = client(replay(exchange("list_backward")).fetch).resource<WireItem>("wire_items");
    const before = await items.list({ ...walk, cursor: page(1).page_info.start_cursor ?? "" });
    expect(before.items).toEqual(page(0).items);
    expect(before.page_info).toMatchObject({ has_next_page: true, has_prev_page: false });
  });
});

describe("list", () => {
  const filtered = { filter: { name: { $ne: "echo" } }, sort: [{ field: "name" as const, order: "desc" as const }], pageSize: 2, includeTotal: "exact" as const };
  const masked = { ...filtered, fields: ["name"] };
  const expanded = { sort: wire.sort, pageSize: wire.page_size, expand: ["parts"], expandFields: { parts: ["state"] } };

  it("reads total_count over GET", async () => {
    const items = client(replay(exchange("list_total")).fetch).resource<WireItem>("wire_items");
    const res = await items.list(filtered);
    expect(res).toEqual(exchange("list_total").response.body);
    expect(res.page_info.total_count).toBe(4);
  });

  it("asks for an estimated total, which a population this small answers with its count", async () => {
    const items = client(replay(exchange("list_estimated")).fetch).resource<WireItem>("wire_items");
    const res = await items.list({ ...filtered, includeTotal: "estimated" });
    expect(res).toEqual(exchange("list_estimated").response.body);
    expect(res.page_info.total_count).toBe(4);
    expect(res.page_info.total_count_estimated).toBeUndefined();
  });

  it("reads a total the resource's bound stopped at as at least that many", async () => {
    const recorded = exchange<ListResult<WireStock>>("list_total_at_least");
    const stock = client(replay(recorded).fetch).resource<WireStock, [string, string]>("wire_stock");
    const res = await stock.list({ pageSize: 1, includeTotal: "exact" });
    expect(res).toEqual(recorded.response.body);
    expect(res.page_info).toMatchObject({ total_count: 2, total_count_at_least: true });
    expect(related["wire_stock"]?.list).toMatchObject({ totals: ["exact", "estimated"], totals_up_to: 2 });
  });

  it("holds its totals and page info to the server's", () => {
    const totals: Record<IncludeTotal, true> = { exact: true, estimated: true };
    expect(Object.keys(totals).toSorted()).toEqual(wire.totals.toSorted());
    const members: Record<keyof PageInfo, true> = {
      has_next_page: true,
      has_prev_page: true,
      start_cursor: true,
      end_cursor: true,
      total_count: true,
      total_count_estimated: true,
      total_count_at_least: true,
    };
    expect(Object.keys(members).toSorted()).toEqual(wire.page_info.toSorted());
  });

  it("reads a list that matches nothing as an empty items array", async () => {
    const recorded = exchange<ListResult<WireItem>>("list_empty");
    const items = client(replay(recorded).fetch).resource<WireItem>("wire_items");
    const res = await items.list({ filter: { id: { $eq: "zz" } }, includeTotal: "exact", include: ["tags"], facets: ["name"] });
    expect(res).toEqual(recorded.response.body);
    expect(res.items.map((i) => i.name)).toEqual([]);
    expect(res.page_info).toEqual({ has_next_page: false, has_prev_page: false, total_count: 0 });
  });

  it("reads a list under a field mask as the members it names", async () => {
    const recorded = exchange<ListResult<WireItem>>("list_masked");
    const items = client(replay(recorded).fetch).resource<WireItem>("wire_items");
    const res = await items.list(masked);
    expect(res).toEqual(recorded.response.body);
    expect(res.items.map((i) => Object.keys(i))).toEqual(res.items.map(() => ["name"]));
    expect(res.page_info).toEqual(exchange<ListResult<WireItem>>("list_total").response.body.page_info);
  });

  it("reads a list's expanded rows as the server wrote them", async () => {
    const recorded = exchange<ListResult<WireItem>>("list_expanded");
    const res = await client(replay(recorded).fetch).resource<WireItem>("wire_items").list(expanded);
    expect(res).toEqual(recorded.response.body);
    expect(res._relations?.["parts"]).toEqual({ b: ["p1", "p2"], d: ["p4"] });
    expect(res._truncated?.["parts"]).toEqual(["b"]);
    expect(res._expanded?.["parts"]).toEqual({ p1: { state: "ok" }, p2: { state: "worn" }, p4: { state: "worn" } });
  });

  // One request as the server recorded it over each transport: a page with
  // its total, one under a field mask, the walk's second page with its
  // includes and facets from the cursor its first gave by GET, expanded
  // rows, and facets alone.
  describe.each([
    { what: "a page and its total", get: exchange("list_total"), body: "list", opts: filtered },
    { what: "a field mask", get: exchange("list_masked"), body: "list_masked", opts: masked },
    { what: "a cursor another transport gave", get: wire.list[1] as WireCall, body: "list_next", opts: { ...walk, cursor: page(0).page_info.end_cursor ?? "" } },
    { what: "expanded rows", get: exchange("list_expanded"), body: "list_expanded", opts: expanded },
    { what: "facets alone", get: exchange("facets"), body: "facets", opts: { filter: filtered.filter, facets: ["name" as const], noRows: true } },
  ])("$what, over each transport", ({ get, body, opts }) => {
    it.each([
      { method: "GET" as const, recorded: get },
      { method: "POST" as const, recorded: exchange(`${body}_post`) },
      { method: "QUERY" as const, recorded: exchange(`${body}_query`) },
    ])("$method sends the recorded request and reads the page GET reads", async ({ method, recorded }) => {
      expect(recorded.request.method).toBe(method);
      const items = client(replay(recorded).fetch).resource<WireItem>("wire_items");
      expect(await items.list(opts, { method })).toEqual(get.response.body);
    });
  });

  it("reads a parse error body as the handler wrote it", async () => {
    const recorded = exchange<Record<string, unknown>>("error").response;
    const items = client(replay(exchange("error")).fetch).resource<Record<string, unknown>>("wire_items");
    const err = await items.list({ filter: { nope: { $eq: 1 } } }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 422, code: "E2071", message: recorded.body["message"], body: recorded.body });
  });

  it("sends the server's query parameters", async () => {
    const server = fakeServer(() => json({ items: [], page_info: { has_next_page: false, has_prev_page: false } }));
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).list({
      filter: { name: "alpha" },
      sort: [{ field: "name", order: "desc" }],
      cursor: "c1",
      pageSize: 10,
      includeTotal: "exact",
      includeDeleted: true,
      search: "al",
      include: ["tags"],
      facets: ["name"],
    });
    const params = server.calls[0]?.url.searchParams;
    // Parameter names come from the Go filter.Param* constants.
    const p = (name: string): string => wire.params[name] ?? `missing ${name}`;
    expect(Object.fromEntries(params ?? [])).toEqual({
      [p("ParamFilter")]: JSON.stringify({ name: "alpha" }),
      [p("ParamSort")]: "-name",
      [p("ParamCursor")]: "c1",
      [p("ParamPageSize")]: "10",
      [p("ParamIncludeTotal")]: "exact",
      [p("ParamIncludeDeleted")]: "true",
      [p("ParamSearch")]: "al",
      [p("ParamInclude")]: "tags",
      [p("ParamFacets")]: "name",
    });
  });

  it("validates against the Go-emitted schema before sending", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : json(page(0))));
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });

    await expect(items.list({ filter: { name: "zulu" } })).rejects.toMatchObject({ code: "E2087" });
    await expect(items.list({ filter: { labels: { $gt: 1 } } })).rejects.toBeInstanceOf(SchemaValidationError);
    await expect(items.list({ filter: { labels: { env: "prod" } } })).resolves.toBeDefined();
    await expect(items.list({ filter: { tags: { $in: ["t1"] } } as never })).resolves.toBeDefined();
    await expect(items.list({ include: ["tags"] })).resolves.toBeDefined();
    await expect(items.list({ include: ["name"] })).rejects.toMatchObject({ code: "E2083" });
    await expect(items.list({ include: ["owner"] })).rejects.toMatchObject({ code: "E2071" });
    await expect(items.list({ facets: ["name"] })).resolves.toBeDefined();
    await expect(items.list({ facets: ["labels"] })).rejects.toMatchObject({ code: "E2071" });
  });
});

describe("list transport", () => {
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };
  const p = (name: string): string => wire.params[name] ?? `missing ${name}`;
  const big = { name: { $in: Array.from({ length: 200 }, (_, i) => `name-${String(i).padStart(4, "0")}`) } };
  const withMaxURLLength = (fetchFn: typeof globalThis.fetch, maxURLLength: number, listBodyMethod?: "POST" | "QUERY") =>
    createClient({ baseURL: "https://api.test", fetch: fetchFn, maxURLLength, ...(listBodyMethod && { listBodyMethod }) });

  // A server without a body list route answers 405, or hands a POST to its
  // create handler, so a body transport is the caller's to switch on.
  it("keeps every list a GET, however long, unless maxURLLength is configured", async () => {
    const server = fakeServer(() => json(empty));
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
    const huge = { name: { $in: Array.from({ length: 1000 }, (_, i) => `name-${String(i).padStart(4, "0")}`) } };
    await items.list({ filter: huge });
    for await (const page of items.listAll({ filter: huge })) {
      expect(page.items).toEqual([]);
    }
    expect(server.calls.map((c) => c.method)).toEqual(["GET", "GET"]);
    const first = server.calls[0];
    expect(first?.url.searchParams.get(p("ParamFilter"))).toBe(JSON.stringify(huge));
    expect(first?.url.href.length).toBeGreaterThan(16 << 10);
  });

  it.each([
    { listBodyMethod: undefined, method: "POST", path: "/items/query" },
    { listBodyMethod: "POST" as const, method: "POST", path: "/items/query" },
    { listBodyMethod: "QUERY" as const, method: "QUERY", path: "/items" },
  ])("sends a list past a configured maxURLLength as a body with the same members, listBodyMethod $listBodyMethod", async ({ listBodyMethod, method, path }) => {
    const server = fakeServer(() => json(empty));
    await withMaxURLLength(server.fetch, 2000, listBodyMethod).resource<WireItem>("items", { schema: "wire_items" }).list({
      filter: big,
      sort: "-name",
      cursor: "c1",
      pageSize: 10,
      includeTotal: "exact",
      includeDeleted: true,
      search: "al",
      include: ["tags"],
      facets: ["name"],
    });
    const call = server.calls[0];
    expect(call?.method).toBe(method);
    expect(call?.url.pathname).toBe(path);
    expect(call?.url.search).toBe("");
    expect(call?.headers.get("Content-Type")).toBe("application/json");
    // Member names come from the Go filter.Param* constants.
    expect(call?.body).toEqual({
      [p("ParamFilter")]: big,
      [p("ParamSort")]: "-name",
      [p("ParamCursor")]: "c1",
      [p("ParamPageSize")]: 10,
      [p("ParamIncludeTotal")]: "exact",
      [p("ParamIncludeDeleted")]: true,
      [p("ParamSearch")]: "al",
      [p("ParamInclude")]: ["tags"],
      [p("ParamFacets")]: ["name"],
    });
  });

  it("keeps a list a GET up to a configured maxURLLength and a body past it", async () => {
    const server = fakeServer(() => json(empty));
    const opts = { filter: { name: "alpha" } };
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).list(opts);
    const length = server.calls[0]?.url.href.length ?? 0;
    expect(length).toBeGreaterThan(0);
    await withMaxURLLength(server.fetch, length).resource<WireItem>("items", { schema: "wire_items" }).list(opts);
    await withMaxURLLength(server.fetch, length, "QUERY").resource<WireItem>("items", { schema: "wire_items" }).list(opts);
    await withMaxURLLength(server.fetch, length - 1).resource<WireItem>("items", { schema: "wire_items" }).list(opts);
    await withMaxURLLength(server.fetch, length - 1, "QUERY").resource<WireItem>("items", { schema: "wire_items" }).list(opts);
    expect(server.calls.map((c) => c.method)).toEqual(["GET", "GET", "GET", "POST", "QUERY"]);
  });

  it("lets method force a transport, whatever the configuration says", async () => {
    const server = fakeServer(() => json({ ...empty, facets: {} }));
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).list({ filter: { name: "alpha" } }, { method: "POST" });
    await withMaxURLLength(server.fetch, 2000).resource<WireItem>("items", { schema: "wire_items" }).list({ filter: big }, { method: "GET" });
    await withMaxURLLength(server.fetch, 2000).resource<WireItem>("items", { schema: "wire_items" }).list({ filter: big }, { method: "QUERY" });
    await withMaxURLLength(server.fetch, 30, "QUERY").resource<WireItem>("items", { schema: "wire_items" }).facets(["name"], {}, { method: "POST" });
    expect(server.calls.map((c) => `${c.method} ${c.url.pathname}`)).toEqual(["POST /items/query", "GET /items", "QUERY /items", "POST /items/query"]);
    expect(server.calls[0]?.body).toEqual({ [p("ParamFilter")]: { name: "alpha" } });
    expect(server.calls[1]?.url.searchParams.get(p("ParamFilter"))).toBe(JSON.stringify(big));
    expect(server.calls[2]?.body).toEqual({ [p("ParamFilter")]: big });
  });

  // QUERY is case-sensitive, and another method to the collection could write.
  it("refuses a method no list has, per call and as listBodyMethod, before sending", async () => {
    const server = fakeServer(() => json(empty));
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
    for (const method of ["query", "DELETE", ""]) {
      await expect(items.list({}, { method: method as "QUERY" }), method).rejects.toThrow(RangeError);
    }
    for (const method of ["GET", "query", ""]) {
      expect(() => createClient({ baseURL: "https://api.test", listBodyMethod: method as "QUERY" }), method).toThrow(RangeError);
    }
    expect(server.calls).toHaveLength(0);
  });

  // A proxy or server that does not take QUERY is the call's error: nothing
  // is sent again by another method.
  it("sends a refused QUERY once", async () => {
    for (const status of [405, 501]) {
      const server = fakeServer(() => new Response("<html>no</html>", { status, headers: { "Content-Type": "text/html" } }));
      await expect(client(server.fetch).resource<WireItem>("items").list({}, { method: "QUERY" })).rejects.toMatchObject({ name: "ApiError", status });
      expect(server.calls).toHaveLength(1);
    }
  });

  it("refuses a maxURLLength that is not a positive integer", () => {
    for (const maxURLLength of [0, -1, 1.5, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(() => createClient({ baseURL: "https://api.test", maxURLLength }), String(maxURLLength)).toThrow(RangeError);
    }
  });

  // Over HTTP, through the platform's fetch: it sends a QUERY's body, and
  // sends both on at any redirect but a 303, which asks for a GET.
  it.each([301, 302, 303, 307, 308])("reads a QUERY's page through a %i redirect", async (status) => {
    const received: string[] = [];
    const server = createServer((req, res) => {
      let body = "";
      req.setEncoding("utf8").on("data", (chunk: string) => { body += chunk; }).on("end", () => {
        received.push(`${req.method ?? ""} ${req.url ?? ""} ${body}`);
        if (req.url === "/items") {
          res.writeHead(status, { Location: "/moved/items" }).end();
          return;
        }
        res.writeHead(200, { "Content-Type": "application/json" }).end(JSON.stringify(empty));
      });
    });
    await new Promise<void>((resolve) => { server.listen(0, "127.0.0.1", resolve); });
    try {
      const { port } = server.address() as AddressInfo;
      const items = createClient({ baseURL: `http://127.0.0.1:${String(port)}` }).resource<WireItem>("items");
      await expect(items.list({ filter: { name: "alpha" } }, { method: "QUERY" })).resolves.toEqual(empty);
    } finally {
      await new Promise((resolve) => { server.close(resolve); server.closeAllConnections(); });
    }
    const body = '{"filter":{"name":"alpha"}}';
    expect(received).toEqual([`QUERY /items ${body}`, status === 303 ? "GET /moved/items " : `QUERY /moved/items ${body}`]);
  });

  it.each(["POST", "QUERY"] as const)("follows cursors through %s pages", async (method) => {
    const server = fakeServer(({ body }) => {
      const cursor = (body as Record<string, unknown> | undefined)?.[p("ParamCursor")] ?? "";
      const recorded = wire.list.find((c) => (c.request.query?.[p("ParamCursor")]?.[0] ?? "") === cursor);
      return recorded ? json(recorded.response.body) : json({ code: "E2082", message: "invalid cursor" }, 422);
    });
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
    const names: string[] = [];
    for await (const page of items.listAll({ sort: wire.sort, pageSize: wire.page_size }, { method })) {
      names.push(...page.items.map((i) => i.name));
    }
    expect(names).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
    expect(server.calls.every((c) => c.method === method)).toBe(true);
  });

  // Facets are a list for no rows, so they take the list's body form; a
  // patch's ids have none in the server contract.
  it.each([
    { listBodyMethod: "POST" as const, sent: "POST /items/query" },
    { listBodyMethod: "QUERY" as const, sent: "QUERY /items" },
  ])("sends facets past maxURLLength as a $listBodyMethod of a list for no rows, and patchMany in the URL", async ({ listBodyMethod, sent }) => {
    const server = fakeServer(() => json({ ...noRows(), updated: [] }));
    const items = withMaxURLLength(server.fetch, 30, listBodyMethod).resource<WireItem>("items", { schema: "wire_items" });
    await items.facets(["name"], { filter: big, includeDeleted: true });
    await items.patchMany(["a", "b"], { name: "bravo" });
    expect(server.calls.map((c) => `${c.method} ${c.url.pathname}`)).toEqual([sent, "PATCH /items"]);
    expect(server.calls[0]?.body).toEqual({ [p("ParamFilter")]: big, [p("ParamFacets")]: ["name"], [p("ParamIncludeDeleted")]: true, [p("ParamPageSize")]: 0 });
    expect(server.calls[1]?.url.searchParams.getAll("id[]")).toEqual(["a", "b"]);
  });

  // testdata/no_rows_conformance.json is the server's verdict on lists for
  // no rows beside each list parameter (Go TestEmitNoRowsConformance), and
  // quarry/client's ListParams refuses by it too.
  interface NoRowsCase {
    name: string;
    no_rows?: boolean;
    page_size?: number;
    cursor?: string;
    sort?: string;
    include?: string[];
    fields?: string[];
    expand?: string[];
    expand_fields?: Record<string, string[]>;
    facets?: string[];
    include_total?: IncludeTotal;
    error?: { code: string; message: string; parameter: string };
  }
  const noRowsCases = (JSON.parse(readFileSync(new URL("../../../testdata/no_rows_conformance.json", import.meta.url), "utf8")) as { cases: NoRowsCase[] }).cases;

  it.each(noRowsCases)("refuses a list for no rows as the server does, on each transport: $name", async (c) => {
    const opts: ListOptions<WireItem> = {};
    if (c.no_rows) opts.noRows = true;
    if (c.page_size) opts.pageSize = c.page_size;
    if (c.cursor) opts.cursor = c.cursor;
    if (c.sort) opts.sort = c.sort;
    if (c.include) opts.include = c.include;
    if (c.fields) opts.fields = c.fields;
    if (c.expand) opts.expand = c.expand;
    if (c.expand_fields) opts.expandFields = c.expand_fields;
    if (c.facets) opts.facets = c.facets;
    if (c.include_total) opts.includeTotal = c.include_total;
    const server = fakeServer((call) => json(isNoRows(call) ? noRows() : page(0)));
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
    const sends = (["GET", "POST", "QUERY"] as const).map((method) => () => items.list(opts, { method }));
    for (const send of sends) {
      if (c.error) {
        await expect(send()).rejects.toMatchObject({ name: "SchemaValidationError", code: c.error.code, field: c.error.parameter, detail: c.error.message });
        continue;
      }
      await send();
    }
    expect(server.calls).toHaveLength(c.error ? 0 : sends.length);
  });

  // The rule needs no schema, so a validating client refuses before it
  // fetches one.
  it("refuses facets of no field as a list for no rows asking for nothing, validation on or off", async () => {
    const server = fakeServer(() => json(noRows()));
    const refusal = { code: "E2067", field: "page_size", detail: "page_size=0 asks for no rows, and needs facets or include_total to answer anything" };
    for (const validating of [false, true]) {
      const items = client(server.fetch, validating).resource<WireItem>("items", { schema: "wire_items" });
      await expect(items.facets([])).rejects.toMatchObject(refusal);
      await expect(items.facets(["" as "name"])).rejects.toMatchObject(refusal);
      await expect(items.list({ noRows: true })).rejects.toMatchObject(refusal);
    }
    expect(server.calls).toHaveLength(0);
  });

  // A name list whose names join to nothing is sent on no transport, so
  // beside noRows it shapes no rows.
  it("sends no name list whose names join to nothing, on any transport", async () => {
    const server = fakeServer(() => json(noRows()));
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
    const blank: ListOptions<WireItem> = { noRows: true, includeTotal: "exact", include: [""] as never, fields: [""], expand: [""], expandFields: { parts: [""] }, facets: [""] as never };
    await items.list(blank);
    await items.list(blank, { method: "POST" });
    await items.list(blank, { method: "QUERY" });
    expect(server.calls[0]?.url.search).toBe("?page_size=0&include_total=exact");
    expect(server.calls[1]?.body).toEqual({ page_size: 0, include_total: "exact" });
    expect(server.calls[2]?.body).toEqual({ page_size: 0, include_total: "exact" });
  });

  // The Go side (TestFilterConformance_ThroughBothListTransports) holds that
  // the server reads ?filter= and a body's filter member alike; this holds
  // that the client sends each corpus filter unchanged on every transport.
  it("sends every filter conformance input unchanged on each transport", async () => {
    const corpus = JSON.parse(
      readFileSync(new URL("../../../testdata/filter_conformance.json", import.meta.url), "utf8"),
    ) as { cases: { name: string; input: Record<string, unknown>; tsApplicable?: boolean }[] };
    const cases = corpus.cases.filter((c) => c.tsApplicable !== false);
    expect(cases.length).toBeGreaterThan(0);

    for (const c of cases) {
      const server = fakeServer(() => json(empty));
      const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
      for (const method of ["GET", "POST", "QUERY"] as const) {
        await items.list({ filter: c.input }, { method });
      }
      const [get, post, query] = server.calls;
      // An empty filter filters nothing, so no transport sends it.
      const sent = Object.keys(c.input).length > 0;
      expect(server.calls.map((call) => call.method), c.name).toEqual(["GET", "POST", "QUERY"]);
      expect(JSON.parse(get?.url.searchParams.get(p("ParamFilter")) ?? "null"), c.name).toEqual(sent ? c.input : null);
      for (const call of [post, query]) {
        expect(call?.body, c.name).toEqual(sent ? { [p("ParamFilter")]: c.input } : {});
      }
    }
  });
});

describe("relation filters", () => {
  it("validates a nested filter against the target's Go-emitted schema", async () => {
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas/wire_parts")) return json(related["wire_parts"]);
      if (url.pathname.includes("/schemas/")) return json(schema);
      return json(page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });

    await expect(items.list({ filter: { parts: { $some: { state: "worn" } } } as never })).resolves.toBeDefined();
    await expect(items.list({ filter: { parts: { $some: { colour: "red" } } } as never })).rejects.toMatchObject({ code: "E2071" });
    await expect(items.list({ filter: { parts: { $some: { state: "new" } } } as never })).rejects.toMatchObject({ code: "E2087" });
    await expect(items.list({ filter: { parts: { $is: {} } } as never })).rejects.toMatchObject({ code: "E2072" });
    await expect(items.list({ filter: { parts: "p1" } as never })).resolves.toBeDefined();
    // Fetched once, and again for each of the three refusals the cached
    // document gave: the target may have gained what the filter names.
    const schemaCalls = server.calls.filter((c) => c.url.pathname.endsWith("/schemas/wire_parts"));
    expect(schemaCalls).toHaveLength(4);
  });
});

describe("errors", () => {
  // testdata/error_bodies.json holds refused requests' answers and what each
  // reads as. Go's client.DecodeErrorResponse replays it too, so both
  // clients read one server's errors alike. A want message of "" is a body
  // that states none, which this client reads as the status text.
  interface ErrorBodyCase {
    name: string;
    status: number;
    content_type?: string;
    url?: string;
    body?: unknown;
    text?: string;
    want: {
      code: string;
      message: string;
      path?: string;
      index?: number;
      details?: Record<string, unknown>;
      problem?: Problem;
      field_errors?: FieldError[];
    };
  }
  const errorBodies = (JSON.parse(readFileSync(new URL("../../../testdata/error_bodies.json", import.meta.url), "utf8")) as { cases: ErrorBodyCase[] }).cases;

  function errorAnswer(c: ErrorBodyCase): Response {
    const text = c.text ?? (c.body === undefined ? null : JSON.stringify(c.body));
    const headers: Record<string, string> = c.content_type === undefined ? {} : { "Content-Type": c.content_type };
    const res = new Response(text, { status: c.status, headers });
    // A constructed Response has no URL; one fetch resolves has the URL that answered.
    if (c.url !== undefined) Object.defineProperty(res, "url", { value: c.url });
    return res;
  }

  it.each(errorBodies)("reads $name", async (c) => {
    const err = await client(fakeServer(() => errorAnswer(c)).fetch).resource<WireItem>("items", { schema: "wire_items" }).list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    const refused = err as ApiError;
    expect(refused.status).toBe(c.status);
    expect(refused.code).toBe(c.want.code);
    expect(refused.message).toBe(c.want.message === "" ? `HTTP ${String(c.status)}` : c.want.message);
    expect(refused.problem).toEqual(c.want.problem);
    expect(refused.errors).toEqual(c.want.field_errors ?? []);
    for (const member of ["path", "index", "details"] as const) {
      if (c.want[member] !== undefined) expect(refused.body[member]).toEqual(c.want[member]);
    }
  });

  const parseBody = exchange<{ code: string; message: string }>("error").response.body;
  const cases: { name: string; response: () => Response; want: Record<string, unknown> }[] = [
    {
      name: "the parse error body the server answered",
      response: () => json(parseBody, 422),
      want: { status: 422, code: "E2071", message: parseBody.message, body: parseBody, problem: undefined, errors: [] },
    },
    {
      name: "a non-JSON body, by its status text",
      response: () => new Response("<html>bad gateway</html>", { status: 502, statusText: "Bad Gateway" }),
      want: { status: 502, code: "", message: "Bad Gateway", problem: undefined, errors: [] },
    },
    {
      name: "an empty body, by its status text",
      response: () => new Response(null, { status: 503, statusText: "Service Unavailable" }),
      want: { status: 503, code: "", message: "Service Unavailable", problem: undefined, errors: [] },
    },
  ];

  it.each(cases)("reads $name", async ({ response, want }) => {
    const err = await client(fakeServer(response).fetch).resource<WireItem>("items", { schema: "wire_items" }).list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject(want);
  });

  it("asks for problem documents as well as JSON", async () => {
    const server = fakeServer(() => json(page(0)));
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).list();
    expect(server.calls[0]?.headers.get("Accept")).toBe("application/json, application/problem+json");
  });
});

describe("schema", () => {
  it("retries after a failed fetch and shares an in-flight one", async () => {
    let fail = true;
    const server = fakeServer(() => {
      if (fail) {
        fail = false;
        return json({ code: "E5001", message: "unavailable" }, 503);
      }
      return json(schema);
    });
    const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });

    await expect(items.schema()).rejects.toMatchObject({ status: 503 });
    const [a, b] = await Promise.all([items.schema(), items.schema()]);
    expect(a).toEqual(schema);
    expect(b).toBe(a);
    expect(server.calls).toHaveLength(2);
    await items.schema();
    expect(server.calls).toHaveLength(2);
  });

  describe("a shared fetch", () => {
    function request(server: { requests: Held[] }, i: number): Held {
      const held = server.requests[i];
      if (!held) throw new Error(`no request ${String(i)}`);
      return held;
    }

    it("survives the first caller's abort for a second caller", async () => {
      const server = heldServer();
      const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
      const first = new AbortController();

      const a = items.schema({ signal: first.signal });
      const b = items.schema();
      first.abort();

      await expect(a).rejects.toMatchObject({ name: "AbortError" });
      expect(server.requests).toHaveLength(1);
      expect(request(server, 0).signal.aborted).toBe(false);
      request(server, 0).release();
      await expect(b).resolves.toEqual(schema);
    });

    it("rejects only a second caller that aborts", async () => {
      const server = heldServer();
      const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
      const second = new AbortController();

      const a = items.schema();
      const b = items.schema({ signal: second.signal });
      second.abort();

      await expect(b).rejects.toMatchObject({ name: "AbortError" });
      request(server, 0).release();
      await expect(a).resolves.toEqual(schema);
      expect(server.requests).toHaveLength(1);
    });

    it("is cancelled when every caller aborts, and the next call refetches", async () => {
      const server = heldServer();
      const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
      const one = new AbortController();
      const two = new AbortController();

      const a = items.schema({ signal: one.signal });
      const b = items.schema({ signal: two.signal });
      one.abort();
      await expect(a).rejects.toMatchObject({ name: "AbortError" });
      expect(request(server, 0).signal.aborted).toBe(false);
      two.abort(new Error("navigated away"));
      await expect(b).rejects.toThrow("navigated away");
      expect(request(server, 0).signal.aborted).toBe(true);

      const c = items.schema();
      expect(server.requests).toHaveLength(2);
      request(server, 1).release();
      await expect(c).resolves.toEqual(schema);
      await items.schema();
      expect(server.requests).toHaveLength(2);
    });

    it("sends nothing for a caller that has already aborted", async () => {
      const server = heldServer();
      const items = client(server.fetch).resource<WireItem>("items", { schema: "wire_items" });
      await expect(items.schema({ signal: AbortSignal.abort() })).rejects.toMatchObject({ name: "AbortError" });
      expect(server.requests).toHaveLength(0);
    });

    it("ends a validating list's wait without failing the other caller's", async () => {
      const server = heldServer();
      const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
      const first = new AbortController();

      const listing = items.list({ sort: "name" }, { signal: first.signal });
      const validator = items.validator();
      first.abort();

      await expect(listing).rejects.toMatchObject({ name: "AbortError" });
      request(server, 0).release();
      expect((await validator).filterableFields()).toContain("name");
      expect(server.requests).toHaveLength(1);
    });
  });

  it("reads the version the Go package serves", () => {
    expect(schema.version).toBe(SCHEMA_VERSION);
  });

  it("reads how the Go package says a resource's rows are written", () => {
    expect(schema.operations).toEqual(["list", "facets", "get", "create", "replace", "update", "delete"]);
    expect(schema.key_source).toBe("client");
    expect(schema.filter?.fields["id"]?.writable).toEqual(["create"]);
    expect(schema.filter?.fields["name"]?.writable).toEqual(["create", "replace", "update"]);
    expect(schema.create?.fields["id"]).toMatchObject({ data_type: "string", required: true });
    expect(Object.keys(schema.replace?.fields ?? {})).not.toContain("id");
  });

  // wire_notes' create may name the key or leave it to the server: its
  // document says so, its create body's key member is optional, and one
  // batch takes rows of both.
  it("reads a key a create may name or leave to the server", async () => {
    const server = replay(exchange("schema_optional_key"), exchange("create_optional_key"));
    const notes = client(server.fetch).resource<WireNote>("wire_notes");
    const doc = await notes.schema();
    expect(doc).toEqual(exchange("schema_optional_key").response.body);
    expect(doc.key_source).toBe("client_or_generated");
    expect(doc.create?.fields["id"]).toMatchObject({ data_type: "string" });
    expect(doc.create?.fields["id"]?.required).toBeUndefined();
    const created = await notes.createMany([{ id: "named", text: "named by the client" }, { text: "keyed by the server" }]);
    expect(created).toStrictEqual(exchange("create_optional_key").response.body);
    expect(created.created.map((note) => note.id)).toEqual(["named", "note-1"]);
  });

  it("sends the recorded schema requests and reads their answers", async () => {
    const server = replay(exchange("schema"), exchange("schemas"), exchange("schema_not_found"));
    const c = client(server.fetch);
    await expect(c.resource<WireItem>("wire_items").schema()).resolves.toEqual(schema);
    await expect(c.schemas()).resolves.toEqual(Object.values(related));
    const missing = await c.resource<WireItem>("gadgets").schema().catch((e: unknown) => e);
    expect(missing).toBeInstanceOf(ApiError);
    expect(missing).toMatchObject({ status: 404, code: "E2078", body: exchange("schema_not_found").response.body });
  });

  it("sends the recorded view requests, and validates against the view's document", async () => {
    const view = exchange<ResourceSchema>("schema_view").response.body;
    expect(view.revision).not.toBe(schema.revision);
    const server = replay(exchange("schema_view"), exchange("list_view"));
    const c = createClient({ baseURL: "https://api.test", fetch: server.fetch, validateBeforeSend: true, headers: { "X-Wire-View": "env" } });
    const items = c.resource<Record<string, unknown>>("wire_items");
    await expect(items.schema()).resolves.toEqual(view);
    const res = await items.list({ filter: { "labels.env": { $in: ["prod", "test"] } }, sort: "-labels.env", facets: ["labels.env"] });
    expect(res).toEqual(exchange("list_view").response.body);

    // The resource's own document declares no such path.
    const base = client(replay(exchange("schema")).fetch, true).resource<Record<string, unknown>>("wire_items");
    await expect(base.list({ filter: { "labels.env": "prod" } })).rejects.toMatchObject({ code: "E2071" });
  });

  it("refuses a document in a version it does not read, without caching it", async () => {
    const future = { ...schema, version: SCHEMA_VERSION + 1 };
    const server = fakeServer(() => json(future));
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });

    const err = await items.schema().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SchemaVersionError);
    expect(err).toMatchObject({ resource: "wire_items", version: SCHEMA_VERSION + 1, supported: SCHEMA_VERSION });
    await expect(items.list({ sort: "name" })).rejects.toBeInstanceOf(SchemaVersionError);
    expect(server.calls).toHaveLength(2);
  });

  it("refuses a listing that holds a document in another version", async () => {
    const server = fakeServer(() => json({ schemas: [schema, { ...schema, resource: "other", version: 0 }] }));
    await expect(client(server.fetch).schemas()).rejects.toBeInstanceOf(SchemaVersionError);
  });

  it("refuses a document whose list bounds no page, without caching it", async () => {
    const unbounded = { ...schema, list: { default_page_size: 0, max_page_size: 200, max_expand_rows: 500 } };
    const server = fakeServer(() => json(unbounded));
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });

    await expect(items.schema()).rejects.toThrow(RangeError);
    await expect(items.list({ sort: "name" })).rejects.toThrow("the schema document of wire_items bounds its lists with default_page_size 0");
    expect(server.calls).toHaveLength(2);
    await expect(client(fakeServer(() => json({ schemas: [schema, unbounded] })).fetch).schemas()).rejects.toThrow(RangeError);
  });
});

describe("patch", () => {
  const updated = exchange<PatchResult<WireItem>>("patch").response.body;

  it("sends the recorded merge patch and reads the rows it updated, with the row's ETag", async () => {
    const items = client(replay(exchange("patch")).fetch).resource<WireItem>("wire_items");
    const etag = exchange("patch").response.header?.["ETag"];
    expect(etag).toBeDefined();
    await expect(items.patch("b", { labels: { env: "prod" } })).resolves.toStrictEqual({ ...updated, etag });
  });

  it("sends the recorded batch patch and reads the keys it could not update", async () => {
    const recorded = exchange<PatchResult<WireItem>>("patch_many").response.body;
    const items = client(replay(exchange("patch_many")).fetch).resource<WireItem>("wire_items");
    const res = await items.patchMany(["d", "zz"], { labels: { env: "test" } });
    expect(res).toEqual(recorded);
    expect(res.updated.map((i) => i.id)).toEqual(["d"]);
    expect(res.failed?.map((f) => f.id)).toEqual(["zz"]);
  });

  it("sends a merge patch to the entity", async () => {
    const server = fakeServer(() => json(updated));
    const res = await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).patch("a/b", { name: "bravo", labels: null });
    expect(server.calls[0]).toMatchObject({ method: "PATCH", body: { name: "bravo", labels: null } });
    expect(server.calls[0]?.url.pathname).toBe("/items/a%2Fb");
    expect(res.updated).toHaveLength(1);
  });

  it("patches several entities through id[] parameters", async () => {
    const server = fakeServer(() => json(updated));
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).patchMany(["a", "b"], { name: "bravo" });
    expect(server.calls[0]?.method).toBe("PATCH");
    expect(server.calls[0]?.url.pathname).toBe("/items");
    expect(server.calls[0]?.url.searchParams.getAll("id[]")).toEqual(["a", "b"]);
  });

  it("sends the recorded patch of a row keyed by two columns, a path segment per column", async () => {
    const recorded = exchange<PatchResult<WireStock>>("patch_composite_key");
    expect(recorded.request.path).toBe("/wire_stock/w1/a%2Fb");
    const stock = client(replay(recorded).fetch).resource<WireStock, [string, string]>("wire_stock");
    await expect(stock.patch(["w1", "a/b"], { qty: 3 })).resolves.toEqual(recorded.response.body);
  });

  it("writes number, bigint and boolean key values as their text", async () => {
    const server = fakeServer(() => json(updated));
    await client(server.fetch).resource<WireStock, [string, number]>("bins").patch(["w 1", 7], { qty: 1 });
    await client(server.fetch).resource<WireItem>("items").patch(12345678901234567890n, { name: "alpha" });
    await client(server.fetch).resource<WireItem>("flags").patch(true, { name: "alpha" });
    await client(server.fetch).resource<WireItem>("items").patchMany([7, 8n], { name: "alpha" });
    expect(server.calls.map((c) => c.url.pathname)).toEqual(["/bins/w%201/7", "/items/12345678901234567890", "/flags/true", "/items"]);
    expect(server.calls[3]?.url.searchParams.getAll("id[]")).toEqual(["7", "8"]);
  });

  it("refuses a key of another arity than the schema's key before sending", async () => {
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas/wire_stock")) return json(related["wire_stock"]);
      if (url.pathname.includes("/schemas/")) return json(schema);
      return json({ updated: [] });
    });
    const stock = client(server.fetch, true).resource<WireStock, [string, string]>("wire_stock");
    // @ts-expect-error a key of two columns takes two values
    await expect(stock.patch(["w1"], { qty: 3 })).rejects.toThrow("the key of wire_stock is (warehouse_id, sku), a value per column; got 1");
    // @ts-expect-error a key of two columns takes no third value
    await expect(stock.patch(["w1", "a", "x"], { qty: 3 })).rejects.toBeInstanceOf(RangeError);
    // @ts-expect-error a key of two columns is a tuple, never one value
    await expect(stock.patch("w1", { qty: 3 })).rejects.toBeInstanceOf(RangeError);
    const items = client(server.fetch, true).resource<WireItem>("wire_items");
    // @ts-expect-error a key of one column is one value
    await expect(items.patch(["a", "b"], { name: "alpha" })).rejects.toThrow("the key of wire_items is (id), a value per column; got 2");
    await expect(stock.patch(["w1", "a/b"], { qty: 3 })).resolves.toBeDefined();
    expect(server.calls.filter((c) => c.method === "PATCH").map((c) => c.url.pathname)).toEqual(["/wire_stock/w1/a%2Fb"]);
  });

  // id[] holds one value per row, so a key of several columns has no form in
  // it; such rows are patched one by one.
  it("refuses patchMany on a key of several columns before sending", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(related["wire_stock"]) : json({ updated: [] })));
    const typed = client(server.fetch).resource<WireStock, [string, string]>("wire_stock");
    // @ts-expect-error patchMany takes no tuple key
    await expect(typed.patchMany([["w1", "a"]], { qty: 3 })).rejects.toBeInstanceOf(RangeError);
    const untyped = client(server.fetch, true).resource<WireStock>("wire_stock");
    await expect(untyped.patchMany(["w1"], { qty: 3 })).rejects.toThrow("patchMany cannot address wire_stock: its key is (warehouse_id, sku)");
    expect(server.calls.filter((c) => c.method === "PATCH")).toHaveLength(0);
  });

  it("validates null against the Go-emitted schema", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : json(updated)));
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    // name is a non-nullable string: null is not one of its values, as the server answers.
    await expect(items.patch("a", { name: null })).rejects.toMatchObject({ code: "E2077" });
    await expect(items.patch("a", { id: "x" })).rejects.toMatchObject({ code: "E2076" });
    await expect(items.patch("a", { labels: null })).resolves.toBeDefined();
  });

  it("looks up field names as escaped JSON Pointer tokens", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : json(updated)));
    const items = client(server.fetch, true).resource<Record<string, unknown>>("items", { schema: "wire_items" });
    // The Go schema holds "/unit~1si~0v" for the field named "unit/si~v".
    await expect(items.patch("a", { "unit/si~v": "kg" })).resolves.toBeDefined();
    await expect(items.patch("a", { "unit~1si~0v": "kg" })).rejects.toMatchObject({ code: "E2076" });
  });
});

describe("facets", () => {
  it("sends the recorded list for no rows, by GET and past maxURLLength by listBodyMethod, and reads its counts", async () => {
    const recorded = exchange<{ facets: FacetResult }>("facets").response.body;
    const server = replay(exchange("facets"), exchange("facets_post"), exchange("facets_query"));
    const filter = { name: { $ne: "echo" } };
    const res = await client(server.fetch).resource<WireItem>("wire_items").facets(["name"], { filter });
    expect(res).toEqual(recorded.facets);
    expect(res["name"]?.map((b) => b.key)).toEqual(["alpha", "bravo", "charlie", "delta"]);
    const bound = (server.calls[0]?.url.href.length ?? 0) - 1;
    for (const listBodyMethod of ["POST", "QUERY"] as const) {
      const bounded = createClient({ baseURL: "https://api.test", fetch: server.fetch, maxURLLength: bound, listBodyMethod });
      expect(await bounded.resource<WireItem>("wire_items").facets(["name"], { filter }), listBodyMethod).toEqual(recorded.facets);
    }
    expect(server.calls.map((c) => c.method)).toEqual(["GET", "POST", "QUERY"]);
  });

  it("sends the search the counts describe", async () => {
    const server = fakeServer(() => json(noRows()));
    await client(server.fetch).resource<WireItem>("items", { schema: "wire_items" }).facets(["name"], { search: "cordless drill" });
    expect(server.calls[0]?.url.searchParams.get(wire.params["ParamSearch"] ?? "")).toBe("cordless drill");
  });
});

// outcome is what a call settled with: its value, or its error's class and
// fields, so two calls' outcomes are equal only when they decoded an answer
// alike.
async function outcome(call: Promise<unknown>): Promise<unknown> {
  try {
    return { value: await call };
  } catch (error) {
    if (!(error instanceof Error)) throw error;
    return { error: error.constructor, message: error.message, fields: Object.fromEntries(Object.entries(error)) };
  }
}

// The routes a generated SDK binds beside quarry's: create, get, delete and
// the rest go through request, on the client or on a handle.
describe("request", () => {
  interface NewItem {
    name: string;
  }

  const sends: { name: string; send: (c: Client) => Promise<unknown>; want: { method: string; url: string; body?: unknown } }[] = [
    {
      name: "a body and a query to a path below baseURL",
      send: (c) => c.request<WireItem, NewItem>("POST", "/items/", { body: { name: "alpha" }, query: { dry_run: "true" } }),
      want: { method: "POST", url: "https://api.test/v1/items?dry_run=true", body: { name: "alpha" } },
    },
    {
      name: "the row of a one-column key, its value escaped",
      send: (c) => c.resource<WireItem>("items").request("GET", { key: "a/b" }),
      want: { method: "GET", url: "https://api.test/v1/items/a%2Fb" },
    },
    {
      name: "the row of a two-column key, a segment per column",
      send: (c) => c.resource<WireStock, [string, string]>("stock").request("PUT", { key: ["w 1", "a/b"], body: { warehouse_id: "w 1", sku: "a/b", qty: 3 } }),
      want: { method: "PUT", url: "https://api.test/v1/stock/w%201/a%2Fb", body: { warehouse_id: "w 1", sku: "a/b", qty: 3 } },
    },
    {
      name: "a path below a row",
      send: (c) => c.resource<WireItem>("items").request("POST", { key: 12345678901234567890n, path: "/archive/" }),
      want: { method: "POST", url: "https://api.test/v1/items/12345678901234567890/archive" },
    },
    {
      name: "a path below the collection, with a repeated parameter",
      send: (c) => c.resource<WireItem>("shop/items").request("GET", { path: "search", query: new URLSearchParams([["tag", "a"], ["tag", "b c"]]) }),
      want: { method: "GET", url: "https://api.test/v1/shop/items/search?tag=a&tag=b+c" },
    },
    {
      name: "the collection, and a JSON null body as a body",
      send: (c) => c.resource<WireItem>("items").request("POST", { body: null }),
      want: { method: "POST", url: "https://api.test/v1/items", body: null },
    },
  ];

  it.each(sends)("sends $name, with the client's headers and the call's", async ({ send, want }) => {
    const server = fakeServer(() => json({ id: "a" }));
    const c = createClient({ baseURL: "https://api.test/v1/", fetch: server.fetch, headers: { Authorization: "Bearer t" } });
    await send(c);
    const call = server.calls[0];
    expect({ method: call?.method, url: call?.url.href, body: call?.body }).toEqual({ body: undefined, ...want });
    expect(call?.headers.get("Accept")).toBe("application/json, application/problem+json");
    expect(call?.headers.get("Authorization")).toBe("Bearer t");
    expect(call?.headers.get("Content-Type")).toBe("body" in want ? "application/json" : null);
    expect(server.calls).toHaveLength(1);
  });

  // testdata/request_paths.json holds paths below a request's target and
  // what each sends, or that it is refused before anything is sent. Go's
  // quarryclient holds Call.Path to the same file.
  interface RequestPathCase {
    name: string;
    path: string;
    sent?: string;
    refused?: boolean;
  }
  const requestPaths = (JSON.parse(readFileSync(new URL("../../../testdata/request_paths.json", import.meta.url), "utf8")) as { cases: RequestPathCase[] }).cases;

  it.each(requestPaths)("sends a path below its target, or refuses it: $name", async ({ path, sent, refused }) => {
    const server = fakeServer(() => json({}));
    const c = createClient({ baseURL: "https://api.test/v1", fetch: server.fetch });
    const forms = [
      { call: () => c.request("POST", path), target: "https://api.test/v1" },
      { call: () => c.resource<WireItem>("items").request("POST", { path }), target: "https://api.test/v1/items" },
      { call: () => c.resource<WireItem>("items").request("POST", { key: "a", path }), target: "https://api.test/v1/items/a" },
    ];
    for (const form of forms) {
      if (refused) {
        await expect(form.call()).rejects.toBeInstanceOf(RangeError);
        continue;
      }
      await form.call();
      expect(server.calls.at(-1)?.url.href).toBe(sent === "" ? form.target : `${form.target}/${sent ?? ""}`);
    }
    expect(server.calls).toHaveLength(refused ? 0 : forms.length);
  });

  it("refuses a resource path or schema prefix no request path may be", () => {
    const c = createClient({ baseURL: "https://api.test/v1", fetch: fakeServer(() => json({})).fetch });
    expect(() => c.resource("items/../admin")).toThrow(RangeError);
    expect(() => c.resource("items?x=1")).toThrow(RangeError);
    expect(() => c.resource("shop/%2e%2e")).toThrow(RangeError);
    expect(() => createClient({ baseURL: "https://api.test", schemaPrefix: "meta/../x" })).toThrow(RangeError);
    expect(() => createClient({ baseURL: "https://api.test", schemaPrefix: "meta\tx" })).toThrow(RangeError);
  });

  it("sends a call's headers over the client's", async () => {
    const server = fakeServer(() => json({}));
    const c = createClient({ baseURL: "https://api.test", fetch: server.fetch, headers: { Authorization: "Bearer t" } });
    await c.request("POST", "items", { body: {} }, { headers: { authorization: "Bearer u", "Idempotency-Key": "k1" } });
    expect(server.calls[0]?.headers.get("Authorization")).toBe("Bearer u");
    expect(server.calls[0]?.headers.get("Idempotency-Key")).toBe("k1");
  });

  // Replaying quarry's recorded exchanges through request holds its path,
  // key segments, body and answers to the requests the Go client builds and
  // the answers quarry's routes gave.
  it("sends the recorded requests and reads the recorded answers as patch, list and schema read them", async () => {
    const recordedQuery = (call: WireCall) =>
      new URLSearchParams(Object.entries(call.request.query ?? {}).flatMap(([name, values]) => values.map((v) => [name, v])));
    const patched = exchange<PatchResult<WireStock>>("patch_composite_key");
    const listed = exchange<ListResult<WireItem>>("list_total");
    const refused = exchange<Record<string, unknown>>("error");
    const missing = exchange<Record<string, unknown>>("schema_not_found");
    const c = client(replay(patched, listed, refused, missing).fetch);

    const stock = c.resource<WireStock, [string, string]>("wire_stock");
    await expect(stock.request<PatchResult<WireStock>, PatchInput<WireStock>>("PATCH", { key: ["w1", "a/b"], body: { qty: 3 } }))
      .resolves.toEqual(patched.response.body);
    await expect(c.request<ListResult<WireItem>>("GET", "wire_items", { query: recordedQuery(listed) })).resolves.toEqual(listed.response.body);
    await expect(c.request("GET", "wire_items", { query: recordedQuery(refused) })).rejects.toMatchObject({
      status: 422, code: "E2071", body: refused.response.body, problem: undefined,
    });
    const err = await c.request("GET", "schemas/gadgets").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status: 404, code: "E2078", body: missing.response.body });
  });

  // The reads and writes of a row reach quarry's routes through request
  // too, with header fields the typed methods do not send (a Prefer): each
  // request, headers and all, is the recorded one, and each answer or
  // refusal the recorded one.
  it("sends the recorded reads and writes of a row through request", async () => {
    const names = [
      "get", "get_masked", "get_not_found", "create", "create_many", "create_conflict", "replace", "replace_stale",
      "patch_minimal", "preference_refused", "delete", "delete_many", "delete_composite_key", "restore_composite_key",
    ];
    const c = client(replay(...names.map((name) => exchange(name))).fetch);
    const items = c.resource<WireItem>("wire_items");
    const stock = c.resource<WireStock, [string, string]>("wire_stock");
    const answer = (name: string) => exchange(name).response.body;
    const refusal = (name: string) => {
      const { status, body } = exchange<{ code: string }>(name).response;
      return { status, code: body.code, body };
    };

    await expect(items.request("GET", { key: "b" })).resolves.toEqual(answer("get"));
    await expect(items.request("GET", { key: "b", query: { fields: "name" } })).resolves.toEqual(answer("get_masked"));
    await expect(items.request("GET", { key: "f" })).rejects.toMatchObject(refusal("get_not_found"));

    await expect(items.request("POST", { body: { id: "f", name: "alpha", labels: {} } })).resolves.toEqual(answer("create"));
    const two = [{ id: "g", name: "bravo", labels: {} }, { id: "h", name: "charlie", labels: {} }];
    await expect(items.request("POST", { body: two })).resolves.toEqual(answer("create_many"));
    await expect(items.request("POST", { body: { id: "f", name: "delta", labels: {} } })).rejects.toMatchObject(refusal("create_conflict"));

    const tag = exchange("create").response.header?.["ETag"] ?? "";
    expect(tag).not.toBe("");
    const put = { id: "f", name: "bravo", labels: { env: "dev" }, "unit/si~v": "kg" };
    await expect(items.request("PUT", { key: "f", body: put }, { headers: { "If-Match": tag } })).resolves.toEqual(answer("replace"));
    const stale = { id: "f", name: "charlie", labels: {}, "unit/si~v": null };
    await expect(items.request("PUT", { key: "f", body: stale }, { headers: { "If-Match": tag } })).rejects.toMatchObject(refusal("replace_stale"));

    await expect(items.request<undefined>("PATCH", { key: "f", body: { name: "delta" }, response: "none" }, { headers: { Prefer: "return=minimal" } })).resolves.toBeUndefined();
    const strict = { headers: { Prefer: "handling=strict, respond-async" } };
    await expect(items.request("PATCH", { key: "f", body: { name: "echo" } }, strict)).rejects.toMatchObject(refusal("preference_refused"));

    await expect(items.request("DELETE", { key: "f" })).resolves.toEqual(answer("delete"));
    await expect(items.request("DELETE", { query: new URLSearchParams([["id[]", "g"], ["id[]", "zz"]]) })).resolves.toEqual(answer("delete_many"));
    await expect(stock.request("DELETE", { key: ["w2", "a/b"] })).resolves.toEqual(answer("delete_composite_key"));
    await expect(stock.request("POST", { key: ["w2", "a/b"], path: "restore" })).resolves.toEqual(answer("restore_composite_key"));
  });

  const updated = exchange<PatchResult<WireItem>>("patch").response.body;
  const answers: { name: string; response: () => Response }[] = [
    { name: "a JSON 200", response: () => json(updated) },
    { name: "a 204", response: () => new Response(null, { status: 204 }) },
    { name: "an empty 200", response: () => new Response("", { status: 200 }) },
    { name: "an HTML 200", response: () => new Response("<html>ok</html>", { status: 200, headers: { "Content-Type": "text/html" } }) },
    { name: "a parse error body", response: () => json(exchange("error").response.body, 422) },
    {
      name: "a problem document with field errors",
      response: () => new Response(JSON.stringify({ type: "https://example.net/validation-error", title: "Invalid", status: 422, code: "E2077", errors: [{ pointer: "#/name", detail: "too long" }] }), {
        status: 422, headers: { "Content-Type": "application/problem+json" },
      }),
    },
    { name: "an HTML 502", response: () => new Response("<html>bad gateway</html>", { status: 502, statusText: "Bad Gateway" }) },
  ];

  describe.each([false, true])("with validateBeforeSend %s", (validate) => {
    const answering = (response: () => Response) => fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : response()));

    it.each(answers)("reads $name as patch reads it, sending nothing else", async ({ response }) => {
      const patchServer = answering(response);
      const viaPatch = await outcome(client(patchServer.fetch, validate).resource<WireItem>("items", { schema: "wire_items" }).patch("a", { name: "bravo" }));
      const requestServer = answering(response);
      const items = client(requestServer.fetch, validate).resource<WireItem>("items", { schema: "wire_items" });
      const viaRequest = await outcome(items.request<PatchResult<WireItem>>("PATCH", { key: "a", body: { name: "bravo" } }));

      expect(viaRequest).toEqual(viaPatch);
      const sent = (calls: Call[]) => calls.filter((c) => c.method === "PATCH").map((c) => ({ url: c.url.href, body: c.body }));
      expect(sent(requestServer.calls)).toEqual(sent(patchServer.calls));
      expect(requestServer.calls).toHaveLength(1);
    });

    it.each(answers)("resolves undefined on a 2xx and rejects a non-2xx as patch does under response none: $name", async ({ response }) => {
      const patchOutcome = await outcome(client(answering(response).fetch, validate).resource<WireItem>("items", { schema: "wire_items" }).patch("a", { name: "bravo" }));
      let answered: Response | undefined;
      const server = fakeServer(() => {
        answered = response();
        return answered;
      });
      const got = await outcome(client(server.fetch, validate).resource<WireItem>("items").request<undefined>("DELETE", { key: "a", response: "none" }));

      if (answered?.ok) {
        expect(got).toEqual({ value: undefined });
        // A body the call does not read is cancelled, which releases the connection.
        expect(answered.body === null || answered.bodyUsed).toBe(true);
      } else {
        expect(got).toEqual(patchOutcome);
      }
      expect(server.calls.map((c) => c.method)).toEqual(["DELETE"]);
    });

    it("refuses a non-finite number in the body before sending anything", async () => {
      const server = fakeServer(() => json({}));
      const c = client(server.fetch, validate);
      const nan = { name: "NonFiniteNumberError", payload: "request body", pointer: "/labels/readings/1", value: Number.NEGATIVE_INFINITY };
      const body = { name: "alpha", labels: { readings: [1, Number.NEGATIVE_INFINITY] } };
      await expect(c.request("POST", "items", { body })).rejects.toMatchObject(nan);
      await expect(c.resource<WireItem>("items", { schema: "wire_items" }).request("PUT", { key: "a", body })).rejects.toMatchObject(nan);
      await expect(c.request("POST", "items", { body: Number.NaN })).rejects.toMatchObject({ payload: "request body", pointer: "" });
      await expect(c.request("POST", "items", { body })).rejects.toBeInstanceOf(NonFiniteNumberError);
      expect(server.calls).toHaveLength(0);
    });
  });

  it("ends on its signal's abort with the signal's reason, in flight or before", async () => {
    const server = heldServer();
    const { request } = client(server.fetch).resource<WireItem>("items");
    const controller = new AbortController();

    const pending = request<undefined>("DELETE", { key: "a", response: "none" }, { signal: controller.signal });
    expect(server.requests).toHaveLength(1);
    controller.abort(new Error("navigated away"));
    await expect(pending).rejects.toThrow("navigated away");
    expect(server.requests[0]?.signal.aborted).toBe(true);

    await expect(request("GET", { key: "a" }, { signal: AbortSignal.abort() })).rejects.toMatchObject({ name: "AbortError" });
  });

  it("refuses a key no path segment carries before sending", async () => {
    const server = fakeServer(() => json({}));
    const items = client(server.fetch).resource<WireItem>("items");
    for (const key of ["", ".", "..", Number.NaN, Number.POSITIVE_INFINITY]) {
      await expect(items.request("GET", { key }), String(key)).rejects.toBeInstanceOf(RangeError);
    }
    await expect(items.request("GET", { key: [] as unknown as string })).rejects.toBeInstanceOf(RangeError);
    await expect(items.request("GET", { key: {} as unknown as string })).rejects.toBeInstanceOf(TypeError);
    await expect(client(server.fetch).resource<WireStock, [string, string]>("stock").request("GET", { key: ["w1", ".."] })).rejects.toBeInstanceOf(RangeError);
    expect(server.calls).toHaveLength(0);
  });

  it("takes the key, body and response types the caller states", async () => {
    const server = fakeServer(() => new Response(null, { status: 204 }));
    const stock = client(server.fetch).resource<WireStock, [string, string]>("stock");
    // @ts-expect-error a key of two columns takes two values
    await stock.request<undefined>("DELETE", { key: ["w1"], response: "none" });
    // @ts-expect-error the body is the type the caller states
    await stock.request<undefined, Pick<WireStock, "qty">>("POST", { body: { qty: "3" }, response: "none" });
    // @ts-expect-error a call that reads no body resolves undefined, which a row is not
    await stock.request<WireStock>("DELETE", { key: ["w1", "a"], response: "none" });
    const gone = stock.request<undefined>("DELETE", { key: ["w1", "a"], response: "none" });
    expectTypeOf(gone).resolves.toBeUndefined();
    await expect(gone).resolves.toBeUndefined();
    const created = stock.request<WireStock, WireStock>("POST", { body: { warehouse_id: "w1", sku: "a", qty: 1 } });
    expectTypeOf(created).resolves.toEqualTypeOf<WireStock>();
    await expect(created).rejects.toBeInstanceOf(ResponseError);
  });
});

// The example server's mux (quarry/examples/server/server.go): its route
// patterns exactly, http.ServeMux's 307 for a path holding "//", and 404
// text/plain for anything else, so a URL the client builds wrong fails here
// as it would against the server.
function exampleServer(schemas: Record<string, ResourceSchema>) {
  const page = { items: [], page_info: { has_next_page: false, has_prev_page: false } };
  return fakeServer(({ method, url }) => {
    const path = url.pathname;
    if (path.includes("//")) return new Response(null, { status: 307, headers: { Location: path.replace(/\/{2,}/g, "/") } });
    const schemaRoute = /^\/api\/schemas\/([^/]+)$/.exec(path);
    if (method === "GET" && schemaRoute) {
      const doc = schemas[decodeURIComponent(schemaRoute[1] ?? "")];
      return doc ? json(doc) : json({ code: "E2078", message: "no schema registered" }, 404);
    }
    if (method === "GET" && path === "/api/schemas") return json({ schemas: Object.values(schemas) });
    for (const name of Object.keys(schemas)) {
      const collection = name === "work_orders" ? "work-orders" : name;
      if (path === `/api/${collection}` && (method === "GET" || method === "POST")) return json(page);
    }
    return new Response("404 page not found\n", { status: 404, headers: { "Content-Type": "text/plain; charset=utf-8" } });
  });
}

describe("routes", () => {
  const products: ResourceSchema = { ...schema, resource: "products" };
  const workOrders: ResourceSchema = { ...schema, resource: "work_orders" };
  const atAPI = (fetchFn: typeof globalThis.fetch) =>
    createClient({ baseURL: "https://api.test/api", fetch: fetchFn, validateBeforeSend: true });

  it("reaches the list and the schema routes of the example server with default options", async () => {
    const server = exampleServer({ products });
    const res = atAPI(server.fetch).resource<WireItem>("products");
    await expect(res.list({ filter: { name: "alpha" } })).resolves.toBeDefined();
    await expect(res.schema()).resolves.toEqual(products);
    expect(server.calls.map((c) => `${c.method} ${c.url.pathname}`)).toEqual(["GET /api/schemas/products", "GET /api/products"]);
  });

  it("fetches a collection's schema under its registry name", async () => {
    const server = exampleServer({ work_orders: workOrders });
    const res = atAPI(server.fetch).resource<WireItem>("work-orders", { schema: "work_orders" });
    await expect(res.list({ filter: { name: "alpha" } })).resolves.toBeDefined();
    expect(server.calls.map((c) => c.url.pathname)).toEqual(["/api/schemas/work_orders", "/api/work-orders"]);
  });

  it("caches schemas() by registry name, so a handle's schema() sends nothing", async () => {
    const server = exampleServer({ products, work_orders: workOrders });
    const c = atAPI(server.fetch);
    await c.schemas();
    await c.resource<WireItem>("products").schema();
    await c.resource<WireItem>("work-orders", { schema: "work_orders" }).schema();
    expect(server.calls.map((call) => call.url.pathname)).toEqual(["/api/schemas"]);
  });

  it("refuses a schema document for another resource than requested", async () => {
    const server = fakeServer(() => json(schema));
    await expect(client(server.fetch).resource<WireItem>("items").schema()).rejects.toMatchObject({
      name: "SchemaResourceError", requested: "items", resource: "wire_items",
    });
    await expect(client(server.fetch).resource<WireItem>("items").schema()).rejects.toBeInstanceOf(SchemaResourceError);
  });

  it("joins segments with one slash and puts schemas under schemaPrefix", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : json(page(0))));
    const c = createClient({ baseURL: "https://api.test/v1/", fetch: server.fetch, schemaPrefix: "/meta/", validateBeforeSend: true });
    await c.resource<WireItem>("/items/", { schema: "wire_items" }).list();
    await c.resource<WireItem>("shop/items", { schema: "wire_items" }).list();
    expect(server.calls.map((call) => call.url.pathname)).toEqual(["/v1/meta/schemas/wire_items", "/v1/items", "/v1/shop/items"]);
  });

  it("defaults a nested path's registry name to its last segment", async () => {
    const server = fakeServer(() => json(schema));
    await client(server.fetch).resource<WireItem>("shop/wire_items").schema();
    expect(server.calls[0]?.url.pathname).toBe("/schemas/wire_items");
  });

  it("refuses an empty path or schema name", () => {
    const c = client(fakeServer(() => json({})).fetch);
    expect(() => c.resource("")).toThrow(RangeError);
    expect(() => c.resource("/")).toThrow(RangeError);
    expect(() => c.resource("items", { schema: "" })).toThrow(RangeError);
    expect(() => c.resource("items", { schema: "a/b" })).toThrow(RangeError);
  });
});

describe("headers", () => {
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };

  it("lets a lower-case override replace a default rather than join it", async () => {
    const server = fakeServer(() => json(empty));
    const c = createClient({ baseURL: "https://api.test", fetch: server.fetch, headers: { accept: "application/json" } });
    await c.resource<WireItem>("items").list({}, { method: "POST", headers: { "content-type": "application/json; charset=utf-8" } });
    expect(server.calls[0]?.headers.get("Content-Type")).toBe("application/json; charset=utf-8");
    expect(server.calls[0]?.headers.get("Accept")).toBe("application/json");
  });

  it("sends Content-Type only with a body", async () => {
    const server = fakeServer((call) => (isNoRows(call) ? json(noRows()) : json(empty)));
    const items = client(server.fetch).resource<WireItem>("items");
    await items.list();
    await items.facets(["name"]);
    await items.list({}, { method: "POST" });
    expect(server.calls.map((c) => c.headers.get("Content-Type"))).toEqual([null, null, "application/json"]);
  });
});

describe("2xx responses without a JSON body", () => {
  const cases: { name: string; response: () => Response; status: number }[] = [
    { name: "a 204", response: () => new Response(null, { status: 204 }), status: 204 },
    { name: "an empty 200", response: () => new Response("", { status: 200 }), status: 200 },
    { name: "an HTML 200", response: () => new Response("<html>ok</html>", { status: 200, headers: { "Content-Type": "text/html" } }), status: 200 },
  ];

  it.each(cases)("reject $name with a ResponseError carrying the status", async ({ response, status }) => {
    const err = await client(fakeServer(response).fetch).resource<WireItem>("items").patch("a", { name: "b" }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ResponseError);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({ status, code: "", url: "https://api.test/items/a" });
  });
});

describe("response bodies past maxResponseBytes", () => {
  // streamed is an answer whose body is a JSON string of bytes bytes, sent
  // in chunks of at most chunk bytes, and how much of it was pulled and
  // whether the client cancelled the rest.
  function streamed(bytes: number, status: number, chunk: number) {
    const body = new TextEncoder().encode(JSON.stringify("a".repeat(bytes - 2)));
    const seen = { pulled: 0, cancelled: false };
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) {
        if (seen.pulled >= body.length) {
          controller.close();
          return;
        }
        const next = body.subarray(seen.pulled, seen.pulled + chunk);
        seen.pulled += next.length;
        controller.enqueue(next);
      },
      cancel() {
        seen.cancelled = true;
      },
    }, { highWaterMark: 0 });
    const response = new Response(stream, { status, headers: { "Content-Type": "application/json" } });
    return { response, seen };
  }

  function bounded(response: Response, maxResponseBytes?: number) {
    const cfg = maxResponseBytes === undefined ? {} : { maxResponseBytes };
    return createClient({ baseURL: "https://api.test", fetch: () => Promise.resolve(response), ...cfg });
  }

  it("reads a 2xx body of the bound", async () => {
    const { response, seen } = streamed(64, 200, 10);
    await expect(bounded(response, 64).request("GET", "x")).resolves.toBe("a".repeat(62));
    expect(seen.cancelled).toBe(false);
  });

  it("rejects a 2xx body past the bound with a ResponseTooLargeError, reading no more of it", async () => {
    const { response, seen } = streamed(65, 200, 10);
    const err = await bounded(response, 64).request("GET", "x").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ResponseTooLargeError);
    expect(err).toBeInstanceOf(ResponseError);
    expect(err).toMatchObject({ status: 200, code: "", url: "https://api.test/x", limit: 64 });
    expect(seen.cancelled).toBe(true);
    expect(seen.pulled).toBeLessThanOrEqual(70);
  });

  it("reads a refused request's body past the bound as no body, the bound its cause", async () => {
    const { response, seen } = streamed(65, 422, 10);
    const err = await bounded(response, 64).resource<WireItem>("items").list().catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).not.toBeInstanceOf(ResponseError);
    expect(err).toMatchObject({ status: 422, code: "" });
    expect((err as ApiError).cause).toBeInstanceOf(ResponseTooLargeError);
    expect(seen.cancelled).toBe(true);
  });

  it("bounds a body at 10 MiB by default, as Go quarryclient does", async () => {
    const { response, seen } = streamed(10 * 1024 * 1024 + 1, 200, 1024 * 1024);
    await expect(bounded(response).request("GET", "x")).rejects.toMatchObject({ name: "ResponseTooLargeError", limit: 10 * 1024 * 1024 });
    expect(seen.cancelled).toBe(true);
  });

  it.each([0, -1, Number.NaN, Number.POSITIVE_INFINITY, 1.5, 2 ** 53])("refuses a bound of %s", (maxResponseBytes) => {
    expect(() => createClient({ baseURL: "https://api.test", maxResponseBytes })).toThrow(RangeError);
  });
});

describe("timeout", () => {
  it.each([0, -1, Number.NaN, Number.POSITIVE_INFINITY, 1.5, 2 ** 32])("refuses %s", (timeout) => {
    expect(() => createClient({ baseURL: "https://api.test", timeout })).toThrow(RangeError);
  });
  it("takes a positive integer up to 2^32 - 1", () => {
    expect(() => createClient({ baseURL: "https://api.test", timeout: 1 })).not.toThrow();
    expect(() => createClient({ baseURL: "https://api.test", timeout: 2 ** 32 - 1 })).not.toThrow();
  });
});

describe("list members", () => {
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };
  const p = (name: string): string => wire.params[name] ?? `missing ${name}`;

  it("sends fields on both transports", async () => {
    const server = fakeServer(() => json(empty));
    const items = client(server.fetch).resource<WireItem>("items");
    await items.list({ fields: ["id", "name"] });
    await items.list({ fields: ["id", "name"] }, { method: "POST" });
    expect(server.calls[0]?.url.searchParams.get(p("ParamFields"))).toBe("id,name");
    expect(server.calls[1]?.body).toEqual({ [p("ParamFields")]: ["id", "name"] });
  });

  it("sends an expansion's mask under its relation's parameter on both transports", async () => {
    const server = fakeServer(() => json(empty));
    const items = client(server.fetch).resource<WireItem>("items");
    const opts = { expand: ["parts", "tags"], expandFields: { parts: ["id", "state"], tags: [] } };
    await items.list(opts);
    await items.list(opts, { method: "POST" });
    expect(Object.fromEntries(server.calls[0]?.url.searchParams ?? [])).toEqual({ [p("ParamExpand")]: "parts,tags", "fields[parts]": "id,state" });
    expect(server.calls[1]?.body).toEqual({ [p("ParamExpand")]: ["parts", "tags"], "fields[parts]": ["id", "state"] });
  });

  it("leaves zero members out, as the Go client does", async () => {
    const server = fakeServer(() => json(empty));
    const items = client(server.fetch).resource<WireItem>("items");
    const zero = { sort: [], pageSize: 0, include: [], facets: [], fields: [], expand: [], expandFields: { parts: [] }, search: "", cursor: "" };
    await items.list(zero);
    await items.list(zero, { method: "POST" });
    expect(server.calls[0]?.url.search).toBe("");
    expect(server.calls[1]?.body).toEqual({});
  });
});

describe("requests the server would misroute", () => {
  // An empty segment is no segment, and URL parsing drops "." and "..",
  // escaped or not: each would PATCH another path than the row's.
  it("refuses a key no path segment carries, and patchMany without ids, before sending", async () => {
    const server = fakeServer(() => json({ updated: [] }));
    const items = client(server.fetch).resource<WireItem>("items");
    for (const key of ["", ".", "..", Number.NaN, Number.POSITIVE_INFINITY]) {
      await expect(items.patch(key, { name: "a" })).rejects.toBeInstanceOf(RangeError);
    }
    await expect(client(server.fetch).resource<WireStock, [string, string]>("stock").patch(["w1", ".."], { qty: 1 })).rejects.toBeInstanceOf(RangeError);
    await expect(items.patch([] as unknown as string, { name: "a" })).rejects.toBeInstanceOf(RangeError);
    await expect(items.patch({} as unknown as string, { name: "a" })).rejects.toBeInstanceOf(TypeError);
    await expect(items.patchMany([], { name: "a" })).rejects.toBeInstanceOf(RangeError);
    expect(server.calls).toHaveLength(0);
  });
});

describe("validation before sending", () => {
  const facetServer = () => fakeServer((call) => {
    if (call.url.pathname.endsWith("/schemas/wire_parts")) return json(related["wire_parts"]);
    if (call.url.pathname.includes("/schemas/")) return json(schema);
    return json(isNoRows(call) ? noRows() : page(0));
  });

  it("validates facets' fields and their filter's relation predicates as list does", async () => {
    const server = facetServer();
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(items.facets(["nope" as "name"])).rejects.toMatchObject({ code: "E2071" });
    await expect(items.facets(["labels"])).rejects.toMatchObject({ code: "E2071" });
    await expect(items.facets(["name"], { filter: { parts: { $some: { nope: 1 } } } as never })).rejects.toBeInstanceOf(SchemaValidationError);
    await expect(items.facets(["name"])).resolves.toEqual({});
    expect(server.calls.filter(isNoRows)).toHaveLength(1);
  });

  // exchange serves a list's facets only to a resource whose operations name
  // them, refusing any other after the list parses (E2067 on facets), and
  // the OpenAPI document offers them by the same list.
  it("refuses facets of a resource whose operations do not serve them, after the list's other checks", async () => {
    const operations = (schema.operations ?? []).filter((op) => op !== "facets");
    const unfaceted = { ...schema, operations };
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(unfaceted);
      return json(isNoRows(call) ? noRows() : page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const refusal = { code: "E2067", field: "facets", detail: `${schema.resource} serves no facets` };
    await expect(items.facets(["name"])).rejects.toMatchObject(refusal);
    await expect(items.list({ facets: ["name"] })).rejects.toMatchObject(refusal);
    await expect(items.list({ facets: ["nope"] })).rejects.toMatchObject({ code: "E2071", field: "nope" });
    await expect(items.list({ facets: ["name"], fields: ["nope"] })).rejects.toMatchObject({ code: "E2071", field: "nope" });
    await expect(items.list({ facets: [" "] })).resolves.toBeDefined();
    await expect(items.list()).resolves.toBeDefined();
    expect(server.calls.filter((call) => !call.url.pathname.includes("/schemas/"))).toHaveLength(2);

    const v = await items.validator();
    expect(v.serves("facets")).toBe(false);
    expect(v.serves("list")).toBe(true);
    expect(v.facetableFields()).toEqual([]);
  });

  it("takes a document that lists no operations to serve every one", async () => {
    const unlisted: ResourceSchema = { ...schema };
    delete unlisted.operations;
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(unlisted);
      return json(isNoRows(call) ? noRows() : page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(items.facets(["name"])).resolves.toEqual({});
    const v = await items.validator();
    expect(v.serves("facets")).toBe(true);
    expect(v.facetableFields()).toContain("name");
  });

  // The document states whether a list may ask for deleted rows
  // (list.deleted_rows); one from a server that predates the member says
  // neither, and the client leaves include_deleted to the server.
  const deletedRowsCases = [
    { name: "a resource that keeps deleted rows", deletedRows: true, refused: false },
    { name: "a resource that keeps none", deletedRows: false, refused: true },
    { name: "a document that predates deleted_rows", deletedRows: undefined, refused: false },
  ];
  it.each(deletedRowsCases)("checks includeDeleted against the document: $name", async (c) => {
    const bounds = { default_page_size: 50, max_page_size: 1000, max_expand_rows: 500 };
    const list = c.deletedRows === undefined ? bounds : { ...bounds, deleted_rows: c.deletedRows };
    const document: ResourceSchema = { ...schema, list };
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(document);
      return json(page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const listing = items.list({ includeDeleted: true });
    if (c.refused) {
      await expect(listing).rejects.toMatchObject({ code: "E2067", field: "include_deleted" });
    } else {
      await expect(listing).resolves.toBeDefined();
    }
    const sent = server.calls.filter((call) => !call.url.pathname.includes("/schemas/"));
    expect(sent).toHaveLength(c.refused ? 0 : 1);
  });

  // The document states the include_total values a list may give
  // (list.totals); one from a server that predates the member says
  // neither, and the client leaves include_total to the server.
  const totalsCases = [
    { name: "a resource that answers every total", totals: ["exact", "estimated"] as IncludeTotal[], refused: false },
    { name: "a resource that answers estimated totals alone", totals: ["estimated"] as IncludeTotal[], refused: true },
    { name: "a document that predates totals", totals: undefined, refused: false },
  ];
  it.each(totalsCases)("checks an exact includeTotal against the document: $name", async (c) => {
    const bounds = { default_page_size: 50, max_page_size: 1000, max_expand_rows: 500 };
    const list = c.totals === undefined ? bounds : { ...bounds, totals: c.totals };
    const document: ResourceSchema = { ...schema, list };
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(document);
      return json(page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const listing = items.list({ includeTotal: "exact" });
    if (c.refused) {
      await expect(listing).rejects.toMatchObject({ code: "E2067", field: "include_total" });
    } else {
      await expect(listing).resolves.toBeDefined();
    }
    const sent = server.calls.filter((call) => !call.url.pathname.includes("/schemas/"));
    expect(sent).toHaveLength(c.refused ? 0 : 1);
  });

  // An empty includeTotal from an untyped caller is never sent, so the
  // server lists without a total and the client does not refuse it.
  it("leaves an empty includeTotal unchecked, as it is never sent", async () => {
    const document: ResourceSchema = { ...schema, list: { default_page_size: 50, max_page_size: 1000, max_expand_rows: 500, totals: ["estimated"] } };
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(document);
      return json(page(0));
    });
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(items.list({ includeTotal: "" as IncludeTotal })).resolves.toBeDefined();
    const sent = server.calls.filter((call) => !call.url.pathname.includes("/schemas/"));
    expect(sent).toHaveLength(1);
    expect(sent[0]?.url.searchParams.has("include_total")).toBe(false);
  });

  it("validates an expansion and each mask against its target's schema", async () => {
    const server = facetServer();
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(items.list({ expand: ["parts"], expandFields: { parts: ["state", "id"] } })).resolves.toBeDefined();
    await expect(items.list({ expand: ["nope"] })).rejects.toMatchObject({ code: "E2071", field: "nope" });
    await expect(items.list({ expand: ["tags"] })).rejects.toMatchObject({ code: "E2083", field: "tags" });
    await expect(items.list({ expand: ["name"] })).rejects.toMatchObject({ code: "E2083", field: "name" });
    await expect(items.list({ expandFields: { parts: ["state"] } })).rejects.toMatchObject({ code: "E2067", field: "fields[parts]" });
    await expect(items.list({ expand: ["parts"], expandFields: { parts: ["name"] } })).rejects.toMatchObject({ code: "E2071", field: "name" });
    await expect(items.list({ expand: ["parts"], expandFields: { parts: [] } })).resolves.toBeDefined();
    expect(server.calls.filter((c) => c.url.pathname.endsWith("/schemas/wire_parts"))).toHaveLength(1);
  });

  // An endpoint may have page sizes of its own (quarry.PageBounds), which the
  // schema document does not state, so only the server tells a page too large
  // to expand: the client sends such a list and reads the refusal.
  it.each(expandCases)("leaves an expansion's page to the server: $name", async (c) => {
    const refusal = c.error;
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(expandSchema(c));
      if (refusal) return json({ code: refusal.code, message: refusal.message, details: { parameter: refusal.parameter } }, 422);
      return json({ items: [], page_info: { has_next_page: false, has_prev_page: false } });
    });
    const owners = client(server.fetch, true).resource<{ id: string }>("owners", { schema: "owners" });
    const listing = owners.list({ expand: c.expand, pageSize: c.page_size });
    const refusedName = refusal?.field !== undefined;
    if (refusal === undefined) {
      await expect(listing).resolves.toMatchObject({ items: [] });
    } else {
      const err = await listing.catch((e: unknown) => e);
      expect(err).toBeInstanceOf(refusedName ? SchemaValidationError : ApiError);
      expect(err).toMatchObject({ code: refusal.code });
    }
    const sent = server.calls.filter((call) => !call.url.pathname.includes("/schemas/"));
    expect(sent).toHaveLength(refusedName ? 0 : 1);
    if (c.page_size !== 0 && !refusedName) expect(sent[0]?.url.searchParams.get("page_size")).toBe(String(c.page_size));
  });

  // The query joins a name list's elements by commas, which the server
  // splits, so an element listing names apart by commas is those names;
  // the body carries them split, so either transport is the same request.
  it("reads an element listing names apart by commas as those names, on either transport", async () => {
    const server = facetServer();
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const joined = { facets: ["name, name" as "name"], include: ["tags,"], fields: ["id,name"], expand: ["parts"], expandFields: { parts: ["state,id"] } };
    await expect(items.list(joined)).resolves.toBeDefined();
    await expect(items.list(joined, { method: "POST" })).resolves.toBeDefined();
    for (const method of ["GET", "POST"] as const) {
      await expect(items.list({ fields: ["id,nope"] }, { method })).rejects.toMatchObject({ code: "E2071", field: "nope" });
      await expect(items.list({ expand: ["parts,nope"] }, { method })).rejects.toMatchObject({ code: "E2071", field: "nope" });
      await expect(items.list({ expand: ["parts"], expandFields: { parts: ["state,name"] } }, { method })).rejects.toMatchObject({ code: "E2071", field: "name" });
    }
    const lists = server.calls.filter((c) => !c.url.pathname.includes("/schemas/"));
    expect(lists.map((c) => c.method)).toEqual(["GET", "POST"]);
    const [get, post] = lists;
    const sent = { facets: ["name", " name"], include: ["tags", ""], fields: ["id", "name"], expand: ["parts"], "fields[parts]": ["state", "id"] };
    expect(post?.body).toEqual(sent);
    for (const [param, names] of Object.entries(sent)) {
      expect(get?.url.searchParams.get(param)?.split(","), param).toEqual(names);
    }
  });

  it("refuses a search on a resource whose schema has no search", async () => {
    const server = facetServer();
    const items = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(items.list({ search: "drill" })).rejects.toMatchObject({ code: "E2067", field: "search" });
    await expect(items.facets(["name"], { search: "drill" })).rejects.toMatchObject({ code: "E2067" });
    await expect(items.list({ search: "  " })).resolves.toBeDefined();
    // The server trims a search as Go's strings.TrimSpace does: U+0085 is blank, U+FEFF a search.
    await expect(items.list({ search: "\u0085" })).resolves.toBeDefined();
    await expect(items.list({ search: "﻿" })).rejects.toMatchObject({ code: "E2067", field: "search" });
  });
});

describe("methods detached from their handle", () => {
  const updated = exchange<PatchResult<WireItem>>("patch").response.body;
  const p = (name: string): string => wire.params[name] ?? `missing ${name}`;

  // walkServer answers the schema, the recorded keyset walk by cursor,
  // patches and facets.
  const walkServer = () => fakeServer((call) => {
    const { method, url } = call;
    if (url.pathname.includes("/schemas/")) return json(schema);
    if (url.pathname.endsWith("/schemas")) return json(exchange("schemas").response.body);
    if (method === "PATCH") return json(updated);
    if (isNoRows(call)) return json(noRows());
    const cursor = url.searchParams.get(p("ParamCursor")) ?? "";
    const recorded = wire.list.find((c) => (c.request.query?.[p("ParamCursor")]?.[0] ?? "") === cursor);
    return recorded ? json(recorded.response.body) : json({ code: "E2082", message: "invalid cursor" }, 422);
  });
  const sent = (calls: Call[]) => calls.map((c) => ({ method: c.method, url: c.url.href, body: c.body }));
  const walkOpts = { sort: wire.sort, pageSize: wire.page_size };
  const notEcho = { filter: { name: { $ne: "echo" } } };

  async function collect<R>(pages: AsyncIterable<R>): Promise<R[]> {
    const out: R[] = [];
    for await (const page of pages) out.push(page);
    return out;
  }

  // A query library or retry wrapper: it calls the function it is given
  // with no receiver.
  const wrapped = <A extends unknown[], R>(f: (...args: A) => R) => (...args: A): R => f(...args);

  it.each([false, true])("send what calls through the handle send (validateBeforeSend %s)", async (validate) => {
    const control = walkServer();
    const handle = client(control.fetch, validate).resource<WireItem>("items", { schema: "wire_items" });
    const want = [
      await handle.list({ ...notEcho, sort: "name" }),
      ...(await collect(handle.listAll(walkOpts))),
      await handle.patch("b", { name: "bravo" }),
      await handle.patchMany(["b", "d"], { name: "bravo" }),
      await handle.facets(["name"], notEcho),
      (await handle.validator()).filterableFields(),
      await handle.schema(),
      await handle.request<PatchResult<WireItem>>("PATCH", { key: "b", body: { name: "bravo" } }),
      await outcome(handle.request<undefined>("DELETE", { key: "b", response: "none" })),
    ];

    const server = walkServer();
    const { list, listAll, patch, patchMany, facets, validator, schema: schemaOf, request } =
      client(server.fetch, validate).resource<WireItem>("items", { schema: "wire_items" });
    const got = [
      await wrapped(list)({ ...notEcho, sort: "name" }),
      ...(await collect(wrapped(listAll)(walkOpts))),
      await patch("b", { name: "bravo" }),
      await wrapped(patchMany)(["b", "d"], { name: "bravo" }),
      await facets(["name"], notEcho),
      (await validator()).filterableFields(),
      await schemaOf(),
      await wrapped(request)<PatchResult<WireItem>>("PATCH", { key: "b", body: { name: "bravo" } }),
      await outcome(request<undefined>("DELETE", { key: "b", response: "none" })),
    ];

    expect(got).toEqual(want);
    expect(sent(server.calls)).toEqual(sent(control.calls));
  });

  it("include the client's own", async () => {
    const server = walkServer();
    const { resource, schemas, request } = client(server.fetch, true);
    await expect(wrapped(resource<WireItem>)("items", { schema: "wire_items" }).list({ sort: "name" })).resolves.toEqual(page(0));
    await expect(wrapped(schemas)()).resolves.toEqual(Object.values(related));
    await expect(wrapped(request)<ListResult<WireItem>>("GET", "items")).resolves.toEqual(page(0));
    expect(server.calls.map((c) => c.url.pathname)).toEqual(["/schemas/wire_items", "/items", "/schemas", "/items"]);
  });

  it.each([false, true])("refuse what calls through the handle refuse (validateBeforeSend %s)", async (validate) => {
    const server = walkServer();
    const { list, patch, patchMany, facets, request } = client(server.fetch, validate).resource<WireItem>("items", { schema: "wire_items" });
    await expect(patch("", { name: "bravo" })).rejects.toBeInstanceOf(RangeError);
    await expect(patchMany([], { name: "bravo" })).rejects.toBeInstanceOf(RangeError);
    await expect(request("GET", { key: "" })).rejects.toBeInstanceOf(RangeError);
    await expect(request("PUT", { key: "b", body: { score: Number.NaN } })).rejects.toBeInstanceOf(NonFiniteNumberError);
    if (validate) {
      await expect(list({ filter: { name: "zulu" } })).rejects.toMatchObject({ code: "E2087" });
      await expect(facets(["labels"])).rejects.toMatchObject({ code: "E2071" });
      await expect(patch("a", { name: null })).rejects.toMatchObject({ code: "E2077" });
      await expect(patchMany(["a"], { name: null })).rejects.toMatchObject({ code: "E2077" });
    }
    expect(server.calls.filter((c) => !c.url.pathname.includes("/schemas/"))).toHaveLength(0);
  });

  it("iterate lazily: listAll sends nothing until a page is asked for", async () => {
    const server = walkServer();
    const { listAll } = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const pages = listAll(walkOpts);
    expect(server.calls).toHaveLength(0);
    const first = await pages.next();
    if (first.done) throw new Error("listAll yielded no page");
    expect(first.value).toEqual(page(0));
    expect(first.value.page_info.has_next_page).toBe(true);
    expect(server.calls.map((c) => c.url.pathname)).toEqual(["/schemas/wire_items", "/items"]);
  });

  it("share one schema fetch between concurrent validating calls", async () => {
    const server = walkServer();
    const { list, patch, patchMany, facets, validator } = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await Promise.all([list({ sort: "name" }), patch("b", { name: "bravo" }), patchMany(["b"], { name: "bravo" }), facets(["name"]), validator()]);
    expect(server.calls.filter((c) => c.url.pathname.includes("/schemas/"))).toHaveLength(1);
  });

  it("end a validating list's wait on its abort, sending nothing", async () => {
    const server = walkServer();
    const { list, listAll } = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    await expect(list({ sort: "name" }, { signal: AbortSignal.abort() })).rejects.toMatchObject({ name: "AbortError" });
    await expect(listAll(walkOpts, { signal: AbortSignal.abort() }).next()).rejects.toMatchObject({ name: "AbortError" });
    expect(server.calls).toHaveLength(0);
  });
});

// JSON has no NaN or Infinity, and JSON.stringify writes them as null, which
// a merge patch reads as the member's removal and a filter as a NULL test.
describe("non-finite numbers", () => {
  interface Scored extends WireItem {
    score: number | null;
  }
  // The recorded wire_items schema with a nullable float, which null clears.
  const recordedPatch = schema.patch;
  if (!recordedPatch) throw new Error("the recorded schema has no patch section");
  const scored: ResourceSchema = {
    ...schema,
    patch: { ...recordedPatch, paths: { ...recordedPatch.paths, "/score": { allowed_ops: ["replace", "remove"], data_type: "float", nullable: true, number_kind: "float64" } } },
  };
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };
  const scoreServer = () => fakeServer((call) => {
    if (call.url.pathname.includes("/schemas/")) return json(scored);
    if (call.method === "PATCH") return json({ updated: [] });
    if (isNoRows(call)) return json(noRows());
    return json(empty);
  });
  const scores = (fetchFn: typeof globalThis.fetch, validate: boolean) =>
    client(fetchFn, validate).resource<Scored>("items", { schema: "wire_items" });

  const refused: { name: string; input: PatchInput<Scored>; pointer: string; value: number }[] = [
    { name: "a nullable float", input: { score: Number.NaN }, pointer: "/score", value: Number.NaN },
    { name: "a JSON document member", input: { labels: { weight: Number.POSITIVE_INFINITY } }, pointer: "/labels/weight", value: Number.POSITIVE_INFINITY },
    { name: "an array element in a JSON document", input: { labels: { readings: [1, Number.NEGATIVE_INFINITY] } }, pointer: "/labels/readings/1", value: Number.NEGATIVE_INFINITY },
  ];

  describe.each([false, true])("with validateBeforeSend %s", (validate) => {
    it.each(refused)("refuse $name in patch and patchMany, sending nothing", async ({ input, pointer, value }) => {
      const server = scoreServer();
      const items = scores(server.fetch, validate);
      await expect(items.patch("one", input)).rejects.toMatchObject({ name: "NonFiniteNumberError", payload: "patch", pointer, value });
      await expect(items.patchMany(["one", "two"], input)).rejects.toMatchObject({ name: "NonFiniteNumberError", payload: "patch", pointer, value });
      await expect(items.patch("one", input)).rejects.toBeInstanceOf(NonFiniteNumberError);
      expect(server.calls).toHaveLength(0);
    });

    it("send explicit null, finite numbers and nested JSON unchanged", async () => {
      const server = scoreServer();
      const items = scores(server.fetch, validate);
      const inputs: PatchInput<Scored>[] = [
        { score: null },
        { score: 0.5 },
        { score: Number.MAX_VALUE, labels: { weight: 2.5, readings: [1, -2], nested: { gone: null } } },
      ];
      for (const input of inputs) {
        await items.patch("one", input);
        await items.patchMany(["one"], input);
      }
      expect(server.calls.filter((c) => c.method === "PATCH").map((c) => c.body)).toEqual(inputs.flatMap((input) => [input, input]));
    });

    it("refuse one in a filter on every transport, sending nothing", async () => {
      const server = scoreServer();
      const items = scores(server.fetch, validate);
      const filter = { score: { $lt: Number.NaN } };
      const nan = { name: "NonFiniteNumberError", payload: "filter", pointer: "/score/$lt" };
      await expect(items.list({ filter }, { method: "GET" })).rejects.toMatchObject(nan);
      await expect(items.list({ filter }, { method: "POST" })).rejects.toMatchObject(nan);
      await expect(items.listAll({ filter }).next()).rejects.toMatchObject(nan);
      await expect(items.facets(["name"], { filter })).rejects.toMatchObject(nan);
      expect(server.calls).toHaveLength(0);
    });
  });
});

describe("what validation and the transports read", () => {
  interface Seen extends WireItem {
    seen: Date | string | null;
  }
  // The recorded wire_items schema with a nullable timestamp, filterable and patchable.
  const recordedPatch = schema.patch;
  const recordedFilter = schema.filter;
  if (!recordedPatch || !recordedFilter) throw new Error("the recorded schema has no patch or filter section");
  const seenSchema: ResourceSchema = {
    ...schema,
    filter: { ...recordedFilter, fields: { ...recordedFilter.fields, seen: { name: "seen", data_type: "timestamp", operators: ["eq", "gte", "lt", "null"] } } },
    patch: { ...recordedPatch, paths: { ...recordedPatch.paths, "/seen": { allowed_ops: ["replace", "remove"], data_type: "timestamp", nullable: true } } },
  };
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };
  const seenServer = () => fakeServer((call) => {
    if (call.url.pathname.includes("/schemas/")) return json(seenSchema);
    if (call.method === "PATCH") return json({ updated: [] });
    if (isNoRows(call)) return json(noRows());
    return json(empty);
  });
  const items = (fetchFn: typeof globalThis.fetch, validate: boolean) =>
    client(fetchFn, validate).resource<Seen>("items", { schema: "wire_items" });
  const at = new Date("2026-01-02T03:04:05.000Z");
  // A value as a caller whose compiler admits undefined members passes it.
  const loose = (value: object): never => value as never;

  describe.each([false, true])("with validateBeforeSend %s", (validate) => {
    it("refuses an invalid Date in a patch or filter, sending nothing", async () => {
      const server = seenServer();
      const r = items(server.fetch, validate);
      const invalid = new Date(Number.NaN);
      await expect(r.patch("one", { seen: invalid })).rejects.toMatchObject({ name: "UnencodableValueError", payload: "patch", pointer: "/seen", value: invalid });
      await expect(r.list({ filter: { seen: { $gte: invalid } } })).rejects.toBeInstanceOf(UnencodableValueError);
      await expect(r.facets(["name"], { filter: { seen: { $gte: invalid } } })).rejects.toBeInstanceOf(UnencodableValueError);
      expect(server.calls).toHaveLength(0);
    });

    it("sends a Date as its RFC 3339 text and leaves undefined members out", async () => {
      const server = seenServer();
      const r = items(server.fetch, validate);
      // exactOptionalPropertyTypes refuses undefined members; a caller without it, or JavaScript, sends them.
      await r.patch("one", loose({ seen: at, name: undefined }));
      await r.list({ filter: loose({ seen: { $gte: at }, name: undefined }) }, { method: "POST" });
      await r.list({ filter: loose({ name: undefined }) });
      const sent = server.calls.filter((c) => !c.url.pathname.includes("/schemas/"));
      expect(sent[0]?.body).toEqual({ seen: "2026-01-02T03:04:05.000Z" });
      expect(sent[1]?.body).toEqual({ filter: { seen: { $gte: "2026-01-02T03:04:05.000Z" } } });
      expect(sent[2]?.url.searchParams.has("filter")).toBe(false);
    });
  });

  it("validates the JSON the request sends, not the JavaScript value", async () => {
    const server = seenServer();
    const r = items(server.fetch, true);
    // Each member below is wrong only for a value the wire never carries.
    await expect(r.list({ filter: { seen: { $gte: at } } })).resolves.toEqual(empty);
    await expect(r.facets(["name"], { filter: { seen: { $lt: at } } })).resolves.toEqual({});
    await expect(r.patch("one", { seen: at })).resolves.toEqual({ updated: [] });
    await expect(r.patchMany(["one"], loose({ seen: at, name: undefined }))).resolves.toEqual({ updated: [] });
    // And a wrong value is still refused: a timestamp is text.
    await expect(r.patch("one", { seen: 5 as unknown as string })).rejects.toBeInstanceOf(SchemaValidationError);
  });
});

describe("the schema cache", () => {
  interface Colored extends WireItem {
    color: string;
  }
  const recordedFilter = schema.filter;
  if (!recordedFilter) throw new Error("the recorded schema has no filter section");
  // The document once the resource's view gains color: another revision.
  const withColor: ResourceSchema = {
    ...schema,
    revision: "with-color",
    filter: { ...recordedFilter, fields: { ...recordedFilter.fields, color: { name: "color", data_type: "string", operators: ["eq"] } } },
  };
  const empty = { items: [], page_info: { has_next_page: false, has_prev_page: false } };

  afterEach(() => {
    vi.useRealTimers();
  });

  // schemaServer serves wire_items' document as served is, and the
  // recorded document of every other resource; while down, each schema
  // request is a 503. Every other request is answered empty, or refused
  // 422 with refuse's code when it is set.
  function schemaServer() {
    const state: { served: ResourceSchema; down: boolean; refuse?: string } = { served: schema, down: false };
    const server = fakeServer((call) => {
      const { url } = call;
      if (url.pathname.endsWith("/schemas")) return json({ schemas: [state.served, ...Object.values(related).filter((s) => s.resource !== "wire_items")] });
      if (url.pathname.includes("/schemas/")) {
        if (state.down) return json({ code: "E5030", message: "unavailable" }, 503);
        const name = url.pathname.split("/").at(-1) ?? "";
        return json(name === "wire_items" ? state.served : related[name]);
      }
      if (state.refuse !== undefined) return json({ code: state.refuse, message: "refused by the server" }, 422);
      return json(isNoRows(call) ? noRows() : empty);
    });
    const fetches = () => server.calls.filter((c) => c.url.pathname.includes("/schemas/")).length;
    return { state, server, fetches };
  }

  function caching(fetchFn: typeof globalThis.fetch, schemaMaxAge: number) {
    return createClient({ baseURL: "https://api.test", fetch: fetchFn, validateBeforeSend: true, schemaMaxAge });
  }

  it("uses a document for schemaMaxAge, then fetches it again, keeping it and its validator while its revision holds", async () => {
    vi.useFakeTimers({ toFake: ["performance"] });
    const { state, server, fetches } = schemaServer();
    const r = caching(server.fetch, 1000).resource<Colored>("items", { schema: "wire_items" });
    const doc = await r.schema();
    const v = await r.validator();
    vi.advanceTimersByTime(999);
    await expect(r.list({ filter: { name: "alpha" } })).resolves.toEqual(empty);
    expect(fetches()).toBe(1);

    vi.advanceTimersByTime(1);
    expect(await r.schema()).toBe(doc);
    expect(await r.validator()).toBe(v);
    expect(fetches()).toBe(2);

    state.served = withColor;
    vi.advanceTimersByTime(1000);
    expect(await r.schema()).toEqual(withColor);
    const changed = await r.validator();
    expect(changed).not.toBe(v);
    expect(changed.filterableFields()).toContain("color");
  });

  it("fetches a document on every use at schemaMaxAge 0, and once at Infinity", async () => {
    vi.useFakeTimers({ toFake: ["performance"] });
    for (const [maxAge, want] of [[0, 3], [Infinity, 1]] as const) {
      const { server, fetches } = schemaServer();
      const r = caching(server.fetch, maxAge).resource<Colored>("items", { schema: "wire_items" });
      await r.schema();
      vi.advanceTimersByTime(365 * 24 * 3600 * 1000);
      await r.schema();
      await r.list({ filter: { name: "alpha" } });
      expect(fetches(), String(maxAge)).toBe(want);
    }
  });

  it("validates past schemaMaxAge against the cached document while it fetches it again, and a fetch that fails or never answers fails no call", async () => {
    vi.useFakeTimers({ toFake: ["performance"] });
    const { state, server, fetches } = schemaServer();
    // While holding, a schema request waits for its release.
    const held: (() => void)[] = [];
    let holding = false;
    const fetchFn: typeof globalThis.fetch = (input, init) => {
      const answer = server.fetch(input, init);
      if (!holding || server.calls.at(-1)?.url.pathname.includes("/schemas/") !== true) return answer;
      return new Promise((resolve) => held.push(() => { resolve(answer); }));
    };
    const r = caching(fetchFn, 1000).resource<Colored>("items", { schema: "wire_items" });
    const doc = await r.schema();

    vi.advanceTimersByTime(1000);
    state.down = true;
    await expect(r.list({ filter: { name: "alpha" } })).resolves.toEqual(empty);
    expect(fetches(), "the list fetched the document again").toBe(2);
    await expect(r.schema(), "schema() waits for the fetch, which fails").rejects.toBeInstanceOf(ApiError);
    const down = fetches();
    await expect(r.facets(["name"])).resolves.toEqual({});
    expect(fetches(), "a read past schemaMaxAge after a failed fetch tries again").toBe(down + 1);

    state.down = false;
    holding = true;
    const before = fetches();
    await expect(r.list({ filter: { name: "alpha" } })).resolves.toEqual(empty);
    const aborted = new AbortController();
    const joined = r.schema({ signal: aborted.signal });
    aborted.abort(new Error("left"));
    await expect(joined).rejects.toThrow("left");
    await expect(r.list({ filter: { name: "bravo" } })).resolves.toEqual(empty);
    expect(held, "one fetch, which no read waited for and the caller that left did not cancel").toHaveLength(1);
    held[0]?.();
    expect(await r.schema(), "the revision held, so the cached object stays").toBe(doc);
    expect(fetches()).toBe(before + 1);
  });

  it("replaces the cached document with the one its background fetch brings back, which a request the cached one refuses waits for", async () => {
    vi.useFakeTimers({ toFake: ["performance"] });
    const { state, server, fetches } = schemaServer();
    const r = caching(server.fetch, 1000).resource<Colored>("items", { schema: "wire_items" });
    const v = await r.validator();
    state.served = withColor;
    vi.advanceTimersByTime(1000);
    await expect(r.list({ filter: { name: "alpha" } })).resolves.toEqual(empty);
    expect(fetches()).toBe(2);
    const changed = await r.validator();
    expect(changed).not.toBe(v);
    expect(changed.filterableFields()).toContain("color");
    await expect(r.list({ filter: { color: "red" } })).resolves.toEqual(empty);
    expect(fetches(), "the fetched document admits color; nothing is fetched again").toBe(2);

    const refused = schemaServer();
    const stale = caching(refused.server.fetch, 1000).resource<Colored>("items", { schema: "wire_items" });
    await stale.schema();
    refused.state.served = withColor;
    vi.advanceTimersByTime(1000);
    await expect(stale.list({ filter: { color: "red" } })).resolves.toEqual(empty);
    expect(refused.fetches(), "the second pass joined the background fetch").toBe(2);
  });

  it("refuses a schemaMaxAge it cannot keep", () => {
    for (const bad of [-1, 1.5, Number.NaN, -Infinity]) {
      expect(() => caching(fakeServer(() => json(empty)).fetch, bad), String(bad)).toThrow(RangeError);
    }
  });

  it("fetches a cached document again when it refuses a request, and sends what the server's revision admits", async () => {
    const { state, server, fetches } = schemaServer();
    const r = caching(server.fetch, Infinity).resource<Colored>("items", { schema: "wire_items" });
    await r.schema();
    state.served = withColor;
    await expect(r.list({ filter: { color: "red" } })).resolves.toEqual(empty);
    expect(fetches()).toBe(2);
    await expect(r.facets(["name"], { filter: { color: "red" } })).resolves.toEqual({});
    expect(fetches(), "the new revision is cached").toBe(2);
  });

  it("refuses a request the document it fetches again refuses too", async () => {
    const { server, fetches } = schemaServer();
    const c = caching(server.fetch, Infinity);
    const r = c.resource<Colored>("items", { schema: "wire_items" });
    await r.schema();
    await expect(r.list({ filter: { color: "red" } })).rejects.toMatchObject({ code: "E2071" });
    expect(fetches()).toBe(2);
    await expect(r.patch("a", { color: "red" })).rejects.toBeInstanceOf(SchemaValidationError);
    expect(fetches()).toBe(3);
    // A related document is fetched again with the resource's.
    await expect(r.list({ filter: { parts: { $some: { colour: "red" } } } as never })).rejects.toMatchObject({ code: "E2071" });
    expect(server.calls.filter((call) => call.url.pathname.endsWith("/schemas/wire_parts"))).toHaveLength(2);

    // A call that fetched the document itself sends nothing more.
    const first = caching(server.fetch, Infinity).resource<Colored>("items", { schema: "wire_items" });
    const before = fetches();
    await expect(first.list({ filter: { color: "red" } })).rejects.toMatchObject({ code: "E2071" });
    expect(fetches()).toBe(before + 1);
  });

  it("sends a request the cached document refuses when it cannot fetch the document again, and the server decides", async () => {
    const { state, server, fetches } = schemaServer();
    const r = caching(server.fetch, Infinity).resource<Colored>("items", { schema: "wire_items" });
    await r.schema();
    state.down = true;
    const sent = () => server.calls.filter((c) => !c.url.pathname.includes("/schemas/")).length;

    await expect(r.list({ filter: { color: "red" } }), "the server admits what the cached document refused").resolves.toEqual(empty);
    expect(fetches()).toBe(2);
    expect(sent()).toBe(1);

    state.refuse = "E2071";
    const refused = r.patch("a", { color: "red" });
    await expect(refused).rejects.toBeInstanceOf(ApiError);
    await expect(refused, "the server's refusal, with the cached document's code").rejects.toMatchObject({ status: 422, code: "E2071" });
    expect(sent()).toBe(2);
  });

  it("sends nothing for a refused request whose caller aborts while the document is fetched again", async () => {
    const { server } = schemaServer();
    // While holding, a schema request waits until its signal aborts.
    let holding = false;
    let held = 0;
    const fetchFn: typeof globalThis.fetch = (input, init) => {
      const url = input instanceof Request ? input.url : input instanceof URL ? input.href : input;
      if (!holding || !url.includes("/schemas/")) return server.fetch(input, init);
      held++;
      return new Promise((_, reject) => {
        init?.signal?.addEventListener("abort", () => { reject(init.signal?.reason as Error); }, { once: true });
      });
    };
    const r = caching(fetchFn, Infinity).resource<Colored>("items", { schema: "wire_items" });
    await r.schema();
    holding = true;
    const caller = new AbortController();
    const call = r.list({ filter: { color: "red" } }, { signal: caller.signal });
    await vi.waitFor(() => {
      expect(held, "the second pass is fetching the document").toBe(1);
    });
    caller.abort(new Error("left"));
    await expect(call).rejects.toThrow("left");
    expect(server.calls.filter((c) => !c.url.pathname.includes("/schemas/"))).toHaveLength(0);
  });

  it("drops one document or every one on invalidateSchemas", async () => {
    const { server, fetches } = schemaServer();
    const c = caching(server.fetch, Infinity);
    const items = c.resource<Colored>("items", { schema: "wire_items" });
    const parts = c.resource("parts", { schema: "wire_parts" });
    await Promise.all([items.schema(), parts.schema()]);
    c.invalidateSchemas("wire_items");
    await Promise.all([items.schema(), parts.schema()]);
    expect(fetches()).toBe(3);
    c.invalidateSchemas();
    await Promise.all([items.schema(), parts.schema()]);
    expect(fetches()).toBe(5);
    c.invalidateSchemas("never_registered");
    await Promise.all([items.schema(), parts.schema()]);
    expect(fetches()).toBe(5);
  });

  it("caches nothing a fetch in flight brings back after invalidateSchemas", async () => {
    const held = heldServer();
    const c = caching(held.fetch, Infinity);
    const r = c.resource<WireItem>("items", { schema: "wire_items" });
    const stale = r.schema();
    c.invalidateSchemas("wire_items");
    const current = r.schema();
    expect(held.requests, "a call after the invalidation does not join the fetch before it").toHaveLength(2);
    held.requests[1]?.release();
    held.requests[0]?.release();
    await expect(stale).resolves.toEqual(schema);
    const kept = await current;
    expect(await r.schema()).toBe(kept);
    expect(held.requests).toHaveLength(2);

    const { server, fetches } = schemaServer();
    const listing = caching(server.fetch, Infinity);
    const pending = listing.schemas();
    listing.invalidateSchemas();
    await pending;
    await listing.resource("items", { schema: "wire_items" }).schema();
    expect(fetches(), "the listing cached nothing").toBe(1);
  });

  it("caches none of a listing it refuses a document of", async () => {
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas")) return json({ schemas: [withColor, { ...related["wire_parts"], version: SCHEMA_VERSION + 1 }] });
      return json(schema);
    });
    const c = caching(server.fetch, Infinity);
    const r = c.resource<Colored>("items", { schema: "wire_items" });
    const doc = await r.schema();
    await expect(c.schemas()).rejects.toBeInstanceOf(SchemaVersionError);
    expect(await r.schema(), "the document listed before the refused one is not cached").toBe(doc);
  });

  it("validates against the document schemas() cached last", async () => {
    let served = schema;
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas")) return json({ schemas: [served] });
      if (url.pathname.includes("/schemas/")) return json(served);
      return json(empty);
    });
    const c = client(server.fetch, true);
    const r = c.resource<Colored>("items", { schema: "wire_items" });
    await expect(r.list({ filter: { color: "red" } })).rejects.toMatchObject({ code: "E2071" });
    served = withColor;
    await c.schemas();
    await expect(r.list({ filter: { color: "red" } })).resolves.toEqual(empty);
    expect((await r.validator()).filterableFields()).toContain("color");
  });

  it("hands out a frozen document, so no caller changes what validation reads", async () => {
    const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(schema) : json(empty)));
    const r = client(server.fetch, true).resource<WireItem>("items", { schema: "wire_items" });
    const doc = await r.schema();
    expect(Object.isFrozen(doc)).toBe(true);
    expect(Object.isFrozen(doc.filter?.fields)).toBe(true);
    expect(() => {
      delete (doc.filter?.fields as Record<string, unknown>)["name"];
    }).toThrow(TypeError);
    await expect(r.list({ filter: { name: "alpha" } })).resolves.toEqual(empty);
  });
});

describe("2xx answers of another shape", () => {
  const cases: { name: string; call: (c: Client) => Promise<unknown>; answer: unknown; reason: string }[] = [
    { name: "a schema of null", call: (c) => c.resource("items", { schema: "wire_items" }).schema(), answer: null, reason: "not an object naming its resource" },
    { name: "a schema list without schemas", call: (c) => c.schemas(), answer: {}, reason: "no schemas array" },
    { name: "a schema list holding null", call: (c) => c.schemas(), answer: { schemas: [null] }, reason: "no schemas array" },
    { name: "a page without page_info", call: (c) => c.resource<WireItem>("items").list(), answer: { items: [] }, reason: "page_info" },
    { name: "a page whose items are no array", call: (c) => c.resource<WireItem>("items").list(), answer: { items: {}, page_info: { has_next_page: false } }, reason: "no items array" },
    { name: "a page with a numeric cursor", call: (c) => c.resource<WireItem>("items").list(), answer: { items: [], page_info: { has_next_page: true, end_cursor: 5 } }, reason: "end_cursor is not a string" },
    { name: "a patch answer without updated", call: (c) => c.resource<WireItem>("items").patch("a", { name: "b" }), answer: { ok: true }, reason: "no updated array" },
    { name: "a facets answer of facets that are no object", call: (c) => c.resource<WireItem>("items").facets(["name"]), answer: { ...noRows(), facets: [] }, reason: "no facets object" },
    { name: "a facets answer that is no page", call: (c) => c.resource<WireItem>("items").facets(["name"]), answer: { facets: {} }, reason: "no items array" },
  ];

  it.each(cases)("reject $name with a ResponseError", async ({ call, answer, reason }) => {
    const err = await call(client(fakeServer(() => json(answer)).fetch)).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ResponseError);
    expect(err).toMatchObject({ status: 200, code: "" });
    expect((err as Error).message).toContain(reason);
  });
});

describe("listAll over cursors that do not advance", () => {
  const pageWith = (info: Record<string, unknown>) => json({ items: [], page_info: { has_prev_page: false, ...info } });

  it("refuses a cursor that repeats the one it was asked with", async () => {
    const server = fakeServer(() => pageWith({ has_next_page: true, end_cursor: "same" }));
    const pages = client(server.fetch).resource<WireItem>("items").listAll();
    await pages.next();
    await pages.next();
    await expect(pages.next()).rejects.toMatchObject({ name: "ResponseError", status: 200 });
    expect(server.calls).toHaveLength(2);
  });

  it("refuses a next page it gives no cursor for, rather than ending early", async () => {
    const server = fakeServer(() => pageWith({ has_next_page: true }));
    const pages = client(server.fetch).resource<WireItem>("items").listAll();
    await pages.next();
    await expect(pages.next()).rejects.toThrow("has_next_page is true without an end_cursor");
  });
});

describe("the reads and writes of a row", () => {
  const answer = (name: string) => exchange(name).response.body;
  const header = (name: string, field: string): string => exchange(name).response.header?.[field] ?? "";
  const refusal = (name: string) => {
    const { status, body } = exchange<{ code: string }>(name).response;
    return { status, code: body.code, body };
  };
  const tag = header("create", "ETag");
  const put = { id: "f", name: "bravo", labels: { env: "dev" }, "unit/si~v": "kg" };

  // silent fails a request sent at all: each refusal here is the client's.
  const silent = () => fakeServer(() => {
    throw new Error("nothing is sent");
  });

  it("reads the recorded row with its ETag, its projections split off the row's members", async () => {
    const items = client(replay(exchange("get"), exchange("get_masked"), exchange("get_expanded"), exchange("get_not_found")).fetch).resource<WireItem>("wire_items");
    await expect(items.get("b")).resolves.toStrictEqual({ item: answer("get"), etag: header("get", "ETag") });
    await expect(items.get("b", { fields: ["name"] })).resolves.toStrictEqual({ item: { name: "alpha" }, etag: header("get_masked", "ETag") });

    const { _relations: relations, _truncated: truncated, _expanded: expanded, ...members } = exchange<Record<string, unknown>>("get_expanded").response.body;
    const row = await items.get("b", { include: ["tags"], expand: ["parts"], expandFields: { parts: ["state"] } });
    expect(row).toStrictEqual({ item: members, _relations: relations, _truncated: truncated, _expanded: expanded, etag: header("get_expanded", "ETag") });
    expect(Object.keys(row.item)).toEqual(["id", "name", "labels", "unit/si~v"]);

    await expect(items.get("f")).rejects.toMatchObject(refusal("get_not_found"));
  });

  it("creates one row with its ETag and Location, and a batch with neither", async () => {
    const items = client(replay(exchange("create"), exchange("create_many"), exchange("create_conflict")).fetch).resource<WireItem>("wire_items");
    expect(tag).not.toBe("");
    const created = exchange<{ created: WireItem[] }>("create").response.body;
    await expect(items.create({ id: "f", name: "alpha", labels: {} })).resolves.toStrictEqual({ ...created, etag: tag, location: header("create", "Location") });
    const two = [{ id: "g", name: "bravo", labels: {} }, { id: "h", name: "charlie", labels: {} }];
    await expect(items.createMany(two)).resolves.toStrictEqual(answer("create_many"));
    await expect(items.create({ id: "f", name: "delta", labels: {} })).rejects.toMatchObject(refusal("create_conflict"));
  });

  it("merges a batch into the rows of its keys, answering each row's outcome and position", async () => {
    const items = client(replay(exchange("create_upsert")).fetch).resource<WireItem>("wire_items");
    const three = [{ id: "g", name: "bravo", labels: {} }, { id: "i", name: "echo", labels: {} }, { id: "h", name: "delta", labels: {} }];
    const upserted = await items.createMany(three, { onConflict: { target: KEY_CONFLICT, action: "merge" } });
    expect(upserted).toStrictEqual(answer("create_upsert"));
    expect(upserted.indexes).toEqual({ created: [1], updated: [2], existing: [0] });
  });

  it("answers one row's ETag whatever its outcome, and its Location only when it created it", async () => {
    const items = client(replay(exchange("create_upsert_existing"), exchange("create_upsert_created")).fetch).resource<WireItem>("wire_items");
    const left = await items.create({ id: "h", name: "echo", labels: {} }, { onConflict: { target: KEY_CONFLICT, action: "skip" } });
    const leftAnswer = exchange<CreateResult<WireItem>>("create_upsert_existing").response.body;
    expect(left).toStrictEqual({ ...leftAnswer, etag: header("create_upsert_existing", "ETag") });
    expect(left.etag).not.toBe("");
    const made = await items.create({ id: "j", name: "alpha", labels: {} }, { onConflict: { target: KEY_CONFLICT, action: "merge" } });
    const madeAnswer = exchange<CreateResult<WireItem>>("create_upsert_created").response.body;
    expect(made).toStrictEqual({ ...madeAnswer, etag: header("create_upsert_created", "ETag"), location: "/wire_items/j" });
  });

  it("refuses a conflict target or an action it cannot send before sending", async () => {
    const server = fakeServer(() => json(answer("create_upsert")));
    const items = client(server.fetch).resource<WireItem>("wire_items");
    const row = { id: "g", name: "bravo", labels: {} };
    await expect(items.create(row, { onConflict: { target: "", action: "merge" } })).rejects.toBeInstanceOf(RangeError);
    const bad = { target: KEY_CONFLICT, action: "replace" } as unknown as { target: string; action: "merge" };
    await expect(items.createMany([row], { onConflict: bad })).rejects.toBeInstanceOf(RangeError);
    expect(server.calls).toHaveLength(0);
  });

  it("holds a conflict target to the schema document's unique constraints and operations", async () => {
    const declared: ResourceSchema = { ...schema, unique: [{ name: "wire_items_name", fields: ["name"] }] };
    const readOnly: ResourceSchema = { ...declared, operations: ["list", "get", "create"] };
    const row = { id: "g", name: "bravo", labels: {} };
    for (const [doc, onConflict, refused] of [
      [declared, { target: "wire_items_name", action: "merge" }, undefined],
      [declared, { target: KEY_CONFLICT, action: "skip" }, undefined],
      [declared, { target: "nope", action: "skip" }, "on_conflict"],
      [readOnly, { target: KEY_CONFLICT, action: "merge" }, "resolution"],
      [readOnly, { target: KEY_CONFLICT, action: "skip" }, undefined],
    ] as const) {
      const server = fakeServer(({ url }) => (url.pathname.includes("/schemas/") ? json(doc) : json(answer("create_upsert"))));
      const items = client(server.fetch, true).resource<WireItem>("wire_items");
      const sent = items.createMany([row], { onConflict });
      if (refused === undefined) {
        await expect(sent).resolves.toBeDefined();
        const posted = server.calls.find((c) => c.method === "POST");
        expect(posted?.url.searchParams.get("on_conflict")).toBe(onConflict.target);
        expect(posted?.url.searchParams.get("resolution")).toBe(onConflict.action);
        continue;
      }
      await expect(sent).rejects.toMatchObject({ field: refused, code: "E2067" });
      expect(server.calls.filter((c) => c.method === "POST")).toHaveLength(0);
    }
  });

  it("replaces the row under the If-Match its create answered, and refuses a stale one", async () => {
    const items = client(replay(exchange("replace"), exchange("replace_stale")).fetch).resource<WireItem>("wire_items");
    const replaced = exchange<PatchResult<WireItem>>("replace").response.body;
    await expect(items.replace("f", put, { ifMatch: tag })).resolves.toStrictEqual({ ...replaced, etag: header("replace", "ETag") });
    const stale = { id: "f", name: "charlie", labels: {}, "unit/si~v": null };
    await expect(items.replace("f", stale, { ifMatch: [tag] })).rejects.toMatchObject(refusal("replace_stale"));
  });

  it("deletes a row and a batch, and restores a row of a key of several columns", async () => {
    const c = client(replay(...["delete", "delete_many", "delete_composite_key", "restore_composite_key"].map((name) => exchange(name))).fetch);
    const items = c.resource<WireItem>("wire_items");
    const stock = c.resource<WireStock, [string, string]>("wire_stock");
    await expect(items.delete("f")).resolves.toStrictEqual(answer("delete"));
    const many = await items.deleteMany(["g", "zz"]);
    expect(many).toStrictEqual(answer("delete_many"));
    expect(many.failed?.map((f) => f.code)).toEqual(["E2101"]);
    await expect(stock.delete(["w2", "a/b"])).resolves.toStrictEqual(answer("delete_composite_key"));
    await expect(stock.restore(["w2", "a/b"])).resolves.toStrictEqual(answer("restore_composite_key"));
  });

  it("sends each tag ifMatch names as the server sent it, in one If-Match field", async () => {
    const server = fakeServer((call) => json(answer(call.method === "DELETE" ? "delete" : "patch")));
    const items = client(server.fetch).resource<WireItem>("wire_items");
    await items.patch("b", { name: "alpha" }, { ifMatch: ['"a"', 'W/"b"'], headers: { "X-Trace": "t1" } });
    await items.delete("b", { ifMatch: "*" });
    expect(server.calls.map((call) => call.headers.get("If-Match"))).toEqual(['"a", W/"b"', "*"]);
    expect(server.calls[0]?.headers.get("X-Trace")).toBe("t1");
  });

  it("refuses before sending an If-Match that names no state, or one named twice", async () => {
    const server = silent();
    const items = client(server.fetch).resource<WireItem>("wire_items");
    await expect(items.replace("f", put, { ifMatch: "" })).rejects.toThrow(RangeError);
    await expect(items.patch("f", { name: "alpha" }, { ifMatch: [] })).rejects.toThrow(RangeError);
    await expect(items.delete("f", { ifMatch: [tag, ""] })).rejects.toThrow(RangeError);
    await expect(items.delete("f", { ifMatch: tag, headers: { "if-match": tag } })).rejects.toThrow("ifMatch and an If-Match header both name the row's state");
    expect(server.calls).toHaveLength(0);
  });

  it("refuses before sending a batch of no row, an array to create one, and an id[] of a tuple", async () => {
    const server = silent();
    const c = client(server.fetch);
    const items = c.resource<WireItem>("wire_items");
    await expect(items.createMany([])).rejects.toThrow("createMany needs at least one row");
    await expect(items.create([] as unknown as Partial<WireItem>)).rejects.toThrow("send a batch with createMany");
    await expect(items.deleteMany([])).rejects.toThrow("deleteMany needs at least one id");
    const untyped = c.resource<WireStock>("wire_stock") as unknown as { deleteMany: (ids: unknown[]) => Promise<unknown> };
    await expect(untyped.deleteMany([["w1", "a/b"]])).rejects.toThrow("deleteMany names each row by one id[] value");
    await expect(items.get("")).rejects.toThrow(RangeError);
    expect(server.calls).toHaveLength(0);
  });

  it("validates each body and key against the schema document before sending", async () => {
    const server = fakeServer((call) => {
      if (call.url.pathname.includes("/schemas/")) return json(call.url.pathname.endsWith("/wire_stock") ? related["wire_stock"] : schema);
      throw new Error(`nothing but the schema is sent: ${call.method} ${call.url.pathname}`);
    });
    const c = client(server.fetch, true);
    const items = c.resource<WireItem>("wire_items");
    const stock = c.resource<WireStock, [string, string]>("wire_stock");
    await expect(items.create({ name: "alpha" })).rejects.toMatchObject({ code: "E2090", field: "id" });
    await expect(items.create({ id: "f", name: "zulu" })).rejects.toMatchObject({ code: "E2077", field: "name" });
    await expect(items.createMany([{ id: "f", name: "alpha" }, { name: "bravo" }])).rejects.toMatchObject({ code: "E2090", field: "id", index: 1 });
    await expect(items.replace("f", { ...put, name: "zulu" })).rejects.toMatchObject({ code: "E2077", field: "name" });
    await expect(items.replace("f", { labels: {} } as unknown as WireItem)).rejects.toMatchObject({ code: "E2090", field: "name" });
    await expect(items.get("b", { fields: ["colour"] })).rejects.toMatchObject({ code: "E2071" });
    await expect(stock.get(["w1"] as unknown as [string, string])).rejects.toThrow(RangeError);
    await expect(stock.restore(["w1", "a/b", "x"] as unknown as [string, string])).rejects.toThrow(RangeError);
    await expect(stock.deleteMany(["w1"] as never[])).rejects.toThrow("deleteMany cannot address wire_stock: its key is (warehouse_id, sku)");
    expect(server.calls.every((call) => call.url.pathname.includes("/schemas/"))).toBe(true);
  });
});
