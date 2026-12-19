# Changelog

## [0.33.1](https://github.com/ashtonian/pkg/compare/quarry/client/v0.33.0...quarry/client/v0.33.1) (2026-12-19)


### Bug Fixes

* **quarry:** deprecate the modules, moved to github.com/ashtonian/quarry ([#644](https://github.com/ashtonian/pkg/issues/644)) ([ae3df6a](https://github.com/ashtonian/pkg/commit/ae3df6a776e7308775ed20da934149f9a0223bbb))

## [0.33.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.32.0...quarry/client/v0.33.0) (2026-12-18)


### Features

* **quarry:** one rule for what each write stores, with document member defaults, required fields and constraints ([#638](https://github.com/ashtonian/pkg/issues/638)) ([6f319ba](https://github.com/ashtonian/pkg/commit/6f319ba7a6a7cc03b21fdd525eea782e9fb4b32d))

## [0.32.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.31.0...quarry/client/v0.32.0) (2026-12-17)


### Miscellaneous Chores

* **quarry/client:** Synchronize quarry versions

## [0.31.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.30.0...quarry/client/v0.31.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* **quarry:** a number an any receives in an answer quarry/client or quarryclient decodes is a json.Number, not a float64: in a row's map[string]any, []any or any, in a Nullable's value, in an Error's Details and in what quarryclient's Do decodes. Assert v.(json.Number) and call Float64 or Int64 where v.(float64) was asserted, add a json.Number case to a type switch, or declare the member in a struct field of its type. A struct that embeds Page, CreateAnswer, PatchAnswer, DeleteAnswer or Error now decodes as that answer alone, as it already encoded for all but Error, and the members it declares beside the answer are left unset with no error: hold the answer in a named field, or decode the body into the answer and then into a struct of the other members.

### Features

* **quarry:** keep a document's numbers exact, judge patched rows and send lists by QUERY ([#612](https://github.com/ashtonian/pkg/issues/612)) ([17899a2](https://github.com/ashtonian/pkg/commit/17899a25179c6de5481d8f43dcb6cf2b9a2b4138)), refs [#608](https://github.com/ashtonian/pkg/issues/608)

## [0.30.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.29.0...quarry/client/v0.30.0) (2026-12-16)


### ⚠ BREAKING CHANGES

* **quarry:** SchemaValidator.validateExpand in the TypeScript client takes no page size and refuses none: drop its third argument, and handle the server's E2067 on page_size as an ApiError, or call expandPerItem for the rows per item of a page.
* **quarry:** use the types of github.com/ashtonian/pkg/quarry/client for the schema document: quarry.SchemaResponse is client.Schema, each quarry.XSchemaResponse and quarry.XResponse section is client.XSchema (GeoFieldConfigResponse is client.GeoConfigSchema), quarry.SchemaVersion is client.SchemaVersion, and a data type, operator or verb in them is a string.
* **quarry:** check the error of RegisterResource, RegisterResources and RegisterResourceViews in place of the MustRegister functions, register a resource in place of Register[T], call NewSchemaRegistry without options, and import github.com/ashtonian/pkg/quarry/client for Cond, And, Or, Not, the field handles and the sorts.

### Bug Fixes

* **quarry:** let an endpoint's default page exceed its resource's, and leave page size checks to the server ([#605](https://github.com/ashtonian/pkg/issues/605)) ([1870e67](https://github.com/ashtonian/pkg/commit/1870e67acae19988cf9dcf2ec6a1b164d4a6e934))


### Code Refactoring

* **quarry:** check keys at startup, name related rows within the tenant, split the JSON codec ([#603](https://github.com/ashtonian/pkg/issues/603)) ([65ff02c](https://github.com/ashtonian/pkg/commit/65ff02c025089f1ae95d2ba4f01f2647c68cb9d8))

## [0.29.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.28.0...quarry/client/v0.29.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **quarry:** Query.Count returns RowCount (N, AtLeast) instead of int64, so a count the resource's bound stopped at is told apart from an exact one. quarry.ListSchemaResponse and client.ListSchema gain Totals []Total and are no longer comparable with ==.
* **quarry:** a write whose membership changes name more junction rows than Limits.MaxPairs, 10,000 by default (DefaultMaxPairs), is refused with ErrTooManyRows, 422 E2098, before any statement runs: a create batch by its rows' relation members, a key target by its keys times the keys its patch's relation operations name, and an update by filter that matches more rows than MaxPairs over those keys. Raise the bound for a resource with quarry.WriteLimits or for one call with quarry.WithLimits, setting Limits.MaxPairs.

### Features

* **quarry:** land the review's defect fixes: transactions, HTTP, clients and request bounds ([#590](https://github.com/ashtonian/pkg/issues/590)) ([6d6da26](https://github.com/ashtonian/pkg/commit/6d6da2661f2dc5233f91c686f685cac4ae269523))

## [0.28.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.27.0...quarry/client/v0.28.0) (2026-12-14)


### Miscellaneous Chores

* **quarry/client:** Synchronize quarry versions

## [0.27.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.26.1...quarry/client/v0.27.0) (2026-12-14)


### Miscellaneous Chores

* **quarry/client:** Synchronize quarry versions

## [0.26.1](https://github.com/ashtonian/pkg/compare/quarry/client/v0.26.0...quarry/client/v0.26.1) (2026-12-14)


### Miscellaneous Chores

* **quarry/client:** Synchronize quarry versions

## [0.26.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.25.0...quarry/client/v0.26.0) (2026-12-13)


### Features

* **quarry:** nine gaps a resource layer found running on quarry ([#546](https://github.com/ashtonian/pkg/issues/546)–[#554](https://github.com/ashtonian/pkg/issues/554)) ([#561](https://github.com/ashtonian/pkg/issues/561)) ([6a37d5c](https://github.com/ashtonian/pkg/commit/6a37d5ce949235040d6e9ee4b196c1fb4444fea3)), refs [#550](https://github.com/ashtonian/pkg/issues/550)

## [0.25.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.24.1...quarry/client/v0.25.0) (2026-12-04)


### Features

* **quarry:** typed query catalogs, a SQLite statement cache and $every ([#541](https://github.com/ashtonian/pkg/issues/541)) ([75c0080](https://github.com/ashtonian/pkg/commit/75c00809b7b61cd4b62702df969d7e979a8005af)), refs [#505](https://github.com/ashtonian/pkg/issues/505) [#508](https://github.com/ashtonian/pkg/issues/508)
* **quarry:** upsert, a create that merges or skips the rows that conflict ([#543](https://github.com/ashtonian/pkg/issues/543)) ([d9e003e](https://github.com/ashtonian/pkg/commit/d9e003ec9220f6e2cdcce29b6276e875b0e26c52)), refs [#501](https://github.com/ashtonian/pkg/issues/501)


### Bug Fixes

* **quarry:** quarryopenapi, the routes as an OpenAPI 3.1 document ([#544](https://github.com/ashtonian/pkg/issues/544)) ([1112974](https://github.com/ashtonian/pkg/commit/1112974add37b99d9c672c2ee6838849b66d2b35))

## [0.24.1](https://github.com/ashtonian/pkg/compare/quarry/client/v0.24.0...quarry/client/v0.24.1) (2026-12-03)


### Bug Fixes

* **quarry:** relation writes, set binding, statement names and client name lists ([#538](https://github.com/ashtonian/pkg/issues/538)) ([29ab68c](https://github.com/ashtonian/pkg/commit/29ab68c422896400625a4b92bffb6fd2350da126)), refs [#490](https://github.com/ashtonian/pkg/issues/490)

## [0.24.0](https://github.com/ashtonian/pkg/compare/quarry/client/v0.23.0...quarry/client/v0.24.0) (2026-12-03)


### ⚠ BREAKING CHANGES

* **quarry:** the group and order struct tags are refused at schema generation, and filter.FieldSchema, the schema document, client.FieldSchema and the TypeScript SDK's FilterFieldSchema carry no group or order. SchemaValidator.fieldsByGroup is removed, and fieldMeta returns label and description. An application that lays out its fields reads a tag key of its own and names it with core.WithForeignTagKeys.
* **quarry:** a resource with neither TenantColumn nor Global refuses a Scope.Tenant with ErrTenantUnbound (500 E2122). Declare TenantColumn for a table whose rows are each a tenant's, Global() for a shared table, or leave Scope.Tenant empty in a single-tenant application. exchange.Problem returns the error beside a coded 5xx answer: a caller tells an answer by a non-zero Response.Status.
* **quarry:** quarry/client's handle types and constructors take the row type first (NewField[T, V], NewText[T], NewRelation[T, R, K], NewReference[T, R, K], NewElements[T, E, V] and the rest); Filter is Cond[T], ListParams, Sort, Order and SortKey take the row type, and an empty condition names its row (Cond[T]{}, Or[T]()). ErrElementCondition is gone: such a condition does not compile. quarryclient.FacetParams is FacetParams[T]. Resource.Query is Resource.QueryStatement.
* **quarry:** include_total takes exact or estimated, in a query string and a list body alike; true, or a JSON boolean, is E2067. filter.ListWithCount(bool) is filter.ListWithTotal(filter.Total); quarry.ListInput.IncludeTotal and client.ListParams.IncludeTotal are a total, and ListRequest.IncludeTotal() is Total(). The TypeScript SDK's includeTotal is "exact" or "estimated". filter.Dialect gains EstimateRows, which a Dialect implemented outside quarry adds.
* **quarry:** quarryclient.Client and NewClient take a third type parameter, the create body: Client[T, C, P], NewClient[T, C, P].
* **quarry:** quarryhttp keeps only the binding (New, Mount, Read, Send, WithCodec, WithErrorHandler, WithReporter); its parsers, writers, item helpers, schema handlers and Status are removed. WithErrorHandler takes the ResponseWriter and answers the error the route returned, and WithReporter observes what the binding could not write. A list's POST body moves to {collection}/query, facets to a list with page_size=0, and PatchFailure is client.Failure, whose missing-key code is E2101.
* **quarry:** The schema document's operations list replace by default, which changes every resource's revision and ETag. Status answers E2092 with 409, a status no code had. E2090 and E2091 also mean a replace body's member left out or not stored.
* **quarry:** patch.RelationDialect gains RelationPairRows, which filter.Dialect implements; a relation dialect the application implements adds it. ErrWriteScope (ErrUpdateScope) reads "a write reaches only its tenant's live rows", which read "an update reaches only its tenant's live rows". The schema document's operations list create by default, which changes every resource's revision and ETag. E2085 also means a created row the scope's policy does not admit.
* **quarry:** UpdateBatch and BuildUpdateBatch no longer take UpdateBatchLimits, which is removed: the resource's WriteLimits and a call's WithLimits bound them, through Limits. An update by keys or by a filter is now bounded too, to 500 rows unless the limits say otherwise, and fails with ErrTooManyRows past it. UpdateOption is an interface, and Stamp, StampSQL and WithLimits return WriteOption. A Stamp of another column no longer replaces an earlier one: each column is stamped. The immutable struct tag key is retired, and schema generation refuses it; the schema document's version is 2, with each field's immutable member replaced by writable (quarry.SchemaVersion, client.SchemaVersion and the SDK's SCHEMA_VERSION are 2, client.FilterFieldSchema.Immutable and the SDK's FilterFieldSchema.immutable are removed, and client.PatchPathSchema embeds client.ValueSchema). Define refuses quarry:"patch", "create" or "server" on the key, tenant, soft-delete and lifecycle columns, so a request no longer soft-deletes a row by patching its deleted column, and refuses a Stamp of the soft-delete column. The server patch schema admits quarry:"create" fields.

### Features

* **quarry:** the write verbs, the HTTP contract and typed clients ([#533](https://github.com/ashtonian/pkg/issues/533)) ([c5903b3](https://github.com/ashtonian/pkg/commit/c5903b369c243d77a47411de576750729334d32c)), refs [#503](https://github.com/ashtonian/pkg/issues/503)

## [0.23.0](https://github.com/ashtonian/pkg/compare/parse/client/v0.3.1...quarry/client/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9))

## [0.3.1](https://github.com/ashtonian/pkg/compare/parse/client/v0.3.0...parse/client/v0.3.1) (2026-12-02)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)

## [0.3.0](https://github.com/ashtonian/pkg/compare/parse/client/v0.2.0...parse/client/v0.3.0) (2026-11-29)


### Features

* **parse:** bound includes and expansions per owner, and bind values as their columns compare them ([#481](https://github.com/ashtonian/pkg/issues/481)) ([4804724](https://github.com/ashtonian/pkg/commit/480472404c43341036bb5d2672ae55fa1c43b8df))

## [0.2.0](https://github.com/ashtonian/pkg/compare/parse/client/v0.1.0...parse/client/v0.2.0) (2026-11-28)


### Features

* **parse:** a Go resource client, per-request schema views and capability-typed TypeScript builders ([#474](https://github.com/ashtonian/pkg/issues/474)) ([6e9594a](https://github.com/ashtonian/pkg/commit/6e9594a6c96f272f448d262d39019f052574e757)), refs [#388](https://github.com/ashtonian/pkg/issues/388) [#378](https://github.com/ashtonian/pkg/issues/378)
* **parse:** one-snapshot lists, field masks, one-hop expansion and a provider stage observer ([#472](https://github.com/ashtonian/pkg/issues/472)) ([3573a77](https://github.com/ashtonian/pkg/commit/3573a77e9d829a0bc6ac1afae36f28ee545332ab))

## 0.1.0 (2026-11-28)


### ⚠ BREAKING CHANGES

* **parse:** ItemPath refuses a pointer to a TextMarshaler (such as *time.Time) that it accepted before; pass the value. A patch value encoding/json refuses is ErrOperand where the Operation is built.
* **parse/client:** parse/client is the module github.com/ashtonian/pkg/parse/client and the parse module no longer contains it. Importers add the module (go get github.com/ashtonian/pkg/parse/client, or go mod tidy) and require parse at this release or later if they also require parse; an earlier parse still holds the package, and the import is then ambiguous.

### Features

* **parse/client:** its own standard-library module, with the decode side of the wire ([707e3f2](https://github.com/ashtonian/pkg/commit/707e3f242ef0c7342920d405746d4d825c2ee7a1)), refs [#377](https://github.com/ashtonian/pkg/issues/377)


### Bug Fixes

* **parse:** wave 6, the review's bugs: update transactions and locks, request text and keys, policies, patches, filters and the clients ([#458](https://github.com/ashtonian/pkg/issues/458)) ([fb9cf6d](https://github.com/ashtonian/pkg/commit/fb9cf6da1d35a0d9bb104ddef6ce49f0233c4cef)), refs [#396](https://github.com/ashtonian/pkg/issues/396)
