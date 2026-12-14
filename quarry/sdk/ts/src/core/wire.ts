import type { FieldType } from "./types.js";

/**
 * A field's wire form, from its schema's `wire`: "string" for a bool,
 * integer or float field the server declares json:",string", whose values
 * travel as JSON strings holding their JSON text ("9007199254740993"), as
 * the field reads in responses.
 */
export type Wire = "string";

// The JSON number grammar (RFC 8259 §6), whole: no sign but "-", no spaces.
const JSON_NUMBER = /^-?(0|[1-9][0-9]*)(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?$/;

/**
 * The value a string-wire operand holds, as Go core.FromWire reads it: the
 * JSON number text for an int (kept as text, so a 64-bit integer stays
 * exact), the number for a float, true or false for a bool. A bool also
 * takes a bare boolean, which the server decodes to the same value; a bare
 * number, which reaches the server as a JSON number, is undefined, as is
 * text that is no such literal.
 */
export function fromWire(type: FieldType, value: unknown): string | number | boolean | undefined {
  if (type === "bool" && typeof value === "boolean") return value;
  if (typeof value !== "string") return undefined;
  switch (type) {
    case "int":
      return JSON_NUMBER.test(value) ? value : undefined;
    case "float":
      return JSON_NUMBER.test(value) ? Number(value) : undefined;
    case "bool":
      if (value === "true") return true;
      if (value === "false") return false;
      return undefined;
    default:
      return undefined;
  }
}

// Go's unicode.IsSpace, every one of whose characters is in the BMP. It is
// String.prototype.trim's set less U+FEFF, plus U+0085 (NEL).
function isGoSpace(c: number): boolean {
  return (c >= 0x09 && c <= 0x0d) || c === 0x20 || c === 0x85 || c === 0xa0 || c === 0x1680 ||
    (c >= 0x2000 && c <= 0x200a) || c === 0x2028 || c === 0x2029 || c === 0x202f || c === 0x205f || c === 0x3000;
}

/** names as either transport carries them: the query's value, the
 *  elements joined by commas, split at its commas as the server splits it,
 *  so a list's POST body names what its query names and the transport
 *  never changes the request (Go client wireNames). Names that join to
 *  nothing are none: neither transport sends them. */
export function wireNames(names: readonly string[]): string[] {
  const joined = names.join(",");
  if (joined === "") return [];
  return joined.split(",");
}

/** text trimmed as the server's Go strings.TrimSpace trims a name or a
 *  search: of the characters unicode.IsSpace reports. */
export function trimSpace(text: string): string {
  let start = 0;
  let end = text.length;
  while (start < end && isGoSpace(text.charCodeAt(start))) start++;
  while (end > start && isGoSpace(text.charCodeAt(end - 1))) end--;
  return text.slice(start, end);
}
