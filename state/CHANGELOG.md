# Changelog

## [0.5.1](https://github.com/ashtonian/pkg/compare/state/v0.5.0...state/v0.5.1) (2027-01-02)


### Performance Improvements

* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))

## [0.5.0](https://github.com/ashtonian/pkg/compare/state/v0.4.1...state/v0.5.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **state:** the functions that took a path or an os.Root are methods of Dir. Open one with OpenDir(filepath.Dir(file)) or NewDir(root), set its bound with WithMaxBytes, and drop the At suffix, the root and the bound: WriteJSONAt becomes Dir.WriteJSON, ReadFileAt becomes Dir.ReadBytes, SyncRoot becomes Dir.Sync, and LockFile and LockFileWait become Dir.Lock and Dir.LockWait. ReadFile keeps its path and bound. A JSON read by path that must follow a symlink decodes ReadFile's bytes itself.

### Features

* **state:** put the reads, writes and locks on a Dir ([#857](https://github.com/ashtonian/pkg/issues/857)) ([3a2019b](https://github.com/ashtonian/pkg/commit/3a2019b2d7b26b4bdc4449dc115be344a9e57750)), refs [#853](https://github.com/ashtonian/pkg/issues/853)


### Bug Fixes

* give WithOnError the reload's context, and correct deadlines, lock files and dropped logs ([#856](https://github.com/ashtonian/pkg/issues/856)) ([0650db5](https://github.com/ashtonian/pkg/commit/0650db539de59f83b1086073983f8993b7426483)), refs [#853](https://github.com/ashtonian/pkg/issues/853)

## [0.4.1](https://github.com/ashtonian/pkg/compare/state/v0.4.0...state/v0.4.1) (2026-12-27)


### Bug Fixes

* **state:** two callers can create a lock file at once on macOS ([#836](https://github.com/ashtonian/pkg/issues/836)) ([7080f84](https://github.com/ashtonian/pkg/commit/7080f842b782d38c3eb6d26cc4bfe56ebf655d5d)), refs [#830](https://github.com/ashtonian/pkg/issues/830)

## [0.4.0](https://github.com/ashtonian/pkg/compare/state/v0.3.0...state/v0.4.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* **state:** a process killed mid-write now leaves a `.state-*` file, where it left `.ops-state-*`. Cleanup that matches the old name must match both until files from earlier versions are gone.
* **state:** WriteJSON takes maxBytes before the value and is no longer unbounded. WriteJSONBounded is now WriteJSON, and CreateJSONBounded is now CreateJSON, with the same arguments. LockFile returns a *Lock in place of an *os.File: a lock lasts until Close or the end of the process, even when nothing refers to it. The text of size, file type, name, bound, decode and lock errors has changed, and an ErrLocked error no longer matches syscall.EWOULDBLOCK.

### Features

* **state:** every read and write has a path and a rooted form with one bound, and a lock is a Lock ([#801](https://github.com/ashtonian/pkg/issues/801)) ([60bf14e](https://github.com/ashtonian/pkg/commit/60bf14e4a3b9110995f5bce2e5a131dc5a6e80ae))
* **state:** temporary files are named .state-*, not .ops-state-* ([#812](https://github.com/ashtonian/pkg/issues/812)) ([173bb14](https://github.com/ashtonian/pkg/commit/173bb14e3c637614fd99da35357fa7dbc69a7b5a)), refs [#779](https://github.com/ashtonian/pkg/issues/779)


### Bug Fixes

* **state:** a context that ends after a write is published no longer fails it ([#794](https://github.com/ashtonian/pkg/issues/794)) ([adc0e13](https://github.com/ashtonian/pkg/commit/adc0e133003fa52d13393c7faf2ecd590c9cd2f3))

## [0.3.0](https://github.com/ashtonian/pkg/compare/state/v0.2.1...state/v0.3.0) (2026-12-21)


### ⚠ BREAKING CHANGES

* JSONDigest returns an error for a document with duplicate member names, invalid UTF-8 or an unpaired surrogate escape, which it hashed before.

### Features

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.2.1](https://github.com/ashtonian/pkg/compare/state/v0.2.0...state/v0.2.1) (2026-12-02)


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))

## [0.2.0](https://github.com/ashtonian/pkg/compare/state/v0.1.0...state/v0.2.0) (2026-11-08)


### Features

* **state:** share bounded raw reads through directory handles ([1cc08be](https://github.com/ashtonian/pkg/commit/1cc08be758adbbfe9611192d6ae98fa5849855bf))
* **state:** share bounded raw reads through directory handles ([#133](https://github.com/ashtonian/pkg/issues/133)) ([0079aee](https://github.com/ashtonian/pkg/commit/0079aeec5f6693fad8d6a3c278bda0b8fd7f0ef7))

## 0.1.0 (2026-11-08)


### Features

* **process:** share bounded processes and durable controller state ([#130](https://github.com/ashtonian/pkg/issues/130)) ([69a9cf7](https://github.com/ashtonian/pkg/commit/69a9cf7ea3c76c3f3f78f6d2f6f6d45a5f4c79d7))
* **process:** share subprocess supervision and durable controller state ([55e0844](https://github.com/ashtonian/pkg/commit/55e084431c33f3f36d682a71ff90a561aa65fe49))


### Bug Fixes

* **state:** reject special files before bounded document reads ([030086c](https://github.com/ashtonian/pkg/commit/030086c8d3999958b1aada565059c4a7900194be))
