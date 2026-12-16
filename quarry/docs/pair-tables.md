# Pair tables compared by key

[Package overview](../README.md) · [Relations](relations.md)

A relation field is virtual (`db:"-"`): it is not a column but a way to filter rows by what they are related to. `relation:"<table>,<owner column>,<target column>[,<owner key>[,<tenant column>]]"` names the table that holds the pairs. Every relation predicate compiles to a correlated `EXISTS` / `NOT EXISTS`, so a row matches once however many related rows it has.

| Shape | How to declare it | Filter | Include | Patch |
|---|---|---|---|---|
| Many-to-many (products ↔ collections) | `relation:"product_collections,product_id,collection_id"` — the junction | yes | yes | yes: membership rows, rendered by `patch.RenderRelationOp` for your transaction |
| One-to-many (a product's reviews) | `relation:"reviews,product_id,id"` — the child table in the junction's place, its key as the target | by child ID, or child existence | yes: the children's IDs | **never** tag `patch`: membership patches would insert or delete child rows |
| Belongs-to (a product's supplier) | the foreign-key column itself, `SupplierID uuid.UUID db:"supplier_id" quarry:"filter"` | by the parent's ID | — | the column, like any other |

<!-- output of Example_relations -->
```text
{"collections":"0190f3c2-…-000000000001"}
postgres WHERE EXISTS (SELECT 1 FROM "product_collections" WHERE "product_collections"."product_id" = "products"."id" AND "product_collections"."collection_id" = $1) …
{"collections":{"$nin":["0190f3c2-…-000000000001"]}}
postgres WHERE NOT EXISTS (SELECT 1 FROM "product_collections" WHERE "product_collections"."product_id" = "products"."id" AND "product_collections"."collection_id" = ANY($1)) …
{"reviews":{"$null":false}}
postgres WHERE EXISTS (SELECT 1 FROM "reviews" WHERE "reviews"."product_id" = "products"."id") …
{"supplier_id":"0190f3c2-…-0000000000aa"}
postgres WHERE "products"."supplier_id" = $1 …
```

The four filters select the products in a collection, the products not in it, the products with at least one review, and a supplier's products.

`$eq x` means some related row is x, `$ne x` that none is, `$null: true` that there is none. `include=collections` returns each owner's related IDs in the page's `_relations`, distinct and capped per owner in SQL (`filter.BuildIncludeQuery`, default 100). A relation facet counts distinct owners per target.

A tag relation compares related IDs only; filter by a related row's attributes through a declared relation. It costs 8 when the field is tagged `indexed:"true"` and 80 when not, against a default `MaxCost` of 50 (`core.WithMaxCost`); tag it indexed when the pair table is indexed on the owner column, as it should be. Only SQL evaluates it: `filter.Evaluate` refuses a relation predicate (`filter.ErrRelationUnresolvable`).

A junction with a tenant column (`relation:"…,id,tenant_id"`) binds the caller's tenant in every statement and refuses to build without one (`filter.RelationScope.Tenant`, `RenderRelationOpOptions.TenantValue`), or, for rows of several tenants, compares it with the owner row's tenant column (`RelationScope.RowTenant`, as a [governed list](relations.md#governed-lists) does); `RelationScope.Unscoped` is the explicit opt-out for platform tooling. The tenant column may be one of the owner columns, as of an owner keyed within its tenant: `relation:"site_labels,tenant_id+site_id,label,tenant_id+id,tenant_id"`. It is then written once. `Define` refuses a patchable relation whose tenant column holds another part of the owner's key than its tenant column, or is the target column, since a pair would have two values for it; `patch.RenderRelationOp` refuses one unless `RenderRelationOpOptions.Owner` names the owner's tenant column.

## Declare a pair table

The tag grammar is `relation:"table,owner_column,target_column[,primary_key[,tenant_column]]"`. The owner primary key defaults to `id`. Every component must be an identifier. An owner key of several columns joins its columns with `+` in both the owner-column and primary-key parts, paired by position: `relation:"stock_tags,warehouse_id+sku,tag_id,warehouse_id+sku"` correlates `stock_tags.warehouse_id = stock.warehouse_id AND stock_tags.sku = stock.sku`. The field is a virtual slice of target IDs, usually `db:"-"`; its `quarry` capabilities independently allow filtering, including, faceting, and patching. The slice's element types the target column, and the struct's fields holding the primary key's columns type the owner columns, so each primary key column must be a field of the struct (`core.SchemaGenerator.RelationTag`). Any scalar is a key, a decimal, a float or a timestamp as well as a string, UUID or integer, and every statement compares it as a filter compares its type: a pair stored as `"1.50"` belongs to the key `1.5`. A document, array or geometry has no equality to pair by and is refused, naming the column.

A target key of several columns joins them with `+` in the target part, and the slice holds a struct with a field per target column, found by its column as the owner's are, which types it:

```go
type StockRef struct {
	WarehouseID int64  `db:"warehouse_id"`
	SKU         string `db:"sku"`
}

type Tag struct {
	ID    string     `json:"id" db:"id" quarry:"filter,sort"`
	Stock []StockRef `json:"stock" db:"-" relation:"stock_tags,tag_id,warehouse_id+sku" quarry:"filter,include,facet,patch" indexed:"true"`
}
```

One value cannot name such a key, so the field takes only `$null` (and `$exists`): whether the owner has pairs. An include and a facet name each target key by its text (`["1","a"]`, [keys of several columns](relations.md#keys-of-several-columns)), and a membership patch takes each key as an array of a value per column, `{"stock":[[1,"a"],[2,"b"]]}`, each value in its field's wire form (a `json:",string"` field's as a JSON string). The schema document lists each column under the path's `key`. A struct that holds no field for a target column, and an element that is no struct, are refused at schema generation, naming the column; so is an operator other than the NULL tests.

For a virtual relation hidden from the base row JSON, add `relation_name:"tag_ids"` beside `json:"-"` to preserve its external capability name. This avoids deriving `TagIDs` as an unintended snake-case spelling. It only affects the hidden-relation fallback, does not change visible JSON names, and does not grant additional filter/include/facet/patch capabilities. Duplicate external names are rejected during schema generation.

## Load related IDs

1. Validate the requested names with `filter.ParseIncludes(schema, parameter)`.
2. Execute the base page query and collect its owner IDs.
3. For each requested relation, call `filter.BuildIncludeQuery(field, dialect, ownerKeys, options...)`, each owner key a `core.Key` of a value per owner key column. The owner keys are typed as the relation's owner correlation fields (`FieldSchema.RelatedBy`, one per owner key column, which a resource sets; a field without one is an error) and bind on PostgreSQL as an array per owner key column, each read back as the pair table's own column type (`unnest`), and on SQLite as one JSON parameter, so the statement's text is the same for every page and no other column of the pair table is read. Each distinct owner reads its own pairs, to one past the cap: index the pair table on its owner columns and then its target columns, so an owner's read stops at the cap however many pairs it has. A UUID or integer target orders as its column does; a text target orders by code point, so on PostgreSQL its index column takes the code-point collation (`CREATE INDEX widget_tags_widget ON widget_tags (widget_id, tag_id COLLATE pg_c_utf8)`, `"C"` where `quarrypgx` compiles under `C`). Scope it with `WithIncludeRelationScope`: a `Tenant` for tenant-scoped junctions, or a `RowTenant` with `WithIncludeOwner(ownerSchema)` when the owners span tenants.
4. Execute its SQL and read the rows with the query's `Scan`, which groups target IDs by owner and lists the owners whose IDs were cut at the cap in `Truncated`. A relation with a target table names each pair by the key of the row it joins, once an owner however many spellings of a case-insensitive key the pair table holds of it ([target keys compared case-insensitively](relations.md#target-keys-compared-case-insensitively)). An owner is named by its key's text, `core.KeyText`: a one-column key's value, a longer key's compact JSON array of its columns' texts (`["1","a"]`), which the statement writes for the row as Go writes it for the key.
5. Attach the result to `filter.Page[T].Relations`, whose JSON name is `_relations`.

Includes return IDs, not nested child objects. The default cap is 100 distinct targets per owner; change it with `filter.WithMaxIncludePerRelation`. The query reads one more than the cap, so `Scan` knows a cut list from a complete one; put `Truncated` in the page's `Truncated[field]` (`_truncated` on the wire). `Resource.List` does this for you; `Resource.IncludeQueries` gives the statements to an application that runs them itself. The caller owns execution and transaction consistency.

## Update membership

`patch.BuildPatchSQL` separates junction operations into `RelationOps`. For each operation, `patch.RenderRelationOp` produces statements for the selected owner keys (`[]core.Key`, a value per owner key column), owners and values each bound as one parameter; owner keys of several columns bind as one row-value set (`(a, b) IN (…)`). Without a target table there are no target rows to select, so PostgreSQL's insert reads the owners and values back as rows of their key columns alone (`unnest`), a parameter per key column typed as the pair table's column (`COALESCE($n, ARRAY[(NULL::"<pair table>")."<column>"])`) and each key bound as its canonical text, and the tenant as one parameter typed the same way. No other column of the pair table is read or written, so each takes its default, a NOT NULL domain's included. Run owner authorization/selection and every resulting statement in one transaction. Membership `replace` removes targets not in the new set and adds missing ones; `add` and `remove` modify the selected memberships. Every statement reads each table under an alias of its own (`DELETE FROM "<pair table>" AS "pairs__"`, the owner rows as `owner__`, the target rows as `target__`), so no table's name is a name the statement refers to, and a table may be named as any of those aliases.

A create pairs each new row with targets of its own, which an operation's one set of values cannot say: `patch.RenderRelationPairs` writes a `patch.RelationPairs`, every owner with each of its targets, in one `INSERT … ON CONFLICT DO NOTHING` whose pairs bind as one set, under the same options and visibility as an add ([creates](writes.md#creates)).

Bind the trusted tenant with `patch.RenderRelationOpOptions.TenantValue`. An operation's values name a target by its key without the tenant column where the relation says which column that is (`core.RelationSchema.TargetKeyTenant`, which a model sets; [keys that hold the tenant](relations.md#keys-that-hold-the-tenant)): the statement completes each with `TenantValue`, and fails without one, `Unscoped` or not. Serialize conflicting replacements of the same owner (for example by locking the owner row in PostgreSQL) so concurrent replacements do not combine memberships. The package renders SQL; it does not open a transaction or acquire locks.

See [declared relations](relations.md), [query options](queries.md#configuration), [patch compilation](patches.md#sql-compilation), and [integration responsibilities](integrations.md).
