package filter

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// MembershipLookup resolves the lookups of membership constraints for a
// backend that does not run them as SQL. LookupValues returns the Project
// values of the rows of l.Table that l.Where selects (MatchLookupRow), as
// ctx — its tenant and transaction — sees them and with no other scoping,
// so the answer is the SQL subquery's. NULL values are returned as nil.
// For a lookup projecting ProjectKey, which a relation correlating keys of
// several columns asks, each value is a core.Key of the row's values in
// ProjectKey's order. An error refuses the request.
type MembershipLookup interface {
	LookupValues(ctx context.Context, l *Lookup) ([]any, error)
}

// RelationLookup is a MembershipLookup that also answers lookups with a
// Filter — relation predicates on a backend that does not run SQL.
// LookupFilteredValues returns the Project values (or ProjectKey keys) of
// the rows of l.Table that both l.Where (MatchLookupRow) and l.Filter select, the filter
// evaluated by the store's own filter evaluator over the table's rows.
type RelationLookup interface {
	MembershipLookup
	LookupFilteredValues(ctx context.Context, l *Lookup) ([]any, error)
}

// ResolveMemberships returns f with every membership constraint replaced by
// the predicate its resolved set amounts to, which a backend evaluating rows
// in memory already implements:
//
//   - the field `$in` the non-NULL values, normalized as policy values are —
//     no rows make it false, NULL or not, as SQL's `x IN (empty subquery)`;
//   - OR'd with SQL's unknown when a resolved value is NULL, as SQL's
//     `x IN (…, NULL)` is unknown unless x is a member.
//
// Each lookup is resolved once, before any row is read. With a nil lookup
// every membership is SQL's unknown: it admits no row the constraint would
// refuse, under AND, OR and NOT. f itself is not modified.
//
// Relation predicates resolve the same way (RelationLookup): `$some` is the
// owner's correlation field `$in` the related rows' correlation values,
// `$none` its negation or a NULL correlation, as NOT EXISTS admits one. They
// need a lookup and, for tenant-scoped relations, a RelationScope.Tenant (ResolveRelationScope); without one
// they are refused rather than answered empty.
func ResolveMemberships(ctx context.Context, f *ParsedFilter, lookup MembershipLookup, opts ...ResolveOption) (*ParsedFilter, error) {
	if f == nil || f.ast == nil || !hasMember(f.ast.Root) && !hasRelation(f.ast.Root) {
		return f, nil
	}
	cfg := resolveConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	cfg.related = cfg.related.at(time.Now().UTC())
	if cfg.scope.row.column != "" {
		err := errors.New("filter: ResolveMemberships reads one tenant's rows; resolve each tenant's with RelationScope.Tenant instead of RowTenant")
		return nil, err
	}
	r := newMemberResolver(lookup, cfg)
	root, err := r.resolve(ctx, f.ast.Root)
	if err != nil {
		return nil, err
	}
	// The resolved filter keeps the schema the input was parsed for.
	out := *f
	out.ast = &FilterAST{Root: root}
	memberships := &out
	return memberships, nil
}

type memberResolver struct {
	lookup MembershipLookup
	// answers holds each lookup's answer by the lookup, not the node built
	// from it: constraints on different fields may share one lookup, and
	// each normalizes the values for its own field.
	answers map[*Lookup]lookupAnswer
	norm    *FilterParser
	cfg     resolveConfig
}

// lookupAnswer is what a lookup determines: its non-NULL values as stored,
// and whether a NULL was among them.
type lookupAnswer struct {
	values  []any
	hasNull bool
}

func newMemberResolver(lookup MembershipLookup, cfg resolveConfig) *memberResolver {
	resolver := &memberResolver{
		lookup: lookup, cfg: cfg,
		answers: map[*Lookup]lookupAnswer{},
		norm:    NewFilterParser(&ResourceSchema{}, &core.ParserConfig{MaxDepth: math.MaxInt, MaxArraySize: math.MaxInt}),
	}
	return resolver
}

func (r *memberResolver) resolve(ctx context.Context, n *FilterNode) (*FilterNode, error) {
	if n == nil || !hasMember(n) && !hasRelation(n) {
		return n, nil
	}
	if n.Field != nil && n.Field.Relation != nil {
		relation, err := r.relation(ctx, n)
		return relation, err
	}
	if n.Op == OpMember {
		member, err := r.member(ctx, n)
		return member, err
	}
	out := *n
	out.Children = make([]*FilterNode, len(n.Children))
	for i, c := range n.Children {
		rc, err := r.resolve(ctx, c)
		if err != nil {
			return nil, err
		}
		out.Children[i] = rc
	}
	filterNode := &out
	return filterNode, nil
}

func (r *memberResolver) member(ctx context.Context, n *FilterNode) (*FilterNode, error) {
	if r.lookup == nil {
		member := unknownNode()
		return member, nil
	}
	err := n.Member.validateProjecting(1)
	if err != nil {
		return nil, err
	}
	members, hasNull, err := r.values(ctx, n.Field, n.Member)
	if err != nil {
		return nil, err
	}
	node := &FilterNode{Field: n.Field, Op: OpIn, Value: members}
	if hasNull {
		node = &FilterNode{Op: OpOr, Children: []*FilterNode{node, unknownNode()}}
	}
	return node, nil
}

// values answers l and returns its distinct non-NULL values normalized for
// field, and whether a NULL was among them.
func (r *memberResolver) values(ctx context.Context, field *FieldSchema, l *Lookup) ([]any, bool, error) {
	raw, hasNull, err := r.lookupValues(ctx, l)
	if err != nil {
		return nil, false, err
	}
	members := make([]any, 0, len(raw))
	seen := make(map[any]struct{}, len(raw))
	for _, v := range raw {
		nv, err := r.norm.normalizeMember(field, projectedValue(v))
		if err != nil {
			err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
			return nil, false, err
		}
		typeOf := reflect.TypeOf(nv)
		if typeOf.Comparable() {
			_, dup := seen[nv]
			if dup {
				continue
			}
			seen[nv] = struct{}{}
		}
		members = append(members, nv)
	}
	return members, hasNull, nil
}

// keys answers l, which projects a key, and returns its distinct keys
// without NULL, each value normalized for its field in fields.
func (r *memberResolver) keys(ctx context.Context, fields []*FieldSchema, l *Lookup) ([]core.Key, error) {
	raw, _, err := r.lookupValues(ctx, l)
	if err != nil {
		return nil, err
	}
	types := make([]core.TypeInfo, len(fields))
	for i, f := range fields {
		types[i] = core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind}
	}
	keys := make([]core.Key, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, v := range raw {
		stored := v.(core.Key)
		k := make(core.Key, len(fields))
		for i, f := range fields {
			k[i], err = r.norm.normalizeMember(f, projectedValue(stored[i]))
			if err != nil {
				err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
				return nil, err
			}
		}
		text, err := core.KeyTextOf(types, k)
		if err != nil {
			err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
			return nil, err
		}
		_, dup := seen[text]
		if dup {
			continue
		}
		seen[text] = struct{}{}
		keys = append(keys, k)
	}
	return keys, nil
}

// inner is l with every member condition answered: a store sees only
// comparisons, the inner lookups' values as LookupOpIn and their keys as
// LookupOpKeyIn.
func (r *memberResolver) inner(ctx context.Context, l *Lookup) (*Lookup, error) {
	if l.Where == nil || !hasMemberCond(l.Where) {
		return l, nil
	}
	where, err := r.innerCond(ctx, l.Where)
	if err != nil {
		return nil, err
	}
	out := *l
	out.Where = where
	inner := &out
	return inner, nil
}

func (r *memberResolver) innerCond(ctx context.Context, c *LookupCond) (*LookupCond, error) {
	if c.Op == LookupOpMember {
		vs, _, err := r.lookupValues(ctx, c.Lookup)
		if err != nil {
			return nil, err
		}
		innerCond := WhereIn(c.Column, vs...).typed(c.Types)
		return innerCond, nil
	}
	if c.Op == LookupOpKeyMember {
		vs, _, err := r.lookupValues(ctx, c.Lookup)
		if err != nil {
			return nil, err
		}
		keys := make([]core.Key, len(vs))
		for i, v := range vs {
			keys[i] = v.(core.Key)
		}
		innerCond := WhereKeyIn(c.Columns, keys...).typed(c.Types)
		return innerCond, nil
	}
	if len(c.And) == 0 && len(c.Or) == 0 {
		return c, nil
	}
	out := *c
	group := func(cs []*LookupCond) ([]*LookupCond, error) {
		res := make([]*LookupCond, len(cs))
		for i, child := range cs {
			rc, err := r.innerCond(ctx, child)
			if err != nil {
				return nil, err
			}
			res[i] = rc
		}
		return res, nil
	}
	var err error
	out.And, err = group(c.And)
	if err != nil {
		return nil, err
	}
	out.Or, err = group(c.Or)
	if err != nil {
		return nil, err
	}
	innerCond := &out
	return innerCond, nil
}

// lookupValues answers l — its inner lookups first — as stored values,
// NULLs dropped and reported. Each lookup is asked once per resolution.
func (r *memberResolver) lookupValues(ctx context.Context, l *Lookup) ([]any, bool, error) {
	a, ok := r.answers[l]
	if ok {
		return a.values, a.hasNull, nil
	}
	values, hasNull, err := r.ask(ctx, l)
	if err != nil {
		return nil, false, err
	}
	r.answers[l] = lookupAnswer{values: values, hasNull: hasNull}
	return values, hasNull, nil
}

func (r *memberResolver) ask(ctx context.Context, l *Lookup) ([]any, bool, error) {
	l, err := r.inner(ctx, l)
	if err != nil {
		return nil, false, err
	}
	err = ctx.Err()
	if err != nil {
		err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
		return nil, false, err
	}
	var values []any
	if l.Filter != nil {
		rl, ok := r.lookup.(RelationLookup)
		if !ok {
			err = fmt.Errorf("lookup on %s filters its rows; the membership lookup cannot evaluate filters (RelationLookup): %w", l.Table, ErrRelationUnresolvable)
			return nil, false, err
		}
		values, err = rl.LookupFilteredValues(ctx, l)
	} else {
		values, err = r.lookup.LookupValues(ctx, l)
	}
	if err != nil {
		err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
		return nil, false, err
	}
	out := make([]any, 0, len(values))
	hasNull := false
	for _, v := range values {
		if l.ProjectKey != nil {
			// A key holding NULL equals no row's, as a row value with a NULL
			// column is never IN a set.
			k, err := projectedKey(l, v)
			if err != nil {
				err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
				return nil, false, err
			}
			if k == nil {
				hasNull = true
				continue
			}
			out = append(out, k)
			continue
		}
		stored, err := lookupStored(l.Project, v)
		if err != nil {
			err = fmt.Errorf("filter: membership lookup on %s: %w", l.Table, err)
			return nil, false, err
		}
		if stored == nil {
			hasNull = true
			continue
		}
		out = append(out, stored)
	}
	return out, hasNull, nil
}

// projectedKey is a value a lookup projecting a key answered, which must be
// a key of a value per ProjectKey column, each read as the database holds
// it (lookupStored); nil for a key holding NULL. Any other answer is the
// store's defect.
func projectedKey(l *Lookup, v any) (core.Key, error) {
	var k []any
	switch kv := v.(type) {
	case core.Key:
		k = kv
	case []any:
		k = kv
	default:
		err := fmt.Errorf("lookup projecting the key (%s) answered a %s, not a core.Key", strings.Join(l.ProjectKey, ", "), gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	if len(k) != len(l.ProjectKey) {
		err := fmt.Errorf("lookup projecting the key (%s) answered a key of %d values", strings.Join(l.ProjectKey, ", "), len(k))
		return nil, err
	}
	out := make(core.Key, len(k))
	for i, value := range k {
		stored, err := lookupStored(l.ProjectKey[i], value)
		if err != nil || stored == nil {
			return nil, err
		}
		out[i] = stored
	}
	return out, nil
}

func hasMemberCond(c *LookupCond) bool {
	if c == nil {
		return false
	}
	if c.Op == LookupOpMember || c.Op == LookupOpKeyMember {
		return true
	}
	ok := slices.ContainsFunc(c.And, hasMemberCond) || slices.ContainsFunc(c.Or, hasMemberCond)
	return ok
}

func hasMember(n *FilterNode) bool {
	if n == nil {
		return false
	}
	if n.Op == OpMember {
		return true
	}
	containsFunc := slices.ContainsFunc(n.Children, hasMember)
	return containsFunc
}

// MatchLookupRow reports whether cond selects a lookup row, given its column
// values: values compare as SQL compares stored values — numbers by exact
// value, times by instant, UUIDs as their canonical text, strings by content
// and a NULL column selects nothing. A nil cond selects every row; a
// column the row lacks is an error, so a misspelt column cannot silently
// select nothing.
//
// MatchLookupRow types an untyped comparison by its values alone, as no
// store declares the row's columns: it compares a row with each of a
// condition's values. A store that declares its columns' types compiles a
// lookup once instead (CompileLookup), comparing each column as its type.
func MatchLookupRow(cond *LookupCond, column func(name string) (value any, ok bool)) (bool, error) {
	if cond == nil {
		return true, nil
	}
	switch {
	case len(cond.And) > 0:
		for _, child := range cond.And {
			ok, err := MatchLookupRow(child, column)
			if err != nil || !ok {
				return false, err
			}
		}
		return true, nil
	case len(cond.Or) > 0:
		for _, child := range cond.Or {
			ok, err := MatchLookupRow(child, column)
			if err != nil || ok {
				return ok, err
			}
		}
		return false, nil
	}
	switch cond.Op {
	case LookupOpKeyIn:
		matchLookupRow, err := matchKey(cond, column)
		return matchLookupRow, err
	case LookupOpKeyMember:
		err := invalidLookup(fmt.Sprintf("lookup key (%s) is a member of an unanswered lookup; ResolveMemberships answers it", strings.Join(cond.Columns, ", ")))
		return false, err
	}
	raw, ok := column(cond.Column)
	if !ok {
		err := invalidLookup(fmt.Sprintf("lookup row has no column %q", cond.Column))
		return false, err
	}
	v, err := lookupStored(cond.Column, raw)
	if err != nil {
		return false, err
	}
	switch cond.Op {
	case LookupOpNull:
		matchLookupRow := v == nil
		return matchLookupRow, nil
	case LookupOpNotNull:
		matchLookupRow := v != nil
		return matchLookupRow, nil
	case LookupOpMember:
		err = invalidLookup(fmt.Sprintf("lookup column %q is a member of an unanswered lookup; ResolveMemberships answers it", cond.Column))
		return false, err
	case LookupOpEq:
		want, err := lookupStored(cond.Column, cond.Value)
		if err != nil {
			return false, err
		}
		matchLookupRow := equalAs(cond.Types, 0, v, want)
		return matchLookupRow, nil
	case LookupOpIn:
		for _, value := range cond.Values {
			want, err := lookupStored(cond.Column, value)
			if err != nil {
				return false, err
			}
			if equalAs(cond.Types, 0, v, want) {
				return true, nil
			}
		}
		return false, nil
	}
	invalidLookupErr := invalidLookup(fmt.Sprintf("lookup column %q has unknown operator %q", cond.Column, cond.Op))
	return false, invalidLookupErr
}

// equalAs is a lookup condition's equality of a stored value and its value
// in compared column i, both as the database holds them (lookupStored), nil
// for NULL: lookupEqual, or, for a typed condition (LookupCond.Types), the
// two values' canonical texts as the column's type (core.CanonicalText),
// one exactly when the database holds them equal.
func equalAs(types []core.TypeInfo, i int, stored, want any) bool {
	if types == nil {
		equal := lookupEqual(stored, want)
		return equal
	}
	if stored == nil || want == nil {
		return false
	}
	x, err := core.CanonicalText(types[i], projectedValue(stored))
	if err != nil {
		return false
	}
	y, err := core.CanonicalText(types[i], projectedValue(want))
	ok := err == nil && x == y
	return ok
}

// lookupEqual is SQL equality of a stored value and a lookup's value, as
// the lookup's statement compares them (lookupCondSQL): equal in the one
// order of the type both are compared as (lookupType, core.CompareCanonical),
// so a timestamp compares at its instant whether stored as a time or as its
// text, a UUID in either case, a date by its day, and numbers by value, a
// decimal beyond float64's precision ("1.50" is 1.5).
func lookupEqual(stored, want any) bool {
	if stored == nil || want == nil {
		return false
	}
	c, err := core.CompareCanonical(lookupType(stored, want), stored, want)
	equal := err == nil && c == 0
	return equal
}

// lookupType is the type an untyped lookup compares a stored value and its
// value as: a decimal when either is one; no type, whose values compare as
// the scalars both are, for two numbers; otherwise the lookup value's Go
// type (core.TypeOf), or no type when it names no scalar.
func lookupType(stored, want any) core.TypeInfo {
	if isLookupDecimal(stored) || isLookupDecimal(want) {
		decimal := core.TypeInfo{Type: core.FieldTypeDecimal}
		return decimal
	}
	if core.IsNumber(stored) && core.IsNumber(want) {
		return core.TypeInfo{}
	}
	info := core.TypeOf(reflect.TypeOf(want))
	if !core.IsKeyType(info.Type) {
		return core.TypeInfo{}
	}
	return info
}

// matchKey reports whether a row's key columns equal one of a WhereKeyIn's
// keys, column by column as WhereEq compares (lookupEqual); a NULL column
// equals none.
func matchKey(cond *LookupCond, column func(name string) (value any, ok bool)) (bool, error) {
	row := make([]any, len(cond.Columns))
	ok, err := readKeyColumns(cond.Columns, column, row)
	if err != nil || !ok {
		return false, err
	}
	for _, k := range cond.Keys {
		if len(k) != len(row) {
			err = invalidLookup(fmt.Sprintf("lookup key (%s) has a key of %d values", strings.Join(cond.Columns, ", "), len(k)))
			return false, err
		}
		equal := true
		for i, value := range k {
			want, err := lookupStored(cond.Columns[i], value)
			if err != nil {
				return false, err
			}
			if !equalAs(cond.Types, i, row[i], want) {
				equal = false
				break
			}
		}
		if equal {
			return true, nil
		}
	}
	return false, nil
}

// readKeyColumns reads a row's key columns into row, each as the database
// holds it (lookupStored): false for a NULL column, which equals no key,
// and an error for a column the row lacks.
func readKeyColumns(columns []string, column func(name string) (value any, ok bool), row []any) (bool, error) {
	for i, name := range columns {
		v, ok := column(name)
		if !ok {
			err := invalidLookup(fmt.Sprintf("lookup row has no column %q", name))
			return false, err
		}
		stored, err := lookupStored(name, v)
		if err != nil || stored == nil {
			return false, err
		}
		row[i] = stored
	}
	return true, nil
}

// lookupStored is a lookup's value, or a lookup row's, as the database
// holds it (core.StoredValue): a scanned pointer followed, a driver.Valuer
// read; nil for NULL. Lookup values and stored rows are read through it
// alike, so a typed and an untyped comparison see one value.
func lookupStored(column string, v any) (any, error) {
	stored, null, err := core.StoredValue(v)
	if err != nil {
		err = invalidLookup(fmt.Sprintf("lookup column %q: %v", column, err))
		return nil, err
	}
	if null {
		return nil, nil
	}
	return stored, nil
}

// projectedValue is a stored value (lookupStored) as normalization takes
// it: a UUID column scans to a UUID type (core.IsUUIDType), and
// normalization reads UUIDs as text.
func projectedValue(stored any) any {
	u, ok := core.UUIDText(stored)
	if ok {
		return u
	}
	return stored
}
