// The member rules quarry's schema document publishes: the document it
// records with every member set (quarry/testdata/schema_document.json,
// regenerated with `go test -tags=unit -run
// TestSchemaDocument_MatchesItsGoldenSnapshot -update .` in quarry/) reads
// as a ResourceSchema, each section's typed document members carrying what
// that section's write does with them, and a path required on patch, a
// column's or a relation's, takes no clear.

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { Code } from "../core/codes.js";
import { SchemaValidationError } from "../core/errors.js";
import type { ResourceSchema } from "../schema.js";
import type { BodyFieldSchema, PatchSchema, ValueSchema } from "./types.js";
import { validatePatch } from "./validate.js";

const recorded = JSON.parse(
  readFileSync(new URL("../../../../testdata/schema_document.json", import.meta.url), "utf8"),
) as ResourceSchema;

// member is the member at names below value, failing where there is none.
function member(value: ValueSchema | undefined, ...names: string[]): BodyFieldSchema {
  let at: BodyFieldSchema | undefined;
  for (const name of names) {
    at = value?.members?.[name];
    value = at;
  }
  if (!at) throw new Error(`no member ${names.join("/")}`);
  return at;
}

describe("the recorded schema document's member rules", () => {
  const create = recorded.create?.fields.profile;
  const replace = recorded.replace?.fields.profile;
  const patch = recorded.patch?.paths["/profile"];

  it("states each member's rules on its section's write", () => {
    expect(member(create, "name").required).toBe(true);
    expect(member(create, "status").default).toBe("draft");
    expect(member(replace, "name").required).toBe(true);
    expect(replace?.members?.status).toBeUndefined();
    expect(member(replace, "mode").default).toBe("auto");
    expect(member(create, "mode").enum_values).toEqual(["auto", "manual"]);
    expect(member(create, "tags").max_items).toBe(3);
  });

  it("states what a whole write gives or refuses a struct it leaves out", () => {
    expect(member(create, "home").default).toEqual({ city: "", zip: "00000" });
    expect(member(patch, "home").required).toBe(true);
    expect(member(patch, "home", "city").required).toBe(true);
    expect(member(create, "home", "city").required).toBeUndefined();
    expect(member(create, "home", "zip").default).toBe("00000");
  });

  it("states the members of a list's elements and a map's values", () => {
    expect(member(create?.members?.stops?.element, "zip").default).toBe("00000");
    expect(member(patch?.members?.stops?.element, "city").required).toBe(true);
    expect(member(create?.members?.by_key?.values, "city").max_length).toBe(32);
  });

  it("states a column's default and requirement on their writes", () => {
    expect(recorded.create?.fields.rank?.default).toBe(1);
    expect(recorded.replace?.fields.rank?.default).toBeUndefined();
    expect(recorded.replace?.fields.rank?.required).toBe(true);
  });

  it("offers no clear of a path required on patch", () => {
    const pinned = recorded.patch?.paths["/pinned"];
    expect(pinned?.required).toBe(true);
    expect(pinned?.allowed_ops).not.toContain("remove");
    const schema = recorded.patch;
    if (!schema) throw new Error("no patch section");
    let error: unknown;
    try {
      validatePatch({ pinned: null }, schema);
    } catch (caught) {
      error = caught;
    }
    expect(error).toBeInstanceOf(SchemaValidationError);
    expect(error).toMatchObject({ field: "pinned", code: Code.OpNotAllowed });
    expect(() => {
      validatePatch({ pinned: "p" }, schema);
    }).not.toThrow();
  });

  it("refuses the clear of a relation required on patch, which keeps its remove", () => {
    const schema: PatchSchema = {
      max_operations: 50,
      paths: { "/tags": { data_type: "array", elem: "string", relation: true, nullable: true, required: true, allowed_ops: ["replace", "add", "remove"] } },
    };
    let error: unknown;
    try {
      validatePatch({ tags: null }, schema);
    } catch (caught) {
      error = caught;
    }
    expect(error).toMatchObject({ field: "tags", code: Code.OpNotAllowed });
    expect(() => {
      validatePatch({ tags: [] }, schema);
    }).not.toThrow();
  });
});
