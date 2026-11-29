# Changelog

## [0.21.1](https://github.com/ashtonian/pkg/compare/parse/parsepgx/v0.21.0...parse/parsepgx/v0.21.1) (2026-11-29)


### Miscellaneous Chores

* **parse/parsepgx:** Synchronize parse versions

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
