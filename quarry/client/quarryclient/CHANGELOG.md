# Changelog

## [0.23.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.22.0...quarry/client/quarryclient/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9))

## [0.2.1](https://github.com/ashtonian/pkg/compare/parse/client/resource/v0.2.0...parse/client/resource/v0.2.1) (2026-12-02)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.2.0](https://github.com/ashtonian/pkg/compare/parse/client/resource/v0.1.0...parse/client/resource/v0.2.0) (2026-11-29)


### Features

* **parse:** a capability matrix, resource client expansions and checked release commits ([#475](https://github.com/ashtonian/pkg/issues/475)) ([722181a](https://github.com/ashtonian/pkg/commit/722181a10c7ca5fbdee25b25d70c51b3d09685ee))

## 0.1.0 (2026-11-28)


### Features

* **parse:** a Go resource client, per-request schema views and capability-typed TypeScript builders ([#474](https://github.com/ashtonian/pkg/issues/474)) ([6e9594a](https://github.com/ashtonian/pkg/commit/6e9594a6c96f272f448d262d39019f052574e757)), refs [#388](https://github.com/ashtonian/pkg/issues/388) [#378](https://github.com/ashtonian/pkg/issues/378)
