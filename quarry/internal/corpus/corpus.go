//go:build integration

// Package corpus is the database-backed suite quarry's providers run: every
// case runs quarry over a fresh database, through resources on a provider
// or through filter's and patch's builders on the database itself, and
// asserts the rows that come back, the rows stored and the statements
// sent. quarrysql's tests run it on SQLite, quarrypgx's on PostgreSQL,
// quarrycrdb's on CockroachDB and quarrymem's on the memory provider
// (Run), so each provider and dialect is held to the same cases. A case that asks a SQL database for what the
// memory provider does not hold (statements of its own, the SQL builders,
// constraints, query plans) names why (sqlCase.sqlOnly), and the Memory
// engine skips it. Each case names the capabilities it executes, which
// docs/capabilities.md renders against each engine (TestCapabilityMatrix).
// The fixtures the root package's and filter's own tests also use live in
// internal/quarrytest.
package corpus

import (
	"slices"
	"testing"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/patch"
)

// sqlCase is one case of the corpus: a subtest of Run.
type sqlCase struct {
	name string
	// only are the kinds of engine the case runs on, for a feature of
	// those engines alone; empty runs it on every engine.
	only []Kind
	// sqlOnly is why the case needs a SQL database, which the Memory
	// engine skips it for; empty runs it there too.
	sqlOnly string
	// covers are the capabilities of the matrix the case executes, or
	// whose refusal it asserts, on every engine it runs on: the case is
	// the test each of their cells links on those engines.
	covers []Capability
	run    func(t *testing.T, engine Engine)
}

// listedOn reports whether the case is a subtest of Run on an engine of
// kind k: every case but one for other engines alone (only).
func (c sqlCase) listedOn(k Kind) bool {
	listedOn := len(c.only) == 0 || slices.Contains(c.only, k)
	return listedOn
}

// runsOn reports whether the case runs on an engine of kind k: listed
// there, and not skipped for needing SQL the Memory engine has none of.
func (c sqlCase) runsOn(k Kind) bool {
	runsOn := c.listedOn(k) && (k != Memory || c.sqlOnly == "")
	return runsOn
}

// filtersOn is the capabilities of filtering fields of each type in types.
func filtersOn(types ...core.FieldType) []Capability {
	out := make([]Capability, len(types))
	for i, ft := range types {
		out[i] = filterOn(ft)
	}
	return out
}

// patchOps is the capabilities of updating rows by each operation in ops.
func patchOps(ops ...patch.PatchOp) []Capability {
	out := make([]Capability, len(ops))
	for i, op := range ops {
		out[i] = patchOp(op)
	}
	return out
}

// sqlCases are the corpus's cases, grouped by the file that holds them
// and sorted by name within it.
func sqlCases() []sqlCase {
	cases := []sqlCase{
		{name: "TypedQuery_WalkClock", run: typedQueryWalkClock},
		{name: "TypedQuery_Pages", run: typedQueryPages},
		{name: "TypedQuery_Relations", run: typedQueryRelations},
		{name: "TypedQuery_Matching", run: typedQueryMatching},
		{name: "ProviderCapabilities", covers: []Capability{LanguageSearch, DatabaseStamps, SQLBuilders, Statements, ComputedColumns, DatabaseFills}, run: providerCapabilities},
		{name: "SearchSubstring", covers: []Capability{Search}, run: searchSubstring},
		{name: "SearchFolds", covers: []Capability{Search}, run: searchFolds},
		{name: "SearchLanguage", covers: []Capability{LanguageSearch}, run: searchLanguage},

		{name: "CatalogCheck_BuildersOnCockroachDBWaitForIt", only: []Kind{SQLite, Postgres, Cockroach}, run: catalogBuildersBeforeCheck},
		{name: "CatalogCheck_ConcurrentFirstRequestsShareOneRead", only: []Kind{Postgres, Cockroach}, run: catalogSharedRead},
		{name: "CatalogCheck_HoldsTheDeleteRules", only: []Kind{SQLite, Postgres, Cockroach}, covers: []Capability{DeleteRules}, run: catalogHoldsTheDeleteRules},
		{name: "CatalogCheck_FindsAColumnAddedLater", only: []Kind{SQLite, Postgres, Cockroach}, run: catalogColumnAddedLater},
		{name: "CatalogCheck_FindsAColumnAsSQLiteNamesIt", only: []Kind{SQLite}, run: catalogSQLiteColumnNames},
		{name: "CatalogCheck_FindsATableCreatedLater", only: []Kind{SQLite, Postgres, Cockroach}, run: catalogTableCreatedLater},
		{name: "CatalogCheck_NothingToCheckWithoutACatalog", only: []Kind{Memory}, run: catalogNothingToCheck},
		{name: "CatalogCheck_ReadInTheRequestsTransaction", only: []Kind{SQLite}, run: catalogReadInTheTransaction},
		{name: "CatalogCheck_ReadsOnlyWhatIsNew", only: []Kind{SQLite, Postgres, Cockroach}, run: catalogIncremental},
		{name: "CatalogCheck_RefusesWhatTheSchemaContradicts", only: []Kind{Postgres, Cockroach}, run: catalogRefusals},
		{name: "CatalogCheck_RefusesAUniqueTheSchemaLacks", only: []Kind{SQLite, Postgres, Cockroach}, covers: []Capability{UniqueConstraints}, run: catalogUniqueRefusals},
		{name: "CatalogCheck_MatchesALiveUniqueToItsPartialIndex", only: []Kind{SQLite, Postgres, Cockroach}, covers: []Capability{LiveUniqueConstraints}, run: catalogLiveUniques},
		{name: "CatalogCheck_HoldsTheReferences", only: []Kind{SQLite, Postgres, Cockroach}, covers: []Capability{References}, run: catalogHoldsTheReferences},
		{name: "CatalogCheck_RetriesAFailedRead", only: []Kind{Postgres, Cockroach}, run: catalogRetry},

		{name: "BuildBaseConstraints_FailClosedWithoutATenant", run: buildBaseConstraintsFailClosedWithoutATenant},
		{name: "ComposeConstraints", run: composeConstraints},
		{name: "KeyConstraint_EmptySetAdmitsNoRow", run: keyConstraintEmptySetAdmitsNoRow},
		{name: "KeyConstraint_SelectsWholeKeys", run: keyConstraintSelectsWholeKeys},
		{name: "PolicyStoredValues", run: policyStoredValues},

		{name: "ExecutorContract", run: executorContract},
		{name: "Observer", run: observer},
		{name: "Reader_ServesReadsOutsideATransaction", only: []Kind{SQLite, Postgres, Cockroach}, run: readerServesReadsOutsideATransaction},

		{name: "Create_ComposesTheRow", covers: []Capability{Creates, Lifecycle, Stamps, Tenants}, run: createComposesTheRow},
		{name: "Create_Conflicts", covers: []Capability{UniqueConstraints}, run: createConflicts},
		{name: "LiveUnique_ConflictsWithLiveRowsAlone", covers: []Capability{LiveUniqueConstraints, SoftDeletes, Restores}, run: liveUniqueConflicts},
		{name: "LiveUnique_UpsertsConflictWithLiveRowsAlone", covers: []Capability{LiveUniqueConstraints, Upserts}, run: liveUniqueUpserts},
		{name: "Create_GeneratesKeys", covers: []Capability{GeneratedKeys}, run: createGeneratesKeys},
		{name: "Create_NamesOrGeneratesKeys", covers: []Capability{NamedOrGeneratedKeys, CreateBatches, Upserts}, run: createNamesOrGeneratesKeys},
		{name: "Create_DefaultsReadTheWriteTime", covers: []Capability{Creates, Lifecycle}, run: createDefaultsReadTheWriteTime},
		{name: "Create_BindsEachResourcesDependencies", run: createBindsEachResourcesDependencies},
		{name: "Create_HoldsThePolicy", covers: []Capability{CreatePolicies, Memberships}, run: createHoldsThePolicy},
		{name: "Create_InTheCallersTransaction", covers: []Capability{ProviderTx, CreateRelations}, run: createInTheCallersTransaction},
		{name: "Create_RefusesBeforeAnyStatement", covers: []Capability{CreateBatches, WriteLimits}, run: createRefusesBeforeAnyStatement},
		{name: "Create_RereadsComputedColumns", covers: []Capability{ComputedColumns, CreateRelations}, run: createRereadsComputedColumns},
		{name: "Create_StoresValuesAsAnUpdateDoes", covers: []Capability{Creates, MergePatch}, run: createStoresValuesAsAnUpdateDoes},
		{name: "Create_PreservesJSONNull", covers: []Capability{Creates}, run: createPreservesJSONNull},
		{name: "Create_StampsTheDatabaseEvaluates", covers: []Capability{DatabaseStamps}, run: createStampsTheDatabaseEvaluates},
		{name: "Create_TakesTheDatabasesKeys", covers: []Capability{DatabaseFills, CreateRelations}, run: createTakesTheDatabasesKeys},
		{name: "Create_WritesThePairs", covers: []Capability{CreateRelations, CreateBatches}, run: createWritesThePairs},
		{name: "Create_OnConflictSkips", covers: []Capability{Upserts, UniqueConstraints, Tenants}, run: createOnConflictSkips},
		{name: "Create_OnConflictMerges", covers: []Capability{Upserts, Stamps, SkipUnchanged, ReplaceHolds}, run: createOnConflictMerges},
		{name: "Create_OnConflictHidesNoRow", covers: []Capability{Upserts, SoftDeletes, Restores, CreatePolicies}, run: createOnConflictHidesNoRow},
		{name: "Create_OnConflictRefusesBeforeAnyStatement", covers: []Capability{Upserts, GeneratedKeys, CreateBatches}, run: createOnConflictRefusesBeforeAnyStatement},
		{name: "Create_OnConflictResolvesRaces", covers: []Capability{Upserts}, run: createOnConflictResolvesRaces},
		{name: "Create_OnConflictInsertsInTheTargetsOrder", only: []Kind{Postgres}, covers: []Capability{Upserts}, run: createOnConflictInsertsInTheTargetsOrder},
		{name: "Create_OnConflictTakesAsManyStatements", covers: []Capability{Upserts, Batches}, run: createOnConflictTakesAsManyStatements},
		{name: "Create_OnConflictWritesThePairs", covers: []Capability{Upserts, DatabaseFills, CreateRelations, RelationWrites}, run: createOnConflictWritesThePairs},

		{name: "BuildDeleteAndRestore_DescribeWhatRuns", covers: []Capability{SQLBuilders, Deletes, HardDeletes, Restores}, run: buildDeleteAndRestoreDescribeWhatRuns},
		{name: "Delete_CarriesOutTheRules", covers: []Capability{DeleteRules}, run: deleteCarriesOutTheRules},
		{name: "Delete_HardRemovesThePairs", covers: []Capability{HardDeletes, SoftDeletes, Tenants}, run: deleteHardRemovesThePairs},
		{name: "Delete_HoldsItsBound", covers: []Capability{Deletes, HardDeletes, WriteLimits}, run: deleteHoldsItsBound},
		{name: "Delete_SoftDeletes", covers: []Capability{Deletes, SoftDeletes, Tenants}, run: deleteSoftDeletes},
		{name: "Delete_StagesUnderItsOperation", covers: []Capability{Deletes, HardDeletes, Restores}, run: deleteStagesUnderItsOperation},
		{name: "Restore_BringsRowsBack", covers: []Capability{Restores, SoftDeletes, WriteLimits}, run: restoreBringsRowsBack},

		{name: "BuildReplace_DescribesWhatRuns", covers: []Capability{SQLBuilders, Replaces, ReplaceHolds, SkipUnchanged}, run: buildReplaceDescribesWhatRuns},
		{name: "Replace_ByTheServer", covers: []Capability{Replaces}, run: replacedBy(byReplace, replaceByTheServer)},
		{name: "Replace_HoldsWhatItDoesNotWrite", covers: []Capability{ReplaceHolds}, run: replacedBy(byReplace, replaceHoldsWhatItDoesNotWrite)},
		{name: "Replace_HoldsANullItCannotClear", covers: []Capability{ReplaceHolds}, run: replacedBy(byReplace, replaceHoldsANullItCannotClear)},
		{name: "Replace_InTheCallersTransaction", covers: []Capability{Replaces, ProviderTx}, run: replaceInTheCallersTransaction},
		{name: "Replace_KeepsWhatNoResponseCarries", covers: []Capability{Replaces}, run: replacedBy(byReplace, replaceKeepsWhatNoResponseCarries)},
		{name: "Replace_LeavesWhatOnlyItsPatchesWrite", covers: []Capability{ReplaceHolds}, run: replacedBy(byReplace, replaceLeavesWhatOnlyItsPatchesWrite)},
		{name: "Replace_NeverCreates", covers: []Capability{Replaces, Tenants, SoftDeletes}, run: replacedBy(byReplace, replaceNeverCreates)},
		{name: "Replace_ResetsWhatTheBodyLeavesOut", covers: []Capability{Replaces, Lifecycle, Stamps}, run: replacedBy(byReplace, replaceResetsWhatTheBodyLeavesOut)},
		{name: "Replace_SkipsWhatItLeaves", covers: []Capability{Replaces, SkipUnchanged}, run: replacedBy(byReplace, replaceSkipsWhatItLeaves)},
		{name: "ReplacePlan_ByTheServer", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, Replaces}, run: replacedBy(byPlan, replaceByTheServer)},
		{name: "ReplacePlan_HoldsWhatItDoesNotWrite", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, ReplaceHolds}, run: replacedBy(byPlan, replaceHoldsWhatItDoesNotWrite)},
		{name: "ReplacePlan_HoldsANullItCannotClear", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, ReplaceHolds}, run: replacedBy(byPlan, replaceHoldsANullItCannotClear)},
		{name: "ReplacePlan_KeepsWhatNoResponseCarries", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, Replaces}, run: replacedBy(byPlan, replaceKeepsWhatNoResponseCarries)},
		{name: "ReplacePlan_LeavesWhatOnlyItsPatchesWrite", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, ReplaceHolds}, run: replacedBy(byPlan, replaceLeavesWhatOnlyItsPatchesWrite)},
		{name: "ReplacePlan_NeverCreates", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, Replaces, Tenants, SoftDeletes}, run: replacedBy(byPlan, replaceNeverCreates)},
		{name: "ReplacePlan_ResetsWhatTheBodyLeavesOut", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, Replaces, Lifecycle, Stamps}, run: replacedBy(byPlan, replaceResetsWhatTheBodyLeavesOut)},
		{name: "ReplacePlan_SkipsWhatItLeaves", sqlOnly: "runs the statements BuildReplace compiles on the database itself", covers: []Capability{SQLBuilders, Replaces, SkipUnchanged}, run: replacedBy(byPlan, replaceSkipsWhatItLeaves)},

		{name: "MembershipWrites_StampTheOwner", covers: []Capability{RelationWrites, Lifecycle, Versions, Stamps}, run: membershipWritesStampTheOwner},
		{name: "MembershipWrites_LeaveWhatTheyDoNotMove", covers: []Capability{RelationWrites, Lifecycle, Versions, SkipUnchanged}, run: membershipWritesLeaveWhatTheyDoNotMove},
		{name: "MembershipWrites_StampOnlyTheRowsThatMove", covers: []Capability{RelationWrites, Lifecycle, Versions}, run: membershipWritesStampOnlyTheRowsThatMove},
		{name: "Version_MovesWithEachWrite", covers: []Capability{Versions}, run: versionMovesWithEachWrite},
		{name: "ForUpdate_LocksTheRows", covers: []Capability{LockingReads}, run: forUpdateLocksTheRows},
		{name: "ForUpdate_HoldsOtherWriters", only: []Kind{Postgres, Cockroach}, covers: []Capability{LockingReads}, run: forUpdateHoldsOtherWriters},
		{name: "Conditional_WritesSerialize", covers: []Capability{LockingReads, ConditionalWrites}, run: conditionalWritesSerialize},
		{name: "Conditional_RefusesAStaleTag", covers: []Capability{ConditionalWrites}, run: conditionalRefusesAStaleTag},
		{name: "Conditional_NamesTheState", covers: []Capability{ConditionalWrites, RowTags}, run: conditionalNamesTheState},
		{name: "Conditional_OnTheRoutes", covers: []Capability{ConditionalWrites}, run: conditionalOnTheRoutes},
		{name: "RowTags_NameTheState", covers: []Capability{RowTags}, run: rowTagsNameTheState},
		{name: "RowTags_DigestWhatTheScopeRelates", covers: []Capability{RowTags}, run: rowTagsDigestWhatTheScopeRelates},
		{name: "RowTags_ExcludeServerFields", covers: []Capability{RowTags, ConditionalWrites}, run: rowTagsExcludeServerFields},
		{name: "Transact_CommitsOrRollsBack", covers: []Capability{Transact}, run: transactCommitsOrRollsBack},
		{name: "Transact_RunsAgainOnlyWhereThePolicyDoes", covers: []Capability{Transact}, run: transactRunsAgainOnlyWhereThePolicyDoes},
		{name: "Transact_RunsAgainAfterALostRace", only: []Kind{Cockroach}, covers: []Capability{Transact}, run: transactRunsAgainAfterALostRace},

		{name: "Delete_ReturnsTheRows", run: deleteReturnsTheRows},
		{name: "Insert_ChunksAtTheParameterBudget", run: insertChunksAtTheParameterBudget},
		{name: "Insert_Conflicts", covers: []Capability{UniqueConstraints}, run: insertConflicts},
		{name: "Insert_DatabaseKeys", only: []Kind{SQLite, Postgres, Cockroach}, run: insertDatabaseKeys},
		{name: "Insert_ReturnsTheRows", run: insertReturnsTheRows},
		{name: "Insert_StoresEveryKind", sqlOnly: "compares the stored row an insert writes with the fixture's own insert, read by SQL", run: insertStoresEveryKind},
		{name: "Update_UniqueConflicts", covers: []Capability{UniqueConstraints}, run: updateUniqueConflicts},
		{name: "References_HoldTheRowsTheyName", covers: []Capability{References, Tenants}, run: referencesHoldTheRowsTheyName},
		{name: "References_RestrictTheRowsTheyName", covers: []Capability{References, DeleteRules}, run: referencesRestrictTheRowsTheyName},
		{name: "References_PolicyScopedNamesAnyTenantsRow", covers: []Capability{References}, run: referencesPolicyScopedNamesAnyTenantsRow},
		{name: "References_UnenforcedWritesAnyRow", covers: []Capability{References}, run: referencesUnenforcedWritesAnyRow},
		{name: "References_ByAUniqueHoldingTheTenant", covers: []Capability{References}, run: referencesByAUniqueHoldingTheTenant},
		{name: "WriteStages", run: writeStages},
		{name: "Writes_InTheCallersTransaction", run: writesInTheCallersTransaction},

		{name: "Expand_Caps", covers: []Capability{Expansions}, run: expandCaps},
		{name: "Expand_Governed", covers: []Capability{Expansions}, run: expandGoverned},
		{name: "Expand_Masks", covers: []Capability{Expansions, FieldMasks}, run: expandMasks},
		{name: "Expand_Relations", covers: []Capability{Expansions}, run: expandRelations},
		{name: "Expand_TablesNamedAsAliases", covers: []Capability{Expansions, Includes}, run: expandTablesNamedAsAliases},
		{name: "Expand_PolicyTablesNamedAsAliases", covers: []Capability{Expansions, Includes}, run: expandPolicyTablesNamedAsAliases},
		{name: "Facet_TablesNamedAsAliases", covers: []Capability{RelationFacets}, run: facetTablesNamedAsAliases},
		{name: "Expand_SelfRelations", covers: []Capability{Expansions}, run: expandSelfRelations},

		{name: "BuildGet_DescribesWhatRuns", covers: []Capability{SQLBuilders, Gets, GetRelations, Existence, LockingReads}, run: buildGetDescribesWhatRuns},
		{name: "Get_BoundsItsReads", covers: []Capability{Gets, GetRelations}, run: getBoundsItsReads},
		{name: "Get_CarriesIncludesAndExpansions", covers: []Capability{GetRelations, GetMasks, OneSnapshot}, run: getCarriesIncludesAndExpansions},
		{name: "Get_CompositeKeys", covers: []Capability{Gets, CompositeKeys}, run: getCompositeKeys},
		{name: "Get_ReachesWhatAListReaches", covers: []Capability{Gets, Tenants, SoftDeletes, FieldPolicies, ProviderTx}, run: getReachesWhatAListReaches},
		{name: "Exists_AgreesWithGet", covers: []Capability{Existence, Tenants, SoftDeletes, FieldPolicies, ProviderTx}, run: existsAgreesWithGet},
		{name: "Count_IsTheListsTotal", covers: []Capability{Counts, Totals, Tenants, SoftDeletes, FieldPolicies}, run: countIsTheListsTotal},
		{name: "Count_UpToStopsAtItsBound", covers: []Capability{Counts}, run: countUpToStopsAtItsBound},
		{name: "Get_ReportsTheGetOperation", covers: []Capability{Gets}, run: getReportsTheGetOperation},

		{name: "ArrayMatrix", covers: []Capability{filterOn(core.FieldTypeArray)}, run: arrayMatrix},
		{name: "BuildFacetQuery_RelationFacet_KeysByCodePoint", covers: []Capability{RelationFacets}, run: buildFacetQueryRelationFacetKeysByCodePoint},
		{name: "BuildFacetQuery_RelationFacet_NumbersTieByValue", run: buildFacetQueryRelationFacetNumbersTieByValue},
		{name: "BuildFacetQuery_RelationFacet_TargetKeyOfSeveralColumns", run: buildFacetQueryRelationFacetTargetKeyOfSeveralColumns},
		{name: "BuildFacetQuery_RelationFacets_OwnKeyEach", run: buildFacetQueryRelationFacetsOwnKeyEach},
		{name: "BuildFacetQuery_RoundTrip_BooleanKeysAreJSONLiterals", run: buildFacetQueryRoundTripBooleanKeysAreJSONLiterals},
		{name: "BuildFacetQuery_RoundTrip_FacetFrom", sqlOnly: "facets the rows of a caller's FROM clause (filter.WithFacetFrom)", run: buildFacetQueryRoundTripFacetFrom},
		{name: "BuildFacetQuery_RoundTrip_ListElements", run: buildFacetQueryRoundTripListElements},
		{name: "BuildFacetQuery_RoundTrip_NumbersTieByValue", run: buildFacetQueryRoundTripNumbersTieByValue},
		{name: "BuildFacetQuery_RoundTrip_Order", covers: []Capability{Facets}, run: buildFacetQueryRoundTripOrder},
		{name: "BuildFacetQuery_RoundTrip_PerFacetLimit", run: buildFacetQueryRoundTripPerFacetLimit},
		{name: "BuildFacetQuery_RoundTrip_TenantScoped", run: buildFacetQueryRoundTripTenantScoped},
		{name: "NumberKeys", run: numberKeys},
		{name: "RangeFacet_FractionalBounds", covers: []Capability{Facets}, run: rangeFacetFractionalBounds},
		{name: "PathFacets", covers: []Capability{PathFacets}, run: pathFacets},

		{name: "DecimalMatrix", covers: []Capability{filterOn(core.FieldTypeDecimal), Facets}, run: decimalMatrix},
		{name: "ElementPredicates", run: elementPredicates},
		{name: "FilterMatrix", covers: filtersOn(core.FieldTypeString, core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal, core.FieldTypeBool, core.FieldTypeTimestamp, core.FieldTypeUUID, core.FieldTypeJSON, core.FieldTypeArray, core.FieldTypeGeo), run: filterMatrix},
		{name: "FoldMatrix", covers: []Capability{filterOn(core.FieldTypeString)}, run: foldMatrix},
		{name: "GeoMatrix", covers: []Capability{filterOn(core.FieldTypeGeo)}, run: geoMatrix},
		{name: "HasKey", covers: []Capability{filterOn(core.FieldTypeJSON)}, run: hasKey},
		{name: "JSONIntegerEdges_SameRowsOnEveryBackend", run: jsonIntegerEdgesSameRowsOnEveryBackend},
		{name: "LookupSets", run: lookupSets},
		{name: "MembershipMatrix", covers: []Capability{Memberships}, run: membershipMatrix},
		{name: "Membership_ColumnTypes", only: []Kind{Postgres, Cockroach}, run: membershipColumnTypes},
		{name: "NullOperands", run: nullOperands},
		{name: "PathMatrix", covers: []Capability{JSONPaths}, run: pathMatrix},
		{name: "PolicyMatrix", covers: []Capability{FieldPolicies}, run: policyMatrix},
		{name: "QuotedMatrix", run: quotedMatrix},
		{name: "RefusedLeaf", run: refusedLeaf},
		{name: "SetMatrix", run: setMatrix},
		{name: "StructAndBinaryFilters", covers: filtersOn(core.FieldTypeObject, core.FieldTypeAny), run: structAndBinaryFilters},

		{name: "CoveredByMatchesPostGIS", only: []Kind{Postgres}, run: coveredByMatchesPostGIS},
		{name: "CoveredByMatchesPostGISConstantPolygon", only: []Kind{Postgres}, run: coveredByMatchesPostGISConstantPolygon},
		{name: "DistanceMatchesPostGIS", only: []Kind{Postgres}, run: distanceMatchesPostGIS},
		{name: "GeoFilters_CockroachDecidesAsGo", only: []Kind{Cockroach}, run: geoFiltersCockroachDecidesAsGo},

		{name: "ReservedIdentifiers", covers: []Capability{Search}, run: reservedIdentifiers},

		{name: "BuildIncludeQuery_TextKeysUseCodePointOrder", run: buildIncludeQueryTextKeysUseCodePointOrder},
		{name: "ExpandReads_TableColumnsOfComputedNames", sqlOnly: "runs an expansion's statement over a table holding columns of its computed columns' names", run: expandReadsTableColumnsOfComputedNames},
		{name: "ExpandReads_TargetKeyCollation", only: []Kind{SQLite}, run: expandReadsTargetKeyCollation},
		{name: "ExpandReads_TermsReadTheTableAlone", sqlOnly: "runs an expansion's statement with computed columns of the related table", run: expandReadsTermsReadTheTableAlone},
		{name: "IncludeReads_EachOwnerOnce", sqlOnly: "runs the include's and the expansion's statements", run: includeReadsEachOwnerOnce},
		{name: "IncludeReads_IntegerOwnersOfTextColumns", sqlOnly: "runs the include's and the expansion's statements", run: includeReadsIntegerOwnersOfTextColumns},
		{name: "IncludeReads_KeyColumnsAlone", only: []Kind{Postgres, Cockroach}, run: includeReadsKeyColumnsAlone},
		{name: "IncludeReads_OwnerTextOfDeclaredStorage", sqlOnly: "runs the include's and the expansion's statements", run: includeReadsOwnerTextOfDeclaredStorage},
		{name: "IncludeReads_SmallTablesByKey", sqlOnly: "runs the include's and the expansion's statements", run: includeReadsSmallTablesByKey},
		{name: "IncludeReads_StopAtTheCapPerOwner", sqlOnly: "reads the plans of the include's and the expansion's statements", run: includeReadsStopAtTheCapPerOwner},
		{name: "IncludeReads_WorkBudget", only: []Kind{Postgres, Cockroach}, run: includeReadsWorkBudget},
		{name: "RelationE2E_Facet_TenantScoped", covers: []Capability{RelationFacets}, run: relationE2EFacetTenantScoped},
		{name: "RelationE2E_Filter_CrossTenantBlocked", covers: []Capability{Tenants}, run: relationE2EFilterCrossTenantBlocked},
		{name: "RelationE2E_Filter_TenantScopedJunction", covers: []Capability{RelationFilters}, run: relationE2EFilterTenantScopedJunction},
		{name: "RelationE2E_Include_CapPerOwner", covers: []Capability{Includes}, run: relationE2EIncludeCapPerOwner},
		{name: "RelationE2E_Include_TenantScoped", covers: []Capability{Includes}, run: relationE2EIncludeTenantScoped},
		{name: "RelationE2E_Patch_Replace_Add_Remove_Atomic", sqlOnly: "runs the statements patch.RenderRelationOp writes", run: relationE2EPatchReplaceAddRemoveAtomic},
		{name: "RelationReads_TargetKeySpellings", sqlOnly: "compares a target key case-insensitively, as a column's type or collation does", run: relationReadsTargetKeySpellings},
		{name: "IncludeReads_CitextHasManyOrder", only: []Kind{Postgres, Cockroach}, run: includeReadsCitextHasManyOrder},
		{name: "RelationWrites_KeysBeyondStorage", covers: []Capability{RelationWrites}, run: relationWritesKeysBeyondStorage},
		{name: "RelationWrites_TablesNamedAsAliases", covers: []Capability{RelationWrites}, run: relationWritesTablesNamedAsAliases},
		{name: "RelationWrites_TargetKeySpelling", sqlOnly: "compares a target key case-insensitively, as a column's type or collation does", run: relationWritesTargetKeySpelling},
		{name: "Relation_TypedEdgesCountOnce", run: relationTypedEdgesCountOnce},

		{name: "CompositeKeyPaging", covers: []Capability{CompositeKeys}, run: compositeKeyPaging},
		{name: "CompositeKeyUpdates", covers: []Capability{CompositeKeys}, run: compositeKeyUpdates},
		{name: "KeyTypes", run: keyTypes},
		{name: "KeyTypeWalks", covers: []Capability{NetworkKeys, IntervalKeys}, run: keyTypeWalks},
		{name: "EnumKeys", covers: []Capability{EnumColumns}, run: enumKeys},
		{name: "EnumColumns", covers: []Capability{EnumColumns}, run: enumColumns},
		{name: "UUIDKeyRanges", run: uuidKeyRangesCase},
		{name: "ValuerKeys", run: valuerKeys},

		{name: "Integration_CursorWalkNoLossNoDup", covers: []Capability{SortsAndPages}, run: integrationCursorWalkNoLossNoDup},
		{name: "KeysetRender", sqlOnly: "orders and seeks a statement of its own by a computed key (filter.OrderByKeys, filter.SeekPredicate)", run: keysetRender},
		// NOCASE and an expression's own COLLATE are SQLite's; PostgreSQL's
		// counterpart is KeysetWalk_LinguisticCollationWalksByCodePoint.
		{name: "KeysetSeek_SQLiteCollatedExpressionWalksByCodePoint", only: []Kind{SQLite}, run: keysetSeekSQLiteCollatedExpressionWalksByCodePoint},
		{name: "KeysetSeek_SQLiteNoCaseKeyWalksByCodePoint", only: []Kind{SQLite}, run: keysetSeekSQLiteNoCaseKeyWalksByCodePoint},
		{name: "KeysetWalk", covers: []Capability{SortsAndPages}, run: keysetWalk},
		{name: "KeysetWalk_LinguisticCollationWalksByCodePoint", only: []Kind{Postgres, Cockroach}, run: keysetWalkLinguisticCollationWalksByCodePoint},
		{name: "ListQuery_CompositeKeyBreaksTies", run: listQueryCompositeKeyBreaksTies},
		{name: "ListQuery_KeyBreaksTies", run: listQueryKeyBreaksTies},
		{name: "PathWalks", covers: []Capability{SortsAndPages}, run: pathWalks},

		{name: "GovernedLists", run: governedLists},
		{name: "GovernedLists_Memory", run: governedListsMemory},
		{name: "GovernedMixedTypes", run: governedMixedTypes},
		{name: "ListBodyTransport", covers: []Capability{ListBodies}, run: listBodyTransport},
		{name: "ListOffsetDoesNotOffsetStandaloneQueries", sqlOnly: "numbers the parameters of a list's statements", run: listOffsetDoesNotOffsetStandaloneQueries},

		{name: "QuoteLiteral_ReadsAsItself", sqlOnly: "selects each literal a SQL dialect quotes (Dialect.QuoteLiteral)", run: quoteLiteralReadsAsItself},

		{name: "ArrayAppendKeepsElementTypes", only: []Kind{SQLite}, run: arrayAppendKeepsElementTypes},
		{name: "BuildPatchSQL_ChangePredicate", sqlOnly: "runs the statements patch.BuildPatchSQL writes", run: buildPatchSQLChangePredicate},
		{name: "BuildPatchSQL_FoldsOrderedOps", sqlOnly: "runs the statements patch.BuildPatchSQL writes", run: buildPatchSQLFoldsOrderedOps},
		{name: "BuildPatchSQL_Members", sqlOnly: "runs the statements patch.BuildPatchSQL writes", run: buildPatchSQLMembers},
		{name: "BuildPatchSQL_Merge", sqlOnly: "runs the statements patch.BuildPatchSQL writes", run: buildPatchSQLMerge},
		{name: "BuildPatchSQL_SQLiteWritesAQuoteOrBackslashInAMember", only: []Kind{SQLite}, run: buildPatchSQLSQLiteWritesAQuoteOrBackslashInAMember},
		{name: "PatchOperations", covers: patchOps(patch.Ops()...), run: patchOperations},
		{name: "Patch_NullableWrapperColumns", run: patchNullableWrapperColumns},
		{name: "PathLabels_ReachTheMemberEncodingJSONNames", sqlOnly: "escapes a member's label into the SQL a filter and patch.BuildPatchSQL write", run: pathLabelsReachTheMemberEncodingJSONNames},

		{name: "Applier_AgreesWithTheDatabase", sqlOnly: "holds the Applier to the statements patch.BuildPatchSQL writes", run: applierAgreesWithTheDatabase},
		{name: "Applier_FailingMemberOperationAgreesWithTheDatabase", sqlOnly: "holds the Applier to the precondition SQL patch.RenderPreconditions writes", run: applierFailingMemberOperationAgreesWithTheDatabase},
		{name: "Applier_MergesIntoARawMessageMember", sqlOnly: "holds the Applier to the statements patch.BuildPatchSQL writes", run: applierMergesIntoARawMessageMember},

		{name: "ComposedPatch_ApplyAgreesWithTheDatabase", sqlOnly: "holds ComposedPatch.Apply, which the memory engine's updates run, to the update a SQL database runs", covers: patchOps(patch.Ops()...), run: composedPatchApplyAgreesWithTheDatabase},

		{name: "RenderRelationOp_Executes", sqlOnly: "runs the statements patch.RenderRelationOp writes", run: renderRelationOpExecutes},
		{name: "RenderRelationOp_FindsKeysByTheirColumnsText", sqlOnly: "runs the statements patch.RenderRelationOp writes", run: renderRelationOpFindsKeysByTheirColumnsText},
		{name: "RenderRelationOp_WritesThePairColumnsAlone", only: []Kind{Postgres, Cockroach}, run: renderRelationOpWritesThePairColumnsAlone},

		{name: "CanonicalOrder", run: canonicalOrder},
		{name: "CanonicalOrder_SQLiteTimeColumns", only: []Kind{SQLite}, run: canonicalOrderSQLiteTimeColumns},

		// SQLite's query plans (EXPLAIN QUERY PLAN).
		{name: "KeysetSeek_SQLiteDecimalKeySearchesItsIndex", only: []Kind{SQLite}, run: keysetSeekSQLiteDecimalKeySearchesItsIndex},
		{name: "KeysetSeek_SQLiteNetworkKeySearchesItsIndex", only: []Kind{SQLite}, run: keysetSeekSQLiteNetworkKeySearchesItsIndex},
		{name: "KeysetSeek_SQLiteEnumOrderSearchesItsIndex", only: []Kind{SQLite}, run: keysetSeekSQLiteEnumOrderSearchesItsIndex},
		{name: "KeysetSeek_SQLiteSearchesTheSortIndex", only: []Kind{SQLite}, run: keysetSeekSQLiteSearchesTheSortIndex},
		{name: "RequestViewPaths", run: requestViewPaths},
		{name: "WidgetLists", covers: []Capability{Search, SoftDeletes}, run: widgetLists},

		{name: "SetPlans_SQLiteDecimalKeyIndex", only: []Kind{SQLite}, run: setPlansSQLiteDecimalKeyIndex},
		// SQLite's, PostgreSQL's and CockroachDB's plans, custom and generic.
		{name: "IntervalPlans", only: []Kind{SQLite, Postgres, Cockroach}, run: intervalPlans},

		{name: "PolicyServerFields", covers: []Capability{FieldPolicies}, run: policyServerFields},
		{name: "RawPolicy", covers: []Capability{RawPolicies}, run: rawPolicy},

		{name: "Integration_EstimatedTotals", covers: []Capability{EstimatedTotals}, run: integrationEstimatedTotals},
		{name: "Integration_Facets", covers: []Capability{Facets}, run: integrationFacets},
		{name: "Integration_InOperator", run: integrationInOperator},
		{name: "Integration_ListQuery_PolicyConstraints", covers: []Capability{FieldPolicies}, run: integrationListQueryPolicyConstraints},
		{name: "Integration_ListQuery_SortAndLimit", run: integrationListQuerySortAndLimit},
		{name: "Integration_ListQuery_WithCount", covers: []Capability{Totals}, run: integrationListQueryWithCount},
		{name: "Integration_MultiCondition", covers: []Capability{Logical}, run: integrationMultiCondition},
		{name: "Integration_NotOperator", covers: []Capability{Logical}, run: integrationNotOperator},
		{name: "Integration_OrOperator", covers: []Capability{Logical}, run: integrationOrOperator},
		{name: "Integration_SimpleEq", run: integrationSimpleEq},
		{name: "Integration_WithStartParam", sqlOnly: "numbers a WHERE after an UPDATE's SET parameters (filter.WithStartParam)", run: integrationWithStartParam},

		{name: "ReadExpr", covers: []Capability{ComputedColumns}, run: readExpr},
		{name: "ReadExpr_RelationIncludesCompileTheTargetsPolicy", covers: []Capability{ComputedColumns}, run: readExprRelationIncludesCompileTheTargetsPolicy},
		{name: "ReadExpr_UpdateRereadsAfterRelationChanges", covers: []Capability{ComputedColumns}, run: readExprUpdateRereadsAfterRelationChanges},

		{name: "CompositeKeyRelations", covers: []Capability{CompositeKeys, RelationWrites}, run: compositeKeyRelations},
		{name: "DeclaredRelations", covers: []Capability{RelationFilters}, run: declaredRelations},
		{name: "DeclaredRelations_Facets", covers: []Capability{RelationFacets}, run: declaredRelationsFacets},
		{name: "DeclaredRelations_Includes", covers: []Capability{Includes}, run: declaredRelationsIncludes},
		{name: "DeclaredRelations_Memberships", sqlOnly: "answers memberships with the subqueries SQL renders for them (sqlMembershipLookup)", run: declaredRelationsMemberships},
		{name: "DeclaredRelations_UnknownPolicy", run: declaredRelationsUnknownPolicy},
		{name: "DeclaredRelations_Writes", covers: []Capability{RelationWrites}, run: declaredRelationsWrites},
		{name: "RelationAlgebra", covers: []Capability{RelationFilters}, run: relationAlgebra},
		{name: "Relation_CitextTargetOverATextJunction", only: []Kind{Postgres, Cockroach}, run: relationCitextTargetOverATextJunction},
		{name: "List_NamesAScanFailureOnce", run: listNamesAScanFailureOnce},
		{name: "ListPartial_ReadsTheMaskAndWhatThePageNeeds", covers: []Capability{FieldMasks}, run: listPartialReadsTheMaskAndWhatThePageNeeds},
		{name: "RowScanner_EmbeddedStructs", run: rowScannerEmbeddedStructs},
		{name: "RowScanner_RefusesWhatTheRowCannotHold", run: rowScannerRefusesWhatTheRowCannotHold},
		{name: "RowScanner_Storage", run: rowScannerStorage},

		{name: "IntegerTenantKeys", covers: []Capability{Tenants}, run: integerTenantKeys},
		{name: "IntegerTenantKeys_PairsHoldTheBoundKey", run: integerTenantKeysPairsHoldTheBoundKey},
		{name: "TenantKeyGraph", covers: []Capability{Tenants}, run: tenantKeyGraph},
		{name: "Tenancy_EachDeclarationAnswersEachScope", covers: []Capability{Tenants}, run: tenancyEachDeclarationAnswersEachScope},
		{name: "Tenancy_GlobalHoldsItsRelationsToTheTenant", covers: []Capability{Tenants, Includes, RelationFilters}, run: tenancyGlobalHoldsItsRelationsToTheTenant},
		{name: "Tenancy_UnboundIsTheServers", run: tenancyUnboundIsTheServers},
		{name: "Tenancy_RequiredRefusesTheUndeclared", covers: []Capability{Tenants}, run: tenancyRequiredRefusesTheUndeclared},

		{name: "In_TransactionsOfItsProvider", covers: []Capability{ProviderTx, ApplicationTx}, run: inTransactionsOfItsProvider},
		{name: "OneSnapshot_ListsInTransactionsThatHoldOne", covers: []Capability{OneSnapshot}, run: oneSnapshotListsInTransactionsThatHoldOne},

		{name: "Definition_BindsEachProvider", run: definitionBindsEachProvider},
		{name: "LifecycleColumns_OnUpdate", covers: []Capability{Lifecycle}, run: lifecycleColumnsOnUpdate},
		{name: "UpdatedAt_StepsPastTheStoredStamp", covers: []Capability{Lifecycle, Stamps, Batches, Replaces}, run: updatedAtStepsPastTheStoredStamp},
		{name: "UpdatedAt_OrdersWritersByTheRow", covers: []Capability{Lifecycle}, run: updatedAtOrdersWritersByTheRow},
		{name: "UpdatedAt_StepsByTheColumnsResolution", only: []Kind{Postgres, Cockroach}, covers: []Capability{Lifecycle}, run: updatedAtStepsByTheColumnsResolution},
		{name: "WriteLimits_BoundUpdates", covers: []Capability{WriteLimits}, run: writeLimitsBoundUpdates},

		{name: "BuildUpdate_AnEmptyPatchIsAScopedRead", run: buildUpdateAnEmptyPatchIsAScopedRead},
		{name: "BuildUpdate_ChangesOnlyTheScopedTargetRows", run: buildUpdateChangesOnlyTheScopedTargetRows},
		{name: "BuildUpdate_ColumnsAndRelationsTogether", run: buildUpdateColumnsAndRelationsTogether},
		{name: "BuildUpdate_Increments", covers: []Capability{Counters}, run: buildUpdateIncrements},
		{name: "BuildUpdate_RelationChangeLocksItsOwners", only: []Kind{Postgres, Cockroach}, run: buildUpdateRelationChangeLocksItsOwners},
		{name: "BuildUpdate_RelationsChangeOnlyTheRowsTheOwnerMatched", run: buildUpdateRelationsChangeOnlyTheRowsTheOwnerMatched},
		{name: "BuildUpdate_Stamps", covers: []Capability{Stamps, DatabaseStamps}, run: buildUpdateStamps},
		{name: "MergePatch_MapKeys", covers: []Capability{MergePatch}, run: mergePatchMapKeys},
		{name: "PathPatches", covers: []Capability{DocumentMembers}, run: pathPatches},
		{name: "SkipUnchanged_IntervalsCompareStoredText", covers: []Capability{SkipUnchanged}, run: skipUnchangedIntervalsCompareStoredText},
		{name: "SkipUnchanged_Relations", covers: []Capability{SkipUnchanged}, run: skipUnchangedRelations},
		{name: "SkipUnchanged_RowKeys", covers: []Capability{SkipUnchanged}, run: skipUnchangedRowKeys},
		{name: "SkipUnchanged_WritesOnlyRowsThePatchChanges", covers: []Capability{SkipUnchanged}, run: skipUnchangedWritesOnlyRowsThePatchChanges},
		{name: "TypedMergePatchPreservesSiblings", covers: []Capability{MergePatch}, run: typedMergePatchPreservesSiblings},
		{name: "UpdateBatchDatabase", covers: []Capability{Batches, DatabaseStamps}, run: updateBatchDatabase},
		{name: "UpdateBatch_CanonicalKeys", covers: []Capability{Batches}, run: updateBatchCanonicalKeys},
		{name: "UpdateBatch_MissingTargetNamesItsResourceOnce", run: updateBatchMissingTargetNamesItsResourceOnce},
		{name: "UpdateClock_MembershipAtThePlansInstant", run: updateClockMembershipAtThePlansInstant},
		{name: "Update_Members", covers: []Capability{DocumentMembers}, run: updateMembers},

		{name: "CivilDateSQL", covers: []Capability{filterOn(core.FieldTypeDate)}, run: civilDateSQL},
		{name: "DecimalSQL", run: decimalSQL},
		{name: "DecimalSQL_PostgresIsExact", only: []Kind{Postgres, Cockroach}, run: decimalSQLPostgresIsExact},
		{name: "ExactIntegers", run: exactIntegers},
		{name: "IntegersBeyondStorage", covers: []Capability{filterOn(core.FieldTypeInt), MergePatch, patchOp(patch.PatchOpAdd), patchOp(patch.PatchOpArrayAppend)}, run: integersBeyondStorage},
		{name: "Float32FilterAndPatchSQLiteParity", only: []Kind{SQLite}, run: float32FilterAndPatchSQLiteParity},
		{name: "Float32_SetMembersMatchEquality", covers: filtersOn(core.FieldTypeFloat), run: float32SetMembersMatchEquality},
		{name: "IntervalGridSQL", covers: filtersOn(core.FieldTypeInterval), run: intervalGridSQL},
		{name: "RowContract", run: rowContract},
		{name: "SQLTextValuesSQL", covers: filtersOn(core.FieldTypeTime, core.FieldTypeInterval, core.FieldTypeInet, core.FieldTypeCIDR, core.FieldTypeMACAddr), run: sqlTextValuesSQL},
		{name: "Sets_MatchAsEqualityMatches", only: []Kind{Postgres, Cockroach}, run: setsMatchAsEqualityMatches},
		{name: "Sets_MatchAsEqualityMatchesUnderAffinity", only: []Kind{SQLite}, run: setsMatchAsEqualityMatchesUnderAffinity},
		{name: "Timestamps", covers: []Capability{filterOn(core.FieldTypeTimestamp)}, run: timestamps},
		{name: "TypedDocumentSQLiteParity", only: []Kind{SQLite}, run: typedDocumentSQLiteParity},

		{name: "CodedWalks", run: codedWalks},
		{name: "NonFiniteDecimal_SQLiteReadsThemAsNull", only: []Kind{SQLite}, run: nonFiniteDecimalSQLiteReadsThemAsNull},
		// SQLite stores a REAL NaN as NULL, PostgreSQL holds it after
		// +Infinity, so each engine walks its own order. NonFiniteFloatFacet
		// and NonFiniteFloatFilter are SQLite's REAL column under the helpers
		// NonFiniteFilterAndFacet runs on PostgreSQL's float8 and numeric.
		{name: "NonFiniteFilterAndFacet", only: []Kind{Postgres, Cockroach}, run: nonFiniteFilterAndFacet},
		{name: "NonFiniteFloatFacet", only: []Kind{SQLite}, run: nonFiniteFloatFacet},
		{name: "NonFiniteFloatFilter", only: []Kind{SQLite}, run: nonFiniteFloatFilter},
		{name: "NonFiniteFloatSeek_SQLiteNaNIsNull", only: []Kind{SQLite}, run: nonFiniteFloatSeekSQLiteNaNIsNull},
		{name: "NonFiniteFloatWalk", only: []Kind{SQLite}, run: nonFiniteFloatWalk},
		{name: "NonFiniteWalk", only: []Kind{Postgres, Cockroach}, run: nonFiniteWalk},
		{name: "NullableWrappers", run: nullableWrappers},
		{name: "PathNumberFacets", covers: []Capability{PathFacets}, run: pathNumberFacets},
		{name: "PathNumberFilters", covers: []Capability{JSONPaths}, run: pathNumberFilters},
		{name: "PathNumberWalk", run: pathNumberWalk},
		{name: "PathNumberWalk_PostgresResumesAFloat64TokenFromItsRoundedValue", only: []Kind{Postgres, Cockroach}, run: pathNumberWalkPostgresResumesAFloat64TokenFromItsRoundedValue},
		{name: "SegmentedWalks", only: []Kind{Postgres, Cockroach}, run: segmentedWalks},

		{name: "FacetExternalName", run: facetExternalName},
		{name: "QuotedRelationKeys", run: quotedRelationKeys},
		{name: "SDKWire", run: sdkWireFixture},
	}
	return cases
}

// Run runs every case of the corpus on engine, each a subtest named for
// the case; on the Memory engine a case that needs SQL is skipped, naming
// why.
func Run(t *testing.T, engine Engine) {
	t.Helper()
	switch {
	case !slices.Contains(kinds(), engine.Kind):
		t.Fatalf("corpus: no engine %q", engine.Kind)
	case engine.Kind == Memory && engine.OpenStore == nil:
		t.Fatalf("corpus: the memory engine has no OpenStore")
	case engine.Kind != Memory && (engine.Open == nil || engine.CallerTx == nil):
		t.Fatalf("corpus: the %s engine has no Open or no CallerTx", engine.Kind)
	}
	engine.matrix = newCapabilityMatrix()
	for _, c := range sqlCases() {
		if !c.listedOn(engine.Kind) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			if !c.runsOn(engine.Kind) {
				t.Skip("needs SQL: " + c.sqlOnly)
			}
			c.run(t, engine)
		})
	}
}
