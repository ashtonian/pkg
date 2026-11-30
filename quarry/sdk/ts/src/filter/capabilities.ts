// What a resource's fields can do, declared as types the way a generated
// SDK emits them from the server's schema document, and the filter, sort,
// include, facet, mask and expand types derived from a declaration. A
// resource described by its row type instead is untyped: any member of the
// row, any operator.

import type { FilterOperator, FilterOperators } from "./types.js";

declare const capabilitiesBrand: unique symbol;
declare const sortTextBrand: unique symbol;

/**
 * One filterable field, as its schema document entry describes it: `V`, the
 * value its operands take (its row member's type, or a declared JSON path's);
 * `Op`, the operators the server takes on it (the entry's `operators`); and
 * `N`, what `$some` / `$none` / `$is` / `$is_not` filter, for a field that
 * has them: a relation's target, as its {@link ResourceCapabilities}, or
 * an array of documents' element paths, as {@link FieldCapabilities}.
 * Without `N` those operators take what they take on a row type's member.
 */
export interface FieldCapability<V, Op extends FilterOperator, N extends NestedCapability = never> {
  readonly value: V;
  readonly ops: Op;
  readonly nested: N;
}

/** Filterable fields by name, a type literal: the schema document's `filter.fields`. */
export interface FieldCapabilities {
  readonly [name: string]: FieldCapability<unknown, FilterOperator, NestedCapability>;
}

/** What a field's nested operators filter: a relation target or element paths. */
export type NestedCapability = ResourceCapabilities | FieldCapabilities;

/**
 * A resource's capabilities, which a generated SDK declares per resource
 * from its schema document by extending this interface:
 *
 * ```ts
 * interface Products extends ResourceCapabilities {
 *   filter: {
 *     name: FieldCapability<string, "eq" | "ne" | "like" | "in">;
 *     category: FieldCapability<"books" | "games", "eq" | "in">;
 *     reviews: FieldCapability<string, "eq" | "in" | "some" | "none", Reviews>;
 *   };
 *   sort: "name" | "price";
 *   include: "reviews";
 *   facet: "category";
 *   mask: "id" | "name" | "price" | "category";
 *   expand: "reviews";
 * }
 * ```
 *
 * `filter` is a type literal of {@link FieldCapability} by field name (the
 * document's `filter.fields` and their `operators`); `sort`, `include`,
 * `facet`, `mask` and `expand` are unions of the sortable, includable,
 * facetable, maskable and expandable names (`sort.fields`, the `includable`
 * and `facetable` fields, `mask.fields`, the expandable relations), `never`
 * for none. A member a declaration leaves out keeps this interface's
 * `string`, which takes any name, so a declaration states every member.
 * Pass the declaration where the row type goes (`filter<Products>()`,
 * `ListOptions<Products>`), or as the third type parameter of
 * `client.resource`, and only what it declares compiles.
 */
export interface ResourceCapabilities {
  /** Tells a declaration from a row type; never present at run time. */
  readonly [capabilitiesBrand]: true;
  readonly filter: FieldCapabilities;
  readonly sort: string;
  readonly include: string;
  readonly facet: string;
  readonly mask: string;
  readonly expand: string;
}

// Whether X declares capabilities rather than being a row type. The test is
// not distributive, so a union row type stays one row type; any is a row
// type, which takes any member and operator.
type Declared<X> = 0 extends 1 & X ? false : [X] extends [ResourceCapabilities] ? true : false;

// X as a declaration, for indexing where Declared<X> holds.
type Caps<X> = X extends ResourceCapabilities ? X : never;

// The fields a nested operator filters.
type NestedFields<N> = N extends ResourceCapabilities ? N["filter"] : N extends FieldCapabilities ? N : never;

// A bare document holds no `$` member: the server reads an object holding an
// operator, or only `$` members, as an operator object, not the document
// equality it is written as. `$eq` compares a document whatever it holds.
// The operators are named as well as matched by the pattern: a member the
// bare form has as never and the operator object has as its operand is a
// discriminant, so an object literal holding an operator is checked as an
// operator object alone, and a document member beside it is an excess
// property.
type NoOperators = { readonly [O in `$${FilterOperator}`]?: never } & { readonly [op: `$${string}`]: never };

type BareValue<V> = V extends readonly unknown[] ? V : V extends object ? V & NoOperators : V;

type NestedOperator = "$some" | "$none" | "$is" | "$is_not";

// The operand an operator takes on a row type's member, which an operator
// object holds when given: never undefined.
type Operand<V, O extends keyof FilterOperators<V>> = Required<FilterOperators<V>>[O];

// A nested operator's operand: a filter of the nested capabilities, or what
// the operator takes on a row type's member without them.
type NestedOperand<V, N, O extends NestedOperator> = [N] extends [never] ? Operand<V, O> : CapabilityFilter<NestedFields<N>>;

// The operator object a field takes: its declared operators, each with the
// operand it takes on a row type's member, the nested ones excepted.
type OperatorObject<V, Op extends FilterOperator, N> = {
  [O in `$${Op}`]?: O extends NestedOperator ? NestedOperand<V, N, O> : O extends keyof FilterOperators<V> ? Operand<V, O> : never;
};

/** What a declared field takes in a filter: a bare value when it takes `eq`, or an operator object of its operators. */
export type FieldCondition<F extends FieldCapability<unknown, FilterOperator, NestedCapability>> = [F["ops"]] extends [never]
  ? never
  : ("eq" extends F["ops"] ? BareValue<F["value"]> : never) | OperatorObject<F["value"], F["ops"], F["nested"]>;

/** A filter over the fields `F` declares, combined by `$and`, `$or` and `$not`. */
export type CapabilityFilter<F extends FieldCapabilities> = {
  [K in keyof F & string]?: FieldCondition<F[K]>;
} & {
  $and?: CapabilityFilter<F>[];
  $or?: CapabilityFilter<F>[];
  $not?: CapabilityFilter<F>;
};

/** A filter over a row type's members, any operator on any member: the untyped form. */
export type RowFilter<T> = {
  [K in keyof T & string]?: T[K] | FilterOperators<T[K]>;
} & {
  $and?: RowFilter<T>[];
  $or?: RowFilter<T>[];
  $not?: RowFilter<T>;
};

/**
 * A filter expression for X: when X declares {@link ResourceCapabilities},
 * its declared fields with their operators; when X is a row type, any member
 * with any operator.
 */
export type FilterExpression<X> = Declared<X> extends true ? CapabilityFilter<Caps<X>["filter"]> : RowFilter<X>;

/** The names a filter of X may name. */
export type FilterField<X> = Declared<X> extends true ? keyof Caps<X>["filter"] & string : keyof X & string;

/** What the field K of X takes in a filter. */
export type FilterValue<X, K extends string> =
  Declared<X> extends true
    ? K extends keyof Caps<X>["filter"] ? FieldCondition<Caps<X>["filter"][K]> : never
    : K extends keyof X ? X[K] | FilterOperators<X[K]> : never;

/** The names X sorts by. */
export type SortableField<X> = Declared<X> extends true ? Caps<X>["sort"] : keyof X & string;

/**
 * The text of a `sort<X>()` builder for a declared X: a comma list of its
 * sortable terms, which a list of X takes as its sort string. Any text for a
 * row type.
 */
export type SortText<X> = Declared<X> extends true ? string & { readonly [sortTextBrand]: X } : string;

/**
 * A sort string of X. For a declared X it is one term, `name` or `-name`, or
 * a `sort<X>()` builder's text, since a comma list written by hand has no
 * type that checks its terms: write one as sort fields, or with
 * `sort<X>()`. Any text for a row type.
 */
export type SortString<X> = Declared<X> extends true ? Caps<X>["sort"] | `-${Caps<X>["sort"]}` | SortText<X> : string;

/** The relations a list of X may include: any name for a row type. */
export type IncludableField<X> = Declared<X> extends true ? Caps<X>["include"] : string;

/** The fields `facets()` counts for X: a row type's members when X is one. */
export type FacetableField<X> = Declared<X> extends true ? Caps<X>["facet"] : keyof X & string;

/** The facets a list of X may ask for: any name for a row type. */
export type ListFacetField<X> = Declared<X> extends true ? Caps<X>["facet"] : string;

/** The names a list of X's field mask may hold: any name for a row type. */
export type MaskField<X> = Declared<X> extends true ? Caps<X>["mask"] : string;

/** The relations a list of X may expand (`expand`): any name for a row type. */
export type ExpandableField<X> = Declared<X> extends true ? Caps<X>["expand"] : string;

// The names a mask of rows of the relation target N may hold: its declared
// mask, any name for a relation declared without its target.
type TargetMask<N> = [N] extends [never] ? string : N extends ResourceCapabilities ? N["mask"] : string;

// The target X's filter declares for relation R.
type RelationTarget<X, R> = R extends keyof Caps<X>["filter"] ? Caps<X>["filter"][R]["nested"] : never;

/**
 * The field mask of each expanded relation's rows (`fields[rel]`), by
 * relation: for a declared X its expandable relations, each mask holding
 * the names its target's declaration masks; for a row type any relation
 * and any name.
 */
export type ExpandFields<X> = Declared<X> extends true
  ? { readonly [R in Caps<X>["expand"]]?: readonly TargetMask<RelationTarget<X, R>>[] }
  : Readonly<Record<string, readonly string[]>>;
