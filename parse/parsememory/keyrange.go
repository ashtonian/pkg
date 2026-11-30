package parsememory

import (
	"fmt"
	"math/bits"
	"slices"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
)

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
	normalized, err := core.NormalizeKey(def.keyTypes()[:len(prefix)], prefix)
	if err != nil {
		return keyRange{}, err
	}
	keys, err := def.normalizedKey(normalized)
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

// lookupRows calls visit with the rows of t that cond may select, until
// visit returns false: the rows of cond's key ranges (lookupRanges), each
// range found in O(log n), when reading them costs less than a scan, and
// otherwise every row. The caller evaluates cond on each.
func (def *tableDef) lookupRows(t *tree, cond *filter.LookupCond, visit func(*record) bool) {
	ranges, ok := def.lookupRanges(cond, t.Len())
	if !ok {
		t.Scan(visit)
		return
	}
	for _, r := range ranges {
		if !def.eachInRange(t, r, visit) {
			return
		}
	}
}

// lookupRanges are the key ranges that hold every row cond can select, one
// per distinct value in key order, when cond holds the table's first key
// columns to a set of values (keyPrefixes) and finding the ranges, each in
// O(log rows), costs less than reading the table's rows. ok is false
// otherwise, and when a value is none its key columns hold: a scan then
// leaves the decision to the condition itself.
func (def *tableDef) lookupRanges(cond *filter.LookupCond, rows int) ([]keyRange, bool) {
	prefixes, ok := def.keyPrefixes(cond, rows)
	if !ok {
		return nil, false
	}
	ranges := make([]keyRange, 0, len(prefixes))
	for _, prefix := range prefixes {
		r, err := def.prefixRange(prefix)
		if err != nil {
			return nil, false
		}
		ranges = append(ranges, r)
	}
	if len(ranges) == 0 {
		return ranges, true
	}
	cmp := func(a, b keyRange) int {
		cmp := compareKeys(a.probe.keys, b.probe.keys)
		return cmp
	}
	slices.SortFunc(ranges, cmp)
	ranges = slices.CompactFunc(ranges, func(a, b keyRange) bool {
		eq := cmp(a, b) == 0
		return eq
	})
	return ranges, true
}

// keyPrefixes are the prefixes of def's key cond holds its rows to: the
// values of a filter.WhereEq, WhereIn or WhereKeyIn on the first key
// columns, in key order, alone or a conjunct of a filter.WhereAll, each
// column of a declared type the condition compares it as: its own type
// (LookupCond.Types), when it agrees, or none, which compiles as the
// declared type (filter.CompileLookup). A comparison so typed holds a row
// exactly when the table's key order (core.CompareCanonical) holds the
// row's key equal to a value. ok is false for a column of no declared
// type, for one compared as another type, and for a condition that pins
// no key prefix. ok is false too for a condition of so many values
// that finding each one's range in a table of rows rows costs more than
// reading the rows, before any prefix is built.
func (def *tableDef) keyPrefixes(cond *filter.LookupCond, rows int) ([]core.Key, bool) {
	if cond == nil || len(cond.Or) > 0 {
		return nil, false
	}
	if len(cond.And) > 0 {
		for _, c := range cond.And {
			prefixes, ok := def.keyPrefixes(c, rows)
			if ok {
				return prefixes, true
			}
		}
		return nil, false
	}
	var columns []string
	var count int
	switch cond.Op {
	case filter.LookupOpEq:
		columns, count = []string{cond.Column}, 1
	case filter.LookupOpIn:
		columns, count = []string{cond.Column}, len(cond.Values)
	case filter.LookupOpKeyIn:
		columns, count = cond.Columns, len(cond.Keys)
	default:
		return nil, false
	}
	n := bits.Len(uint(rows))
	if count*n >= rows {
		return nil, false
	}
	if len(columns) == 0 || len(columns) > len(def.key) {
		return nil, false
	}
	for i, name := range columns {
		c := def.columns[def.key[i]]
		if c.name != name || c.typ == (core.TypeInfo{}) {
			return nil, false
		}
		if i < len(cond.Types) && !typesAgree(c.typ, cond.Types[i]) {
			return nil, false
		}
	}
	var prefixes []core.Key
	switch cond.Op {
	case filter.LookupOpEq:
		prefixes = []core.Key{{cond.Value}}
	case filter.LookupOpIn:
		prefixes = make([]core.Key, len(cond.Values))
		for i, v := range cond.Values {
			prefixes[i] = core.Key{v}
		}
	case filter.LookupOpKeyIn:
		prefixes = cond.Keys
	}
	return prefixes, true
}
