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
// the constraint whose columns ref references, in O(log n) once the
// index is built.
type referenceLookup struct {
	ref           backend.Reference
	owner, target *tableDef
	// columns are the positions of ref.Columns in owner, then of owner's
	// tenant column when ref holds the tenant: a row with a NULL in any of
	// them names no row, as SQL's MATCH SIMPLE reads it.
	columns []int
	// byKey, when ref references the target's key, is the position in
	// ref.Referenced of each key column, in key order. Otherwise unique is
	// the target's constraint over ref.Referenced and byUnique the
	// position in ref.Referenced of each of its columns, in its order.
	byKey    []int
	unique   *uniqueDef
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
	l := &referenceLookup{ref: ref, owner: owner, target: target, columns: columns, tenant: -1, targetTenant: -1}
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
	for _, u := range target.uniques {
		if !backend.SameColumns(ref.Referenced, u.names) {
			continue
		}
		l.unique = &u
		l.byUnique = make([]int, len(u.names))
		for i, name := range u.names {
			l.byUnique[i] = slices.Index(ref.Referenced, name)
		}
		return l, nil
	}
	err = fmt.Errorf("quarrymem: relation %q: references %s (%s), which is neither its key nor a unique constraint its resources declare",
		ref.Relation, ref.Table, quotedNames(ref.Referenced))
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
	values := valuesAt(rec, l.columns[:len(l.ref.Columns)])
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
// in ref.Referenced's order; nil for none. A value the target's column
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
		index, err := w.uniqueIndex(l.target, *l.unique)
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
// ref.Referenced's order; false when a key column cannot hold its value,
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
	scalars := make([]core.Scalar, len(l.byUnique))
	for i, at := range l.byUnique {
		c := l.target.columns[l.unique.columns[i]]
		stored, err := core.StorageValue(c.typ, values[at])
		if err != nil {
			return nil, false
		}
		s, present, err := core.StoredScalarOf(c.typ, stored)
		if err != nil || !present {
			return nil, false
		}
		scalars[i] = s
	}
	return scalars, true
}

// sameTenant reports whether row, the target's row rec names, is of rec's
// tenant, or the reference holds no tenant.
func (l *referenceLookup) sameTenant(rec, row *record) (bool, error) {
	if l.tenant < 0 {
		return true, nil
	}
	theirs := row.value(l.targetTenant)
	if isNull(theirs) {
		return false, nil
	}
	ownerType := []core.TypeInfo{l.owner.columns[l.tenant].typ}
	ours, err := core.KeyTextOf(ownerType, core.Key{rec.value(l.tenant)})
	if err != nil {
		err = fmt.Errorf("quarrymem: relation %q: tenant column of %s: %w", l.ref.Relation, l.owner.name, err)
		return false, err
	}
	targetType := []core.TypeInfo{l.target.columns[l.targetTenant].typ}
	held, err := core.KeyTextOf(targetType, core.Key{theirs})
	if err != nil {
		err = fmt.Errorf("quarrymem: relation %q: tenant column of %s: %w", l.ref.Relation, l.target.name, err)
		return false, err
	}
	same := ours == held
	return same, nil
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
		at, err := u.def.positions(in.ref.Referenced)
		if err != nil {
			err = fmt.Errorf("quarrymem: relation %q of %s: %w", in.ref.Relation, in.owner, err)
			return err
		}
		lookup, err := u.incomingLookup(in)
		if err != nil {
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
// one of rows, rows of def's table it removed or rewrote, found by a scan
// of the owner's table as a has-many's referencing rows are
// (referencing), with the violation of in's relation.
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
	naming, err := u.referencing(ctx, def, rows, owner, rel)
	if err != nil {
		return err
	}
	if len(naming) == 0 {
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
