# Changelog

## [0.23.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.22.0...quarry/quarrycrdb/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9)), refs [#494](https://github.com/ashtonian/pkg/issues/494) [#495](https://github.com/ashtonian/pkg/issues/495) [#497](https://github.com/ashtonian/pkg/issues/497) [#496](https://github.com/ashtonian/pkg/issues/496)

## [0.22.0](https://github.com/ashtonian/pkg/compare/parse/parsecrdb/v0.21.0...parse/parsecrdb/v0.22.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **parse:** filter.Dialect and patch.RelationDialect gain EquatedKey(c, other core.KeyColumn, t core.TypeInfo) (string, error); a patch.RelationDialect implemented outside parse must add it. A filter.CockroachDialect without the catalog of a relation's tables refuses a join of text keys with ErrCatalogUnchecked; type it with WithCatalog and parsecrdb.ReadCatalog.
* **parse:** Provider.Check is Check(ctx, tables ...string), so a method value or an interface naming Check(context.Context) error no longer matches. ErrCatalogUnchecked's message reads "not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements". parsecrdb.ReadCatalog reads a dotted name as schema.table.
* **parse:** interval filters compare by value on every provider: {"retention":"P30D"} matches stored 1 mon, 30 days and 720:00:00, and $ne and $nin exclude them. filter.Dialect gains the unexported intervalOrder method. core.IntervalKey is new, and an interval's core.Scalar holds it, so Scalar.Value and Scalar.CanonicalText have none for an interval, and filter.NewKeyValueOrder refuses an interval key (core.ErrIntervalKey). SQLite's interval filters call parse_interval_key: parsesql.Register installs it, and an application on another SQLite driver must register it from parsesql.Functions(), or each fails with "no such function: parse_interval_key". A patch policy's AllowedValues and DeniedValues compare intervals by value: denying P1M denies P30D and PT720H, which a respelling used to evade, and allowing P1M allows them.
* **parse:** filter.Dialect.AssignedParam and patch.SQLDialect.AssignedParam return (string, error). filter.CockroachDialect refuses, with an error wrapping parse.ErrCatalogUnchecked, a `$in`, `$nin` or key set and an array `$contains` that may hold text, a value written whole and an array append over a table its catalog lacks, and a patch rendered without patch.WithTable. Read the tables' catalog with parsecrdb.ReadCatalog and compile for dialect.WithCatalog(catalog).
* **parse:** filter.Dialect gains Typed. core gains ErrCatalogUnchecked, which parse re-exports. On CockroachDB, BuildList, BuildFacets, IncludeQueries, ListQuery, BuildUpdate and BuildUpdateBatch return ErrCatalogUnchecked until Provider.Check has read every table the resource's statements name. backend.Resource gains Relations and Tables.
* **parse:** filter.Dialect gains WithCatalog and AssignedParam, and its ArrayAppend, like patch.SQLDialect's, takes the table and column appended to. patch.SQLDialect gains AssignedParam, and ComposePatch refuses WithTable, a rendering option. core gains Catalog and CatalogColumn. A resource's request now awaits its catalog check before it is composed, so a request that fails both reports the check's error.
* **parse:** on PostgreSQL and CockroachDB a resource whose enum declaration the catalog contradicts is refused by its first request, and by Check, with *parse.EnumMismatchError, where its statements ran before; declare the type's labels in its order. Each resource's first request reads the catalog first, reported to an observer as acquire and catalog stages of the new operation check.
* **parse:** on SQLite and the memory provider a key of inet or cidr values pages, and CompareCanonical orders such values, in PostgreSQL's network order instead of by canonical text, so a walk in progress across the upgrade may skip or repeat rows. SQLite needs parse_network_key (parsesql.Register installs it; another driver registers it from parsesql.Functions()) on every connection that lists such a resource, and an index on parse_network_key(key) to serve its pages. On CockroachDB, NewResource and filter.NewListQuery refuse a resource keyed by an inet or cidr column.

### Features

* **parse:** add the CockroachDB provider and hold every provider to a seeded workload ([#510](https://github.com/ashtonian/pkg/issues/510)) ([4ab633e](https://github.com/ashtonian/pkg/commit/4ab633e2e31139d3699188c5510fbc26699a4cb7))
* **parse:** check key and enum columns against the catalog, and compare intervals by value ([#514](https://github.com/ashtonian/pkg/issues/514)) ([25f85e3](https://github.com/ashtonian/pkg/commit/25f85e30ed60bd3c404d5bb3130987de6db26784)), refs [#479](https://github.com/ashtonian/pkg/issues/479)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)
