# Changelog

## [0.3.2](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.3.1...httpx/codec/proto/v0.3.2) (2026-12-31)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.3.1](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.3.0...httpx/codec/proto/v0.3.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons and examples require httpx v0.10.0 and use its typed-helper contract ([#743](https://github.com/ashtonian/pkg/issues/743)) ([5430305](https://github.com/ashtonian/pkg/commit/5430305ba564e49486062a438b8987bc69642d57))

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.2.2...httpx/codec/proto/v0.3.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **httpx:** importing httpx/codec/proto no longer registers Codec with httpx. Pass httpx.WithResponseCodecs(proto.Codec) to each typed helper call that decodes protobuf; build the option once and reuse it for a client's calls.

### Features

* **httpx:** codecs and compressors are passed where they are used; the registries are removed ([#737](https://github.com/ashtonian/pkg/issues/737)) ([2db536c](https://github.com/ashtonian/pkg/commit/2db536cdde75e3f39939528712115144f12b4423)), refs [#691](https://github.com/ashtonian/pkg/issues/691)

## [0.2.2](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.2.1...httpx/codec/proto/v0.2.2) (2026-12-21)


### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.2.1](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.2.0...httpx/codec/proto/v0.2.1) (2026-11-23)


### Bug Fixes

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a)), refs [#240](https://github.com/ashtonian/pkg/issues/240)

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/codec/proto/v0.1.0...httpx/codec/proto/v0.2.0) (2026-11-06)

### Dependencies

* Require released HTTPx v0.2.0 and Protobuf v1.36.12, with `golang.org/x/time` v0.16.0. The codec API and implementation are unchanged.

## 0.1.0 (2026-10-15)


### Features

* **httpx:** promote hardened HTTP client and optional modules ([#14](https://github.com/ashtonian/pkg/issues/14)) ([1e95674](https://github.com/ashtonian/pkg/commit/1e95674d053b6904ba1459f07e44815028da0d9f))


### Bug Fixes

* **httpx:** preserve cache cancellation and correct capability claims ([#19](https://github.com/ashtonian/pkg/issues/19)) ([fdfe4d0](https://github.com/ashtonian/pkg/commit/fdfe4d0d54cced179d6de3fe67966def8192b9e9))
