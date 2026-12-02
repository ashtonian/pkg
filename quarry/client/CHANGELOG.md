# Changelog

## [0.23.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.22.0...quarry/client/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9))

## [0.3.1](https://github.com/ashtonian/pkg/compare/parse/client/v0.3.0...parse/client/v0.3.1) (2026-12-02)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.3.0](https://github.com/ashtonian/pkg/compare/parse/client/v0.2.0...parse/client/v0.3.0) (2026-11-29)


### Features

* **parse:** bound includes and expansions per owner, and bind values as their columns compare them ([#481](https://github.com/ashtonian/pkg/issues/481)) ([4804724](https://github.com/ashtonian/pkg/commit/480472404c43341036bb5d2672ae55fa1c43b8df))

## [0.2.0](https://github.com/ashtonian/pkg/compare/parse/client/v0.1.0...parse/client/v0.2.0) (2026-11-28)


### Features

* **parse:** a Go resource client, per-request schema views and capability-typed TypeScript builders ([#474](https://github.com/ashtonian/pkg/issues/474)) ([6e9594a](https://github.com/ashtonian/pkg/commit/6e9594a6c96f272f448d262d39019f052574e757)), refs [#388](https://github.com/ashtonian/pkg/issues/388) [#378](https://github.com/ashtonian/pkg/issues/378)
* **parse:** one-snapshot lists, field masks, one-hop expansion and a provider stage observer ([#472](https://github.com/ashtonian/pkg/issues/472)) ([3573a77](https://github.com/ashtonian/pkg/commit/3573a77e9d829a0bc6ac1afae36f28ee545332ab))

## 0.1.0 (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** ItemPath refuses a pointer to a TextMarshaler (such as *time.Time) that it accepted before; pass the value. A patch value encoding/json refuses is ErrOperand where the Operation is built.
* **parse/client:** parse/client is the module github.com/ashtonian/pkg/parse/client and the parse module no longer contains it. Importers add the module (go get github.com/ashtonian/pkg/parse/client, or go mod tidy) and require parse at this release or later if they also require parse; an earlier parse still holds the package, and the import is then ambiguous.

### Features

* **parse/client:** its own standard-library module, with the decode side of the wire ([707e3f2](https://github.com/ashtonian/pkg/commit/707e3f242ef0c7342920d405746d4d825c2ee7a1)), refs [#377](https://github.com/ashtonian/pkg/issues/377)


### Bug Fixes

* **parse:** wave 6, the review's bugs: update transactions and locks, request text and keys, policies, patches, filters and the clients ([#458](https://github.com/ashtonian/pkg/issues/458)) ([fb9cf6d](https://github.com/ashtonian/pkg/commit/fb9cf6da1d35a0d9bb104ddef6ce49f0233c4cef)), refs [#396](https://github.com/ashtonian/pkg/issues/396)
