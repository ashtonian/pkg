/**
 * Unified schema validator combining filter, sort, and patch validation.
 * Wraps the server-side schema and provides both validation and introspection.
 *
 * @example
 * ```ts
 * const v = await products.validator();
 * v.filterableFields();   // ["id", "name", "category", "price"]
 * v.facetableFields();    // ["category", "price"]
 * ```
 * @module
 */

import { Code } from "./core/codes.js";
import type { ConflictOptions, ResourceOperation } from "./core/types.js";
import { SchemaValidationError, SchemaValidationErrors } from "./core/errors.js";
import { trimSpace, wireNames } from "./core/wire.js";
import type { FilterFieldSchema, FilterOperator, FilterSchema, IncludeTotal, SortSchema } from "./filter/types.js";
import { type RelatedSchemas, relatedTargets, validateFilter } from "./filter/validate.js";
import { validateSort as validateSortImpl } from "./filter/validate.js";
import { validateCreateBody, validateReplaceBody } from "./patch/body.js";
import type { BodySchema, PatchSchema, ReplaceBodySchema } from "./patch/types.js";
import { validatePatch } from "./patch/validate.js";
import { checkListBounds, KEY_CONFLICT, type ResourceSchema } from "./schema.js";

export { SchemaValidationError };
export { relatedTargets, validateFilter } from "./filter/validate.js";
export type { RelatedSchemas } from "./filter/validate.js";
export { validatePatch } from "./patch/validate.js";
export { validateCreateBody, validateReplaceBody } from "./patch/body.js";
export { validateSort } from "./filter/validate.js";

// A document without a filter, patch or sort section has nothing to filter,
// patch or sort: the server answers each name with the code for a field it
// cannot serve (E2071, E2076, E2079). E2078 is the schema route's answer for
// a resource it does not serve, never a request's.
const noFilter: FilterSchema = { fields: {} };
const noPatch: PatchSchema = { paths: {}, max_operations: 0 };
const noSort: SortSchema = { fields: {}, max_fields: 0 };
const noBody: BodySchema & ReplaceBodySchema = { fields: {}, max_relation_values: 0 };

// atRow is err, a create batch row's failure, naming the row by its
// position, as the server's error does.
function atRow(err: unknown, index: number): unknown {
  if (err instanceof SchemaValidationErrors) {
    return new SchemaValidationErrors(err.errors.map((e) => atRow(e, index) as SchemaValidationError));
  }
  if (!(err instanceof SchemaValidationError)) {
    return err;
  }
  const constraint = err.constraint !== undefined && err.limit !== undefined ? { constraint: err.constraint, limit: err.limit } : undefined;
  return new SchemaValidationError(err.field, err.code, err.detail, constraint, index);
}

/** The names a list parameter (`facets`, `include`, `expand`, a `fields`
 *  mask) lists, as the server reads those either transport carries
 *  (`wireNames`): each trimmed as Go trims it, blank and repeated ones
 *  skipped. */
function listNames(names: readonly string[]): string[] {
  const out = new Set<string>();
  for (const raw of wireNames(names)) {
    const name = trimSpace(raw);
    if (name !== "") {
      out.add(name);
    }
  }
  return [...out];
}

/**
 * A pre-bound validator for a specific resource schema.
 * Provides both validation (throws on invalid input) and introspection
 * (lists available fields, operators, enums, facets, etc.).
 */
export class SchemaValidator {
  /** Throws `RangeError` for a document whose list bounds no quarry server
   *  sends ({@link checkListBounds}). */
  constructor(private readonly schema: ResourceSchema) {
    checkListBounds(schema);
  }

  private filterField(name: string): FilterFieldSchema | undefined {
    const fields = this.schema.filter?.fields;
    return fields && Object.hasOwn(fields, name) ? fields[name] : undefined;
  }

  /**
   * Validate a filter expression. Throws {@link SchemaValidationError} on invalid fields or operators.
   * `related` supplies relation targets' schemas, so their nested filters validate too.
   */
  validateFilter(filter: Record<string, unknown>, related?: RelatedSchemas): void {
    validateFilter(filter, this.schema.filter ?? noFilter, related);
  }

  /** Relation targets whose schemas the filter's nested relation filters need, beyond those `related` knows. */
  relatedTargets(filter: Record<string, unknown>, related?: RelatedSchemas): string[] {
    return this.schema.filter ? relatedTargets(filter, this.schema.filter, related) : [];
  }

  /** Validate a JSON Merge Patch. Throws {@link SchemaValidationError} on invalid fields or operations. */
  validatePatch(input: Record<string, unknown>): void {
    validatePatch(input, this.schema.patch ?? noPatch);
  }

  /** Validate a create body against the document's `create` section, as
   *  the server does (`validateCreateBody`). Throws
   *  {@link SchemaValidationError}; a document without the section writes
   *  no member, so every member is E2076. */
  validateCreate(body: unknown): void {
    validateCreateBody(body, this.schema.create ?? noBody);
  }

  /** Reports whether the resource serves `operation` to a client, as the
   *  document's `operations` lists them. A document that lists none, one
   *  no route of quarry's serves, serves every one: whatever serves it is
   *  the application's own. */
  serves(operation: ResourceOperation): boolean {
    const operations = this.schema.operations;
    return operations === undefined || operations.includes(operation);
  }

  /** Validate a create's conflict handling as the server reads it: a
   *  target the document lists (`unique[].name`) or `"$key"`, E2067
   *  otherwise, and a merge only where the document {@link serves}
   *  `update`, as a merge writes the existing row as a patch does. Throws
   *  {@link SchemaValidationError} naming the parameter. */
  validateConflict(conflict: ConflictOptions): void {
    const declared = (this.schema.unique ?? []).some((u) => u.name === conflict.target);
    if (conflict.target !== KEY_CONFLICT && !declared) {
      throw new SchemaValidationError("on_conflict", Code.InvalidListParam, `${this.schema.resource} declares no unique constraint '${conflict.target}'`);
    }
    if (conflict.action === "merge" && !this.serves("update")) {
      throw new SchemaValidationError("resolution", Code.InvalidListParam, `${this.schema.resource} serves no update, which a merge into an existing row is`);
    }
  }

  /** Validate a create batch as the server reads it, row by row: each as
   *  {@link validateCreate} validates it, the first refused one's failures
   *  naming it (`index`), and a row past the document's `write.max_rows`
   *  E2096 naming it. A document without `write` bounds no batch. */
  validateCreateMany(rows: readonly unknown[]): void {
    const maxRows = this.schema.write?.max_rows ?? 0;
    rows.forEach((row, index) => {
      if (maxRows > 0 && index === maxRows) {
        throw new SchemaValidationError("*", Code.TooManyCreateRows, `a create batch holds at most ${String(maxRows)} rows`, undefined, index);
      }
      try {
        this.validateCreate(row);
      } catch (err) {
        throw atRow(err, index);
      }
    });
  }

  /** Validate a replace body, the row whole, against the document's
   *  `replace` section, as the server does (`validateReplaceBody`). Throws
   *  {@link SchemaValidationError}. */
  validateReplace(row: unknown): void {
    validateReplaceBody(row, this.schema.replace ?? noBody);
  }

  /** Validate a sort string (e.g. `"-price,name"`). Throws on unknown fields or exceeding max sort fields. */
  validateSort(sortStr: string): void {
    validateSortImpl(sortStr, this.schema.sort ?? noSort);
  }

  /** Validate `include` fields. Throws unless each is an includable relation field (E2071 / E2083, as the server); names are read as the server reads them (`listNames`). */
  validateInclude(fields: readonly string[]): void {
    for (const field of listNames(fields)) {
      const f = this.filterField(field);
      if (!f) {
        throw new SchemaValidationError(field, Code.UnknownField, `include field '${field}' does not exist`);
      }
      if (!f.includable) {
        throw new SchemaValidationError(field, Code.InvalidRelation, `field '${field}' is not an includable relation`);
      }
    }
  }

  /** Validate `expand` fields and the relations `fields[<relation>]`
   *  masks name. Throws unless each expanded field is an expandable relation
   *  field (E2071 / E2083) and each masked relation is expanded (E2067), as
   *  the server; the masks' names are the targets' to check
   *  (`validateExpandFields`). Expanded names are read as the server reads
   *  them (`listNames`). A page too large to carry one row of each expansion
   *  per item (E2067 on `page_size`) is the server's to refuse: the endpoint
   *  may set its own page sizes, which the schema document does not state. */
  validateExpand(fields: readonly string[], masked: readonly string[] = []): void {
    const expanded = listNames(fields);
    this.checkExpanded(expanded);
    for (const relation of masked) {
      if (!expanded.includes(relation)) {
        const param = `fields[${relation}]`;
        throw new SchemaValidationError(param, Code.InvalidListParam, `${param} masks the rows of a relation the list does not expand`);
      }
    }
  }

  /** Returns the most rows of `relation` each item of a page of
   *  `pageSize` rows (0 for the default) carries when the list expands
   *  `expand`: the relation's `expand_limit`, or the page's share of
   *  `max_expand_rows` over its rows where that is smaller. Throws
   *  {@link SchemaValidationError} for expansions the server refuses, in
   *  its order: a name of no field (E2071) or of a field that is no
   *  expandable relation (E2083), then a page too large to carry one row of
   *  each expansion per item (E2067 on `page_size`). `pageSize` is read
   *  under the resource's page sizes, the only ones the schema document
   *  states. An endpoint may set its own: pass the rows of the page it
   *  reads, and the answer is the server's there too. No request is held to
   *  it. Undefined for a relation `expand` does not name or one the schema
   *  does not bound, a schema without the bounds, or a negative page size,
   *  which the server refuses on its own. */
  expandPerItem(relation: string, expand: readonly string[], pageSize = 0): number | undefined {
    const expanded = listNames(expand);
    const page = this.pageRows(pageSize);
    if (page === undefined || expanded.length === 0) {
      return undefined;
    }
    this.checkExpanded(expanded);
    const perItem = this.expandShare(expanded.length, page);
    const limit = this.filterField(relation)?.expand_limit;
    if (limit === undefined || !expanded.includes(relation)) {
      return undefined;
    }
    return Math.min(limit, perItem);
  }

  /** Throws unless each of `expanded` is an expandable relation field
   *  (E2071 / E2083), as the server refuses its names. */
  private checkExpanded(expanded: readonly string[]): void {
    for (const field of expanded) {
      const f = this.filterField(field);
      if (!f) {
        throw new SchemaValidationError(field, Code.UnknownField, `expand field '${field}' does not exist`);
      }
      if (!f.expandable) {
        throw new SchemaValidationError(field, Code.InvalidRelation, `field '${field}' is not an expandable relation`);
      }
    }
  }

  /** The rows of a page of `pageSize` under the resource's page sizes: the
   *  default for 0, clamped to the maximum; undefined without the bounds or
   *  for a negative size, which the server refuses on its own. */
  private pageRows(pageSize: number): number | undefined {
    const list = this.schema.list;
    if (!list || pageSize < 0) {
      return undefined;
    }
    return pageSize === 0 ? list.default_page_size : Math.min(pageSize, list.max_page_size);
  }

  /** Each item's share of a page's expanded rows, one expansion of
   *  `expansions` over `page` rows, as the server divides them. Throws the
   *  server's E2067 on `page_size` for a page too large to carry one row
   *  an item. Only for a schema with list bounds, which the constructor
   *  holds to a positive page size. */
  private expandShare(expansions: number, page: number): number {
    const rows = this.schema.list?.max_expand_rows ?? 0;
    const share = Math.floor(rows / expansions);
    const perItem = Math.floor(share / page);
    if (perItem === 0) {
      throw new SchemaValidationError("page_size", Code.InvalidListParam,
        `a page expanding ${String(expansions)} relations holds at most ${String(share)} rows, its share of the ${String(rows)} related rows a page expands; got page_size ${String(page)}`);
    }
    return perItem;
  }

  /** Validate the mask `fields[<relation>]` of the rows an expansion of
   *  `relation` returns, this schema being the relation's target's. Throws
   *  unless each name is a field the target's rows carry (E2071, as the
   *  server); a schema without a `mask` checks nothing. */
  validateExpandFields(relation: string, fields: readonly string[]): void {
    this.checkMask(fields, (field) => `response field '${field}' of relation '${relation}' does not exist`);
  }

  /** Returns the target resource of relation field `name`, or undefined
   *  for no relation field or a relation naming no target resource. */
  relationTarget(name: string): string | undefined {
    return this.filterField(name)?.relation?.target;
  }

  /** Validate `facets` fields. Throws unless each is a facetable field (E2071, as the server); names are read as the server reads them (`listNames`). */
  validateFacets(fields: readonly string[]): void {
    for (const field of listNames(fields)) {
      if (!this.filterField(field)?.facetable) {
        throw new SchemaValidationError(field, Code.UnknownField, `facet field '${field}' does not exist or is not facetable`);
      }
    }
  }

  /** Validate that the resource serves the facets a list names: one whose
   *  document does not {@link serves} `facets` refuses any (E2067 on
   *  `facets`), as quarry's list route does and as its OpenAPI document
   *  offers them. The route checks it once the list has parsed, so call it
   *  after the list's other checks, as `validateBeforeSend` does. A blank
   *  name is no facet, as the server reads them. */
  validateFacetsServed(fields: readonly string[]): void {
    if (listNames(fields).length > 0 && !this.serves("facets")) {
      throw new SchemaValidationError("facets", Code.InvalidListParam, `${this.schema.resource} serves no facets`);
    }
  }

  /** Validate a `fields` mask. Throws unless each name is a field the
   *  response carries (E2071, as the server); a blank name is skipped, as
   *  the server skips it. A schema without a `mask` checks nothing. */
  validateFields(fields: readonly string[]): void {
    this.checkMask(fields, (field) => `response field '${field}' does not exist`);
  }

  private checkMask(fields: readonly string[], unknown: (field: string) => string): void {
    const known = this.schema.mask?.fields;
    if (!known) {
      return;
    }
    for (const field of listNames(fields)) {
      if (!known.includes(field)) {
        throw new SchemaValidationError(field, Code.UnknownField, unknown(field));
      }
    }
  }

  /** Returns the names a `fields` mask may name; empty for a schema that
   *  lists none. */
  maskableFields(): string[] {
    return [...(this.schema.mask?.fields ?? [])];
  }

  /** Returns the key columns, in key order: a value per column names one
   *  row. Empty for a schema registered without a key. */
  keyColumns(): string[] {
    return [...(this.schema.key ?? [])];
  }

  /** Returns all field names that can be used in filter expressions. */
  filterableFields(): string[] {
    return this.schema.filter ? Object.keys(this.schema.filter.fields) : [];
  }

  /** Returns the allowed filter operators for a specific field. */
  operatorsFor(field: string): FilterOperator[] {
    return this.filterField(field)?.operators ?? [];
  }

  /** Returns the allowed enum values for a field, or empty array if not an enum. */
  enumValuesFor(field: string): string[] {
    return this.filterField(field)?.enum_values ?? [];
  }

  /** Returns all field names that can be modified via patch. */
  patchableFields(): string[] {
    if (!this.schema.patch) return [];
    return Object.keys(this.schema.patch.paths).map((p) => p.slice(1).replaceAll("~1", "/").replaceAll("~0", "~"));
  }

  /** Returns all field names that can be used in sort expressions. */
  sortableFields(): string[] {
    return this.schema.sort ? Object.keys(this.schema.sort.fields) : [];
  }

  /** Returns field names that support faceted aggregation (sidebar
   *  counts): none on a resource that does not {@link serves} `facets`. */
  facetableFields(): string[] {
    if (!this.schema.filter || !this.serves("facets")) return [];
    return Object.entries(this.schema.filter.fields)
      .filter(([, f]) => f.facetable)
      .map(([k]) => k);
  }

  /** Returns relation fields a list can project with `include`. */
  includableFields(): string[] {
    if (!this.schema.filter) return [];
    return Object.entries(this.schema.filter.fields)
      .filter(([, f]) => f.includable)
      .map(([k]) => k);
  }

  /** Returns relation fields a list can `expand`; `relationTarget` names each one's target resource. */
  expandableFields(): string[] {
    if (!this.schema.filter) return [];
    return Object.entries(this.schema.filter.fields)
      .filter(([, f]) => f.expandable)
      .map(([k]) => k);
  }

  /** Returns field names included in full-text search. */
  searchableFields(): string[] {
    return this.schema.search?.fields ?? [];
  }

  /** Returns true if full-text search is enabled for this resource. */
  isSearchEnabled(): boolean {
    return this.schema.search?.enabled ?? false;
  }

  /**
   * Returns whether the resource keeps soft-deleted rows, which a list's
   * `include_deleted` takes: the document's `list.deleted_rows`, undefined
   * for a document without it.
   */
  keepsDeletedRows(): boolean | undefined {
    return this.schema.list?.deleted_rows;
  }

  /**
   * Returns the `include_total` values a list may give: the document's
   * `list.totals`, undefined for a document without it.
   */
  answeredTotals(): readonly IncludeTotal[] | undefined {
    return this.schema.list?.totals;
  }

  /**
   * Returns a filter field's documentation: its label and description.
   * Returns undefined if the field doesn't exist.
   */
  fieldMeta(field: string): { label?: string | undefined; description?: string | undefined } | undefined {
    const f = this.filterField(field);
    if (!f) return undefined;
    return { label: f.label, description: f.description };
  }
}
