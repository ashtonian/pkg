import { Code } from "../core/codes.js";
import { isCivilDate } from "../core/date.js";
import { decimalInteger, isDecimal } from "../core/decimal.js";
import { SchemaValidationError } from "../core/errors.js";
import type { FieldType } from "../core/types.js";
import { fromWire } from "../core/wire.js";
import type { FilterFieldSchema, FilterOperator, FilterSchema, SortSchema } from "./types.js";

// Mirrors the Go filter parser (quarry/filter): same structure,
// same E-codes. The conformance corpus (testdata/filter_conformance.json)
// holds the two to one answer per input. Checks the server bounds by
// deployment config (depth, cost, sizes) and value formats the client cannot
// judge exactly (timestamps, UUID spellings) are left to the server.

const OPERATOR_KEYS = new Set([
  "$eq", "$ne", "$gt", "$gte", "$lt", "$lte", "$in", "$nin", "$like", "$ilike",
  "$null", "$not_null", "$exists", "$contains", "$has_key", "$near", "$within", "$intersects",
  "$some", "$none", "$every", "$is", "$is_not",
  "$or", "$and", "$not",
]);

const NESTED_OPS = new Set<FilterOperator>(["some", "none", "every", "is", "is_not"]);

/**
 * Looks up a relation target's filter schema by resource name. Without one
 * (or when it returns undefined), a relation's nested filter is left to the
 * server.
 */
export type RelatedSchemas = (resource: string) => FilterSchema | undefined;

function isObject(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function isOperatorObject(v: Record<string, unknown>): boolean {
  const keys = Object.keys(v);
  return keys.length > 0 && (keys.some((k) => OPERATOR_KEYS.has(k)) || keys.every((k) => k.startsWith("$")));
}

/** Validate a filter expression against a FilterSchema. */
export function validateFilter(
  filter: Record<string, unknown>,
  schema: FilterSchema,
  related?: RelatedSchemas,
): void {
  for (const key of Object.keys(filter).toSorted()) {
    const value = filter[key];
    if (key === "$and" || key === "$or" || key === "$not") {
      validateLogical(key, value, (branch) => { validateFilter(branch, schema, related); });
      continue;
    }
    const field = Object.hasOwn(schema.fields, key) ? schema.fields[key] : undefined;
    if (!field) {
      throw new SchemaValidationError(
        key, Code.UnknownField,
        `Unknown filter field "${key}". Valid fields: ${Object.keys(schema.fields).join(", ")}`,
      );
    }
    // An object with an operator key, or whose keys all start with $, is an
    // operator object, so a misspelt operator is refused; any other value —
    // including a plain object, which is a JSON document — is equality.
    if (isObject(value) && isOperatorObject(value)) {
      validateOperators(key, value, field, related);
      continue;
    }
    assertAllowed(key, "eq", field);
    validateValue(key, "eq", value, field);
  }
}

// validateLogical checks a $and / $or / $not of a filter or of an element
// condition, each branch checked by validate.
function validateLogical(key: "$and" | "$or" | "$not", value: unknown, validate: (branch: Record<string, unknown>) => void): void {
  if (key === "$not") {
    if (!isObject(value)) {
      throw new SchemaValidationError(key, Code.InvalidJSON, "$not requires an object value");
    }
    if (Object.keys(value).length === 0) {
      throw new SchemaValidationError(key, Code.InvalidJSON, "$not requires a non-empty object");
    }
    validate(value);
    return;
  }
  if (!Array.isArray(value)) {
    throw new SchemaValidationError(key, Code.InvalidJSON, `${key} requires an array value`);
  }
  let conditions = 0;
  for (const branch of value) {
    if (!isObject(branch)) {
      throw new SchemaValidationError(key, Code.InvalidJSON, `${key} array items must be objects`);
    }
    validate(branch);
    conditions += Object.keys(branch).length;
  }
  if (conditions === 0) {
    throw new SchemaValidationError(key, Code.InvalidJSON, `${key} requires at least one non-empty condition`);
  }
}

function validateOperators(name: string, ops: Record<string, unknown>, field: FilterFieldSchema, related?: RelatedSchemas): void {
  for (const key of Object.keys(ops).toSorted()) {
    if (!key.startsWith("$")) {
      throw new SchemaValidationError(
        name, Code.InvalidOperator,
        `Unexpected key "${key}" in operator object (keys must start with $)`,
      );
    }
    if (!OPERATOR_KEYS.has(key)) {
      throw new SchemaValidationError(name, Code.InvalidOperator, `Unknown operator "${key}"`);
    }
    const op = key.slice(1) as FilterOperator;
    assertAllowed(name, op, field);
    const val = ops[key];
    if (NESTED_OPS.has(op)) {
      validateNested(name, op, val, field, related);
      continue;
    }
    if (isNullTest(op)) {
      if (typeof val !== "boolean") {
        throw new SchemaValidationError(name, Code.ValueTypeMismatch, `$${op} requires a boolean value`);
      }
      continue;
    }
    validateValue(name, op, val, field);
  }
}

// validateNested checks a relation's or an array's nested filter: an
// object, valid as a condition on a scalar array's element, against a JSON
// array's element paths, or against the target's schema when the client has
// it (the server checks it otherwise). `$every` takes no key on a relation
// (E2083) and no empty filter, which every row would satisfy.
function validateNested(name: string, op: FilterOperator, val: unknown, field: FilterFieldSchema, related?: RelatedSchemas): void {
  if (field.element) {
    if (!isObject(val)) {
      throw new SchemaValidationError(name, Code.InvalidJSON, `$${op} on "${name}" requires a condition on its elements, such as {"$in": [...]}`);
    }
    validateElementCondition(name, val, field.element);
    refuseEmptyEvery(name, op, val);
    return;
  }
  if (!isObject(val)) {
    if (op === "every" && !field.elements) {
      throw new SchemaValidationError(name, Code.InvalidRelation, `relation "${name}" takes a filter of its related rows with $every, not a key: name the key in that filter`);
    }
    throw new SchemaValidationError(name, Code.InvalidJSON, `$${op} on "${name}" requires a filter object`);
  }
  const nested = field.elements
    ? { fields: field.elements }
    : field.relation?.target !== undefined ? related?.(field.relation.target) : undefined;
  if (nested) validateFilter(val, nested, related);
  refuseEmptyEvery(name, op, val);
}

function refuseEmptyEvery(name: string, op: FilterOperator, val: Record<string, unknown>): void {
  if (op === "every" && Object.keys(val).length === 0) {
    throw new SchemaValidationError(name, Code.InvalidJSON, `$every on "${name}" requires a non-empty filter`);
  }
}

// validateElementCondition checks a condition on one element of a scalar
// array: the element's operators, combined by $and / $or / $not.
function validateElementCondition(name: string, cond: Record<string, unknown>, element: FilterFieldSchema): void {
  for (const key of Object.keys(cond).toSorted()) {
    const value = cond[key];
    if (key === "$and" || key === "$or" || key === "$not") {
      validateLogical(key, value, (branch) => { validateElementCondition(name, branch, element); });
      continue;
    }
    validateOperators(name, { [key]: value }, element);
  }
}

/** Relation targets whose schemas a filter's nested relation filters need, beyond those known. */
export function relatedTargets(
  filter: Record<string, unknown>,
  schema: FilterSchema,
  related?: RelatedSchemas,
): string[] {
  const out = new Set<string>();
  const walk = (f: Record<string, unknown>, s: FilterSchema): void => {
    for (const [key, value] of Object.entries(f)) {
      if (key === "$and" || key === "$or") {
        if (Array.isArray(value)) for (const b of value) if (isObject(b)) walk(b, s);
        continue;
      }
      if (key === "$not") {
        if (isObject(value)) walk(value, s);
        continue;
      }
      const field = Object.hasOwn(s.fields, key) ? s.fields[key] : undefined;
      const target = field?.relation?.target;
      if (target === undefined || !isObject(value)) continue;
      for (const [op, nested] of Object.entries(value)) {
        if (!NESTED_OPS.has(op.slice(1) as FilterOperator) || !isObject(nested)) continue;
        const ts = related?.(target);
        if (ts) walk(nested, ts);
        else out.add(target);
      }
    }
  };
  walk(filter, schema);
  return [...out];
}

// The NULL tests take a boolean operand.
function isNullTest(op: FilterOperator): boolean {
  return op === "null" || op === "not_null" || op === "exists";
}

// A field's operators are those the server takes on it: the schema document
// lists each NULL test a declared one implies.
function assertAllowed(name: string, op: FilterOperator, field: FilterFieldSchema): void {
  if (!field.operators.includes(op)) {
    throw new SchemaValidationError(
      name, Code.InvalidOperator,
      `Operator "${op}" is not allowed on field "${name}". Allowed: ${field.operators.join(", ")}`,
    );
  }
}

function validateValue(name: string, op: FilterOperator, val: unknown, field: FilterFieldSchema): void {
  if (op === "has_key") {
    if (typeof val !== "string") {
      throw new SchemaValidationError(name, Code.ValueTypeMismatch, `$has_key on "${name}" requires a string key`);
    }
    return;
  }
  if (field.data_type === "json" || field.data_type === "object") {
    if (val === null) {
      throw new SchemaValidationError(name, Code.ValueTypeMismatch, "null is not a comparable document; use $null");
    }
    return;
  }
  if (field.data_type === "array") {
    // `$contains` lists elements, a single value being one; an array whose
    // element type the schema leaves out is the server's to check.
    if (op === "contains" && field.element) {
      for (const member of Array.isArray(val) ? val : [val]) validateMember(name, member, field.element);
    }
    return;
  }
  if (field.data_type === "geo") {
    return; // shapes are the server's to check
  }
  switch (op) {
    case "contains":
      if (typeof val !== "string") {
        throw new SchemaValidationError(name, Code.ValueTypeMismatch, `$contains on "${name}" requires a string`);
      }
      return;
    case "like":
    case "ilike":
      if (typeof val !== "string") {
        throw new SchemaValidationError(name, Code.ValueTypeMismatch, `$${op} on "${name}" requires a string pattern`);
      }
      if (endsWithEscape(val)) {
        throw new SchemaValidationError(name, Code.ValueTypeMismatch, "pattern ends with the escape character \\");
      }
      return;
    case "in":
    case "nin":
      if (!Array.isArray(val)) {
        throw new SchemaValidationError(name, Code.InvalidArray, `$${op} on "${name}" requires an array value`);
      }
      for (const member of val) validateMember(name, member, field);
      return;
    default:
      validateMember(name, val, field);
  }
}

// endsWithEscape reports an unpaired trailing backslash, which the server
// rejects rather than guessing a literal.
function endsWithEscape(pattern: string): boolean {
  let run = 0;
  for (let i = pattern.length - 1; i >= 0 && pattern[i] === "\\"; i--) run++;
  return run % 2 === 1;
}

// validateMember checks one scalar against the field type, then the enum
// allowlist — the Go normalizeMember order.
function validateMember(name: string, val: unknown, field: FilterFieldSchema): void {
  const type = field.data_type;
  if (field.wire === "string") {
    validateQuotedMember(name, val, type);
    return;
  }
  let ok = true;
  switch (type) {
    case "date":
      ok = isCivilDate(val);
      break;
    // The server parses these types' text; the client checks only that a
    // value is a string, as it does for a UUID.
    case "string":
    case "timestamp":
    case "time":
    case "interval":
    case "inet":
    case "cidr":
    case "macaddr":
    case "uuid":
      ok = typeof val === "string";
      break;
    case "int":
      ok = typeof val === "number" && Number.isInteger(val);
      break;
    case "float":
      ok = typeof val === "number" && Number.isFinite(val);
      break;
    case "decimal":
      ok = isDecimal(val);
      break;
    case "bool":
      ok = typeof val === "boolean";
      break;
  }
  if (!ok) {
    const code = type === "uuid" ? Code.InvalidUUID : Code.ValueTypeMismatch;
    throw new SchemaValidationError(name, code, `Field "${name}" expects ${type}, got ${val === null ? "null" : typeof val}`);
  }
  if (field.enum_values && field.enum_values.length > 0 && typeof val === "string" && !field.enum_values.includes(val)) {
    throw new SchemaValidationError(
      name, Code.InvalidEnumValue,
      `Value "${val}" is not a valid enum value for "${name}". Allowed: ${field.enum_values.join(", ")}`,
    );
  }
}

// validateQuotedMember checks an operand of a json:",string" field: a JSON
// string holding the value's JSON text, an integer's integral (its 64-bit
// range is the server's to check, as for any integer field).
function validateQuotedMember(name: string, val: unknown, type: FieldType): void {
  const v = fromWire(type, val);
  let ok = v !== undefined;
  if (type === "int") ok = typeof v === "string" && decimalInteger(v) !== undefined;
  if (type === "float") ok = typeof v === "number" && Number.isFinite(v);
  if (!ok) {
    throw new SchemaValidationError(name, Code.ValueTypeMismatch,
      `Field "${name}" expects its ${type} as a JSON string holding it (json:",string"), got ${describe(val)}`);
  }
}

function describe(val: unknown): string {
  return typeof val === "string" ? JSON.stringify(val) : val === null ? "null" : typeof val;
}

/**
 * Validate a sort string against a SortSchema, as Go's ParseSort does:
 * blank items name no field and count toward no limit, and a field named
 * twice is E2079.
 */
export function validateSort(sortStr: string, schema: SortSchema): void {
  const fields = sortStr.split(",").map((part) => part.trim()).filter((part) => part !== "");
  const maxFields = schema.max_fields === 0 ? 3 : schema.max_fields;
  if (fields.length > maxFields) {
    throw new SchemaValidationError(
      "*", Code.SortFieldLimit,
      `Too many sort fields (${String(fields.length)}). Maximum: ${String(maxFields)}`,
    );
  }
  const named = new Set<string>();
  for (const raw of fields) {
    const field = raw.startsWith("-") || raw.startsWith("+") ? raw.slice(1) : raw;
    if (!Object.hasOwn(schema.fields, field) || !schema.fields[field]) {
      throw new SchemaValidationError(
        field, Code.SortFieldNotAllowed,
        `Sort field "${field}" is not allowed. Sortable fields: ${Object.keys(schema.fields).join(", ")}`,
      );
    }
    if (named.has(field)) {
      throw new SchemaValidationError(field, Code.SortFieldNotAllowed, `Sort field "${field}" is named more than once`);
    }
    named.add(field);
  }
}
