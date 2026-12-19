# Changelog

## [0.33.1](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.33.0...quarry/client/quarryclient/v0.33.1) (2026-12-19)


### Bug Fixes

* **quarry:** deprecate the modules, moved to github.com/ashtonian/quarry ([#644](https://github.com/ashtonian/pkg/issues/644)) ([ae3df6a](https://github.com/ashtonian/pkg/commit/ae3df6a776e7308775ed20da934149f9a0223bbb))

## [0.33.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.32.0...quarry/client/quarryclient/v0.33.0) (2026-12-18)


### Miscellaneous Chores

* **quarry/client/quarryclient:** Synchronize quarry versions

## [0.32.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.31.0...quarry/client/quarryclient/v0.32.0) (2026-12-17)


### Miscellaneous Chores

* **quarry/client/quarryclient:** Synchronize quarry versions

## [0.31.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.30.0...quarry/client/quarryclient/v0.31.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* **quarry:** a number an any receives in an answer quarry/client or quarryclient decodes is a json.Number, not a float64: in a row's map[string]any, []any or any, in a Nullable's value, in an Error's Details and in what quarryclient's Do decodes. Assert v.(json.Number) and call Float64 or Int64 where v.(float64) was asserted, add a json.Number case to a type switch, or declare the member in a struct field of its type. A struct that embeds Page, CreateAnswer, PatchAnswer, DeleteAnswer or Error now decodes as that answer alone, as it already encoded for all but Error, and the members it declares beside the answer are left unset with no error: hold the answer in a named field, or decode the body into the answer and then into a struct of the other members.

### Features

* **quarry:** keep a document's numbers exact, judge patched rows and send lists by QUERY ([#612](https://github.com/ashtonian/pkg/issues/612)) ([17899a2](https://github.com/ashtonian/pkg/commit/17899a25179c6de5481d8f43dcb6cf2b9a2b4138)), refs [#608](https://github.com/ashtonian/pkg/issues/608)

## [0.30.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.29.0...quarry/client/quarryclient/v0.30.0) (2026-12-16)


### Miscellaneous Chores

* **quarry/client/quarryclient:** Synchronize quarry versions

## [0.29.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.28.0...quarry/client/quarryclient/v0.29.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **quarry:** Query.Count returns RowCount (N, AtLeast) instead of int64, so a count the resource's bound stopped at is told apart from an exact one. quarry.ListSchemaResponse and client.ListSchema gain Totals []Total and are no longer comparable with ==.

### Features

* **quarry:** land the review's defect fixes: transactions, HTTP, clients and request bounds ([#590](https://github.com/ashtonian/pkg/issues/590)) ([6d6da26](https://github.com/ashtonian/pkg/commit/6d6da2661f2dc5233f91c686f685cac4ae269523))

## [0.28.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.27.0...quarry/client/quarryclient/v0.28.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **quarry:** github.com/ashtonian/pkg/quarry/quarrymem gets no release past its deprecated one. Use quarrysql with the default :memory: DSN, or a WAL database file where reads must run beside a write.

### Features

* **quarry:** remove the quarrymem provider ([#576](https://github.com/ashtonian/pkg/issues/576)) ([68c95a1](https://github.com/ashtonian/pkg/commit/68c95a194366d98d3d51bfbcfc0ab651f7fa1514))

## [0.27.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.26.1...quarry/client/quarryclient/v0.27.0) (2026-12-14)


### Miscellaneous Chores

* **quarry/client/quarryclient:** Synchronize quarry versions

## [0.26.1](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.26.0...quarry/client/quarryclient/v0.26.1) (2026-12-14)


### Miscellaneous Chores

* **quarry/client/quarryclient:** Synchronize quarry versions

## [0.26.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.25.0...quarry/client/quarryclient/v0.26.0) (2026-12-13)


### Features

* **quarry:** nine gaps a resource layer found running on quarry ([#546](https://github.com/ashtonian/pkg/issues/546)–[#554](https://github.com/ashtonian/pkg/issues/554)) ([#561](https://github.com/ashtonian/pkg/issues/561)) ([6a37d5c](https://github.com/ashtonian/pkg/commit/6a37d5ce949235040d6e9ee4b196c1fb4444fea3)), refs [#550](https://github.com/ashtonian/pkg/issues/550)

## [0.25.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.24.1...quarry/client/quarryclient/v0.25.0) (2026-12-04)


### Features

* **quarry:** upsert, a create that merges or skips the rows that conflict ([#543](https://github.com/ashtonian/pkg/issues/543)) ([d9e003e](https://github.com/ashtonian/pkg/commit/d9e003ec9220f6e2cdcce29b6276e875b0e26c52)), refs [#501](https://github.com/ashtonian/pkg/issues/501)

## [0.24.1](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.24.0...quarry/client/quarryclient/v0.24.1) (2026-12-03)


### Bug Fixes

* **quarry:** relation writes, set binding, statement names and client name lists ([#538](https://github.com/ashtonian/pkg/issues/538)) ([29ab68c](https://github.com/ashtonian/pkg/commit/29ab68c422896400625a4b92bffb6fd2350da126)), refs [#490](https://github.com/ashtonian/pkg/issues/490)

## [0.24.0](https://github.com/ashtonian/pkg/compare/quarry/client/quarryclient/v0.23.0...quarry/client/quarryclient/v0.24.0) (2026-12-03)


### ⚠ BREAKING CHANGES

* **quarry:** quarry/client's handle types and constructors take the row type first (NewField[T, V], NewText[T], NewRelation[T, R, K], NewReference[T, R, K], NewElements[T, E, V] and the rest); Filter is Cond[T], ListParams, Sort, Order and SortKey take the row type, and an empty condition names its row (Cond[T]{}, Or[T]()). ErrElementCondition is gone: such a condition does not compile. quarryclient.FacetParams is FacetParams[T]. Resource.Query is Resource.QueryStatement.
* **quarry:** include_total takes exact or estimated, in a query string and a list body alike; true, or a JSON boolean, is E2067. filter.ListWithCount(bool) is filter.ListWithTotal(filter.Total); quarry.ListInput.IncludeTotal and client.ListParams.IncludeTotal are a total, and ListRequest.IncludeTotal() is Total(). The TypeScript SDK's includeTotal is "exact" or "estimated". filter.Dialect gains EstimateRows, which a Dialect implemented outside quarry adds.
* **quarry:** quarryclient.Client and NewClient take a third type parameter, the create body: Client[T, C, P], NewClient[T, C, P].
* **quarry:** quarryhttp keeps only the binding (New, Mount, Read, Send, WithCodec, WithErrorHandler, WithReporter); its parsers, writers, item helpers, schema handlers and Status are removed. WithErrorHandler takes the ResponseWriter and answers the error the route returned, and WithReporter observes what the binding could not write. A list's POST body moves to {collection}/query, facets to a list with page_size=0, and PatchFailure is client.Failure, whose missing-key code is E2101.
* **quarry:** UpdateBatch and BuildUpdateBatch no longer take UpdateBatchLimits, which is removed: the resource's WriteLimits and a call's WithLimits bound them, through Limits. An update by keys or by a filter is now bounded too, to 500 rows unless the limits say otherwise, and fails with ErrTooManyRows past it. UpdateOption is an interface, and Stamp, StampSQL and WithLimits return WriteOption. A Stamp of another column no longer replaces an earlier one: each column is stamped. The immutable struct tag key is retired, and schema generation refuses it; the schema document's version is 2, with each field's immutable member replaced by writable (quarry.SchemaVersion, client.SchemaVersion and the SDK's SCHEMA_VERSION are 2, client.FilterFieldSchema.Immutable and the SDK's FilterFieldSchema.immutable are removed, and client.PatchPathSchema embeds client.ValueSchema). Define refuses quarry:"patch", "create" or "server" on the key, tenant, soft-delete and lifecycle columns, so a request no longer soft-deletes a row by patching its deleted column, and refuses a Stamp of the soft-delete column. The server patch schema admits quarry:"create" fields.

### Features

* **quarry:** the write verbs, the HTTP contract and typed clients ([#533](https://github.com/ashtonian/pkg/issues/533)) ([c5903b3](https://github.com/ashtonian/pkg/commit/c5903b369c243d77a47411de576750729334d32c))

## [0.23.0](https://github.com/ashtonian/pkg/compare/parse/client/resource/v0.2.1...quarry/client/quarryclient/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9))

## [0.2.1](https://github.com/ashtonian/pkg/compare/parse/client/resource/v0.2.0...parse/client/resource/v0.2.1) (2026-12-02)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.2.0](https://github.com/ashtonian/pkg/compare/parse/client/resource/v0.1.0...parse/client/resource/v0.2.0) (2026-11-29)


### Features

* **parse:** a capability matrix, resource client expansions and checked release commits ([#475](https://github.com/ashtonian/pkg/issues/475)) ([722181a](https://github.com/ashtonian/pkg/commit/722181a10c7ca5fbdee25b25d70c51b3d09685ee))

## 0.1.0 (2026-11-28)


### Features

* **parse:** a Go resource client, per-request schema views and capability-typed TypeScript builders ([#474](https://github.com/ashtonian/pkg/issues/474)) ([6e9594a](https://github.com/ashtonian/pkg/commit/6e9594a6c96f272f448d262d39019f052574e757)), refs [#388](https://github.com/ashtonian/pkg/issues/388) [#378](https://github.com/ashtonian/pkg/issues/378)
