# Changelog

## [0.23.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.22.0...quarry/quarrymem/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9))

## [0.22.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.21.0...parse/parsememory/v0.22.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **parse:** filter.KeyOperators takes the key column's core.TypeInfo instead of its core.FieldType, so an enum key's operators come from its labels: call filter.KeyOperators(core.TypeInfo{Type: ft}) where a FieldType was passed.
* **parse:** filter.KeyValue is removed: read a key through filter.NewKeyValueOrder, which now returns an error for a key of no order, and KeyValueOrder.Read, Value and Compare; SortValue.Value is KeyValueOrder.Value. filter.CompileFilter returns (CompiledFilter, error), a value, refusing what the SQL builders refuse. filter.CompileLookupCond and CompiledLookupCond are replaced by CompileLookup and CompileLookupAt, which compile a Lookup into a CompiledFilter. filter.FacetKeys refuses a field whose values have no facet key every backend reads alike whatever the value, NULL included.
* **parse:** filter.Document.Root is removed; decode the document's text (Document.Text) where a Go value tree is needed.

### Features

* **parse:** add the CockroachDB provider and hold every provider to a seeded workload ([#510](https://github.com/ashtonian/pkg/issues/510)) ([4ab633e](https://github.com/ashtonian/pkg/commit/4ab633e2e31139d3699188c5510fbc26699a4cb7))
* **parse:** check key and enum columns against the catalog, and compare intervals by value ([#514](https://github.com/ashtonian/pkg/issues/514)) ([25f85e3](https://github.com/ashtonian/pkg/commit/25f85e30ed60bd3c404d5bb3130987de6db26784))


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))
* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.21.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.20.0...parse/parsememory/v0.21.0) (2026-11-29)


### ⚠ BREAKING CHANGES

* **parse:** integers past int64 are refused on every provider. A uint64 field over a PostgreSQL numeric(20) column, which filtered and wrote values above math.MaxInt64, now refuses them: E2073 for a filter operand, E2077 for a write, and parse.ErrKeyInvalid, parse.ErrNoSuchKey or parse.ErrTenantInvalid for a key or tenant above int64. Declare such a column bigint; docs/providers.md states the contract. The ArrayAppend method of patch.SQLDialect, filter.PostgresDialect and filter.SQLiteDialect takes the array's element type, a core.TypeInfo after the element, so an implementation of patch.SQLDialect outside parse adds the parameter.

### Bug Fixes

* **parse:** bound includes and expansions per owner, and bind values as their columns compare them ([#481](https://github.com/ashtonian/pkg/issues/481)) ([4804724](https://github.com/ashtonian/pkg/commit/480472404c43341036bb5d2672ae55fa1c43b8df))

## [0.20.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.19.0...parse/parsememory/v0.20.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** parse.PlanDescription.Resource is now Table, and its JSON key is "table" instead of "resource".
* **parse:** parse.StatementFailed takes (table, name StageName, relation, err) instead of (table, statement string, err).

### Features

* **parse:** one-snapshot lists, field masks, one-hop expansion and a provider stage observer ([#472](https://github.com/ashtonian/pkg/issues/472)) ([3573a77](https://github.com/ashtonian/pkg/commit/3573a77e9d829a0bc6ac1afae36f28ee545332ab))

## [0.19.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.18.0...parse/parsememory/v0.19.0) (2026-11-28)


### Features

* **parse:** an in-memory provider over one executor per provider ([#467](https://github.com/ashtonian/pkg/issues/467)) ([786ddf8](https://github.com/ashtonian/pkg/commit/786ddf8d0fd4c9e3d01d39b966d32ff70fe88208))
