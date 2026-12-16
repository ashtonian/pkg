# Relations

[Package overview](../README.md)

A relation lets a request filter rows by the rows they are related to. Declare it in a model (`quarry.NewModel`) over definitions: `quarry.Related` names the owner's definition, the relation's name and a has-many, a belongs-to or a many-to-many to another definition, and requests filter by the related rows with the target's own filter. A `relation:"…"` struct tag declares a [pair table](pair-tables.md) instead: membership compared by the target's key alone, for a target the application declares no definition of or a request that only matches related keys. Every relation predicate compiles to one correlated `EXISTS` / `NOT EXISTS`, so a row matches once however many related rows it has.

## Declare relations

A model declares relations over definitions, with no provider, in the one place that names both sides: a package of the application that knows both, or `main`. Two packages whose resources relate therefore import neither each other. `Model.Bind` binds every member on a provider and returns resources that are complete: nothing changes them afterwards. A definition with no relations binds alone (`Definition.Bind`).

```go
// Each resource's package declares its definition, with no provider.
devices := quarry.MustDefine[Device]("devices", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
commands := quarry.MustDefine[Command]("commands", quarry.TenantColumn("tenant_id"), quarry.DeletedColumn("deleted_at"))
types := quarry.MustDefine[DeviceType]("device_types", quarry.TenantColumn("tenant_id"))
tags := quarry.MustDefine[Tag]("tags", quarry.TenantColumn("tenant_id"))

// The model relates them.
model := quarry.MustModel(
	quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Indexed())), // commands.device_id = devices.id
	quarry.Related(devices, "type", quarry.BelongsTo(types, "type_id", quarry.PolicyScoped())),   // device_types.id = devices.type_id
	quarry.Related(devices, "tags", quarry.ManyToMany(tags, quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"}, quarry.Indexed())),
	quarry.Related(commands, "device", quarry.BelongsTo(devices, "device_id")),
)

// main binds every member on the provider.
bound, err := model.Bind(provider)
if err != nil {
	return err
}
deviceResource := quarry.Of(bound, devices) // *quarry.Resource[Device], its relations declared
```

The two stages check what each can:

- **`NewModel`** runs every check of a relation that needs no provider: the names, the columns and their types on both sides, the options against the relation's kind, the read sets, and the tenant columns each resource then reaches ([Tenant key](#tenant-key)). It returns the first error; `MustModel` panics with it.
- **`Model.Bind`** runs, for each member, what `Definition.Bind` runs, with the relation fields present: a key or facet the provider's dialect cannot compare, a computed column the dialect refuses, and a capability the provider lacks (`ErrUnsupported`). It gives every member the `BindOption`s among its options, such as `WithClock`, and gives one member those `For(def, opts...)` names, such as the key generator only that member declares (`WithKeyGenerator`). It refuses a member's options as `Definition.Bind` does, naming the member, and refuses `For` naming a definition the model does not hold.

`Model.Schema(def)` is a member's schema document as its bound resource serves it, relation fields and revision included, with no provider: what a generator or a document builder reads. `Model.FilterSchema(def)` is a copy of the member's filter schema, relation fields included, with no provider (`Definition.FilterSchema()` is a definition's own, without them): the fields a request names, for a check that must run before any database is opened, such as one of the fields an authorization policy names. `Model.Definitions` lists the members, in the order the relations first name them. `quarry.Of(bound, def)` is a member's `*Resource[T]`, and panics for a definition the model does not hold. `RegisterResources` registers every resource of a bound model with a schema registry, all or none. A definition can belong to several models, each with relations of its own, as a test that binds a subset of an application's resources does; each model's resources have that model's relations only, and the definition has none. A model is immutable and safe for concurrent use.

| Declaration | Relates | Correlation |
|---|---|---|
| `HasMany(target, fk)` | an owner to the target rows whose `fk` holds its key; `fk` is a column, or a `[]string` of one per key column ([but the tenant's](#keys-that-hold-the-tenant)) | `target.fk = owner.<key>`, column by column; `References(cols...)` names other owner columns |
| `BelongsTo(target, fk)` | an owner to the target row its `fk` names; `fk` is a column, or a `[]string` of one per target key column ([but the tenant's](#keys-that-hold-the-tenant)) | `target.<key> = owner.fk`, column by column; `References(cols...)` names other target columns |
| `ManyToMany(target, junction)` | owners and targets through a pair table, a `Junction` (`Through(table, source, target)` builds one without a tenant column, each side a column or a `[]string`) | `junction.Source = owner.<key>`, `target.<key> = junction.Target`, column by column |

`NewModel` checks every column against both definitions' types. The columns a relation correlates on, the owner's (its key or `References` columns) and the target's (its key and, for a has-many or belongs-to, the foreign key or `References` columns), are keys of any scalar type, each compared as a filter compares its type ([keys](schema-configuration.md#keys)): a decimal by value, so a foreign key stored as `1.50` joins the key `1.5`, a timestamp at its instant. A document, array or geometry column has no equality to join by and is refused, naming the column. A has-many's or belongs-to's paired columns are of one type, a string and a UUID alike, so the join compares them as that type. A relation's name must be a name no server policy already resolves on the owner: a request field, a system field, or any [policy field](queries.md#policy-fields), the owner's columns among them. Otherwise the relation would change what a policy on that name constrains. A relation may lead back to its own table (an asset's parent); the query aliases it so it does not shadow the owner.

| Option | Effect |
|---|---|
| `Indexed()` | An index leads with the correlation columns (the foreign key, or the pair table's owner columns): the relation costs 8 instead of 80 against `MaxCost` (default 50). A belongs-to correlates on the target's key and is always indexed. |
| `PolicyScoped()` | The related rows are those the server's policy for the target table admits (`Scope.Related[<table>]`), not the request's tenant: rows another tenant shares, such as platform device types. A list using the relation without that policy fails with `filter.ErrRelatedPolicyRequired`. |
| `References(columns...)` | The columns a foreign key holds when they are not the referenced resource's key, paired with the foreign key's columns by position. An includable, facetable or expandable has-many correlates on the owner's key, and an expandable belongs-to on the target's key, so neither takes `References` |
| `Includable()` | A list may include the related rows' keys (`include=<name>`): a has-many's children, a many-to-many's targets, as visible to the request ([include related keys](#include-related-keys)). A belongs-to's key is the owner's own foreign-key column |
| `Expandable()` | A list may return the related rows beside its own (`expand=<name>`), each under its own field mask (`fields[<name>]`): a has-many's children, a belongs-to's parent, a many-to-many's targets, as visible to the request ([expand related rows](#expand-related-rows)) |
| `ExpandLimit(n)` | The most rows of the relation an expansion carries per owner (`quarry.DefaultExpandLimit`, 20); only beside `Expandable()` |
| `Facetable()` | A list may count its rows per related key (`facets=<name>`): distinct owners per visible child or target ([facet by related keys](#facet-by-related-keys)). A belongs-to facets through its foreign-key column |
| `Writable()` | A patch may change a many-to-many's membership with target keys ([change membership](#change-membership)). A pair is written as its key columns and tenant alone: any other column of the pair table takes its default. The `Junction`'s `Tenant` may be one of its `Source` columns, the one that holds the owner's tenant column, and is then written once; `NewModel` refuses a column named for two parts of a pair that may differ. A hard delete of an owner removes its pairs ([deletes](writes.md#pairs-and-the-rows-that-reference-a-row)) |
| `OnDelete(rule)` | What a hard delete of a has-many's owner does to the related rows: `quarry.Restrict` (the default) refuses the delete, `quarry.Cascade` deletes them, `quarry.SetNull` sets their foreign key to NULL, but their tenant column, `quarry.Orphan` leaves them. A has-many's alone. The catalog check holds the rule, the default included, to the related table's foreign key, so a has-many over a table with no foreign key to the owner declares `OnDelete(quarry.Orphan)` ([deletes](writes.md#pairs-and-the-rows-that-reference-a-row)) |
| `Unenforced()` | A belongs-to the schema holds no foreign key of: every provider writes a row naming no target row, and deletes a target row others name. Without it, every provider holds the row named to exist, in the writer's tenant, and the catalog check needs the foreign key; with it, the catalog check refuses one. A belongs-to's alone; a has-many over the same columns agrees by declaring `OnDelete(quarry.Orphan)` ([references](writes.md#references)) |
| `Describe(label, description)` | The label and description schema discovery serves for the relation field, as the `label` and `description` tags do for a column |

Related rows are live rows only (the target's `DeletedColumn`) and, unless policy-scoped, rows of the request's tenant (the target's `TenantColumn`). A pair table's `Tenant` column is bound to the request's tenant, as one value with every other tenant column the request reaches ([Tenant key](#tenant-key)). A governed list's rows span tenants, and each row's related rows are its own tenant's ([Governed lists](#governed-lists)).

### Tenant key

One request has one tenant, and every statement binds it as one value: `Scope.Tenant` is checked and normalized once, when the statement is built, against every tenant column the resource reaches. That is its own `TenantColumn`, each relation target's (unless the relation is `PolicyScoped`), and, at any depth, the tenant columns of the targets' own relations, since a relation predicate nests its target's filter with that target's relations (`{"commands":{"$some":{"logs":{"$some":{…}}}}}`). A policy-scoped target's own tenant column is its policy's, but its relations still bind the tenant.

| Tenant columns reached | Bound value | `Scope.Tenant` refused with `ErrTenantInvalid` |
|---|---|---|
| Strings only | The text as given | Never |
| A UUID, alone or beside strings | The UUID's canonical text (lowercase, hyphenated) at every column, so a string column beside a UUID one holds that canonical text | Text that is not a UUID |
| Integers of any widths and signedness | An `int64` (a `uint64` when every column is unsigned), the decimal digits with an optional minus sign | Text that is not decimal digits, or a value out of range of any reached column's Go kind (`3000000000` beside an `int32` column) |
| None, or only pair tables | The text as given | Never |
| A string or UUID beside an integer | — | `NewModel` refuses the declaration |

`NewModel` refuses a relation that would make any resource reach a string or UUID tenant column and an integer one, whichever relation comes last in the model: a relation on a target refuses itself when an owner already relating to that target would reach both. A model's tenant graph is complete when `NewModel` returns, and every resource bound from the model shares it, read-only. A `WithPaths` view is a value for one request with its resource's relations; a model relates definitions, so a view is no relation's owner or target.

A resource without a tenant column binds a scope's tenant only when it declares `Global()`; one that declares neither refuses it (`ErrTenantUnbound`, [tenancy](schema-configuration.md#tenancy)). A pair table's `Tenant` column has no Go type. It holds the request's one tenant in the one type: the type of the typed tenant columns the resource reaches, or the text when it reaches none. A global owner whose relations reach an integer tenant column binds an integer to every one of its pair tables, so declare those pair tenant columns with the integer type in the database; to keep a pair table's tenant as text, keep integer tenant columns out of that resource's reach.

### Governed lists

`Scope.Governance` replaces the tenant floor: the list reads the rows the governance tree admits, of any tenant — a grant of another tenant's row, a parent tenant's view of its children's. A tree with no constraint anywhere in it (`{}`, `{Or: [{}]}`, empty groups at any depth) constrains nothing and is no governance: the list keeps the tenant floor, and without `Scope.Tenant` is `ErrTenantRequired`, so a user whose grants compile to nothing reads their own tenant's rows, never every tenant's. A row's relations are its own tenant's. Every tenant-scoped related row, at every depth — a target's `TenantColumn`, a pair table's `Tenant` — is compared with the tenant column of the listed row it hangs from (`filter.RelationScope.RowTenant`) instead of being bound to one tenant. Documents governed to tenant A's rows and B's `b1`, filtered by `{"notes":{"$some":{"body":"urgent"}}}`:

<!-- output of ExampleResource_BuildList_governed -->
```text
WHERE (EXISTS (SELECT 1 FROM "notes" WHERE "notes"."document_id" = "documents"."id" AND "notes"."tenant_id" = "documents"."tenant_id" AND "notes"."deleted_at" IS NULL AND "notes"."body" = $1) AND ("documents"."tenant_id" = $2 OR "documents"."id" = $3)) …
[urgent A b1]
```

A granted row of tenant B is filtered, counted, faceted and included by B's related rows, and a row of tenant A hanging from it (A's note on B's document, A's pair to it) is not its relation. `Scope.Tenant` is neither required nor used. Under the floor every listed row is the request's tenant, so the two agree: a governance tree that admits only the request's tenant lists exactly what the floor lists, and a nil or empty tree is the floor (`ErrTenantRequired` without `Scope.Tenant`). Includes join the owner's table to read each owner's tenant (`filter.WithIncludeOwner`), and facets project it beside the owner's key, both under the list's `RelationScope.RowTenant`. Updates and creates refuse governance (`ErrWriteScope`).

The comparison is between two columns, so their types must meet. A UUID tenant column and a string one compare by the UUID's canonical text, `CAST(… AS TEXT)` on the UUID side, which a string tenant column beside a UUID one holds ([Tenant key](#tenant-key)); integer columns of any width compare as they are. A pair table's `Tenant` column declares no type and is compared as it is with the owner's: give it the type of the owner's tenant column, or PostgreSQL refuses the statement (`operator does not exist: text = uuid`).

A resource without a tenant column has rows of no tenant: its governed lists hold relations to `Scope.Tenant`, as the floor does.

### Read columns

A relation pairs owner and target rows by one column on each side, or by a column on each side per key column for a [key of several columns](#keys-of-several-columns): the owner's key or `References` column and a has-many's foreign key on the target, a belongs-to's foreign key on the owner and its target's key or `References` column. Filtering by the relation discloses both columns' values by which rows match, and an include or facet returns the pairs outright, so `NewModel` holds each side to its own resource's `ReadColumns`:

| Relation | Each correlation column must be |
|---|---|
| Filtered only | Read, or named in that resource's `QueryOnlyColumns` |
| `Includable()` or `Facetable()` | Read |

A many-to-many correlates on both resources' keys, which are always read; its pair table is no resource. A refused relation is not declared, and the error names the resource and the column to read, or to name in `QueryOnlyColumns`. An includable has-many whose foreign key the target only queries:

<!-- output of ExampleNewModel_readColumns -->
```text
quarry: teams: relation "members": members does not read column "team_id"
```

### Keys of several columns

A resource keyed by several columns (`quarry.PrimaryKey("warehouse_id", "sku")`, [keys](schema-configuration.md#keys)) relates as any other, the foreign key or each side of the pair table naming a column per key column, in key order:

```go
stock := quarry.MustDefine[Stock]("stock", quarry.PrimaryKey("warehouse_id", "sku"))
key := []string{"warehouse_id", "sku"}
model := quarry.MustModel(
	quarry.Related(stock, "moves", quarry.HasMany(moves, key, quarry.Indexed(), quarry.Includable())),
	quarry.Related(stock, "tags", quarry.ManyToMany(tags, quarry.Through("stock_tags", key, "tag_id"), quarry.Writable())),
	quarry.Related(moves, "stock", quarry.BelongsTo(stock, key)),
	quarry.Related(tags, "stock", quarry.ManyToMany(stock, quarry.Through("stock_tags", "tag_id", key), quarry.Writable())),
	quarry.Related(bins, "stock", quarry.HasMany(stock, "warehouse_id")),
)
```

`HasMany`, `BelongsTo` and `Through` take a column (`"warehouse_id"`) or a `[]string`; `References` and `Junction`'s `Source` and `Target` take lists. Each list pairs by position with the key it holds, and the correlation is the AND of the pairs' equalities: `"moves"."warehouse_id" = "stock"."warehouse_id" AND "moves"."sku" = "stock"."sku"`. A relation whose lists are one column each compiles exactly as before. `NewModel` refuses a list of another length than its key (one that leaves out [the tenant's column](#keys-that-hold-the-tenant) aside), a column named twice, a column its table lacks, and a pair of columns of different key kinds (a string or UUID beside an integer), naming the relation and the columns: `HasMany(moves, "sku")` on stock is `relation "moves": foreign key (sku) pairs by position with stock's key (warehouse_id, sku), so it names as many columns`. A has-many need not hold the whole of the target's key: `bins` relates the stock rows whose `warehouse_id` is its key.

| Use | A relation whose owner key has several columns | A relation whose target key has several columns |
|---|---|---|
| `$some`, `$none`, `$every`, `$is`, `$is_not`, `$null` | As any relation | As any relation |
| Key shorthands (`{"stock":"…"}`, `$eq`, `$ne`, `$in`, `$nin`) | As any relation | Refused (E2083): one value cannot name the key; filter the target with `$some` |
| Include, facet | Owners named by key text | Targets named by key text |
| Membership patch | Owner keys are the update's target (`ByKey`, `ByKeys`) | Each key is an array of a value per column: `{"stock":[[1,"a"],[2,"b"]]}` |

A key of several columns is named in an include and a facet by its text, `core.KeyText`: the compact JSON array of its columns' texts, `["1","a"]`, which PostgreSQL's `array_to_json` and SQLite's `json_array` write for the same row and Go writes for a `quarry.Key`. So `_relations.moves` maps `["1","a"]` to `["10","11"]`, and a facet on `tags.stock` counts the bucket `["1","a"]`; `core.KeyText(key)` of `Resource.Key(item)` finds a page row's entry. A one-column key is its value's text, as before. The schema document lists a membership path's target key columns (`key`: each column's `data_type`, `wire` and `number_kind`), from which the TypeScript SDK validates each key.

### Keys that hold the tenant

A table keyed within its tenant (`quarry.PrimaryKey("tenant_id", "id")` beside `quarry.TenantColumn("tenant_id")`) is related by the rest of its key: the request's tenant names the tenant column, so a request and its response leave it out.

```go
tags := quarry.MustDefine[Tag]("tags", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
devices := quarry.MustDefine[Device]("devices", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
sites := quarry.MustDefine[Site]("sites", quarry.PrimaryKey("tenant_id", "id"), quarry.TenantColumn("tenant_id"))
model := quarry.MustModel(
	quarry.Related(sites, "devices", quarry.HasMany(devices, "site_id", quarry.Includable())),
	quarry.Related(devices, "site", quarry.BelongsTo(sites, "site_id")),
	quarry.Related(devices, "tags", quarry.ManyToMany(tags,
		quarry.Junction{Table: "device_tags", Source: []string{"device_id"}, Target: []string{"tag_id"}, Tenant: "tenant_id"},
		quarry.Writable(), quarry.Includable(), quarry.Facetable())),
)
```

| Use | A related row of tenant `t1` keyed `("t1", "red")` |
|---|---|
| Key shorthands | `{"tags":"red"}`, `{"tags":{"$in":["red","blue"]}}` |
| Membership patch | `{"tags":["red","blue"]}` |
| Include, facet, expansion | `_relations.tags` holds `red`, a facet on `tags` counts the bucket `red`, and `_expanded.tags` maps `red` to the row |

- The rule is the target's key without its tenant column, in key order. A key that still has several columns is an array of a value per remaining column, and its text their JSON array, as any [key of several columns](#keys-of-several-columns).
- It holds wherever the relation binds the scope's tenant. A `PolicyScoped` relation reads the rows its policy admits, of any tenant, so its keys are whole. So are those of a target whose key is the tenant column alone.
- Every statement correlates, groups and orders by the whole key. A membership patch writes the request's tenant into the pair, whatever the request names.
- A [governed list](#governed-lists) reads rows of several tenants, which may share an id, and `_expanded` is one map for the page. So its includes, facets and expansions name a related row by its whole key, `["t1","red"]`; its filters take `red`, each row's relations being its own tenant's. `Scope.Governance` decides which: a client that reads one resource through both governed and ungoverned lists sees both shapes of key, and reads each by the list it came from.
- The tenant column of a key with other columns is no request field ([keys](schema-configuration.md#keys)). One that is the whole key, as of a table with one row per tenant, is the rows' only name and stays one.

A declaration may name the tenant columns or leave them out. `HasMany(devices, "site_id")` and `HasMany(devices, []string{"tenant_id", "site_id"})` are one relation, as are a `Junction`'s `Source` and `Target` with the pair table's tenant column and without it: the column left out is the one that holds the tenant in the foreign key's table, or the pair table's (`Junction.Tenant`, or the `Source` column holding the owner's tenant). It is left out only where both sides hold the request's tenant. A pair table that names no tenant column names one per key column:

```text
quarry: owners: relation "sites": pair table owner_sites's target (site_id) pairs by position with sites's key (tenant_id, id), so it names as many columns; only a pair table that names its tenant column (Junction.Tenant) leaves tenant_id out
```

`OnDelete(quarry.SetNull)` clears the columns of the foreign key that can hold NULL, and never the rows' tenant column, so the rows stay their tenant's. `NewModel` refuses the rule where no column is left to clear, and the [catalog check](operations.md#the-catalog-check) refuses a foreign key that clears more:

| Database | The foreign key of `SetNull` over `(tenant_id, site_id)` |
|---|---|
| PostgreSQL 15 and later | `ON DELETE SET NULL (site_id)` |
| PostgreSQL 14, SQLite, CockroachDB | None: `SET NULL` takes no column list there, and clears the tenant column too. Declare `Restrict` or `Cascade`, or `Orphan` over a table with no such foreign key |

A SQLite trigger that clears `site_id` before the delete does the same beside a `NO ACTION` foreign key, but the check reads no trigger, so it refuses `SetNull` there on purpose rather than vouch for what it cannot see. Declare `Restrict`, the rule that key carries out: the check passes, and the trigger clears the column before the key is checked.

## Filter by related rows

| Request | Means |
|---|---|
| `{"commands":{"$some":{"status":"pending","attempts":{"$gt":2}}}}` | some visible command is pending with more than two attempts — one command satisfies every predicate inside one `$some` |
| `{"commands":{"$none":{"status":"failed"}}}` | no visible command failed; devices without commands match |
| `{"commands":{"$every":{"status":"done"}}}` | no visible command fails the filter: every one is done, and devices without commands match. A command the filter is unknown on (its status NULL) fails it, as one it is false on does |
| `{"$and":[{"commands":{"$null":false}},{"commands":{"$every":{"status":"done"}}}]}` | some visible command, and every visible command done |
| `{"type":{"$is":{"name":{"$like":"pump%"}}}}` | the device's type is visible and matches; `$is_not` is its negation, so devices without a visible type match it |
| `{"commands":"c1"}`, `{"commands":{"$in":["c1","c2"]}}` | some visible command has that key; `$ne` / `$nin` are `$none` |
| `{"commands":{"$null":true}}` | no visible command (`$none: {}`); `$null: false` is `$some: {}` |

`$some` / `$none` / `$every` apply to has-many and many-to-many relations, `$is` / `$is_not` to belongs-to. A NULL foreign key is tested with the foreign-key column's own `$null` (`{"type_id":{"$null":true}}`), which says nothing about whether the type is visible. The target's own relations may be used inside the target's filter, two levels deep (`devices → commands → receipts`, E2074 beyond), a key comparison on a relation (`{"receipts":"r1"}`, `$in`, `$ne`, `$nin`, `$null`) counting a level as the `$some` / `$none` it abbreviates does; a filter holds at most 8 relation predicates (E2089 beyond). A relation predicate costs the relation (8 indexed, 80 not) plus its nested filter's cost. Flat parameters (`?commands=c1`) and policy constraints that name a relation take the same path.

`$every` (Prisma's `every`, OData's `all`) is `$none` of its filter's `IS NOT TRUE`: `NOT EXISTS (… AND (<filter>) IS NOT TRUE)`, the same correlated subquery and floor as `$none`, so a related row the tenant, the deleted column or the target's policy hides is neither counted nor a counterexample. It is not `{"$none":{"$not":…}}`: a predicate on a NULL column is unknown, and so is its `$not`, so `$none` of a negation counts no command whose status is NULL, and `{"commands":{"$none":{"$not":{"status":"done"}}}}` matches a device whose commands are done and NULL, which `$every` does not. It counts as the `$none` it is: a level of nesting, one relation predicate, and `$none`'s cost. It takes a filter of the target, never a key (`{"commands":{"$every":"c1"}}` is E2083, since "every command is c1" and "c1 is the only command" both read it), nor the empty filter (E2086), which every row satisfies. The relation's own index still serves the correlation; `IS NOT TRUE` can keep an index on the filter's column from serving the condition inside it.

<!-- output of ExampleModel -->
```text
{"commands":{"$some":{"status":"pending","attempts":{"$gt":2}}}}
WHERE (EXISTS (SELECT 1 FROM "commands" WHERE "commands"."device_id" = "devices"."id" AND "commands"."tenant_id" = $1 AND ("commands"."attempts" > $2 AND "commands"."status" = $3)) AND "devices"."tenant_id" = $4) … [t1 2 pending t1]
{"commands":{"$none":{"status":"failed"}}}
WHERE (NOT EXISTS (SELECT 1 FROM "commands" WHERE "commands"."device_id" = "devices"."id" AND "commands"."tenant_id" = $1 AND "commands"."status" = $2) AND "devices"."tenant_id" = $3) … [t1 failed t1]
{"commands":{"$every":{"status":"done"}}}
WHERE (NOT EXISTS (SELECT 1 FROM "commands" WHERE "commands"."device_id" = "devices"."id" AND "commands"."tenant_id" = $1 AND ("commands"."status" = $2) IS NOT TRUE) AND "devices"."tenant_id" = $3) … [t1 done t1]
{"tags":{"$some":{"label":"red"}}}
WHERE (EXISTS (SELECT 1 FROM "device_tags" "rel1__" JOIN "tags" ON "tags"."id" = "rel1__"."tag_id" WHERE "rel1__"."device_id" = "devices"."id" AND "rel1__"."tenant_id" = $1 AND "tags"."tenant_id" = $2 AND "tags"."deleted_at" IS NULL AND "tags"."label" = $3) AND "devices"."tenant_id" = $4) … [t1 t1 red t1]
```

A many-to-many with a target filter, the last, joins the target to the pair table inside the subquery. A target's [computed column](queries.md#computed-columns) (`quarry.ReadExpr`) filters as the target's expression for the owner's dialect, and fails the build where the subquery aliases the target's table, as a relation back to the owner's table does; any other target field computed from something other than its table's column cannot be used through a relation (the build fails); a relation without a target resource takes no target filter (E2083).

### Outside SQL

Only SQL evaluates a relation predicate: its related rows are the rows the correlated `EXISTS` reads under the tenant, the deleted column and the target's policy. `filter.Evaluate` and `CompiledFilter.Evaluate` refuse a filter that holds one with `filter.ErrRelationUnresolvable`, the server's fault, which the handler answers with its own 500.

### Include related keys

Declare `Includable()` on a has-many or many-to-many and a list may ask for its related keys: `include=commands,tags` puts each page row's visible related keys in the page's `_relations` — a has-many's live children in the tenant, a many-to-many's pairs whose target is live and in the tenant (or, policy-scoped, admitted by `Scope.Related`). A list includes at most `filter.MaxIncludes` (3) relations (E2083 beyond). A belongs-to's key is the row's own foreign-key column, so it has nothing to include. `_relations` groups related keys by the owner's key, so an includable relation correlates on that key, not on `References` columns; owner and related keys of several columns are named by their text ([keys of several columns](#keys-of-several-columns)).

### Expand related rows

Declare `Expandable()` on a relation and a list may ask for the related rows one hop away: `expand=commands,type` puts each page row's related keys in `_relations`, as an include does, and each related row once in the page's `_expanded`, under its relation and its key's text, however many page rows name it. The rows are the relation's target resource's rows as visible to the request: a has-many's live children in the tenant, a belongs-to's parent, a many-to-many's live targets in the tenant, and for a policy-scoped relation those `Scope.Related` admits. A governed list's rows expand their own tenant's related rows. A has-many or many-to-many expands on the owner's key and a belongs-to by the target's key, so neither takes `References` (`NewModel` refuses it); a pair-table tag (`relation:"…"`) names no target resource and has no rows to expand. A relation of the target is not expanded: a second hop (`expand=commands.receipts`) is E2071.

```go
quarry.Related(devices, "commands", quarry.HasMany(commands, "device_id", quarry.Expandable(), quarry.ExpandLimit(10))),
quarry.Related(devices, "type", quarry.BelongsTo(types, "type_id", quarry.PolicyScoped(), quarry.Expandable())),
```

```
GET /devices?expand=commands,type&fields[commands]=status,attempts&page_size=20
```

```json
{
  "items": [{"id": "d1", "type_id": "pt"}],
  "page_info": {"has_next_page": false, "has_prev_page": false},
  "_relations": {"commands": {"d1": ["c1", "c2"]}, "type": {"d1": ["pt"]}},
  "_expanded": {
    "commands": {"c1": {"status": "pending", "attempts": 1}, "c2": {"status": "failed", "attempts": 5}},
    "type": {"pt": {"id": "pt", "name": "pump-type"}}
  }
}
```

`fields[<relation>]` is the expanded rows' field mask: names of the target's response fields ([field mask](queries.md#field-mask)), E2071 naming the parameter for any other name, and E2067 for a relation the list does not expand. The rows read the columns the mask names and the target's key, which names each row; a relation without a mask carries every field. The list's own `fields` masks its items alone, and the two are given together: `fields=name&fields[commands]=status` on a query, `{"fields": ["name"], "fields[commands]": ["status"]}` in a body. The bracket names a relation of the list's resource, not a type as JSON:API's sparse fieldsets (`fields[articles]`) do: two relations to one target take a mask each.

Each expansion is bounded twice. An owner carries at most the relation's `ExpandLimit` (20 by default) rows, the first in key order as an include ranks them, and an owner cut there is named in `_truncated`. A page carries at most `MaxExpandRows(n)` related rows (`quarry.DefaultMaxExpandRows`, 500), a resource option, shared evenly among the list's expansions: each owner carries at most its relation's share over the page size (`MaxExpandRows / len(expand) / page_size`), and a page too large to carry one row per owner is E2067 on `page_size`. At the default page size of 50 rows, one expansion carries up to 10 rows an owner, two up to 5 each and three up to 3 each; one expansion takes pages of up to 500 rows, three of up to 166. An endpoint with page sizes of its own (`quarry.PageBounds`) shares the rows over the page it reads. An expansion counts against `filter.MaxIncludes` (3) with the includes (E2083 beyond); a relation both included and expanded counts once and reads its keys under the expansion's cap. An unknown relation is E2071, and a field that is no expandable relation E2083. The schema document states both bounds: each expandable field's `expand_limit`, and the resource's `list` (`default_page_size`, `max_page_size`, `max_expand_rows`). Those page sizes are the resource's, and the document does not state an endpoint's own, so no client can tell that a page is too large: neither client refuses one before it sends, and the server's E2067 is the answer. `client.Schema.ExpandPerItem` in Go and `expandPerItem` in TypeScript compute the rows per owner for a caller that asks, under the resource's page sizes. Given the rows of the page the endpoint reads, they agree with the server on every case of `testdata/expand_conformance.json` (`TestEmitExpandConformance`).

Go reads the rows with `quarry.ExpandedRows[Command](page, "commands")`: a `map[string]quarry.Partial[Command]` by the key text `_relations` names, each carrying the fields of the relation's mask (`Has`, `Fields`), from `List` and `ListPartial` alike. `BuildList` refuses a request that expands: its plan holds no statement for the rows. `BuildFacets` reads no expansion.

An expansion is one statement after the page (`expand <name>` in a statement error): each owner's pairs, read as its include reads them, with the target's rows they name, so the keys `_relations` names for an expanded relation and the rows `_expanded` carries come from one snapshot without `OneSnapshot()`, and every key has its row. Each owner's pairs are read in key order to one past its cap: the pair past the cap only marks a cut list, so the statement returns at most the page's owners times the cap, whatever the relation holds. On PostgreSQL the statement reads each related row once, where it reads the pairs: a has-many's pairs are rows of the target's own table, and a many-to-many's, whose pairs are the junction's rows, and a belongs-to's, whose pair is the owner's own row, join the row each pair names to name it by the row's key and hold it to the visible rows, and read its columns there. On SQLite every relation's expansion reads the pairs by the relation's index and then the one row each kept pair's key names. The related rows' columns, computed columns among them, read the target's table as its own statements do ([reserved column names](providers.md#reserved-column-names)). Where an index orders each owner's pairs by the related key in code-point order, the owner's read stops there, and an owner with a million pairs costs what one with the cap does: index the foreign key or the pair table's owner columns, then the related key, a string key's column in the code-point collation on PostgreSQL ([index and query design](operations.md#index-and-query-design)). A target row several owners name (a many-to-many's shared target, a belongs-to's parent) comes back once per owner and is carried once, all within the page's `MaxExpandRows`.

### Facet by related keys

Declare `Facetable()` on a has-many or many-to-many and `facets=tags` counts the matched rows per visible related key — distinct owners per key, the related rows scoped as includes and filters are. A facetable relation correlates on the owner's key, which it counts, and a related key of several columns is its bucket's text (`["1","a"]`). Text keys are grouped by code point, as includes name them, whatever the junction column's type or collation: a case-insensitive column's `Red` and `red` are two buckets, a citext column's as much as a NOCASE or nondeterministic-collation one's. A belongs-to facets through its foreign-key column instead.

### Target keys compared case-insensitively

A target's key column may compare case-insensitively: citext or a nondeterministic ICU collation on PostgreSQL, NOCASE on SQLite, `CITEXT` or the collation `und-u-ks-level2` on CockroachDB. `"ABC"` then names the row `abc`. Includes and expansions, a belongs-to's expansion among them, name each related row by the row's own key, `abc`, however the pair table spells it, and each row once an owner. Membership writes store the row's own key ([change membership](#change-membership)). A pair table written outside quarry, or by an earlier version, can hold other spellings, and its column decides whether a spelling joins its row and how the cap counts two spellings of one row under one owner:

| Pair table's target column | A spelling joins its row | Two spellings of one row, one owner |
|---|---|---|
| SQLite, any, under a NOCASE key | Yes | One place of the cap |
| PostgreSQL citext, under a citext key | Yes | One place of the cap |
| PostgreSQL text, under a citext key | No: PostgreSQL compares citext with text as text | No spelling but the row's joins |
| PostgreSQL, the key's nondeterministic collation | Yes | A place of the cap each |
| CockroachDB `CITEXT`, under a `CITEXT` key | Yes | One place of the cap |
| CockroachDB, the key's collation (`STRING COLLATE "und-u-ks-level2"`) | Yes | A place of the cap each |
| CockroachDB `STRING`, under a `CITEXT` key | No: quarry reads the `CITEXT` key as a `STRING` where it meets the pair table, as PostgreSQL compares citext with text | No spelling but the row's joins |

Where each spelling takes a place, the owner's spellings past the first fill places its other rows would take. The owner carries fewer rows than the cap and, when a pair lies past the cap, is named in `_truncated`. No row is named twice. Give the pair table's target column the target key's comparison (citext with citext, the key's own collation), with a unique index on the owner and target columns. The index then refuses a second spelling of a row under one owner, since a unique index compares as its column does. On SQLite, a pair that spells its row's key otherwise than the row does is checked against the owner's other pairs, so an owner whose L pairs are all misspelled reads O(L²) pairs; pairs spelled as their rows cost nothing more. Facets bucket the pairs by the pair table's spelling, by code point ([facet by related keys](#facet-by-related-keys)), so the `ABC` and `abc` pairs of one row are two buckets.

### Change membership

Declare `Writable()` on a many-to-many and a patch changes its membership with target keys: a merge patch `{"tags": ["red", "blue"]}` replaces the set, `{"tags": []}` or `{"tags": null}` clears it, and a JSON Patch `add` / `remove` on `/tags` with a list of at least one key adds or removes keys. A key is never null (E2118), and an integer key above int64 is E2077 on every provider before any pair changes ([integer storage](providers.md#integer-storage)); the parser decides each operation's value, so a membership change it accepts always renders. Keys travel as the target's key does: a target key tagged `json:",string"` takes them as JSON strings (`{"tags":["5"]}`), as responses write it and the relation's filter shorthands take it, and the schema document marks the path `"wire": "string"` ([quoted values](schema-configuration.md#quoted-values)). A target key of several columns is an array of a value per column, in key order (`{"stock":[[1,"a"],[2,"b"]]}`), each value taking its column's type and wire form; the schema document lists the columns in the path's `key`. `Update` runs the owner statement, then the membership statements for the keys it returned, in one transaction. A change of a row's memberships is a write of the row: one whose memberships the patch moves, its columns written or not, is reported `Changed` and stamped and counted as a column write stamps and counts it (`UpdatedAt`, `VersionColumn`, the call's `Stamp` and `Increment`), and one whose memberships stay (an add of a held key, a remove of an absent one) is left as it was ([membership writes](patches.md#membership-writes)). Pairs are made only with targets the request may relate — live, in the tenant, or admitted by the target's policy — by selecting the owner and target rows rather than binding raw keys, and a replace or remove reaches only pairs to such targets, so pairs the request cannot see stay. A key names its target row as the target's key column compares it: under a case-insensitive key (citext, NOCASE, a nondeterministic collation) `"ABC"` names the row `abc`, an add or a replace writes the pair with the row's own key, `abc`, and a remove or a replace's removal reaches the pairs that join the rows the keys name, as a read joins them, whatever the pair table's own column compares; a key no visible row has pairs nothing. A JSON Patch `add` of `["red","blue"]` to `/tags` on device `d1`:

quarrysql's `Example_updateMembership` adds the tags red, blue (deleted) and green (another tenant's) to a device of tenant t1; the statement pairs the device with red alone:

<!-- output of quarrysql.Example_updateMembership -->
```text
pairs written: 1
d1 red t1
```

The owner keys and the target keys each bind as one array parameter (`= ANY($n)` on PostgreSQL, each key the text a filter's `$eq` binds it as; `IN (SELECT +value FROM json_each(?n))` on SQLite, each key read as an expression of no affinity, as a bound parameter is, so the column's affinity applies to it and an integer key a TEXT column holds is found), and keys of several columns as one row-value set (`(a, b) IN (SELECT …)`, [keys](schema-configuration.md#keys)), so a statement's parameter count is the same for one key as for a thousand; one operation names at most `PatchSchema.MaxRelationValues` keys (1000 by default, E2119 beyond, repeats counted once). A has-many is never written through its parent (that would insert or delete child rows); a belongs-to is written through its foreign-key column like any other column. A writable pair table's tenant comes from the owner or the target.

See [pair tables](pair-tables.md), [query options](queries.md#configuration), [patch compilation](patches.md#sql-compilation), and [integration responsibilities](integrations.md).
