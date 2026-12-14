package filter

import (
	"encoding"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/cursor"
)

// Keyset pagination.
//
// Ordering model: NULL sorts greatest — after every value ascending, before
// every value descending. Nullable keys emit explicit NULLS LAST / NULLS
// FIRST so PostgreSQL and SQLite (whose defaults disagree) order alike, and
// the seek predicate is NULL-aware. A backward seek (previous page) inverts
// the whole ORDER BY and the predicate; NewPage restores presentation order.

// CursorKey is one component of the effective keyset: the API-facing name
// carried in tokens, the SQL expression emitted into ORDER BY and seek
// predicates, the row column a token value is read from, and how the key
// orders.
//
// A key reads Column of Table, quoted by the dialect, unless Expr is set, as
// a FieldSchema does; Column is also the result column a cursor reads the
// key's value from, so a computed key (Expr) names its result column there.
type CursorKey struct {
	Name     string
	Table    string
	Column   string
	Expr     string
	DataType core.FieldType
	// NumberKind retains the schema numeric range (Invalid uses int64/float64).
	NumberKind reflect.Kind
	// Enum is the database enum the key's column holds, whose labels order
	// its values by position (Dialect.enumOrder); nil for any other key.
	Enum      *core.Enum
	Direction SortDirection
	Nullable  bool
	// Path is the document member the key orders by (SortFieldSchema.Path).
	Path *JSONPath
}

// Keyset derives the effective keys for a sort: its fields followed by each
// tie-breaker the sort does not already name, in the order given — a
// composite key's columns, in key order. A tie-breaker without a name is
// none. The tie-breakers inherit the primary direction so a
// uniform-direction list keeps native row-value comparison available. SQL
// backends get this from ListQuery.Build; a backend that walks rows in Go
// calls it directly so every backend walks one key list.
func Keyset(sort *SortResult, tieBreakers ...CursorKey) []CursorKey {
	var keys []CursorKey
	if sort != nil {
		keys = make([]CursorKey, 0, len(sort.Fields)+len(tieBreakers))
		for _, f := range sort.Fields {
			keys = append(keys, CursorKey{
				Name:       f.Name,
				Table:      f.Schema.Table,
				Column:     f.Schema.RowColumn(),
				Expr:       f.Schema.Expr,
				DataType:   f.Schema.DataType,
				NumberKind: f.Schema.NumberKind,
				Enum:       f.Schema.Enum,
				Direction:  f.Direction,
				Nullable:   f.Schema.Nullable || f.Schema.Path != nil,
				Path:       f.Schema.Path,
			})
		}
	}
	direction := SortAsc
	if len(keys) > 0 {
		direction = keys[0].Direction
	}
	for _, tieBreaker := range tieBreakers {
		named := slices.ContainsFunc(keys, func(k CursorKey) bool {
			ok := k.Name == tieBreaker.Name
			return ok
		})
		if tieBreaker.Name == "" || named {
			continue
		}
		tieBreaker.Direction = direction
		keys = append(keys, tieBreaker)
	}
	return keys
}

// CursorPlan is what a repository needs to turn a fetched row set into a
// page: the effective keyset in presentation order, whether the query
// walked backwards, and whether the request carried a cursor.
type CursorPlan struct {
	Keys      []CursorKey
	Reverse   bool
	HasCursor bool
}

// Token mints the PageToken positioned at a row. get resolves a key's value
// from the row by row column, which the key's order reads
// (KeyValueOrder.Read) into the value the token carries
// (KeyValueOrder.Value). reverse marks a token that seeks backwards (a
// page's start cursor).
func (p CursorPlan) Token(reverse bool, get func(column string) (any, error)) (*PageToken, error) {
	if len(p.Keys) == 0 {
		err := errors.New("cursor: no sort fields and no tie-breaker")
		return nil, err
	}
	fields := make([]CursorField, len(p.Keys))
	for i, k := range p.Keys {
		if k.Column == "" {
			err := fmt.Errorf("cursor key %q has no row column", k.Name)
			return nil, err
		}
		order, err := NewKeyValueOrder(k)
		if err != nil {
			return nil, err
		}
		raw, err := get(k.Column)
		if err != nil {
			err = fmt.Errorf("cursor key %q: %w", k.Name, err)
			return nil, err
		}
		v, err := order.Read(raw)
		if err != nil {
			err = fmt.Errorf("cursor key %q: %w", k.Name, err)
			return nil, err
		}
		fields[i] = CursorField{Name: k.Name, Value: order.Value(v), Direction: k.Direction}
	}
	token := &PageToken{Fields: fields, Reverse: reverse}
	return token, nil
}

// CursorValue reduces a value of a key of no scalar type (a codec's) to the
// canonical form a token carries and SQL binds: nil, string, bool, int64,
// uint64 or float64, NaN and the infinities included, which a float column
// may hold. The value is read
// as the database holds it first (core.StoredValue: pointers followed, a
// driver.Valuer read, NULL as nil); then decimals (core.IsDecimalType)
// become their canonical text, times RFC 3339 UTC strings (the form SQLite
// stores), and text-marshalling types such as uuid.UUID their text.
// Anything else cannot resume a page and is an error, never an omitted
// cursor.
func CursorValue(v any) (any, error) {
	v, null, err := core.StoredValue(v)
	if err != nil {
		err = fmt.Errorf("cursor: %w", err)
		return nil, err
	}
	if null {
		return nil, nil
	}
	switch t := v.(type) {
	case string, bool, int64:
		return t, nil
	case time.Time:
		cursorValue := core.FormatTimestamp(t)
		return cursorValue, nil
	case []byte:
		err = errors.New("cursor: byte-slice keys are not supported")
		return nil, err
	case core.Decimal:
		var cursorValue any
		cursorValue, err = cursorDecimalValue(t)
		return cursorValue, err
	case encoding.TextMarshaler:
		var cursorValue any
		cursorValue, err = cursorTextValue(t)
		return cursorValue, err
	}
	rv := reflect.ValueOf(v)
	kind := rv.Kind()
	switch kind {
	case reflect.String:
		cursorValue := rv.String()
		return cursorValue, nil
	case reflect.Bool:
		cursorValue := rv.Bool()
		return cursorValue, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		cursorValue := rv.Int()
		return cursorValue, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := rv.Uint()
		if u > math.MaxInt64 {
			return u, nil
		}
		cursorValue := int64(u)
		return cursorValue, nil
	case reflect.Float32, reflect.Float64:
		cursorValue := rv.Float()
		return cursorValue, nil
	case reflect.Struct:
		rvType := rv.Type()
		if core.IsDecimalType(rvType) {
			var cursorValue any
			cursorValue, err = cursorDecimalValue(v) // its pointer has the method set
			return cursorValue, err
		}
		// Sort schema generation also accepts pointer-receiver scalar
		// codecs. A value extracted from a row need not be addressable;
		// give the codec a copy instead of losing its pointer methods.
		pointerTo := reflect.PointerTo(rv.Type())
		if pointerTo.Implements(textMarshalerType) {
			pv := reflect.New(rv.Type())
			pv.Elem().Set(rv)
			p, ok := pv.Interface().(encoding.TextMarshaler)
			if ok {
				var cursorValue any
				cursorValue, err = cursorTextValue(p)
				return cursorValue, err
			}
		}
	}
	err = fmt.Errorf("cursor: unsupported key type %s", gowalker.TypeText(reflect.TypeOf(v)))
	return nil, err
}

func cursorDecimalValue(v any) (any, error) {
	text, err := core.DecimalText(v)
	if err != nil {
		err = fmt.Errorf("cursor: %s: %w", gowalker.TypeText(reflect.TypeOf(v)), err)
		return nil, err
	}
	return text, nil
}

func cursorTextValue(v encoding.TextMarshaler) (any, error) {
	b, err := v.MarshalText()
	if err != nil {
		err = fmt.Errorf("cursor: marshalling %s: %w", gowalker.TypeText(reflect.TypeOf(v)), err)
		return nil, err
	}
	s := string(b)
	return s, nil
}

// CompareKeyValues orders two key values (KeyValue) of key k in the
// keyset's order, its type's one order (core.CompareCanonical): NULL
// greatest, numbers and decimals exactly, timestamps by instant, strings
// by code point, false before true. Direction is not applied. Two values
// k's type cannot compare are an error, never ordered by their text.
func CompareKeyValues(k CursorKey, a, b any) (int, error) {
	keyValues, err := compareKeyValues(k.Name, k.valueType(), a, b)
	return keyValues, err
}

func compareKeyValues(name string, t core.TypeInfo, a, b any) (int, error) {
	c, err := core.CompareCanonical(t, a, b)
	if err != nil {
		err = fmt.Errorf("comparing values of key %q: %w", name, err)
		return 0, err
	}
	return c, nil
}

// KeyValueOrder is one key's values compiled once: where a row holds the
// key's value, its column or a path's member, in which type, and whether
// it is a scalar's or a codec's are resolved as it is made, so a row's
// value is read straight into the core.Scalar it compares as (Read) and
// ordered by core.CompareScalars, as CompareKeyValues orders the values
// they hold: NULL greatest, numbers and decimals exactly, a float's NaN
// after every number, text types by their canonical text's code points,
// false before true. Cursors, a memory store's walk and its key seeks read
// keys through it alike. A KeyValueOrder is safe for concurrent use.
type KeyValueOrder struct {
	key CursorKey
	// t is the type of the key's values (CursorKey.valueType).
	t core.TypeInfo
	// codec reports a key of no scalar type, read through CursorValue.
	codec bool
}

// NewKeyValueOrder compiles the order of k's values. A key of a type whose
// values have no order — a document, an array, a geo shape, any value —
// is refused, as is an interval key, which no list keys by
// (core.ErrIntervalKey).
func NewKeyValueOrder(k CursorKey) (KeyValueOrder, error) {
	t := k.valueType()
	o := KeyValueOrder{key: k, t: t, codec: !core.IsKeyType(k.DataType)}
	// A codec's value reduces to the scalar it is, which an object's or an
	// untyped key's order compares (core.CompareCanonical).
	if o.codec && (k.Path != nil || k.DataType != core.FieldTypeObject && k.DataType != "") {
		err := fmt.Errorf("cursor key %q: a %s value has no order", k.Name, k.DataType)
		return KeyValueOrder{}, err
	}
	// An interval's Scalar is its IntervalKey, which no cursor value spells,
	// and no list keys by an interval.
	if k.DataType == core.FieldTypeInterval {
		err := fmt.Errorf("cursor key %q is interval: %w", k.Name, core.ErrIntervalKey)
		return KeyValueOrder{}, err
	}
	return o, nil
}

// SortValue is one value of a key as its KeyValueOrder reads it: the
// core.Scalar it compares as, the zero Scalar for NULL.
type SortValue struct {
	s core.Scalar
}

// Null reports NULL: a NULL column, or a path member that is absent.
func (v SortValue) Null() bool {
	null := v.s == (core.Scalar{})
	return null
}

// Scalar is the core.Scalar v holds, the zero Scalar for NULL.
func (v SortValue) Scalar() core.Scalar { return v.s }

// Value is v as a cursor carries it, the value Token mints and
// ValidateCursor accepts: v's Scalar boxed in the key's value type
// (core.Scalar.Value), nil for NULL. An int or float path's value is its
// member's canonical decimal text, as PostgreSQL orders the member as
// numeric. Boxing allocates, so a walk reads it only at a page's
// boundary.
func (o *KeyValueOrder) Value(v SortValue) any {
	s := v.s.Value(o.t)
	return s
}

// Read is raw, a row's value of the key's column, as the key's value: a
// column's read in its type (core.StoredScalarOf: a value held in its
// canonical form as it is, any other normalized once, a date key's
// time.Time as its day, a decimal key's INTEGER or REAL as its canonical
// text); a path's member read from the column's document in its member
// type, unboxed; a codec's through CursorValue. NULL and a path's absent
// member are NULL: a JSON number beyond core.MaxDecimalDigits digits is no
// number member, as the SQL reads it.
func (o *KeyValueOrder) Read(raw any) (SortValue, error) {
	switch {
	case o.key.Path != nil:
		member, err := o.member(raw)
		return member, err
	case o.codec:
		codecValue, err := o.codecValue(raw)
		return codecValue, err
	}
	s, _, err := core.StoredScalarOf(o.t, raw)
	if err != nil {
		err = fmt.Errorf("cursor: %s key: %w", o.key.DataType, err)
		return SortValue{}, err
	}
	v := SortValue{s: s}
	return v, nil
}

// member is the key's path's member of raw, the document its column holds
// (readDocument), read as a path of the key's type reads it
// (readPathScalar).
func (o *KeyValueOrder) member(raw any) (SortValue, error) {
	doc, err := readDocument(raw)
	if err != nil || doc == nil {
		return SortValue{}, err
	}
	i, found := doc.path(o.key.Path.Segments)
	if !found {
		return SortValue{}, nil
	}
	m, present, err := readPathScalar(doc.scalarAt(i), o.key.DataType)
	if err != nil || !present {
		return SortValue{}, err
	}
	if o.key.DataType == core.FieldTypeTimestamp {
		// A member of a timestamp's shape may name no instant
		// ("2026-02-30T00:00:00Z"), which PostgreSQL's cast refuses.
		_, err = core.ScalarOf(o.t, m.Text())
		if err != nil {
			err = fmt.Errorf("cursor: %s key: %w", o.key.DataType, err)
			return SortValue{}, err
		}
	}
	v := SortValue{s: m}
	return v, nil
}

// codecValue is raw, a codec key's value, as the scalar it reduces to
// (CursorValue).
func (o *KeyValueOrder) codecValue(raw any) (SortValue, error) {
	held, err := CursorValue(raw)
	if err != nil || held == nil {
		return SortValue{}, err
	}
	s, err := core.ScalarOf(o.t, held)
	if err != nil {
		err = fmt.Errorf("cursor: %w", err)
		return SortValue{}, err
	}
	v := SortValue{s: s}
	return v, nil
}

// ReadCursor is v, the value a validated cursor (ValidateCursor) holds for
// the key, read as Read reads a row's.
func (o *KeyValueOrder) ReadCursor(v any) (SortValue, error) {
	held, err := cursorKeyValue(o.key, v)
	if err != nil || held == nil {
		err = cursorValueError(o.key, err)
		return SortValue{}, err
	}
	s, err := core.ScalarOf(o.t, held)
	if err != nil {
		err = cursorValueError(o.key, err)
		return SortValue{}, err
	}
	sv := SortValue{s: s}
	return sv, nil
}

// cursorValueError is err, an error reading a cursor's value for key k;
// nil for none.
func cursorValueError(k CursorKey, err error) error {
	if err == nil {
		return nil
	}
	err = fmt.Errorf("cursor value for key %q: %w", k.Name, err)
	return err
}

// Compare orders a and b, two values o read, as CompareKeyValues orders
// the values they hold: NULL after every value. Two values no order
// compares, a codec's number and text, are an error, never ordered by
// their text.
func (o *KeyValueOrder) Compare(a, b SortValue) (int, error) {
	an, bn := a.Null(), b.Null()
	switch {
	case an && bn:
		return 0, nil
	case an:
		return 1, nil
	case bn:
		return -1, nil
	}
	c, ok := core.CompareScalars(a.s, b.s)
	if !ok {
		err := fmt.Errorf("comparing values of key %q: %s and %s are incomparable", o.key.Name,
			gowalker.TypeText(reflect.TypeOf(o.Value(a))), gowalker.TypeText(reflect.TypeOf(o.Value(b))))
		return 0, err
	}
	return c, nil
}

// numberPath reports an int or float path key, whose values are its
// members' canonical decimal text (KeyValueOrder.Value).
func (k CursorKey) numberPath() bool {
	numberPath := k.Path != nil && (k.DataType == core.FieldTypeInt || k.DataType == core.FieldTypeFloat)
	return numberPath
}

// valueType is the type k's values are of: a path's member's (memberType),
// a decimal for a number path, otherwise k's own, an enum's labels
// included.
func (k CursorKey) valueType() core.TypeInfo {
	if k.Path != nil {
		valueType := memberType(k.DataType)
		return valueType
	}
	info := core.TypeInfo{Type: k.DataType, NumberKind: k.NumberKind, Enum: k.Enum}
	return info
}

// effectiveDirection is the direction a key is walked in: flipped for a
// backward seek.
func effectiveDirection(k CursorKey, reverse bool) SortDirection {
	if reverse {
		direction := ReverseDirection(k.Direction)
		return direction
	}
	return k.Direction
}

// keyValue is a key's value expression: its column, or a path's typed
// extraction.
func keyValue(d Dialect, k CursorKey) string {
	if k.Path != nil {
		pathExpr := d.PathExpr(k.Path, k.DataType)
		return pathExpr
	}
	switch k.DataType {
	case core.FieldTypeDate:
		column := d.ReadColumn(k.sql(d), core.SQLDate)
		return column
	case core.FieldTypeDecimal:
		decimalValue := d.decimalValue(keyDecimal(d, k))
		return decimalValue
	}
	sql := k.sql(d)
	return sql
}

// sql is the SQL that reads the key's column (columnSQL).
func (k CursorKey) sql(d Dialect) string {
	sql := columnSQL(d, k.Table, k.Column, k.Expr)
	return sql
}

// keyDecimal is the operand a decimal key's value is read from.
func keyDecimal(d Dialect, k CursorKey) DecimalOperand {
	if k.Path != nil {
		decimal := DecimalMember(k.Path)
		return decimal
	}
	decimal := DecimalColumn(k.sql(d))
	return decimal
}

// keyExpr is a key's ordering expression: text keys (codePointKey) order
// by code point, as filters, Evaluate and cursors compare; decimals order
// through Dialect.DecimalOrder; network values as core.NetworkKey orders
// them (networkKey); a database enum's labels by position (enumKey); and
// a float or decimal column's NaN after +Infinity (Dialect.nanLast).
func keyExpr(d Dialect, k CursorKey) string {
	if codePointKey(k) {
		expr := valueOrder(d, k)
		return expr
	}
	expr := k.nanLast(d, valueOrder(d, k))
	return expr
}

// valueOrder is what orders a key's values but NaN: text by code point,
// decimals through Dialect.DecimalOrder, network values through
// Dialect.networkOrder, a database enum's labels through
// Dialect.enumOrder, any other value as it is. A segment that holds no NaN
// orders by it (sortSplit).
func valueOrder(d Dialect, k CursorKey) string {
	switch {
	case enumKey(k):
		order := d.enumOrder(keyValue(d, k), k.Enum)
		return order
	case codePointKey(k):
		order := d.CodePointOrder(keyValue(d, k))
		return order
	case k.DataType == core.FieldTypeDecimal:
		order := d.decimalOrder(keyDecimal(d, k))
		return order
	case networkKey(k):
		order := d.networkOrder(keyValue(d, k), k.DataType)
		return order
	}
	order := keyValue(d, k)
	return order
}

// networkKey reports whether k is a column of inet or cidr values, which
// order as core.NetworkKey orders them on every dialect.
func networkKey(k CursorKey) bool {
	ok := k.Path == nil && core.IsNetworkType(k.DataType)
	return ok
}

// enumKey reports whether k is a column of a database enum, whose labels
// order by their position (core.Enum) on every dialect.
func enumKey(k CursorKey) bool {
	enum := k.Path == nil && k.Enum != nil
	return enum
}

// nanLast is expr, k's value or a bound of it, ordered as Dialect.nanLast
// orders a float or decimal column's; a document member holds no NaN.
func (k CursorKey) nanLast(d Dialect, expr string) string {
	if k.Path != nil || (k.DataType != core.FieldTypeFloat && k.DataType != core.FieldTypeDecimal) {
		return expr
	}
	nanLast := d.nanLast(expr, k.DataType)
	return nanLast
}

// bareColumn reports whether k's seek element is its column itself, as an
// index on the column holds it: not a mapper's or a computed column's Expr,
// not a path, and not the column read through a function, such as a
// decimal's order key or a date's reading. A text column is bare: the
// dialect puts its code-point collation where the planner still seeks the
// column (codePointPair).
func bareColumn(d Dialect, k CursorKey) bool {
	if k.Expr != "" || k.Path != nil {
		return false
	}
	ok := codePointKey(k) || keyExpr(d, k) == k.sql(d)
	return ok
}

// codePointKey reports whether k orders as text by code point: a string
// other than a database enum's label, or a path's timestamp or UUID
// member, which a document holds as text.
func codePointKey(k CursorKey) bool {
	if enumKey(k) {
		return false
	}
	ok := k.DataType == core.FieldTypeString || (k.Path != nil && (k.DataType == core.FieldTypeTimestamp || k.DataType == core.FieldTypeUUID))
	return ok
}

// OrderByKeys renders the ORDER BY clause that walks keys forwards, or
// backwards when reverse is set, in the keyset's order: NULL greatest on
// nullable keys, text by code point, decimals through
// Dialect.DecimalOrder, network values as core.NetworkKey orders them. It
// is "" for no keys. ListQuery orders its pages with it; a statement
// ListQuery does not build, such as one that also orders by a computed key
// (a CursorKey whose Expr is the expression), pages the same way with
// OrderByKeys and SeekPredicate.
func OrderByKeys(d Dialect, keys []CursorKey, reverse bool) string {
	if len(keys) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("ORDER BY ")
	for i, k := range keys {
		if i > 0 {
			sb.WriteString(", ")
		}
		sb.WriteString(keyExpr(d, k))
		direction := effectiveDirection(k, reverse)
		if direction == SortDesc {
			sb.WriteString(" DESC")
			if k.Nullable {
				sb.WriteString(" NULLS FIRST")
			}
		} else {
			sb.WriteString(" ASC")
			if k.Nullable {
				sb.WriteString(" NULLS LAST")
			}
		}
	}
	orderByKeys := sb.String()
	return orderByKeys
}

// SeekPredicate renders the predicate holding the rows strictly after
// token in the walk order of keys (token.Reverse walks backwards), for a
// statement ordered by OrderByKeys(d, keys, token.Reverse). It checks token
// against keys first (ValidateCursor), normalizing its values, and refuses
// a token minted under another keyset with E2082 (ECodeInvalidCursor).
// bind binds one value and returns its placeholder; every non-null value is
// bound, never spliced into the SQL.
func SeekPredicate(d Dialect, keys []CursorKey, token *PageToken, bind func(any) string) (string, error) {
	err := ValidateCursor(token, keys)
	if err != nil {
		return "", err
	}
	predicate, err := seekPredicate(d, keys, token, bind)
	return predicate, err
}

// seekPredicate renders "rows strictly after the token" in the walk order.
// Keys that all walk one direction, none nullable and no value NULL, take a
// row-value comparison, (key_0, …, key_n) > (v_0, …, v_n), which every
// dialect has (SQLite from 3.15.0, below the release quarry supports) and
// which seeks an index on the keys to the cursor's row; led by a key that is
// no bare column (bareColumn), it also bounds key_0 on its own. Others take
// the lexicographic expansion, OR over depth i of (key_0 = v_0 AND … AND
// key_i after v_i), NULL-aware. bind binds one value and returns its
// placeholder; every non-null token value is bound once and its placeholder
// reused across depths. A boundary the database reads as NULL, a float's
// NaN or a decimal's NaN or infinity on SQLite, is a NULL boundary
// (readsAsNull); a number path's decimal text is read as the dialect
// compares the member (pathNumberBound). Each bound binds as the dialect
// binds a value of its key's column (Dialect.param).
func seekPredicate(d Dialect, keys []CursorKey, token *PageToken, bind func(any) string) (string, error) {
	b, err := bindSeek(d, keys, token, bind)
	if err != nil {
		return "", err
	}
	seek := seekFrom(d, keys, token.Reverse, b)
	return seek, nil
}

// seekBounds is a cursor's boundary on a keyset, bound once for every
// predicate that seeks from it (seekFrom, sortSplit.seek): each key's value,
// nil where the database reads it as NULL (readsAsNull), and each non-null
// value's placeholder as the key's values compare, a decimal's through
// Dialect.DecimalOrder, a network value's through Dialect.networkOrder, an
// enum's label through Dialect.enumOrder and a number path's as
// pathNumberBound reads it, NaN not ordered last.
type seekBounds struct {
	values []any
	bounds []string
}

// bindSeek binds token's non-null values, in key order, each as the dialect
// binds a value of its key's column (Dialect.param), a number path's as its
// member's decimal text (KeyValue): bind binds one value and returns its
// placeholder. A value the dialect cannot bind is an invalid cursor (E2082).
func bindSeek(d Dialect, keys []CursorKey, token *PageToken, bind func(any) string) (seekBounds, error) {
	b := seekBounds{values: make([]any, len(keys)), bounds: make([]string, len(keys))}
	for i, k := range keys {
		v := token.Fields[i].Value
		if d.readsAsNull(k.DataType, v) {
			v = nil
		}
		b.values[i] = v
		if v == nil {
			continue
		}
		t := core.TypeInfo{Type: k.DataType, NumberKind: k.NumberKind}
		if k.numberPath() {
			t = core.TypeInfo{Type: core.FieldTypeDecimal}
		}
		param, err := d.param(t, v)
		if err != nil {
			err = core.NewError(ECodeInvalidCursor, fmt.Sprintf("invalid cursor value for field %q", k.Name), core.WithCause(err))
			return seekBounds{}, err
		}
		ph := bind(param)
		switch {
		case k.DataType == core.FieldTypeDecimal:
			ph = d.decimalOrder(DecimalParam(ph))
		case networkKey(k):
			ph = d.networkOrder(ph, k.DataType)
		case enumKey(k):
			ph = d.enumOrder(ph, k.Enum)
		case k.numberPath():
			ph = d.pathNumberBound(ph)
		}
		b.bounds[i] = ph
	}
	return b, nil
}

// seekFrom renders the predicate holding the rows strictly after the
// boundary b in the walk order of keys, walked backwards when reverse is
// set (seekPredicate).
func seekFrom(d Dialect, keys []CursorKey, reverse bool, b seekBounds) string {
	values := b.values
	phs := make([]string, len(keys))
	native := len(keys) > 1
	for i, k := range keys {
		if values[i] != nil {
			phs[i] = k.nanLast(d, b.bounds[i])
		}
		matched := k.Nullable || values[i] == nil || effectiveDirection(k, reverse) != effectiveDirection(keys[0], reverse)
		if matched {
			native = false
		}
	}
	if native {
		exprs := make([]string, len(keys))
		for i, k := range keys {
			// Only a bare column is left for the dialect to place the
			// collation: an expression may carry its own, which on SQLite
			// outranks the operand's.
			if codePointKey(k) && bareColumn(d, k) {
				exprs[i], phs[i] = d.codePointPair(keyValue(d, k), phs[i])
				continue
			}
			exprs[i] = keyExpr(d, k)
		}
		op := ">"
		direction := effectiveDirection(keys[0], reverse)
		if direction == SortDesc {
			op = "<"
		}
		seek := "(" + strings.Join(exprs, ", ") + ") " + op + " (" + strings.Join(phs, ", ") + ")"
		if bareColumn(d, keys[0]) {
			return seek
		}
		// SQLite seeks a row value's index only from a bare leading column;
		// led by an expression, such as a decimal's parse_decimal_key, the
		// comparison scans the index, and so does the OR expansion over
		// three keys or more. The row value implies the bound, which an
		// index on the expression seeks on every dialect.
		s := "(" + exprs[0] + " " + op + "= " + phs[0] + " AND " + seek + ")"
		return s
	}

	var branches []string
	for i, k := range keys {
		after := afterExpr(keyExpr(d, k), k.Nullable, values[i], phs[i], effectiveDirection(k, reverse))
		if after == "" {
			continue // nothing orders after a NULL boundary on this key
		}
		parts := make([]string, 0, i+1)
		for j := range i {
			if values[j] == nil {
				parts = append(parts, keyValue(d, keys[j])+" IS NULL")
			} else {
				parts = append(parts, keyExpr(d, keys[j])+" = "+phs[j])
			}
		}
		parts = append(parts, after)
		branches = append(branches, "("+strings.Join(parts, " AND ")+")")
	}
	if len(branches) == 0 {
		return "1=0"
	}
	s := "(" + strings.Join(branches, " OR ") + ")"
	return s
}

// readsAsNull reports false: float8 and numeric hold NaN and the
// infinities, NaN after +Infinity and equal to NaN.
func (PostgresDialect) readsAsNull(t core.FieldType, v any) bool {
	readsAsNull := pgReadsAsNull(t, v)
	return readsAsNull
}

func pgReadsAsNull(core.FieldType, any) bool { return false }

// param is v, a value of a column of type t, as its canonical text
// (pgParam), which the column's type reads in every query mode; a value of
// a type with no scalar text is bound as it is.
func (PostgresDialect) param(t core.TypeInfo, v any) (any, error) {
	param, err := pgColumnParam(t, v)
	return param, err
}

func pgColumnParam(t core.TypeInfo, v any) (any, error) {
	if !core.IsKeyType(t.Type) {
		return v, nil
	}
	columnParam, err := pgParam(t, v)
	return columnParam, err
}

// param is v itself: SQLite's driver binds a column's canonical value as it
// is, and the column's affinity compares it.
func (SQLiteDialect) param(_ core.TypeInfo, v any) (any, error) { return v, nil }

// readsAsNull reports a float's NaN, which SQLite stores as NULL, and a
// decimal key's NaN or infinity: a decimal column holds a number literal,
// and parse_decimal reads any other text as NULL.
func (SQLiteDialect) readsAsNull(t core.FieldType, v any) bool {
	f, isFloat := v.(float64)
	readsAsNull := (isFloat && math.IsNaN(f)) || (t == core.FieldTypeDecimal && core.NonFinite(t, v))
	return readsAsNull
}

// pathNumberBound reads the bound through DecimalOrder: a number member
// orders as numeric, exactly.
func (d PostgresDialect) pathNumberBound(ph string) string {
	pathNumberBound := pgPathNumberBound(d, ph)
	return pathNumberBound
}

func pgPathNumberBound(d postgresFamily, ph string) string {
	pathNumberBound := d.decimalOrder(DecimalParam(ph))
	return pathNumberBound
}

// pathNumberBound casts the bound AS NUMERIC: an INTEGER where its text is
// one within 64 bits, otherwise the REAL nearest it, as json_extract reads
// a number member.
func (SQLiteDialect) pathNumberBound(ph string) string {
	pathNumberBound := "CAST(" + ph + " AS NUMERIC)"
	return pathNumberBound
}

// afterExpr is "expr orders strictly after v" in direction dir, with NULL
// greatest; "" means no value orders after v.
func afterExpr(expr string, nullable bool, v any, ph string, dir SortDirection) string {
	if dir == SortAsc {
		if v == nil {
			return ""
		}
		if nullable {
			s := "(" + expr + " > " + ph + " OR " + expr + " IS NULL)"
			return s
		}
		s := expr + " > " + ph
		return s
	}
	if v == nil {
		s := expr + " IS NOT NULL"
		return s
	}
	s := expr + " < " + ph
	return s
}

// ValidateCursor rejects a token whose field list disagrees with the active
// keyset: a cursor minted under one sort must not be replayed under
// another. Values must match each key's type, numeric range and
// nullability. On success values are normalized in place; on failure the
// token is unchanged. Keys without scalar schema metadata (including custom
// scalar marshalers) are checked only for a canonical scalar and nullability.
func ValidateCursor(token *PageToken, keys []CursorKey) error {
	mismatch := token == nil || len(token.Fields) != len(keys) || len(keys) == 0
	if !mismatch {
		for i, f := range token.Fields {
			if f.Name != keys[i].Name || f.Direction != keys[i].Direction {
				mismatch = true
				break
			}
		}
	}
	if mismatch {
		err := core.NewError(ECodeInvalidCursor, "cursor does not match the active sort")
		return err
	}
	values := make([]any, len(keys))
	for i, k := range keys {
		v, err := cursorKeyValue(k, token.Fields[i].Value)
		if err != nil {
			err = core.NewError(ECodeInvalidCursor, fmt.Sprintf("invalid cursor value for field %q", k.Name),
				core.WithCause(err))
			return err
		}
		values[i] = v
	}
	for i, v := range values {
		token.Fields[i].Value = v
	}
	return nil
}

// cursorKeyValue is a token's value for key k, normalized as a value k's
// column holds (core.NormalizeStored): a float column's NaN or infinity,
// on which a page may end, is kept, and an integer above int64, which no
// column holds (core.ErrIntegerBeyondStorage), is an error.
func cursorKeyValue(k CursorKey, raw any) (any, error) {
	v, err := CursorValue(raw)
	switch {
	case err != nil:
		return nil, err
	case v == nil:
		if !k.Nullable {
			err = errors.New("null is not allowed")
			return nil, err
		}
		return nil, nil
	case k.numberPath():
		// An earlier release's token carries an int64 or float64: it resumes.
		var scalar any
		scalar, err = core.NormalizeScalar(core.FieldTypeDecimal, reflect.Invalid, v)
		return scalar, err
	}
	v, err = core.NormalizeStored(k.DataType, k.NumberKind, v)
	if err != nil {
		return nil, err
	}
	if k.DataType == core.FieldTypeInt {
		// No row holds the bound, so quarry minted no cursor with it.
		err = core.StoredInteger(v)
		if err != nil {
			return nil, err
		}
	}
	text, isText := v.(string)
	if !isText {
		return v, nil
	}
	err = core.CheckText(text)
	if err != nil {
		return nil, err
	}
	return text, nil
}

// --- Tokens ---

// CursorField is one keyset component of a PageToken: the API sort-field
// name, the boundary row's canonical value (see CursorValue), and the
// presentation direction.
type CursorField struct {
	Name      string        `msgpack:"n" json:"name"`
	Value     any           `msgpack:"v" json:"value"`
	Direction SortDirection `msgpack:"d" json:"direction"`
}

// PageToken encodes a composite keyset cursor position. The field list
// mirrors the effective keyset; Reverse marks a backward seek (a page's
// start cursor).
type PageToken struct {
	Fields  []CursorField `msgpack:"f" json:"fields"`
	Reverse bool          `msgpack:"r,omitempty" json:"reverse,omitempty"`
}

// cursorGeneration versions the quarry cursor wire format. Generation 3:
// canonical scalar values and the NULL / reverse seek model.
//
// A release reads its own generation only. DecodeCursor answers a token of
// any other generation with E2082 "unsupported cursor version", whatever the
// token holds, and the client starts again from the first page. A token of
// this generation is held to PageToken's and CursorField's members exactly: a
// member neither declares is E2082 "invalid cursor data", and a member it
// lacks decodes as the zero value. Adding, removing or retyping a member of
// either is therefore a format change and takes a new generation. Without
// one, during a rolling deploy a replica on the older release refuses the
// newer release's cursors as malformed, or misreads them. A member's value
// an older release refuses changes no member: that release answers the
// token with E2082 and the client starts again, as it would from a
// generation the release does not read, while every other token still
// resumes. A float key's NaN or infinity, which a release that predates
// carrying them refuses to decode, is "invalid cursor data"; a number
// path's decimal text, which a release that predates it refuses for the
// key, is "invalid cursor value for field".
const cursorGeneration uint32 = 3

// maxCursorLen bounds a cursor both ways: DecodeCursor rejects a longer
// token before decoding, and EncodeCursor refuses to mint one, so the server
// never hands out a cursor its next request would reject. Tokens carry a
// handful of scalars and ride in a query string.
const maxCursorLen = 4096

// EncodeCursor encodes a PageToken to an opaque base64url token. Values
// must already be canonical. A token over the decode limit is E2065.
func EncodeCursor(token *PageToken) (string, error) {
	if token == nil {
		return "", nil
	}
	cur, err := cursor.Encode(*token, cursor.WithGeneration(cursorGeneration))
	if err != nil {
		err = fmt.Errorf("encoding cursor: %w", err)
		return "", err
	}
	if len(cur) > maxCursorLen {
		names := make([]string, len(token.Fields))
		for i, f := range token.Fields {
			names[i] = f.Name
		}
		err = core.NewError(ECodeCursorTooLarge, fmt.Sprintf("the sort values at this page boundary (%s) encode to a %d-byte cursor, over the %d-byte limit; sort by a shorter field", strings.Join(names, ", "), len(cur), maxCursorLen))
		return "", err
	}
	return cur, nil
}

// DecodeCursor decodes an opaque cursor to a PageToken whose values are
// canonical (see CursorValue); a token carrying any other value type is
// rejected as malformed.
func DecodeCursor(encoded string) (*PageToken, error) {
	invalid := func(msg string, cause error) error {
		err := core.NewError(ECodeInvalidCursor, msg, core.WithCause(cause))
		return err
	}
	if encoded == "" {
		err := invalid("cursor is empty", nil)
		return nil, err
	}
	if len(encoded) > maxCursorLen {
		err := invalid("cursor is too long", nil)
		return nil, err
	}
	token, err := cursor.Decode[PageToken](
		encoded,
		cursor.ExpectGeneration(cursorGeneration),
	)
	if err != nil {
		msg := "invalid cursor data"
		if errors.Is(err, cursor.ErrCursorGeneration) {
			msg = "unsupported cursor version"
		}
		err = invalid(msg, err)
		return nil, err
	}
	for i, f := range token.Fields {
		switch f.Value.(type) {
		case nil, string, bool, float64, float32,
			int, int8, int16, int32, int64,
			uint, uint8, uint16, uint32, uint64:
		default:
			err = invalid("invalid cursor data", fmt.Errorf("field %q holds %s", f.Name, gowalker.TypeText(reflect.TypeOf(f.Value))))
			return nil, err
		}
		v, err := CursorValue(f.Value)
		if err != nil {
			err = invalid("invalid cursor data", err)
			return nil, err
		}
		token.Fields[i].Value = v
	}
	pageToken := &token
	return pageToken, nil
}

// --- Pages ---

// Page is the list-response envelope, with cursor metadata and optional
// relation and facet projections. Its JSON members are flat.
type Page[T any] struct {
	// Items are the page's rows in presentation order. NewPage never leaves
	// it nil, so a page with no rows encodes "items":[], as a client reading
	// an array expects.
	Items    []T      `json:"items"`
	PageInfo PageInfo `json:"page_info"`

	// Relations holds projected M2M relation IDs grouped by owner PK,
	// keyed by include-field name, when the request asked for `include`
	// projections.
	Relations map[string]map[string][]string `json:"_relations,omitempty"`
	// Truncated names, per include field, the owners whose related IDs
	// were cut at the per-owner cap (IncludeRows.Truncated).
	Truncated map[string][]string `json:"_truncated,omitempty"`
	// Expanded holds, per expanded relation field, the related rows the
	// relation's Relations name, each by its key's text as Relations names
	// it, when the request asked to `expand` the relation. Each row is the
	// related resource's, as it encodes under the relation's field mask.
	Expanded map[string]map[string]any `json:"_expanded,omitempty"`
	// Facets counts the matched population by each requested facet field
	// (FacetMap), when the request asked for `facets`.
	Facets map[string][]FacetBucket `json:"facets,omitempty"`
}

// NewPage builds a Page from rows fetched with a Build result's query:
// up to limit+1 rows in query order. It truncates to limit, restores
// presentation order after a backward seek, derives has_next_page /
// has_prev_page, and mints start and end cursors. value resolves a key's
// value from a row by row column (e.g. CursorValueByTag with the "db" tag).
// A cursor that cannot be minted is an error — a page that reports more
// rows but carries no cursor strands the client. An empty page, from nil
// rows or none, has empty non-nil Items and reports neither direction: it
// has no row to mint a cursor from, so a client whose cursor outlived its
// rows starts again from the first page. A limit below 1 is an error: a
// page holds at least one row, and the query fetched limit+1.
func NewPage[T any](items []T, limit int, plan CursorPlan, value func(item T, column string) (any, error)) (*Page[T], error) {
	if limit < 1 {
		err := fmt.Errorf("building page: limit %d is below 1", limit)
		return nil, err
	}
	if len(items) == 0 {
		// A query that matches nothing leaves its rows nil.
		empty := &Page[T]{Items: []T{}}
		return empty, nil
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	if plan.Reverse {
		items = slices.Clone(items)
		slices.Reverse(items)
	}

	page := &Page[T]{}
	page.Items = items
	if plan.Reverse {
		page.PageInfo.HasPrevPage = hasMore
		page.PageInfo.HasNextPage = true // the backward seek started from a later page
	} else {
		page.PageInfo.HasNextPage = hasMore
		page.PageInfo.HasPrevPage = plan.HasCursor
	}
	if page.PageInfo.HasNextPage {
		last := items[len(items)-1]
		cur, err := mintCursor(plan, false, func(col string) (any, error) {
			v, err := value(last, col)
			return v, err
		})
		if err != nil {
			err = fmt.Errorf("building end cursor: %w", err)
			return nil, err
		}
		page.PageInfo.EndCursor = cur
	}
	if page.PageInfo.HasPrevPage {
		first := items[0]
		cur, err := mintCursor(plan, true, func(col string) (any, error) {
			v, err := value(first, col)
			return v, err
		})
		if err != nil {
			err = fmt.Errorf("building start cursor: %w", err)
			return nil, err
		}
		page.PageInfo.StartCursor = cur
	}
	return page, nil
}

func mintCursor(plan CursorPlan, reverse bool, get func(string) (any, error)) (Cursor, error) {
	token, err := plan.Token(reverse, get)
	if err != nil {
		return "", err
	}
	s, err := EncodeCursor(token)
	if err != nil {
		return "", err
	}
	text := Cursor(s)
	return text, nil
}

// CursorValueByTag extracts a struct field value by matching a struct tag,
// for use as NewPage's value function (tagKey "db", tagValue the row
// column). Fields promoted from embedded structs match too. Returns an
// error if no field matches.
func CursorValueByTag(entity any, tagKey, tagValue string) (any, error) {
	rv := reflect.ValueOf(entity)
	kind := rv.Kind()
	if kind == reflect.Pointer {
		if rv.IsNil() {
			err := fmt.Errorf("cursor: entity is nil")
			return nil, err
		}
		rv = rv.Elem()
	}
	walk, err := core.StructFieldsOf(rv.Type(), core.JSONTagKey, tagKey)
	if err != nil {
		err = fmt.Errorf("cursor: %w", err)
		return nil, err
	}
	f, ok := walk.ColumnTagged(tagValue)
	if !ok {
		err = fmt.Errorf("cursor: no field with tag %s=%q", tagKey, tagValue)
		return nil, err
	}
	fv, err := f.Value(rv)
	if err != nil {
		err = fmt.Errorf("cursor: %w", err)
		return nil, err
	}
	cursorValueByTag := fv.Interface()
	return cursorValueByTag, nil
}

// ReverseDirection returns the opposite sort direction.
func ReverseDirection(d SortDirection) SortDirection {
	if d == SortDesc {
		return SortAsc
	}
	return SortDesc
}
