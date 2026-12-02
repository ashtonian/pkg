import type { FilterField, FilterValue, SortableField, SortText } from "./capabilities.js";
import type { FilterExpression, SortField } from "./types.js";

/** A filter expression, or a builder whose {@link FilterBuilder.build} is one. */
export type Filterable<X> = FilterExpression<X> | FilterBuilder<X>;

// An expression as the functions below combine it: its members, whatever
// X describes. FilterExpression<X> is a conditional type, so its members
// are read through this view and the result typed back.
type Members = Record<string, unknown>;

function expression<X>(f: Filterable<X>): Members {
  return f instanceof FilterBuilder ? f.build() : f;
}

function isEmpty(expr: object): boolean {
  return Object.keys(expr).length === 0;
}

// The members of a group of `op` to splice into an enclosing group of the
// same op, or undefined for an expression that is more than that group.
function groupMembers(expr: Members, op: "$and" | "$or"): Members[] | undefined {
  const keys = Object.keys(expr);
  return keys.length === 1 && keys[0] === op ? (expr[op] as Members[]) : undefined;
}

function group<X>(op: "$and" | "$or", exprs: readonly Members[]): FilterExpression<X> {
  const members: Members[] = [];
  for (const expr of exprs) {
    if (isEmpty(expr)) continue;
    members.push(...(groupMembers(expr, op) ?? [expr]));
  }
  if (members.length === 0) return {};
  if (members.length === 1 && members[0]) return members[0] as FilterExpression<X>;
  return { [op]: members } as FilterExpression<X>;
}

/**
 * The rows every expression matches: `{ $and: [a, b] }`. Empty expressions
 * match every row and are dropped, so `and()` is `{}`; nested `$and`s
 * flatten, so a filter built up in a loop stays within the server's nesting
 * depth.
 */
export function and<X>(...exprs: Filterable<X>[]): FilterExpression<X> {
  return group("$and", exprs.map(expression));
}

/**
 * The rows any expression matches: `{ $or: [a, b] }`. An expression that is
 * empty matches every row, and so does the `or` holding it; nested `$or`s
 * flatten. `or()` of nothing would match no row, which the grammar cannot
 * express: it throws a `RangeError`.
 */
export function or<X>(...exprs: Filterable<X>[]): FilterExpression<X> {
  if (exprs.length === 0) {
    throw new RangeError("or() needs at least one filter: a disjunction of nothing matches no row");
  }
  const built = exprs.map(expression);
  if (built.some(isEmpty)) return {};
  return group("$or", built);
}

/**
 * The rows `expr` does not match: `{ $not: expr }`. The empty filter matches
 * every row, so its negation would match none, which the grammar cannot
 * express: it throws a `RangeError`.
 */
export function not<X>(expr: Filterable<X>): FilterExpression<X> {
  const built = expression(expr);
  if (isEmpty(built)) {
    throw new RangeError("not() of the empty filter matches no row");
  }
  return { $not: built } as FilterExpression<X>;
}

// An operator object holds operators only: `{ $gte: 1 }`. Anything else is
// a bare value, implicitly `$eq` (a document value included).
function isOperatorObject(v: unknown): v is Record<string, unknown> {
  if (v === null || typeof v !== "object" || Array.isArray(v)) return false;
  const keys = Object.keys(v);
  return keys.length > 0 && keys.every((k) => k.startsWith("$"));
}

// own sets a member on a plain object as an own data property, so a member
// named __proto__ stays a member rather than the object's prototype.
function own(target: Record<string, unknown>, key: string, value: unknown): void {
  Object.defineProperty(target, key, { value, enumerable: true, writable: true, configurable: true });
}

// snapshot copies the plain data of an operand (objects, arrays, Dates) so
// that neither the caller's later changes nor a change to what build()
// returned reaches the builder. Any other object (a class instance with a
// toJSON, such as a decimal) is held as it is: it is the caller's value.
function snapshot(value: unknown): unknown {
  if (value instanceof Date) return new Date(value.getTime());
  if (Array.isArray(value)) return value.map(snapshot);
  if (typeof value !== "object" || value === null) return value;
  const proto: unknown = Object.getPrototypeOf(value);
  if (proto !== Object.prototype && proto !== null) return value;
  const copy: Record<string, unknown> = {};
  for (const [key, member] of Object.entries(value)) own(copy, key, snapshot(member));
  return copy;
}

/**
 * An immutable conjunction of field conditions: each {@link FilterBuilder.where}
 * returns a new builder. Operands are copied when added and the expression
 * when built, so changing a value after passing it, or the expression
 * build() returned, changes no builder. Combine builders and expressions with {@link and},
 * {@link or} and {@link not}. X is the resource's row type, or the
 * declaration of its capabilities, which types each field's operators.
 */
export class FilterBuilder<X> {
  private readonly conditions: Members;

  /** @internal Use {@link filter}. */
  constructor(conditions: Members = {}) {
    this.conditions = conditions;
  }

  /**
   * Add a condition on a field; a bare value is implicit `$eq`. A second
   * condition on the same field merges its operators into the first
   * (`{ $gte: 1, $lte: 5 }`); an operator the field already has, or a second
   * condition beside a bare value, throws a `RangeError`, so no call drops a
   * condition already added.
   */
  where<K extends FilterField<X>>(field: K, value: FilterValue<X, K>): FilterBuilder<X> {
    const next: Members = { ...this.conditions };
    const added = snapshot(value);
    if (!Object.hasOwn(next, field)) {
      own(next, field, added);
      return new FilterBuilder<X>(next);
    }
    const current = next[field];
    if (!isOperatorObject(current) || !isOperatorObject(added)) {
      throw new RangeError(`field "${field}" already has a condition that a bare value cannot share; combine them with and()`);
    }
    for (const op of Object.keys(added)) {
      if (Object.hasOwn(current, op)) {
        throw new RangeError(`field "${field}" already has ${op}; combine the conditions with and() or or()`);
      }
    }
    own(next, field, { ...current, ...added });
    return new FilterBuilder<X>(next);
  }

  /** The filter expression, each field's conditions conjoined: a copy the caller may change. */
  build(): FilterExpression<X> {
    return snapshot(this.conditions) as FilterExpression<X>;
  }
}

/** Start a new type-safe filter builder for X, a row type or a capabilities declaration. */
export function filter<X>(): FilterBuilder<X> {
  return new FilterBuilder<X>();
}

/** Fluent sort builder: X's sortable fields when X declares its capabilities, any member of the row type X otherwise. */
export class SortBuilder<X> {
  private fields: SortField<X>[] = [];

  asc(field: SortableField<X>): this {
    this.fields.push({ field, order: "asc" });
    return this;
  }

  desc(field: SortableField<X>): this {
    this.fields.push({ field, order: "desc" });
    return this;
  }

  build(): SortField<X>[] {
    return [...this.fields];
  }

  /** The sort's text, `"-price,name"`, which a list of X takes as its sort. */
  toString(): SortText<X> {
    return this.fields
      .map((s) => (s.order === "desc" ? `-${s.field}` : s.field))
      .join(",") as SortText<X>;
  }
}

/** Start a new type-safe sort builder for X, a row type or a capabilities declaration. */
export function sort<X>(): SortBuilder<X> {
  return new SortBuilder<X>();
}
