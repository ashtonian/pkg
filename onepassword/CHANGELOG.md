# Changelog

## [0.3.0](https://github.com/ashtonian/pkg/compare/onepassword/v0.2.0...onepassword/v0.3.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **config:** the struct tag koanf:"..." is now config:"...", and a field tagged koanf alone fails with ErrSchema. Rename it in every config struct, then run the tests. The command is safe to run twice; leave out structs that koanf itself decodes, or give those both tags. `grep -rl 'koanf:"' --include='*.go' . | xargs perl -pi -e 's/\bkoanf:"/config:"/g'`

### Features

* **config:** name the struct tag config ([#719](https://github.com/ashtonian/pkg/issues/719)) ([2a0dc78](https://github.com/ashtonian/pkg/commit/2a0dc78c50deac263e22523b665e3750e3dbf09d))

## [0.2.0](https://github.com/ashtonian/pkg/compare/onepassword/v0.1.0...onepassword/v0.2.0) (2026-12-21)


### Features

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## 0.1.0 (2026-11-08)


### Features

* **onepassword:** share bounded native vault observations ([#137](https://github.com/ashtonian/pkg/issues/137)) ([febbdea](https://github.com/ashtonian/pkg/commit/febbdeaa268a268cf1d5a6e2bfaf2fbacdbda829))


### Bug Fixes

* **onepassword:** bound complete selected-item observations across batches ([2d9a109](https://github.com/ashtonian/pkg/commit/2d9a109944c7e18c3ef1257969d15e0d63b2229a))
