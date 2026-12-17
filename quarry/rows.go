package quarry

import (
	"reflect"

	"github.com/ashtonian/pkg/quarry/filter"
)

// rowSlice is a result's rows: a []T of the resource's row type T, held as
// a reflect.Value. The code that scans, keys, splits and gathers a
// resource's rows works on it, so it compiles once for every row type
// rather than once for each (resourceAPI): only Resource's typed methods
// convert it (typedRows, rowsOf). The zero rowSlice is a nil []T; push
// makes it a slice of the first row's type.
type rowSlice struct {
	// v is a settable []T, so the slice grows in place; its elements, as
	// every slice's, are addressable.
	v reflect.Value
	// rules are the rules the rows were scanned by; nil for rows no scan
	// made, or made of several.
	rules *rowRules
}

// newRowSlice is make([]T, length, capacity) for of, []T: never nil.
func newRowSlice(of reflect.Type, length, capacity int) rowSlice {
	v := reflect.New(of).Elem()
	size := max(length, capacity)
	// Grow allocates the array into v's own header, where MakeSlice would
	// allocate another header for Set to copy from; but Grow(0) leaves v
	// nil.
	if size == 0 {
		empty := reflect.MakeSlice(of, 0, 0)
		v.Set(empty)
	}
	v.Grow(size)
	v.SetLen(length)
	rows := rowSlice{v: v}
	return rows
}

// rowsOf is items as a rowSlice, sharing their array.
func rowsOf[T any](items []T) rowSlice {
	v := reflect.ValueOf(&items).Elem()
	rows := rowSlice{v: v}
	return rows
}

// typedRows is rows as the []T it holds, sharing its array; nil for the
// zero rowSlice. It reads the slice through its address: Interface of the
// addressable slice itself would copy the slice's header to the heap.
func typedRows[T any](rows rowSlice) []T {
	if !rows.v.IsValid() {
		return nil
	}
	items := *rows.v.Addr().Interface().(*[]T)
	return items
}

func (s rowSlice) len() int {
	if !s.v.IsValid() {
		return 0
	}
	n := s.v.Len()
	return n
}

// at is row i, addressable: setting it sets the slice's element.
func (s rowSlice) at(i int) reflect.Value {
	row := s.v.Index(i)
	return row
}

// extend lengthens s, made by newRowSlice and never shortened, to a larger
// capacity, as append grows a slice: the rows it adds are zero, as a new
// array's are.
func (s *rowSlice) extend() {
	s.v.Grow(max(s.v.Cap(), 1))
	s.v.SetLen(s.v.Cap())
}

// truncate shortens s to its first n rows.
func (s *rowSlice) truncate(n int) {
	if s.v.IsValid() {
		s.v.SetLen(n)
	}
}

// push appends a copy of row to s.
func (s *rowSlice) push(row reflect.Value) {
	if !s.v.IsValid() {
		*s = newRowSlice(reflect.SliceOf(row.Type()), 0, 1)
	}
	n := s.v.Len()
	s.v.Grow(1)
	s.v.SetLen(n + 1)
	s.v.Index(n).Set(row)
}

// retain keeps, in order and in place, the rows of s keep reports true
// for; s keeps its array, so it stays a slice when keep refuses every row.
func (s *rowSlice) retain(keep func(row reflect.Value) (bool, error)) error {
	kept := 0
	for i := range s.len() {
		row := s.at(i)
		ok, err := keep(row)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if kept != i {
			s.at(kept).Set(row)
		}
		kept++
	}
	if s.v.IsValid() {
		s.v.SetLen(kept)
	}
	return nil
}

// pushAll appends a copy of each of rows to s.
func (s *rowSlice) pushAll(rows rowSlice) {
	for i := range rows.len() {
		s.push(rows.at(i))
	}
}

// rowsPage is a page as the core builds it (resourceCore.page): rows are
// the page's rows in presentation order, and Page holds its every other
// member; its Items are nil.
type rowsPage struct {
	rows rowSlice
	*filter.Page[int]
}

// gather is a new slice of s's rows at positions, in their order.
func (s rowSlice) gather(positions []int) rowSlice {
	gathered := newRowSlice(s.v.Type(), 0, len(positions))
	for _, at := range positions {
		gathered.push(s.at(at))
	}
	return gathered
}

// indices are 0 through n-1, the indices of n rows in order.
func indices(n int) []int {
	all := make([]int, n)
	for i := range all {
		all[i] = i
	}
	return all
}

// pageItems are p's rows as the []T its typed entry point returns, sharing
// their array: never nil, as filter.NewPage never leaves a page's items.
func pageItems[T any](p rowsPage) []T {
	items := typedRows[T](p.rows)
	if items == nil {
		items = []T{}
	}
	return items
}

// typedPage is p as the page of T its typed entry point returns.
func typedPage[T any](p rowsPage) *filter.Page[T] {
	items := pageItems[T](p)
	page := withItems(p.Page, items)
	return page
}

// withItems is page holding items in place of its own, with its every
// other member.
func withItems[I, J any](page *filter.Page[I], items []J) *filter.Page[J] {
	out := &filter.Page[J]{
		Items:     items,
		PageInfo:  page.PageInfo,
		Relations: page.Relations,
		Truncated: page.Truncated,
		Expanded:  page.Expanded,
		Facets:    page.Facets,
	}
	return out
}

// partialRowOf wraps row, a T, as the *Partial[T] an expansion reads
// under mask (declaration.partialRow).
func partialRowOf[T any](row reflect.Value, mask *fieldMask) any {
	p := &Partial[T]{mask: mask}
	reflect.ValueOf(&p.Item).Elem().Set(row)
	return p
}

// concatRows is a's rows followed by b's, in a new slice.
func concatRows(a, b rowSlice) rowSlice {
	var all rowSlice
	all.pushAll(a)
	all.pushAll(b)
	return all
}
