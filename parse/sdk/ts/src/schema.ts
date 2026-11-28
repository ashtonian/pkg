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
}

/** A resource's field mask (mirrors Go parse.MaskSchemaResponse). */
export interface MaskSchema {
  /** The names a field mask may name, sorted: the fields a response carries. */
  fields: string[];
}
