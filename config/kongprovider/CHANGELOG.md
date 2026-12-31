# Changelog

## [0.12.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.12.0...config/kongprovider/v0.12.1) (2026-12-31)


### Bug Fixes

* **kongprovider:** copy configs with config.Clone, not config's internal package ([#871](https://github.com/ashtonian/pkg/issues/871)) ([3652fce](https://github.com/ashtonian/pkg/commit/3652fcefd0036f6188a16e9952d47e5e5ad40793)), refs [#851](https://github.com/ashtonian/pkg/issues/851)

## [0.12.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.11.2...config/kongprovider/v0.12.0) (2026-12-31)


### Features

* **kongprovider:** declare a command's config with a Bound field ([#862](https://github.com/ashtonian/pkg/issues/862)) ([b228965](https://github.com/ashtonian/pkg/commit/b2289657cf26ace0d8e1c4a0d46cac3d788d0d4c)), refs [#851](https://github.com/ashtonian/pkg/issues/851)

## [0.11.2](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.11.1...config/kongprovider/v0.11.2) (2026-12-31)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.11.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.11.0...config/kongprovider/v0.11.1) (2026-12-27)


### Bug Fixes

* **kongprovider:** UsageFlags lists every flag that writes a key, in the CLI's order ([#827](https://github.com/ashtonian/pkg/issues/827)) ([e4bd3a5](https://github.com/ashtonian/pkg/commit/e4bd3a5c8209e1442e7f046e123f357df1ca3e88)), refs [#823](https://github.com/ashtonian/pkg/issues/823)

## [0.11.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.10.0...config/kongprovider/v0.11.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **kongprovider:** this module now requires config v0.20.0. Coming from config v0.18.0, rename koanf tags to config and pass reload.New its logger; the config changelog lists the rest.

### Bug Fixes

* **kongprovider:** the start of a CLI costs in proportion to its flags ([#818](https://github.com/ashtonian/pkg/issues/818)) ([08da4f0](https://github.com/ashtonian/pkg/commit/08da4f0c55ac0e8f3aa41dc8fa088fec51e41550)), refs [#759](https://github.com/ashtonian/pkg/issues/759)

## [0.10.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.9.0...config/kongprovider/v0.10.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **config:** the struct tag koanf:"..." is now config:"...", and a field tagged koanf alone fails with ErrSchema. Rename it in every config struct, then run the tests. The command is safe to run twice; leave out structs that koanf itself decodes, or give those both tags. `grep -rl 'koanf:"' --include='*.go' . | xargs perl -pi -e 's/\bkoanf:"/config:"/g'`
* **config:** reload.New and reload.NewFunc take a *slog.Logger after the loader or load function, and a nil one fails with ErrOption. reload.WithLogger is gone: pass its logger there. A load without config.WithLogger logs nothing instead of writing to slog.Default(). With kongprovider, a command that uses LoadReloader or BindReloader needs config.WithLogger among its options. For silence, pass slog.New(slog.DiscardHandler).
* **config:** a variable under the WithEnvPrefix prefix that names no key fails the load with ErrValidation. Claim the variables other programs read under the prefix with WithVariablesOf, WithKnownVariables or WithVariableFilter, or accept every one with WithAllowUnknownKeys. In Kubernetes, a Service named like the prefix sets such variables in its namespace's pods unless they set enableServiceLinks to false.

### Features

* **config:** name the struct tag config ([#719](https://github.com/ashtonian/pkg/issues/719)) ([2a0dc78](https://github.com/ashtonian/pkg/commit/2a0dc78c50deac263e22523b665e3750e3dbf09d))


### Bug Fixes

* **config:** an unknown environment variable fails the load ([#716](https://github.com/ashtonian/pkg/issues/716)) ([92468b6](https://github.com/ashtonian/pkg/commit/92468b6eb40892f6ec1cad697fb2507336680f44))
* **config:** log only to a logger that was given ([#718](https://github.com/ashtonian/pkg/issues/718)) ([1617455](https://github.com/ashtonian/pkg/commit/1617455f5a4eeba7eae2b325198cbd7b29bbe034))

## [0.9.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.8.0...config/kongprovider/v0.9.0) (2026-12-23)


### ⚠ BREAKING CHANGES

* **config:** the names that print or document a config leave config for config/inspect, and the reloader's leave it for config/reload. config needs config/kongprovider v0.9.0 or later, whose signatures use the new names; upgrade both together.
    - **Moved to `config/inspect`, spelled as they were:** `FormatTable`, `FormatJSON`, `FormatYAML`, `FormatEnv`, `FormatMarkdown`, `JSONSchemaDraft`, `PrintOption`, `UsageEntry`, `UsageBounds`, `WithFormat`, `WithWriter`, `WithFallbackEnvPrefixes`, `WithUsageColumn`, `WithSortByName`, `WithIncludeDescriptions`, `PrintRedacted`, `PrintEnv`, `PrintExplain`, `PrintUsage`, `Usage`, `PrintTemplate`, `JSONSchema`, `RedactedMap`, `RedactedMapChecked`, `RedactedTree`, `RedactedTreeChecked`, `Tree` and `TreeFunc`.
    - **`PrintExplain` takes the config and its provenance** in place of a snapshot: `inspect.PrintExplain(snap.Config, snap.Provenance)`.
    - **Moved to `config/reload` and renamed:** `NewReloader` to `New`, `NewReloaderFunc` to `NewFunc`, `ReloadOption` to `Option`, `ReloadStats` to `Stats`, `ReloadResult` to `Result`, `ReloadEvent` to `Event`, `WithOnReloadSuccess` to `WithOnSuccess`, `WithOnReloadError` to `WithOnError`, `WithSignalReload` to `WithSignal`, `WithReloadLogger` to `WithLogger`, `WithReloadTags` to `WithTags`, `WithReloadTagChecks` to `WithTagChecks`, `ErrReload` to `ErrFailed`, `ErrReloadInProgress` to `ErrInProgress`, `ErrReloaderStopped` to `ErrStopped` and `ErrReloaderRunning` to `ErrRunning`.
    - **Moved to `config/reload`, spelled as they were:** `Reloader`, `Applier`, `ApplyEvent`, `ApplyResult`, `ApplierStatus`, `ApplyOutcome`, `ApplyError`, `ApplierFailure`, `AbandonedApplyError`, `ErrApply`, `TriggerInitial`, `TriggerManual`, `TriggerFileChange`, `TriggerPoll`, `TriggerSignal`, `TriggerSourceChanged`, `DefaultFileWatchDebounce`, `WithFileWatch`, `WithWatchedFiles`, `WithPollInterval` and `WithApplier`.
    - **`reload.New` takes a loader** where `NewReloader` took load options: `reload.New(ctx, config.NewLoader[T](loadOpts...), opts...)`. `NewLoaderReloader` is deleted; it is `reload.New`.
    - **`WithProvenance` is a load option:** give it to `config.NewLoader`, not to the reloader.
    - **A reloader's snapshot is `reload.Snapshot`.** `config.Snapshot`, which `LoadSnapshot` returns, keeps `Config`, `UnknownKeys`, `Provenance` and `Shadowed`, and no longer encodes `generation` and `stats`.

### Features

* **config:** print from config/inspect and reload from config/reload alone ([#673](https://github.com/ashtonian/pkg/issues/673)) ([5be2390](https://github.com/ashtonian/pkg/commit/5be2390444a380ec3b1368f0e9e53ca1ba849fba))

## [0.8.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.7.1...config/kongprovider/v0.8.0) (2026-12-23)


### Features

* **config:** take koanf's providers and parsers without its core ([#661](https://github.com/ashtonian/pkg/issues/661)) ([5c7a4b6](https://github.com/ashtonian/pkg/commit/5c7a4b61873d60d9e92a72bbca7fa4396227c62e))

## [0.7.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.7.0...config/kongprovider/v0.7.1) (2026-12-21)


### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.7.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.6.1...config/kongprovider/v0.7.0) (2026-12-20)


### Features

* **kongprovider:** wire each command's own config with Commands ([#649](https://github.com/ashtonian/pkg/issues/649)) ([cfc6232](https://github.com/ashtonian/pkg/commit/cfc6232a09a85828e039cac6f3551b7171572f64)), refs [#626](https://github.com/ashtonian/pkg/issues/626)

## [0.6.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.6.0...config/kongprovider/v0.6.1) (2026-11-23)


### Bug Fixes

* **kongprovider:** copies of flag values and the startup config own what embedded sections promote ([#367](https://github.com/ashtonian/pkg/issues/367)) ([3e10435](https://github.com/ashtonian/pkg/commit/3e1043576635f630b874b574d7394f0cec5839c2)), refs [#306](https://github.com/ashtonian/pkg/issues/306)

## [0.6.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.5.0...config/kongprovider/v0.6.0) (2026-11-19)


### Features

* **kongprovider:** add each key's flag to config usage tables ([#193](https://github.com/ashtonian/pkg/issues/193)) ([31469d5](https://github.com/ashtonian/pkg/commit/31469d5dc669d08338e1389b7083c4bf1a348cdd))


### Bug Fixes

* **kongprovider:** keep list flag elements as config keeps a split list ([#193](https://github.com/ashtonian/pkg/issues/193)) ([9022990](https://github.com/ashtonian/pkg/commit/9022990d7af1782ee4c69d7b895747722c1e3dab))

## [0.5.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.4.0...config/kongprovider/v0.5.0) (2026-11-13)


### Features

* **kongprovider:** show code defaults in flag help ([#183](https://github.com/ashtonian/pkg/issues/183)) ([2fc322b](https://github.com/ashtonian/pkg/commit/2fc322beea3a35a9a3b41b96820f4e44101d12a5))

## [0.4.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.3.0...config/kongprovider/v0.4.0) (2026-11-13)


### Features

* **kongprovider:** load the config before Kong validates ([#179](https://github.com/ashtonian/pkg/issues/179)) ([3fa1558](https://github.com/ashtonian/pkg/commit/3fa1558fc0f8e4d58ac7abf0bec0d35d495afb28)), closes [#176](https://github.com/ashtonian/pkg/issues/176)

## [0.3.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.2.1...config/kongprovider/v0.3.0) (2026-11-11)


### ⚠ BREAKING CHANGES

* **kongprovider:** name every prefix's variables in flag help ([#174](https://github.com/ashtonian/pkg/issues/174)): HelpFromConfig takes variadic prefixes. Calls with one prefix compile unchanged; function values of the former type do not.

### Features

* **kongprovider:** name every prefix's variables in flag help ([#174](https://github.com/ashtonian/pkg/issues/174)) ([cb59c85](https://github.com/ashtonian/pkg/commit/cb59c855df89b2ecf9a5456cc6b5bbd66d2b804d))

## [0.2.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.2.0...config/kongprovider/v0.2.1) (2026-10-18)


### Bug Fixes

* **kongprovider:** match flags once and reject ambiguous destinations ([ac8d760](https://github.com/ashtonian/pkg/commit/ac8d760075384f6c966ab4c52c07adf819ab6e2a))

## [0.2.0](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.1.2...config/kongprovider/v0.2.0) (2026-10-18)


### ⚠ BREAKING CHANGES

* **kongprovider:** kongprovider now requires Go 1.27 or later.

### Bug Fixes

* **kongprovider:** validate config schemas before mapping flags ([71c2b55](https://github.com/ashtonian/pkg/commit/71c2b55652f6ffec7c76076699c9b8a3f059a6c7))

## [0.1.2](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.1.1...config/kongprovider/v0.1.2) (2026-10-14)


### Bug Fixes

* **kongprovider:** HelpFromConfig leaves env tags to the config package ([2b7acdf](https://github.com/ashtonian/pkg/commit/2b7acdf011817fbe51616777f3ca132d61ae50b3))
* **kongprovider:** require config v0.3.0, which reads the env and sep tags ([35bae53](https://github.com/ashtonian/pkg/commit/35bae5314e194ef759fe0e10ea81ede9966b8828))

## [0.1.1](https://github.com/ashtonian/pkg/compare/config/kongprovider/v0.1.0...config/kongprovider/v0.1.1) (2026-10-14)


### Bug Fixes

* **kongprovider:** name no config type in the no-flag error, and document where Kong's tags differ ([87b0e9b](https://github.com/ashtonian/pkg/commit/87b0e9b4439b9e68051072e600fda14d752a5e58))

## 0.1.0 (2026-10-14)

First release as `github.com/ashtonian/pkg/config/kongprovider`: the Kong flags a user typed as `config`'s highest-precedence source, mapped to keys by the config field each flag writes, with flag help from the config struct.
