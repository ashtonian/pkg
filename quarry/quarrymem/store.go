package quarrymem

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"

	"github.com/tidwall/btree"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
)

// ErrRowLimit is a write that would leave a table holding more rows than
// Config.MaxRows. It ends the transaction it happens in: nothing that
// transaction wrote is kept.
var ErrRowLimit = errors.New("quarrymem: row limit")

// ErrClosed is an operation on a database after Close.
var ErrClosed = errors.New("quarrymem: database closed")

// record is one row: a value per column of its table's definition, by
// position, each in its storage form, a JSON column's held with its reading
// (holding). A position past the end is NULL: the column was declared after
// the row was written. keys are its key columns' values as the Scalars the
// table's tree orders them by, in key order (tableDef.keyOf), read once as
// the row is written, so comparing two keys reads no value; a probe holds
// keys alone.
type record struct {
	values []any
	keys   []core.Scalar
}

// value is the row's value of the column at position i, in its storage
// form: what a scan hands a sink, a patch edits and a lookup compares.
func (r *record) value(i int) any {
	if i >= len(r.values) {
		return nil
	}
	d, read := r.values[i].(*document)
	if read {
		return d.stored
	}
	v := r.values[i]
	return v
}

// read is the row's value of the column at position i as a filter, a sort
// key or a facet reads it: a JSON or array column's reading, otherwise its
// storage form.
func (r *record) read(i int) any {
	if i >= len(r.values) {
		return nil
	}
	d, read := r.values[i].(*document)
	if read {
		doc := &d.doc
		return doc
	}
	v := r.values[i]
	return v
}

// document is a document's, a geo shape's or an array's JSON text as a
// record holds it (core.StorageValue), read once as the row is written
// (filter.Document; an array's elements as its column reads them,
// filter.DecodeArray), so a filter, sort key or facet reads every row's
// without decoding it. The Document shares the text where it can and holds
// no pointer the collector scans but its own two; every reader shares it
// and none changes it. A patch edits its own decoding of the text.
type document struct {
	stored any
	doc    filter.Document
}

// holding is v, a stored value of a column of type t, as a record holds
// it: a JSON or array column's text with its reading (document), any other
// value as it is. Text that does not read so is held as it is, and every
// read of it fails as it fails to; so is an array of an element type of no
// order, which only a schema built by hand declares, read from its text on
// every read.
func holding(t core.TypeInfo, v any) any {
	switch t.Type {
	case core.FieldTypeJSON, core.FieldTypeObject, core.FieldTypeGeo:
		var doc filter.Document
		var err error
		switch s := v.(type) {
		case string:
			doc, err = filter.DecodeDocumentString(s)
		case []byte:
			doc, err = filter.DecodeDocument(s)
		default:
			return v
		}
		if err != nil {
			return v
		}
		d := &document{stored: v, doc: doc}
		return d
	case core.FieldTypeArray:
		var text string
		switch s := v.(type) {
		case string:
			text = s
		case []byte:
			text = string(s)
		default:
			return v
		}
		doc, err := filter.DecodeArray(&filter.FieldSchema{DataType: t.Type, Elem: t.Elem, NumberKind: t.NumberKind}, text)
		if err != nil {
			return v
		}
		d := &document{stored: v, doc: doc}
		return d
	}
	return v
}

// tree is one table's rows, ordered by key.
type tree = btree.BTreeG[*record]

// newTree is an empty table, ordered by its rows' keys (compareKeys). The
// key is fixed by the table's first declaration, so every later definition
// orders alike.
func newTree() *tree {
	less := func(a, b *record) bool {
		less := compareKeys(a.keys, b.keys) < 0
		return less
	}
	bTreeGOptions := btree.NewBTreeGOptions(less, btree.Options{NoLocks: true})
	return bTreeGOptions
}

// compareKeys orders two keys of a table's rows (record.keys) column by
// column, each in its type's order, core.CompareCanonical's, which
// core.OrderScalars gives the Scalars a column's values read as: a total
// order, so no two rows a column of no declared type keys by a number and
// a text order as one. A probe of the first columns of a key holds NULL
// in every later column, which orders after every value.
func compareKeys(a, b []core.Scalar) int {
	for i := range min(len(a), len(b)) {
		c := core.OrderScalars(a[i], b[i])
		if c != 0 {
			return c
		}
	}
	keys := cmp.Compare(len(b), len(a))
	return keys
}

// snapshot is one published state of the database: every table's rows as
// one commit left them, and the unique indexes the writes so far built of
// them (indexTree). Nothing writes a published snapshot or its trees.
// A table with no tree holds no row.
type snapshot struct {
	tables  map[string]*tree
	indexes map[indexRef]*tree
}

// emptySnapshot is the snapshot of a database with no rows.
func emptySnapshot() *snapshot {
	empty := &snapshot{tables: map[string]*tree{}, indexes: map[indexRef]*tree{}}
	return empty
}

func (s *snapshot) rows(table string) *tree {
	bTreeG := s.tables[table]
	return bTreeG
}

func (s *snapshot) builtIndex(ref indexRef) *tree {
	t := s.indexes[ref]
	return t
}

// view is what a read reads rows from: a published snapshot, or a write in
// progress, whose reads see its own writes. builtIndex is the index ref
// names of the rows the view holds, nil until a write builds it (indexTree):
// every write of a table's rows changes each of its indexes with them, so
// an index a view holds names exactly the rows the view holds.
type view interface {
	rows(table string) *tree
	builtIndex(ref indexRef) *tree
}

// store holds the rows: the published snapshot, which every read loads
// once, and the one writer at a time, which copies the trees it changes
// and publishes them together on commit.
type store struct {
	head   atomic.Pointer[snapshot]
	writer chan struct{}
	// publish orders publishing a commit with closing the database.
	publish sync.Mutex
	closed  bool
	maxRows int
}

func newStore(maxRows int) *store {
	s := &store{writer: make(chan struct{}, 1), maxRows: maxRows}
	s.head.Store(emptySnapshot())
	return s
}

// read is the published snapshot: a list reads its page, count, facets and
// includes from one.
func (s *store) read() *snapshot {
	head := s.head.Load()
	return head
}

// begin takes the writer, waiting under ctx for the write that holds it,
// and starts a write on the published snapshot. A ctx already done takes
// nothing, whether or not the writer is free. The write holds the writer
// until it commits or aborts, whatever happens to ctx after.
func (s *store) begin(ctx context.Context) (*write, error) {
	err := ctx.Err()
	if err != nil {
		err = fmt.Errorf("quarrymem: waiting for the writer: %w", context.Cause(ctx))
		return nil, err
	}
	select {
	case s.writer <- struct{}{}:
	case <-ctx.Done():
		err = fmt.Errorf("quarrymem: waiting for the writer: %w", context.Cause(ctx))
		return nil, err
	}
	w := &write{store: s, base: s.read(), copied: map[string]*tree{}, copiedIndexes: map[indexRef]*tree{}}
	return w, nil
}

// close publishes an empty snapshot, so the rows are freed, and refuses
// every later commit.
func (s *store) close() {
	s.publish.Lock()
	defer s.publish.Unlock()
	s.closed = true
	s.head.Store(emptySnapshot())
}

// write is the one write in progress: the snapshot it began on, and the
// tables and unique indexes it has copied to change. Its reads see its own
// writes.
type write struct {
	store         *store
	base          *snapshot
	copied        map[string]*tree
	copiedIndexes map[indexRef]*tree
	done          bool
}

func (w *write) rows(table string) *tree {
	t, ok := w.copied[table]
	if ok {
		return t
	}
	bTreeG := w.base.tables[table]
	return bTreeG
}

func (w *write) builtIndex(ref indexRef) *tree {
	t, ok := w.copiedIndexes[ref]
	if ok {
		return t
	}
	base := w.base.indexes[ref]
	return base
}

// mutable is def's table for the write to change: a copy of the
// snapshot's, made the first time the write changes it. Copy is O(1): the
// copy shares the snapshot's nodes and copies each as the write changes
// it, so the snapshot's readers never see the write.
func (w *write) mutable(def *tableDef) *tree {
	t, ok := w.copied[def.name]
	if ok {
		return t
	}
	base, ok := w.base.tables[def.name]
	if ok {
		t = base.Copy()
	} else {
		t = newTree()
	}
	w.copied[def.name] = t
	return t
}

// put stores rec in t, def's table, replacing the row of its key. A new row
// past the store's limit is ErrRowLimit.
func (w *write) put(def *tableDef, t *tree, rec *record) error {
	_, replaced := t.Set(rec)
	matched := !replaced && t.Len() > w.store.maxRows
	if matched {
		err := fmt.Errorf("quarrymem: table %q: more than %d rows: %w", def.name, w.store.maxRows, ErrRowLimit)
		return err
	}
	return nil
}

// savepoint is the write's tables and unique indexes as they stand, for
// restore to return to: an O(1) copy of each the write has changed.
type savepoint struct {
	tables  map[string]*tree
	indexes map[indexRef]*tree
}

func (w *write) savepoint() savepoint {
	saved := savepoint{tables: make(map[string]*tree, len(w.copied)), indexes: make(map[indexRef]*tree, len(w.copiedIndexes))}
	for name, t := range w.copied {
		saved.tables[name] = t.Copy()
	}
	for ref, t := range w.copiedIndexes {
		saved.indexes[ref] = t.Copy()
	}
	return saved
}

// restore returns the write to saved: tables and indexes it copied since
// read as the snapshot does again.
func (w *write) restore(saved savepoint) {
	w.copied, w.copiedIndexes = saved.tables, saved.indexes
}

// commit publishes the write's tables, with the snapshot's others, as the
// next snapshot, and releases the writer. A database closed meanwhile
// keeps nothing.
func (w *write) commit() error {
	if w.done {
		return nil
	}
	defer w.release()
	if len(w.copied) == 0 && len(w.copiedIndexes) == 0 {
		return nil
	}
	next := &snapshot{tables: maps.Clone(w.base.tables), indexes: maps.Clone(w.base.indexes)}
	maps.Copy(next.tables, w.copied)
	maps.Copy(next.indexes, w.copiedIndexes)
	w.store.publish.Lock()
	defer w.store.publish.Unlock()
	if w.store.closed {
		return ErrClosed
	}
	w.store.head.Store(next)
	return nil
}

// abort drops the write's copies and releases the writer: nothing it did
// is kept.
func (w *write) abort() {
	if w.done {
		return
	}
	w.release()
}

func (w *write) release() {
	w.done = true
	w.copied, w.copiedIndexes = nil, nil
	<-w.store.writer
}
