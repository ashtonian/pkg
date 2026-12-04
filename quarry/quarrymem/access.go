package quarrymem

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// A read reaches the rows its condition may select by one access path,
// planned once from the condition's conjuncts (accessFor): the rows of the
// whole keys it names, the entries of a unique constraint's index whose
// every column it names values of, the key ranges of a prefix of the key it
// names values of, the entries of a foreign key's index likewise, or, when
// it names none or reading them costs more than reading the table, every
// row. Each path reaches every row the condition selects and the reader
// evaluates the whole condition on each, so a path only narrows what is
// read: what the read finds is what a scan finds.

// keyRange is the rows of a table whose first width key columns hold one
// prefix. probe holds the prefix's Scalars alone, and so NULL in every later
// column, so it orders after every row of the range (compareKeys): NULL
// orders last, and no key holds one.
type keyRange struct {
	probe *record
	width int
}

// prefixRange is the range of rows whose first len(prefix) key columns
// hold prefix, each value normalized as its column's type
// (core.NormalizeKey).
func (def *tableDef) prefixRange(prefix core.Key) (keyRange, error) {
	if len(prefix) == 0 || len(prefix) > len(def.key) {
		err := fmt.Errorf("%d values for a prefix of the %d key columns", len(prefix), len(def.key))
		return keyRange{}, err
	}
	keys, err := def.scalarsAt(def.key[:len(prefix)], prefix)
	if err != nil {
		return keyRange{}, err
	}
	prefixRange := scalarRange(keys)
	return prefixRange, nil
}

// scalarRange is the range of rows whose first len(prefix) key columns
// hold prefix, the Scalars they are keyed by.
func scalarRange(prefix []core.Scalar) keyRange {
	r := keyRange{probe: &record{keys: prefix}, width: len(prefix)}
	return r
}

// eachInRange calls visit with r's rows of t, from the last in key order
// to the first, until visit returns false, and reports whether it went
// through them all. A range of the whole key is one row at most.
func (def *tableDef) eachInRange(t *tree, r keyRange, visit func(*record) bool) bool {
	if r.width == len(def.key) {
		rec, ok := t.Get(r.probe)
		eachInRange := !ok || visit(rec)
		return eachInRange
	}
	through := true
	t.Descend(r.probe, func(rec *record) bool {
		keys := compareKeys(rec.keys[:r.width], r.probe.keys)
		if keys != 0 {
			return false
		}
		through = visit(rec)
		return through
	})
	return through
}

// scalarsAt are values, one for each of the columns at positions at, in
// its order, each normalized as its column's type (core.NormalizeKey) and
// read as the Scalar the column's rows are keyed and indexed by. A value
// that is NULL, of no key type, or one its column's type cannot hold is an
// error.
func (def *tableDef) scalarsAt(at []int, values core.Key) ([]core.Scalar, error) {
	types := make([]core.TypeInfo, len(at))
	for i, p := range at {
		types[i] = def.columns[p].typ
	}
	normalized, err := core.NormalizeKey(types, values)
	if err != nil {
		return nil, err
	}
	scalars := make([]core.Scalar, len(normalized))
	for i, v := range normalized {
		c := def.columns[at[i]]
		stored, err := core.StorageValue(c.typ, v)
		if err != nil {
			err = fmt.Errorf("column %s: %w", c.name, err)
			return nil, err
		}
		scalars[i], err = keyScalar(c, stored)
		if err != nil {
			return nil, err
		}
	}
	return scalars, nil
}

// pin is what a conjunct holds columns to: one of tuples, a value per
// column in columns' order, each column compared as types types it, zero
// or absent for the column's declared type.
type pin struct {
	columns []string
	types   []core.TypeInfo
	tuples  []core.Key
}

// conjuncts are what a condition's conjuncts hold a table's rows to: a row
// the condition selects holds one tuple of each pin in the pin's columns,
// and NULL in each of nulls. The condition's other conjuncts select fewer
// rows still, and a disjunction or a negation holds no column to anything.
type conjuncts struct {
	pins  []pin
	nulls []string
}

// lookupConjuncts are cond's conjuncts: each filter.WhereEq, WhereIn,
// WhereKeyIn and WhereNull, alone or under a filter.WhereAll.
func lookupConjuncts(cond *filter.LookupCond) conjuncts {
	var c conjuncts
	c.addLookup(cond)
	return c
}

func (c *conjuncts) addLookup(cond *filter.LookupCond) {
	if cond == nil || len(cond.Or) > 0 {
		return
	}
	if len(cond.And) > 0 {
		for _, sub := range cond.And {
			c.addLookup(sub)
		}
		return
	}
	switch cond.Op {
	case filter.LookupOpEq:
		p := pin{columns: []string{cond.Column}, types: cond.Types, tuples: []core.Key{{cond.Value}}}
		c.pins = append(c.pins, p)
	case filter.LookupOpIn:
		p := pin{columns: []string{cond.Column}, types: cond.Types, tuples: make([]core.Key, len(cond.Values))}
		for i, v := range cond.Values {
			p.tuples[i] = core.Key{v}
		}
		c.pins = append(c.pins, p)
	case filter.LookupOpKeyIn:
		p := pin{columns: cond.Columns, types: cond.Types, tuples: cond.Keys}
		c.pins = append(c.pins, p)
	case filter.LookupOpNull:
		c.nulls = append(c.nulls, cond.Column)
	}
}

// filterConjuncts are the conjuncts of root, a filter on def's table: each
// `$eq`, `$in`, key set (OpKeyIn) and `$null` of a column of the table,
// alone or under `$and`, each column compared as its field's type. A
// condition on a document's path, a computed field or a relation holds no
// column to its values.
func filterConjuncts(def *tableDef, root *filter.FilterNode) conjuncts {
	var c conjuncts
	c.addFilter(def, root)
	return c
}

func (c *conjuncts) addFilter(def *tableDef, n *filter.FilterNode) {
	if n == nil {
		return
	}
	if n.Op == filter.OpAnd {
		for _, child := range n.Children {
			c.addFilter(def, child)
		}
		return
	}
	if n.Op == filter.OpKeyIn {
		p, ok := keySetPin(def, n.Keys)
		if ok {
			c.pins = append(c.pins, p)
		}
		return
	}
	column, typ, ok := columnOf(def, n.Field)
	if !ok {
		return
	}
	switch n.Op {
	case filter.OpEq:
		p := pin{columns: []string{column}, types: []core.TypeInfo{typ}, tuples: []core.Key{{n.Value}}}
		c.pins = append(c.pins, p)
	case filter.OpIn:
		values, isSet := core.AnySlice(n.Value)
		if !isSet {
			return
		}
		p := pin{columns: []string{column}, types: []core.TypeInfo{typ}, tuples: make([]core.Key, len(values))}
		for i, v := range values {
			p.tuples[i] = core.Key{v}
		}
		c.pins = append(c.pins, p)
	case filter.OpNull:
		c.nulls = append(c.nulls, column)
	}
}

// keySetPin is the pin of keys, a key set on def's table's columns.
func keySetPin(def *tableDef, keys *filter.KeySet) (pin, bool) {
	if keys == nil || keys.Table != "" && keys.Table != def.name {
		return pin{}, false
	}
	p := pin{columns: make([]string, len(keys.Fields)), types: make([]core.TypeInfo, len(keys.Fields)), tuples: keys.Keys}
	for i, f := range keys.Fields {
		column, typ, ok := columnOf(def, f)
		if !ok {
			return pin{}, false
		}
		p.columns[i], p.types[i] = column, typ
	}
	return p, true
}

// columnOf is the column of def's table f reads, and the type a filter
// compares its values as; false for a field that reads no column of the
// table as it is stored: a path, a computed field, a relation.
func columnOf(def *tableDef, f *filter.FieldSchema) (string, core.TypeInfo, bool) {
	if f == nil || f.Path != nil || f.Relation != nil {
		return "", core.TypeInfo{}, false
	}
	ref := f.ColumnRef()
	_, held := def.position(ref)
	if !held {
		return "", core.TypeInfo{}, false
	}
	typ := core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind, Elem: f.Elem, Enum: f.Enum}
	return ref.Column, typ, true
}

// access is the path a read takes to the rows a condition may select:
// the key ranges of the table's tree, in key order, or the probes of ix's
// index, each the values of its columns, distinct and in their order; or,
// for neither, every row (scan).
type access struct {
	scan   bool
	ranges []keyRange
	ix     indexDef
	index  *tree
	probes [][]core.Scalar
}

// scanAccess is the path that reads every row.
func scanAccess() access {
	scan := access{scan: true}
	return scan
}

// accessFor is the path to the rows of def's table, a table of rows rows
// as v holds it, that c's condition may select: the first of
//
//   - the whole keys c holds the key to, each one row at most;
//   - the index of a unique constraint c holds every column of, the one of
//     fewest probes, each one row at most;
//   - the ranges of the longest prefix of the key c holds;
//   - the index of a foreign key c holds every column of, the one of
//     fewest probes;
//
// whose probes, each found in O(log rows), cost less than reading the
// rows, and otherwise every row. An index v has not built yet, and one
// among the live rows alone when c does not hold the deleted column NULL,
// holds no path; nor does a value its column cannot hold, so that a
// condition such as `$eq null` is decided by the scan.
func (def *tableDef) accessFor(v view, rows int, c conjuncts) access {
	if len(c.pins) == 0 {
		scan := scanAccess()
		return scan
	}
	whole, ok := def.keyAccess(c, len(def.key), rows)
	if ok {
		return whole
	}
	unique, ok := def.indexAccess(v, c, def.uniques, rows)
	if ok {
		return unique
	}
	for width := len(def.key) - 1; width > 0; width-- {
		prefix, ok := def.keyAccess(c, width, rows)
		if ok {
			return prefix
		}
	}
	foreign, ok := def.indexAccess(v, c, def.foreignKeys, rows)
	if ok {
		return foreign
	}
	scan := scanAccess()
	return scan
}

// keyAccess is the path to the rows of the key ranges c holds the first
// width key columns to; false when c holds none.
func (def *tableDef) keyAccess(c conjuncts, width int, rows int) (access, bool) {
	at := def.key[:width]
	scalars, ok := c.scalarsAt(def, at, rows)
	if !ok {
		return access{}, false
	}
	ranges := make([]keyRange, len(scalars))
	for i, s := range scalars {
		ranges[i] = scalarRange(s)
	}
	keyAccess := access{ranges: ranges}
	return keyAccess, true
}

// indexAccess is the path to the rows of the index among indexes, held by
// v, whose columns c holds to the fewest values; false when c holds no
// index's.
func (def *tableDef) indexAccess(v view, c conjuncts, indexes []indexDef, rows int) (access, bool) {
	best := access{}
	found := false
	for _, ix := range indexes {
		live := ix.liveOn == "" || slices.Contains(c.nulls, ix.liveOn)
		if !live {
			continue
		}
		probes, ok := c.scalarsAt(def, ix.columns, rows)
		if !ok || found && len(probes) >= len(best.probes) {
			continue
		}
		index := v.builtIndex(ix.ref(def.name))
		if index == nil {
			continue
		}
		best = access{ix: ix, index: index, probes: probes}
		found = true
	}
	return best, found
}

// scalarsAt are the tuples c holds the columns at positions at to, each as
// the Scalars those columns are keyed and indexed by (tableDef.scalarsAt),
// distinct and in key order: the product of the pins that cover the
// columns, those of fewest tuples taken first, each pin's columns all
// among them and no column covered twice. ok is false when a column is
// covered by no pin, is of no declared type or is compared as a type that
// does not agree with it (typesAgree); when a value is one its column
// cannot hold; and when finding the tuples, each in O(log rows), costs
// more than reading the rows, which is decided before any tuple is built.
func (c conjuncts) scalarsAt(def *tableDef, at []int, rows int) ([][]core.Scalar, bool) {
	pins := slices.Clone(c.pins)
	slices.SortStableFunc(pins, func(a, b pin) int {
		order := len(a.tuples) - len(b.tuples)
		return order
	})
	covered := make([]bool, len(at))
	var uses []pinUse
	for _, p := range pins {
		to, ok := def.placed(p, at, covered)
		if !ok {
			continue
		}
		for _, i := range to {
			covered[i] = true
		}
		uses = append(uses, pinUse{pin: p, to: to})
	}
	if slices.Contains(covered, false) {
		return nil, false
	}
	perProbe := bits.Len(uint(rows))
	count := 1
	for _, u := range uses {
		count *= len(u.pin.tuples)
		if count == 0 {
			return nil, true
		}
		if count*perProbe >= rows {
			return nil, false
		}
	}
	tuples := []core.Key{make(core.Key, len(at))}
	for _, u := range uses {
		next := make([]core.Key, 0, len(tuples)*len(u.pin.tuples))
		for _, base := range tuples {
			for _, tuple := range u.pin.tuples {
				if len(tuple) != len(u.to) {
					return nil, false
				}
				k := slices.Clone(base)
				for j, i := range u.to {
					k[i] = tuple[j]
				}
				next = append(next, k)
			}
		}
		tuples = next
	}
	scalars := make([][]core.Scalar, len(tuples))
	for i, tuple := range tuples {
		s, err := def.scalarsAt(at, tuple)
		if err != nil {
			return nil, false
		}
		scalars[i] = s
	}
	slices.SortFunc(scalars, compareKeys)
	scalars = slices.CompactFunc(scalars, func(a, b []core.Scalar) bool {
		same := compareKeys(a, b) == 0
		return same
	})
	return scalars, true
}

// pinUse is a pin covering columns of a path: to holds, for each of its
// columns, the position among the path's columns it covers.
type pinUse struct {
	pin pin
	to  []int
}

// placed is where p's columns fall among the columns at positions at:
// false when one is not among them, is covered already or twice by p, is
// of no declared type, or p compares it as a type that does not agree
// with its own.
func (def *tableDef) placed(p pin, at []int, covered []bool) ([]int, bool) {
	to := make([]int, len(p.columns))
	for j, name := range p.columns {
		pos, held := def.index[name]
		if !held {
			return nil, false
		}
		i := slices.Index(at, pos)
		if i < 0 || covered[i] || slices.Contains(to[:j], i) {
			return nil, false
		}
		typ := def.columns[pos].typ
		if typ == (core.TypeInfo{}) {
			return nil, false
		}
		agrees := j >= len(p.types) || typesAgree(typ, p.types[j])
		if !agrees {
			return nil, false
		}
		to[j] = i
	}
	return to, true
}

// each calls visit with the rows of t, def's table, that a reaches, until
// visit returns false. An index entry naming a row t does not hold is an
// error: a table's indexes follow every write of its rows.
func (a access) each(def *tableDef, t *tree, visit func(*record) bool) error {
	switch {
	case a.scan:
		t.Scan(visit)
		return nil
	case a.index != nil:
		err := a.eachIndexed(def, t, visit)
		return err
	}
	for _, r := range a.ranges {
		through := def.eachInRange(t, r, visit)
		if !through {
			return nil
		}
	}
	return nil
}

// eachIndexed calls visit with the row of each entry of a's index its
// probes find, until visit returns false.
func (a access) eachIndexed(def *tableDef, t *tree, visit func(*record) bool) error {
	var err error
	for _, values := range a.probes {
		through := true
		a.ix.eachRow(a.index, values, func(key []core.Scalar) bool {
			rec, held := t.Get(&record{keys: key})
			if !held {
				err = fmt.Errorf("quarrymem: table %q: %s names a row the table does not hold", def.name, a.ix.describe())
				through = false
				return false
			}
			through = visit(rec)
			return through
		})
		if !through {
			return err
		}
	}
	return nil
}
