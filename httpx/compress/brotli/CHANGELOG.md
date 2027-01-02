# Changelog

## [0.4.3](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.4.2...httpx/compress/brotli/v0.4.3) (2027-01-02)


### Performance Improvements

* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))

## [0.4.2](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.4.1...httpx/compress/brotli/v0.4.2) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons call the layer packages, and package httpx drops the names it forwarded to them ([#757](https://github.com/ashtonian/pkg/issues/757)) ([c5659d2](https://github.com/ashtonian/pkg/commit/c5659d27cb3e6c3086d9e8c064b68570f11750da))

## [0.4.1](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.4.0...httpx/compress/brotli/v0.4.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons and examples require httpx v0.10.0 and use its typed-helper contract ([#743](https://github.com/ashtonian/pkg/issues/743)) ([5430305](https://github.com/ashtonian/pkg/commit/5430305ba564e49486062a438b8987bc69642d57))

## [0.4.0](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.3.0...httpx/compress/brotli/v0.4.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **httpx:** importing httpx/compress/brotli no longer registers br with httpx. Give each transport the compressor: httpx.WithCompressor(httpx.EncodingBrotli, brotli.New()), through httpx.WithCompression for NewClient and NewStandard. Compressor.WithLevel is removed, as is the httpx.WithBrotliLevel it served: use httpx.WithCompressor(httpx.EncodingBrotli, brotli.NewWithLevel(level)).

### Features

* **httpx:** codecs and compressors are passed where they are used; the registries are removed ([#737](https://github.com/ashtonian/pkg/issues/737)) ([2db536c](https://github.com/ashtonian/pkg/commit/2db536cdde75e3f39939528712115144f12b4423)), refs [#691](https://github.com/ashtonian/pkg/issues/691)

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.2.0...httpx/compress/brotli/v0.3.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355))

### Features

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a))

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/compress/brotli/v0.1.0...httpx/compress/brotli/v0.2.0) (2026-11-06)

### Dependencies

* Require released HTTPx v0.2.0 and Brotli v1.2.7, with `golang.org/x/time` v0.16.0. The compression API and implementation are unchanged.

## 0.1.0 (2026-10-15)


### Features

* **httpx:** promote hardened HTTP client and optional modules ([#14](https://github.com/ashtonian/pkg/issues/14)) ([1e95674](https://github.com/ashtonian/pkg/commit/1e95674d053b6904ba1459f07e44815028da0d9f))
