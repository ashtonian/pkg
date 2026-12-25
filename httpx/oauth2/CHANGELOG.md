# Changelog

## [0.3.2](https://github.com/ashtonian/pkg/compare/httpx/oauth2/v0.3.1...httpx/oauth2/v0.3.2) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons call the layer packages, and package httpx drops the names it forwarded to them ([#757](https://github.com/ashtonian/pkg/issues/757)) ([c5659d2](https://github.com/ashtonian/pkg/commit/c5659d27cb3e6c3086d9e8c064b68570f11750da))

## [0.3.1](https://github.com/ashtonian/pkg/compare/httpx/oauth2/v0.3.0...httpx/oauth2/v0.3.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons and examples require httpx v0.10.0 and use its typed-helper contract ([#743](https://github.com/ashtonian/pkg/issues/743)) ([5430305](https://github.com/ashtonian/pkg/commit/5430305ba564e49486062a438b8987bc69642d57))

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/oauth2/v0.2.0...httpx/oauth2/v0.3.0) (2026-12-21)


### ⚠ BREAKING CHANGES

* Source and Reacquire take the token endpoint's *http.Client as their first parameter, and a nil client is ErrInvalidConfig. An oauth2.HTTPClient value on request contexts is no longer read: pass that client to the constructor instead.

### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/oauth2/v0.1.0...httpx/oauth2/v0.2.0) (2026-11-28)


### ⚠ BREAKING CHANGES

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355))

### Features

* **httpx:** per-call codec negotiation, hedging trained on hedged requests, cache Lifecycle, MessagePack number fidelity ([#355](https://github.com/ashtonian/pkg/issues/355)) ([4e3cf4a](https://github.com/ashtonian/pkg/commit/4e3cf4aa8d5eb6a3082ccb3164ffbde1d7838b6a))

## 0.1.0 (2026-11-06)


### Features

* **oauth2:** adapt OAuth grants to shared token refresh ([54420fb](https://github.com/ashtonian/pkg/commit/54420fb1f45d6621eefbbb1c9d6398de59dae877))
