import { Code } from "../core/codes.js";
import { isCivilDate } from "../core/date.js";
import { compareDecimals, decimalInteger, isDecimal } from "../core/decimal.js";
import { escapePointerToken } from "../core/json.js";
import { fromWire } from "../core/wire.js";
import { SchemaValidationError, SchemaValidationErrors } from "../core/errors.js";
import type { ConstraintFailure } from "../core/errors.js";
import type { FieldType } from "../core/types.js";
import { resolvePath } from "./pattern.js";
import type { PatchOp, PatchSchema, ValueSchema } from "./types.js";

/**
 * Validate a JSON Merge Patch against a PatchSchema as the Go parser does:
 * each key is a patchable top-level path (an RFC 6901 JSON Pointer, matched
 * against the schema's keys and its `*` / `**` patterns as the server
 * matches them), null
 * only where the path is nullable (and `remove` allowed) and not required on
 * patch, every other value
 * of the path's type — numbers integral and within the path's Go kind,
 * strings in its enum, values within its bounds, arrays of its element type
 * within its element counts (each element in the enum and bounds), a
 * document's list within the counts its path states (a column of structs),
 * a relation's membership a list of keys of its element type, or of arrays of
 * a value per key column for a target key of several, none null (a null
 * membership is the clear) —
 * and the operation count within the maximum, counting each
 * top-level member and each nested object below it. The corpus
 * testdata/patch_conformance.json holds the two to one answer per input.
 * Formats the client cannot judge exactly (timestamp and UUID spellings),
 * values inside JSON documents, and the server's depth and size bounds are
 * left to the server.
 */
export function validatePatch(input: Record<string, unknown>, schema: PatchSchema): void {
  const fields = Object.keys(input);

  const ops = mergeOperations(input, 1);
  if (schema.max_operations > 0 && ops > schema.max_operations) {
    throw new SchemaValidationError(
      "*", Code.TooManyOps,
      `Too many patch operations (${String(ops)}). Maximum: ${String(schema.max_operations)}`,
    );
  }

  const failures = fields.toSorted().flatMap(field => validateField(field, input[field], schema));
  const first = failures[0];
  if (failures.length === 1 && first) throw first;
  if (failures.length > 1) throw new SchemaValidationErrors(failures);
}

function validateField(field: string, value: unknown, schema: PatchSchema): SchemaValidationError[] {
  const pathSchema = resolvePath(schema.paths, `/${escapePointerToken(field)}`);
  if (!pathSchema) {
    return [new SchemaValidationError(field, Code.PatchFieldNotFound,
      `Field "${field}" is not patchable. Patchable fields: ${Object.keys(schema.paths).map(unescapePointer).join(", ")}`)];
  }
  const refusedNull = nullRefusal(field, value, pathSchema);
  if (refusedNull) {
    return [refusedNull];
  }
  if (value === null && pathSchema.required) {
    return [new SchemaValidationError(field, Code.OpNotAllowed, `Field "${field}" is required on patch, so a patch can neither remove it nor set it to null`)];
  }
  // A relation's null is the clear, a replace with no keys, as the parser
  // reads it.
  const op: PatchOp = value === null && !pathSchema.relation ? "remove" : "replace";
  if (!pathSchema.allowed_ops.includes(op)) {
    return [new SchemaValidationError(field, Code.OpNotAllowed,
      `Operation "${op}" is not allowed on "${field}". Allowed: ${pathSchema.allowed_ops.join(", ")}`)];
  }
  return value === null ? [] : validateValue(field, value, pathSchema, schema.max_relation_values ?? 0);
}

/**
 * The refusal of a null for a field that takes none (E2077): one neither
 * nullable nor a relation, whose null is the clear of its memberships.
 * Undefined for any other value.
 */
export function nullRefusal(field: string, value: unknown, path: ValueSchema): SchemaValidationError | undefined {
  if (value !== null || path.nullable || path.relation) {
    return undefined;
  }
  const constraint: ConstraintFailure | undefined = path.min_items !== undefined && path.min_items > 0
    ? { constraint: "minitems", limit: String(path.min_items) }
    : undefined;
  return new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" cannot be null`, constraint);
}

/**
 * The failures of a value other than null for a field of the value schema
 * `path`, as the parser judges a patch's or a body's member: its type, enum
 * and bounds, an array's element type and counts, a document's list's
 * counts, a relation's keys and how many of them (`maxRelationValues`, 0
 * for no bound). Empty when it passes.
 */
export function validateValue(field: string, value: unknown, path: ValueSchema, maxRelationValues: number): SchemaValidationError[] {
  if (path.relation) return validateMembership(field, value, path, maxRelationValues);
  if (path.data_type === "array") {
    if (!Array.isArray(value)) {
      return [new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" expects an array`)];
    }
    const elementType = path.elem;
    if (elementType && value.some(el => !scalarOK(el, elementType, path.number_kind))) {
      return [new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" expects ${elementType} elements`)];
    }
    const failures = elementType ? value.flatMap(el => checkValueTags(field, el, elementType, path)) : [];
    failures.push(...itemCountFailures(field, value, path));
    return failures;
  }
  if (path.wire === "string") return validateQuotedValue(field, value, path);
  if (!scalarOK(value, path.data_type, path.number_kind)) {
    return [new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" expects ${path.data_type}, got ${typeof value}`)];
  }
  const failures = checkValueTags(field, value, path.data_type, path);
  // A document's list (a column of structs) is counted as an array is; a
  // value of another shape is the server's to judge.
  if (Array.isArray(value)) failures.push(...itemCountFailures(field, value, path));
  return failures;
}

// itemCountFailures are the counts a list breaks, its path's min_items and
// max_items.
function itemCountFailures(field: string, value: unknown[], path: ValueSchema): SchemaValidationError[] {
  const failures: SchemaValidationError[] = [];
  if (path.min_items !== undefined && value.length < path.min_items) {
    failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must hold at least ${String(path.min_items)} elements, got ${String(value.length)}`,
      { constraint: "minitems", limit: String(path.min_items) }));
  }
  if (path.max_items !== undefined && value.length > path.max_items) {
    failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must hold at most ${String(path.max_items)} elements, got ${String(value.length)}`,
      { constraint: "maxitems", limit: String(path.max_items) }));
  }
  return failures;
}

// validateMembership checks a relation's value as the parser does: a list of
// keys of the path's element type (E2077 otherwise), none null (E2118), at
// most maxRelationValues of them once repeats are removed (E2119; 0 is
// unlimited). A path whose wire is "string" takes each key as a JSON string
// holding it, as its target's quoted key reads in responses; repeats are
// found on the key it holds. A target key of several columns (path.key)
// takes each key as an array of a value per column, each judged as its
// column's.
function validateMembership(field: string, value: unknown, path: ValueSchema, maxRelationValues: number): SchemaValidationError[] {
  if (!Array.isArray(value)) {
    return [new SchemaValidationError(field, Code.PatchValueInvalid, `Relation "${field}" expects an array of keys`)];
  }
  if (value.some(el => el === null)) {
    return [new SchemaValidationError(field, Code.RelationValueInvalid, `Relation "${field}" takes keys, which are never null`)];
  }
  const columns = path.key ?? [];
  let identity: (el: unknown) => unknown = el => el;
  if (columns.length > 1) {
    const ok = (el: unknown) => Array.isArray(el) && el.length === columns.length &&
      columns.every((c, i) => keyValue(el[i], c.data_type, c.wire, c.number_kind) !== undefined);
    if (!value.every(ok)) {
      const types = columns.map(c => c.data_type).join(", ");
      return [new SchemaValidationError(field, Code.PatchValueInvalid, `Relation "${field}" expects keys of ${String(columns.length)} values, one per key column (${types})`)];
    }
    identity = el => JSON.stringify(columns.map((c, i) => keyValue((el as unknown[])[i], c.data_type, c.wire, c.number_kind)));
  } else if (path.elem) {
    const elementType = path.elem;
    if (!value.every(el => keyValue(el, elementType, path.wire, path.number_kind) !== undefined)) {
      const form = path.wire === "string" ? ` as JSON strings holding them (json:",string")` : "";
      return [new SchemaValidationError(field, Code.PatchValueInvalid, `Relation "${field}" expects ${elementType} keys${form}`)];
    }
    identity = el => keyValue(el, elementType, path.wire, path.number_kind);
  }
  if (maxRelationValues > 0) {
    const distinct = new Set(value.map(identity)).size;
    if (distinct > maxRelationValues) {
      return [new SchemaValidationError(field, Code.RelationPatchTooLarge,
        `Relation "${field}" names ${String(distinct)} keys; at most ${String(maxRelationValues)} in one patch`)];
    }
  }
  return [];
}

// validateQuotedValue checks a json:",string" path's value: a JSON string
// holding the value's JSON text. Its text keeps an integer exact, so the
// client checks a 64-bit kind's range and every bound exactly.
function validateQuotedValue(field: string, value: unknown, path: ValueSchema): SchemaValidationError[] {
  const type = path.data_type;
  const v = quotedValue(value, type, path.number_kind);
  if (v === undefined) {
    const got = typeof value === "string" ? JSON.stringify(value) : typeof value;
    return [new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" expects its ${type} as a JSON string holding it (json:",string"), got ${got}`)];
  }
  return checkValueTags(field, v, type, path);
}

// keyValue is the key value v holds, as a column of type in wire form, or
// undefined when it holds none.
function keyValue(v: unknown, type: FieldType, wire?: string, kind?: string): unknown {
  if (wire === "string") return quotedValue(v, type, kind);
  return scalarOK(v, type, kind) ? v : undefined;
}

// quotedValue is the value a quoted value's JSON string holds, or undefined
// when it holds none of type (an integer within kind, a finite float).
function quotedValue(value: unknown, type: FieldType, kind?: string): unknown {
  const v = fromWire(type, value);
  if (v === undefined) return undefined;
  if (type === "int") {
    const n = typeof v === "string" ? decimalInteger(v) : undefined;
    return n !== undefined && intInKind(n, kind) ? v : undefined;
  }
  if (type === "float") return typeof v === "number" && Number.isFinite(v) ? v : undefined;
  return v;
}

// The integer kinds' ranges, exactly. An unknown kind is the widest domain
// the server allows, int64's minimum to uint64's maximum.
const KIND_RANGES: Record<string, [bigint, bigint]> = {
  int8: [-(2n ** 7n), 2n ** 7n - 1n], int16: [-(2n ** 15n), 2n ** 15n - 1n],
  int32: [-(2n ** 31n), 2n ** 31n - 1n], int64: [-(2n ** 63n), 2n ** 63n - 1n], int: [-(2n ** 63n), 2n ** 63n - 1n],
  uint8: [0n, 2n ** 8n - 1n], uint16: [0n, 2n ** 16n - 1n], uint32: [0n, 2n ** 32n - 1n],
  uint64: [0n, 2n ** 64n - 1n], uint: [0n, 2n ** 64n - 1n],
};

function intInKind(n: bigint, kind?: string): boolean {
  const [lo, hi] = (kind ? KIND_RANGES[kind] : undefined) ?? [-(2n ** 63n), 2n ** 64n - 1n];
  return n >= lo && n <= hi;
}

/** The path's enum and bounds, on a value of type (an array path's element type). */
function checkValueTags(field: string, value: unknown, type: FieldType, path: ValueSchema): SchemaValidationError[] {
  const failures: SchemaValidationError[] = [];
  if (path.enum_values && path.enum_values.length > 0 && typeof value === "string" && !path.enum_values.includes(value)) {
    failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Value "${value}" is not allowed for "${field}". Allowed: ${path.enum_values.join(", ")}`,
      { constraint: "enum", limit: path.enum_values.join(",") }));
  }
  if (type === "string" && typeof value === "string") {
    // Count Unicode code points, matching Go's string bounds.
    const length = Array.from(value).length;
    if (path.min_length !== undefined && length < path.min_length) {
      failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must hold at least ${String(path.min_length)} characters, got ${String(length)}`,
        { constraint: "minlen", limit: String(path.min_length) }));
    }
    if (path.max_length !== undefined && length > path.max_length) {
      failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must hold at most ${String(path.max_length)} characters, got ${String(length)}`,
        { constraint: "maxlen", limit: String(path.max_length) }));
    }
    return failures;
  }
  if (path.minimum !== undefined && compareBound(value, path.minimum, type, path.number_kind) < 0) {
    failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must be at least ${path.minimum}`,
      { constraint: "min", limit: path.minimum }));
  }
  if (path.maximum !== undefined && compareBound(value, path.maximum, type, path.number_kind) > 0) {
    failures.push(new SchemaValidationError(field, Code.PatchValueInvalid, `Field "${field}" must be at most ${path.maximum}`,
      { constraint: "max", limit: path.maximum }));
  }
  return failures;
}

// compareBound orders a number against a bound as the server does: a float
// at its kind's precision (both rounded alike, so max "0.1" admits a
// float32 0.1), an integer or decimal exactly. Anything else is not the
// bound's to judge (0).
function compareBound(value: unknown, bound: string, type: FieldType, kind?: string): number {
  if (type === "float" && typeof value === "number") {
    const round = kind === "float32" ? Math.fround : (n: number) => n;
    const v = round(value);
    const b = round(Number(bound));
    if (v < b) return -1;
    return v > b ? 1 : 0;
  }
  if (type === "int" || type === "decimal") return compareDecimals(value, bound) ?? 0;
  return 0;
}

// Integer ranges a JavaScript number holds exactly; 64-bit kinds are the
// server's to range-check.
const INT_RANGES: Record<string, [number, number]> = {
  int8: [-128, 127], int16: [-32768, 32767], int32: [-2147483648, 2147483647],
  uint8: [0, 255], uint16: [0, 65535], uint32: [0, 4294967295],
};

function scalarOK(v: unknown, type: string, kind?: string): boolean {
  switch (type) {
    case "date":
      return isCivilDate(v);
    case "string":
    case "timestamp":
    case "time":
    case "interval":
    case "inet":
    case "cidr":
    case "macaddr":
    case "uuid":
      return typeof v === "string";
    case "bool":
      return typeof v === "boolean";
    case "int": {
      if (typeof v !== "number" || !Number.isInteger(v)) return false;
      const range = kind ? INT_RANGES[kind] : undefined;
      return !range || (v >= range[0] && v <= range[1]);
    }
    case "float":
      return typeof v === "number" && Number.isFinite(v);
    case "decimal":
      return isDecimal(v);
    default:
      return true; // documents and other shapes are the server's to check
  }
}

/** A one-token pointer back to its key, for messages. */
function unescapePointer(pointer: string): string {
  return pointer.slice(1).replaceAll("~1", "/").replaceAll("~0", "~");
}

/** Mirrors the Go parser's merge-patch operation count. */
function mergeOperations(obj: Record<string, unknown>, depth: number): number {
  let ops = 0;
  for (const value of Object.values(obj)) {
    const nested = typeof value === "object" && value !== null && !Array.isArray(value);
    if (depth === 1 || nested) ops++;
    if (nested) ops += mergeOperations(value as Record<string, unknown>, depth + 1);
  }
  return ops;
}
