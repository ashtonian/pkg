package filter

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
)

// IncludePair is one related target key and the owner key it belongs to:
// each the value of its one key column, or a core.Key of a value per
// column for a key of several.
type IncludePair struct {
	Owner  any
	Target any
}

// IncludeLookup reads relation pairs on a backend that does not run SQL.
// LookupPairs projects the owner's key columns (owner) and l's projection
// (Lookup.Project, or Lookup.ProjectKey) from the rows both l.Where and
// l.Filter select: each pair's Owner is owner's one column's value, or a
// core.Key of a value per column for several, and its Target likewise.
// The two may share columns: a has-many whose foreign key is part of the
// target's key reads it as both. A store that cannot evaluate the filter
// must refuse it.
type IncludeLookup interface {
	MembershipLookup
	LookupPairs(ctx context.Context, l *Lookup, owner []string) (iter.Seq2[IncludePair, error], error)
}

// ResolveInclude answers BuildIncludeQuery's projection outside SQL. It uses
// the relation predicate resolver for tenant, live-row and target-policy
// visibility; keys are distinct and ordered before the per-owner cap, a
// key of several columns column by column, and named by their text
// (core.KeyTextOf) as SQL names them. Owners of more than one tenant
// resolve per tenant, each with its RelationScope.Tenant: a RowTenant is
// refused.
func ResolveInclude(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, opts ...IncludeQueryOption) (IncludeRows, error) {
	rows, _, err := resolveInclude(ctx, field, ownerKeys, lookup, opts...)
	return rows, err
}

// ResolveExpansion answers an expansion outside SQL: ResolveInclude's
// related keys, and the keys it keeps for some owner, each once and in key
// order, normalized as the relation's target types (core.NormalizeKey):
// the keys of the rows BuildExpandQuery's statement joins.
func ResolveExpansion(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, opts ...IncludeQueryOption) (IncludeRows, []core.Key, error) {
	include, keys, err := resolveInclude(ctx, field, ownerKeys, lookup, opts...)
	return include, keys, err
}

// resolveInclude is ResolveInclude and the distinct keys it keeps
// (ResolveExpansion).
func resolveInclude(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, opts ...IncludeQueryOption) (IncludeRows, []core.Key, error) {
	cfg, err := includeConfig(field, opts...)
	if err != nil {
		err = fmt.Errorf("resolving include: %w", err)
		return IncludeRows{}, nil, err
	}
	if cfg.scope.row.column != "" {
		err = fmt.Errorf("resolving include %s: a lookup reads one tenant's rows; resolve each tenant's owners with RelationScope.Tenant instead of RowTenant", field.ExternalName)
		return IncludeRows{}, nil, err
	}
	rel := field.Relation
	// Column by column, as the statement ranks a key of several. Targets
	// are normalized keys (core.NormalizeKey), which their columns' types
	// always order; the first refusal is kept and returned all the same.
	var orderErr error
	compare := func(a, b core.Key) int {
		for i, t := range rel.TargetTypes {
			c, err := core.CompareCanonical(t, a[i], b[i])
			if err != nil && orderErr == nil {
				orderErr = err
			}
			if c != 0 {
				return c
			}
		}
		return 0
	}
	byOwner := map[string][]core.Key{}
	visit := func(owner string, target core.Key) error {
		keys := byOwner[owner]
		at, found := slices.BinarySearchFunc(keys, target, compare)
		if orderErr != nil {
			targetErr := fmt.Errorf("target: %w", orderErr)
			return targetErr
		}
		if found || at > cfg.maxPerOwner {
			return nil
		}
		// Keep only the lowest cap+1 distinct keys. The extra key proves
		// truncation without retaining an unbounded related-row set.
		keys = slices.Insert(keys, at, target)
		if len(keys)-1 > cfg.maxPerOwner {
			keys = keys[:cfg.maxPerOwner+1]
		}
		byOwner[owner] = keys
		return nil
	}
	err = relationPairs(ctx, field, ownerKeys, lookup, resolveConfig{scope: cfg.scope, related: cfg.related}, visit)
	if err != nil {
		err = fmt.Errorf("resolving include %s: %w", field.ExternalName, err)
		return IncludeRows{}, nil, err
	}
	out := IncludeRows{IDs: map[string][]string{}}
	kept := map[string]core.Key{}
	for owner, keys := range byOwner {
		if len(keys) > cfg.maxPerOwner {
			out.Truncated = append(out.Truncated, owner)
			keys = keys[:cfg.maxPerOwner]
		}
		ids := make([]string, len(keys))
		for i, k := range keys {
			ids[i], err = core.KeyTextOf(rel.TargetTypes, k)
			if err != nil {
				err = fmt.Errorf("resolving include %s target: %w", field.ExternalName, err)
				return IncludeRows{}, nil, err
			}
			kept[ids[i]] = k
		}
		out.IDs[owner] = ids
	}
	slices.Sort(out.Truncated)
	targets := slices.SortedFunc(maps.Values(kept), compare)
	if orderErr != nil {
		err = fmt.Errorf("resolving include %s target: %w", field.ExternalName, orderErr)
		return IncludeRows{}, nil, err
	}
	return out, targets, nil
}

// ResolveRelationFacet answers a relation facet of BuildFacetQuery outside
// SQL: for each visible target of field's relation, under scope as an
// include reads them (ResolveInclude), the number of distinct owners among
// ownerKeys that it pairs with, keyed by the target key's text
// (core.KeyTextOf), the key the facet's bucket carries. FacetBuckets
// orders and cuts the counts. Owners of more than one tenant resolve per
// tenant, each with its scope's Tenant: a RowTenant is refused.
func ResolveRelationFacet(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, scope RelationScope) (map[string]int64, error) {
	if field == nil || field.Relation == nil {
		err := fmt.Errorf("resolving relation facet: field is no relation")
		return nil, err
	}
	if !field.Facetable {
		err := fmt.Errorf("resolving relation facet: field %q is not facetable", field.ExternalName)
		return nil, err
	}
	cfg := resolveConfig{scope: scope.tenancy(), related: scope.policies().at(time.Now().UTC())}
	err := cfg.scope.check()
	if err != nil {
		err = fmt.Errorf("resolving relation facet %s: %w", field.ExternalName, err)
		return nil, err
	}
	if cfg.scope.row.column != "" {
		err = fmt.Errorf("resolving relation facet %s: a lookup reads one tenant's rows; resolve each tenant's owners with RelationScope.Tenant instead of RowTenant", field.ExternalName)
		return nil, err
	}
	rel := field.Relation
	// Owners, not pairs: two pairs of one owner and one target (typed
	// edges) count the owner once, as COUNT(DISTINCT owner) does.
	owners := map[string]map[string]struct{}{}
	visit := func(owner string, target core.Key) error {
		name, err := core.KeyTextOf(rel.TargetTypes, target)
		if err != nil {
			err = fmt.Errorf("target: %w", err)
			return err
		}
		seen, ok := owners[name]
		if !ok {
			seen = map[string]struct{}{}
			owners[name] = seen
		}
		seen[owner] = struct{}{}
		return nil
	}
	err = relationPairs(ctx, field, ownerKeys, lookup, cfg, visit)
	if err != nil {
		err = fmt.Errorf("resolving relation facet %s: %w", field.ExternalName, err)
		return nil, err
	}
	counts := make(map[string]int64, len(owners))
	for name, seen := range owners {
		counts[name] = int64(len(seen))
	}
	return counts, nil
}

// VisibleTargets are those of keys whose target rows of field's declared
// many-to-many a request may relate under scope, read through lookup
// outside SQL: the rows VisibleRelated admits, in the tenant (or admitted
// by the target's policy) and live. A store that writes pairs itself
// pairs and unpairs only these, as patch.RenderRelationOp's statements
// do. Each key holds a value per target key column (TargetKeys),
// normalized to its type (core.NormalizeKey); the visible keys are
// returned in keys' order. scope's Tenant, Related and Now are read, as
// VisibleRelated reads them.
func VisibleTargets(ctx context.Context, field *FieldSchema, keys []core.Key, lookup RelationLookup, scope RelationScope) ([]core.Key, error) {
	if field == nil || field.Relation == nil || field.Relation.TargetTable == "" {
		err := errors.New("filter: VisibleTargets: field is not a many-to-many with a target")
		return nil, err
	}
	if len(keys) == 0 {
		return nil, nil
	}
	rel := field.Relation
	now := scope.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	r := newMemberResolver(lookup, resolveConfig{scope: relationScope{tenant: scope.Tenant}, related: scope.policies().at(now)})
	var policy *ParsedFilter
	if rel.Policy {
		if field.Related == nil {
			err := unresolvableRelation(field, "is policy-scoped without a target schema to hold its policy")
			return nil, err
		}
		root, err := r.cfg.related.on(field, nil)
		if err != nil {
			return nil, err
		}
		// The policy's own relations, as a policy-scoped predicate's.
		root, err = r.resolve(ctx, root)
		if err != nil {
			return nil, err
		}
		if root != nil {
			policy = NewParsedFilter(&FilterAST{Root: root})
		}
	}
	where, err := r.scoped(rel.TargetTable, rel.TargetKeys, rel.TargetTenant, rel.TargetDeleted, ownersIn(rel.TargetKeys, keys).typed(rel.TargetTypes))
	if err != nil {
		return nil, err
	}
	values, _, err := r.lookupValues(ctx, projecting(&Lookup{Table: rel.TargetTable, Where: where, Filter: policy}, rel.TargetKeys))
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(values))
	for _, v := range values {
		k, err := pairKey(v, len(rel.TargetKeys))
		if err != nil {
			err = fmt.Errorf("filter: visible targets of %s: %w", field.ExternalName, err)
			return nil, err
		}
		text, err := core.KeyTextOf(rel.TargetTypes, k)
		if err != nil {
			err = fmt.Errorf("filter: visible targets of %s: %w", field.ExternalName, err)
			return nil, err
		}
		held[text] = true
	}
	visible := make([]core.Key, 0, len(keys))
	for _, k := range keys {
		text, err := core.KeyTextOf(rel.TargetTypes, k)
		if err != nil {
			err = fmt.Errorf("filter: visible targets of %s: %w", field.ExternalName, err)
			return nil, err
		}
		if held[text] {
			visible = append(visible, k)
		}
	}
	return visible, nil
}

// relationPairs reads the visible pairs of field's relation whose owner is
// among ownerKeys from lookup, under cfg's scope, and hands each to visit:
// its owner named by its text (core.KeyTextOf), its target normalized
// (core.NormalizeKey). A pair table holding one pair twice hands it twice.
func relationPairs(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, cfg resolveConfig, visit func(owner string, target core.Key) error) error {
	err := checkResolvable(field)
	if err != nil {
		return err
	}
	rel := field.Relation
	if len(ownerKeys) == 0 {
		return nil
	}
	if lookup == nil {
		err = unresolvableRelation(field, "needs an include lookup to be evaluated outside SQL")
		return err
	}
	for i, k := range ownerKeys {
		if len(k) != len(rel.SourceColumns) {
			err = fmt.Errorf("owner key %d has %d values for the %d key columns", i, len(k), len(rel.SourceColumns))
			return err
		}
	}
	r := newMemberResolver(lookup, cfg)
	op := OpSome
	if field.Related == nil {
		op = OpNotNull
	}
	l, _, err := r.relationLookup(ctx, &FilterNode{Field: field, Op: op})
	if err != nil {
		return err
	}
	projecting(l, rel.TargetColumns)
	l.Where = WhereAll(l.Where, ownersIn(rel.SourceColumns, ownerKeys).typed(rel.SourceTypes))
	l, err = r.inner(ctx, l)
	if err != nil {
		return err
	}
	contextErr := ctx.Err()
	if contextErr != nil {
		return contextErr
	}
	pairs, err := lookup.LookupPairs(ctx, l, rel.SourceColumns)
	if err != nil {
		return err
	}
	if pairs == nil {
		err = errors.New("lookup returned no iterator")
		return err
	}
	for pair, err := range pairs {
		if err != nil {
			return err
		}
		contextErr = ctx.Err()
		if contextErr != nil {
			return contextErr
		}
		owner, err := pairKey(pair.Owner, len(rel.SourceColumns))
		if err != nil {
			err = fmt.Errorf("owner: %w", err)
			return err
		}
		// Named by its canonical text, the text SQL names it by.
		name, err := core.KeyTextOf(rel.SourceTypes, owner)
		if err != nil {
			err = fmt.Errorf("owner: %w", err)
			return err
		}
		stored, err := pairKey(pair.Target, len(rel.TargetColumns))
		if err != nil {
			err = fmt.Errorf("target: %w", err)
			return err
		}
		target, err := core.NormalizeKey(rel.TargetTypes, stored)
		if err != nil {
			err = fmt.Errorf("target: %w", err)
			return err
		}
		err = visit(name, target)
		if err != nil {
			return err
		}
	}
	return nil
}

// ownersIn is the condition holding a lookup's rows to the owner keys:
// WhereIn their values for a key of one column, WhereKeyIn for several.
func ownersIn(columns []string, keys []core.Key) *LookupCond {
	if len(columns) > 1 {
		whereKeyIn := WhereKeyIn(columns, keys...)
		return whereKeyIn
	}
	values := make([]any, len(keys))
	for i, k := range keys {
		values[i] = k[0]
	}
	whereIn := WhereIn(columns[0], values...)
	return whereIn
}

// pairKey is an include pair's owner or target as the key of n columns it
// names: the value of the one column, or a core.Key of a value per column,
// each as the database holds it (core.StoredValue), nil for NULL, and as
// normalization reads it (projectedValue).
func pairKey(v any, n int) (core.Key, error) {
	if n == 1 {
		value, err := pairValue(v)
		if err != nil {
			return nil, err
		}
		key := core.Key{value}
		return key, nil
	}
	var k []any
	switch kv := v.(type) {
	case core.Key:
		k = kv
	case []any:
		k = kv
	default:
		err := fmt.Errorf("a key of %d columns is a core.Key, not a %s", n, gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	if len(k) != n {
		err := fmt.Errorf("a key of %d columns has %d values", n, len(k))
		return nil, err
	}
	out := make(core.Key, n)
	for i, value := range k {
		v, err := pairValue(value)
		if err != nil {
			err = fmt.Errorf("key value %d: %w", i, err)
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

// pairValue is one value of a pair key (pairKey).
func pairValue(v any) (any, error) {
	stored, _, err := core.StoredValue(v)
	if err != nil {
		return nil, err
	}
	value := projectedValue(stored)
	return value, nil
}
