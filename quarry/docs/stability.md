# Stability

[Package overview](../README.md)

What an application, a client and a database can rely on from one quarry release to the next. quarry is below 1.0, so its Go and TypeScript APIs may break in any minor release. What databases store and what clients read on the wire changes only by adding. Three tiers say which is which.

The tiers cover quarry's modules: `quarry`, its providers (`quarrysql`, `quarrypgx`, `quarrycrdb`, `quarrymem`) and their PostgreSQL transport (`quarry/internal/pgxconn`), the Go clients (`quarry/client`, `quarry/client/quarryclient`) and the TypeScript SDK (`@ashtonian/quarry`). They hold from quarry's first release on; the parse releases before it made no such promise.

## Tier 1: what databases and clients hold

These change only by adding. A replacement takes a new name, and the one it replaces is retired, never reused for anything else.

- **Error codes**, each with its HTTP status and the `details` members it carries ([error codes](http-errors.md#error-codes)). A code that is no longer raised is retired, and [`testdata/retired_error_codes.json`](../testdata/retired_error_codes.json) lists it with the release that last raised it. E2069 and E2080 are retired; parse 0.17.1 last raised them.
- **The wire envelopes** the routes answer with ([HTTP contract](http-errors.md)):
  - a page: `items`, `page_info` (`has_next_page`, `has_prev_page`, `start_cursor`, `end_cursor`, `total_count`), `facets` and their buckets (`key`, `count`), `_relations`, `_truncated` and `_expanded`;
  - a row a get reads (`quarry.Row`): the item's own members, then `_relations`, `_truncated` and `_expanded` ([gets](queries.md#gets)), names no resource's field may encode as;
  - an update: `updated`, and `failed` with each failure's `id`, `code` and `error`;
  - an error: `code`, `message` and `details`, and the members of the [RFC 9457 mapping](http-errors.md#rfc-9457-problem-details);
  - the schema routes' `ETag`, the document's `revision` quoted ([schema routes](http-errors.md#schema-routes)).

  An answer may gain members, so a client ignores the members it does not know.
- **The schema document** ([schema discovery](schema-configuration.md#schema-discovery)). It may gain members, which a client ignores. A member that is removed, renamed or redefined raises the document's `version`, and the Go client and the TypeScript SDK refuse a version that is not theirs.
- **The cursor.** A release reads page tokens of its own generation only ([cursor validation](queries.md#cursor-validation)). A change to a token's members is a new generation, and a token of another generation is answered E2082, so the client starts again from the first page.
- **The SQLite functions** `quarrysql` registers, by name and by result ([functions](../quarrysql/README.md#functions)). Expression indexes in deployed databases name them, so a changed result is a new function.
- **The struct tags** ([struct tags](schema-configuration.md#struct-tags)): the `quarry` key and its capability words, the other keys quarry reads, and the `quarry__` column prefix reserved for the columns quarry's statements compute (`filter.ComputedColumnPrefix`).

## Tier 2: the APIs and the request grammar

The exported Go API of quarry's modules, the TypeScript SDK's exports, and the request grammar (the filter operators, list parameters and patch forms a server accepts, [queries](queries.md)) may break in any minor release while quarry is below 1.0. No cadence batches the breaks. Each break:

- is marked on the commit that makes it, with `!` or a `BREAKING CHANGE` footer that names the replacement; release-please carries the footer into the CHANGELOG as the migration note;
- when it removes something that has a replacement, follows one release in which the old name is `// Deprecated:` and names the replacement (a TSDoc `@deprecated` in the SDK).

## Tier 3: internal and experimental

`internal/` packages, and the capabilities the [capability matrix](capabilities.md) marks experimental, may change in any release.

## 1.0

This document sets no criteria for 1.0. quarry stays below 1.0 until its maintainer declares 1.0.

## How CI holds the tiers

The `api` job of the release-notes workflow reads every pull request as release-please will release it (`tools/release-please/check-stability.mjs`, [how it reads it](../../tools/release-please/README.md#what-a-release-keeps)):

- **Go API breaks, in every released module of the repository** ([API compatibility](../../CONTRIBUTING.md#api-compatibility)). apidiff compares each released module the pull request changes from the merge base to the head, and counts each incompatible change that is also incompatible against the module's latest release tag. A module with one fails the job unless release-please will release it from the pull request as breaking: a commit touching the module marked `!` or carrying a `BREAKING CHANGE` footer, a breaking title over branch commits none of which breaks, or a breaking entry of the commit override. A module with no release yet has nothing to compare, and the job says so. The rule covers every module; the tiers are quarry's alone.
- **Error codes.** `TestCodeCatalog_MatchesItsWireSnapshot` holds the code catalog to [`testdata/error_codes.json`](../testdata/error_codes.json), and `TestCodeCatalog_NeverReusesARetiredCode` holds it apart from the retired codes. The job holds both files to quarry's latest release: a released code stays with its status, in the catalog or among the retired, and a retired code stays retired. The `details` members a code carries are held as far as the recorded exchanges show them, in the error envelope below.
- **Wire envelopes.** `TestWireEnvelopes_MatchTheirBaseline` derives each envelope's members and their JSON types, the schema document's included, from the exchanges [`testdata/sdk_wire.json`](../testdata/sdk_wire.json) records, and holds them to [`testdata/wire_envelopes.json`](../testdata/wire_envelopes.json). The job holds that file to quarry's latest release: no member is dropped and no member's JSON types change. A new member extends the file in the same change (`go test -tags=unit -run TestWireEnvelopes -update .` in this module).

The cursor's generation, the SQLite functions and the struct tags have no ledger; review holds them to Tier 1. The TypeScript SDK's exports and the request grammar have no API check; review holds them to Tier 2.
