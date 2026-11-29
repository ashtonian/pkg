# Capability matrix

[Package overview](../README.md) · [Choosing a provider](providers.md)

What each provider runs of what a request can ask. Every cell says what the provider does and links each case of parse's database corpus ([`internal/corpus`](../internal/corpus/)) that executes it there; each provider's `TestCorpus` runs every case: [`parsesql`](../parsesql/corpus_integration_test.go) on SQLite, [`parsepgx`](../parsepgx/corpus_integration_test.go) on PostgreSQL and [`parsememory`](../parsememory/corpus_integration_test.go) on the memory provider. A case runs alone, in the provider's module, as `go test -tags=integration -run 'TestCorpus/<case>$' .`; the PostgreSQL provider's needs the server ([operations](operations.md)).

| A cell that says | Means |
|---|---|
| implemented | The provider runs it as the guides describe, and the linked cases assert what it returns and writes. |
| experimental | The provider runs it under a contract that may still change. |
| unsupported | The provider refuses it before anything runs, and the linked cases assert the refusal. |

The matrix is rendered from the code. The corpus declares each row and the providers that do not implement it (`capabilities.go`), and each case the rows it executes; a case asserting a refusal asks that declaration whether to expect one, so a row cannot claim what a provider does not do. `TestCapabilityMatrix` holds every field type, JSON Patch operation and operation a provider may lack to a row and renders the tables below, and `make docs-check` runs it: a row no case covers on a provider, a renamed row and a renamed or moved case each fail it until the tables are rewritten (`go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/`, in the parse module).

## Filters by type

Each type's row is the operators it takes, as the [type capabilities](queries.md#type-capabilities) table lists them; relation filters take the target key's ([relations](relations.md)). Where the providers' answers differ in order or folding, the type capabilities section says how.

<!-- BEGIN rendered capabilities-filters: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| Type | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| string | implemented: [FilterMatrix](../internal/corpus/filter.go), [FoldMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [FoldMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [FoldMatrix](../internal/corpus/filter.go) |
| int | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) |
| float | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) |
| decimal | implemented: [DecimalMatrix](../internal/corpus/filter.go), [FilterMatrix](../internal/corpus/filter.go) | implemented: [DecimalMatrix](../internal/corpus/filter.go), [FilterMatrix](../internal/corpus/filter.go) | implemented: [DecimalMatrix](../internal/corpus/filter.go), [FilterMatrix](../internal/corpus/filter.go) |
| bool | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) |
| timestamp | implemented: [FilterMatrix](../internal/corpus/filter.go), [Timestamps](../internal/corpus/values.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [Timestamps](../internal/corpus/values.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [Timestamps](../internal/corpus/values.go) |
| date | implemented: [CivilDateSQL](../internal/corpus/values.go) | implemented: [CivilDateSQL](../internal/corpus/values.go) | implemented: [CivilDateSQL](../internal/corpus/values.go) |
| time | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) |
| interval | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) |
| inet | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) |
| cidr | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) |
| macaddr | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) | implemented: [SQLTextValuesSQL](../internal/corpus/values.go) |
| uuid | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go) |
| json | implemented: [FilterMatrix](../internal/corpus/filter.go), [HasKey](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [HasKey](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [HasKey](../internal/corpus/filter.go) |
| array | implemented: [ArrayMatrix](../internal/corpus/facets.go), [FilterMatrix](../internal/corpus/filter.go) | implemented: [ArrayMatrix](../internal/corpus/facets.go), [FilterMatrix](../internal/corpus/filter.go) | implemented: [ArrayMatrix](../internal/corpus/facets.go), [FilterMatrix](../internal/corpus/filter.go) |
| object | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) |
| any | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) | implemented: [StructAndBinaryFilters](../internal/corpus/filter.go) |
| geo | implemented: [FilterMatrix](../internal/corpus/filter.go), [GeoMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [GeoMatrix](../internal/corpus/filter.go) | implemented: [FilterMatrix](../internal/corpus/filter.go), [GeoMatrix](../internal/corpus/filter.go) |
| relation | implemented: [RelationE2E_Filter_TenantScopedJunction](../internal/corpus/junction.go), [DeclaredRelations](../internal/corpus/relation.go), [RelationAlgebra](../internal/corpus/relation.go) | implemented: [RelationE2E_Filter_TenantScopedJunction](../internal/corpus/junction.go), [DeclaredRelations](../internal/corpus/relation.go), [RelationAlgebra](../internal/corpus/relation.go) | implemented: [RelationE2E_Filter_TenantScopedJunction](../internal/corpus/junction.go), [DeclaredRelations](../internal/corpus/relation.go), [RelationAlgebra](../internal/corpus/relation.go) |

<!-- END rendered capabilities-filters -->

## Lists

A list's filters, sorts and pages ([lists and keyset pagination](queries.md#lists-and-keyset-pagination)), its search and facets ([search and facets](queries.md#search-and-facets)), its includes and expansions ([relations](relations.md)) and its field mask ([field mask](queries.md#field-mask)). SQLite searches for the phrase, folding ASCII case; PostgreSQL by full-text search. How each provider holds a list to one snapshot, and what it refuses for one, is in [choosing a provider](providers.md#capabilities).

<!-- BEGIN rendered capabilities-lists: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| List | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| `$and`, `$or`, `$not` | implemented: [Integration_MultiCondition](../internal/corpus/products.go), [Integration_NotOperator](../internal/corpus/products.go), [Integration_OrOperator](../internal/corpus/products.go) | implemented: [Integration_MultiCondition](../internal/corpus/products.go), [Integration_NotOperator](../internal/corpus/products.go), [Integration_OrOperator](../internal/corpus/products.go) | implemented: [Integration_MultiCondition](../internal/corpus/products.go), [Integration_NotOperator](../internal/corpus/products.go), [Integration_OrOperator](../internal/corpus/products.go) |
| Declared JSON paths | implemented: [PathMatrix](../internal/corpus/filter.go), [PathNumberFilters](../internal/corpus/walks.go) | implemented: [PathMatrix](../internal/corpus/filter.go), [PathNumberFilters](../internal/corpus/walks.go) | implemented: [PathMatrix](../internal/corpus/filter.go), [PathNumberFilters](../internal/corpus/walks.go) |
| Sorts and keyset pages, both ways | implemented: [Integration_CursorWalkNoLossNoDup](../internal/corpus/keyset.go), [KeysetWalk](../internal/corpus/keyset.go), [PathWalks](../internal/corpus/keyset.go) | implemented: [Integration_CursorWalkNoLossNoDup](../internal/corpus/keyset.go), [KeysetWalk](../internal/corpus/keyset.go), [PathWalks](../internal/corpus/keyset.go) | implemented: [Integration_CursorWalkNoLossNoDup](../internal/corpus/keyset.go), [KeysetWalk](../internal/corpus/keyset.go), [PathWalks](../internal/corpus/keyset.go) |
| Composite primary keys | implemented: [CompositeKeyPaging](../internal/corpus/key.go), [CompositeKeyUpdates](../internal/corpus/key.go), [CompositeKeyRelations](../internal/corpus/relation.go) | implemented: [CompositeKeyPaging](../internal/corpus/key.go), [CompositeKeyUpdates](../internal/corpus/key.go), [CompositeKeyRelations](../internal/corpus/relation.go) | implemented: [CompositeKeyPaging](../internal/corpus/key.go), [CompositeKeyUpdates](../internal/corpus/key.go), [CompositeKeyRelations](../internal/corpus/relation.go) |
| Totals (`include_total`) | implemented: [Integration_ListQuery_WithCount](../internal/corpus/products.go) | implemented: [Integration_ListQuery_WithCount](../internal/corpus/products.go) | implemented: [Integration_ListQuery_WithCount](../internal/corpus/products.go) |
| Full-text search (`search`) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReservedIdentifiers](../internal/corpus/identifiers.go), [WidgetLists](../internal/corpus/pages.go) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReservedIdentifiers](../internal/corpus/identifiers.go), [WidgetLists](../internal/corpus/pages.go) | unsupported: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReservedIdentifiers](../internal/corpus/identifiers.go), [WidgetLists](../internal/corpus/pages.go) |
| Terms and range facets | implemented: [BuildFacetQuery_RoundTrip_Order](../internal/corpus/facets.go), [DecimalMatrix](../internal/corpus/filter.go), [Integration_Facets](../internal/corpus/products.go) | implemented: [BuildFacetQuery_RoundTrip_Order](../internal/corpus/facets.go), [DecimalMatrix](../internal/corpus/filter.go), [Integration_Facets](../internal/corpus/products.go) | implemented: [BuildFacetQuery_RoundTrip_Order](../internal/corpus/facets.go), [DecimalMatrix](../internal/corpus/filter.go), [Integration_Facets](../internal/corpus/products.go) |
| Relation facets | implemented: [BuildFacetQuery_RelationFacet_KeysByCodePoint](../internal/corpus/facets.go), [RelationE2E_Facet_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Facets](../internal/corpus/relation.go) | implemented: [BuildFacetQuery_RelationFacet_KeysByCodePoint](../internal/corpus/facets.go), [RelationE2E_Facet_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Facets](../internal/corpus/relation.go) | implemented: [BuildFacetQuery_RelationFacet_KeysByCodePoint](../internal/corpus/facets.go), [RelationE2E_Facet_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Facets](../internal/corpus/relation.go) |
| JSON path facets | implemented: [PathFacets](../internal/corpus/facets.go), [PathNumberFacets](../internal/corpus/walks.go) | implemented: [PathFacets](../internal/corpus/facets.go), [PathNumberFacets](../internal/corpus/walks.go) | implemented: [PathFacets](../internal/corpus/facets.go), [PathNumberFacets](../internal/corpus/walks.go) |
| Includes (`include`) | implemented: [RelationE2E_Include_CapPerOwner](../internal/corpus/junction.go), [RelationE2E_Include_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Includes](../internal/corpus/relation.go) | implemented: [RelationE2E_Include_CapPerOwner](../internal/corpus/junction.go), [RelationE2E_Include_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Includes](../internal/corpus/relation.go) | implemented: [RelationE2E_Include_CapPerOwner](../internal/corpus/junction.go), [RelationE2E_Include_TenantScoped](../internal/corpus/junction.go), [DeclaredRelations_Includes](../internal/corpus/relation.go) |
| Expansions (`expand`) | implemented: [Expand_Caps](../internal/corpus/expand.go), [Expand_Governed](../internal/corpus/expand.go), [Expand_Masks](../internal/corpus/expand.go), [Expand_Relations](../internal/corpus/expand.go), [Expand_SelfRelations](../internal/corpus/expand.go) | implemented: [Expand_Caps](../internal/corpus/expand.go), [Expand_Governed](../internal/corpus/expand.go), [Expand_Masks](../internal/corpus/expand.go), [Expand_Relations](../internal/corpus/expand.go), [Expand_SelfRelations](../internal/corpus/expand.go) | implemented: [Expand_Caps](../internal/corpus/expand.go), [Expand_Governed](../internal/corpus/expand.go), [Expand_Masks](../internal/corpus/expand.go), [Expand_Relations](../internal/corpus/expand.go), [Expand_SelfRelations](../internal/corpus/expand.go) |
| Field masks (`fields`) | implemented: [Expand_Masks](../internal/corpus/expand.go), [ListPartial_ReadsTheMaskAndWhatThePageNeeds](../internal/corpus/partial.go) | implemented: [Expand_Masks](../internal/corpus/expand.go), [ListPartial_ReadsTheMaskAndWhatThePageNeeds](../internal/corpus/partial.go) | implemented: [Expand_Masks](../internal/corpus/expand.go), [ListPartial_ReadsTheMaskAndWhatThePageNeeds](../internal/corpus/partial.go) |
| A list in a POST body | implemented: [ListBodyTransport](../internal/corpus/list.go) | implemented: [ListBodyTransport](../internal/corpus/list.go) | implemented: [ListBodyTransport](../internal/corpus/list.go) |
| One snapshot per list (`parse.OneSnapshot`) | implemented: [OneSnapshot_ListsInTransactionsThatHoldOne](../internal/corpus/transactions.go) | implemented: [OneSnapshot_ListsInTransactionsThatHoldOne](../internal/corpus/transactions.go) | implemented: [OneSnapshot_ListsInTransactionsThatHoldOne](../internal/corpus/transactions.go) |

<!-- END rendered capabilities-lists -->

## Updates

A resource's updates ([resource updates](patches.md#resource-updates)). An update composes into one statement per row, which `move`, `copy` and `test` do not compile to, so every provider refuses them (E2070, E2068: [SQL compilation](patches.md#sql-compilation)); the memory provider applies the same composed update to its rows (`patch.ComposedPatch.Apply`) and refuses what the SQL providers refuse.

<!-- BEGIN rendered capabilities-updates: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| Update | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| JSON Patch `add` | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `remove` | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `replace` | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `move` | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `copy` | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `test` | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | unsupported: [PatchOperations](../internal/corpus/patch.go) |
| JSON Patch `array_append` | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go), [ComposedPatch_ApplyAgreesWithTheDatabase](../internal/corpus/patch_storage.go) | implemented: [PatchOperations](../internal/corpus/patch.go) |
| Merge Patch | implemented: [MergePatch_MapKeys](../internal/corpus/update.go), [TypedMergePatchPreservesSiblings](../internal/corpus/update.go) | implemented: [MergePatch_MapKeys](../internal/corpus/update.go), [TypedMergePatchPreservesSiblings](../internal/corpus/update.go) | implemented: [MergePatch_MapKeys](../internal/corpus/update.go), [TypedMergePatchPreservesSiblings](../internal/corpus/update.go) |
| Document members (`/attrs/color`) | implemented: [PathPatches](../internal/corpus/update.go), [Update_Members](../internal/corpus/update.go) | implemented: [PathPatches](../internal/corpus/update.go), [Update_Members](../internal/corpus/update.go) | implemented: [PathPatches](../internal/corpus/update.go), [Update_Members](../internal/corpus/update.go) |
| Relation membership changes | implemented: [CompositeKeyRelations](../internal/corpus/relation.go), [DeclaredRelations_Writes](../internal/corpus/relation.go) | implemented: [CompositeKeyRelations](../internal/corpus/relation.go), [DeclaredRelations_Writes](../internal/corpus/relation.go) | implemented: [CompositeKeyRelations](../internal/corpus/relation.go), [DeclaredRelations_Writes](../internal/corpus/relation.go) |
| Batches (`Resource.UpdateBatch`) | implemented: [UpdateBatchDatabase](../internal/corpus/update.go), [UpdateBatch_CanonicalKeys](../internal/corpus/update.go) | implemented: [UpdateBatchDatabase](../internal/corpus/update.go), [UpdateBatch_CanonicalKeys](../internal/corpus/update.go) | implemented: [UpdateBatchDatabase](../internal/corpus/update.go), [UpdateBatch_CanonicalKeys](../internal/corpus/update.go) |
| Skipping unchanged rows (`parse.SkipUnchanged`) | implemented: [SkipUnchanged_Relations](../internal/corpus/update.go), [SkipUnchanged_RowKeys](../internal/corpus/update.go), [SkipUnchanged_WritesOnlyRowsThePatchChanges](../internal/corpus/update.go) | implemented: [SkipUnchanged_Relations](../internal/corpus/update.go), [SkipUnchanged_RowKeys](../internal/corpus/update.go), [SkipUnchanged_WritesOnlyRowsThePatchChanges](../internal/corpus/update.go) | implemented: [SkipUnchanged_Relations](../internal/corpus/update.go), [SkipUnchanged_RowKeys](../internal/corpus/update.go), [SkipUnchanged_WritesOnlyRowsThePatchChanges](../internal/corpus/update.go) |
| Stamps (`parse.Stamp`) | implemented: [BuildUpdate_Stamps](../internal/corpus/update.go) | implemented: [BuildUpdate_Stamps](../internal/corpus/update.go) | implemented: [BuildUpdate_Stamps](../internal/corpus/update.go) |
| Stamps the database evaluates (`parse.StampSQL`) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [BuildUpdate_Stamps](../internal/corpus/update.go), [UpdateBatchDatabase](../internal/corpus/update.go) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [BuildUpdate_Stamps](../internal/corpus/update.go), [UpdateBatchDatabase](../internal/corpus/update.go) | unsupported: [ProviderCapabilities](../internal/corpus/capabilities.go), [BuildUpdate_Stamps](../internal/corpus/update.go), [UpdateBatchDatabase](../internal/corpus/update.go) |
| Counters (`parse.Increment`) | implemented: [BuildUpdate_Increments](../internal/corpus/update.go) | implemented: [BuildUpdate_Increments](../internal/corpus/update.go) | implemented: [BuildUpdate_Increments](../internal/corpus/update.go) |

<!-- END rendered capabilities-updates -->

## Scopes and policies

What a request's `parse.Scope` holds a list or an update to: its tenant, its deleted rows and the server's policies ([policy constraints](queries.md#policy-constraints)). The memory provider evaluates no SQL, so it refuses a policy holding raw SQL.

<!-- BEGIN rendered capabilities-scopes: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| Scope | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| Tenants (`parse.TenantColumn`) | implemented: [RelationE2E_Filter_CrossTenantBlocked](../internal/corpus/junction.go), [IntegerTenantKeys](../internal/corpus/tenant.go), [TenantKeyGraph](../internal/corpus/tenant.go) | implemented: [RelationE2E_Filter_CrossTenantBlocked](../internal/corpus/junction.go), [IntegerTenantKeys](../internal/corpus/tenant.go), [TenantKeyGraph](../internal/corpus/tenant.go) | implemented: [RelationE2E_Filter_CrossTenantBlocked](../internal/corpus/junction.go), [IntegerTenantKeys](../internal/corpus/tenant.go), [TenantKeyGraph](../internal/corpus/tenant.go) |
| Soft-deleted rows (`parse.DeletedColumn`) | implemented: [WidgetLists](../internal/corpus/pages.go) | implemented: [WidgetLists](../internal/corpus/pages.go) | implemented: [WidgetLists](../internal/corpus/pages.go) |
| Field policies (`filter.PolicyConstraint`) | implemented: [PolicyMatrix](../internal/corpus/filter.go), [PolicyServerFields](../internal/corpus/policy.go), [Integration_ListQuery_PolicyConstraints](../internal/corpus/products.go) | implemented: [PolicyMatrix](../internal/corpus/filter.go), [PolicyServerFields](../internal/corpus/policy.go), [Integration_ListQuery_PolicyConstraints](../internal/corpus/products.go) | implemented: [PolicyMatrix](../internal/corpus/filter.go), [PolicyServerFields](../internal/corpus/policy.go), [Integration_ListQuery_PolicyConstraints](../internal/corpus/products.go) |
| Membership policies | implemented: [MembershipMatrix](../internal/corpus/filter.go) | implemented: [MembershipMatrix](../internal/corpus/filter.go) | implemented: [MembershipMatrix](../internal/corpus/filter.go) |
| Raw SQL policies (`filter.PolicyConstraint.RawSQL`) | implemented: [RawPolicy](../internal/corpus/policy.go) | implemented: [RawPolicy](../internal/corpus/policy.go) | unsupported: [RawPolicy](../internal/corpus/policy.go) |

<!-- END rendered capabilities-scopes -->

## Transactions

A resource runs in a transaction its provider began, or in the application's own that the provider package wraps (`Resource.In`). What each provider's transactions isolate is in [choosing a provider](providers.md#capabilities).

<!-- BEGIN rendered capabilities-transactions: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| Transaction | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| The provider's (`Provider.Begin`, `Resource.In`) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) |
| The application's own (`parsesql.Tx`, `parsepgx.Tx`, `parsememory.Tx`) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) | implemented: [In_TransactionsOfItsProvider](../internal/corpus/transactions.go) |

<!-- END rendered capabilities-transactions -->

## Operations that need SQL

The operations a provider may lack. The memory provider evaluates no SQL and refuses each with a `*parse.UnsupportedError` naming the operation (`errors.Is(err, parse.ErrUnsupported)`); full-text search and stamps the database evaluates, above, are two of them.

<!-- BEGIN rendered capabilities-sql: edit the code, then go test -tags=integration -run TestCapabilityMatrix -update ./internal/corpus/ -->

| Operation | SQLite | PostgreSQL | Memory |
|---|---|---|---|
| SQL builders (`Resource.BuildList`, `Resource.BuildFacets`, `Resource.IncludeQueries`, `Resource.Page`, `Resource.PagePointers`, `Resource.ListQuery`, `Resource.BuildUpdate`, `Resource.BuildUpdateBatch`) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go) | unsupported: [ProviderCapabilities](../internal/corpus/capabilities.go) |
| The application's own statements (`Resource.Query`) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go) | unsupported: [ProviderCapabilities](../internal/corpus/capabilities.go) |
| Computed columns (`parse.ReadExpr`) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReadExpr](../internal/corpus/read_expr.go), [ReadExpr_RelationIncludesCompileTheTargetsPolicy](../internal/corpus/read_expr.go), [ReadExpr_UpdateRereadsAfterRelationChanges](../internal/corpus/read_expr.go) | implemented: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReadExpr](../internal/corpus/read_expr.go), [ReadExpr_RelationIncludesCompileTheTargetsPolicy](../internal/corpus/read_expr.go), [ReadExpr_UpdateRereadsAfterRelationChanges](../internal/corpus/read_expr.go) | unsupported: [ProviderCapabilities](../internal/corpus/capabilities.go), [ReadExpr](../internal/corpus/read_expr.go), [ReadExpr_RelationIncludesCompileTheTargetsPolicy](../internal/corpus/read_expr.go), [ReadExpr_UpdateRereadsAfterRelationChanges](../internal/corpus/read_expr.go) |

<!-- END rendered capabilities-sql -->
