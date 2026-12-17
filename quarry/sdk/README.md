# quarry/sdk

Client SDKs for APIs built on `quarry`. Each speaks the server's wire contract — the `filter.Param*` list parameters, `filter.Page` responses, the `{code, message, details}` error body or an RFC 9457 problem document — and performs client-side validation backed by shared fixtures. The server remains authoritative for validation and authorization.

## Subpackages

| Package | Language |
|---|---|
| [TypeScript SDK](ts/README.md) | TypeScript / JavaScript (`@ashtonian/quarry`) |

## Invariants

- Filter, sort and list-request validation agrees with the Go server on every case in `testdata/filter_conformance.json`, and patch validation on every case in `testdata/patch_conformance.json` (validity and E-code), each validated against the schema documents the corpus records the registry serving. The rows an expansion carries per item, and the refusal of a list's expansions, agree with the server on every case in `testdata/expand_conformance.json`, and the refusal of a list for no rows on every case in `testdata/no_rows_conformance.json`, as quarry's Go client does.
- Every request the client sends equals one `testdata/sdk_wire.json` records as quarry's Go client builds it, and every answer it reads is one quarry's handlers gave that request: pages forward and backward, a total, a list that matches nothing (`items: []`), lists over GET, POST and QUERY (a total, a field mask, a walk's second page, expansions, facets alone), facet counts, a patch of one row and of several with a key that updated none, the schema documents, a request's view (its schema document, with its own revision, and a list on the path it declares), a 404 and a 422 error body.
- A schema document is cached by its registry name and identified by its `revision`: fetched again with the same revision, it keeps the cached object and the validator built from it; a new revision replaces both. A cached document is fresh for `schemaMaxAge` and dropped by `invalidateSchemas`. Past `schemaMaxAge`, `schema()` and `validator()` wait for the document to be fetched again, while a validating call validates against the cached one as it is fetched again in the background, keeping it when that fetch fails. A validating call refused against a cached document is validated once more against the documents the server serves now, and sent for the server to decide when they cannot be fetched.
- The fixtures are regenerated from Go (`-update`) and fail their Go tests when stale; Go tests also require the filter corpus to hold a valid and an invalid case for every operator and every filterable type.

## References

[Package overview](../README.md) · [HTTP contract](../docs/http-errors.md) · [Client limitations](../docs/integrations.md#typescript-client)
