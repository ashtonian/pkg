/**
 * @ashtonian/quarry — TypeScript SDK for the quarry package.
 *
 * Provides type-safe filter building, sort building, schema validation,
 * faceted search support, and a fetch-based API client for servers built
 * with the Go quarry package.
 *
 * @example
 * ```ts
 * import { createClient, filter, sort } from "@ashtonian/quarry";
 *
 * const client = createClient({ baseURL: "https://api.example.com" });
 * const products = client.resource<Product>("products");
 *
 * const page = await products.list({
 *   filter: filter<Product>().where("status", "active").build(),
 *   sort: sort<Product>().desc("price").toString(),
 *   pageSize: 25,
 *   includeTotal: "exact",
 * });
 * page.page_info.end_cursor; // next page cursor
 * const counts = await products.facets(["category"]);
 * ```
 *
 * @packageDocumentation
 */

// Core (shared types and errors)
export { Code } from "./core/index.js";
export { ApiError, NonFiniteNumberError, ResponseError, ResponseTooLargeError, SchemaResourceError, SchemaValidationError, SchemaValidationErrors, SchemaVersionError, UnencodableValueError } from "./core/index.js";
export type { ConflictOptions, CreateRequestOptions, ErrorBody, FieldType, KeyValue, ListRequestOptions, Payload, RequestOptions, ResourceKey, ResourceOperation, ResourceSendOptions, SendOptions, WriteOperation, WriteRequestOptions } from "./core/index.js";
export type { FieldError, Problem } from "./core/index.js";

// Filter
export { and, filter, FilterBuilder, not, or, sort, SortBuilder } from "./filter/index.js";
export type { Filterable } from "./filter/index.js";
export { validateFilter, validateSort } from "./filter/index.js";
export type {
  BodyCapabilities,
  CapabilityFilter,
  CreateInput,
  ExpandableField,
  ExpandFields,
  FacetableField,
  FieldCapabilities,
  FieldCapability,
  FieldCondition,
  FilterField,
  FilterValue,
  IncludableField,
  ListFacetField,
  MaskField,
  NestedCapability,
  ReplaceCapabilities,
  ReplaceInput,
  ResourceCapabilities,
  SortableField,
  SortString,
  SortText,
  WriteCapabilities,
  WriteCapability,
} from "./filter/index.js";
export type {
  ElementCondition,
  FacetBucket,
  FacetOptions,
  FacetResult,
  FilterExpression,
  FilterFieldSchema,
  FilterOperator,
  FilterOperators,
  FilterSchema,
  GeoDistance,
  GeoPoint,
  GeoShape,
  IncludeTotal,
  ListOptions,
  ListResult,
  NestedFilter,
  PageInfo,
  SearchMode,
  SearchSchema,
  SortDirection,
  SortField,
  SortFieldSchema,
  SortSchema,
} from "./filter/index.js";

// Patch, and the create and replace bodies
export { validateCreateBody, validatePatch, validateReplaceBody } from "./patch/index.js";
export type {
  BatchItemError,
  MergeDocument,
  MergeValue,
  PatchInput,
  PatchOp,
  BodyFieldSchema,
  BodySchema,
  PatchPathSchema,
  PatchResult,
  PatchSchema,
  RelationKeyColumn,
  ReplaceBodySchema,
  ValueSchema,
} from "./patch/index.js";

// Combined (client + rows + schema + validator)
export { createClient } from "./client.js";
export type { Client, ClientConfig, Resource } from "./client.js";
export type { CreateIndexes, CreateResult, DeleteResult, GetOptions, Row } from "./rows.js";
export { KEY_CONFLICT, SCHEMA_VERSION } from "./schema.js";
export type { KeySource, ListSchema, MaskSchema, ResourceSchema, Tenancy, UniqueSchema, WriteSchema } from "./schema.js";
export { SchemaValidator } from "./validate.js";

export type { ConstraintName, ConstraintFailure } from "./core/errors.js";
