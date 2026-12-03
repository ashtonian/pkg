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
	"github.com/ashtonian/pkg/quarry/core"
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
// refused. Like BuildIncludeQuery, it reads any relation field, Includable
// or not.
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
	byTarget := func(a, b relatedPair) int {
		n := compare(a.target, b.target)
		return n
	}
	byOwner := map[string][]relatedPair{}
	visit := func(p relatedPair) error {
		pairs := byOwner[p.owner]
		at, found := slices.BinarySearchFunc(pairs, p, byTarget)
		if orderErr != nil {
			targetErr := fmt.Errorf("target: %w", orderErr)
			return targetErr
		}
		if found || at > cfg.maxPerOwner {
			return nil
		}
		// Keep only the lowest cap+1 distinct keys. The extra key proves
		// truncation without retaining an unbounded related-row set.
		pairs = slices.Insert(pairs, at, p)
		if len(pairs)-1 > cfg.maxPerOwner {
			pairs = pairs[:cfg.maxPerOwner+1]
		}
		byOwner[p.owner] = pairs
		return nil
	}
	err = relationPairs(ctx, field, ownerKeys, lookup, resolveConfig{scope: cfg.scope, related: cfg.related}, visit)
	if err != nil {
		err = fmt.Errorf("resolving include %s: %w", field.ExternalName, err)
		return IncludeRows{}, nil, err
	}
	out := IncludeRows{IDs: map[string][]string{}}
	kept := map[string]core.Key{}
	for owner, pairs := range byOwner {
		if len(pairs) > cfg.maxPerOwner {
			out.Truncated = append(out.Truncated, owner)
			pairs = pairs[:cfg.maxPerOwner]
		}
		ids := make([]string, len(pairs))
		for i, p := range pairs {
			ids[i] = p.text
			kept[p.text] = p.target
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
	// Owners, not pairs: two pairs of one owner and one target (typed
	// edges) count the owner once, as COUNT(DISTINCT owner) does.
	owners := map[string]map[string]struct{}{}
	visit := func(p relatedPair) error {
		seen, ok := owners[p.text]
		if !ok {
			seen = map[string]struct{}{}
			owners[p.text] = seen
		}
		seen[p.owner] = struct{}{}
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
	terms, err := r.relationTerms(ctx, everyPair(field))
	if err != nil {
		return nil, err
	}
	held, err := r.heldTargets(ctx, rel, terms.filter, keys)
	if err != nil {
		err = fmt.Errorf("filter: visible targets of %s: %w", field.ExternalName, err)
		return nil, err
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

// heldTargets are the texts (core.KeyTextOf) of the keys of rel's target
// rows among keys that the scope holds visible and filter selects: the rows
// a pair naming one of keys relates. Each key holds a value per target key
// column, normalized to its type (core.NormalizeKey).
func (r *memberResolver) heldTargets(ctx context.Context, rel *core.RelationSchema, filter *ParsedFilter, keys []core.Key) (map[string]bool, error) {
	within := ownersIn(rel.TargetKeys, keys).typed(rel.TargetTypes)
	target, err := r.targetRows(rel, filter, within)
	if err != nil {
		return nil, err
	}
	values, _, err := r.lookupValues(ctx, target)
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(values))
	for _, v := range values {
		text, textErr := targetText(rel, v)
		if textErr != nil {
			return nil, textErr
		}
		held[text] = true
	}
	return held, nil
}

// targetText is the text (core.KeyTextOf) of the target key v, a target
// row's key as a lookup projects it.
func targetText(rel *core.RelationSchema, v any) (string, error) {
	k, err := pairKey(v, len(rel.TargetKeys))
	if err != nil {
		return "", err
	}
	text, err := core.KeyTextOf(rel.TargetTypes, k)
	if err != nil {
		return "", err
	}
	return text, nil
}

// everyPair is the relation predicate each visible pair of field's relation
// meets, as an include and a relation facet read the pairs: a related
// resource's $some, a pair table compared by key's $not_null.
func everyPair(field *FieldSchema) *FilterNode {
	op := OpSome
	if field.Related == nil {
		op = OpNotNull
	}
	n := &FilterNode{Field: field, Op: op}
	return n
}

// relatedPair is a pair as relationPairs hands it on: its owner named by
// its text (core.KeyTextOf), the text SQL names it by, its target
// normalized (core.NormalizeKey) and the target's text.
type relatedPair struct {
	owner  string
	target core.Key
	text   string
}

// relationPairs reads the visible pairs of field's relation whose owner is
// among ownerKeys from lookup, under cfg's scope, and hands each to visit.
// A pair table holding one pair twice hands it twice. A relation with a
// target table reads its pairs as targetPairs does.
func relationPairs(ctx context.Context, field *FieldSchema, ownerKeys []core.Key, lookup IncludeLookup, cfg resolveConfig, visit func(relatedPair) error) error {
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
	owners := ownersIn(rel.SourceColumns, ownerKeys).typed(rel.SourceTypes)
	if rel.TargetTable != "" {
		err = r.targetPairs(ctx, lookup, field, owners, visit)
		return err
	}
	l, _, err := r.relationLookup(ctx, everyPair(field))
	if err != nil {
		return err
	}
	projecting(l, rel.TargetColumns)
	l.Where = WhereAll(l.Where, owners)
	l, err = r.inner(ctx, l)
	if err != nil {
		return err
	}
	err = readPairs(ctx, lookup, l, rel, visit)
	return err
}

// pairBatch is the most pairs targetPairs holds while it reads which of
// the target rows they name are visible.
const pairBatch = 1024

// targetPairs reads the pairs of field's relation, which has a target
// table, as relationPairs does: the pairs of the owners owners holds the
// pair table to, then, pairBatch pairs at a time, which of the target rows
// they name that no earlier batch named are visible, read by key in one
// lookup (heldTargets), and visit has the pairs whose target rows are. A
// relation predicate's member condition reads every visible target row of
// the tenant before the pairs, which costs the target table's size however
// few rows the owners' pairs name; read after the pairs, by key, the
// target rows cost what the pairs name.
func (r *memberResolver) targetPairs(ctx context.Context, lookup IncludeLookup, field *FieldSchema, owners *LookupCond, visit func(relatedPair) error) error {
	rel := field.Relation
	terms, err := r.relationTerms(ctx, everyPair(field))
	if err != nil {
		return err
	}
	// A pair naming no target row (a NULL key column) relates none.
	conds := make([]*LookupCond, 0, len(rel.TargetColumns)+1)
	for _, c := range rel.TargetColumns {
		conds = append(conds, WhereNotNull(c))
	}
	if terms.cond != nil {
		conds = append(conds, terms.cond)
	}
	where, err := r.scoped(rel.JoinTable, rel.SourceColumns, rel.TenantColumn, rel.DeletedColumn, WhereAll(conds...))
	if err != nil {
		return err
	}
	pairs := projecting(&Lookup{Table: rel.JoinTable, Where: WhereAll(where, owners)}, rel.TargetColumns)

	// visible holds whether each target row a batch has named is visible.
	visible := map[string]bool{}
	var batch []relatedPair
	flush := func() error {
		var unseen []core.Key
		for _, p := range batch {
			_, seen := visible[p.text]
			if seen {
				continue
			}
			visible[p.text] = false
			unseen = append(unseen, p.target)
		}
		if len(unseen) > 0 {
			held, heldErr := r.heldTargets(ctx, rel, terms.filter, unseen)
			if heldErr != nil {
				return heldErr
			}
			for text := range held {
				visible[text] = true
			}
		}
		for _, p := range batch {
			if !visible[p.text] {
				continue
			}
			visitErr := visit(p)
			if visitErr != nil {
				return visitErr
			}
		}
		batch = batch[:0]
		return nil
	}
	hold := func(p relatedPair) error {
		batch = append(batch, p)
		if len(batch) < pairBatch {
			return nil
		}
		flushErr := flush()
		return flushErr
	}
	err = readPairs(ctx, lookup, pairs, rel, hold)
	if err != nil {
		return err
	}
	err = flush()
	return err
}

// readPairs hands visit each pair l reads through lookup.
func readPairs(ctx context.Context, lookup IncludeLookup, l *Lookup, rel *core.RelationSchema, visit func(relatedPair) error) error {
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
	for pair, pairErr := range pairs {
		if pairErr != nil {
			return pairErr
		}
		contextErr = ctx.Err()
		if contextErr != nil {
			return contextErr
		}
		p, namedErr := namedPair(rel, pair)
		if namedErr != nil {
			return namedErr
		}
		visitErr := visit(p)
		if visitErr != nil {
			return visitErr
		}
	}
	return nil
}

// namedPair is pair as relationPairs hands it on.
func namedPair(rel *core.RelationSchema, pair IncludePair) (relatedPair, error) {
	owner, err := pairKey(pair.Owner, len(rel.SourceColumns))
	if err != nil {
		err = fmt.Errorf("owner: %w", err)
		return relatedPair{}, err
	}
	name, err := core.KeyTextOf(rel.SourceTypes, owner)
	if err != nil {
		err = fmt.Errorf("owner: %w", err)
		return relatedPair{}, err
	}
	stored, err := pairKey(pair.Target, len(rel.TargetColumns))
	if err != nil {
		err = fmt.Errorf("target: %w", err)
		return relatedPair{}, err
	}
	target, err := core.NormalizeKey(rel.TargetTypes, stored)
	if err != nil {
		err = fmt.Errorf("target: %w", err)
		return relatedPair{}, err
	}
	text, err := core.NormalizedKeyText(rel.TargetTypes, target)
	if err != nil {
		err = fmt.Errorf("target: %w", err)
		return relatedPair{}, err
	}
	p := relatedPair{owner: name, target: target, text: text}
	return p, nil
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
