# Changelog

## [0.33.1](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.33.0...quarry/quarrycrdb/v0.33.1) (2026-12-19)


### Bug Fixes

* **quarry:** deprecate the modules, moved to github.com/ashtonian/quarry ([#644](https://github.com/ashtonian/pkg/issues/644)) ([ae3df6a](https://github.com/ashtonian/pkg/commit/ae3df6a776e7308775ed20da934149f9a0223bbb))

## [0.33.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.32.0...quarry/quarrycrdb/v0.33.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* **quarry:** Provider.Check and a resource's first request refuse a DatabaseDefault column, or a key column under DatabaseKeys, that has no default in the schema, which a create used to fill with NULL or fail on. Give the column its DEFAULT, or make the key an identity, in a migration.

### Bug Fixes

* **quarry:** one rule for what each write stores, with document member defaults, required fields and constraints ([#638](https://github.com/ashtonian/pkg/issues/638)) ([6f319ba](https://github.com/ashtonian/pkg/commit/6f319ba7a6a7cc03b21fdd525eea782e9fb4b32d))

## [0.32.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.31.0...quarry/quarrycrdb/v0.32.0) (2026-12-17)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.31.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.30.0...quarry/quarrycrdb/v0.31.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* **quarry:** a number in an untyped JSON column (map[string]any, []any, any, or one nested in a struct) reads as a json.Number, not a float64. Code that asserts v.(float64) on such a member now panics, or gets false with the second result: assert v.(json.Number) and call Float64 or Int64, add a json.Number case to a type switch, or declare the member in a struct field of its type. An expected document in a test holds json.Number("2"), not float64(2). A row whose document holds a number float64 rounds, or one stored with trailing zeros (1.50), gets another rowtag.Digest tag, so an ETag a client kept for it no longer matches. An answer asked for in MessagePack is in JSON, by its Content-Type, where its document holds an integer beyond 64 bits or a number beyond float64's range, the first of which was sent rounded before: decode answers by their Content-Type, accept application/json too on a QUERY (406 without it), or store such a number as a string.

### Bug Fixes

* **quarry:** keep a document's numbers exact, judge patched rows and send lists by QUERY ([#612](https://github.com/ashtonian/pkg/issues/612)) ([17899a2](https://github.com/ashtonian/pkg/commit/17899a25179c6de5481d8f43dcb6cf2b9a2b4138)), refs [#608](https://github.com/ashtonian/pkg/issues/608)
* **quarry:** read and write documents in text and json columns as in jsonb ([#615](https://github.com/ashtonian/pkg/issues/615)) ([72e5ca9](https://github.com/ashtonian/pkg/commit/72e5ca9bee8d1121e922d01399e25abba4ed44ca))

## [0.30.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.29.0...quarry/quarrycrdb/v0.30.0) (2026-12-16)


### ⚠ BREAKING CHANGES

* **quarry:** a resource whose key its table does not hold unique fails Provider.Check and its first request; declare the columns of the primary key or of a NOT NULL unique constraint with quarry.PrimaryKey, add the constraint in a migration, or declare quarry.UnverifiedKey() on a resource that only reads.
* **quarry:** filter.Dialect loses AssignedParam, ChangedCondition, ChangedDocumentCondition, MergePatch, ArrayAppend, MemberDocument, SetMember, RemoveMember, HasMember, IsObject, MonotonicStamp, RelationRows, RelationPairRows, InsertRows, InsertParams and ReturnsInsertOrder. patch.SQLDialect and patch.RelationDialect are removed: patch.BuildPatchSQL, patch.ComposedPatch.SQL and patch.RenderPreconditions take a filter.Dialect where they took a patch.SQLDialect, and patch.RenderRelationOp and patch.RenderRelationPairs one where they took a patch.RelationDialect.
* **quarry:** the SettleTimeout, CatalogTimeout, SkipCatalogCheck, RetryBackoff and RetryBackoffMax fields of quarrypgx.Config and quarrycrdb.Config move into an embedded struct the two share. They are still read and set as cfg.SettleTimeout, and their configuration keys are unchanged, but a composite literal can no longer name them, as it cannot name the pool settings.
* **quarry:** quarry.NewProvider takes the internal sqlexec.Config in place of the internal backend.Provider, and quarry.NewTx takes the provider's name and the internal sqlexec.Tx in place of the internal backend.Transaction. Only quarry's provider packages could call either, and quarrysql, quarrypgx and quarrycrdb call the new forms.
* **quarry:** quarry.StatementFailed is removed; the provider packages call internal/backend's. quarry.RetryPolicy is an alias of core.RetryPolicy, and quarry.StatementError and quarry.UnsupportedError are aliases of internal/backend's types, with the same fields and methods, so quarrypgx.Retries and quarrycrdb.Retries take the alias. quarrypgx.Database and quarrycrdb.Database embed pgxconn.Pools where they embedded pgxconn.Database, so their Database field is gone; Provider, Pool, Reader, Ping and Close are unchanged.

### Features

* **quarry:** check keys at startup, name related rows within the tenant, split the JSON codec ([#603](https://github.com/ashtonian/pkg/issues/603)) ([65ff02c](https://github.com/ashtonian/pkg/commit/65ff02c025089f1ae95d2ba4f01f2647c68cb9d8))


### Code Refactoring

* **quarry:** land the review's structural refactors and API pruning ([#595](https://github.com/ashtonian/pkg/issues/595)) ([8500faf](https://github.com/ashtonian/pkg/commit/8500faf01e921b7d8ab3fd36f534d8f9f234b360))

## [0.29.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.28.0...quarry/quarrycrdb/v0.29.0) (2026-12-14)


### Bug Fixes

* **quarry:** land the review's defect fixes: transactions, HTTP, clients and request bounds ([#590](https://github.com/ashtonian/pkg/issues/590)) ([6d6da26](https://github.com/ashtonian/pkg/commit/6d6da2661f2dc5233f91c686f685cac4ae269523))

## [0.28.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.27.0...quarry/quarrycrdb/v0.28.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **quarry:** core.ConstraintError (quarry.ConstraintError) has no Relation field.
* **quarry:** github.com/ashtonian/pkg/quarry/quarrymem gets no release past its deprecated one. Use quarrysql with the default :memory: DSN, or a WAL database file where reads must run beside a write.

### Features

* **quarry:** remove the quarrymem provider ([#576](https://github.com/ashtonian/pkg/issues/576)) ([68c95a1](https://github.com/ashtonian/pkg/commit/68c95a194366d98d3d51bfbcfc0ab651f7fa1514))

## [0.27.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.26.1...quarry/quarrycrdb/v0.27.0) (2026-12-14)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.26.1](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.26.0...quarry/quarrycrdb/v0.26.1) (2026-12-14)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.26.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.25.0...quarry/quarrycrdb/v0.26.0) (2026-12-13)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.25.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.24.1...quarry/quarrycrdb/v0.25.0) (2026-12-04)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.24.1](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.24.0...quarry/quarrycrdb/v0.24.1) (2026-12-03)


### Miscellaneous Chores

* **quarry/quarrycrdb:** Synchronize quarry versions

## [0.24.0](https://github.com/ashtonian/pkg/compare/quarry/quarrycrdb/v0.23.0...quarry/quarrycrdb/v0.24.0) (2026-12-03)


### ⚠ BREAKING CHANGES

* **quarry:** Resource.Relate, Resource.MustRelate and RelatedResource are removed. HasMany, BelongsTo and ManyToMany take a definition (AnyDefinition). Declare relations in a model, built as the call NewModel(Related(owner, name, rel), ...), and bind them with Model.Bind and Of. ErrProviderMismatch is a transaction's alone.
* **quarry:** quarry/client's handle types and constructors take the row type first (NewField[T, V], NewText[T], NewRelation[T, R, K], NewReference[T, R, K], NewElements[T, E, V] and the rest); Filter is Cond[T], ListParams, Sort, Order and SortKey take the row type, and an empty condition names its row (Cond[T]{}, Or[T]()). ErrElementCondition is gone: such a condition does not compile. quarryclient.FacetParams is FacetParams[T]. Resource.Query is Resource.QueryStatement.
* **quarry:** include_total takes exact or estimated, in a query string and a list body alike; true, or a JSON boolean, is E2067. filter.ListWithCount(bool) is filter.ListWithTotal(filter.Total); quarry.ListInput.IncludeTotal and client.ListParams.IncludeTotal are a total, and ListRequest.IncludeTotal() is Total(). The TypeScript SDK's includeTotal is "exact" or "estimated". filter.Dialect gains EstimateRows, which a Dialect implemented outside quarry adds.
* **quarry:** quarryhttp keeps only the binding (New, Mount, Read, Send, WithCodec, WithErrorHandler, WithReporter); its parsers, writers, item helpers, schema handlers and Status are removed. WithErrorHandler takes the ResponseWriter and answers the error the route returned, and WithReporter observes what the binding could not write. A list's POST body moves to {collection}/query, facets to a list with page_size=0, and PatchFailure is client.Failure, whose missing-key code is E2101.
* **quarry:** The schema document's operations list delete, and restore on a resource with a DeletedColumn, by default, which changes every resource's revision and ETag; Operations refuses restore without a deleted column. DeletedColumn must be a timestamp that holds NULL (*time.Time, sql.NullTime). The catalog check refuses a has-many whose related table holds no enforced foreign key to its owner, under the default rule too: declare quarry.OnDelete(quarry.Orphan) for rows meant to outlive their owner, or add the foreign key. quarrysql.Open enforces foreign keys on every connection (no_foreign_keys turns it off) and refuses a DSN that sets _pragma=foreign_keys; a database opened for quarrysql.New needs _pragma=foreign_keys(1) for any rule but Orphan. SQLite's catalog read reports a constraints stage after catalog. ErrWriteScope's message names any write's scope.
* **quarry:** The schema document's operations list replace by default, which changes every resource's revision and ETag. Status answers E2092 with 409, a status no code had. E2090 and E2091 also mean a replace body's member left out or not stored.
* **quarry:** patch.RelationDialect gains RelationPairRows, which filter.Dialect implements; a relation dialect the application implements adds it. ErrWriteScope (ErrUpdateScope) reads "a write reaches only its tenant's live rows", which read "an update reaches only its tenant's live rows". The schema document's operations list create by default, which changes every resource's revision and ETag. E2085 also means a created row the scope's policy does not admit.
* **quarry:** a SQLite provider now reads its catalog: Provider.Check and a resource's first request refuse a table no schema holds with ErrTableNotFound, and a declared Unique no unique index holds with a *DeclarationError, where they returned nil; a request's first statement is preceded by the catalog stage, and an observer sees it. A declared Unique is now enforced by the memory provider, whose Put and updates refuse a value another row holds with ErrConflict. A write in a CockroachDB follower read is refused as the capability "writes in a follower read", which was "updates in a follower read".
* **quarry:** UpdateBatch and BuildUpdateBatch no longer take UpdateBatchLimits, which is removed: the resource's WriteLimits and a call's WithLimits bound them, through Limits. An update by keys or by a filter is now bounded too, to 500 rows unless the limits say otherwise, and fails with ErrTooManyRows past it. UpdateOption is an interface, and Stamp, StampSQL and WithLimits return WriteOption. A Stamp of another column no longer replaces an earlier one: each column is stamped. The immutable struct tag key is retired, and schema generation refuses it; the schema document's version is 2, with each field's immutable member replaced by writable (quarry.SchemaVersion, client.SchemaVersion and the SDK's SCHEMA_VERSION are 2, client.FilterFieldSchema.Immutable and the SDK's FilterFieldSchema.immutable are removed, and client.PatchPathSchema embeds client.ValueSchema). Define refuses quarry:"patch", "create" or "server" on the key, tenant, soft-delete and lifecycle columns, so a request no longer soft-deletes a row by patching its deleted column, and refuses a Stamp of the soft-delete column. The server patch schema admits quarry:"create" fields.
* **quarry:** a resource that declares no search mode searches by substring on every provider. On PostgreSQL and CockroachDB, drills no longer finds "drill" and rill now does; build the resource with quarry.SearchLanguage("english") to keep stemmed search. SQLite folds non-ASCII letters in a search, and needs quarry_fold registered (quarrysql.Register, or quarrysql.Functions on another driver). The memory provider answers a search instead of refusing it, and New refuses SearchLanguage on SQLite and the memory provider. core.WithSearchLanguage and SchemaGenerator.SearchLanguage are removed: use quarry.SearchLanguage, or set filter.SearchSchema.Language. A refusal of stemmed search names the capability "language search" (UnsupportedError.Capability), and filter.Dialect gains the unexported languageSearch method.

### Features

* **quarry:** the write verbs, the HTTP contract and typed clients ([#533](https://github.com/ashtonian/pkg/issues/533)) ([c5903b3](https://github.com/ashtonian/pkg/commit/c5903b369c243d77a47411de576750729334d32c)), refs [#503](https://github.com/ashtonian/pkg/issues/503)

## [0.23.0](https://github.com/ashtonian/pkg/compare/parse/parsecrdb/v0.22.0...quarry/quarrycrdb/v0.23.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **quarry:** import github.com/ashtonian/pkg/quarry in place of github.com/ashtonian/pkg/parse. parsehttp is quarryhttp, parseprovider is quarryprovider, parsesql is quarrysql, parsepgx is quarrypgx, parsememory is quarrymem, parsecrdb is quarrycrdb, and parse/client/resource is quarry/client/quarryclient. parse.NewResource and parse.MustResource are quarry.New and quarry.MustNew. The struct tag key is quarry, the reserved column prefix quarry__, an error's text starts "quarry: ", and core.Tags.Parse is core.Tags.Quarry. The example server's environment variables start QUARRY_, and the TypeScript SDK is @ashtonian/quarry.

### Features

* **quarry:** rename parse to quarry ([#517](https://github.com/ashtonian/pkg/issues/517)) ([ecd6287](https://github.com/ashtonian/pkg/commit/ecd62876b0848795bc8e89ce8d4a4373bc9d4cd9)), refs [#494](https://github.com/ashtonian/pkg/issues/494) [#495](https://github.com/ashtonian/pkg/issues/495) [#497](https://github.com/ashtonian/pkg/issues/497) [#496](https://github.com/ashtonian/pkg/issues/496)

## [0.22.0](https://github.com/ashtonian/pkg/compare/parse/parsecrdb/v0.21.0...parse/parsecrdb/v0.22.0) (2026-12-02)


### ⚠ BREAKING CHANGES

* **parse:** filter.Dialect and patch.RelationDialect gain EquatedKey(c, other core.KeyColumn, t core.TypeInfo) (string, error); a patch.RelationDialect implemented outside parse must add it. A filter.CockroachDialect without the catalog of a relation's tables refuses a join of text keys with ErrCatalogUnchecked; type it with WithCatalog and parsecrdb.ReadCatalog.
* **parse:** Provider.Check is Check(ctx, tables ...string), so a method value or an interface naming Check(context.Context) error no longer matches. ErrCatalogUnchecked's message reads "not yet read by a catalog check: call Provider.Check, naming any table no resource names, before building statements". parsecrdb.ReadCatalog reads a dotted name as schema.table.
* **parse:** interval filters compare by value on every provider: {"retention":"P30D"} matches stored 1 mon, 30 days and 720:00:00, and $ne and $nin exclude them. filter.Dialect gains the unexported intervalOrder method. core.IntervalKey is new, and an interval's core.Scalar holds it, so Scalar.Value and Scalar.CanonicalText have none for an interval, and filter.NewKeyValueOrder refuses an interval key (core.ErrIntervalKey). SQLite's interval filters call parse_interval_key: parsesql.Register installs it, and an application on another SQLite driver must register it from parsesql.Functions(), or each fails with "no such function: parse_interval_key". A patch policy's AllowedValues and DeniedValues compare intervals by value: denying P1M denies P30D and PT720H, which a respelling used to evade, and allowing P1M allows them.
* **parse:** filter.Dialect.AssignedParam and patch.SQLDialect.AssignedParam return (string, error). filter.CockroachDialect refuses, with an error wrapping parse.ErrCatalogUnchecked, a `$in`, `$nin` or key set and an array `$contains` that may hold text, a value written whole and an array append over a table its catalog lacks, and a patch rendered without patch.WithTable. Read the tables' catalog with parsecrdb.ReadCatalog and compile for dialect.WithCatalog(catalog).
* **parse:** filter.Dialect gains Typed. core gains ErrCatalogUnchecked, which parse re-exports. On CockroachDB, BuildList, BuildFacets, IncludeQueries, ListQuery, BuildUpdate and BuildUpdateBatch return ErrCatalogUnchecked until Provider.Check has read every table the resource's statements name. backend.Resource gains Relations and Tables.
* **parse:** filter.Dialect gains WithCatalog and AssignedParam, and its ArrayAppend, like patch.SQLDialect's, takes the table and column appended to. patch.SQLDialect gains AssignedParam, and ComposePatch refuses WithTable, a rendering option. core gains Catalog and CatalogColumn. A resource's request now awaits its catalog check before it is composed, so a request that fails both reports the check's error.
* **parse:** on PostgreSQL and CockroachDB a resource whose enum declaration the catalog contradicts is refused by its first request, and by Check, with *parse.EnumMismatchError, where its statements ran before; declare the type's labels in its order. Each resource's first request reads the catalog first, reported to an observer as acquire and catalog stages of the new operation check.
* **parse:** on SQLite and the memory provider a key of inet or cidr values pages, and CompareCanonical orders such values, in PostgreSQL's network order instead of by canonical text, so a walk in progress across the upgrade may skip or repeat rows. SQLite needs parse_network_key (parsesql.Register installs it; another driver registers it from parsesql.Functions()) on every connection that lists such a resource, and an index on parse_network_key(key) to serve its pages. On CockroachDB, NewResource and filter.NewListQuery refuse a resource keyed by an inet or cidr column.

### Features

* **parse:** add the CockroachDB provider and hold every provider to a seeded workload ([#510](https://github.com/ashtonian/pkg/issues/510)) ([4ab633e](https://github.com/ashtonian/pkg/commit/4ab633e2e31139d3699188c5510fbc26699a4cb7))
* **parse:** check key and enum columns against the catalog, and compare intervals by value ([#514](https://github.com/ashtonian/pkg/issues/514)) ([25f85e3](https://github.com/ashtonian/pkg/commit/25f85e30ed60bd3c404d5bb3130987de6db26784)), refs [#479](https://github.com/ashtonian/pkg/issues/479)


### Bug Fixes

* **parse:** point the parse modules to quarry, their new name ([#516](https://github.com/ashtonian/pkg/issues/516)) ([acee5c6](https://github.com/ashtonian/pkg/commit/acee5c60a441d2a30dbaf7b02854b4f398574111)), refs [#493](https://github.com/ashtonian/pkg/issues/493)
