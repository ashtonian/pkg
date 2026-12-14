// Combined schema response (mirrors Go quarry.SchemaResponse).
// This file imports from sub-packages to compose the full resource schema.

import type { ResourceOperation } from "./core/types.js";
import type { FilterSchema, IncludeTotal, SearchSchema, SortSchema } from "./filter/types.js";
import type { BodySchema, PatchSchema, ReplaceBodySchema } from "./patch/types.js";

/** The schema document format this client reads (Go `quarry.SchemaVersion`). */
export const SCHEMA_VERSION = 2;

/** The conflict target of a resource's key (mirrors Go `quarry.KeyConflict`):
 *  a create's `onConflict.target` beside the unique constraints the
 *  document lists. */
export const KEY_CONFLICT = "$key";

/**
 * Where a created row's key comes from (mirrors Go `quarry.KeySource`):
 * the create body (`client`), the server's key generator (`generated`),
 * the create body when it names the key and the server's key generator
 * when it does not (`client_or_generated`), or the database's defaults
 * (`database`).
 */
export type KeySource = "client" | "generated" | "client_or_generated" | "database";

/**
 * Whose rows a resource holds (mirrors Go `quarry.Tenancy`): each one
 * tenant's, a request reaching its scope's tenant's rows alone (`tenant`);
 * no tenant's, a request reaching every row (`global`); or undeclared, the
 * server refusing a tenant-scoped request with E2122 (`none`).
 */
export type Tenancy = "tenant" | "global" | "none";

/** Combined schema for a single resource: the server's schema document. */
export interface ResourceSchema {
  /** The document's format version; the client refuses any but {@link SCHEMA_VERSION}. */
  version: number;
  resource: string;
  /**
   * Identifies the document's content, a hash the server computes:
   * `resource` and `revision` are the document's identity. A request's view
   * of the resource (Go `quarry.RegisterResourceViews`) has the revision of
   * the paths it declares. The schema route sends it as the document's
   * `ETag`. A quarry server always sends it; a document built by hand, for a
   * `SchemaValidator` of its own, may leave it out, and the client's
   * cache then takes it for a new document each time it is fetched.
   */
  revision?: string;
  /**
   * The key columns, in key order: together they name one row, and every
   * list ends its keyset with them. Absent for a schema registered without a key.
   */
  key?: string[];
  /**
   * The verbs the server serves a client for the resource, so a client or
   * admin interface offers only those. Absent for a schema registered
   * without a resource, and for a resource that serves none.
   */
  operations?: ResourceOperation[];
  /** Where a created row's key comes from. Absent for a schema registered without a resource. */
  key_source?: KeySource;
  /** Whose rows the resource holds. Absent for a schema registered without a resource. */
  tenancy?: Tenancy;
  filter?: FilterSchema;
  patch?: PatchSchema;
  /**
   * A create body's members, those it writes and those it refuses. It
   * describes the declaration whichever verbs `operations` serves; absent
   * when it neither writes nor refuses one.
   */
  create?: BodySchema;
  /** A replace body's members: the patch paths' fields, and the members it holds. Absent when it neither writes nor holds one. */
  replace?: ReplaceBodySchema;
  sort?: SortSchema;
  search?: SearchSchema;
  /**
   * What a list's field mask (`fields`) may name. Absent for a schema the
   * server registered without a resource, whose mask the client does not check.
   */
  mask?: MaskSchema;
  /**
   * A list's page bounds. Absent for a schema the server registered
   * without a resource, whose lists the client does not bound.
   */
  list?: ListSchema;
  /**
   * A multi-row write's bounds. Absent for a schema the server registered
   * without a resource, whose writes the client does not bound.
   */
  write?: WriteSchema;
  /**
   * The unique constraints the resource declares, in declaration order:
   * the conflict targets a create may name (`onConflict.target`) beside
   * the key (`"$key"`). Absent when it declares none.
   */
  unique?: UniqueSchema[];
}

/** A unique constraint (mirrors Go quarry.UniqueSchemaResponse): its name,
 *  and the members a row holds its values in, in its column order; the
 *  tenant column, which the server's scope fills, is none. */
export interface UniqueSchema {
  name: string;
  fields: string[];
  /** A constraint among the live rows alone: a soft-deleted row's values
   *  are free for another row to take. Absent for one over every row. */
  live?: boolean;
}

/** A resource's multi-row write bounds (mirrors Go quarry.WriteSchemaResponse). */
export interface WriteSchema {
  /**
   * The most rows one write names: a create batch's rows (E2096, naming
   * the row past it), and the keys a batch patch or delete names (E2098).
   */
  max_rows: number;
  /**
   * The most junction rows one write's relation membership changes name:
   * a create batch's relation members over its rows, and an update's
   * target rows times the keys its patch's relation operations name. A
   * write past it is E2098 with `details.count`, `details.limit` and
   * `details.field`, the relation whose changes pass it. A quarry server
   * always sends it; absent from a document of a server that predates it.
   */
  max_pairs?: number;
}

/** A resource's list bounds and whether its lists may ask for deleted rows
 *  (mirrors Go quarry.ListSchemaResponse). A quarry server's bounds are
 *  positive integers, the default page size at most the maximum; the client
 *  refuses others ({@link checkListBounds}). */
export interface ListSchema {
  /** The rows of a page that names no `page_size`. */
  default_page_size: number;
  /** The most rows of a page; a larger `page_size` is clamped to it. */
  max_page_size: number;
  /**
   * The most related rows one page's expansions carry together, shared
   * evenly among them: each item carries at most its relation's share over
   * the page size, and a page too large to carry one row per item is
   * E2067 on `page_size`.
   */
  max_expand_rows: number;
  /**
   * Whether the resource keeps soft-deleted rows, which a list's
   * `include_deleted` takes; a list of one that keeps none is E2067 on
   * `include_deleted`. A quarry server always sends it; absent from a
   * document of a server that predates it, under which the client leaves
   * `include_deleted` to the server.
   */
  deleted_rows?: boolean;
  /**
   * The `include_total` values a list may give; another is E2067 on
   * `include_total`. A quarry server always sends it; absent from a
   * document of a server that predates it, under which the client leaves
   * `include_total` to the server.
   */
  totals?: IncludeTotal[];
  /** The most rows the count behind a total reads: a `total_count` of
   *  this many is flagged `page_info.total_count_at_least`. Absent when a
   *  count reads every matching row. */
  totals_up_to?: number;
}

/** Throws `RangeError` for list bounds no quarry server sends, under which a
 *  page's share of the expanded rows is no number: a page size or expanded
 *  rows that are not positive integers, or a default past the maximum. A
 *  document without `list` bounds no list. */
export function checkListBounds(schema: ResourceSchema): void {
  const list = schema.list;
  if (list === undefined) {
    return;
  }
  const { default_page_size: page, max_page_size: maxPage, max_expand_rows: rows } = list;
  if (Number.isInteger(page) && Number.isInteger(maxPage) && Number.isInteger(rows) && page > 0 && page <= maxPage && rows > 0) {
    return;
  }
  throw new RangeError(`the schema document of ${schema.resource} bounds its lists with default_page_size ${String(page)}, max_page_size ${String(maxPage)} and max_expand_rows ${String(rows)}; a quarry server's are positive, the default at most the maximum`);
}

/** A resource's field mask (mirrors Go quarry.MaskSchemaResponse). */
export interface MaskSchema {
  /** The names a field mask may name, sorted: the fields a response carries. */
  fields: string[];
}
