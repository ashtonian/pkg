# Changelog

## [0.25.0](https://github.com/ashtonian/pkg/compare/config/v0.24.0...config/v0.25.0) (2027-01-02)


### ⚠ BREAKING CHANGES

* **config:** a map field set from a Go struct fails with ErrValidation. Give it a map.
* **config:** a list field set from a map that holds anything fails with ErrValidation. Write the map as an element, items: [{port: 80}].
* **config:** a map field set from a list that holds anything fails with ErrValidation. Write the entries as one map.
* **config:** a hook held as an any, which is what mapstructure's own constructors return, needs a type assertion to the function it is:  WithDecodeHook(hook.(func(reflect.Type, reflect.Type, any) (any, error))).
* **config:** errors.As no longer finds a *mapstructure.DecodeError in a load's error. Ask for a *config.DecodeError: its Key is the key in config's grammar, where DecodeError.Name was mapstructure's.

### Features

* **config:** decode with a plan compiled for each config type ([#930](https://github.com/ashtonian/pkg/issues/930)) ([1c31d7e](https://github.com/ashtonian/pkg/commit/1c31d7e9dada5dc8e73bb9387440d43ee54d16f9)), refs [#929](https://github.com/ashtonian/pkg/issues/929)


### Bug Fixes

* **config:** end a load when a named pipe's writer closes it on macOS ([#927](https://github.com/ashtonian/pkg/issues/927)) ([6a33ba3](https://github.com/ashtonian/pkg/commit/6a33ba33fe35de343f164e97b659374cdc771c32)), refs [#921](https://github.com/ashtonian/pkg/issues/921)
* refuse what cannot work when a client or loader is built, and keep two built from one value apart ([#918](https://github.com/ashtonian/pkg/issues/918)) ([6fe9638](https://github.com/ashtonian/pkg/commit/6fe9638e87ab17a4bbc19111a86f3f4eec89d9f9))


### Performance Improvements

* fewer allocations and header scans in httpx and config ([#928](https://github.com/ashtonian/pkg/issues/928)) ([4d4f67f](https://github.com/ashtonian/pkg/commit/4d4f67fc7985a8a3b48c6d638469d48b305b3fe2))
* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))

## [0.24.0](https://github.com/ashtonian/pkg/compare/config/v0.23.1...config/v0.24.0) (2026-12-31)


### ⚠ BREAKING CHANGES

* **config:** a section's Validate runs in every load, where only the config's own did. A config whose Validate calls its sections' runs them twice; drop those calls. An error a section returns has its key in front, so its text names keys from the section down.
* a reload.WithOnError callback takes the reload's context as its first parameter, before the trigger and the error.

### Features

* **config:** copy a config with Clone ([#865](https://github.com/ashtonian/pkg/issues/865)) ([89050c7](https://github.com/ashtonian/pkg/commit/89050c70859ab598e958e13863ca5ff42a897134)), refs [#851](https://github.com/ashtonian/pkg/issues/851)
* **config:** run the Validate method of every section ([#861](https://github.com/ashtonian/pkg/issues/861)) ([e326646](https://github.com/ashtonian/pkg/commit/e326646851978fc93bbb8b809273610926441ff7)), refs [#851](https://github.com/ashtonian/pkg/issues/851)
* **kongprovider:** declare a command's config with a Bound field ([#862](https://github.com/ashtonian/pkg/issues/862)) ([b228965](https://github.com/ashtonian/pkg/commit/b2289657cf26ace0d8e1c4a0d46cac3d788d0d4c)), refs [#851](https://github.com/ashtonian/pkg/issues/851)


### Bug Fixes

* give WithOnError the reload's context, and correct deadlines, lock files and dropped logs ([#856](https://github.com/ashtonian/pkg/issues/856)) ([0650db5](https://github.com/ashtonian/pkg/commit/0650db539de59f83b1086073983f8993b7426483)), refs [#851](https://github.com/ashtonian/pkg/issues/851)

## [0.23.1](https://github.com/ashtonian/pkg/compare/config/v0.23.0...config/v0.23.1) (2026-12-31)


### Bug Fixes

* bound breaker events, preserve cache and reload state, and align the guides ([#845](https://github.com/ashtonian/pkg/issues/845)) ([c3dfdeb](https://github.com/ashtonian/pkg/commit/c3dfdeb27c3cb5cfa03bf88273f95c1fde6dbaf9))

## [0.23.0](https://github.com/ashtonian/pkg/compare/config/v0.22.0...config/v0.23.0) (2026-12-28)


### Features

* **config:** reload.NewFrom starts a reloader from a load the program already made ([#841](https://github.com/ashtonian/pkg/issues/841)) ([b92d95d](https://github.com/ashtonian/pkg/commit/b92d95d90a53b7a09c2a439bccbb806219dd34f1)), refs [#831](https://github.com/ashtonian/pkg/issues/831)

## [0.22.0](https://github.com/ashtonian/pkg/compare/config/v0.21.0...config/v0.22.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **config:** an error for a panic in a provider, an entries function, WithEnviron's function, the secret populator, reload.NewFunc's function or an applier ends "panicked", without what the code panicked with. The entries "config reload success callback panicked" and "config reload error callback panicked" have a stack attribute in place of panic. Find the cause from the stack in the log entry.

### Bug Fixes

* **config:** a reload that keeps a spent pipe's file says so in the log ([#833](https://github.com/ashtonian/pkg/issues/833)) ([0d98d67](https://github.com/ashtonian/pkg/commit/0d98d67d5226d2ea47ccf6069f67f6decfcc5958)), refs [#821](https://github.com/ashtonian/pkg/issues/821)
* **config:** printing a field withholds a default that diagnostics may not show ([#826](https://github.com/ashtonian/pkg/issues/826)) ([86dbd22](https://github.com/ashtonian/pkg/commit/86dbd22534ce81aeb115ea25672b8dccee643d72)), refs [#819](https://github.com/ashtonian/pkg/issues/819)
* **config:** RedactText leaves a URL it has already redacted as it is ([#834](https://github.com/ashtonian/pkg/issues/834)) ([2a6f58f](https://github.com/ashtonian/pkg/commit/2a6f58fbe066370bb741b8268bcd9bee5de52411)), refs [#822](https://github.com/ashtonian/pkg/issues/822)
* **config:** RedactText redacts a URL inside another URL or joined to it ([#838](https://github.com/ashtonian/pkg/issues/838)) ([0ac8316](https://github.com/ashtonian/pkg/commit/0ac83164df6c61e52217596dbb64f88bf12b5867)), refs [#832](https://github.com/ashtonian/pkg/issues/832)
* **config:** what recovered code panicked with stays out of errors and logs ([#828](https://github.com/ashtonian/pkg/issues/828)) ([07e3675](https://github.com/ashtonian/pkg/commit/07e3675f799b765922971473821e68ca7e2da081)), refs [#820](https://github.com/ashtonian/pkg/issues/820)

## [0.21.0](https://github.com/ashtonian/pkg/compare/config/v0.20.0...config/v0.21.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **config:** a config path that is a pipe and yields no bytes now fails the load with ErrFileRead, where it loaded as an empty file.

### Bug Fixes

* **config:** a pipe that yields nothing fails a load, and a reload keeps what it held ([#815](https://github.com/ashtonian/pkg/issues/815)) ([5d5261b](https://github.com/ashtonian/pkg/commit/5d5261b09f80ba38fc49ce42ac062b727cae1ae5)), refs [#814](https://github.com/ashtonian/pkg/issues/814)

## [0.20.0](https://github.com/ashtonian/pkg/compare/config/v0.19.0...config/v0.20.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* **config:** a config file that holds more than 16 MiB now fails the load with ErrFileRead; raise the bound with WithMaxFileBytes. Loaded.FileDigest reports no digest for a config path that is not a regular file, and a reloader does not watch such a path.
* **config:** a panic in the caller's hooks, handlers or validation during Loaded.Reload, and so during a reloader's reload, is now returned as the reload's error, in the category of the stage that panicked, instead of passing through. A process that relied on that panic to end must act on the error, through reload.WithOnError or Stats().LastError. A first load panics as before.
* **config:** an automatic reload that runs for 30 seconds now fails with reload.ErrTimeout and keeps the previous config; set reload.WithReloadTimeout to a longer bound, or to zero for none. An automatic reload that failed with config.ErrSource, config.ErrSecretProvider or reload.ErrTimeout is now tried again after one second, doubling to one minute, and reports the new trigger "retry", a new value for a metric labelled by trigger; reload.WithRetry(0, 0) turns it off. config.Diagnose reports the new kind "timeout". A Provider's Read and ReadBytes now run on a goroutine of their own, and a load does not call a provider whose read for an earlier load has not returned.
* **config:** the texts of eight sentinel errors change, for anyone matching them in logs. ErrValidation: "configuration validation failed" is "config validation". reload.ErrFailed: "configuration reload failed" is "config reload". ErrFileRead: "failed to read configuration file" is "config file read". ErrFileParse: "configuration file could not be parsed" is "config file syntax". ErrPostLoad: "configuration post-load hook failed" is "config post-load hook". ErrSource: "configuration source failed to load" is "config source". reload.ErrApply: "configuration not fully applied" is "config apply". ErrSecretProvider: "secret provider error" is "config secret provider". The prefixes that named a sentinel's layer a second time are gone: "validating config: configuration validation failed: …" and "unmarshaling config: configuration validation failed: …" are "config validation: …"; "populating secrets: secret provider error: …" is "config secret provider: …"; "loading config file PATH: failed to read configuration file: …" is "config file read: …" and "loading config file PATH: configuration file could not be parsed: …" is "config file syntax: …", the cause naming the file in both; "configuration post-load hook failed: hook N: …" is "config post-load hook N: …". Match a sentinel with errors.Is, or config.Diagnose's Kind, rather than a text.
* **config:** a field that can hold text and whose key, alias tag or env tag has a credential word, on a Go field name that has none, is now sensitive: Upstream string tagged config:"api_token", alias:"old_password" or env:"DB_PASSWORD". Printers, diffs and reload results show [REDACTED] for it, Field.Sensitive reports true, and usage tables, starter files and the JSON Schema leave out its default. Nothing that was redacted starts printing. Tag such a field sensitive:"false" when it holds no secret.

### Features

* **config:** a load bounds the config file it reads and stops waiting for a pipe when its context ends ([#811](https://github.com/ashtonian/pkg/issues/811)) ([7a52a60](https://github.com/ashtonian/pkg/commit/7a52a60569659ed8545001f5a19af11eb666062c)), refs [#771](https://github.com/ashtonian/pkg/issues/771)
* **config:** an automatic reload ends at a deadline, and a failure that may pass is retried ([#808](https://github.com/ashtonian/pkg/issues/808)) ([cfd715a](https://github.com/ashtonian/pkg/commit/cfd715afd1f7c7b3fb8b1e6d9012345f342eb3c2)), refs [#772](https://github.com/ashtonian/pkg/issues/772)
* **config:** MatchTargets matches many configs against one index of targets ([#806](https://github.com/ashtonian/pkg/issues/806)) ([28319a5](https://github.com/ashtonian/pkg/commit/28319a5a13b9fbb187caef7b5fab11dbfdcf89eb)), refs [#759](https://github.com/ashtonian/pkg/issues/759)


### Bug Fixes

* **config:** a credential in a URL's query string is redacted by PrintRedacted, Diff and RedactText ([#791](https://github.com/ashtonian/pkg/issues/791)) ([be8a3bf](https://github.com/ashtonian/pkg/commit/be8a3bf074a5a4d451a39ab9a9f879a98412684a)), refs [#762](https://github.com/ashtonian/pkg/issues/762)
* **config:** a field whose key, alias or env variable names a credential is redacted ([#800](https://github.com/ashtonian/pkg/issues/800)) ([5152638](https://github.com/ashtonian/pkg/commit/5152638ccb3b1bf02b7ac19378900e34ddc157ba)), refs [#769](https://github.com/ashtonian/pkg/issues/769)
* **config:** a panic in a hook or in validation fails a reload instead of ending the process ([#809](https://github.com/ashtonian/pkg/issues/809)) ([9b2e787](https://github.com/ashtonian/pkg/commit/9b2e78740b0e3dd966bca2d59902a1c3ad25dd86)), refs [#773](https://github.com/ashtonian/pkg/issues/773)
* **config:** an error names its category once, without saying it failed ([#807](https://github.com/ashtonian/pkg/issues/807)) ([3ec802a](https://github.com/ashtonian/pkg/commit/3ec802a962a332d61699c2aa066e48386786b329)), refs [#777](https://github.com/ashtonian/pkg/issues/777)
* **config:** an OAuth callback's code in a URL's query string is redacted ([#797](https://github.com/ashtonian/pkg/issues/797)) ([19e3074](https://github.com/ashtonian/pkg/commit/19e30748249cf88d7ba214f1123131420072709b)), refs [#784](https://github.com/ashtonian/pkg/issues/784)

## [0.19.0](https://github.com/ashtonian/pkg/compare/config/v0.18.0...config/v0.19.0) (2026-12-24)


### ⚠ BREAKING CHANGES

* **config:** an unquoted integer in a YAML file is read by its field's type, as a quoted one is. port: 010 is 10, no longer 8; mode: 420 is mode 0420, no longer 0644; mode: 800 fails the load. Write a file mode in octal, as 0644 or 644. A nested key keeps its text: 010, 0x10, 1.10, True or a date is no longer the key YAML makes of it. JSON files load as before. inspect.Tree, TreeFunc and RedactedTree give an fs.FileMode as "0644", no longer as a number.
* **config:** the struct tag koanf:"..." is now config:"...", and a field tagged koanf alone fails with ErrSchema. Rename it in every config struct, then run the tests. The command is safe to run twice; leave out structs that koanf itself decodes, or give those both tags. `grep -rl 'koanf:"' --include='*.go' . | xargs perl -pi -e 's/\bkoanf:"/config:"/g'`
* **config:** reload.New and reload.NewFunc take a *slog.Logger after the loader or load function, and a nil one fails with ErrOption. reload.WithLogger is gone: pass its logger there. A load without config.WithLogger logs nothing instead of writing to slog.Default(). With kongprovider, a command that uses LoadReloader or BindReloader needs config.WithLogger among its options. For silence, pass slog.New(slog.DiscardHandler).
* **config:** a load whose config type has a secret tag that isn't ,optional fails with ErrSecretProvider when it has no WithSecretPopulator, Decode included. Add a populator, which a test can back with a map, or mark the tag ,optional to take the value from the sources. SecretsFrom fails on a secret tag inside a ,remain field.
* **config:** a variable under the WithEnvPrefix prefix that names no key fails the load with ErrValidation. Claim the variables other programs read under the prefix with WithVariablesOf, WithKnownVariables or WithVariableFilter, or accept every one with WithAllowUnknownKeys. In Kubernetes, a Service named like the prefix sets such variables in its namespace's pods unless they set enableServiceLinks to false.
* **config:** a key with nothing after it in a YAML config file no longer sets the zero value, and no longer makes a map entry. Write null to clear a value, or {} for a map entry that takes its defaults.
* **config:** a file, provider map or Decode input that loaded a changed value now fails with ErrValidation. Write a duration with its unit (`30s`), a bool as `true` or `false`, and quote digits, `true` and `false` meant for a string, a list of strings or a map's string values. A number out of its field's range, or with a fraction where the field is an integer, is refused. A json.Number no longer sets a time.Duration as nanoseconds. A WithDecodeHook hook still sees the value first and can keep a conversion.
* **config:** the keys and variables beneath a url.URL, such as api.host and APP_API_HOST, no longer exist, and a map set for one fails the load. Set the URL as text: api: https://example.com/v1, or APP_API.
* **config:** integer text with a leading zero is decimal, not octal, in values and in map keys; text for an fs.FileMode is octal without the zero; empty text for a number or a bool, and a float that is NaN or an infinity, fail the load.
* **config:** an environment variable set to nothing no longer sets zero, false, an empty string or an empty list; the default or a lower source's value stays. To empty a string or a list that has a default, set it in a file.
* **config:** a load refuses a config type with a config tag on an unexported field: export the field, drop the tag, or tag it koanf:"-". Functions that take the config type as a type parameter refuse a pointer to it, and Fields and DefaultsFromTags return nothing for one: pass the struct type.
* **config:** a YAML config file holding more than one document fails the load with ErrFileParse, an empty document after a trailing --- included. Give each document a file of its own and list them in WithFiles.

### Features

* **config:** export the YAML parser for providers of YAML bytes ([#732](https://github.com/ashtonian/pkg/issues/732)) ([d6eacce](https://github.com/ashtonian/pkg/commit/d6eacce2b67b93ce983a710ae3044e67d0af3800))
* **config:** name the struct tag config ([#719](https://github.com/ashtonian/pkg/issues/719)) ([2a0dc78](https://github.com/ashtonian/pkg/commit/2a0dc78c50deac263e22523b665e3750e3dbf09d))


### Bug Fixes

* **config:** a secret tag with no populator fails the load ([#717](https://github.com/ashtonian/pkg/issues/717)) ([a37654f](https://github.com/ashtonian/pkg/commit/a37654f2b0d368962dbd94d56cae1388be5caac7))
* **config:** an empty variable is not set, and a field's type reads number text ([#713](https://github.com/ashtonian/pkg/issues/713)) ([a2ad397](https://github.com/ashtonian/pkg/commit/a2ad397908322111ddbdb54bdba937fbc4883782))
* **config:** an empty YAML value sets nothing ([#715](https://github.com/ashtonian/pkg/issues/715)) ([98a589d](https://github.com/ashtonian/pkg/commit/98a589db44508c323602ac1cf2bd32d8f466af08))
* **config:** an unknown environment variable fails the load ([#716](https://github.com/ashtonian/pkg/issues/716)) ([92468b6](https://github.com/ashtonian/pkg/commit/92468b6eb40892f6ec1cad697fb2507336680f44))
* **config:** drop koanf from the module's requirements ([#708](https://github.com/ashtonian/pkg/issues/708)) ([e4316c2](https://github.com/ashtonian/pkg/commit/e4316c2e89495ddd75cbff177ac4b8707cfb1ad1))
* **config:** load url.URL and time.Location from text, and redact more credential names ([#714](https://github.com/ashtonian/pkg/issues/714)) ([733f960](https://github.com/ashtonian/pkg/commit/733f960cd0a0a64b47ab2f505f1e2a19811ffc76)), refs [#697](https://github.com/ashtonian/pkg/issues/697) [#698](https://github.com/ashtonian/pkg/issues/698)
* **config:** log only to a logger that was given ([#718](https://github.com/ashtonian/pkg/issues/718)) ([1617455](https://github.com/ashtonian/pkg/commit/1617455f5a4eeba7eae2b325198cbd7b29bbe034))
* **config:** name load mistakes that passed silently, and accept top-level x- keys ([#711](https://github.com/ashtonian/pkg/issues/711)) ([649f1fe](https://github.com/ashtonian/pkg/commit/649f1fe470fbf43508dba1c85e6e30d57737a69b)), refs [#699](https://github.com/ashtonian/pkg/issues/699) [#700](https://github.com/ashtonian/pkg/issues/700)
* **config:** read a YAML file's integers and keys as the text it writes ([#728](https://github.com/ashtonian/pkg/issues/728)) ([8e08c98](https://github.com/ashtonian/pkg/commit/8e08c98563a5244ae083528adf225fe2ffca5b49))
* **config:** redact a credential name whose acronym runs into its last word ([#722](https://github.com/ashtonian/pkg/issues/722)) ([cebb001](https://github.com/ashtonian/pkg/commit/cebb001740ed629a6cba7017c0d3edea71383b0e))
* **config:** refuse a number or bool its field cannot hold ([#712](https://github.com/ashtonian/pkg/issues/712)) ([5f6af80](https://github.com/ashtonian/pkg/commit/5f6af8050d77efd10dff1babbbbd166b3397e2ce))

## [0.18.0](https://github.com/ashtonian/pkg/compare/config/v0.17.0...config/v0.18.0) (2026-12-23)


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
* **config:** survive a source that panics, and watch a mounted directory ([#675](https://github.com/ashtonian/pkg/issues/675)) ([22d8b03](https://github.com/ashtonian/pkg/commit/22d8b0303822888a341fd159b37b7558bbb82ba5))

## [0.17.0](https://github.com/ashtonian/pkg/compare/config/v0.16.0...config/v0.17.0) (2026-12-23)


### ⚠ BREAKING CHANGES

* **config:** a field of interface type that a source or SetDefaults sets to a value such as a netip.Addr receives the value, not its text. A value whose MarshalText fails no longer fails the load or DecodeEdits, unless it is bound for a field of another struct type.

### Features

* **config:** add config/inspect, the printing API as its own package ([#667](https://github.com/ashtonian/pkg/issues/667)) ([2b43c93](https://github.com/ashtonian/pkg/commit/2b43c93360beb07bd4139373fb56ecfb87bd1141))
* **config:** add config/reload, the reloader as its own package ([#668](https://github.com/ashtonian/pkg/issues/668)) ([5b14047](https://github.com/ashtonian/pkg/commit/5b14047d727cf0c0f3111256f036cb5c562c1d2a))
* **config:** run a load again with Loader, and say what changed ([#666](https://github.com/ashtonian/pkg/issues/666)) ([1a1c7d3](https://github.com/ashtonian/pkg/commit/1a1c7d3cd65b5cadd04ebb3f190126e065c1e812))
* **config:** take koanf's providers and parsers without its core ([#661](https://github.com/ashtonian/pkg/issues/661)) ([5c7a4b6](https://github.com/ashtonian/pkg/commit/5c7a4b61873d60d9e92a72bbca7fa4396227c62e)), refs [#657](https://github.com/ashtonian/pkg/issues/657)

## [0.16.0](https://github.com/ashtonian/pkg/compare/config/v0.15.0...config/v0.16.0) (2026-12-21)


### Features

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.15.0](https://github.com/ashtonian/pkg/compare/config/v0.14.1...config/v0.15.0) (2026-12-20)


### Features

* **config:** claim another config type's variables with WithVariablesOf ([#647](https://github.com/ashtonian/pkg/issues/647)) ([fb889a4](https://github.com/ashtonian/pkg/commit/fb889a413385e97da50797678b846e98d0810492))

## [0.14.1](https://github.com/ashtonian/pkg/compare/config/v0.14.0...config/v0.14.1) (2026-12-02)


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))

## [0.14.0](https://github.com/ashtonian/pkg/compare/config/v0.13.1...config/v0.14.0) (2026-11-23)


### ⚠ BREAKING CHANGES

* **config:** A koanf:",remain" field's element type is checked as any field's type is. A misspelt tag key, or a tag value config cannot use, in it or in a remain element within it fails Load, Decode, CheckKey, reloaders, Diff and the generators with ErrSchema before any source is read, and raw inspection refuses one whose structure is invalid; config/v0.13.1 read none of a remain element type's tags.
* **config:** An applier prefix naming a map entry is spelled as CanonicalKey spells the key, so by_int["010"] owns the key Diff reports as by_int["8"]. A prefix naming an entry by text its key type does not read back as that key fails construction with ErrKey; config/v0.13.1 took a string-kind key type's prefix text as written.
* **config:** In config/v0.13.1 Tree, TreeFunc, RedactedTree, RedactedMap and PrintRedacted (table, JSON and YAML) walked declared fields only and omitted every key a koanf:",remain" field collects. They now show them. Tree nests each collected key and value as the source holds it, so the tree loads back. TreeFunc passes each key a non-sensitive remain field collects as a leaf with the remain field as its Field, its Sensitive set by its name as any key's is, and passes a sensitive remain field once, whole, at vault[*]: a map the policy returns sets keys of the section. RedactedTree, RedactedMap and PrintRedacted show a non-sensitive remain field's keys with their values redacted by the usual rules (plugins.foo=1, plugins.api_token=[REDACTED], plugins.endpoint=postgres://u:[REDACTED]@db/x) and a sensitive remain field as vault[*]=[REDACTED]; no value config/v0.13.1 showed is hidden or changed, and no key or value a sensitive remain field collects appears in redacted output.
* **config:** In config/v0.13.1 Diff, reloads and appliers did not see what a koanf:",remain" field collects: a Diff whose only differences were remain entries returned no changes, WithReloadTagChecks accepted a reload:"live" remain field with no applier, WithApplier refused the prefix plugins.foo ('plugins has no field "foo"'), LoadSnapshot's Provenance and PrintExplain had no row for a collected key, and Shadowed was empty when base and override both set plugins.foo. Each collected key is now a key of its section, compared after the section's fields by name, with the remain field as its Field (Path plugins[*]) and routed by the remain field's reload tag: reload checks fail with "live key plugins[*] has no applier", the prefix plugins.foo is accepted, Provenance and PrintExplain show plugins.foo with its source, and Shadowed lists plugins.foo. A sensitive remain field is compared whole: Diff reports one redacted change at vault[*], the one Change.Key that holds a pattern, provenance gives it one row at vault[*], Shadowed names only vault, and applier prefixes beneath it are refused as beneath a sensitive map.
* **config:** A koanf:",remain" field's sensitive and reload tags are checked as any field's: a remain field tagged sensitive other than "true" or "false", with an invalid reload class, or with a reload tag in a section type two keys share fails with ErrSchema. A validation error in a remain field's map names the key it collects (labels.eng(min=3)), or only its struct when the remain field is sensitive (vault(min)), where config/v0.13.1 named the struct with "(exact location unavailable)". A value under a key a map[string]any remain field collects merges as an interface field's: a struct that marshals to text, such as netip.Addr, set by a map source or WithDefaults decodes as its text where config/v0.13.1 decoded a zero value.
* **config:** A source that writes one entry of a map keyed by an integer, bool, float, time.Duration or text-method type under two spellings (by_int: {"010": a, "8": b}) fails the load with ErrValidation naming by_int["8"] (as "010" and "8"); config/v0.13.1 loaded one of the two, a or b, at random. The message for a field spelled two ways reads "set one key" where it read "set one field". A WithDecodeHook for such a key type receives a source's key as its key's text ("8", not "010") wherever the built-in decoding reads it, and as written only where the built-in decoding cannot.
* **config:** PrintRedacted, RedactedMap, Diff, the changes a reload reports and appliers receive, and validation failures name a key beneath an interface as a field wherever it can be one: extra.x, extra.l[0].y and tags["t"].u for Extra any and Tags map[string]any, where config/v0.13.1 wrote extra["x"], extra["l"][0]["y"] and tags["t"]["u"]. A key that cannot be a field stays quoted (extra["a.b"]). Code matching Change.Key or RedactedMap keys beneath an interface by the old spelling no longer matches.
* **config:** A struct field keyed "$" (koanf:"$") is refused with ErrSchema wherever its type's schema is read, where config/v0.13.1 read it as a key. A source key spelled "$" is named ["$"] in an unknown-key report.
* **config:** A map keyed by an integer, bool, float, time.Duration or a type with MarshalText and UnmarshalText (slog.Level, netip.Addr) is walked entry by entry, as a map keyed by strings is; config/v0.13.1 took it as one value. Diff, and the changes a reload reports and appliers receive, name each changed key inside an entry (by_int["80"].host, old h1, new h2), where v0.13.1 gave one change at by_int with [REDACTED] on both sides. An Applier prefix may name such an entry or a pattern beneath it (by_int["80"], by_int[*].port), which v0.13.1 refused as reaching beneath a map "whose keys are not compared one by one". The reload tags of the element's fields apply per entry: a change to by_int["80"].port tagged reload:"live" carries Field.Reload live beside a restart-tagged host, so WithReloadTags routes it live, where v0.13.1 reported one change at the map with the map field's class (restart when untagged). WithReloadTagChecks counts the element's live fields as live keys: a reloader with no applier owning by_int[*].port now fails construction ("live key by_int[*].port has no applier"), and one whose applier owns only by_int now builds, where v0.13.1 built the first and refused the second ("applier owns no live key"). FieldFor(`by_int["80"].host`) returns the element's field (path by_int[*].host, its own reload and sensitive tags), where v0.13.1 returned the map field. PrintRedacted, RedactedMap, Diff and PrintEnv show each entry's values and redact only what a sensitive tag or a credential-like field name or key covers; v0.13.1 printed every such map as one [REDACTED] value, whatever its tags, so values it hid (map[int]string{1: "x"} prints scalars["1"] x) are now shown, and a field tagged sensitive:"true" in the element is redacted per entry. Usage lists one row per element field (by_int[*].host, reload and sensitivity per field) instead of one row for the map. The JSON Schema gives such a map its element's schema as additionalProperties, x-reload and writeOnly per field, in place of {"type": "object", "x-config-type": ...}; neither version sets propertyNames. PrintTemplate writes the element's keys under a &lt;name&gt;: entry. PrintEnv names each entry's key and says no variable sets it, where v0.13.1 offered APP_BY_INT=, a variable no load could read. No variable sets such an entry in either version. A key unknown inside an entry is named in the key grammar, by_int["80"].bogus, where v0.13.1 wrote by_int[80].bogus, which ParseKey reads as an index. CheckKey and DecodeKey refuse a key no field of the element reads (by_int["80"].bogus) or whose entry text the decoder cannot read (by_int["080"]) as an Unknown *KeyError matching ErrKey, where v0.13.1 reported "invalid value for key" matching ErrValidation.
* **config:** WithInvalidEntries judges entries in the configuration every source makes, where v0.13.1 judged each entry alone against the defaults, Validate methods included. An entry is withheld only when, beside the entries the configuration does not fail at, it fails at a key it sets or at a key holding a value of it the merge keeps (a list it grows past its max, say), and only values that do not decode and the validator's field rules judge it. A failure at no key (a Validate method's error, a WithValidator error holding no field errors) and a failure at a key a higher source not using the option sets, with no entry's value kept beneath it, now withhold nothing: the load fails with them. An entry invalid against the defaults but valid in the final configuration, such as one that needs another source's value, is kept. report runs once every source is read rather than after each source's read, and not at all when a source fails to read. The defaults no longer have to validate before any source is read: the "invalid baseline for provider entry validation" failure is gone, and defaults nothing repairs fail the load on the final configuration. Entries that each pass beside the rest but break a rule together are kept and fail the load: with Min validate:"ltefield=Max", Max default 10, a file setting max: 50 and an override provider under WithInvalidEntries setting min: 20 and max: 15, v0.13.1 withheld min and loaded {Min: 0, Max: 15}; the load now fails on min(ltefield=max).
* **config:** A struct held in an array of one or more elements that a validate:"dive" reaches is checked as a struct held by value: a dive its own fields' types cannot take (keys after a dive on a slice, a dive on an int) fails every load, reload and key check with ErrSchema naming the field and the rule, before any source is read. config/v0.13.1 loaded such a config while the element's field was empty or nil, and panicked once it held something to walk. An undefined rule or a dive on an int in such an element, which panicked on every load at config/v0.13.1, is that ErrSchema too.
* **config:** A validate tag whose dive its field's type cannot take (dive on an int, keys after a dive on a slice, a third dive on a [][]int, a dive among the keys rules of a string-keyed map, a dive on a map's int elements), on a field the default validator reads on every validation, now fails every load, reload and key check with ErrSchema naming the field and the rule, before any source is read. config/v0.13.1 loaded such a config while the field was empty, nil, or zero beneath omitempty, panicked once it held something to walk, and failed a nil pointer field carrying the dive with ErrValidation. Remove the dive the type cannot take, or correct the tag. A config validated with WithValidator or loaded with WithSkipValidation is not checked.
* **config:** a struct that embeds a ForeignTagDeclarer no longer has its own fields' tag keys exempted by the embedded struct's list. Every checked entry point — a load, reloaders, CheckKey, the generators and checked redaction — refuses such a key on the embedding struct's fields with ErrSchema. Declare a ForeignTagKeys method on the embedding struct to list the keys its own fields carry.
* **config:** TreeFunc with a non-nil leaf callback returns ErrSchema, and no tree, for a type reaching a tag key that misspells one config reads. Fix the key, or list another library's key in the declaring struct's ForeignTagKeys method; Tree still exports such a type.
* **config:** A key inside a CheckKey or DecodeKey value that names nothing config reads (primary.bogus in primary = {"bogus": 1}) is now a *KeyError at that key with Unknown set, matching ErrKey, where config/v0.13.1 returned one at the edited key matching ErrValidation.
* **config:** A typed map keyed by string or by a predeclared integer type, and a typed section, that WithDefaults or a provider sets (a map[string]Server, a map[string]bool, a map[int]Server, a Server), and a map a Defaulter's SetDefaults sets that is keyed by a predeclared integer type or keyed by string and drops an entry its field's default tag sets (Labels `default:"a=1,b=2"` set to {c: 3}), replace what the layers beneath them set, as before. What a higher source sets beneath them key by key now merges into them instead of replacing them: a file, an environment variable naming a key beneath them (APP_LABELS_D), an override provider's map[string]any, a flag that sets one field of a section, and a key edit in CheckKey or DecodeKey. A file's `labels: {d: 4}` over that Defaulter's map now loads {c: 3, d: 4} where config/v0.13.1 loaded {d: 4}, and a file's `origins: {example.com: true}` over a default map[string]bool{"*": true} loads both entries. A higher source can add and change entries but no longer remove one; an entry set to null keeps its key at the element's zero value. To let a higher source narrow a default, give the default as a list, which a higher source replaces whole; treat an entry's zero value ("*": false) as absent; or set the map to null in one source and to the narrowed map in a source above it. A higher source's typed value still replaces them whole, as in config/v0.13.1: a flag that sets a whole map (kongprovider hands on Kong's typed map), a provider's typed map or section, and an environment variable that sets the whole map (APP_LABELS=d=4). A map keyed by a named type (slog.Level, time.Duration, or a string or integer type of the program's own) keeps its own keys and is replaced whole when WithDefaults or a provider sets it, and when SetDefaults sets one keyed by a named integer type or by a named string type that drops an entry its default tag sets, as in config/v0.13.1; one keyed by a named string type that SetDefaults only adds to merges with a higher source entry by entry, as in config/v0.13.1. A key edit in CheckKey or DecodeKey whose value is a map merges into what the layers beneath it set there key by key, as a file's map does, where config/v0.13.1 replaced it: with Host `default:"dflt" validate:"required"`, primary = {"port": 6} now checks as {Host: dflt, Port: 6} where config/v0.13.1 failed with ErrValidation.
* **config:** WithForeignTagKeys is removed; list the keys from a ForeignTagKeys() []string method on the struct declaring the field. A tag key that misspells one config reads (defualt, sensitve, envRef), unless the declaring struct lists it from ForeignTagKeys, is now refused with ErrSchema by every entry point that did not refuse it in config/v0.13.1: NewReloaderFunc; the populator SecretsFrom returns; Usage, PrintUsage, JSONSchema, PrintTemplate, PrintEnv, PrintExplain and Diff; PrintRedacted, RedactedMapChecked and RedactedTreeChecked; and RedactedMap and RedactedTree, which return nil. The generators write no output when they refuse. Usage and PrintUsage also return the ErrSchema a load returns for a malformed map default. Tree, TreeFunc without a callback, Fields, FieldsChecked, FieldFor, KeyOf, KeyOfValue, MatchFields and DefaultsFromTags still read the type, to diagnose it.
* **config:** A load whose context has ended returns an error that wraps ctx.Err() and its cause ("loading config abandoned: …") where config/v0.13.1 returned ctx.Err() itself, so compare it with errors.Is, not ==. A load whose context ends while its validator runs fails that way rather than with ErrValidation. NewReloaderFunc and NewReloader fail when their context has ended before the first load, or ends during it or the ApplyInitial appliers, where config/v0.13.1 published generation 1: the error wraps ctx.Err(), and is an *AbandonedApplyError naming the initial appliers that applied the configuration when any did.

### Features

* **config:** close the config review batch ([#359](https://github.com/ashtonian/pkg/issues/359)) ([0eeae29](https://github.com/ashtonian/pkg/commit/0eeae292367f3410f2a1be10d78f9f8fda829bbf)), refs [#318](https://github.com/ashtonian/pkg/issues/318) [#307](https://github.com/ashtonian/pkg/issues/307) [#308](https://github.com/ashtonian/pkg/issues/308) [#313](https://github.com/ashtonian/pkg/issues/313) [#312](https://github.com/ashtonian/pkg/issues/312) [#310](https://github.com/ashtonian/pkg/issues/310) [#306](https://github.com/ashtonian/pkg/issues/306) [#319](https://github.com/ashtonian/pkg/issues/319) [#311](https://github.com/ashtonian/pkg/issues/311) [#314](https://github.com/ashtonian/pkg/issues/314) [#309](https://github.com/ashtonian/pkg/issues/309) [#320](https://github.com/ashtonian/pkg/issues/320)

## [0.13.1](https://github.com/ashtonian/pkg/compare/config/v0.13.0...config/v0.13.1) (2026-11-22)


### Bug Fixes

* **config, parse:** error text leaves tag values out; config compiles a type once and checks reload tags on gowalker's declared-view walk; on gowalker v0.8.0 ([#349](https://github.com/ashtonian/pkg/issues/349)) ([f6a39ca](https://github.com/ashtonian/pkg/commit/f6a39ca1c551cfeeeeb625851c58161e700fd48d)), refs [#302](https://github.com/ashtonian/pkg/issues/302) [#303](https://github.com/ashtonian/pkg/issues/303) [#304](https://github.com/ashtonian/pkg/issues/304) [#305](https://github.com/ashtonian/pkg/issues/305) [#315](https://github.com/ashtonian/pkg/issues/315)

## [0.13.0](https://github.com/ashtonian/pkg/compare/config/v0.12.0...config/v0.13.0) (2026-11-22)


### ⚠ BREAKING CHANGES

* **parse:** document members on gowalker's WithJSONFields and misspelt tag keys refused; config on gowalker's matcher ([#300](https://github.com/ashtonian/pkg/issues/300))

### Features

* **parse:** document members on gowalker's WithJSONFields and misspelt tag keys refused; config on gowalker's matcher ([#300](https://github.com/ashtonian/pkg/issues/300)) ([35cc7f0](https://github.com/ashtonian/pkg/commit/35cc7f0911b70804f2db1960441780db1138cf63))

## [0.12.0](https://github.com/ashtonian/pkg/compare/config/v0.11.1...config/v0.12.0) (2026-11-22)


### ⚠ BREAKING CHANGES

* a struct tag reflect cannot read whole (an unquoted value, a key written twice) is refused with ErrSchema wherever the type is used, and a load, reload or CheckKey refuses a tag key one edit from one config reads, or equal to one ignoring case, '-' and '_', such as defualt or envRef. Name another library's keys that close to config's with WithForeignTagKeys.

### Features

* gowalker names every member encoding/json writes and checks tag-key spelling; parse and config on gowalker v0.6.0 ([#298](https://github.com/ashtonian/pkg/issues/298)) ([b505c00](https://github.com/ashtonian/pkg/commit/b505c0025d65e5fb7299f6faee7acbbd3bb26781)), refs [#288](https://github.com/ashtonian/pkg/issues/288)

## [0.11.1](https://github.com/ashtonian/pkg/compare/config/v0.11.0...config/v0.11.1) (2026-11-22)


### Bug Fixes

* **config:** keep netip defaults whole, refuse a second Reloader.Run, drive reloader tests by events ([#247](https://github.com/ashtonian/pkg/issues/247)) ([c5f9316](https://github.com/ashtonian/pkg/commit/c5f9316322f8cae8556e35b65e094815a8df5af6)), refs [#231](https://github.com/ashtonian/pkg/issues/231) [#228](https://github.com/ashtonian/pkg/issues/228) [#230](https://github.com/ashtonian/pkg/issues/230) [#186](https://github.com/ashtonian/pkg/issues/186)

## [0.11.0](https://github.com/ashtonian/pkg/compare/config/v0.10.0...config/v0.11.0) (2026-11-19)


### ⚠ BREAKING CHANGES

* **config:** infer credential names by whole words ([#191](https://github.com/ashtonian/pkg/issues/191)): a field or map key whose name only contains a credential word's letters (Keyspace, Author, Tokenizer, AuthenticationMode) is no longer inferred sensitive, so its value appears in redacted output and its default in usage, templates, JSON Schema and flag help. Tag such a field sensitive:"true" to keep it redacted. Names now inferred that were not before: those with the words pass, passwd, pwd, passphrase or cred.
* **config:** trim the elements of lists split from a string ([#191](https://github.com/ashtonian/pkg/issues/191)): elements of a list set from a string, and entries of a map set from a key=value string, are trimmed of surrounding white space, and empty ones are dropped: "a, ,b" sets [a b], not [a " " b]. Write a list in a config file as a list to keep such elements.
* **config:** add caller columns to usage tables, and Reload only when it informs ([#191](https://github.com/ashtonian/pkg/issues/191)): PrintUsage's table and Markdown leave out the Reload column when every key's reload class is restart. A program parsing those formats should read the header, or use Usage or the JSON format, whose reload field is unchanged.

### Features

* **config:** add caller columns to usage tables, and Reload only when it informs ([#191](https://github.com/ashtonian/pkg/issues/191)) ([1ccd869](https://github.com/ashtonian/pkg/commit/1ccd869759a678532ef8e27fa7a107ce40067cef))
* **config:** trim the elements of lists split from a string ([#191](https://github.com/ashtonian/pkg/issues/191)) ([30d05dc](https://github.com/ashtonian/pkg/commit/30d05dc4e7987b86048b70e27489c9a4505c255c))


### Bug Fixes

* **config:** infer credential names by whole words ([#191](https://github.com/ashtonian/pkg/issues/191)) ([7604891](https://github.com/ashtonian/pkg/commit/760489185aaf2d6cf52ef40390a203be906e9165))
* **config:** name cross-field rule params by key in validation errors ([#191](https://github.com/ashtonian/pkg/issues/191)) ([a6db6d8](https://github.com/ashtonian/pkg/commit/a6db6d8a76969a14912f2c093f3b69c8a345570c))
* **config:** write the URL userinfo marker unescaped ([#191](https://github.com/ashtonian/pkg/issues/191)) ([35b7ef4](https://github.com/ashtonian/pkg/commit/35b7ef4ba4f01699af6052dc1a05e845237ac5b6))

## [0.10.0](https://github.com/ashtonian/pkg/compare/config/v0.9.0...config/v0.10.0) (2026-11-13)


### ⚠ BREAKING CHANGES

* **config:** set defaults in code with Defaulter ([#182](https://github.com/ashtonian/pkg/issues/182)): DefaultProvider and ConfigDefaults are removed; implement Defaulter's SetDefaults instead. SourceSchemaDefaults ("schema_defaults") is replaced by SourceCodeDefaults ("code_defaults").
* **config:** report inputs a higher-precedence source shadows ([#180](https://github.com/ashtonian/pkg/issues/180)): every NewReloader load reads an OriginProvider's annotations, not only one WithProvenance, so a provider whose annotations are invalid fails the reloader with ErrSource.

### Features

* **config:** report inputs a higher-precedence source shadows ([#180](https://github.com/ashtonian/pkg/issues/180)) ([f7ede63](https://github.com/ashtonian/pkg/commit/f7ede6395f439e4d99fcd04bda582aa2eccd2894)), closes [#177](https://github.com/ashtonian/pkg/issues/177)
* **config:** set defaults in code with Defaulter ([#182](https://github.com/ashtonian/pkg/issues/182)) ([5b33c23](https://github.com/ashtonian/pkg/commit/5b33c23010c05d4994ec30ec06ffa3d494a2bf98)), closes [#178](https://github.com/ashtonian/pkg/issues/178)

## [0.9.0](https://github.com/ashtonian/pkg/compare/config/v0.8.1...config/v0.9.0) (2026-11-11)


### ⚠ BREAKING CHANGES

* **config:** Source has a Prefix field, set for every variable read under a prefix, so code comparing a whole environment Source must include it. Field.EnvVars, Usage and JSONSchema take variadic prefixes: calls compile unchanged, function values of the former types do not. UsageEntry.AlsoEnv lists the broader prefixes' variables before an env tag's.

### Features

* **config:** read environment variables under layered prefixes ([65fff05](https://github.com/ashtonian/pkg/commit/65fff0555d9b245840d9242aef1bb8aabdb431bb))


### Bug Fixes

* **config:** name only variables that can set a key in usage and templates ([e71292e](https://github.com/ashtonian/pkg/commit/e71292ede64e5143235d76ea227560e5ad8411d9))

## [0.8.1](https://github.com/ashtonian/pkg/compare/config/v0.8.0...config/v0.8.1) (2026-11-06)

### Bug Fixes

* Preserve duration validation bounds in usage metadata and JSON Schema annotations as exact integer nanoseconds, and render them as durations in Markdown. Conditional bounds and sensitive-field withholding remain intact; runtime validation is unchanged. ([#124](https://github.com/ashtonian/pkg/pull/124))

## [0.8.0](https://github.com/ashtonian/pkg/compare/config/v0.7.0...config/v0.8.0) (2026-11-06)

### Features and fixes

* Share conditional validation constraints between JSON Schema and usage metadata, preserving `omitempty` ordering, nullable values and exact integer bounds. Expose value, length, item and property bounds in `UsageEntry` and Markdown.
* Add root `DefaultProvider.ConfigDefaults()` declarations shared by loading, usage, JSON Schema and templates, with explicit precedence and schema validation.
* Add `CheckKey` and typed `DecodeKey` for source-free candidate validation, and per-provider `WithInvalidEntries` reporting that preserves lower-precedence values and final combined validation.
* Apply `RedactText` credential-shape filtering across redacted text/byte diagnostics; withhold credential-bearing defaults from metadata and templates while preserving raw trees ([#122](https://github.com/ashtonian/pkg/pull/122)).

## [0.7.0](https://github.com/ashtonian/pkg/compare/config/v0.6.2...config/v0.7.0) (2026-11-06)

### Breaking changes

* Withheld usage defaults are omitted from JSON and marked explicitly. Unknown-input JSON uses lowercase field names and omits `reflect.Type`. Invalid `reload` and `envref` tags fail schema construction.

### Features and fixes

* Expose inherited reload metadata and opt-in restart/live routing through `WithReloadTags` and ownership checks through `WithReloadTagChecks`.
* Add structured `Usage`, Markdown formatting, canonical `ParseKey`, and raw/per-leaf `Tree` projections with explicit serialization limits.
* Publish accepted unknown-input reports with their snapshots and claim referenced environment variables with `envref:"true"`, exact names or a predicate before callbacks and logging.
* Count adjacent transpositions in suggestions and apply credential-name sensitivity according to the value's type ([#114](https://github.com/ashtonian/pkg/pull/114)).

## [0.6.2](https://github.com/ashtonian/pkg/compare/config/v0.6.1...config/v0.6.2) (2026-10-19)


### Bug Fixes

* **config:** report key conflicts with gowalker's diagnostics ([15f07c9](https://github.com/ashtonian/pkg/commit/15f07c9a9f8e0c956dd9ec5d75ff5e9f12d507c4))

## [0.6.1](https://github.com/ashtonian/pkg/compare/config/v0.6.0...config/v0.6.1) (2026-10-19)


### Bug Fixes

* **config:** never watch the filesystem root through a root-level symlink ([1c225bb](https://github.com/ashtonian/pkg/commit/1c225bb134a658d3cf295b1a84cdff8f7a2fd25f))

## [0.6.0](https://github.com/ashtonian/pkg/compare/config/v0.5.1...config/v0.6.0) (2026-10-18)


### Features

* **config:** reuse field catalogs and match reflected targets in one traversal ([00233e4](https://github.com/ashtonian/pkg/commit/00233e4646aa66ff13e9717b6eda521414316256))

## [0.5.1](https://github.com/ashtonian/pkg/compare/config/v0.5.0...config/v0.5.1) (2026-10-18)


### Bug Fixes

* **config:** replace retracted MIME detection dependency ([948b1a2](https://github.com/ashtonian/pkg/commit/948b1a261bdfe01bf79d6e14e864e2a2843bdb96))

## [0.5.0](https://github.com/ashtonian/pkg/compare/config/v0.4.0...config/v0.5.0) (2026-10-18)


### ⚠ BREAKING CHANGES

* **config:** config now requires Go 1.27 or later.

### Features

* **config:** adopt shared reflection metadata ([93233a4](https://github.com/ashtonian/pkg/commit/93233a420f3e84da71d53902bfd8b2d0f454e823))

## [0.4.0](https://github.com/ashtonian/pkg/compare/config/v0.3.1...config/v0.4.0) (2026-10-14)


### Features

* **config:** Decode runs a map through the load pipeline ([2b8f49e](https://github.com/ashtonian/pkg/commit/2b8f49e3a6c106c1d4f658963c3bd643305eee69))
* **config:** format:"json" lets one variable set a section, map or list as JSON ([54d2aff](https://github.com/ashtonian/pkg/commit/54d2aff4a657d69378052886be1626c159815a29))


### Bug Fixes

* **config:** attribute keys beneath a variable set whole to that variable ([9d40559](https://github.com/ashtonian/pkg/commit/9d40559d8687ceeade2351c1311a24ea50d62123))

## [0.3.1](https://github.com/ashtonian/pkg/compare/config/v0.3.0...config/v0.3.1) (2026-10-14)


### Bug Fixes

* **config:** promote an unexported embedded struct's fields when it is squashed ([2041f49](https://github.com/ashtonian/pkg/commit/2041f4965eeb00dd1c1608d7e1596cef2d5e54a6))

## [0.3.0](https://github.com/ashtonian/pkg/compare/config/v0.2.0...config/v0.3.0) (2026-10-14)


### Features

* **config:** sep tags split a list's strings on a separator of the field's ([c490f1e](https://github.com/ashtonian/pkg/commit/c490f1edcecb283ee51ecc58f3c7ed6be23dd57f))


### Bug Fixes

* **config:** keep secrets out of diagnostics, and make the tags work together ([b6bffa7](https://github.com/ashtonian/pkg/commit/b6bffa7f93e194a5b18e59935f49d76025eb3257))

## [0.2.0](https://github.com/ashtonian/pkg/compare/config/v0.1.0...config/v0.2.0) (2026-10-14)


### ⚠ BREAKING CHANGES

* **config:** WithFileParser takes the suffix it applies to. To keep one parser for every file, WithFileParser(p) becomes WithFileParser("", p) together with WithFileParser(".yaml", nil), WithFileParser(".yml", nil) and WithFileParser(".json", nil): WithFileParser("", p) alone sets the parser for files no other suffix matches, and .yaml, .yml and .json files keep their built-in parsers. A .json file is parsed as JSON, not YAML, so a .json file holding YAML now fails; WithFileParser(".json", nil) restores YAML for it.

### Features

* **config:** alias tags keep a renamed key reading deployed files ([e87e616](https://github.com/ashtonian/pkg/commit/e87e616e80e635cbfb98963761e87cc44cdd173f))
* **config:** default tags and strings fill maps as key=value entries ([62802aa](https://github.com/ashtonian/pkg/commit/62802aa7709684f94439e862af675f74ec6a6858))
* **config:** env tags name more variables for a field ([c2ebcaf](https://github.com/ashtonian/pkg/commit/c2ebcaf9a05d7c4b3d656f8796ca4000fbcbba1b))
* **config:** example tags show a sample value where there is no default ([71bd728](https://github.com/ashtonian/pkg/commit/71bd728301fe99e7cdab6133c5f1a0f0aa6f13a7))
* **config:** parse each config file by the suffix of its name ([#2](https://github.com/ashtonian/pkg/issues/2)) ([b446990](https://github.com/ashtonian/pkg/commit/b4469906fef00ea6353e0f1de4008634bae49d12))
* **config:** report unknown keys as an UnknownKeysError, each with the field it likely misspells ([#1](https://github.com/ashtonian/pkg/issues/1)) ([100b7ff](https://github.com/ashtonian/pkg/commit/100b7ffa246ec6bf76226e1d281b9ca22942e786))
* **config:** sensitive:"false" exempts a field its name wrongly redacts ([6e19aa2](https://github.com/ashtonian/pkg/commit/6e19aa2c5b5a1f81eabee038de0a38d385ee3727))
* **config:** WithUnknownKeys decides what input no field reads does ([909fee4](https://github.com/ashtonian/pkg/commit/909fee40bb4fde6d735be1edd6471a2931ead916))


### Bug Fixes

* **config:** split comma-separated strings into slices of any element type ([a911638](https://github.com/ashtonian/pkg/commit/a9116383d18b9eb59664852ce33ce6cbb0d7c772))

## 0.1.0 (2026-10-14)

First release as `github.com/ashtonian/pkg/config`: typed loading from defaults, files, the environment and any koanf provider through one validated pipeline; hot reload that publishes only a config that passed; appliers that push changes into the running process and report what waits for a restart; `Diff`, provenance, redacted printing, config file templates and an advisory JSON Schema.
