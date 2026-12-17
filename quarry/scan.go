package quarry

import (
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"database/sql"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/exactjson"
	"github.com/ashtonian/pkg/quarry/internal/jsonkeys"
)

// RowScanner reads the rows of one statement over the resource into T: a
// list's page, an update's RETURNING or Current, or a repository's own
// read of Columns. Every such statement reads ColumnNames in order, so
// the scanner holds one rule per column, decided once when it is built, and
// a row pays only for its values. The resource scans its own statements'
// rows with one; a caller running a statement of its own over Columns
// builds one and scans with it. It is safe for concurrent use.
//
// A column lands in the field the resource compiled it from: the column
// tag (core.WithColumnTag, default db), else the column convention over the
// field's JSON name, with embedded structs promoted as encoding/json
// promotes them and nil embedded pointers allocated. Fields of columns the
// resource does not read (ReadColumns) stay zero. New refuses a read
// column no row can hold (checkScannable).
//
// A JSON document is decoded into its field once the driver's scan has
// returned, with presence and the member spelling encoding/json writes for
// the field's type checked: a row whose document fails either is not
// returned. NULL leaves the field zero. That holds for a column declared
// JSON or JSONB (ColumnType), for the columns ScanJSON names, and on
// SQLite, which stores them as JSON text, for every document and array
// field (core.TypeOf) whose type is not an sql.Scanner. A native array,
// declared or found by the catalog check, fills a list field with its
// elements, and a list type's own Scan reads only what its Value writes. A
// timestamp on SQLite is its text (core.FormatTimestamp) and is parsed. The
// provider's dialect says which values it stores as text
// (filter.Dialect.StoresAsText); New refuses a column of a type the dialect
// stores so and no scan decodes. The driver scans every other column into
// its field.
type RowScanner[T any] struct {
	rules *rowRules
	// scans keeps the scan slots (*scanSlot[T]) of rows scanned one at a
	// time (Scan), so a row reuses an earlier one's destinations and
	// concurrent callers each scan with their own.
	scans sync.Pool
}

// rowRules are a scan's rules, one per column. They do not depend on T, so
// the resource builds them (resourceCore.rowRules) and keeps its own.
type rowRules struct {
	table   string
	columns []rowColumn
	// documents counts the columns decoded as stored documents, texts the
	// timestamps parsed from their text, and arrays the native arrays read
	// as their elements: a scan holds each its own holder (rowScan).
	documents, texts, arrays int
	// timestamps are the indexes of the columns the driver scans a
	// timestamp into, which the scan then puts in UTC.
	timestamps []int
}

// rowColumn is one column's destination rule.
type rowColumn struct {
	name   string
	field  *core.Field
	decode rowDecode
	// holder is the column's index among a scan's holders of its rule's
	// kind: documents for decodeJSON, timestamp texts for decodeTimestamp,
	// arrays for decodeElements.
	holder int
	// decoder decodes a decodeJSON column's documents, compiled for the
	// field's type.
	decoder exactjson.Decoder
	// keys validates the member spelling of a decodeJSON column's
	// documents, compiled for the field's type.
	keys jsonkeys.Validator
}

type rowDecode uint8

const (
	// decodeDriver hands the driver the field itself.
	decodeDriver rowDecode = iota
	// decodeJSON decodes a stored document into the field.
	decodeJSON
	// decodeTimestamp parses the text a provider stores timestamps as into
	// the field, in UTC.
	decodeTimestamp
	// decodeDriverUTC hands the driver a timestamp field itself, then puts
	// the instant it scanned in UTC.
	decodeDriverUTC
	// decodeElements hands the driver a plain list for a native array's
	// elements, which the field then takes: the list type's own sql.Scanner
	// reads what the type writes itself, which the array does not hold
	// (core.TypeInfo.WritesItself).
	decodeElements
)

// ScanOption adjusts a RowScanner to what the driver learns from the
// statement's result.
type ScanOption func(*scanConfig)

type scanConfig struct {
	json []string
}

// ScanJSON decodes the named columns as stored JSON documents, as a
// declared JSON column is. It is for a driver that learns from the result
// which columns hold JSON where the resource declares none: quarrypgx names
// the columns PostgreSQL reports as json or jsonb.
func ScanJSON(columns ...string) ScanOption {
	scanJSON := func(c *scanConfig) { c.json = append(c.json, columns...) }
	return scanJSON
}

var scannerType = reflect.TypeFor[sql.Scanner]()

// RowScanner builds the scanner for rows of a statement over Columns. A
// number an any receives in a JSON document is a json.Number of the stored
// digits. A ScanJSON column the resource does not read is an error.
func (r *Resource[T]) RowScanner(opts ...ScanOption) (*RowScanner[T], error) {
	rules, err := r.core.rowRules(opts...)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.core.table, err)
		return nil, err
	}
	scanner := &RowScanner[T]{rules: &rules}
	return scanner, nil
}

// KeyScanner builds the scanner for rows that hold the key columns
// (PrimaryKey) alone, in key order: what a write plan's Lock returns
// (UpdatePlan.Lock, DeletePlan.Lock), whose rows' keys the plan's later
// statements are rendered for (UpdatePlan.Owner, DeletePlan.Owner).
func (r *Resource[T]) KeyScanner() (*KeyScanner[T], error) {
	rules, err := r.core.rowRulesOver(r.core.pk)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", r.core.table, err)
		return nil, err
	}
	scanner := &KeyScanner[T]{core: r.core, rows: &RowScanner[T]{rules: &rules}}
	return scanner, nil
}

// KeyScanner reads rows of a resource's key columns as their keys
// (Resource.KeyScanner). It is safe for concurrent use, as RowScanner is.
type KeyScanner[T any] struct {
	core *resourceCore
	rows *RowScanner[T]
}

// Scan reads one row's key: each key column scanned as RowScanner scans a
// row's key fields, then the row's Key (Resource.Key).
func (s *KeyScanner[T]) Scan(scan func(dest ...any) error) (Key, error) {
	item, err := s.rows.Scan(scan)
	if err != nil {
		return nil, err
	}
	key, err := s.core.keyOf(reflect.ValueOf(item))
	return key, err
}

// rowRules are the rules of a scan of rows over Columns (RowScanner), its
// errors without the table, which the failure of the statement whose rows
// it scans names (StatementError).
func (r *resourceCore) rowRules(opts ...ScanOption) (rowRules, error) {
	rules, err := r.rowRulesOver(r.read, opts...)
	return rules, err
}

// rowRulesOver are the rules of a scan of rows over columns, a subsequence
// of the columns the resource reads (backend.ListRequest.Columns).
func (r *resourceCore) rowRulesOver(columns []string, opts ...ScanOption) (rowRules, error) {
	d := r.provider.dialect
	var cfg scanConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	for _, name := range cfg.json {
		if !slices.Contains(r.read, name) {
			err := fmt.Errorf("ScanJSON names %q, which the resource does not read", name)
			return rowRules{}, err
		}
		err := r.undecodable[name]
		if err != nil {
			err = fmt.Errorf("ScanJSON names %q: %w", name, err)
			return rowRules{}, err
		}
	}
	rules := rowRules{table: r.table, columns: make([]rowColumn, len(columns))}
	for i, name := range columns {
		f := r.columnFields[name]
		json := r.sqlTypes[name].IsJSON() || slices.Contains(cfg.json, name)
		decode, err := rowDecodeOf(f.Type(), json, r.nativeArray(name), d)
		if err != nil {
			err = fmt.Errorf("column %s: %w", name, err)
			return rowRules{}, err
		}
		c := rowColumn{name: name, field: f, decode: decode}
		switch c.decode {
		case decodeJSON:
			c.holder = rules.documents
			rules.documents++
			c.decoder = exactjson.For(f.Type())
			c.keys, err = jsonkeys.ValidatorFor(f.Type())
			if err != nil {
				err = fmt.Errorf("column %s: %w", name, err)
				return rowRules{}, err
			}
		case decodeTimestamp:
			c.holder = rules.texts
			rules.texts++
		case decodeElements:
			c.holder = rules.arrays
			rules.arrays++
		case decodeDriverUTC:
			rules.timestamps = append(rules.timestamps, i)
		}
		rules.columns[i] = c
	}
	return rules, nil
}

// nativeArray reports whether column name is a native array, as the resource
// declares it or the catalog read so far does.
func (r *resourceCore) nativeArray(name string) bool {
	declared := r.sqlTypes[name]
	if declared != "" {
		native := declared.IsArray()
		return native
	}
	base := core.SQLType(r.catalogColumns()[name].Base)
	native := base.IsArray()
	return native
}

// scansList reports whether t is a list of scalars (core.FieldTypeArray)
// that scans itself.
func scansList(t reflect.Type) bool {
	list := scans(t) && core.TypeOf(t).Type == core.FieldTypeArray
	return list
}

// rowDecodeOf is the rule for a field of type t: json when the column holds
// JSON by declaration or by the result's own type; the elements of a native
// array for a list type that scans itself, which d, the provider's dialect,
// holds as JSON text where it stores one as text; otherwise the driver's,
// unless d stores t's values as text (filter.Dialect.StoresAsText) and the
// driver cannot scan into t. A scan decodes such text for a timestamp, a
// document and an array alone, and refuses a storage that holds another type
// so, rather than hand its text to a driver that cannot read it into t. A
// timestamp the driver scans is put in UTC once the scan returns, whatever
// location the driver read it in (pgx reads a timestamptz in the process's
// local zone), so every provider answers the same text; the driver still
// scans the field itself, which costs no allocation an sql.Scanner
// destination would.
func rowDecodeOf(t reflect.Type, json, array bool, d filter.Dialect) (rowDecode, error) {
	switch {
	case json:
		return decodeJSON, nil
	case array && scansList(t) && d.StoresAsText(core.FieldTypeArray):
		return decodeJSON, nil
	case array && scansList(t):
		return decodeElements, nil
	case scans(t):
		return decodeDriver, nil
	}
	info := core.TypeOf(t)
	text := d.StoresAsText(info.Type)
	switch {
	case info.Type == core.FieldTypeTimestamp && text:
		return decodeTimestamp, nil
	case info.Type == core.FieldTypeTimestamp:
		return decodeDriverUTC, nil
	case !text:
		return decodeDriver, nil
	case core.IsDocument(info.Type) || info.Type == core.FieldTypeArray:
		return decodeJSON, nil
	}
	err := fmt.Errorf("provider %s stores %s values as text, which a row scan decodes only for timestamps, documents and arrays", d.Name(), info.Type)
	return 0, err
}

// checkScannable refuses a read column no row scan can fill, so that no
// scanner is built to fail on every row. Its field is promoted through an
// unexported embedded pointer, which a fresh row holds nil and reflection
// cannot allocate (core.Field.CheckWritable); or the column is decoded as a
// stored document, declared JSON or of a type that is no sql.Scanner, and
// encoding/json cannot decode a member of its type
// (jsonkeys.CheckDecodable). An sql.Scanner's column is decoded as a
// document only under ScanJSON, which RowScanner refuses on it.
func (r *declaration) checkScannable() error {
	for _, name := range r.read {
		f := r.columnFields[name]
		err := f.CheckWritable()
		if err != nil {
			err = fmt.Errorf("column %s: %w", name, err)
			return err
		}
		err = jsonkeys.CheckDecodable(f.Type())
		if err == nil {
			continue
		}
		storage, declared := r.sqlTypes[name]
		matched := declared && storage.IsJSON() || !scans(f.Type())
		if matched {
			err = fmt.Errorf("column %s: %w", name, err)
			return err
		}
		if r.undecodable == nil {
			r.undecodable = make(map[string]error)
		}
		r.undecodable[name] = err
	}
	return nil
}

// heldAsText reports whether read column name, where its database type is
// one of text, holds a document only a scan decodes: the column declares no
// JSON type, which is decoded whatever holds it, and no driver reads text
// into its field's type, a map, a slice or a struct (readsText).
func (r *declaration) heldAsText(name string) bool {
	if r.sqlTypes[name].IsJSON() {
		return false
	}
	t := r.columnFields[name].Type()
	held := core.IsDocument(core.TypeOf(t).Type) && !readsText(t)
	return held
}

// readsText reports whether a driver scans a column's text into t, a
// document's type, pointers stripped: an sql.Scanner, an interface, raw JSON
// or another slice of bytes, and a type with a method pgx hands a text to.
func readsText(t reflect.Type) bool {
	if scans(t) {
		return true
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	kind := t.Kind()
	if kind == reflect.Interface {
		return true
	}
	if kind == reflect.Slice {
		elem := t.Elem().Kind()
		bytes := elem == reflect.Uint8
		return bytes
	}
	pointer := reflect.PointerTo(t)
	_, takesText := pointer.MethodByName("ScanText")
	_, takesBytes := pointer.MethodByName("ScanBytes")
	reads := takesText || takesBytes
	return reads
}

// Scan reads one row. scan is the driver's row scan (sql.Rows.Scan,
// pgx.Rows.Scan), called once with one destination per column; drivers
// name the column that failed in its error. Stored documents are decoded
// once scan has returned, so a type's own UnmarshalJSON runs outside the
// driver's scan: a panic in it unwinds through rows the driver can still
// close (database/sql's Rows.Close waits forever after a panic inside
// Rows.Scan).
func (s *RowScanner[T]) Scan(scan func(dest ...any) error) (T, error) {
	slot, pooled := s.scans.Get().(*scanSlot[T])
	if !pooled {
		slot = &scanSlot[T]{scan: newRowScan(s.rules)}
	}
	err := slot.scan.row(reflect.ValueOf(&slot.item).Elem(), scan)
	item := slot.item
	// A panic above drops slot rather than pool it part way through a row.
	var zero T
	slot.item = zero
	slot.scan.release()
	s.scans.Put(slot)
	if err != nil {
		err = fmt.Errorf("quarry: %s: %w", s.rules.table, err)
		return zero, err
	}
	return item, nil
}

// scanSlot is a pooled scan state and the row it scans into, which Scan
// returns a copy of: a row scanned there, already on the heap, allocates
// only what its values hold.
type scanSlot[T any] struct {
	scan *rowScan
	item T
}

// rowScan scans the rows of one result by rules. Its destinations, what the
// driver's scan of a row fills, are built once and pointed at each row's
// fields in turn, so a row allocates only what its own values hold. It is
// for one goroutine at a time.
type rowScan struct {
	rules *rowRules
	// dest are the destinations a row's scan hands the driver: the
	// field's address for a column the driver scans, the column's holder
	// otherwise.
	dest      []any
	documents []heldDocument
	texts     []timestampColumn
	arrays    []heldElements
}

func newRowScan(rules *rowRules) *rowScan {
	s := &rowScan{
		rules:     rules,
		dest:      make([]any, len(rules.columns)),
		documents: make([]heldDocument, rules.documents),
		texts:     make([]timestampColumn, rules.texts),
		arrays:    make([]heldElements, rules.arrays),
	}
	for i := range rules.columns {
		c := &rules.columns[i]
		switch c.decode {
		case decodeJSON:
			s.documents[c.holder].column = c
			s.dest[i] = &s.documents[c.holder]
		case decodeTimestamp:
			s.dest[i] = &s.texts[c.holder]
		case decodeElements:
			elements := newHeldElements(c.field.Type())
			s.arrays[c.holder] = elements
			s.dest[i] = elements.read.Interface()
		}
	}
	return s
}

// row scans one row into v, a settable T holding T's zero value,
// allocating a pointer T's value first. Its errors name the column but not
// the table, which the failure of the statement whose rows it scans names
// (StatementError).
func (s *rowScan) row(v reflect.Value, scan func(dest ...any) error) error {
	for v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	for i, c := range s.rules.columns {
		fv, err := c.field.Settable(v)
		if err != nil {
			err = fmt.Errorf("column %s: %w", c.name, err)
			return err
		}
		switch c.decode {
		case decodeJSON:
			s.documents[c.holder].point(fv)
		case decodeTimestamp:
			s.texts[c.holder].target = fv
		case decodeElements:
			s.arrays[c.holder].target = fv
		default:
			s.dest[i] = fv.Addr().Interface()
		}
	}
	err := scan(s.dest...)
	if err != nil {
		return err
	}
	for _, i := range s.rules.timestamps {
		inUTC(s.dest[i])
	}
	for _, elements := range s.arrays {
		elements.set()
	}
	for k := range s.documents {
		doc := &s.documents[k]
		err := doc.decode()
		if err != nil {
			err = fmt.Errorf("column %s: %w", doc.column.name, err)
			return err
		}
	}
	return nil
}

// maxPooledDocument bounds the document text a pooled scan keeps for the
// next row (RowScanner.Scan).
const maxPooledDocument = 64 << 10

// release readies a pooled scan for its next row: it drops the fields of
// the row it scanned, which the pool would otherwise keep reachable, and
// the text of a document larger than maxPooledDocument.
func (s *rowScan) release() {
	for i, c := range s.rules.columns {
		switch c.decode {
		case decodeDriver, decodeDriverUTC:
			s.dest[i] = nil
		}
	}
	for k := range s.documents {
		doc := &s.documents[k]
		doc.target = reflect.Value{}
		if cap(doc.text) > maxPooledDocument {
			doc.text = nil
		}
	}
	for k := range s.texts {
		s.texts[k].target = reflect.Value{}
	}
	for k := range s.arrays {
		s.arrays[k].target = reflect.Value{}
		s.arrays[k].read.Elem().SetZero()
	}
}

// heldElements holds a native array's elements as the driver's scan reads
// them, for the row scan to set target to.
type heldElements struct {
	// target is the row's field, holding its zero value until set.
	target reflect.Value
	// read points to a pointer to a list of the field's elements, which the
	// driver allocates for each row and leaves nil for NULL.
	read reflect.Value
}

// newHeldElements holds the elements of a field of type t, a list type or
// one that holds it: a pointer to it or a nullable wrapper of it.
func newHeldElements(t reflect.Type) heldElements {
	for {
		wrapper, wrapped := core.NullWrapperOf(t)
		if wrapped {
			t = wrapper.ValueType()
			continue
		}
		kind := t.Kind()
		if kind != reflect.Pointer {
			break
		}
		t = t.Elem()
	}
	list := reflect.SliceOf(t.Elem())
	fixed := t.Kind() == reflect.Array
	if fixed {
		list = reflect.ArrayOf(t.Len(), t.Elem())
	}
	held := heldElements{read: reflect.New(reflect.PointerTo(list))}
	return held
}

// set sets the field to the elements the driver read, leaving it zero for
// NULL.
func (h heldElements) set() {
	read := h.read.Elem()
	if read.IsNil() {
		return
	}
	field := h.target
	for {
		wrapper, wrapped := core.NullWrapperOf(field.Type())
		if wrapped {
			field = wrapper.Set(field)
			continue
		}
		kind := field.Kind()
		if kind != reflect.Pointer {
			break
		}
		field.Set(reflect.New(field.Type().Elem()))
		field = field.Elem()
	}
	list := read.Elem().Convert(field.Type())
	field.Set(list)
}

// heldDocument holds a stored document as the driver's scan hands it over,
// for the row scan to decode into target once the driver's scan has
// returned (rowScan.row).
type heldDocument struct {
	column *rowColumn
	// target is the row's field, holding its zero value until decode.
	target reflect.Value
	// text is the document's text, copied into a buffer the result's rows
	// share: a decoder copies what it keeps (json.Unmarshaler's contract).
	// null is a NULL's.
	text []byte
	null bool
}

// point readies h for a row whose field is target: it holds NULL until the
// driver's scan hands it the column.
func (h *heldDocument) point(target reflect.Value) {
	h.target = target
	h.null = true
}

// Scan is database/sql's (sql.Scanner): src is the driver's value, text
// as a string or bytes the driver may reuse for its next row.
func (h *heldDocument) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		h.null = true
	case string:
		hold(h, v)
	case []byte:
		hold(h, v)
	default:
		err := fmt.Errorf("JSON scan source must be string or []byte, got %s", gowalker.TypeText(reflect.TypeOf(src)))
		return err
	}
	return nil
}

// ScanBytes is pgx's (pgtype.BytesScanner), which pgx plans ahead of Scan
// for a json, jsonb or text column: v is the driver's memory, valid until
// its next call, where through Scan pgx would copy it first. Nil is NULL.
func (h *heldDocument) ScanBytes(v []byte) error {
	if v == nil {
		h.null = true
		return nil
	}
	hold(h, v)
	return nil
}

// hold copies text, a document's, into h's buffer.
func hold[S string | []byte](h *heldDocument, text S) {
	h.text = append(h.text[:0], text...)
	h.null = false
}

// decode decodes the held document into the row's field: NULL leaves it
// zero; a document decodes in place, keeping the digits of a number in an
// any (exactjson), to be present and spelled as encoding/json writes the
// field's type, or the row fails.
func (h *heldDocument) decode() error {
	if h.null {
		return nil
	}
	err := h.column.decoder.UnmarshalPresent(h.text, h.target.Addr().Interface())
	if err != nil {
		return err
	}
	err = h.column.keys.Validate(h.text)
	return err
}

// inUTC puts the timestamp a driver scanned through dest, a pointer to a
// time.Time field or to a pointer to one, in UTC; a NULL's nil pointer
// stays nil.
func inUTC(dest any) {
	v := reflect.ValueOf(dest).Elem()
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	at := v.Addr().Interface().(*time.Time)
	*at = at.UTC()
}

// timestampColumn parses the text a provider stores timestamps as (SQLite's
// quarrysql) into target, a time.Time or *time.Time field, in UTC. A driver
// that reads the column's declared type as a timestamp hands over a
// time.Time instead.
type timestampColumn struct{ target reflect.Value }

func (c *timestampColumn) Scan(src any) error {
	if src == nil {
		kind := c.target.Kind()
		if kind != reflect.Pointer {
			err := fmt.Errorf("NULL into %s", gowalker.TypeText(c.target.Type()))
			return err
		}
		c.target.SetZero()
		return nil
	}
	var text string
	switch v := src.(type) {
	case time.Time:
		c.set(v)
		return nil
	case string:
		text = v
	case []byte:
		text = string(v)
	default:
		err := fmt.Errorf("timestamp scan source must be text or time.Time, got %s", gowalker.TypeText(reflect.TypeOf(src)))
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		err = fmt.Errorf("timestamp text: %w", err)
		return err
	}
	c.set(at)
	return nil
}

func (c *timestampColumn) set(at time.Time) {
	target := c.target
	for target.Kind() == reflect.Pointer {
		target.Set(reflect.New(target.Type().Elem()))
		target = target.Elem()
	}
	// Through the field's address: a time.Time boxed by reflect.ValueOf
	// would allocate on every row.
	*target.Addr().Interface().(*time.Time) = at.UTC()
}

// scans reports whether t, pointers stripped, is an sql.Scanner, which
// decodes the driver's value itself; the driver allocates the pointers.
func scans(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	implements := reflect.PointerTo(t).Implements(scannerType)
	return implements
}
