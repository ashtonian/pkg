# Changelog

## [0.4.1](https://github.com/ashtonian/pkg/compare/httpx/metrics/prometheus/v0.4.0...httpx/metrics/prometheus/v0.4.1) (2027-01-02)


### Performance Improvements

* fewer allocations and header scans in httpx and config ([#928](https://github.com/ashtonian/pkg/issues/928)) ([4d4f67f](https://github.com/ashtonian/pkg/commit/4d4f67fc7985a8a3b48c6d638469d48b305b3fe2))
* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))

## [0.4.0](https://github.com/ashtonian/pkg/compare/httpx/metrics/prometheus/v0.3.0...httpx/metrics/prometheus/v0.4.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **httpx:** retry.Hook, and metrics.Hook with it, has a new method OnAttempt; embed metrics.BaseHook to go without it. Cache keys of URLs with a userinfo or a credential in the query change, so what a persistent store holds for them is fetched again.

### Features

* **httpx:** place a caller's layer, bound a shutdown and follow the caller's timeout ([#863](https://github.com/ashtonian/pkg/issues/863)) ([b669b4a](https://github.com/ashtonian/pkg/commit/b669b4a21116931fc2db8207a157176076547397)), refs [#850](https://github.com/ashtonian/pkg/issues/850)

## [0.3.0](https://github.com/ashtonian/pkg/compare/httpx/metrics/prometheus/v0.2.0...httpx/metrics/prometheus/v0.3.0) (2026-12-31)


### Features

* **httpx:** limit.WithServerPause holds an origin's requests back after a 429 ([#849](https://github.com/ashtonian/pkg/issues/849)) ([af7299a](https://github.com/ashtonian/pkg/commit/af7299a37169db79d53ae85c45dc7c4e6c8b642c)), refs [#843](https://github.com/ashtonian/pkg/issues/843)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.2.0](https://github.com/ashtonian/pkg/compare/httpx/metrics/prometheus/v0.1.1...httpx/metrics/prometheus/v0.2.0) (2026-12-27)


### Features

* **httpx/metrics/prometheus:** httpx_rate_wait_seconds measures the waits for a rate limiter token ([#839](https://github.com/ashtonian/pkg/issues/839)) ([2bd43ad](https://github.com/ashtonian/pkg/commit/2bd43ad30c218d1a1a6511856ae41f88e84b675b)), refs [#824](https://github.com/ashtonian/pkg/issues/824)

## [0.1.1](https://github.com/ashtonian/pkg/compare/httpx/metrics/prometheus/v0.1.0...httpx/metrics/prometheus/v0.1.1) (2026-12-25)


### Bug Fixes

* **httpx:** the add-ons call the layer packages, and package httpx drops the names it forwarded to them ([#757](https://github.com/ashtonian/pkg/issues/757)) ([c5659d2](https://github.com/ashtonian/pkg/commit/c5659d27cb3e6c3086d9e8c064b68570f11750da))

## 0.1.0 (2026-12-24)


### Features

* **httpx/metrics/prometheus:** Prometheus metrics for an httpx client ([#742](https://github.com/ashtonian/pkg/issues/742)) ([cdfd3b2](https://github.com/ashtonian/pkg/commit/cdfd3b296e92e4420e804a9c514b8bde883dee7d)), refs [#692](https://github.com/ashtonian/pkg/issues/692)
