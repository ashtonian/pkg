package parse

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"time"

	"database/sql"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/jsonvalue"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/internal/backend"
	"github.com/ashtonian/pkg/parse/internal/jsonkeys"
)

// RowScanner reads the rows of one statement over the resource into T: a
// list's page, an update's RETURNING or Current, or a repository's own
// read of Columns. Every such statement reads ColumnNames in order, so
// the scanner holds one rule per column, decided once when it is built, and
// a row pays only for its values. The resource scans its own statements'
// rows with one; a caller running a statement of its own over Columns
// builds one and scans with it.
//
// A column lands in the field the resource compiled it from: the column
// tag (core.WithColumnTag, default db), else the column convention over the
// field's JSON name, with embedded structs promoted as encoding/json
// promotes them and nil embedded pointers allocated. Fields of columns the
// resource does not read (ReadColumns) stay zero. NewResource refuses a read
// column no row can hold (checkScannable).
//
// A JSON document is decoded into a fresh value, with presence and the
// member spelling encoding/json writes for the field's type checked, before
// it reaches the row; NULL leaves the field zero. That holds for a column
// declared JSON or JSONB (ColumnType), for the columns ScanJSON names, and
// on SQLite, which stores them as JSON text, for every document and array
// field (core.TypeOf) whose type is not an sql.Scanner. A timestamp on
// SQLite is its text (core.FormatTimestamp) and is parsed. The provider's
// dialect says which values it stores as text (filter.Dialect.StoresAsText);
// NewResource refuses a column of a type the dialect stores so and no scan
// decodes. The driver scans every other column into its field.
type RowScanner[T any] struct {
	rules *rowRules
}

// rowRules are a scan's rules, one per column. They do not depend on T, so
// the resource builds them (resourceCore.rowRules) and keeps its own.
type rowRules struct {
	table   string
	columns []rowColumn
	// documents counts the columns decoded as stored documents.
	documents int
	// timestamps are the indexes of the columns the driver scans a
	// timestamp into, which the scan then puts in UTC.
	timestamps []int
}

// rowColumn is one column's destination rule.
type rowColumn struct {
	name   string
	field  *core.Field
	decode rowDecode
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
)

// ScanOption adjusts a RowScanner to what the driver learns from the
// statement's result.
type ScanOption func(*scanConfig)

type scanConfig struct {
	json []string
}

// ScanJSON decodes the named columns as stored JSON documents, as a
// declared JSON column is. It is for a driver that learns from the result
// which columns hold JSON where the resource declares none: parsepgx names
// the columns PostgreSQL reports as json or jsonb.
func ScanJSON(columns ...string) ScanOption {
	return func(c *scanConfig) { c.json = append(c.json, columns...) }
}

var scannerType = reflect.TypeFor[sql.Scanner]()

// RowScanner builds the scanner for rows of a statement over Columns. A
// ScanJSON column the resource does not read is an error.
func (r *Resource[T]) RowScanner(opts ...ScanOption) (*RowScanner[T], error) {
	rules, err := r.rowRules(opts...)
	if err != nil {
		return nil, fmt.Errorf("parse: %s: %w", r.table, err)
	}
	scanner := &RowScanner[T]{rules: &rules}
	return scanner, nil
}

// rowRules are the rules of a scan of rows over Columns (RowScanner), its
// errors without the table, which the failure of the statement whose rows
// it scans names (StatementError).
func (r *resourceCore) rowRules(opts ...ScanOption) (rowRules, error) {
	return r.rowRulesOver(r.read, opts...)
}

// rowRulesOver are the rules of a scan of rows over columns, a subsequence
// of the columns the resource reads (backend.ListRequest.Columns).
func (r *resourceCore) rowRulesOver(columns []string, opts ...ScanOption) (rowRules, error) {
	d := r.provider.storage
	var cfg scanConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	for _, name := range cfg.json {
		if !slices.Contains(r.read, name) {
			return rowRules{}, fmt.Errorf("ScanJSON names %q, which the resource does not read", name)
		}
		err := r.undecodable[name]
		if err != nil {
			return rowRules{}, fmt.Errorf("ScanJSON names %q: %w", name, err)
		}
	}
	rules := rowRules{table: r.table, columns: make([]rowColumn, len(columns))}
	for i, name := range columns {
		f := r.columnFields[name]
		storage, declared := r.sqlTypes[name]
		decode, err := rowDecodeOf(f.Type(), declared && storage.IsJSON() || slices.Contains(cfg.json, name), d)
		if err != nil {
			return rowRules{}, fmt.Errorf("column %s: %w", name, err)
		}
		c := rowColumn{name: name, field: f, decode: decode}
		switch c.decode {
		case decodeJSON:
			rules.documents++
			c.keys, err = jsonkeys.ValidatorFor(f.Type())
			if err != nil {
				return rowRules{}, fmt.Errorf("column %s: %w", name, err)
			}
		case decodeDriverUTC:
			rules.timestamps = append(rules.timestamps, i)
		}
		rules.columns[i] = c
	}
	return rules, nil
}

// rowDecodeOf is the rule for a field of type t: json when the column holds
// JSON by declaration or by the result's own type; otherwise the driver's,
// unless d, the provider's storage (backend.Storage), stores t's values as
// text and the driver cannot scan into t. A nil d stores nothing as text.
// A scan decodes such text for a timestamp, a document and an array alone,
// and refuses a storage that holds another type so, rather than hand its
// text to a driver that cannot read it into t. A timestamp the driver scans
// is put in UTC once the scan returns, whatever location the driver read it
// in (pgx reads a timestamptz in the process's local zone), so every
// provider answers the same text; the driver still scans the field itself,
// which costs no allocation an sql.Scanner destination would.
func rowDecodeOf(t reflect.Type, json bool, d backend.Storage) (rowDecode, error) {
	switch {
	case json:
		return decodeJSON, nil
	case scans(t):
		return decodeDriver, nil
	}
	info := core.TypeOf(t)
	text := d != nil && d.StoresAsText(info.Type)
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
	return 0, fmt.Errorf("provider %s stores %s values as text, which a row scan decodes only for timestamps, documents and arrays", d.Name(), info.Type)
}

// checkScannable refuses a read column no row scan can fill, so that no
// scanner is built to fail on every row. Its field is promoted through an
// unexported embedded pointer, which a fresh row holds nil and reflection
// cannot allocate (core.Field.CheckWritable); or the column is decoded as a
// stored document, declared JSON or of a type that is no sql.Scanner, and
// encoding/json cannot decode a member of its type
// (jsonkeys.CheckDecodable). An sql.Scanner's column is decoded as a
// document only under ScanJSON, which RowScanner refuses on it.
func (r *resourceCore) checkScannable() error {
	for _, name := range r.read {
		f := r.columnFields[name]
		err := f.CheckWritable()
		if err != nil {
			return fmt.Errorf("parse: %s: column %s: %w", r.table, name, err)
		}
		err = jsonkeys.CheckDecodable(f.Type())
		if err == nil {
			continue
		}
		storage, declared := r.sqlTypes[name]
		if declared && storage.IsJSON() || !scans(f.Type()) {
			return fmt.Errorf("parse: %s: column %s: %w", r.table, name, err)
		}
		if r.undecodable == nil {
			r.undecodable = make(map[string]error)
		}
		r.undecodable[name] = err
	}
	return nil
}

// Scan reads one row. scan is the driver's row scan (sql.Rows.Scan,
// pgx.Rows.Scan), called once with one destination per column; drivers
// name the column that failed in its error. Stored documents are decoded
// once scan has returned, so a type's own UnmarshalJSON runs outside the
// driver's scan: a panic in it unwinds through rows the driver can still
// close (database/sql's Rows.Close waits forever after a panic inside
// Rows.Scan).
func (s *RowScanner[T]) Scan(scan func(dest ...any) error) (T, error) {
	item, err := scanRow[T](s.rules, scan)
	if err != nil {
		var zero T
		return zero, fmt.Errorf("parse: %s: %w", s.rules.table, err)
	}
	return item, nil
}

// scanRow scans one row into a new T by rules, its errors without the
// table, which the failure of the statement whose rows it scans names
// (StatementError).
func scanRow[T any](rules *rowRules, scan func(dest ...any) error) (T, error) {
	var item T
	err := rules.scan(reflect.ValueOf(&item).Elem(), scan)
	if err != nil {
		var zero T
		return zero, err
	}
	return item, nil
}

// scan scans one row into v, a settable T, allocating a pointer T's value
// first.
func (rr *rowRules) scan(v reflect.Value, scan func(dest ...any) error) error {
	for v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		v = v.Elem()
	}
	dest := make([]any, len(rr.columns))
	// Sized up front: dest points into documents, so it never grows.
	documents := make([]heldDocument, 0, rr.documents)
	for i, c := range rr.columns {
		fv, err := c.field.Settable(v)
		if err != nil {
			return fmt.Errorf("column %s: %w", c.name, err)
		}
		switch c.decode {
		case decodeJSON:
			documents = append(documents, heldDocument{column: c.name, target: jsonColumn{target: fv, keys: c.keys}})
			dest[i] = &documents[len(documents)-1]
		case decodeTimestamp:
			dest[i] = timestampColumn{target: fv}
		default:
			dest[i] = fv.Addr().Interface()
		}
	}
	err := scan(dest...)
	if err != nil {
		return err
	}
	for _, i := range rr.timestamps {
		inUTC(dest[i])
	}
	for _, doc := range documents {
		err := doc.target.Scan(doc.src)
		if err != nil {
			return fmt.Errorf("column %s: %w", doc.column, err)
		}
	}
	return nil
}

// heldDocument keeps a stored document as the driver's scan hands it over,
// for Scan to decode into target once the driver's scan has returned.
type heldDocument struct {
	column string
	target jsonColumn
	src    any
}

// Scan keeps src, copying bytes the driver may reuse for its next row.
func (h *heldDocument) Scan(src any) error {
	b, isBytes := src.([]byte)
	if isBytes {
		src = bytes.Clone(b)
	}
	h.src = src
	return nil
}

// jsonColumn decodes a stored document into target, a settable field, its
// member spelling validated by keys, the column's.
type jsonColumn struct {
	target reflect.Value
	keys   jsonkeys.Validator
}

func (c jsonColumn) Scan(src any) error {
	if src == nil {
		c.target.SetZero()
		return nil
	}
	var raw []byte
	switch v := src.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	default:
		return fmt.Errorf("JSON scan source must be string or []byte, got %s", gowalker.TypeText(reflect.TypeOf(src)))
	}
	// Presence and member spelling are checked on a fresh value, so a
	// document that fails either never reaches the row.
	fresh := reflect.New(c.target.Type())
	err := jsonvalue.UnmarshalPresent(raw, fresh.Interface())
	if err != nil {
		return err
	}
	err = c.keys.Validate(raw)
	if err != nil {
		return err
	}
	c.target.Set(fresh.Elem())
	return nil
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
// parsesql) into target, a time.Time or *time.Time field, in UTC. A driver
// that reads the column's declared type as a timestamp hands over a
// time.Time instead.
type timestampColumn struct{ target reflect.Value }

func (c timestampColumn) Scan(src any) error {
	if src == nil {
		if c.target.Kind() != reflect.Pointer {
			return fmt.Errorf("NULL into %s", gowalker.TypeText(c.target.Type()))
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
		return fmt.Errorf("timestamp scan source must be text or time.Time, got %s", gowalker.TypeText(reflect.TypeOf(src)))
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return fmt.Errorf("timestamp text: %w", err)
	}
	c.set(at)
	return nil
}

func (c timestampColumn) set(at time.Time) {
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
	return reflect.PointerTo(t).Implements(scannerType)
}
