package quarrymem

import (
	"fmt"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// uniqueDef is a unique constraint of a table: its name and its columns,
// by name in their declared order and by position in the table's columns.
type uniqueDef struct {
	name    string
	names   []string
	columns []int
}

// uniqueOf is u, a unique constraint a resource declares, over d's
// columns; a column d lacks is an error.
func (d *tableDef) uniqueOf(u backend.Unique) (uniqueDef, error) {
	def := uniqueDef{name: u.Name, names: slices.Clone(u.Columns), columns: make([]int, len(u.Columns))}
	for i, name := range u.Columns {
		at, ok := d.index[name]
		if !ok {
			err := fmt.Errorf("quarrymem: table %q: unique constraint %q: column %q is no column of the table", d.name, u.Name, name)
			return uniqueDef{}, err
		}
		def.columns[i] = at
	}
	return def, nil
}

// unique is d's unique constraint named name.
func (d *tableDef) unique(name string) (uniqueDef, bool) {
	at := slices.IndexFunc(d.uniques, func(u uniqueDef) bool {
		named := u.name == name
		return named
	})
	if at < 0 {
		return uniqueDef{}, false
	}
	u := d.uniques[at]
	return u, true
}

// indexRef names a unique index: the table's and its constraint's names.
type indexRef struct {
	table, constraint string
}

// A unique index is a tree of entries, one per row whose constrained
// columns are all non-NULL: a record whose keys are those columns' values,
// in the constraint's order, then the row's key, so the tree orders them
// by value and no two rows' entries are one. A probe of the values alone
// is shorter, and orders after every entry it is the prefix of
// (compareKeys): the entry before it, if any holds the values, is the one
// row that does. NULLs are distinct, as in SQL, so a row with one has no
// entry.

// entry is rec's entry in u's index, false when a constrained column of
// rec is NULL.
func (u uniqueDef) entry(def *tableDef, rec *record) (*record, bool, error) {
	keys := make([]core.Scalar, 0, len(u.columns)+len(rec.keys))
	for _, at := range u.columns {
		c := def.columns[at]
		s, present, err := core.StoredScalarOf(c.typ, rec.value(at))
		if err != nil {
			err = fmt.Errorf("unique constraint %s: column %s: %w", u.name, c.name, err)
			return nil, false, err
		}
		if !present {
			return nil, false, nil
		}
		keys = append(keys, s)
	}
	keys = append(keys, rec.keys...)
	entry := &record{keys: keys}
	return entry, true, nil
}

// holder reports whether index holds entry's values for another row than
// entry's.
func (u uniqueDef) holder(index *tree, entry *record) bool {
	values := entry.keys[:len(u.columns)]
	probe := &record{keys: values}
	held := false
	index.Descend(probe, func(found *record) bool {
		if len(found.keys) < len(values) {
			return false
		}
		for i, v := range values {
			order := core.OrderScalars(found.keys[i], v)
			if order != 0 {
				return false
			}
		}
		own := compareKeys(found.keys[len(values):], entry.keys[len(values):]) == 0
		held = !own
		return false
	})
	return held
}

// rowKey is the key of the row whose values of u's columns are values, in
// its order, found in index, u's index; false when no row holds them.
func (u uniqueDef) rowKey(index *tree, values []core.Scalar) ([]core.Scalar, bool) {
	probe := &record{keys: values}
	var key []core.Scalar
	index.Descend(probe, func(found *record) bool {
		if len(found.keys) <= len(values) {
			return false
		}
		for i, v := range values {
			order := core.OrderScalars(found.keys[i], v)
			if order != 0 {
				return false
			}
		}
		key = found.keys[len(values):]
		return false
	})
	held := key != nil
	return key, held
}

// violation is the *core.ConstraintError of a write to def's table that
// u holds the values of already, by the write's row index, -1 when it
// has none.
func (u uniqueDef) violation(def *tableDef, index int) error {
	err := &core.ConstraintError{Table: def.name, Kind: core.ConstraintUnique, Constraint: u.name, Columns: slices.Clone(u.names), Index: index}
	return err
}

// keyViolation is the *core.ConstraintError of an insert into def's table
// of a key a row holds already, by the insert's row index.
func (def *tableDef) keyViolation(index int) error {
	err := &core.ConstraintError{Table: def.name, Kind: core.ConstraintUnique, Key: true, Columns: def.keyNames(), Index: index}
	return err
}

// uniqueIndex is u's index of def's table for the write to change: a copy
// of the snapshot's, made the first time the write changes it, as a
// table's is (mutable). A table holds an index from the first write that
// needs it on: one declared after rows were written is built from the
// rows the write sees, in O(n log n) once, and refused, failing that
// write, when two of them hold its values already.
func (w *write) uniqueIndex(def *tableDef, u uniqueDef) (*tree, error) {
	ref := indexRef{table: def.name, constraint: u.name}
	t, ok := w.copiedIndexes[ref]
	if ok {
		return t, nil
	}
	base, ok := w.base.indexes[ref]
	if ok {
		t = base.Copy()
		w.copiedIndexes[ref] = t
		return t, nil
	}
	t, err := u.build(def, w.rows(def.name))
	if err != nil {
		return nil, err
	}
	w.copiedIndexes[ref] = t
	return t, nil
}

// build is u's index of rows, def's table's; the *core.ConstraintError of
// u when two of them hold its values.
func (u uniqueDef) build(def *tableDef, rows *tree) (*tree, error) {
	t := newTree()
	if rows == nil {
		return t, nil
	}
	var err error
	rows.Scan(func(rec *record) bool {
		entry, indexed, entryErr := u.entry(def, rec)
		if entryErr != nil {
			err = entryErr
			return false
		}
		if !indexed {
			return true
		}
		if u.holder(t, entry) {
			err = u.violation(def, -1)
			return false
		}
		t.Set(entry)
		return true
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

// unindex removes rows, rows of def's table the write replaces or
// deletes, from every unique index of the table.
func (w *write) unindex(def *tableDef, rows []*record) error {
	for _, u := range def.uniques {
		t, err := w.uniqueIndex(def, u)
		if err != nil {
			return err
		}
		for _, rec := range rows {
			var entry *record
			var indexed bool
			entry, indexed, err = u.entry(def, rec)
			if err != nil {
				return err
			}
			if indexed {
				t.Delete(entry)
			}
		}
	}
	return nil
}

// index adds rec, a row of def's table the write writes, to every unique
// index of the table, or refuses it with the *core.ConstraintError of the
// first constraint another row holds its values of, as the write's row
// index (-1 for none). A row it replaces is unindexed first (unindex).
func (w *write) index(def *tableDef, rec *record, index int) error {
	for _, u := range def.uniques {
		t, err := w.uniqueIndex(def, u)
		if err != nil {
			return err
		}
		entry, indexed, err := u.entry(def, rec)
		if err != nil {
			return err
		}
		if !indexed {
			continue
		}
		if u.holder(t, entry) {
			err = u.violation(def, index)
			return err
		}
		t.Set(entry)
	}
	return nil
}

// replace writes rec over the row of its key in t, def's table, keeping
// the table's unique indexes: the row it replaces leaves them, and rec
// joins them or is refused (index). A new row past the store's limit is
// ErrRowLimit (put).
func (w *write) replace(def *tableDef, t *tree, rec *record, index int) error {
	old, replaced := t.Get(rec)
	if replaced {
		err := w.unindex(def, []*record{old})
		if err != nil {
			return err
		}
	}
	err := w.index(def, rec, index)
	if err != nil {
		return err
	}
	err = w.put(def, t, rec)
	return err
}

// removeAll deletes recs, rows def's table holds, from it and from its
// unique indexes.
func (w *write) removeAll(def *tableDef, recs []*record) error {
	if len(recs) == 0 {
		return nil
	}
	t := w.mutable(def)
	for _, rec := range recs {
		_, err := w.remove(def, t, rec)
		if err != nil {
			return err
		}
	}
	return nil
}

// remove deletes the row of probe's key from t, def's table, and from the
// table's unique indexes, and is the row it deleted; nil when none holds
// the key.
func (w *write) remove(def *tableDef, t *tree, probe *record) (*record, error) {
	old, held := t.Get(probe)
	if !held {
		return nil, nil
	}
	err := w.unindex(def, []*record{old})
	if err != nil {
		return nil, err
	}
	t.Delete(probe)
	return old, nil
}
