import type { FieldType } from "../core/types.js";
import type { Wire } from "../core/wire.js";

/** Patch operation type (mirrors Go patch.PatchOp). */
export type PatchOp = "add" | "remove" | "replace" | "move" | "copy" | "test" | "array_append";

/** Patch schema describing patchable paths. */
export interface PatchSchema {
  paths: Record<string, PatchPathSchema>;
  max_operations: number;
  /** The most keys one operation on a relation path names, repeats
   *  counted once (E2119); 0 or absent is unlimited. */
  max_relation_values?: number;
}

/**
 * A single patchable path (mirrors Go client.PatchPathSchema): the
 * operations it takes and what its value must be. Its `members` are those
 * a patch holds to their rules where it writes an object whole: a merge
 * into a column that holds no document, and a JSON Patch `add` or
 * `replace` of an object or an element.
 */
export interface PatchPathSchema extends ValueSchema {
  allowed_ops: PatchOp[];
  /**
   * A field required on patch: a patch can neither remove it nor set it to
   * null, so a column's `allowed_ops` holds no `remove`, and a merge's
   * null, a `replace` or `add` of null and a `move` from it are refused
   * (E2064). A relation's `remove` names memberships to end, which a patch
   * may. A patch need not name it.
   */
  required?: boolean;
}

/**
 * A create or a replace body (mirrors Go client.BodySchema): the
 * members it writes, and those it does not take.
 * A member it names that is neither, and no member a replace holds
 * ({@link ReplaceBodySchema.held}), is no field of the resource (E2076).
 */
export interface BodySchema {
  /** The members the body writes, by JSON name. */
  fields: Record<string, BodyFieldSchema>;
  /**
   * The members the body may not name, sorted: E2091, judged before any
   * member's value. A create refuses each a response carries that it does
   * not write (a server, read-only or computed field, the tenant, a
   * lifecycle column, a key it does not take); a replace, each the
   * resource stores no column of, a field the service fills. Either
   * refuses a field whose operations allow no replace that the replace
   * does not hold.
   */
  refused?: string[];
  /** The most keys one relation member names, repeats counted once (E2119); 0 is unlimited. */
  max_relation_values: number;
}

/** A replace body (mirrors Go client.ReplaceSchema): a body's members, and those it holds rather than writes. */
export interface ReplaceBodySchema extends BodySchema {
  /**
   * The members a response carries from a column that a replace does not
   * write, sorted: the key, the tenant, a lifecycle column, a create,
   * server or read-only field, one whose operations allow no replace. A
   * body may leave each out or carry its stored value, which the replace
   * compares under the row's lock (E2092 otherwise).
   */
  held?: string[];
}

/**
 * A member of a create or a replace body, or of a typed document a write
 * sets whole ({@link ValueSchema.members}) (mirrors Go
 * client.BodyFieldSchema).
 */
export interface BodyFieldSchema extends ValueSchema {
  /**
   * The write must give the member a value. A body must name it (E2090):
   * a field required on the section's write; in a create body a key the
   * client names; in a replace body a member a response carries that
   * declares no default on replace and whose field holds no NULL or allows
   * no `remove`, which the replace could not reset to NULL. A whole write
   * of the object that holds a document member refuses to leave it out, or
   * to take a null its type holds none of (E2077, at the member's path).
   */
  required?: boolean;
  /**
   * The value an absent member takes on the section's write, as its type
   * writes it. Absent when the member has none, or when the server
   * computes its default per row.
   */
  default?: unknown;
}

/** What a value of a patch path or a body member must be (mirrors Go client.ValueSchema). */
export interface ValueSchema {
  data_type: FieldType;
  /**
   * "string" for a path whose value is a JSON string holding a bool,
   * integer or float ("42"), as the field reads in responses
   * (json:",string"); absent, values take the data type's own JSON form.
   */
  wire?: Wire;
  /** The path accepts null (remove, or clear). */
  nullable?: boolean;
  /** The path's allowlist. */
  enum_values?: string[];
  /**
   * The fewest and most characters (Unicode code points) of a string path,
   * or of each element of an array path.
   */
  min_length?: number;
  max_length?: number;
  /**
   * The inclusive bounds of a number path, or of each element of an array
   * path, as exact decimal text.
   */
  minimum?: string;
  maximum?: string;
  /**
   * The fewest and most elements of a list path: an array path, or a
   * document path that holds a list, such as a column of structs.
   */
  min_items?: number;
  max_items?: number;
  /** An array path's element type. */
  elem?: FieldType;
  /** The Go numeric kind of a number path, or of an array path's elements. */
  number_kind?: string;
  /** A relation's membership path: its value is a list of target keys. */
  relation?: boolean;
  /**
   * The target key's columns, in key order, of a membership path whose
   * target key has several: each key is an array of a value per column.
   * A one-column key's type is `elem`'s.
   */
  key?: RelationKeyColumn[];
  /**
   * A typed document's members that a whole write of the section holds to
   * a rule, by JSON name: a default or a requirement on the section's
   * write, a constraint (`enum_values` and the bounds), or members below it
   * that hold one. A member that holds none is not listed.
   */
  members?: Record<string, BodyFieldSchema>;
  /** Each element's schema of a list whose elements hold members with rules. */
  element?: ValueSchema;
  /** Each value's schema of a map whose values hold members with rules. */
  values?: ValueSchema;
}

/** A target key column of a membership path (mirrors Go client.RelationKeySchema). */
export interface RelationKeyColumn {
  data_type: FieldType;
  /** "string" for an integer column whose value is a JSON string holding it (json:",string"). */
  wire?: Wire;
  number_kind?: string;
}

/**
 * JSON Merge Patch (RFC 7396) input for a row of type T: any subset of its
 * fields, each a {@link MergeValue} of the field's type, so a JSON document
 * field takes the members to change and its others keep their stored
 * values. A field set to null removes it; the server takes that on a field
 * its schema marks `nullable`, which `validateBeforeSend` checks.
 */
export type PatchInput<T> = {
  [K in keyof T]?: MergeValue<T[K]> | null;
};

/**
 * A merge patch of a JSON object of type T: any subset of its members, each
 * a {@link MergeValue} of the member's type. null removes a member T may
 * lack: one it declares optional (`label?: string`) or names by an index
 * signature (a map's entry). A member T always carries takes no null, since
 * the server's type would write it back and so refuses its removal (E2077).
 * A merge into an optional member or a map entry the stored document lacks
 * must carry every member its type requires, which only the server can
 * judge.
 */
export type MergeDocument<T> = {
  [K in keyof T]?: MayLack<T, K> extends true
    ? MergeValue<T[K]> | null
    : MergeValue<Exclude<T[K], null>>;
};

// A member T may lack: a key of an index signature, or one T declares optional.
type MayLack<T, K extends keyof T> =
  string extends K ? true
    : number extends K ? true
      : Pick<T, K> extends Required<Pick<T, K>> ? false : true;

/**
 * A merge patch's value for a member of type T. A JSON object merges into
 * the stored one, as a {@link MergeDocument}. An array replaces the stored
 * array whole, so it keeps its full element type. Any other value replaces
 * the stored one as itself, as does an object JSON.stringify writes through
 * its `toJSON`, such as a Date.
 */
export type MergeValue<T> =
  T extends readonly unknown[] ? T
    : T extends { toJSON(): unknown } ? T
      : T extends object ? MergeDocument<T>
        : T;

/** Result of a patch, a replace or a restore, as quarry's routes answer it (Go `client.PatchAnswer`). */
export interface PatchResult<T> {
  updated: T[];
  failed?: BatchItemError[];
  /** The answer's ETag field, which the body does not carry: the row's
   *  state after a write of one row, from routes that tag rows. A batch's
   *  answer sends none. */
  etag?: string;
}

/** One key of a batch write that matched no row: the key's text as the
 *  request named it, and its code and message (E2101 from quarry's routes,
 *  a key the scope reaches no row with). */
export interface BatchItemError {
  id: string;
  code: string;
  error: string;
}
