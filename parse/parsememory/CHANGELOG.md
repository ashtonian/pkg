# Changelog

## [0.20.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.19.0...parse/parsememory/v0.20.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** parse.PlanDescription.Resource is now Table, and its JSON key is "table" instead of "resource".
* **parse:** parse.StatementFailed takes (table, name StageName, relation, err) instead of (table, statement string, err).

### Features

* **parse:** one-snapshot lists, field masks, one-hop expansion and a provider stage observer ([#472](https://github.com/ashtonian/pkg/issues/472)) ([3573a77](https://github.com/ashtonian/pkg/commit/3573a77e9d829a0bc6ac1afae36f28ee545332ab))

## [0.19.0](https://github.com/ashtonian/pkg/compare/parse/parsememory/v0.18.0...parse/parsememory/v0.19.0) (2026-11-28)


### Features

* **parse:** an in-memory provider over one executor per provider ([#467](https://github.com/ashtonian/pkg/issues/467)) ([786ddf8](https://github.com/ashtonian/pkg/commit/786ddf8d0fd4c9e3d01d39b966d32ff70fe88208))
