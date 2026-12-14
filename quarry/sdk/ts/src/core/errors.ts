import { type FieldError, type Problem, problemFieldErrors } from "./problem.js";
import type { ErrorBody } from "./types.js";

/**
 * A failed response. For a non-2xx, `code` and `message` come from a quarry
 * error body, or from an RFC 9457 problem document; `code` is `""` when the
 * body was neither. A 2xx without the JSON body the call reads is the
 * subclass {@link ResponseError}.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  /** The response body in quarry's error shape; a problem's `code` and `message` as mapped. */
  readonly body: ErrorBody;
  /** The problem document, when the response was one. */
  readonly problem: Problem | undefined;
  /** The entries of the problem's `errors` extension; empty otherwise. */
  readonly errors: readonly FieldError[];

  /** `options.cause` is why the body was not read, as for a refused
   *  request's body past `maxResponseBytes` ({@link ResponseTooLargeError}). */
  constructor(status: number, body: ErrorBody, problem?: Problem, options?: ErrorOptions) {
    super(body.message, options);
    this.name = "ApiError";
    this.status = status;
    this.code = body.code;
    this.body = body;
    this.problem = problem;
    this.errors = problem ? problemFieldErrors(problem) : [];
  }
}

/**
 * A 2xx response without the JSON body the call reads: no body (a 204, an
 * empty 200), or one that is not JSON (a proxy's HTML page). `code` is `""`.
 */
export class ResponseError extends ApiError {
  /** The URL the response came from. */
  readonly url: string;

  constructor(status: number, url: string, reason: string) {
    super(status, { code: "", message: `HTTP ${String(status)} from ${url}: ${reason}` });
    this.name = "ResponseError";
    this.url = url;
  }
}

/**
 * A response whose body is past the client's `maxResponseBytes`: the client
 * read no more of it and cancelled the rest. A 2xx's is thrown; a refused
 * request's is the cause of the {@link ApiError} it is, which then carries
 * its status alone.
 */
export class ResponseTooLargeError extends ResponseError {
  /** The bound, in bytes. */
  readonly limit: number;

  constructor(status: number, url: string, limit: number) {
    super(status, url, `the body is larger than maxResponseBytes (${String(limit)} bytes)`);
    this.name = "ResponseTooLargeError";
    this.limit = limit;
  }
}

/**
 * A schema document for another resource than the one requested: the server
 * serves schemas under names other than their registry names, so the
 * client's cache, keyed by registry name, cannot hold it.
 */
export class SchemaResourceError extends Error {
  readonly requested: string;
  readonly resource: string;

  constructor(requested: string, resource: string) {
    super(`requested the schema of ${requested}, got the schema of ${resource}; pass the registry name as resource(path, { schema })`);
    this.name = "SchemaResourceError";
    this.requested = requested;
    this.resource = resource;
  }
}

/** A schema document in a format version this client does not read. */
export class SchemaVersionError extends Error {
  readonly resource: string;
  readonly version: unknown;
  readonly supported: number;

  constructor(resource: string, version: unknown, supported: number) {
    super(`schema document for ${resource} is version ${String(version)}; this client reads version ${String(supported)}`);
    this.name = "SchemaVersionError";
    this.resource = resource;
    this.version = version;
    this.supported = supported;
  }
}

/** A JSON payload the client sends: a patch body, a list's or a facet request's filter, a POST list body, a create or a replace body, a request method's body. */
export type Payload = "patch" | "filter" | "list body" | "create body" | "replace body" | "request body";

/**
 * A value in a request payload that JSON.stringify would write as null
 * though it is not null: an invalid Date (its toJSON is null), any other
 * value whose toJSON returns null, and undefined, a function or a symbol in
 * an array. In a merge patch null removes the member, and in a filter it
 * compares with NULL, so the request would mean something the caller never
 * wrote. Thrown before anything is sent, whether or not the client
 * validates against the schema. {@link NonFiniteNumberError} is the case of
 * a number.
 */
export class UnencodableValueError extends RangeError {
  readonly payload: Payload;
  /** The member's RFC 6901 JSON Pointer within the payload (`/prefs/scores/2`); `""` is the payload itself. */
  readonly pointer: string;
  /** The value as the caller passed it, before any toJSON. */
  readonly value: unknown;

  constructor(payload: Payload, pointer: string, value: unknown, description: string) {
    super(`the ${payload} member ${pointer === "" ? "(the whole payload)" : pointer} is ${description}, which JSON cannot carry: JSON.stringify would send null`);
    this.name = "UnencodableValueError";
    this.payload = payload;
    this.pointer = pointer;
    this.value = value;
  }
}

/**
 * A number in a request payload that JSON cannot carry: NaN, Infinity or
 * -Infinity, which JSON.stringify writes as null (in a merge patch, the
 * member's removal). Thrown before anything is sent, whether or not the
 * client validates against the schema.
 */
export class NonFiniteNumberError extends UnencodableValueError {
  declare readonly value: number;

  constructor(payload: Payload, pointer: string, value: number) {
    super(payload, pointer, value, String(value));
    this.name = "NonFiniteNumberError";
  }
}

/** Closed vocabulary of declared schema constraints. */
export type ConstraintName = "enum" | "minlen" | "maxlen" | "min" | "max" | "minitems" | "maxitems";

export interface ConstraintFailure {
  readonly constraint: ConstraintName;
  readonly limit: string;
}

/** Schema validation error thrown by client-side validators. */
export class SchemaValidationError extends Error {
  readonly field: string;
  readonly code: string;
  readonly detail: string;
  readonly constraint: ConstraintName | undefined;
  readonly limit: string | undefined;
  /** The row of a create batch the failure is about, by its position, as
   *  the server's error names it (`index`); for E2096 the first row past
   *  the bound. Undefined for a failure of no batch row. */
  readonly index: number | undefined;

  constructor(field: string, code: string, detail: string, constraint?: ConstraintFailure, index?: number) {
    const at = index === undefined ? "" : `, index: ${String(index)}`;
    super(`${code}: ${detail} (field: ${field}${at})`);
    this.name = "SchemaValidationError";
    this.field = field;
    this.code = code;
    this.detail = detail;
    this.constraint = constraint?.constraint;
    this.limit = constraint?.limit;
    this.index = index;
  }
}

/** Every schema failure, retaining the first failure's field/code contract. */
export class SchemaValidationErrors extends SchemaValidationError {
  readonly errors: readonly SchemaValidationError[];

  constructor(errors: readonly SchemaValidationError[]) {
    const first = errors[0];
    if (!first) throw new RangeError("SchemaValidationErrors requires at least one failure");
    const constraint = first.constraint !== undefined && first.limit !== undefined
      ? { constraint: first.constraint, limit: first.limit }
      : undefined;
    super(first.field, first.code, first.detail, constraint, first.index);
    this.name = "SchemaValidationErrors";
    this.errors = errors.slice();
    this.message = errors.map(error => error.message).join("\n");
  }
}
