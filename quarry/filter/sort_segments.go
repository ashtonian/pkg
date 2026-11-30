package filter

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// classKind is which of a sort key's values a class holds (keyClass).
type classKind uint8

const (
	// classValues are the values an index orders as the walk does.
	classValues classKind = iota
	// classNaN is a float's or decimal's NaN, which the walk orders after
	// +Infinity.
	classNaN
	// classNull is NULL, which the walk orders greatest.
	classNull
)

// keyClass is one class of a sort key's values (Dialect.sortClasses): the
// rows where holds, which an index orders as the walk does.
type keyClass struct {
	kind  classKind
	where string
}

// maxSortSegments bounds the segments one page reads. Each reads up to a
// page of rows, so it bounds the pages of rows a page reads: two keys of
// three classes each, a nullable float and a nullable decimal, reach it.
// A sort past it reads every row its filter selects and sorts them, as on
// a dialect that reads no segments.
const maxSortSegments = 9

// sortSplit is a page read as segments, on a dialect whose indexes order a
// key's classes apart from the walk (Dialect.sortClasses): one segment per
// combination of the keys' classes, each the rows of its classes in index
// order, a page of them at most. The page is the first of the segments'
// rows in the walk's order: a sort of a few pages of rows, where one sort
// would read every row the filter selects.
type sortSplit struct {
	d     Dialect
	table string
	keys  []CursorKey
	// pk is the table's key, its columns unique together: a segment
	// selects its rows' keys.
	pk []CursorKey
	// classes are each key's classes, nil for a key one index order serves.
	classes [][]keyClass
	// segments are, per segment, each key's class index in classes, -1
	// for a key not split.
	segments [][]int
}

// splitSort is how a list of table's rows by keys reads its page on d as
// segments, the rows' table key pk, or nil when it reads none: d splits no
// key, a key is no column of table an index holds (an expression, a
// document member), or the combinations pass maxSortSegments.
func splitSort(d Dialect, table string, keys, pk []CursorKey) *sortSplit {
	if slices.ContainsFunc(pk, func(k CursorKey) bool {
		ok := !tableColumn(d, table, k)
		return ok
	}) {
		return nil
	}
	s := &sortSplit{d: d, table: table, keys: keys, pk: pk, classes: make([][]keyClass, len(keys)), segments: [][]int{nil}}
	count := 1
	for i, k := range keys {
		if !tableColumn(d, table, k) {
			return nil
		}
		classes := d.sortClasses(k, k.sql(d))
		if len(classes) == 0 {
			s.extend(-1)
			continue
		}
		count *= len(classes)
		if count > maxSortSegments {
			return nil
		}
		s.classes[i] = classes
		s.extend(len(classes))
	}
	if count == 1 {
		return nil
	}
	return s
}

// tableColumn reports whether k reads a column of table as an index holds
// it.
func tableColumn(d Dialect, table string, k CursorKey) bool {
	if k.Expr != "" || k.Path != nil || (k.Table != "" && k.Table != table) {
		return false
	}
	ok := keyValue(d, k) == k.sql(d)
	return ok
}

// extend appends a key to every segment: unsplit for n < 0, else each of
// its n classes in turn, a segment for each.
func (s *sortSplit) extend(n int) {
	if n < 0 {
		for i := range s.segments {
			s.segments[i] = append(s.segments[i], -1)
		}
		return
	}
	segments := make([][]int, 0, len(s.segments)*n)
	for _, seg := range s.segments {
		for c := range n {
			segments = append(segments, append(slices.Clone(seg), c))
		}
	}
	s.segments = segments
}

// in renders the predicate holding the page's candidate rows: the rows
// whose table key is among the first limit rows of a segment in the walk's
// order. A segment's rows are those where holds (the filter and search),
// of its classes and, after a cursor, past its boundary b; a segment none
// of whose rows follows the boundary is left out, and with every segment
// left out the predicate holds no row. A boundary value of no class of its
// key (seek) is refused.
func (s *sortSplit) in(where []string, reverse bool, b *seekBounds, limit int) (string, error) {
	d := s.d
	columns := make([]string, len(s.pk))
	for i, k := range s.pk {
		columns[i] = k.sql(d)
	}
	selected := strings.Join(columns, ", ")
	segments := make([]string, 0, len(s.segments))
	for _, seg := range s.segments {
		parts := slices.Clone(where)
		for i, c := range seg {
			if c >= 0 {
				parts = append(parts, s.classes[i][c].where)
			}
		}
		if b != nil {
			seek, follows, err := s.seek(seg, reverse, b)
			if err != nil {
				return "", err
			}
			if !follows {
				continue
			}
			if seek != "" {
				parts = append(parts, seek)
			}
		}
		segment := "SELECT " + selected + " FROM " + d.QuoteIdent(s.table) + " WHERE " + strings.Join(parts, " AND ")
		order := s.orderBy(seg, reverse)
		if order != "" {
			segment += " " + order
		}
		segments = append(segments, segment+" LIMIT "+strconv.Itoa(limit))
	}
	if len(segments) == 0 {
		return "1=0", nil
	}
	if len(s.pk) > 1 {
		selected = "(" + selected + ")"
	}
	if len(segments) == 1 {
		text := selected + " IN (" + segments[0] + ")"
		return text, nil
	}
	text := selected + " IN ((" + strings.Join(segments, ") UNION ALL (") + "))"
	return text, nil
}

// orderBy is a segment's ORDER BY: each key by its values' order, which
// the segment's classes leave an index to serve, but a key the segment
// holds one value of (NaN, NULL). It is "" when the segment holds one
// value of every key, so one row at most: a float or decimal key's NaN.
func (s *sortSplit) orderBy(seg []int, reverse bool) string {
	terms := make([]string, 0, len(s.keys))
	for i, k := range s.keys {
		if seg[i] >= 0 && s.classes[i][seg[i]].kind != classValues {
			continue
		}
		direction := " ASC"
		sortDirection := effectiveDirection(k, reverse)
		if sortDirection == SortDesc {
			direction = " DESC"
		}
		terms = append(terms, valueOrder(s.d, k)+direction)
	}
	if len(terms) == 0 {
		return ""
	}
	orderBy := "ORDER BY " + strings.Join(terms, ", ")
	return orderBy
}

// seek renders a segment's rows past the boundary b. The keys compare as
// the walk orders them, which the segment's classes make an index's order,
// up to the first key whose class in the segment is not the boundary's:
// the segment's rows hold that key's values all after the boundary's, so
// its rows whose earlier keys equal the boundary's follow it, or all
// before, so those do not. A key the segment holds one value of compares
// equal. follows is false when no row of the segment is past the
// boundary, and the predicate is "" when every row is. A boundary value of
// no class of its key, which ValidateCursor refuses, has no place in the
// walk and is refused here too.
func (s *sortSplit) seek(seg []int, reverse bool, b *seekBounds) (predicate string, follows bool, err error) {
	d := s.d
	var exprs, bounds []string
	var directions []SortDirection
	strict := true
	for i, k := range s.keys {
		direction := effectiveDirection(k, reverse)
		c := seg[i]
		if c >= 0 {
			at, classed := s.classOf(i, b.values[i])
			if !classed {
				err = core.NewError(ECodeInvalidCursor, fmt.Sprintf("invalid cursor value for field %q", k.Name),
					core.WithCause(errors.New("no class of the sort holds it")))
				return "", false, err
			}
			if at != c {
				after := c > at
				if direction == SortDesc {
					after = c < at
				}
				strict = !after
				break
			}
			if s.classes[i][c].kind != classValues {
				continue
			}
		}
		expr, bound := valueOrder(d, k), b.bounds[i]
		if codePointKey(k) {
			expr, bound = d.codePointPair(keyValue(d, k), bound)
		}
		exprs, bounds, directions = append(exprs, expr), append(bounds, bound), append(directions, direction)
	}
	if len(exprs) == 0 {
		follows = !strict
		return "", follows, nil
	}
	predicate = compareRows(exprs, bounds, directions, strict)
	return predicate, true, nil
}

// classOf is the index among key i's classes of the class holding v, the
// boundary's value of the key; classed is false when none does: a NULL of
// a key that is not nullable.
func (s *sortSplit) classOf(i int, v any) (at int, classed bool) {
	kind := classValues
	switch {
	case v == nil:
		kind = classNull
	case core.IsNaN(s.keys[i].DataType, v):
		kind = classNaN
	}
	at = slices.IndexFunc(s.classes[i], func(c keyClass) bool {
		ok := c.kind == kind
		return ok
	})
	classed = at >= 0
	return at, classed
}

// compareRows renders exprs after bounds lexicographically, each in its
// direction, or at them too unless strict: a row-value comparison when the
// directions agree, which an index on the expressions seeks, else its
// expansion.
func compareRows(exprs, bounds []string, directions []SortDirection, strict bool) string {
	op := func(direction SortDirection, strict bool) string {
		switch {
		case direction == SortAsc && strict:
			return " > "
		case direction == SortAsc:
			return " >= "
		case strict:
			return " < "
		}
		return " <= "
	}
	if !slices.ContainsFunc(directions, func(d SortDirection) bool {
		ok := d != directions[0]
		return ok
	}) {
		if len(exprs) == 1 {
			rows := exprs[0] + op(directions[0], strict) + bounds[0]
			return rows
		}
		rows := "(" + strings.Join(exprs, ", ") + ")" + op(directions[0], strict) + "(" + strings.Join(bounds, ", ") + ")"
		return rows
	}
	branches := make([]string, 0, len(exprs)+1)
	for i := range exprs {
		terms := make([]string, 0, i+1)
		for j := range i {
			terms = append(terms, exprs[j]+" = "+bounds[j])
		}
		terms = append(terms, exprs[i]+op(directions[i], true)+bounds[i])
		branches = append(branches, "("+strings.Join(terms, " AND ")+")")
	}
	if !strict {
		equal := make([]string, len(exprs))
		for i := range exprs {
			equal[i] = exprs[i] + " = " + bounds[i]
		}
		branches = append(branches, "("+strings.Join(equal, " AND ")+")")
	}
	rows := "(" + strings.Join(branches, " OR ") + ")"
	return rows
}
