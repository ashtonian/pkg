# Changelog

## [0.3.0](https://github.com/ashtonian/pkg/compare/process/v0.2.0...process/v0.3.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **process:** New fails outside Linux and macOS, where only Run did. The Result of a run that starts nothing has ExitCode -1 and is no longer the zero Result. A start failure's text begins with "execute &lt;name&gt;" as every other failure's does.

### Features

* **process:** say why a run failed, and how the command ended ([#858](https://github.com/ashtonian/pkg/issues/858)) ([0c75af5](https://github.com/ashtonian/pkg/commit/0c75af504aaad091c74367111f7b3e003aca1708)), refs [#854](https://github.com/ashtonian/pkg/issues/854)


### Bug Fixes

* give WithOnError the reload's context, and correct deadlines, lock files and dropped logs ([#856](https://github.com/ashtonian/pkg/issues/856)) ([0650db5](https://github.com/ashtonian/pkg/commit/0650db539de59f83b1086073983f8993b7426483)), refs [#854](https://github.com/ashtonian/pkg/issues/854)

## [0.2.0](https://github.com/ashtonian/pkg/compare/process/v0.1.2...process/v0.2.0) (2026-12-27)


### Features

* **process:** Command.Output follows a command while it runs ([#837](https://github.com/ashtonian/pkg/issues/837)) ([0f6a0f2](https://github.com/ashtonian/pkg/commit/0f6a0f2664a3024d99fb8f40b4a84b963d2effe6)), refs [#825](https://github.com/ashtonian/pkg/issues/825)

## [0.1.2](https://github.com/ashtonian/pkg/compare/process/v0.1.1...process/v0.1.2) (2026-12-26)


### Bug Fixes

* **process:** Run starts nothing for a context that has already ended ([#793](https://github.com/ashtonian/pkg/issues/793)) ([3ed566c](https://github.com/ashtonian/pkg/commit/3ed566c60c96df41fc712845b0eb1e0592898056))

## [0.1.1](https://github.com/ashtonian/pkg/compare/process/v0.1.0...process/v0.1.1) (2026-12-21)


### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## 0.1.0 (2026-11-08)


### Features

* **process:** share bounded processes and durable controller state ([#130](https://github.com/ashtonian/pkg/issues/130)) ([69a9cf7](https://github.com/ashtonian/pkg/commit/69a9cf7ea3c76c3f3f78f6d2f6f6d45a5f4c79d7))
* **process:** share subprocess supervision and durable controller state ([55e0844](https://github.com/ashtonian/pkg/commit/55e084431c33f3f36d682a71ff90a561aa65fe49))
