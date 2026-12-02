# Changelog

## [0.23.0](https://github.com/ashtonian/pkg/compare/quarry/quarrypgx/v0.22.0...quarry/quarrypgx/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9)), refs [#496](https://github.com/ashtonian/pkg/issues/496)

## [0.22.0](https://github.com/ashtonian/pkg/compare/parse/parsepgx/v0.21.0...parse/parsepgx/v0.22.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **parse:** Provider.Check is Check(ctx, tables ...string), so a method value or an interface naming Check(context.Context) error no longer matches. ErrCatalogUnchecked's message reads "not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements". parsecrdb.ReadCatalog reads a dotted name as schema.table.
* **parse:** on PostgreSQL and CockroachDB a resource whose enum declaration the catalog contradicts is refused by its first request, and by Check, with *parse.EnumMismatchError, where its statements ran before; declare the type's labels in its order. Each resource's first request reads the catalog first, reported to an observer as acquire and catalog stages of the new operation check.
* **parse:** filter.KeyOperators takes the key column's core.TypeInfo instead of its core.FieldType, so an enum key's operators come from its labels: call filter.KeyOperators(core.TypeInfo{Type: ft}) where a FieldType was passed.
* **parse:** on SQLite and the memory provider a key of inet or cidr values pages, and CompareCanonical orders such values, in PostgreSQL's network order instead of by canonical text, so a walk in progress across the upgrade may skip or repeat rows. SQLite needs parse_network_key (parsesql.Register installs it; another driver registers it from parsesql.Functions()) on every connection that lists such a resource, and an index on parse_network_key(key) to serve its pages. On CockroachDB, NewResource and filter.NewListQuery refuse a resource keyed by an inet or cidr column.
* **parse:** on PostgreSQL a plan's argument for a set, a key set column, an array column's value, a merge's deleted members or a document member's path is a string holding one PostgreSQL array literal (`{a,"b c"}`) where it was a []string. Code that reads, rewrites or logs a plan's Args sees the literal; binding the arguments as given is unchanged.

### Features

* **parse:** add the CockroachDB provider and hold every provider to a seeded workload ([#510](https://github.com/ashtonian/pkg/issues/510)) ([4ab633e](https://github.com/ashtonian/pkg/commit/4ab633e2e31139d3699188c5510fbc26699a4cb7))
* **parse:** check key and enum columns against the catalog, and compare intervals by value ([#514](https://github.com/ashtonian/pkg/issues/514)) ([25f85e3](https://github.com/ashtonian/pkg/commit/25f85e30ed60bd3c404d5bb3130987de6db26784))


### Bug Fixes

* **parse:** bind every PostgreSQL array as one array literal ([#491](https://github.com/ashtonian/pkg/issues/491)) ([a16cc8c](https://github.com/ashtonian/pkg/commit/a16cc8c364648b7eae485bf2e72f117dfd007d6f))
* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.21.0](https://github.com/ashtonian/pkg/compare/parse/parsepgx/v0.20.0...parse/parsepgx/v0.21.0) (2026-11-29)


### ⚠ BREAKING CHANGES

* **parse:** integers past int64 are refused on every provider. A uint64 field over a PostgreSQL numeric(20) column, which filtered and wrote values above math.MaxInt64, now refuses them: E2073 for a filter operand, E2077 for a write, and parse.ErrKeyInvalid, parse.ErrNoSuchKey or parse.ErrTenantInvalid for a key or tenant above int64. Declare such a column bigint; docs/providers.md states the contract. The ArrayAppend method of patch.SQLDialect, filter.PostgresDialect and filter.SQLiteDialect takes the array's element type, a core.TypeInfo after the element, so an implementation of patch.SQLDialect outside parse adds the parameter.

### Bug Fixes

* **parse:** bound includes and expansions per owner, and bind values as their columns compare them ([#481](https://github.com/ashtonian/pkg/issues/481)) ([4804724](https://github.com/ashtonian/pkg/commit/480472404c43341036bb5d2672ae55fa1c43b8df))

## [0.20.0](https://github.com/ashtonian/pkg/compare/parse/parsepgx/v0.19.0...parse/parsepgx/v0.20.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** parse.PlanDescription.Resource is now Table, and its JSON key is "table" instead of "resource".
* **parse:** parse.StatementFailed takes (table, name StageName, relation, err) instead of (table, statement string, err).

### Features

* **parse:** one-snapshot lists, field masks, one-hop expansion and a provider stage observer ([#472](https://github.com/ashtonian/pkg/issues/472)) ([3573a77](https://github.com/ashtonian/pkg/commit/3573a77e9d829a0bc6ac1afae36f28ee545332ab))

## [0.19.0](https://github.com/ashtonian/pkg/compare/parse/parsepgx/v0.18.0...parse/parsepgx/v0.19.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** parse/parsesqlite is gone: its Register, RegisterOn, Functions and function names are parsesql's. parsesql and parsepgx are modules: require them beside parse, at parse's version. parseprovider's Config, SQLiteConfig and PostgresConfig are gone: hold the provider's name and each linked provider's Config (parsesql.Config, parsepgx.Config, whose dsn and settle_timeout are each its own), and call parseprovider.Open(ctx, name, parsesql.Choice(cfg.SQLite), parsepgx.Choice(cfg.Postgres)). It returns the parseprovider.Database interface; the handle is the opened provider's (*parsesql.Database).DB or (*parsepgx.Database).Pool.

### Bug Fixes

* **parse:** an in-memory provider over one executor per provider ([#467](https://github.com/ashtonian/pkg/issues/467)) ([786ddf8](https://github.com/ashtonian/pkg/commit/786ddf8d0fd4c9e3d01d39b966d32ff70fe88208))


### Code Refactoring

* **parse:** give each provider its own module, and require no driver in parse ([#465](https://github.com/ashtonian/pkg/issues/465)) ([abe3f93](https://github.com/ashtonian/pkg/commit/abe3f9363d6196c39728635deedecf3ae43ed132))
