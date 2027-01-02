# Changelog

## [0.12.2](https://github.com/ashtonian/pkg/compare/gowalker/v0.12.1...gowalker/v0.12.2) (2027-01-02)


### Bug Fixes

* **gowalker:** avoid allocating on a name that folds past the lookup limit ([#912](https://github.com/ashtonian/pkg/issues/912)) ([cc99e24](https://github.com/ashtonian/pkg/commit/cc99e2465d005025ecba9aa4b35ba18aaa813d4e))


### Performance Improvements

* fewer copies and allocations in httpx, state, config and gowalker ([#917](https://github.com/ashtonian/pkg/issues/917)) ([5c7a868](https://github.com/ashtonian/pkg/commit/5c7a8685501fe255df0330fbbdedc8bef3db8f54))

## [0.12.1](https://github.com/ashtonian/pkg/compare/gowalker/v0.12.0...gowalker/v0.12.1) (2026-12-31)


### Bug Fixes

* **gowalker:** promote struct fields tagged with the JSON embed option ([#888](https://github.com/ashtonian/pkg/issues/888)) ([8750280](https://github.com/ashtonian/pkg/commit/8750280295c9cc4a39badf47d06220973dfb1bfc))

## [0.12.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.11.2...gowalker/v0.12.0) (2026-12-31)


### Features

* **gowalker:** open the JSON rules, report uncached types and copy no paths ([#860](https://github.com/ashtonian/pkg/issues/860)) ([4e1426b](https://github.com/ashtonian/pkg/commit/4e1426be9e4e815918b3b5bf5e134bd5a6568c85)), refs [#852](https://github.com/ashtonian/pkg/issues/852)

## [0.11.2](https://github.com/ashtonian/pkg/compare/gowalker/v0.11.1...gowalker/v0.11.2) (2026-12-26)


### Bug Fixes

* **gowalker:** a write through Deref on an interface keeps the type it holds ([#788](https://github.com/ashtonian/pkg/issues/788)) ([fa21e61](https://github.com/ashtonian/pkg/commit/fa21e61dd49219b6edca08dc443900281523c183))
* **gowalker:** an atomic field that points back at an ancestor leaves its cycle mark ([#790](https://github.com/ashtonian/pkg/issues/790)) ([a078e12](https://github.com/ashtonian/pkg/commit/a078e1235f99e499245a0550c69c762acf8edb61))

## [0.11.1](https://github.com/ashtonian/pkg/compare/gowalker/v0.11.0...gowalker/v0.11.1) (2026-12-25)


### Bug Fixes

* **gowalker:** follow the building Go's encoding/json where Go 1.28 changes it ([#747](https://github.com/ashtonian/pkg/issues/747)) ([61a3fd8](https://github.com/ashtonian/pkg/commit/61a3fd8625ade8287b6875c00e390a416e71d724)), refs [#745](https://github.com/ashtonian/pkg/issues/745)

## [0.11.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.10.2...gowalker/v0.11.0) (2026-12-24)


### Features

* **gowalker:** read what an interface holds with GetAs ([#725](https://github.com/ashtonian/pkg/issues/725)) ([aa22710](https://github.com/ashtonian/pkg/commit/aa22710d83ddeab0cbd0aac0e2a83e767fdffb30))


### Bug Fixes

* **gowalker:** name the option New refuses and the type Set refuses ([#720](https://github.com/ashtonian/pkg/issues/720)) ([b3f0f27](https://github.com/ashtonian/pkg/commit/b3f0f2704c3d2de64e056df619599f818b9a6fa5)), refs [#687](https://github.com/ashtonian/pkg/issues/687)
* **gowalker:** name the root, option or visitor a call refuses ([#731](https://github.com/ashtonian/pkg/issues/731)) ([643d6a7](https://github.com/ashtonian/pkg/commit/643d6a7a20197d0597ca42c6f51cededafecc99b))

## [0.10.2](https://github.com/ashtonian/pkg/compare/gowalker/v0.10.1...gowalker/v0.10.2) (2026-12-21)


### Bug Fixes

* audit every module's READMEs, guides and examples against the code, and fix what it found ([#651](https://github.com/ashtonian/pkg/issues/651)) ([9fd2f17](https://github.com/ashtonian/pkg/commit/9fd2f171fc4eebfa0e588dae62c2de0a365ea741))

## [0.10.1](https://github.com/ashtonian/pkg/compare/gowalker/v0.10.0...gowalker/v0.10.1) (2026-12-02)


### Bug Fixes

* adopt the pinned Go lint release and apply its statement rules ([#482](https://github.com/ashtonian/pkg/issues/482)) ([40358e5](https://github.com/ashtonian/pkg/commit/40358e57f80defa57627d77fa05a102fe56d6a42))

## [0.10.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.9.0...gowalker/v0.10.0) (2026-11-27)


### ⚠ BREAKING CHANGES

* **parse:** under WithJSONFields, an unexported embedded struct that a tag names is no longer a field when its type or pointer has MarshalJSON, UnmarshalJSON, AppendText, MarshalText, UnmarshalText, MarshalJSONTo or UnmarshalJSONFrom, or IsZero with omitzero; v0.9.0 named it a field whenever no leaf rule matched the type.
* **parse:** under WithJSONFields, an embedded struct that a leaf rule matches contributes its fields instead of compiling as one field named after its type, and an unexported embedded leaf that a tag names is a member.

### Features

* **parse:** wave 6, the review's bugs: update transactions and locks, request text and keys, policies, patches, filters and the clients ([#458](https://github.com/ashtonian/pkg/issues/458)) ([fb9cf6d](https://github.com/ashtonian/pkg/commit/fb9cf6da1d35a0d9bb104ddef6ce49f0233c4cef)), refs [#416](https://github.com/ashtonian/pkg/issues/416) [#415](https://github.com/ashtonian/pkg/issues/415) [#414](https://github.com/ashtonian/pkg/issues/414)
* **parse:** wave 7, the review's remaining bugs and the deduplication they needed ([#459](https://github.com/ashtonian/pkg/issues/459)) ([59aa60f](https://github.com/ashtonian/pkg/commit/59aa60f35076d38d428f4eca93d2b5dd87192aa7)), refs [#450](https://github.com/ashtonian/pkg/issues/450)

## [0.9.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.8.0...gowalker/v0.9.0) (2026-11-22)


### Features

* **gowalker:** Shape.Match and MatchBytes, a member name matched as encoding/json decodes it ([#352](https://github.com/ashtonian/pkg/issues/352)) ([f17f627](https://github.com/ashtonian/pkg/commit/f17f627a80115c485834e279d1a31e0ed22dd54b)), refs [#326](https://github.com/ashtonian/pkg/issues/326)

## [0.8.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.7.0...gowalker/v0.8.0) (2026-11-22)


### ⚠ BREAKING CHANGES

* **gowalker:** Field.TagKeys returns iter.Seq[string] instead of a new []string; use slices.Collect for a slice. TagError's text no longer includes the tag.

### Features

* **gowalker:** Schema.At, declared-view type walks and compiled tag keys; tag values out of error text, ties an owner settles compile, reusable options ([#347](https://github.com/ashtonian/pkg/issues/347)) ([b344dda](https://github.com/ashtonian/pkg/commit/b344ddaca7e4ffc44a196fd37c4333e3f1c178fb)), refs [#316](https://github.com/ashtonian/pkg/issues/316) [#317](https://github.com/ashtonian/pkg/issues/317) [#321](https://github.com/ashtonian/pkg/issues/321) [#302](https://github.com/ashtonian/pkg/issues/302) [#303](https://github.com/ashtonian/pkg/issues/303) [#304](https://github.com/ashtonian/pkg/issues/304) [#305](https://github.com/ashtonian/pkg/issues/305) [#315](https://github.com/ashtonian/pkg/issues/315)

## [0.7.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.6.0...gowalker/v0.7.0) (2026-11-22)


### ⚠ BREAKING CHANGES

* gowalker names every member encoding/json writes and checks tag-key spelling; parse and config on gowalker v0.6.0 ([#298](https://github.com/ashtonian/pkg/issues/298))

### Features

* gowalker names every member encoding/json writes and checks tag-key spelling; parse and config on gowalker v0.6.0 ([#298](https://github.com/ashtonian/pkg/issues/298)) ([b505c00](https://github.com/ashtonian/pkg/commit/b505c0025d65e5fb7299f6faee7acbbd3bb26781))

## [0.6.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.5.0...gowalker/v0.6.0) (2026-11-22)


### ⚠ BREAKING CHANGES

* **gowalker:** compiling a type fails with ErrSchema, wrapping a *TagError that names the field, when a struct tag of a field gowalker reads is not key:"value" pairs that reflect.StructTag reads to the end (such as `json:"a" parse: "filter"`, with a space after the colon) or repeats a key. reflect.StructTag.Lookup reported every key after such a mistake as absent; correct the tag.

### Features

* **gowalker:** encoding/json names, strict struct tags, unnamed fields and declarations, Accessor.Locate on static routes, unbounded cache with stats ([80f1b3c](https://github.com/ashtonian/pkg/commit/80f1b3cfea49f860e07c696d79b4d4532e590156))

## [0.5.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.4.0...gowalker/v0.5.0) (2026-10-20)


### ⚠ BREAKING CHANGES

* **gowalker:** pass ResolveByDepth to New or MustNew instead of to WithTaggedFields.

### Features

* **gowalker:** ResolveByDepth is an engine option and applies to field resolvers ([31c2c0e](https://github.com/ashtonian/pkg/commit/31c2c0e7751f6bb00c509379e040695c61888a45))

## [0.4.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.3.0...gowalker/v0.4.0) (2026-10-20)


### Features

* **gowalker:** encoding/json naming options: ResolveByDepth, DashCommaName, ValidName ([cf0d2b1](https://github.com/ashtonian/pkg/commit/cf0d2b19bac017a81b6e7a450b734f4a868def84)), refs [#54](https://github.com/ashtonian/pkg/issues/54) [#55](https://github.com/ashtonian/pkg/issues/55)

## [0.3.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.2.0...gowalker/v0.3.0) (2026-10-19)


### ⚠ BREAKING CHANGES

* **gowalker:** error text now names the operation's Go type and its cause, and NameConflict names both fields; access errors still omit path keys and values. Multiple WithAtomicType options accumulate instead of the last one replacing the others.

### Features

* **gowalker:** tag naming conventions, per-type metadata and a default engine ([451d527](https://github.com/ashtonian/pkg/commit/451d5273da8d9c92d342374ab33da7c240ebe4bb))

## [0.2.0](https://github.com/ashtonian/pkg/compare/gowalker/v0.1.1...gowalker/v0.2.0) (2026-10-18)


### Features

* **gowalker:** simplify struct tag discovery and named field access ([c7af6a5](https://github.com/ashtonian/pkg/commit/c7af6a5f646aa796689a48d249adb6813e5e2b9e))

## [0.1.1](https://github.com/ashtonian/pkg/compare/gowalker/v0.1.0...gowalker/v0.1.1) (2026-10-18)


### Bug Fixes

* **gowalker:** clarify reference write contracts ([961de4a](https://github.com/ashtonian/pkg/commit/961de4ae67a86161f43dc01c27ff4db45d02e16b))

## 0.1.0 (2026-10-18)


### Features

* **gowalker:** add standalone reflection module ([a5cad04](https://github.com/ashtonian/pkg/commit/a5cad047b883196c4ef43054fce242d63009f334))
