package quarrymem

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// The memory provider holds no schema, so it holds each enforced
// belongs-to a resource declares (backend.Reference) as a SQL schema's
// foreign key holds it: a write of a row naming no row of the target, or
// one of another tenant, is refused (holdReferences), and a delete of a
// row others name, or an update of the unique columns they name it by,
// is restricted (restrictNamed), each with the *core.ConstraintError of
// kind ConstraintReference a SQL provider classifies the key's refusal as.

// incomingReference is an enforced reference the rows of table owner,
// whose tenant column is tenant, hold to another table's rows
// (catalogState.referencedBy).
type incomingReference struct {
	owner  string
	tenant string
	ref    backend.Reference
}

// same reports whether in and other are one foreign key: of one table,
// over the same pairs of columns to the same table, holding the tenant
// alike.
func (in incomingReference) same(other incomingReference) bool {
	same := in.owner == other.owner && in.ref.Table == other.ref.Table && in.ref.Tenant == other.ref.Tenant &&
		samePairs(in.ref.Columns, in.ref.Referenced, other.ref.Columns, other.ref.Referenced)
	return same
}

// samePairs reports whether columns paired with referenced are the pairs
// of from and to, in any order.
func samePairs(columns, referenced, from, to []string) bool {
	if len(columns) != len(from) || len(referenced) != len(to) || len(columns) != len(referenced) {
		return false
	}
	pairs := make(map[[2]string]bool, len(columns))
	for i, c := range columns {
		pairs[[2]string{c, referenced[i]}] = true
	}
	for i, c := range from {
		if !pairs[[2]string{c, to[i]}] {
			return false
		}
	}
	same := len(pairs) == len(from)
	return same
}

// referenceLookup finds the row of target that a row of owner names
// through ref: by the target's key in O(log n), or by the unique index of
// the constraint whose columns ref references, alone or with the target's
// tenant column when ref holds the tenant, in O(log n) once the index is
// built.
type referenceLookup struct {
	ref           backend.Reference
	owner, target *tableDef
	// columns are the positions of ref.Columns in owner, then of owner's
	// tenant column when ref holds the tenant: a row with a NULL in any of
	// them names no row, as SQL's MATCH SIMPLE reads it.
	columns []int
	// referenced are the target's columns a row is found by, in the order
	// find takes their values: ref.Referenced, then ref.Tenant when unique
	// holds it, each paired with columns at its position.
	referenced []string
	// byKey, when ref references the target's key, is the position in
	// referenced of each key column, in key order. Otherwise unique is the
	// target's constraint over referenced and byUnique the position in
	// referenced of each of its columns, in its order.
	byKey    []int
	unique   *indexDef
	byUnique []int
	// tenant and targetTenant are the positions of owner's and the
	// target's tenant columns, -1 when ref holds no tenant.
	tenant, targetTenant int
}

// lookupOf is the lookup of ref, a reference of owner's rows, whose tenant
// column is tenant, through the declared tables.
func (c *catalog) lookupOf(owner *tableDef, tenant string, ref backend.Reference) (*referenceLookup, error) {
	target, ok := c.table(ref.Table)
	if !ok {
		err := fmt.Errorf("quarrymem: relation %q: table %q: no resource declares it", ref.Relation, ref.Table)
		return nil, err
	}
	columns, err := owner.positions(ref.Columns)
	if err != nil {
		err = fmt.Errorf("quarrymem: relation %q: %w", ref.Relation, err)
		return nil, err
	}
	l := &referenceLookup{ref: ref, owner: owner, target: target, columns: columns, referenced: ref.Referenced, tenant: -1, targetTenant: -1}
	if ref.Tenant != "" {
		var tenants []int
		tenants, err = owner.positions([]string{tenant})
		if err != nil {
			err = fmt.Errorf("quarrymem: relation %q: %w", ref.Relation, err)
			return nil, err
		}
		var targetTenants []int
		targetTenants, err = target.positions([]string{ref.Tenant})
		if err != nil {
			err = fmt.Errorf("quarrymem: relation %q: %w", ref.Relation, err)
			return nil, err
		}
		l.tenant, l.targetTenant = tenants[0], targetTenants[0]
		l.columns = append(l.columns, l.tenant)
	}
	keyNames := target.keyNames()
	if backend.SameColumns(ref.Referenced, keyNames) {
		l.byKey = make([]int, len(keyNames))
		for i, k := range keyNames {
			l.byKey[i] = slices.Index(ref.Referenced, k)
		}
		return l, nil
	}
	// A reference within one tenant pairs the tenant columns too, so the
	// constraint its foreign key references may hold the target's.
	withTenant := append(slices.Clone(ref.Referenced), ref.Tenant)
	for _, u := range target.uniques {
		// A foreign key cannot reference a partial index.
		if u.liveOn != "" {
			continue
		}
		referenced := ref.Referenced
		if !backend.SameColumns(referenced, u.names) {
			heldWithTenant := ref.Tenant != "" && backend.SameColumns(withTenant, u.names)
			if !heldWithTenant {
				continue
			}
			referenced = withTenant
		}
		l.unique = &u
		l.referenced = referenced
		l.byUnique = make([]int, len(u.names))
		for i, name := range u.names {
			l.byUnique[i] = slices.Index(referenced, name)
		}
		return l, nil
	}
	err = fmt.Errorf("quarrymem: relation %q: references %s (%s), which is neither its key nor a unique constraint its resources declare%s",
		ref.Relation, ref.Table, quotedNames(ref.Referenced), withTenantText(ref.Tenant))
	return nil, err
}

// names reports whether rec, a row of the owner, names a row: whether
// every column it names one through holds a value.
func (l *referenceLookup) names(rec *record) bool {
	for _, at := range l.columns {
		value := rec.value(at)
		if isNull(value) {
			return false
		}
	}
	return true
}

// unchanged reports whether rec holds what old, the row it replaced, held
// in every column it names a row through, so it names the row old named.
func (l *referenceLookup) unchanged(rec, old *record) bool {
	same := sameValues(l.owner, l.columns, rec, old)
	return same
}

// named is the row of the target that rec, a row of the owner naming one
// (names), names, of any deleted state, as a foreign key ignores a soft
// delete; nil for none, and for one of another tenant when the reference
// holds the tenant.
func (l *referenceLookup) named(w *write, rec *record) (*record, error) {
	values := valuesAt(rec, l.columns[:len(l.referenced)])
	row, err := l.find(w, values)
	if err != nil || row == nil {
		return nil, err
	}
	held, err := l.sameTenant(rec, row)
	if err != nil || !held {
		return nil, err
	}
	return row, nil
}

// find is the row of the target holding values in the referenced columns,
// in l.referenced's order; nil for none. A value the target's column
// cannot hold is held by no row.
func (l *referenceLookup) find(w *write, values core.Key) (*record, error) {
	rows := w.rows(l.target.name)
	if rows == nil {
		return nil, nil
	}
	var probe *record
	if l.byKey != nil {
		held := false
		probe, held = l.keyProbe(values)
		if !held {
			return nil, nil
		}
	} else {
		scalars, held := l.uniqueScalars(values)
		if !held {
			return nil, nil
		}
		index, err := w.indexTree(l.target, *l.unique)
		if err != nil {
			return nil, err
		}
		rowKey, found := l.unique.rowKey(index, scalars)
		if !found {
			return nil, nil
		}
		probe = &record{keys: rowKey}
	}
	row, found := rows.Get(probe)
	if !found {
		return nil, nil
	}
	return row, nil
}

// keyProbe is the probe of the target's row keyed by values, in
// l.referenced's order; false when a key column cannot hold its value,
// which no row then holds.
func (l *referenceLookup) keyProbe(values core.Key) (*record, bool) {
	key := make(core.Key, len(l.byKey))
	for i, at := range l.byKey {
		key[i] = values[at]
	}
	probe, err := l.target.probe(key)
	if err != nil {
		return nil, false
	}
	return probe, true
}

// uniqueScalars are values as the unique index orders them, in its
// constraint's column order; false when a column cannot hold its value,
// which no row then holds.
func (l *referenceLookup) uniqueScalars(values core.Key) ([]core.Scalar, bool) {
	ordered := make(core.Key, len(l.byUnique))
	for i, at := range l.byUnique {
		ordered[i] = values[at]
	}
	scalars, held := l.unique.scalarsOf(l.target, ordered)
	return scalars, held
}

// sameTenant reports whether row, the target's row rec names, is of rec's
// tenant, or the reference holds no tenant.
func (l *referenceLookup) sameTenant(rec, row *record) (bool, error) {
	if l.tenant < 0 {
		return true, nil
	}
	tenants := tenantPositions{referenced: l.target, referencing: l.owner, referencedAt: l.targetTenant, referencingAt: l.tenant}
	same, err := tenants.same(row, rec)
	if err != nil {
		err = fmt.Errorf("quarrymem: relation %q: %w", l.ref.Relation, err)
		return false, err
	}
	return same, nil
}

// tenantPair are the tenant columns a foreign key pairs when it holds a
// reference within one tenant: the referenced table's and the referencing
// table's. It pairs none unless both are set.
type tenantPair struct {
	referenced, referencing string
}

// positions are p's columns' positions in referenced and referencing, the
// tables whose tenant columns p names.
func (p tenantPair) positions(referenced, referencing *tableDef) (tenantPositions, error) {
	tenants := tenantPositions{referencedAt: -1, referencingAt: -1}
	if p.referenced == "" || p.referencing == "" {
		return tenants, nil
	}
	referencedAt, ok := referenced.index[p.referenced]
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: tenant column %q is no column of the table", referenced.name, p.referenced)
		return tenantPositions{}, err
	}
	referencingAt, ok := referencing.index[p.referencing]
	if !ok {
		err := fmt.Errorf("quarrymem: table %q: tenant column %q is no column of the table", referencing.name, p.referencing)
		return tenantPositions{}, err
	}
	tenants = tenantPositions{referenced: referenced, referencing: referencing, referencedAt: referencedAt, referencingAt: referencingAt}
	return tenants, nil
}

// tenantPositions are a tenantPair's columns in the tables it pairs, at
// -1 when it pairs none.
type tenantPositions struct {
	referenced, referencing     *tableDef
	referencedAt, referencingAt int
}

// same reports whether referencing, a row of the referencing table, holds
// the tenant row, a row of the referenced table, holds, each read as its
// column's type holds it; true when the pair pairs no tenants, false when
// either is NULL.
func (t tenantPositions) same(row, referencing *record) (bool, error) {
	if t.referencedAt < 0 {
		return true, nil
	}
	theirs, err := tenantText(t.referenced, t.referencedAt, row)
	if err != nil || theirs == "" {
		return false, err
	}
	ours, err := tenantText(t.referencing, t.referencingAt, referencing)
	if err != nil || ours == "" {
		return false, err
	}
	same := ours == theirs
	return same, nil
}

// tenantText is the text of rec's tenant, in def's column at; empty for
// NULL.
func tenantText(def *tableDef, at int, rec *record) (string, error) {
	value := rec.value(at)
	if isNull(value) {
		return "", nil
	}
	text, err := core.KeyTextOf([]core.TypeInfo{def.columns[at].typ}, core.Key{value})
	if err != nil {
		err = fmt.Errorf("tenant column of %s: %w", def.name, err)
		return "", err
	}
	return text, nil
}

// violation is the *core.ConstraintError of a write of table's resource
// that ref's foreign key refuses, by the write's row index, -1 for none.
func violation(table string, ref backend.Reference, index int) error {
	err := &core.ConstraintError{Table: table, Kind: core.ConstraintReference, Relation: ref.Relation, Columns: slices.Clone(ref.Columns), Index: index}
	return err
}

// holdReferences refuses rows, rows of def's table the write wrote for
// res, when one of them names no row through an enforced reference of res
// (named), with the violation of the first, by its index in the write
// (index; -1 where it has none), as a SQL provider's foreign key refuses
// the statement once it ends: the write's other rows, written before it,
// are found. before are the rows each of rows replaced, nil for an
// insert: a row naming what the row it replaced named is not looked up
// again, as PostgreSQL does not check an update that keeps the key.
func (w *write) holdReferences(c *catalog, res *backend.Resource, def *tableDef, rows, before []*record, index func(i int) int) error {
	for _, ref := range res.References {
		if !ref.Enforced {
			continue
		}
		l, err := c.lookupOf(def, res.Tenant, ref)
		if err != nil {
			return err
		}
		for i, rec := range rows {
			if !l.names(rec) {
				continue
			}
			if before != nil && l.unchanged(rec, before[i]) {
				continue
			}
			var row *record
			row, err = l.named(w, rec)
			if err != nil {
				return err
			}
			if row == nil {
				err = violation(res.Table, ref, index(i))
				return err
			}
		}
	}
	return nil
}

// removal is rows of def's table a write removed (a delete, its
// cascades), or rewrote so they no longer hold what other rows name them
// by.
type removal struct {
	def  *tableDef
	rows []*record
}

// restrictDeleted refuses a delete that removed rows other rows still
// name through an enforced reference (catalog.referencedBy), as a foreign
// key's NO ACTION refuses the statement once it ends, so a cascade or a
// SET NULL that reached the naming rows first lets it through. A
// reference a has-many of the delete carries out (tables' Children over
// the same columns) asks nothing more: its OnDelete did what it declares.
func (u *updater) restrictDeleted(ctx context.Context, removed []removal, tables map[string]backend.TableDelete) error {
	for _, r := range removed {
		for _, in := range u.db.catalog.referencedBy(r.def.name) {
			if carriedOut(tables[r.def.name].Children, in) {
				continue
			}
			err := u.restrictNamed(ctx, r.def, r.rows, in)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// carriedOut reports whether one of children, a delete's has-many
// relations, is in's foreign key from the other side.
func carriedOut(children []*core.RelationSchema, in incomingReference) bool {
	for _, rel := range children {
		carried := rel.JoinTable == in.owner && samePairs(rel.SourceColumns, rel.OwnerColumns(), in.ref.Columns, in.ref.Referenced)
		if carried {
			return true
		}
	}
	return false
}

// restrictRewritten refuses an update that rewrote, in replaced's rows,
// what other rows name them by through an enforced reference to unique
// columns that are not the key (an update assigns no key column), unless
// another row of the table holds it now: as a foreign key's NO ACTION
// refuses the statement once it ends. changed are the rows that replaced
// them, paired by position.
func (u *updater) restrictRewritten(ctx context.Context, replaced, changed []*record) error {
	for _, in := range u.db.catalog.referencedBy(u.def.name) {
		lookup, err := u.incomingLookup(in)
		if err != nil {
			return err
		}
		at, err := u.def.positions(lookup.referenced)
		if err != nil {
			err = fmt.Errorf("quarrymem: relation %q of %s: %w", in.ref.Relation, in.owner, err)
			return err
		}
		var left []*record
		for i, old := range replaced {
			before := valuesAt(old, at)
			if slices.ContainsFunc(before, isNull) || sameValues(u.def, at, old, changed[i]) {
				continue
			}
			var holder *record
			holder, err = lookup.find(u.w, before)
			if err != nil {
				return err
			}
			if holder == nil {
				left = append(left, old)
			}
		}
		err = u.restrictNamed(ctx, u.def, left, in)
		if err != nil {
			return err
		}
	}
	return nil
}

// incomingLookup is the lookup of in, a reference to the updater's table.
func (u *updater) incomingLookup(in incomingReference) (*referenceLookup, error) {
	owner, ok := u.db.catalog.table(in.owner)
	if !ok {
		err := fmt.Errorf("quarrymem: relation %q: table %q: no resource declares it", in.ref.Relation, in.owner)
		return nil, err
	}
	l, err := u.db.catalog.lookupOf(owner, in.tenant, in.ref)
	return l, err
}

// sameValues reports whether a and b, rows of def's table, hold the same
// value at each of at.
func sameValues(def *tableDef, at []int, a, b *record) bool {
	for _, pos := range at {
		x, y := a.value(pos), b.value(pos)
		xNull, yNull := isNull(x), isNull(y)
		if xNull || yNull {
			if xNull != yNull {
				return false
			}
			continue
		}
		order, err := core.CompareCanonical(def.columns[pos].typ, x, y)
		if err != nil || order != 0 {
			return false
		}
	}
	return true
}

// restrictNamed refuses the write when a row of in's owner table names
// one of rows, rows of def's table it removed or rewrote, found through
// the owner table's index of the foreign key as a has-many's referencing
// rows are (referenced), with the violation of in's relation.
func (u *updater) restrictNamed(ctx context.Context, def *tableDef, rows []*record, in incomingReference) error {
	if len(rows) == 0 {
		return nil
	}
	owner, ok := u.db.catalog.table(in.owner)
	if !ok {
		err := fmt.Errorf("quarrymem: relation %q: table %q: no resource declares it", in.ref.Relation, in.owner)
		return err
	}
	rel := &core.RelationSchema{Kind: core.HasMany, JoinTable: in.owner, SourceColumns: in.ref.Columns, OwnerKey: in.ref.Referenced}
	pair := tenantPair{referenced: in.ref.Tenant, referencing: in.tenant}
	named, err := u.referenced(ctx, def, rows, owner, rel, pair)
	if err != nil {
		return err
	}
	if !named {
		return nil
	}
	err = violation(u.res.Table, in.ref, -1)
	return err
}

// quotedNames are names joined for a message.
func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	joined := strings.Join(quoted, ", ")
	return joined
}

// withTenantText is how a refusal of a reference within one tenant names
// the target's tenant column its constraint may hold: empty when it holds
// none.
func withTenantText(tenant string) string {
	if tenant == "" {
		return ""
	}
	text := " alone or with " + tenant
	return text
}
