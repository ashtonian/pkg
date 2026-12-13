package quarrymem

import (
	"fmt"
	"slices"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// indexDef is an index a table keeps: of a unique constraint its
// resources declare (quarry.Unique, quarry.LiveUnique), or of a foreign
// key's columns, by which a delete finds the rows that name a row it
// removes (tableDef.foreignKeys). names are its columns by name, columns
// their positions in the table's columns, both in the index's order.
type indexDef struct {
	// name is a unique constraint's name, empty for a foreign key's index.
	name    string
	names   []string
	columns []int
	unique  bool
	// liveOn names the deleted column of a constraint among the live rows
	// alone, as the SQL providers' partial index on it being NULL holds
	// it, and liveAt is its position; liveOn is empty for an index over
	// every row.
	liveOn string
	liveAt int
}

// uniqueOf is u, a unique constraint a resource declares, over d's
// columns; a column d lacks is an error.
func (d *tableDef) uniqueOf(u backend.Unique) (indexDef, error) {
	at, missing := d.positionsOf(u.Columns)
	if missing != "" {
		err := fmt.Errorf("quarrymem: table %q: unique constraint %q: column %q is no column of the table", d.name, u.Name, missing)
		return indexDef{}, err
	}
	def := indexDef{name: u.Name, names: slices.Clone(u.Columns), columns: at, unique: true}
	if u.LiveOn == "" {
		return def, nil
	}
	liveAt, held := d.index[u.LiveOn]
	if !held {
		err := fmt.Errorf("quarrymem: table %q: unique constraint %q: deleted column %q is no column of the table", d.name, u.Name, u.LiveOn)
		return indexDef{}, err
	}
	def.liveOn, def.liveAt = u.LiveOn, liveAt
	return def, nil
}

// foreignKeyOf is the index of a foreign key over d's columns names,
// false when d lacks one of them: a later declaration may add it.
func (d *tableDef) foreignKeyOf(names []string) (indexDef, bool) {
	at, missing := d.positionsOf(names)
	if missing != "" {
		return indexDef{}, false
	}
	def := indexDef{names: slices.Clone(names), columns: at}
	return def, true
}

// positionsOf are the positions of names in d's columns, and the first
// name d lacks, empty when it holds them all.
func (d *tableDef) positionsOf(names []string) ([]int, string) {
	at := make([]int, len(names))
	for i, name := range names {
		pos, ok := d.index[name]
		if !ok {
			return nil, name
		}
		at[i] = pos
	}
	return at, ""
}

// unique is d's unique constraint named name.
func (d *tableDef) unique(name string) (indexDef, bool) {
	at := slices.IndexFunc(d.uniques, func(u indexDef) bool {
		named := u.name == name
		return named
	})
	if at < 0 {
		return indexDef{}, false
	}
	u := d.uniques[at]
	return u, true
}

// foreignKey is d's index of the foreign key over columns, in any order.
func (d *tableDef) foreignKey(columns []string) (indexDef, bool) {
	at := slices.IndexFunc(d.foreignKeys, func(ix indexDef) bool {
		same := backend.SameColumns(ix.names, columns)
		return same
	})
	if at < 0 {
		return indexDef{}, false
	}
	ix := d.foreignKeys[at]
	return ix, true
}

// indexRef names an index of a table: a unique constraint's by its name,
// a foreign key's by its columns, so neither can be taken for the other.
type indexRef struct {
	table, constraint, foreignKey string
}

// ref is ix's name among table's indexes.
func (ix indexDef) ref(table string) indexRef {
	if ix.unique {
		named := indexRef{table: table, constraint: ix.name}
		return named
	}
	columns := indexRef{table: table, foreignKey: strings.Join(ix.names, "\x00")}
	return columns
}

// rows are the rows ix holds over, as an error names them.
func (ix indexDef) rows() string {
	if ix.liveOn == "" {
		return "over every row"
	}
	rows := "among the rows " + ix.liveOn + " is NULL in alone"
	return rows
}

// describe names ix in an error.
func (ix indexDef) describe() string {
	if ix.unique {
		described := "unique constraint " + ix.name
		return described
	}
	described := "index of (" + strings.Join(ix.names, ", ") + ")"
	return described
}

// An index is a tree of entries, one per row whose indexed columns are all
// non-NULL: a record whose keys are those columns' values, in the index's
// order, then the row's key, so the tree orders them by value and no two
// rows' entries are one. A probe of the values alone is shorter, and
// orders after every entry it is the prefix of (compareKeys): the entries
// before it that hold the values are the rows that do, the one row a
// unique index allows. NULLs are distinct, as in SQL, so a row with one
// has no entry, and a foreign key holding one names no row. A constraint
// among the live rows alone has no entry of a deleted row, as its partial
// index has none: a write that deletes a row frees its values, and one
// that restores it takes them back, or conflicts.

// entry is rec's entry in ix, false when an indexed column of rec is NULL
// or ix holds among the live rows alone and rec is deleted.
func (ix indexDef) entry(def *tableDef, rec *record) (*record, bool, error) {
	deleted := ix.liveOn != "" && !isNull(rec.value(ix.liveAt))
	if deleted {
		return nil, false, nil
	}
	keys := make([]core.Scalar, 0, len(ix.columns)+len(rec.keys))
	for _, at := range ix.columns {
		c := def.columns[at]
		s, present, err := core.StoredScalarOf(c.typ, rec.value(at))
		if err != nil {
			err = fmt.Errorf("%s: column %s: %w", ix.describe(), c.name, err)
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

// scalarsOf are values, one for each of ix's columns in its order, as
// def's columns hold them and the index orders them; false when one is
// NULL or its column cannot hold it, so that no row holds them.
func (ix indexDef) scalarsOf(def *tableDef, values core.Key) ([]core.Scalar, bool) {
	scalars := make([]core.Scalar, len(ix.columns))
	for i, at := range ix.columns {
		if isNull(values[i]) {
			return nil, false
		}
		c := def.columns[at]
		stored, err := core.StorageValue(c.typ, values[i])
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

// holder reports whether index, a unique one, holds entry's values for
// another row than entry's.
func (ix indexDef) holder(index *tree, entry *record) bool {
	values := entry.keys[:len(ix.columns)]
	held := false
	ix.eachRow(index, values, func(key []core.Scalar) bool {
		held = compareKeys(key, entry.keys[len(values):]) != 0
		return false
	})
	return held
}

// rowKey is the key of a row whose values of ix's columns are values, in
// its order, found in index, ix's index; false when no row holds them.
func (ix indexDef) rowKey(index *tree, values []core.Scalar) ([]core.Scalar, bool) {
	var key []core.Scalar
	ix.eachRow(index, values, func(found []core.Scalar) bool {
		key = found
		return false
	})
	held := key != nil
	return key, held
}

// eachRow calls fn with the key of each row whose values of ix's columns
// are values, in its order, found in index, ix's index, in descending key
// order, until fn returns false: O(log n), then O(1) a row.
func (ix indexDef) eachRow(index *tree, values []core.Scalar, fn func(key []core.Scalar) bool) {
	probe := &record{keys: values}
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
		more := fn(found.keys[len(values):])
		return more
	})
}

// violation is the *core.ConstraintError of a write to def's table whose
// values ix, a unique constraint, holds for another row already, by the
// write's row index, -1 when it has none.
func (ix indexDef) violation(def *tableDef, index int) error {
	err := &core.ConstraintError{Table: def.name, Kind: core.ConstraintUnique, Constraint: ix.name, Columns: slices.Clone(ix.names), Index: index}
	return err
}

// keyViolation is the *core.ConstraintError of an insert into def's table
// of a key a row holds already, by the insert's row index.
func (def *tableDef) keyViolation(index int) error {
	err := &core.ConstraintError{Table: def.name, Kind: core.ConstraintUnique, Key: true, Columns: def.keyNames(), Index: index}
	return err
}

// indexTree is ix's index of def's table for the write to change: a copy
// of the snapshot's, made the first time the write changes it, as a
// table's is (mutable). A table holds an index from the first write that
// needs it on: one declared after rows were written is built from the
// rows the write sees, in O(n log n) once, and a unique one refused,
// failing that write, when two of them hold its values already.
func (w *write) indexTree(def *tableDef, ix indexDef) (*tree, error) {
	ref := ix.ref(def.name)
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
	t, err := ix.build(def, w.rows(def.name))
	if err != nil {
		return nil, err
	}
	w.copiedIndexes[ref] = t
	return t, nil
}

// build is ix's index of rows, def's table's; the *core.ConstraintError of
// ix, a unique one, when two of them hold its values.
func (ix indexDef) build(def *tableDef, rows *tree) (*tree, error) {
	t := newTree()
	if rows == nil {
		return t, nil
	}
	var err error
	rows.Scan(func(rec *record) bool {
		entry, indexed, entryErr := ix.entry(def, rec)
		if entryErr != nil {
			err = entryErr
			return false
		}
		if !indexed {
			return true
		}
		if ix.unique && ix.holder(t, entry) {
			err = ix.violation(def, -1)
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
// deletes, from every index of the table.
func (w *write) unindex(def *tableDef, rows []*record) error {
	for _, indexes := range [...][]indexDef{def.uniques, def.foreignKeys} {
		for _, ix := range indexes {
			t, err := w.indexTree(def, ix)
			if err != nil {
				return err
			}
			for _, rec := range rows {
				var entry *record
				var indexed bool
				entry, indexed, err = ix.entry(def, rec)
				if err != nil {
					return err
				}
				if indexed {
					t.Delete(entry)
				}
			}
		}
	}
	return nil
}

// index adds rec, a row of def's table the write writes, to every index
// of the table, or refuses it with the *core.ConstraintError of the first
// unique constraint another row holds its values of, as the write's row
// index (-1 for none). A row it replaces is unindexed first (unindex).
func (w *write) index(def *tableDef, rec *record, index int) error {
	for _, indexes := range [...][]indexDef{def.uniques, def.foreignKeys} {
		for _, ix := range indexes {
			t, err := w.indexTree(def, ix)
			if err != nil {
				return err
			}
			entry, indexed, err := ix.entry(def, rec)
			if err != nil {
				return err
			}
			if !indexed {
				continue
			}
			if ix.unique && ix.holder(t, entry) {
				err = ix.violation(def, index)
				return err
			}
			t.Set(entry)
		}
	}
	return nil
}

// conflicts reports whether t, def's table as the write holds it, holds
// rec's values of columns, its key's or a unique constraint's: whether an
// insert that skips conflicts on them (backend.InsertRequest.SkipConflicts)
// skips rec. A row holding NULL in one of a unique constraint's columns
// conflicts with none, as NULLs are distinct. Columns neither the key nor
// a unique constraint holds are an error, as the SQL providers' ON
// CONFLICT finds no constraint.
func (w *write) conflicts(def *tableDef, t *tree, rec *record, columns []string) (bool, error) {
	key := make([]string, len(def.key))
	for i, at := range def.key {
		key[i] = def.columns[at].name
	}
	if backend.SameColumns(columns, key) {
		_, held := t.Get(rec)
		return held, nil
	}
	at := slices.IndexFunc(def.uniques, func(ix indexDef) bool {
		same := backend.SameColumns(columns, ix.names)
		return same
	})
	if at < 0 {
		err := fmt.Errorf("quarrymem: table %q: an insert skips conflicts on %s, which neither the key nor a unique constraint holds", def.name, strings.Join(columns, ", "))
		return false, err
	}
	ix := def.uniques[at]
	entry, indexed, err := ix.entry(def, rec)
	if err != nil || !indexed {
		return false, err
	}
	index, err := w.indexTree(def, ix)
	if err != nil {
		return false, err
	}
	// Any row holding the values conflicts, rec's own key's included, as
	// the database's arbiter index finds it before the key's: holder
	// passes over a row of rec's key, which an update of it may hold.
	_, held := ix.rowKey(index, entry.keys[:len(ix.columns)])
	return held, nil
}

// replace writes rec over the row of its key in t, def's table, keeping
// the table's indexes: the row it replaces leaves them, and rec joins them
// or is refused (index). A new row past the store's limit is ErrRowLimit
// (put).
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
// indexes.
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
// table's indexes, and is the row it deleted; nil when none holds the
// key.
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
