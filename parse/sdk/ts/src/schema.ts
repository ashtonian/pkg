// Combined schema response (mirrors Go parse.SchemaResponse).
// This file imports from sub-packages to compose the full resource schema.

import type { FilterSchema, SearchSchema, SortSchema } from "./filter/types.js";
import type { PatchSchema } from "./patch/types.js";

/** The schema document format this client reads (Go `parse.SchemaVersion`). */
export const SCHEMA_VERSION = 1;

/** Combined schema for a single resource: the server's schema document. */
export interface ResourceSchema {
  /** The document's format version; the client refuses any but {@link SCHEMA_VERSION}. */
  version: number;
  resource: string;
  /**
   * Identifies the document's content, a hash the server computes:
   * `resource` and `revision` are the document's identity. A request's view
   * of the resource (Go `parse.RegisterResourceViews`) has the revision of
   * the paths it declares. The schema route sends it as the document's
   * `ETag`. A parse server always sends it; a document built by hand, for a
   * `SchemaValidator` of its own, may leave it out, and the client's
   * cache then takes it for a new document each time it is fetched.
   */
  revision?: string;
  /**
   * The key columns, in key order: together they name one row, and every
   * list ends its keyset with them. Absent for a schema registered without a key.
   */
  key?: string[];
  filter?: FilterSchema;
  patch?: PatchSchema;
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
}

/** A resource's list bounds (mirrors Go parse.ListSchemaResponse). */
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
}

/** A resource's field mask (mirrors Go parse.MaskSchemaResponse). */
export interface MaskSchema {
  /** The names a field mask may name, sorted: the fields a response carries. */
  fields: string[];
}
