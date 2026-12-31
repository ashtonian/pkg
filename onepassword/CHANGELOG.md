# Changelog

## [0.5.0](https://github.com/ashtonian/pkg/compare/onepassword/v0.4.1...onepassword/v0.5.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **onepassword:** a policy that raised MaxNativeBytes so that Get could return more sets MaxGetBytes (max_get_bytes) as well. Its default is what MaxNativeBytes allowed, 16 MiB.

### Features

* **onepassword:** bound a stream and a call's total apart ([#859](https://github.com/ashtonian/pkg/issues/859)) ([98e5d7e](https://github.com/ashtonian/pkg/commit/98e5d7ee8d1c4668675ce4526847fda3a663d138)), refs [#855](https://github.com/ashtonian/pkg/issues/855)

## [0.4.1](https://github.com/ashtonian/pkg/compare/onepassword/v0.4.0...onepassword/v0.4.1) (2026-12-31)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.4.0](https://github.com/ashtonian/pkg/compare/onepassword/v0.3.0...onepassword/v0.4.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* **onepassword:** New no longer refuses a client without a runner: it runs op through a supervisor sized from the policy. The text of every error the package words itself has changed; the errors they match have not. Printing, logging or JSON-encoding a Field, or an Item that holds it, now shows [REDACTED] in place of the value, so code that encoded an Item to keep its values must copy Field.Value itself. A struct that embeds Field takes on its formatting and encoding methods.

### Features

* **onepassword:** ErrNotRunnable and ErrExit tell a missing op from one that failed ([#795](https://github.com/ashtonian/pkg/issues/795)) ([50a6101](https://github.com/ashtonian/pkg/commit/50a610196d52c684d825ffda4888ec86d905d9ba))
* **onepassword:** New runs op without a runner, errors name the call, and a printed Field withholds its value ([#799](https://github.com/ashtonian/pkg/issues/799)) ([edf6ce5](https://github.com/ashtonian/pkg/commit/edf6ce5accaf7a56b1aeb2876bba3b3b59e64b8a))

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
