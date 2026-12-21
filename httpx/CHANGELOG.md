# Changelog

## [0.9.0](https://github.com/ashtonian/pkg/compare/httpx/v0.8.0...httpx/v0.9.0) (2026-12-21)


### ⚠ BREAKING CHANGES

* CompressionTransport.Pool and CompressionTransport.Encodings are no longer exported. Pass WithCompressionPool and WithEncodings to NewCompressionTransport instead of assigning the fields.

### Features

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.8.0](https://github.com/ashtonian/pkg/compare/httpx/v0.7.1...httpx/v0.8.0) (2026-12-16)


### Features

* **httpx:** support HTTP QUERY with opt-in response caching ([#601](https://github.com/ashtonian/pkg/issues/601)) ([3ccaeec](https://github.com/ashtonian/pkg/commit/3ccaeec5e1340a0a1c795150cec9af3392263e91)), refs [#593](https://github.com/ashtonian/pkg/issues/593)

## [0.7.1](https://github.com/ashtonian/pkg/compare/httpx/v0.7.0...httpx/v0.7.1) (2026-12-14)


### Bug Fixes

* **quarry:** land the review's defect fixes: transactions, HTTP, clients and request bounds ([#590](https://github.com/ashtonian/pkg/issues/590)) ([6d6da26](https://github.com/ashtonian/pkg/commit/6d6da2661f2dc5233f91c686f685cac4ae269523))

## [0.7.0](https://github.com/ashtonian/pkg/compare/httpx/v0.6.1...httpx/v0.7.0) (2026-12-14)


### Features

* **httpx:** declare one request safe to replay with WithReplaySafe ([#580](https://github.com/ashtonian/pkg/issues/580)) ([c0dc2fe](https://github.com/ashtonian/pkg/commit/c0dc2fe0cac90e503ccc67b80bbef0903f2439b5))

## [0.6.1](https://github.com/ashtonian/pkg/compare/httpx/v0.6.0...httpx/v0.6.1) (2026-12-02)


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))

## [0.6.0](https://github.com/ashtonian/pkg/compare/httpx/v0.5.0...httpx/v0.6.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **httpx:** Repeated layer options apply in call order. Callers that depended on replacement should remove the earlier options or override the specific setting. Positional arguments still use the last value provided.

### Bug Fixes

* **httpx:** preserve independent options across repeated layer configuration ([#372](https://github.com/ashtonian/pkg/issues/372)) ([2b9c558](https://github.com/ashtonian/pkg/commit/2b9c558e0f50e362c49d30e2a4ddee42a1636637))

## [0.5.0](https://github.com/ashtonian/pkg/compare/httpx/v0.4.0...httpx/v0.5.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* **httpx:** A pointer T is no longer allocated before decoding. Get[*Item] on a JSON null returns nil, and a custom codec now receives a **Item. httpx/codec/proto accepts **pb.Message from this release on, so upgrade it together with httpx. A malformed Content-Type is ErrNoCodec on the success path rather than being decoded by the media type before its first semicolon.

### Features

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a)), refs [#342](https://github.com/ashtonian/pkg/issues/342) [#232](https://github.com/ashtonian/pkg/issues/232) [#343](https://github.com/ashtonian/pkg/issues/343) [#341](https://github.com/ashtonian/pkg/issues/341) [#344](https://github.com/ashtonian/pkg/issues/344) [#334](https://github.com/ashtonian/pkg/issues/334) [#333](https://github.com/ashtonian/pkg/issues/333) [#332](https://github.com/ashtonian/pkg/issues/332) [#336](https://github.com/ashtonian/pkg/issues/336) [#337](https://github.com/ashtonian/pkg/issues/337) [#338](https://github.com/ashtonian/pkg/issues/338) [#339](https://github.com/ashtonian/pkg/issues/339) [#340](https://github.com/ashtonian/pkg/issues/340)

## [0.4.0](https://github.com/ashtonian/pkg/compare/httpx/v0.3.0...httpx/v0.4.0) (2026-11-06)

### Features

- `WithDeferredAcquisition` lets a token source wait for a 401 before acquiring its first token, preserving eager acquisition by default.
- `TokenBinding.InitialAuth` supports origin-bound authentication while the token is empty. Bearer replay omits the initial provider's credentials. See [#119](https://github.com/ashtonian/pkg/pull/119); published consumer adoption remains tracked in [#58](https://github.com/ashtonian/pkg/issues/58).

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/v0.2.0...httpx/v0.3.0) (2026-11-06)

### Breaking changes

* `CacheStore` methods accept context and return errors. `BaseOption` is opaque; use `WithTransportSettings` for supported transport customization.

### Features

* Add dial-time egress policy with explicit trusted-prefix exceptions and proxy-bypass protection.
* Add context-aware token acquisition, shared cancellable refresh and one origin-bound replay of a replayable request after 401. The optional OAuth2 module is released separately.
* Preserve cancellation, invalidation ordering and acknowledged HTTP delivery with persistent cache errors and bounded failure observations.
* Decode bounded RFC 9457 problem details and raw extensions, with opt-in typed request errors.
* Apply a fail-closed URL logging policy to private paths, URL-valued headers and wrapped errors without changing live requests or caller errors ([#114](https://github.com/ashtonian/pkg/pull/114)).

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/v0.1.0...httpx/v0.2.0) (2026-10-24)


### Features

* **httpx:** expose bounded response cleanup observations ([a044233](https://github.com/ashtonian/pkg/commit/a04423332e0519a27e33c3269dc17a398a3f2b94)), closes [#69](https://github.com/ashtonian/pkg/issues/69)

## 0.1.0 (2026-10-15)


### Features

* **httpx:** promote hardened HTTP client and optional modules ([#14](https://github.com/ashtonian/pkg/issues/14)) ([1e95674](https://github.com/ashtonian/pkg/commit/1e95674d053b6904ba1459f07e44815028da0d9f))


### Bug Fixes

* **httpx:** center standard-client transport composition ([#17](https://github.com/ashtonian/pkg/issues/17)) ([931941d](https://github.com/ashtonian/pkg/commit/931941d8f59592e0b011a8d931401102cb141b6d))
* **httpx:** preserve cache cancellation and correct capability claims ([#19](https://github.com/ashtonian/pkg/issues/19)) ([fdfe4d0](https://github.com/ashtonian/pkg/commit/fdfe4d0d54cced179d6de3fe67966def8192b9e9))
