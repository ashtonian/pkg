// Builders and list options typed by a resource's declared capabilities.
// The declarations below are what a generated SDK emits from the server's
// schema documents; each is built from const lists, and a runtime test holds
// those lists to the recorded documents (testdata/sdk_wire.json, the
// conformance corpus's testdata/filter_conformance.json), so a capability the
// server changes fails here before the types drift from it. The negatives are
// compile errors (@ts-expect-error), which `check` and `check:compat` both
// hold; the positives run through the replayed client.

import { readFileSync } from "node:fs";
import { describe, expect, expectTypeOf, it } from "vitest";
import { createClient } from "../client.js";
import type { ResourceSchema } from "../schema.js";
import { exchange, fakeServer, json, noRows, page, related, replay, schema, wire, type WireItem } from "../wire.testing.js";
import { and, filter, not, or, sort } from "./builder.js";
import type { CreateInput, ExpandableField, ExpandFields, FieldCapability, ReplaceInput, ResourceCapabilities, WriteCapability } from "./capabilities.js";
import type { FacetResult, FilterExpression, FilterOperator, GeoPoint, ListOptions, ListResult, SortField } from "./types.js";

// --- The declarations, from const lists of what each document declares.

const stringOps = ["eq", "ne", "contains", "like", "ilike", "in", "nin"] as const;

// Each resource's capabilities as its schema document lists them: the
// operators of each filter field (and of each element path); the sortable,
// includable, facetable, maskable and expandable names; and the target
// resource each relation names, whose declaration is the relation's N. A
// document without a mask has no mask list, and its declaration leaves mask
// out, so a mask takes any name, as the validator, which checks none, does.
interface Declared {
  filter: Readonly<Record<string, readonly FilterOperator[]>>;
  elements?: Readonly<Record<string, Readonly<Record<string, readonly FilterOperator[]>>>>;
  sort: readonly string[];
  include: readonly string[];
  facet: readonly string[];
  mask?: readonly string[];
  expand: readonly string[];
  targets?: Readonly<Record<string, string>>;
}

const wireItems = {
  filter: {
    id: stringOps,
    labels: ["eq", "ne", "contains", "has_key", "exists", "null", "not_null"],
    name: ["eq", "ne", "like", "in"],
    parts: ["eq", "ne", "in", "nin", "null", "not_null", "some", "none", "every", "exists"],
    tags: ["eq", "ne", "in", "nin", "null", "not_null", "exists"],
  },
  sort: ["id", "name"],
  include: ["tags"],
  facet: ["name"],
  mask: ["id", "labels", "name", "unit/si~v"],
  expand: ["parts"],
  targets: { parts: "wire_parts" },
} as const satisfies Declared;

const wireParts = {
  filter: { id: stringOps, item_id: stringOps, state: stringOps },
  sort: [],
  include: [],
  facet: [],
  mask: ["id", "item_id", "state"],
  expand: [],
} as const satisfies Declared;

// The view a request with `X-Wire-View: env` sees: wire_items with the
// declared path labels.env.
const wireItemsEnv = {
  filter: { ...wireItems.filter, "labels.env": [...stringOps, "null", "not_null", "exists"] },
  sort: ["id", "labels.env", "name"],
  include: ["tags"],
  facet: ["labels.env", "name"],
  mask: wireItems.mask,
  expand: wireItems.expand,
  targets: wireItems.targets,
} as const satisfies Declared;

type Ops<L extends readonly FilterOperator[]> = L[number];

// What a resource's document says its create and replace bodies write, by
// member: those each must name and the others, those it refuses, and those
// a replace holds.
interface DeclaredWrites {
  create: { required: readonly string[]; optional: readonly string[]; refused: readonly string[] };
  replace: { required: readonly string[]; optional: readonly string[]; refused: readonly string[]; held: readonly string[] };
}

const wireItemsWrites = {
  create: { required: ["id"], optional: ["labels", "name", "unit/si~v"], refused: [] },
  replace: { required: ["name"], optional: ["labels", "unit/si~v"], refused: [], held: ["id"] },
} as const satisfies DeclaredWrites;

// A section's fields: each member of V with its value, required when the
// section's list R of required members names it.
type Writes<R extends readonly string[], V> = { [M in keyof V & string]: WriteCapability<V[M], M extends R[number] ? true : false> };

interface ItemWrites {
  id: string;
  labels: Record<string, unknown> | null;
  name: ItemName;
  "unit/si~v": string | null;
}

type ItemName = "alpha" | "bravo" | "charlie" | "delta" | "echo";

// The wire corpus's declarations by resource name, as a generated SDK names
// them: a relation's N is the declaration of the target its document names.
interface WireResources {
  wire_items: WireItems;
  wire_parts: WireParts;
}

interface WireParts extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, Ops<typeof wireParts.filter.id>>;
    item_id: FieldCapability<string, Ops<typeof wireParts.filter.item_id>>;
    state: FieldCapability<"ok" | "worn", Ops<typeof wireParts.filter.state>>;
  };
  sort: (typeof wireParts.sort)[number];
  include: (typeof wireParts.include)[number];
  facet: (typeof wireParts.facet)[number];
  mask: (typeof wireParts.mask)[number];
  expand: (typeof wireParts.expand)[number];
}

interface WireItems extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, Ops<typeof wireItems.filter.id>>;
    labels: FieldCapability<Record<string, unknown>, Ops<typeof wireItems.filter.labels>>;
    name: FieldCapability<ItemName, Ops<typeof wireItems.filter.name>>;
    parts: FieldCapability<string, Ops<typeof wireItems.filter.parts>, WireResources[typeof wireItems.targets.parts]>;
    tags: FieldCapability<string, Ops<typeof wireItems.filter.tags>>;
  };
  sort: (typeof wireItems.sort)[number];
  include: (typeof wireItems.include)[number];
  facet: (typeof wireItems.facet)[number];
  mask: (typeof wireItems.mask)[number];
  expand: (typeof wireItems.expand)[number];
  create: {
    fields: Writes<typeof wireItemsWrites.create.required, ItemWrites>;
    refused: (typeof wireItemsWrites.create.refused)[number];
  };
  replace: {
    fields: Writes<typeof wireItemsWrites.replace.required, Omit<ItemWrites, "id">>;
    refused: (typeof wireItemsWrites.replace.refused)[number];
    held: (typeof wireItemsWrites.replace.held)[number];
  };
}

interface WireItemsEnv extends ResourceCapabilities {
  filter: WireItems["filter"] & { "labels.env": FieldCapability<string, Ops<(typeof wireItemsEnv.filter)["labels.env"]>> };
  sort: (typeof wireItemsEnv.sort)[number];
  include: (typeof wireItemsEnv.include)[number];
  facet: (typeof wireItemsEnv.facet)[number];
  mask: (typeof wireItemsEnv.mask)[number];
  expand: (typeof wireItemsEnv.expand)[number];
}

// The conformance corpus's resources, which declare what the wire corpus's
// do not: a field without eq, scalar arrays, element paths, a belongs-to.
const numberOps = ["eq", "ne", "gt", "gte", "lt", "lte", "in", "nin"] as const;
const presenceOps = ["null", "not_null", "exists"] as const;
const arrayOps = ["contains", "some", "none", "every", ...presenceOps] as const;

const confEntities = {
  filter: {
    active: ["eq", "ne"],
    addr: ["eq", "in"],
    at: ["eq", "gte"],
    big: ["eq", "gt"],
    blob: presenceOps,
    count: numberOps,
    created: ["eq", "gt", "gte", "lt", "lte"],
    day: ["eq", "gt", "lt"],
    dims: ["eq", "has_key"],
    id: ["eq", "ne", "in", "nin"],
    key: ["eq", "in"],
    lines: ["eq", "ne", "contains", "has_key", "exists", "null", "some", "none", "every", "not_null"],
    live: ["eq", "ne"],
    mac: ["eq", "ne"],
    meta: ["eq", "ne", "contains", "has_key", ...presenceOps],
    "meta.labels": arrayOps,
    "meta.region": [...stringOps, ...presenceOps],
    "meta.sizes": arrayOps,
    name: ["eq", "ne", "like", "ilike", "contains", ...presenceOps],
    note: presenceOps,
    owner: ["eq", "ne", "in", "nin", "null", "not_null", "is", "is_not", "exists"],
    parts: ["eq", "ne", "in", "nin", "null", "not_null", "some", "none", "every", "exists"],
    price: numberOps,
    ratio: ["eq", "lt"],
    score: ["gt", "lte"],
    serial: numberOps,
    span: ["eq", "in"],
    spot: ["near", "within", "intersects"],
    status: ["eq", "ne", "in", "nin"],
    subnet: ["eq"],
    tags: arrayOps,
  },
  elements: { lines: { qty: ["eq", "gt", "lt"], sku: ["eq", "in"] } },
  sort: ["count", "created", "id", "name"],
  include: ["parts"],
  facet: ["status"],
  mask: [
    "active", "addr", "at", "big", "blob", "count", "created", "day", "dims", "id", "key", "lines", "live",
    "mac", "meta", "name", "note", "price", "ratio", "score", "serial", "span", "spot", "status", "subnet", "tags",
  ],
  expand: [],
  targets: { owner: "owners", parts: "parts" },
} as const satisfies Declared;

const confOwners = { filter: { id: ["eq", "in"], name: ["eq", "like"] }, sort: [], include: [], facet: [], mask: ["id", "name"], expand: [] } as const satisfies Declared;
const confParts = { filter: { id: ["eq", "in"], state: ["eq", "ne"] }, sort: [], include: [], facet: [], mask: ["id", "state"], expand: [] } as const satisfies Declared;

// The conformance corpus's declarations by resource name.
interface ConfResources {
  owners: Owners;
  parts: Parts;
}

interface Owners extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, Ops<typeof confOwners.filter.id>>;
    name: FieldCapability<string, Ops<typeof confOwners.filter.name>>;
  };
  sort: never;
  include: never;
  facet: never;
  mask: (typeof confOwners.mask)[number];
  expand: (typeof confOwners.expand)[number];
}

interface Parts extends ResourceCapabilities {
  filter: {
    id: FieldCapability<string, Ops<typeof confParts.filter.id>>;
    state: FieldCapability<"ok" | "worn", Ops<typeof confParts.filter.state>>;
  };
  sort: never;
  include: never;
  facet: never;
  mask: (typeof confParts.mask)[number];
  expand: (typeof confParts.expand)[number];
}

type Conf<K extends keyof typeof confEntities.filter> = Ops<(typeof confEntities.filter)[K]>;

interface ConfEntities extends ResourceCapabilities {
  filter: {
    active: FieldCapability<boolean, Conf<"active">>;
    addr: FieldCapability<string, Conf<"addr">>;
    at: FieldCapability<string, Conf<"at">>;
    big: FieldCapability<number, Conf<"big">>;
    blob: FieldCapability<unknown, Conf<"blob">>;
    count: FieldCapability<number, Conf<"count">>;
    created: FieldCapability<string, Conf<"created">>;
    day: FieldCapability<string, Conf<"day">>;
    dims: FieldCapability<Record<string, unknown>, Conf<"dims">>;
    id: FieldCapability<string, Conf<"id">>;
    key: FieldCapability<string, Conf<"key">>;
    lines: FieldCapability<Record<string, unknown>[], Conf<"lines">, {
      qty: FieldCapability<number, Ops<typeof confEntities.elements.lines.qty>>;
      sku: FieldCapability<string, Ops<typeof confEntities.elements.lines.sku>>;
    }>;
    live: FieldCapability<boolean, Conf<"live">>;
    mac: FieldCapability<string, Conf<"mac">>;
    meta: FieldCapability<Record<string, unknown>, Conf<"meta">>;
    "meta.labels": FieldCapability<string[], Conf<"meta.labels">>;
    "meta.region": FieldCapability<string, Conf<"meta.region">>;
    "meta.sizes": FieldCapability<number[], Conf<"meta.sizes">>;
    name: FieldCapability<string, Conf<"name">>;
    note: FieldCapability<string, Conf<"note">>;
    owner: FieldCapability<string, Conf<"owner">, ConfResources[typeof confEntities.targets.owner]>;
    parts: FieldCapability<string, Conf<"parts">, ConfResources[typeof confEntities.targets.parts]>;
    price: FieldCapability<string | number, Conf<"price">>;
    ratio: FieldCapability<number, Conf<"ratio">>;
    score: FieldCapability<number, Conf<"score">>;
    serial: FieldCapability<number, Conf<"serial">>;
    span: FieldCapability<string, Conf<"span">>;
    spot: FieldCapability<GeoPoint, Conf<"spot">>;
    status: FieldCapability<"active" | "offline" | "error", Conf<"status">>;
    subnet: FieldCapability<string, Conf<"subnet">>;
    tags: FieldCapability<string[], Conf<"tags">>;
  };
  sort: (typeof confEntities.sort)[number];
  include: (typeof confEntities.include)[number];
  facet: (typeof confEntities.facet)[number];
  mask: (typeof confEntities.mask)[number];
  expand: (typeof confEntities.expand)[number];
}

// --- The runtime pin.

// What a schema document declares, in Declared's shape, each list sorted.
function declaredBy(doc: ResourceSchema): Declared {
  const fields = Object.entries(doc.filter?.fields ?? {});
  const sorted = <S extends string>(names: readonly S[]): S[] => [...names].sort();
  const elements = fields
    .filter(([, f]) => f.elements !== undefined)
    .map(([name, f]) => [name, Object.fromEntries(Object.entries(f.elements ?? {}).map(([e, ef]) => [e, sorted(ef.operators)]))] as const);
  const targets = fields.flatMap(([name, f]) => (f.relation?.target === undefined ? [] : [[name, f.relation.target] as const]));
  const out: Declared = {
    filter: Object.fromEntries(fields.map(([name, f]) => [name, sorted(f.operators)])),
    sort: sorted(Object.keys(doc.sort?.fields ?? {})),
    include: sorted(fields.filter(([, f]) => f.includable === true).map(([name]) => name)),
    facet: sorted(fields.filter(([, f]) => f.facetable === true).map(([name]) => name)),
    expand: sorted(fields.filter(([, f]) => f.expandable === true).map(([name]) => name)),
  };
  if (elements.length > 0) out.elements = Object.fromEntries(elements);
  if (doc.mask !== undefined) out.mask = sorted(doc.mask.fields);
  if (targets.length > 0) out.targets = Object.fromEntries(targets);
  return out;
}

// A declaration's lists, sorted as declaredBy sorts a document's.
function normalized(d: Declared): Declared {
  const sorted = <S extends string>(names: readonly S[]): S[] => [...names].sort();
  const out: Declared = {
    filter: Object.fromEntries(Object.entries(d.filter).map(([name, ops]) => [name, sorted(ops)])),
    sort: sorted(d.sort),
    include: sorted(d.include),
    facet: sorted(d.facet),
    expand: sorted(d.expand),
  };
  if (d.mask !== undefined) out.mask = sorted(d.mask);
  if (d.targets !== undefined) out.targets = { ...d.targets };
  if (d.elements !== undefined) {
    out.elements = Object.fromEntries(Object.entries(d.elements).map(([name, els]) => [name, Object.fromEntries(Object.entries(els).map(([e, ops]) => [e, sorted(ops)]))]));
  }
  return out;
}

// What a schema document's create and replace sections declare, in
// DeclaredWrites' shape, each list sorted.
function writesBy(doc: ResourceSchema): DeclaredWrites {
  const sorted = (names: readonly string[]): string[] => [...names].sort();
  const section = (fields: Record<string, { required?: boolean }>, refused: readonly string[] | undefined) => {
    const members = Object.entries(fields);
    return {
      required: sorted(members.filter(([, f]) => f.required === true).map(([name]) => name)),
      optional: sorted(members.filter(([, f]) => f.required !== true).map(([name]) => name)),
      refused: sorted(refused ?? []),
    };
  };
  if (!doc.create || !doc.replace) throw new Error(`${doc.resource} states no create or replace section`);
  const writes: DeclaredWrites = {
    create: section(doc.create.fields, doc.create.refused),
    replace: { ...section(doc.replace.fields, doc.replace.refused), held: sorted(doc.replace.held ?? []) },
  };
  return writes;
}

const conformance = JSON.parse(
  readFileSync(new URL("../../../../testdata/filter_conformance.json", import.meta.url), "utf8"),
) as { schemas: Record<string, ResourceSchema> };

function recorded(docs: Record<string, ResourceSchema>, name: string): ResourceSchema {
  const doc = docs[name];
  if (!doc) throw new Error(`no recorded document for ${name}`);
  return doc;
}

describe("the fixture's declarations", () => {
  it("are what the recorded schema documents declare", () => {
    const view = exchange<ResourceSchema>("schema_view").response.body;
    for (const [name, decl, doc] of [
      ["wire_items", wireItems, recorded(related, "wire_items")],
      ["wire_parts", wireParts, recorded(related, "wire_parts")],
      ["wire_items, its env view", wireItemsEnv, view],
      ["conf_entities", confEntities, recorded(conformance.schemas, "conf_entities")],
      ["owners", confOwners, recorded(conformance.schemas, "owners")],
      ["parts", confParts, recorded(conformance.schemas, "parts")],
    ] as const) {
      expect(normalized(decl), name).toEqual(declaredBy(doc));
    }
    expect(related["wire_items"]).toEqual(schema);
  });

  it("write what the recorded document's create and replace sections state", () => {
    expect(wireItemsWrites).toEqual(writesBy(recorded(related, "wire_items")));
    type CreateMembers = keyof WireItems["create"]["fields"];
    type ReplaceMembers = keyof WireItems["replace"]["fields"];
    expectTypeOf<CreateMembers>().toEqualTypeOf<(typeof wireItemsWrites.create.required)[number] | (typeof wireItemsWrites.create.optional)[number]>();
    expectTypeOf<ReplaceMembers>().toEqualTypeOf<(typeof wireItemsWrites.replace.required)[number] | (typeof wireItemsWrites.replace.optional)[number]>();
  });
});

// --- Typed filters.

const itemsFilter = (f: FilterExpression<WireItems>): FilterExpression<WireItems> => f;
const confFilter = (f: FilterExpression<ConfEntities>): FilterExpression<ConfEntities> => f;
const itemsList = (o: ListOptions<WireItems>): ListOptions<WireItems> => o;
const confList = (o: ListOptions<ConfEntities>): ListOptions<ConfEntities> => o;

describe("a typed filter", () => {
  it("takes the declared fields, each with its operators and their operands", () => {
    const f = itemsFilter({
      name: "alpha",
      id: { $in: ["a", "b"], $like: "a%" },
      labels: { env: "prod" },
      tags: { $exists: true },
      $or: [{ name: { $ne: "echo" } }, { $not: { id: "z" } }],
    });
    expect(f).toBeDefined();
    expect(confFilter({ spot: { $near: { lat: 1, lon: 2, distance: "5km" } }, score: { $gt: 0.5, $lte: 1 }, note: { $null: true } })).toBeDefined();
  });

  it("refuses an undeclared field", () => {
    itemsFilter({
      // @ts-expect-error colour is no field of wire_items
      colour: "red",
    });
    itemsFilter({
      // @ts-expect-error the filter of a view's path is the view's, not the resource's
      "labels.env": "prod",
    });
  });

  it("refuses an undeclared operator", () => {
    itemsFilter({
      // @ts-expect-error name declares eq, ne, like and in, not gt
      name: { $gt: "alpha" },
    });
    confFilter({
      // @ts-expect-error status declares no like
      status: { $like: "act%" },
    });
  });

  it("refuses the wrong operand type", () => {
    itemsFilter({
      // @ts-expect-error in takes a list
      name: { $in: "alpha" },
    });
    itemsFilter({
      // @ts-expect-error zulu is no value of the name enum
      name: "zulu",
    });
    confFilter({
      // @ts-expect-error count is a number
      count: { $gte: "1" },
    });
  });

  it("refuses a bare value on a field without eq", () => {
    expect(confFilter({ score: { $gt: 1.5 } })).toBeDefined();
    confFilter({
      // @ts-expect-error score declares gt and lte only, so a bare value, which is eq, does not compile
      score: 1.5,
    });
    confFilter({
      // @ts-expect-error spot declares the geo operators only
      spot: { lat: 1, lon: 2 },
    });
  });

  it("refuses a $ member in a bare document", () => {
    expect(itemsFilter({ labels: { tier: "gold" } })).toBeDefined();
    expect(itemsFilter({ labels: { $eq: { $tier: "gold" } } })).toBeDefined();
    expect(itemsFilter({ labels: { $has_key: "env", $exists: true } })).toBeDefined();
    itemsFilter({
      // @ts-expect-error the server reads an object holding an operator as an operator object, not the document equality it is written as
      labels: { tier: "gold", $exists: true },
    });
    itemsFilter({
      // @ts-expect-error a document member beside a declared operator
      labels: { $has_key: "env", tier: "gold" },
    });
    itemsFilter({
      // @ts-expect-error $tier is no operator, and a bare document holds no $ member
      labels: { $tier: "gold" },
    });
    itemsFilter({
      // @ts-expect-error an unknown $ member beside a document member
      labels: { tier: "gold", $foo: 1 },
    });
    itemsFilter({
      // @ts-expect-error only unknown $ members, which the server reads as unknown operators
      labels: { $foo: 1, $bar: "x" },
    });
    // A $ member below the top level is the document's data, which the server compares.
    expect(itemsFilter({ labels: { nested: { $foo: 1 } } })).toEqual({ labels: { nested: { $foo: 1 } } });
    itemsFilter({
      // @ts-expect-error labels declares no gt, in an operator object or as a bare document's member
      labels: { $gt: 1 },
    });
    // @ts-expect-error the builder's where takes the same condition
    filter<WireItems>().where("labels", { tier: "gold", $exists: true });
  });

  it("filters a relation's nested operators by its target's declaration", () => {
    expect(itemsFilter({ parts: { $some: { state: "worn" }, $none: { id: { $like: "x%" } } } })).toBeDefined();
    expect(confFilter({ owner: { $is: { name: { $like: "a%" } } }, parts: { $none: { $or: [{ state: "worn" }, { id: "p1" }] } } })).toBeDefined();
    itemsFilter({
      // @ts-expect-error colour is no field of wire_parts
      parts: { $some: { colour: "red" } },
    });
    itemsFilter({
      // @ts-expect-error new is no value of wire_parts' state
      parts: { $some: { state: "new" } },
    });
    confFilter({
      // @ts-expect-error owners' name declares eq and like, not ne
      owner: { $is_not: { name: { $ne: "x" } } },
    });
  });

  it("filters element paths' nested operators by the element declaration", () => {
    expect(confFilter({ lines: { $some: { sku: { $in: ["a"] }, qty: { $gt: 1 } } } })).toBeDefined();
    confFilter({
      // @ts-expect-error a line's sku declares eq and in, not gt
      lines: { $some: { sku: { $gt: "a" } } },
    });
    confFilter({
      // @ts-expect-error price is no element path of lines
      lines: { $none: { price: 1 } },
    });
  });

  it("keeps a field's nested operators untyped without nested capabilities", () => {
    expect(confFilter({ tags: { $some: { $like: "a%" } }, "meta.sizes": { $none: { $gt: 3 } } })).toBeDefined();
    confFilter({
      // @ts-expect-error tags is a scalar array, whose $some takes an element condition, not a row filter
      tags: { $some: { state: "ok" } },
    });
  });

  it("combines typed expressions with and, or and not", () => {
    const f = and<WireItems>({ name: "alpha" }, or<WireItems>({ id: "a" }, not<WireItems>({ tags: { $exists: false } })));
    expect(f).toEqual({ $and: [{ name: "alpha" }, { $or: [{ id: "a" }, { $not: { tags: { $exists: false } } }] }] });
    and<WireItems>(
      { name: "alpha" },
      // @ts-expect-error colour is no field of wire_items
      { colour: "red" },
    );
    itemsFilter({
      // @ts-expect-error $and holds typed expressions too
      $and: [{ name: { $gt: "a" } }],
    });
  });

  it("types the builder's where by the declaration", () => {
    expect(filter<WireItems>().where("name", { $ne: "echo" }).where("parts", { $some: { state: "ok" } }).build()).toEqual({
      name: { $ne: "echo" },
      parts: { $some: { state: "ok" } },
    });
    // @ts-expect-error colour is no field of wire_items
    filter<WireItems>().where("colour", "red");
    // @ts-expect-error name declares no gt
    filter<WireItems>().where("name", { $gt: "a" });
  });
});

// --- Typed sort, include, facets, mask and expand.

describe("typed list options", () => {
  it("sort by sortable fields only, one term per string", () => {
    expect(itemsList({ sort: "-name" }).sort).toBe("-name");
    expect(itemsList({ sort: sort<WireItems>().desc("name").asc("id").toString() }).sort).toBe("-name,id");
    expectTypeOf<SortField<WireItems>["field"]>().toEqualTypeOf<"id" | "name">();
    // @ts-expect-error labels is not sortable
    const unsortable: SortField<WireItems> = { field: "labels" };
    expect(unsortable).toBeDefined();
    // @ts-expect-error labels is not sortable
    sort<WireItems>().asc("labels");
    // @ts-expect-error labels is not sortable
    itemsList({ sort: "labels" });
    // @ts-expect-error a comma list is written as sort fields or with sort<X>()
    itemsList({ sort: "name,id" });
    // @ts-expect-error a sort<X>() of another resource is not this one's
    itemsList({ sort: sort<ConfEntities>().asc("count").toString() });
  });

  it("include includable relations only", () => {
    expect(itemsList({ include: ["tags"] }).include).toEqual(["tags"]);
    // @ts-expect-error parts is a relation, but not an includable one
    itemsList({ include: ["parts"] });
  });

  it("ask for facetable fields only, in a list and in facets()", async () => {
    const items = createClient({ baseURL: "https://api.test", fetch: fakeServer(() => json(noRows())).fetch }).resource<WireItem, string, WireItems>("wire_items");
    expect(itemsList({ facets: ["name"] }).facets).toEqual(["name"]);
    // @ts-expect-error id is not facetable
    itemsList({ facets: ["id"] });
    // @ts-expect-error id is not facetable
    await expect(items.facets(["id"])).resolves.toEqual({});
  });

  it("mask maskable fields only", () => {
    expect(itemsList({ fields: ["name", "unit/si~v"] }).fields).toEqual(["name", "unit/si~v"]);
    // @ts-expect-error parts is no maskable field of wire_items
    itemsList({ fields: ["parts"] });
  });

  it("expand expandable relations only, each masked by its target's maskable fields", () => {
    const expanded = itemsList({ expand: ["parts"], expandFields: { parts: ["item_id", "state"] } });
    expect(expanded).toEqual({ expand: ["parts"], expandFields: { parts: ["item_id", "state"] } });
    // @ts-expect-error tags is includable, not expandable
    itemsList({ expand: ["tags"] });
    // @ts-expect-error tags is no expandable relation, so it has no expanded rows to mask
    itemsList({ expand: ["parts"], expandFields: { tags: ["id"] } });
    // @ts-expect-error name is no maskable field of wire_parts, the target
    itemsList({ expand: ["parts"], expandFields: { parts: ["name"] } });
    // @ts-expect-error conf_entities declares no expandable relation
    confList({ expand: ["parts"] });
    expectTypeOf<ExpandableField<WireItems>>().toEqualTypeOf<"parts">();
    expectTypeOf<ExpandFields<WireItems>>().toEqualTypeOf<{ readonly parts?: readonly ("id" | "item_id" | "state")[] }>();
    expectTypeOf<ExpandableField<WireItem>>().toEqualTypeOf<string>();
    expectTypeOf<ExpandFields<WireItem>>().toEqualTypeOf<Readonly<Record<string, readonly string[]>>>();
  });
});

// --- Untyped use.

describe("an untyped resource", () => {
  it("keeps taking any member, operator, sort text and name", () => {
    const untyped: ListOptions<WireItem> = {
      filter: { name: { $gt: "a", $like: "b%" }, labels: { $has_key: "env" } },
      sort: "name,-id",
      include: ["anything"],
      facets: ["labels"],
      fields: ["whatever"],
      expand: ["anything"],
      expandFields: { anything: ["whatever"] },
    };
    expect(untyped.sort).toBe("name,-id");
    expect(filter<WireItem>().where("name", { $gt: "a" }).build()).toEqual({ name: { $gt: "a" } });
    expectTypeOf<SortField<WireItem>["field"]>().toEqualTypeOf<"id" | "name" | "labels">();
  });

  it("compiles on a row-typed handle the operator a typed handle refuses", async () => {
    const server = fakeServer(() => json(page(0)));
    const c = createClient({ baseURL: "https://api.test", fetch: server.fetch });
    const rows = c.resource<WireItem, string>("wire_items");
    const typed = c.resource<WireItem, string, WireItems>("wire_items");
    await expect(rows.list({ filter: { name: { $gt: "a" } } })).resolves.toEqual(page(0));
    // @ts-expect-error wire_items declares no gt on name
    await expect(typed.list({ filter: { name: { $gt: "a" } } })).resolves.toEqual(page(0));
    expect(server.calls.map((call) => call.url.searchParams.get("filter"))).toEqual(['{"name":{"$gt":"a"}}', '{"name":{"$gt":"a"}}']);
  });
});

// --- Typed create and replace bodies.

// A declaration whose create refuses a member a response carries, and
// whose replace holds and refuses members, as quarry's own columns are.
interface Versioned extends ResourceCapabilities {
  filter: { id: FieldCapability<string, "eq"> };
  sort: never;
  include: never;
  facet: never;
  mask: never;
  expand: never;
  create: { fields: { id: WriteCapability<string, true>; note: WriteCapability<string | null> }; refused: "version" };
  replace: { fields: { note: WriteCapability<string | null, true> }; refused: "computed"; held: "id" | "version" };
}

interface VersionedRow {
  id: string;
  note: string | null;
  version: number;
}

const itemsCreate = (b: CreateInput<WireItems, WireItem>): CreateInput<WireItems, WireItem> => b;
const itemsReplace = (b: ReplaceInput<WireItems, WireItem>): ReplaceInput<WireItems, WireItem> => b;
const versionedCreate = (b: CreateInput<Versioned, VersionedRow>): CreateInput<Versioned, VersionedRow> => b;
const versionedReplace = (b: ReplaceInput<Versioned, VersionedRow>): ReplaceInput<Versioned, VersionedRow> => b;

describe("a typed create body", () => {
  it("takes each required member, and the others it writes optionally", () => {
    itemsCreate({ id: "f" });
    itemsCreate({ id: "f", name: "alpha", labels: null, "unit/si~v": "kg" });
    // @ts-expect-error id is required
    itemsCreate({ name: "alpha" });
    // @ts-expect-error name takes its enum
    itemsCreate({ id: "f", name: "zulu" });
    // @ts-expect-error tags is no member the create writes (E2076)
    itemsCreate({ id: "f", tags: ["a"] });
    // @ts-expect-error undefined is not a value: leave the member out
    itemsCreate({ id: "f", name: undefined });
  });

  it("refuses a member the section refuses", () => {
    versionedCreate({ id: "v1", note: null });
    // @ts-expect-error version is quarry's to write (E2091)
    versionedCreate({ id: "v1", version: 1 });
  });

  it("is any part of the row without a create section", () => {
    expectTypeOf<CreateInput<WireItem, WireItem>>().toEqualTypeOf<Partial<WireItem>>();
    expectTypeOf<CreateInput<WireParts, WireItem>>().toEqualTypeOf<Partial<WireItem>>();
  });
});

describe("a typed replace body", () => {
  it("takes each required member, the others optionally, and each held one as the row carries it", () => {
    itemsReplace({ name: "bravo" });
    itemsReplace({ id: "f", name: "bravo", labels: { env: "dev" }, "unit/si~v": "kg" });
    // @ts-expect-error name is required
    itemsReplace({ id: "f", labels: {} });
    // @ts-expect-error a held member takes the row's type
    itemsReplace({ id: 7, name: "bravo" });
  });

  it("is the row a get read, which carries no refused member", () => {
    const read: VersionedRow = { id: "v1", note: "n", version: 3 };
    versionedReplace(read);
    const withComputed = { ...read, computed: 1 };
    // @ts-expect-error computed is a member the replace refuses (E2091)
    versionedReplace(withComputed);
  });

  it("is the row type without a replace section", () => {
    expectTypeOf<ReplaceInput<WireItem, WireItem>>().toEqualTypeOf<WireItem>();
    expectTypeOf<ReplaceInput<WireParts, WireItem>>().toEqualTypeOf<WireItem>();
  });
});

// --- Typed positives through the replayed client.

describe("a typed resource handle", () => {
  const typed = (fetchFn: typeof globalThis.fetch, validateBeforeSend = false) =>
    createClient({ baseURL: "https://api.test", fetch: fetchFn, validateBeforeSend }).resource<WireItem, string, WireItems>("wire_items");

  it("sends the recorded keyset walk", async () => {
    expect(wire.sort).toBe("name");
    const server = replay(...wire.list);
    const names: string[] = [];
    for await (const p of typed(server.fetch).listAll({ sort: "name", pageSize: wire.page_size, include: ["tags"], facets: ["name"] })) {
      expectTypeOf(p).toEqualTypeOf<ListResult<WireItem>>();
      names.push(...p.items.map((i) => i.name));
    }
    expect(names).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
    expect(server.calls).toHaveLength(wire.list.length);
  });

  it("sends the recorded lists, filters, sorts and masks", async () => {
    const byName = filter<WireItems>().where("name", { $ne: "echo" }).build();
    const total = await typed(replay(exchange("list_total")).fetch).list({ filter: byName, sort: sort<WireItems>().desc("name").build(), pageSize: 2, includeTotal: "exact" });
    expect(total).toEqual(exchange("list_total").response.body);

    const masked = await typed(replay(exchange("list_masked")).fetch).list({ filter: byName, sort: "-name", pageSize: 2, includeTotal: "exact", fields: ["name"] });
    expect(masked).toEqual(exchange("list_masked").response.body);

    const posted = await typed(replay(exchange("list_post")).fetch).list({ filter: byName, sort: sort<WireItems>().desc("name").toString(), pageSize: 2, includeTotal: "exact" }, { method: "POST" });
    expect(posted).toEqual(exchange("list_total").response.body);

    const empty = await typed(replay(exchange("list_empty")).fetch).list({ filter: { id: { $eq: "zz" } }, includeTotal: "exact", include: ["tags"], facets: ["name"] });
    expect(empty).toEqual(exchange("list_empty").response.body);
    expect(empty.items).toEqual([]);
  });

  it("sends the recorded expansions, each relation's mask typed by its target", async () => {
    const opts = { sort: "name", pageSize: 2, expand: ["parts"], expandFields: { parts: ["state"] } } as const satisfies ListOptions<WireItems>;
    const expanded = await typed(replay(exchange("list_expanded")).fetch).list(opts);
    expect(expanded).toEqual(exchange("list_expanded").response.body);
    const posted = await typed(replay(exchange("list_expanded_post")).fetch).list(opts, { method: "POST" });
    expect(posted).toEqual(exchange("list_expanded_post").response.body);
  });

  it("sends the recorded facets request", async () => {
    const res = await typed(replay(exchange("facets")).fetch).facets(["name"], { filter: or<WireItems>({ name: { $ne: "echo" } }) });
    expect(res).toEqual(exchange<{ facets: FacetResult }>("facets").response.body.facets);
  });

  it("sends the recorded create, batch create and replace, their bodies typed by the declaration", async () => {
    const server = replay(exchange("create"), exchange("create_many"), exchange("replace"));
    const items = typed(server.fetch);
    const made = await items.create({ id: "f", name: "alpha", labels: {} });
    expect(made.created).toEqual(exchange<{ created: WireItem[] }>("create").response.body.created);
    await items.createMany([
      { id: "g", name: "bravo", labels: {} },
      { id: "h", name: "charlie", labels: {} },
    ]);
    const tag = exchange("replace").request.header?.["If-Match"];
    if (tag === undefined) throw new Error("the recorded replace names no tag");
    await items.replace("f", { id: "f", name: "bravo", labels: { env: "dev" }, "unit/si~v": "kg" }, { ifMatch: tag });
    expect(server.calls).toHaveLength(3);
  });

  it("sends a view's typed request, the view's declaration typing its path", async () => {
    const server = replay(exchange("schema_view"), exchange("list_view"));
    const items = createClient({ baseURL: "https://api.test", fetch: server.fetch, validateBeforeSend: true, headers: { "X-Wire-View": "env" } })
      .resource<WireItem, string, WireItemsEnv>("wire_items");
    const res = await items.list({ filter: { "labels.env": { $in: ["prod", "test"] } }, sort: "-labels.env", facets: ["labels.env"] });
    expect(res).toEqual(exchange("list_view").response.body);
  });

  it("validates a typed relation filter against the target's recorded document", async () => {
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas/wire_parts")) return json(related["wire_parts"]);
      if (url.pathname.includes("/schemas/")) return json(schema);
      return json(page(0));
    });
    await expect(typed(server.fetch, true).list({ filter: { parts: { $some: { state: "worn" } } } })).resolves.toEqual(page(0));
  });

  // Every name the declarations type a mask or an expansion by, validated
  // against the recorded documents as the server reads them.
  it("validates every declared mask and expansion against the recorded documents", async () => {
    const server = fakeServer(({ url }) => {
      if (url.pathname.endsWith("/schemas/wire_parts")) return json(related["wire_parts"]);
      if (url.pathname.includes("/schemas/")) return json(schema);
      return json(page(0));
    });
    const items = typed(server.fetch, true);
    await expect(items.list({ fields: [...wireItems.mask], expand: [...wireItems.expand], expandFields: { parts: [...wireParts.mask] } })).resolves.toEqual(page(0));
    expect(server.calls.filter((call) => !call.url.pathname.includes("/schemas/"))).toHaveLength(1);
  });
});
