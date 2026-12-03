// The reads and writes of one row quarry's routes serve (Go
// exchange.Routes), beside a list's pages (filter/types.ts) and a patch's
// answer (patch/types.ts).

import type { ExpandableField, ExpandFields, IncludableField, MaskField } from "./filter/capabilities.js";
import type { BatchItemError } from "./patch/types.js";

/**
 * What a get reads of the row (mirrors Go `client.GetParams`): its
 * projection, as a list's of its items. X is the row type, or the
 * declaration of the resource's capabilities, which types each name by
 * what the server takes.
 */
export interface GetOptions<X> {
  /** `include` — relation fields whose related IDs the row carries in `_relations`. */
  include?: readonly IncludableField<X>[];
  /** `fields` — the response field mask: the members the row carries. */
  fields?: readonly MaskField<X>[];
  /** `expand` — expandable relation fields whose related IDs the row
   *  carries in `_relations` and whose rows it carries in `_expanded`. */
  expand?: readonly ExpandableField<X>[];
  /** `fields[<relation>]` — each expanded relation's field mask, by relation. */
  expandFields?: ExpandFields<X>;
}

/**
 * A row a get read (mirrors Go `client.Row`): its members in `item`, and
 * what the request includes and expands of it, as a page carries them of
 * its items, by relation rather than by owner.
 */
export interface Row<T> {
  /** The row's members alone, without `_relations`, `_truncated` or `_expanded`. */
  item: T;
  /** `include` and `expand` projections: relation field → related ids. */
  _relations?: Record<string, string[]>;
  /** The relations whose related ids were cut at the per-owner cap. */
  _truncated?: string[];
  /** `expand` rows: relation field → related id → the row, under the relation's `fields[<relation>]` mask. */
  _expanded?: Record<string, Record<string, Record<string, unknown>>>;
  /** The answer's ETag field, which the body does not carry: the row's
   *  state, which a write of it names in `ifMatch`. Absent from routes that
   *  tag no rows. */
  etag?: string;
}

/** A create's answer (mirrors Go `client.CreateAnswer`): the rows created,
 *  as a get reads each. A create that names a conflict target
 *  (`onConflict`) also answers the existing rows of the rows that
 *  conflicted, each in the bodies' order: `updated`, those its merge
 *  changed, as it left them, and `existing`, those it left as they stood;
 *  and `indexes`, each row's position among the bodies. */
export interface CreateResult<T> {
  created: T[];
  updated?: T[];
  existing?: T[];
  indexes?: CreateIndexes;
  /** The answer's ETag field, the created row's state, for a create of
   *  one row from routes that tag rows; a batch's answer sends none. */
  etag?: string;
  /** The answer's Location field, the created row's URL as the server
   *  sent it, for a create of one row; a batch's answer sends none. */
  location?: string;
}

/** The positions among a create's bodies of the rows of each part of its
 *  answer (mirrors Go `client.CreateIndexes`), each in ascending order. */
export interface CreateIndexes {
  created: number[];
  updated: number[];
  existing: number[];
}

/** A delete's answer (mirrors Go `client.DeleteAnswer`): the rows deleted, as they stood. */
export interface DeleteResult<T> {
  deleted: T[];
  /** The keys of a batch delete that matched no row. */
  failed?: BatchItemError[];
}
