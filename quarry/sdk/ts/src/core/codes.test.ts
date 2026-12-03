import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { Code } from "./codes.js";

// The server's code catalog, which Go's quarry/client holds its constants to
// as well.
const catalog = JSON.parse(readFileSync(new URL("../../../../testdata/error_codes.json", import.meta.url), "utf8")) as { code: string }[];

describe("Code", () => {
  it("names every code the server's catalog holds, and no other", () => {
    const named = Object.values(Code).toSorted();
    const served = catalog.map((entry) => entry.code).toSorted();
    expect(named).toEqual(served);
  });

  it("names each code once", () => {
    const named = Object.values(Code);
    expect(new Set(named).size).toBe(named.length);
  });
});
