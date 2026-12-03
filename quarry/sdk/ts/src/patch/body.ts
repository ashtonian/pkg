import { Code } from "../core/codes.js";
import { SchemaValidationError, SchemaValidationErrors } from "../core/errors.js";
import { isRecord } from "../core/problem.js";
import type { BodySchema, ReplaceBodySchema } from "./types.js";
import { nullRefusal, validateValue } from "./validate.js";

/**
 * Validate a create body against the schema document's `create` section as
 * the Go parser does (`ParseCreate`), in its order: a body that is not a
 * JSON object is E2086; the first member, in member order, the section
 * refuses is E2091; then every member's value is judged as a patch of its
 * field judges it (E2077, E2118, E2119), a member of no field being E2076;
 * then the first member it requires that the body leaves out is E2090. The
 * corpus testdata/create_conformance.json holds the two to one answer per
 * body.
 */
export function validateCreateBody(body: unknown, schema: BodySchema): void {
  validateBody(body, schema, new Set(), "a create");
}

/**
 * Validate a replace body, the row whole, against the schema document's
 * `replace` section as the Go parser does (`ParseReplace`), in the order
 * {@link validateCreateBody} has. A member the section holds is taken as
 * it is: the server compares it with the stored value, which no client
 * can judge. The corpus testdata/replace_conformance.json holds the two to
 * one answer per body.
 */
export function validateReplaceBody(body: unknown, schema: ReplaceBodySchema): void {
  validateBody(body, schema, new Set(schema.held ?? []), "a replace");
}

function validateBody(body: unknown, schema: BodySchema, held: ReadonlySet<string>, verb: string): void {
  if (!isRecord(body)) {
    throw new SchemaValidationError("*", Code.InvalidJSON, `${verb} body is a JSON object`);
  }
  const members = Object.keys(body).toSorted();
  const refused = new Set(schema.refused ?? []);
  const named = members.find((member) => refused.has(member));
  if (named !== undefined) {
    throw new SchemaValidationError(named, Code.MemberNotWritable, `Member "${named}" is not written by ${verb}`);
  }
  const failures = members.flatMap((member) => {
    if (held.has(member)) {
      return [];
    }
    return validateMember(member, body[member], schema);
  });
  const first = failures[0];
  if (failures.length === 1 && first) throw first;
  if (failures.length > 1) throw new SchemaValidationErrors(failures);
  const missing = Object.keys(schema.fields).toSorted().find((member) => schema.fields[member]?.required && !Object.hasOwn(body, member));
  if (missing !== undefined) {
    throw new SchemaValidationError(missing, Code.RequiredMember, `${verb} body must name member "${missing}"`);
  }
}

function validateMember(member: string, value: unknown, schema: BodySchema): SchemaValidationError[] {
  const field = Object.hasOwn(schema.fields, member) ? schema.fields[member] : undefined;
  if (!field) {
    return [new SchemaValidationError(member, Code.PatchFieldNotFound, `Member "${member}" is no field the body writes. Fields: ${Object.keys(schema.fields).toSorted().join(", ")}`)];
  }
  const refusedNull = nullRefusal(member, value, field);
  if (refusedNull) {
    return [refusedNull];
  }
  if (value === null) {
    return [];
  }
  const failures = validateValue(member, value, field, schema.max_relation_values);
  return failures;
}
