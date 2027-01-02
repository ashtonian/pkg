# Changelog

## [0.5.2](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.5.1...httpx/codec/msgpack/v0.5.2) (2027-01-02)


### Performance Improvements

* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))
* **httpx/codec/msgpack:** convert between JSON and MessagePack without a tree ([#923](https://github.com/ashtonian/pkg/issues/923)) ([0c50040](https://github.com/ashtonian/pkg/commit/0c5004076ad45989e5b4a3134474ce907e7e88b5)), refs [#915](https://github.com/ashtonian/pkg/issues/915)

## [0.5.1](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.5.0...httpx/codec/msgpack/v0.5.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons and examples require httpx v0.10.0 and use its typed-helper contract ([#743](https://github.com/ashtonian/pkg/issues/743)) ([5430305](https://github.com/ashtonian/pkg/commit/5430305ba564e49486062a438b8987bc69642d57))

## [0.5.0](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.4.1...httpx/codec/msgpack/v0.5.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **httpx:** importing httpx/codec/msgpack no longer registers Codec with httpx. Pass httpx.WithResponseCodecs(msgpack.Codec) to each typed helper call that decodes MessagePack; build the option once and reuse it for a client's calls. Replace httpx.RegisterCodec(msgpack.NativeCodec) with httpx.WithResponseCodecs(msgpack.NativeCodec) on the calls of a native peer.

### Features

* **httpx:** codecs and compressors are passed where they are used; the registries are removed ([#737](https://github.com/ashtonian/pkg/issues/737)) ([2db536c](https://github.com/ashtonian/pkg/commit/2db536cdde75e3f39939528712115144f12b4423)), refs [#691](https://github.com/ashtonian/pkg/issues/691)

## [0.4.1](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.4.0...httpx/codec/msgpack/v0.4.1) (2026-12-21)


### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.4.0](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.3.1...httpx/codec/msgpack/v0.4.0) (2026-12-17)


### Features

* **httpx:** decode native msgpack without registering a codec ([#609](https://github.com/ashtonian/pkg/issues/609)) ([205d15f](https://github.com/ashtonian/pkg/commit/205d15f76718ebb696022a257a8a4b02fa979115))

## [0.3.1](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.3.0...httpx/codec/msgpack/v0.3.1) (2026-12-16)


### Bug Fixes

* **httpx:** bound what msgpack's NativeCodec decodes ([#607](https://github.com/ashtonian/pkg/issues/607)) ([0592087](https://github.com/ashtonian/pkg/commit/0592087c5c3a9612ab5fe7791599a445ff187d8d))

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.2.0...httpx/codec/msgpack/v0.3.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* **httpx:** An integral MessagePack float, for example 1000.0 from another peer, no longer decodes into an integer field. Encoding a float-syntax literal that float64 cannot hold exactly now fails instead of rounding.

### Bug Fixes

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a)), refs [#270](https://github.com/ashtonian/pkg/issues/270)

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/codec/msgpack/v0.1.0...httpx/codec/msgpack/v0.2.0) (2026-11-06)

### Breaking changes

* The default `Codec` follows JSON field selection and value semantics, including custom JSON encoders. Select `NativeCodec` explicitly for native MessagePack tags, binary values and extensions.

### Features and fixes

* Preserve JSON names, omitted/private fields, string UUID/time representations and ordered duplicate members. Reject unrepresentable integers and excessive nesting ([#114](https://github.com/ashtonian/pkg/pull/114)).

## 0.1.0 (2026-10-15)


### Features

* **httpx:** promote hardened HTTP client and optional modules ([#14](https://github.com/ashtonian/pkg/issues/14)) ([1e95674](https://github.com/ashtonian/pkg/commit/1e95674d053b6904ba1459f07e44815028da0d9f))


### Bug Fixes

* **httpx:** preserve cache cancellation and correct capability claims ([#19](https://github.com/ashtonian/pkg/issues/19)) ([fdfe4d0](https://github.com/ashtonian/pkg/commit/fdfe4d0d54cced179d6de3fe67966def8192b9e9))
