import type { FieldType } from "../core/types.js";
import type { Wire } from "../core/wire.js";

/** Filter operator (mirrors Go filter.FilterOperator). */
export type FilterOperator =
  | "eq" | "ne" | "gt" | "gte" | "lt" | "lte"
  | "in" | "nin" | "like" | "ilike"
  | "null" | "not_null" | "exists" | "contains" | "has_key"
  | "near" | "within" | "intersects"
  | "some" | "none" | "is" | "is_not";

/** A WGS 84 coordinate. */
export interface GeoPoint {
  lat: number;
  lon: number;
}

/** `$near` operand: within `distance` ("500m", "5km", "3mi") of a point. */
export interface GeoDistance extends GeoPoint {
  distance: string;
}

/** `$within` / `$intersects` operand: a box or a polygon (3–100 points). */
export type GeoShape =
  | { top_left: GeoPoint; bottom_right: GeoPoint }
  | { points: GeoPoint[] };

/** Filter operators on a field of value type V. */
export interface FilterOperators<V> {
  $eq?: V;
  $ne?: V;
  $gt?: V;
  $gte?: V;
  $lt?: V;
  $lte?: V;
  $in?: V[];
  $nin?: V[];
  /** `%` any run, `_` one character, `\` escapes the next character. */
  $like?: string;
  $ilike?: string;
  $null?: boolean;
  $not_null?: boolean;
  $exists?: boolean;
  /** String: literal substring. JSON: document containment. Array: holds every listed element (a single value is one element). */
  $contains?: unknown;
  /** JSON document: has the top-level key, a string element of a top-level array, or is the string itself (jsonb `?`). */
  $has_key?: string;
  $near?: GeoDistance;
  $within?: GeoShape;
  $intersects?: GeoShape;
  /** Relation (has-many, many-to-many) or array: some related row / element satisfies the filter or condition. */
  $some?: NestedFilter<V>;
  /** Relation or array: no related row / element satisfies the filter or condition. */
  $none?: NestedFilter<V>;
  /** Belongs-to: the related row is visible and satisfies the filter. */
  $is?: Record<string, unknown>;
  /** Belongs-to: no visible related row satisfies the filter. */
  $is_not?: Record<string, unknown>;
}

/**
 * A condition on one element of a scalar array, which `$some` / `$none`
 * take: the element type's comparisons, all holding for the same element,
 * combined by `$and` / `$or` / `$not`. `{}` holds for any element of the
 * array's type.
 */
export interface ElementCondition<E> {
  $eq?: E;
  $ne?: E;
  $gt?: E;
  $gte?: E;
  $lt?: E;
  $lte?: E;
  $in?: E[];
  $nin?: E[];
  $like?: string;
  $ilike?: string;
  /** String element: literal substring. */
  $contains?: string;
  $and?: ElementCondition<E>[];
  $or?: ElementCondition<E>[];
  $not?: ElementCondition<E>;
}

/**
 * The operand of `$some` / `$none` on a field of value type V: an element
 * condition for an array of scalars, otherwise a filter on the related
 * rows or on an array's document elements.
 */
export type NestedFilter<V> =
  NonNullable<V> extends readonly (infer E)[]
    ? [E] extends [string | number | boolean] ? ElementCondition<E> : Record<string, unknown>
    : Record<string, unknown>;

/** A filter expression for resource type T. */
export type FilterExpression<T> = {
  [K in keyof T & string]?: T[K] | FilterOperators<T[K]>;
} & {
  $and?: FilterExpression<T>[];
  $or?: FilterExpression<T>[];
  $not?: FilterExpression<T>;
};

/** Sort direction. */
export type SortDirection = "asc" | "desc";

/** A single sort field + direction. */
export interface SortField<T> {
  field: keyof T & string;
  order?: SortDirection;
}

/** Filter schema describing filterable fields. */
export interface FilterSchema {
  fields: Record<string, FilterFieldSchema>;
}

/** A single filterable field with UI metadata (mirrors Go parse.FilterFieldResponse). */
export interface FilterFieldSchema {
  name: string;
  label?: string;
  description?: string;
  data_type: FieldType;
  /**
   * "string" for a bool, integer or float field whose comparison and set
   * operands are JSON strings holding the value ("42"), as the field reads
   * in responses (json:",string"); absent, operands take the data type's
   * own JSON form.
   */
  wire?: Wire;
  operators: FilterOperator[];
  indexed?: boolean;
  immutable?: boolean;
  enum_values?: string[];
  facetable?: boolean;
  searchable?: boolean;
  /** A relation field whose related IDs a list can project (`include`). */
  includable?: boolean;
  /** A relation field whose rows a list can return beside its items (`expand`), each a row of `relation.target`. */
  expandable?: boolean;
  /** The most rows of an expandable relation an expansion carries per item (the relation's `ExpandLimit`); fewer where the page's share of `max_expand_rows` is smaller. */
  expand_limit?: number;
  group?: string;
  order?: number;
  geo_config?: { storage_type: string; srid: number };
  /** A relation field: its kind and, for a declared relation, the target resource whose filter `$some` / `$none` / `$is` / `$is_not` take. */
  relation?: { kind: "many_to_many" | "has_many" | "belongs_to"; target?: string };
  /** A JSON array of documents' element paths, filtered together by `$some` / `$none`. */
  elements?: Record<string, FilterFieldSchema>;
  /** An array's element type. */
  elem?: FieldType;
  /** A scalar array's element: the operators its `$some` / `$none` conditions take. */
  element?: FilterFieldSchema;
}

/** Sort schema describing sortable fields. */
export interface SortSchema {
  fields: Record<string, SortFieldSchema>;
  default_field?: string;
  default_dir?: SortDirection;
  max_fields: number;
}

/** A single sortable field. */
export interface SortFieldSchema {
  indexed?: boolean;
}

/** Search schema describing full-text search configuration. */
export interface SearchSchema {
  enabled: boolean;
  fields: string[];
  /** The GET query parameter the server advertises for the search; it reads `search` too. */
  param: string;
  /** The list body member a POST list takes the search in: always `search`. */
  member: string;
}

/** A single aggregation bucket (mirrors Go filter.FacetBucket). */
export interface FacetBucket {
  key: string;
  count: number;
}

/** Options accepted by a list call; each maps to one query parameter. */
export interface ListOptions<T> {
  /** `filter` — JSON filter expression. */
  filter?: FilterExpression<T>;
  /** `sort` — `"-price,name"`, or sort fields. */
  sort?: SortField<T>[] | string;
  /** `cursor` — a `page_info` cursor from an earlier page: its `end_cursor`
   *  fetches the page after it, its `start_cursor` the page before it. */
  cursor?: string;
  /** `page_size`; 0 or unset is the server's default. */
  pageSize?: number;
  /** `include_total` — populate `page_info.total_count`. */
  includeTotal?: boolean;
  /** `include_deleted` — include soft-deleted rows. */
  includeDeleted?: boolean;
  /** `search` — free-text search. */
  search?: string;
  /** `include` — relation fields whose related IDs the page carries in `_relations`. */
  include?: readonly string[];
  /** `facets` — facetable fields whose counts over the matched rows the page carries in `facets`. */
  facets?: readonly string[];
  /** `fields` — the response field mask: the members each item carries.
   *  The server refuses a name that is no field of its response (E2071);
   *  `validateBeforeSend` checks each against the schema document's
   *  `mask.fields`, when it has a mask. */
  fields?: readonly string[];
  /** `expand` — expandable relation fields whose related IDs the page
   *  carries in `_relations` and whose rows it carries in `_expanded`, one
   *  hop away. The server caps the rows per item (an item cut there is in
   *  `_truncated`) and per page (a page too large to carry one row per item
   *  is E2067 on `page_size`). */
  expand?: readonly string[];
  /** `fields[<relation>]` — each expanded relation's field mask, by
   *  relation: the members each of its rows carries, names of the target
   *  resource's `mask.fields`. A relation it leaves out, or names with no
   *  field, carries every member. */
  expandFields?: Readonly<Record<string, readonly string[]>>;
}

/** Pagination state (mirrors Go filter.PageInfo). */
export interface PageInfo {
  has_next_page: boolean;
  has_prev_page: boolean;
  start_cursor?: string;
  end_cursor?: string;
  total_count?: number;
}

/** A list page (mirrors Go filter.Page). */
export interface ListResult<T> {
  items: T[];
  page_info: PageInfo;
  /** `include` and `expand` projections: relation field → owner id → related ids. */
  _relations?: Record<string, Record<string, string[]>>;
  /** `include` and `expand` owners whose related ids were cut at the per-owner cap: relation field → owner ids. */
  _truncated?: Record<string, string[]>;
  /** `expand` rows: relation field → related id (as `_relations` names it) → the row, under the relation's `fields[<relation>]` mask; each row once, however many items name it. */
  _expanded?: Record<string, Record<string, Record<string, unknown>>>;
  /** `facets` counts: field → buckets, terms by count then key, ranges as declared. */
  facets?: FacetResult;
}

/** Options for a facet request: the population whose counts to return. */
export interface FacetOptions<T> {
  filter?: FilterExpression<T>;
  /** Free-text search: counts describe the list the same search returns. */
  search?: string;
  includeDeleted?: boolean;
}

/** Facet counts per requested field. */
export type FacetResult = Record<string, FacetBucket[]>;
