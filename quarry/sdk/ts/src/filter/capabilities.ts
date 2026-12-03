// What a resource's fields can do, declared as types the way a generated
// SDK emits them from the server's schema document, and the filter, sort,
// include, facet, mask and expand types, and the create and replace bodies,
// derived from a declaration. A resource described by its row type instead
// is untyped: any member of the row, any operator, any part of the row
// created.

import type { FilterOperator, FilterOperators } from "./types.js";

declare const capabilitiesBrand: unique symbol;
declare const sortTextBrand: unique symbol;

/**
 * One filterable field, as its schema document entry describes it: `V`, the
 * value its operands take (its row member's type, or a declared JSON path's);
 * `Op`, the operators the server takes on it (the entry's `operators`); and
 * `N`, what `$some` / `$none` / `$every` / `$is` / `$is_not` filter, for a field that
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
 * One member a create or a replace body writes, as its section's `fields`
 * entry describes it: `V`, the value the body gives it (`null` among its
 * values when the entry is `nullable`; a relation's, the related keys), and
 * `R`, whether the body must name it (the entry's `required`).
 */
export interface WriteCapability<V, R extends boolean = false> {
  readonly value: V;
  readonly required: R;
}

/** The members a body writes by name, a type literal: a section's `fields`. */
export interface WriteCapabilities {
  readonly [name: string]: WriteCapability<unknown, boolean>;
}

/**
 * What a create body takes, as the schema document's `create` section
 * states it: `fields`, the members it writes; `refused`, a union of the
 * members a response carries that it may not name (E2091), `never` for
 * none.
 */
export interface BodyCapabilities {
  readonly fields: WriteCapabilities;
  readonly refused: string;
}

/**
 * What a replace body takes, as the schema document's `replace` section
 * states it: those of {@link BodyCapabilities}, and `held`, a union of the
 * members it compares with the stored value rather than writes (E2092 for
 * another value), `never` for none. A held member is typed as the row type
 * carries it.
 */
export interface ReplaceCapabilities extends BodyCapabilities {
  readonly held: string;
}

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
 *   create: {
 *     fields: {
 *       id: WriteCapability<string, true>;
 *       name: WriteCapability<string, true>;
 *       category: WriteCapability<"books" | "games">;
 *       reviews: WriteCapability<string[]>;
 *     };
 *     refused: "version";
 *   };
 *   replace: {
 *     fields: { name: WriteCapability<string, true>; category: WriteCapability<"books" | "games", true> };
 *     refused: never;
 *     held: "id" | "version";
 *   };
 * }
 * ```
 *
 * `filter` is a type literal of {@link FieldCapability} by field name (the
 * document's `filter.fields` and their `operators`); `sort`, `include`,
 * `facet`, `mask` and `expand` are unions of the sortable, includable,
 * facetable, maskable and expandable names (`sort.fields`, the `includable`
 * and `facetable` fields, `mask.fields`, the expandable relations), `never`
 * for none. `create` and `replace` are the document's sections of the same
 * names ({@link BodyCapabilities}, {@link ReplaceCapabilities}), from which
 * {@link CreateInput} and {@link ReplaceInput} type the bodies. A member a
 * declaration leaves out keeps this interface's `string`, which takes any
 * name, or for `create` and `replace` the row type's members, so a
 * declaration states every member. Pass the declaration where the row type
 * goes (`filter<Products>()`, `ListOptions<Products>`), or as the third
 * type parameter of `client.resource`, and only what it declares compiles.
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
  readonly create: BodyCapabilities;
  readonly replace: ReplaceCapabilities;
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

type NestedOperator = "$some" | "$none" | "$every" | "$is" | "$is_not";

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

// Whether a section declares its fields rather than keep the base
// interface's index signature, which a declaration leaving it out has.
type DeclaresFields<B extends BodyCapabilities> = string extends keyof B["fields"] ? false : true;

// The members of F a body must name.
type RequiredMember<F extends WriteCapabilities> = { [M in keyof F]: F[M]["required"] extends true ? M : never }[keyof F];

// A union of names a section lists: none when the declaration left it as
// the base interface's string.
type Listed<N extends string> = string extends N ? never : N;

// Each member F writes: one the body must name as its value, any other
// optional, left out to take its default or NULL.
type WrittenMembers<F extends WriteCapabilities> = { [M in RequiredMember<F>]: F[M]["value"] } & {
  [M in Exclude<keyof F, RequiredMember<F>>]?: F[M]["value"];
};

// The members N names, which a body may not name at all.
type RefusedMembers<N extends string> = { [M in Listed<N>]?: never };

// The members N names as T carries them, which a body may leave out.
type HeldMembers<N extends string, T> = { [M in Listed<N>]?: M extends keyof T ? T[M] : unknown };

/**
 * A create body of X, rows of type T: for a declared X stating its
 * `create` section, each member it requires as its value, each other it
 * writes optional, left out to take its default or NULL, and none it
 * refuses; otherwise `Partial<T>`.
 */
export type CreateInput<X, T> =
  Declared<X> extends true
    ? DeclaresFields<Caps<X>["create"]> extends true
      ? WrittenMembers<Caps<X>["create"]["fields"]> & RefusedMembers<Caps<X>["create"]["refused"]>
      : Partial<T>
    : Partial<T>;

/**
 * A replace body of X, rows of type T: for a declared X stating its
 * `replace` section, each member it requires as its value, each other it
 * writes optional, left out to be reset to its default or NULL, each it
 * holds optional as T carries it, and none it refuses, so the row a get
 * read is a replace body when its members agree with the declaration;
 * otherwise T.
 */
export type ReplaceInput<X, T> =
  Declared<X> extends true
    ? DeclaresFields<Caps<X>["replace"]> extends true
      ? WrittenMembers<Caps<X>["replace"]["fields"]> & HeldMembers<Caps<X>["replace"]["held"], T> & RefusedMembers<Caps<X>["replace"]["refused"]>
      : T
    : T;
