package filter

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// storedCanonical reports a key type whose stored value is its canonical
// value on every backend: its columns compare, order and cast to text as
// its keys do, so a statement reads them as they are. A database enum's
// labels order by position, not as their text does.
func storedCanonical(t core.TypeInfo) bool {
	if t.Enum != nil {
		return false
	}
	switch t.Type {
	case core.FieldTypeString, core.FieldTypeUUID, core.FieldTypeInt:
		return true
	}
	return false
}

// keyField is a key column, read as expr, typed t.
func keyField(name, expr string, t core.TypeInfo) *FieldSchema {
	field := &FieldSchema{ExternalName: name, Column: name, Expr: expr, DataType: t.Type, NumberKind: t.NumberKind, Enum: t.Enum}
	return field
}

// keyOperand is what a key column, read as field f, compares by: the
// operand a filter's equality on f compares — a decimal through
// Dialect.DecimalOrder, so "1.50" meets 1.5, and a date by its calendar
// day — FieldExpr otherwise. Joins, key sets and memberships compare both
// sides through it, as filters compare a field with its value.
func keyOperand(d Dialect, f *FieldSchema) string {
	if f.DataType == core.FieldTypeDecimal {
		operand := d.DecimalOrder(fieldDecimal(d, f))
		return operand
	}
	operand := FieldExpr(d, f)
	return operand
}

// KeyOperand renders what a key column, read as expr and typed t, compares
// by (keyOperand).
func (d PostgresDialect) KeyOperand(expr string, t core.TypeInfo) string {
	operand := pgKeyOperand(d, expr, t)
	return operand
}

func pgKeyOperand(d postgresFamily, expr string, t core.TypeInfo) string {
	operand := keyOperand(d, keyField("", expr, t))
	return operand
}

// KeyOperand renders what a key column, read as expr and typed t, compares
// by (keyOperand).
func (d SQLiteDialect) KeyOperand(expr string, t core.TypeInfo) string {
	operand := keyOperand(d, keyField("", expr, t))
	return operand
}

// EquatedKey is c.Expr: PostgreSQL compares any two key columns it holds
// as it resolves their types' equality.
func (PostgresDialect) EquatedKey(c, _ core.KeyColumn, _ core.TypeInfo) (string, error) {
	return c.Expr, nil
}

// EquatedKey is c.Expr: SQLite compares any two values.
func (SQLiteDialect) EquatedKey(c, _ core.KeyColumn, _ core.TypeInfo) (string, error) {
	return c.Expr, nil
}

// equatedOperands are what key columns left and right, typed t, compare by
// where a statement equates them: each read as the dialect reads it
// against the other (Dialect.EquatedKey), as a filter compares t
// (keyOperand).
func equatedOperands(d Dialect, left, right core.KeyColumn, t core.TypeInfo) (string, string, error) {
	l, err := d.EquatedKey(left, right, t)
	if err != nil {
		return "", "", err
	}
	r, err := d.EquatedKey(right, left, t)
	if err != nil {
		return "", "", err
	}
	lo := keyOperand(d, keyField(left.Column, l, t))
	ro := keyOperand(d, keyField(right.Column, r, t))
	return lo, ro, nil
}

// equated is "left = right", key columns typed t compared as the two are
// equated (equatedOperands).
func equated(d Dialect, left, right core.KeyColumn, t core.TypeInfo) (string, error) {
	l, r, err := equatedOperands(d, left, right, t)
	if err != nil {
		return "", err
	}
	term := l + " = " + r
	return term, nil
}

// keyColumnsOn are a key's columns as a statement reads them: columns of
// table, the table as the catalog knows it, each qualified by alias.
type keyColumnsOn struct {
	table, alias string
	columns      []string
}

// column is k's i-th column.
func (k keyColumnsOn) column(d Dialect, i int) core.KeyColumn {
	c := core.KeyColumn{Table: k.table, Column: k.columns[i], Expr: qualified(d, k.alias, k.columns[i])}
	return c
}

// keyValueText renders a key column, read as expr and typed t, as its
// canonical text (core.CanonicalText): a string, UUID or integer column's
// text, a network value's display form (ReadColumn), and otherwise the text
// a terms facet keys the value by (termsKeyExpr).
func keyValueText(d Dialect, expr string, t core.TypeInfo) string {
	switch t.Type {
	case core.FieldTypeString, core.FieldTypeUUID, core.FieldTypeInt:
		valueText := d.textKey(expr)
		return valueText
	case core.FieldTypeInet, core.FieldTypeCIDR:
		valueText := d.textKey(d.ReadColumn(expr, t.SQLType))
		return valueText
	}
	valueText := termsKeyExpr(keyField("", expr, t), d)
	return valueText
}

// KeyOrder renders what orders a key column, read as expr and typed t, in
// CompareKeyValues' order on every dialect: the keyset's order (text by
// code point, decimals through Dialect.DecimalOrder, a date by its
// calendar day, an inet or cidr as core.NetworkKey orders it, a database
// enum's labels by position), so a key walks and locks in one order. An
// interval, which no key holds (core.ErrIntervalKey), orders by value
// (Dialect.intervalOrder), as CompareKeyValues orders it. A statement that
// locks rows in key order orders by it, so its order and a sort in Go
// agree.
func KeyOrder(d Dialect, expr string, t core.TypeInfo) string {
	if t.Type == core.FieldTypeInterval {
		keyOrder := d.intervalOrder(intervalColumn(expr))
		return keyOrder
	}
	k := CursorKey{Expr: expr, DataType: t.Type, NumberKind: t.NumberKind, Enum: t.Enum}
	keyOrder := keyExpr(d, k)
	return keyOrder
}

// correlation equates the key columns of left with those of right position
// by position, each typed by types and compared as the two are equated
// (equated): a key of several columns correlates as all of its columns.
func correlation(d Dialect, left, right keyColumnsOn, types []core.TypeInfo) (string, error) {
	terms := make([]string, len(left.columns))
	for i := range left.columns {
		term, err := equated(d, left.column(d, i), right.column(d, i), types[i])
		if err != nil {
			return "", err
		}
		terms[i] = term
	}
	correlated := strings.Join(terms, " AND ")
	return correlated, nil
}

// keySetOn is a key set's columns, each read as read renders it, and its keys
// with each value normalized as its column's type (core.NormalizeKey).
type keySetOn struct {
	table  string
	fields []*FieldSchema
	keys   []core.Key
}

// aliasColumns reads a column as qualified by alias, or bare without one.
func aliasColumns(d Dialect, alias string) func(column string) string {
	columns := func(column string) string {
		columns := columnSQL(d, alias, column, "")
		return columns
	}
	return columns
}

func newKeySet(table string, read func(column string) string, columns []string, types []core.TypeInfo, keys []core.Key) (keySetOn, error) {
	if len(columns) == 0 || len(types) != len(columns) {
		err := fmt.Errorf("key set on %s types %d of its %d columns", table, len(types), len(columns))
		return keySetOn{}, err
	}
	fields := make([]*FieldSchema, len(columns))
	for i, c := range columns {
		if !core.IsKeyType(types[i].Type) {
			err := fmt.Errorf("key set on %s: column %s is %s; a key set compares scalar columns", table, c, types[i].Type)
			return keySetOn{}, err
		}
		fields[i] = keyField(c, read(c), types[i])
		fields[i].stored = ColumnRef{Table: table, Column: c}
	}
	normalized := make([]core.Key, len(keys))
	for i, k := range keys {
		n, err := core.NormalizeKey(types, k)
		if err != nil {
			valueErr, ok := errors.AsType[*core.KeyValueError](err)
			if !ok {
				err = fmt.Errorf("key set on %s: key %d: %w", table, i, err)
				return keySetOn{}, err
			}
			err = fmt.Errorf("key set on %s: key %d: column %s: %w", table, i, columns[valueErr.Index], valueErr.Err)
			return keySetOn{}, err
		}
		for c, f := range fields {
			err = storedIntegers(f, n[c])
			if err != nil {
				err = fmt.Errorf("key set on %s: key %d: %w", table, i, err)
				return keySetOn{}, err
			}
		}
		normalized[i] = n
	}
	set := keySetOn{table: table, fields: fields, keys: normalized}
	return set, nil
}

// row is the set's columns as compared (keyOperand): one column's operand,
// several columns' parenthesized row value.
func (s keySetOn) row(d Dialect) string {
	operands := make([]string, len(s.fields))
	for i, f := range s.fields {
		operands[i] = keyOperand(d, f)
	}
	if len(operands) == 1 {
		row := operands[0]
		return row
	}
	row := "(" + strings.Join(operands, ", ") + ")"
	return row
}

// position is the set's keys' values in column i.
func (s keySetOn) position(i int) []any {
	out := make([]any, len(s.keys))
	for k, key := range s.keys {
		out[k] = key[i]
	}
	return out
}

// KeyIn renders the key columns of table, each qualified by alias and
// typed by types, as a row IN keys — NOT IN when member is false — the
// keys bound as one parameter per column whatever their number. A column
// and each key's value compare as a filter compares the column's type
// (keyOperand): a decimal by value, a date by its calendar day. One column
// compares `= ANY` its keys, bound as `$in` binds them (pgSetParam);
// several read the keys back as rows of their columns alone
// (keySetOn.pgRows), so each position takes its column's type and the key
// index serves the semi-join.
func (d PostgresDialect) KeyIn(table, alias string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	keyIn, err := pgKeyIn(d, table, alias, columns, types, keys, member, bind)
	return keyIn, err
}

func pgKeyIn(d postgresFamily, table, alias string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	keyIn, err := d.keyIn(table, aliasColumns(d, alias), columns, types, keys, member, bind)
	return keyIn, err
}

// keyIn is KeyIn with each column read as read renders it. table, which
// may name its schema, types the keys of several columns.
func (d PostgresDialect) keyIn(table string, read func(column string) string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	keyIn, err := pgKeyInRead(d, table, read, columns, types, keys, member, bind)
	return keyIn, err
}

func pgKeyInRead(d postgresFamily, table string, read func(column string) string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	s, err := newKeySet(table, read, columns, types, keys)
	if err != nil {
		return "", err
	}
	if len(s.fields) == 1 {
		param, err := pgSetParam(d, s.fields[0], s.position(0), bind)
		if err != nil {
			err = fmt.Errorf("key set on %s: %w", table, err)
			return "", err
		}
		if member {
			keyInRead := s.row(d) + " = ANY(" + param + ")"
			return keyInRead, nil
		}
		keyInRead := s.row(d) + " <> ALL(" + param + ")"
		return keyInRead, nil
	}
	rows, err := s.pgRows(d, "k", columns, bind)
	if err != nil {
		return "", err
	}
	selected := make([]string, len(s.fields))
	for i, f := range s.fields {
		selected[i] = keyOperand(d, keyField(f.ExternalName, qualified(d, "k", f.ExternalName), types[i]))
	}
	keyInRead := s.row(d) + keyInKeyword(member) + "(SELECT " + strings.Join(selected, ", ") + " FROM " + rows + ")"
	return keyInRead, nil
}

// pgRows reads the set's keys back as rows of alias holding a column per
// key column, under names: each column's values one array parameter typed
// as the column (pgColumnTyped), unnested in step. No other column of the
// table is read back, so no other column reaches the statement's scope.
func (s keySetOn) pgRows(d Dialect, alias string, names []string, bind func(any) string) (string, error) {
	arrays, quoted := make([]string, len(s.fields)), make([]string, len(s.fields))
	for i, f := range s.fields {
		array, err := pgColumnArray(f, s.position(i))
		if err != nil {
			err = fmt.Errorf("key set on %s: %w", s.table, err)
			return "", err
		}
		arrays[i], err = pgColumnTyped(d, s.table, f.ExternalName, bind(array), true)
		if err != nil {
			return "", err
		}
		quoted[i] = d.QuoteIdent(names[i])
	}
	pgRows := "unnest(" + strings.Join(arrays, ", ") + ") AS " + d.QuoteIdent(alias) + "(" + strings.Join(quoted, ", ") + ")"
	return pgRows, nil
}

// pgColumnTyped is param typed as column of table, or with array as an
// array of the column's values: PostgreSQL infers the parameter's type
// from a NULL of the column, `COALESCE(param, (NULL::<table>).<column>)`.
// It is the column's own type exactly, a domain, an enum or citext among
// them, which neither a key's Go type nor a cast from its field type
// names. No row of table is populated (jsonb_populate_recordset), which
// would run every other column's input as well, and fail on a NOT NULL
// domain the row leaves out before any default applies.
func pgColumnTyped(d Dialect, table, column, param string, array bool) (string, error) {
	null := "(NULL::" + quoteTable(d, table) + ")." + d.QuoteIdent(column)
	// CockroachDB cannot decode a domain parameter. Infer from its base
	// type; the destination column still applies the domain's constraints.
	null, err := d.AssignedParam(table, column, null)
	if err != nil {
		return "", err
	}
	if array {
		null = "ARRAY[" + null + "]"
	}
	columnTyped := "COALESCE(" + param + ", " + null + ")"
	return columnTyped, nil
}

// pgColumnArray is members, values of f, as one array literal (pgTextArray)
// of the texts f's scalar parameter binds them as (pgValueText), which a
// parameter typed as an array of the column binds (pgColumnTyped, or the
// operand of `= ANY`): the column's input reads each text whatever type
// stores the field (a date in a text column), where pgx encodes a typed Go
// value only into its own type's column, and reads a member as the value
// an `$eq` of it compares. A float32 member is its value widened, as
// float32 0.1 is the double 0.10000000149011612, not its shortest float32
// text ("0.1"), which double precision reads as another number.
func pgColumnArray(f *FieldSchema, members []any) (string, error) {
	t := core.TypeInfo{Type: f.DataType, NumberKind: f.NumberKind}
	array, err := pgTextArray(t, members)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return "", err
	}
	return array, nil
}

// pgSetParam binds a set's members, values of f, as the array `= ANY`
// compares f's operand with: their parameter texts (pgColumnArray), which
// PostgreSQL types as an array of the operand's own type, so the column's
// input reads each member whatever type stores the field (a date in a text
// column), as a scalar comparison's canonical value is read. An interval's
// texts are read as what compares them by value (intervalArrayOrder), and
// any other type's as the dialect must be told it is typed (castArray).
func pgSetParam(d postgresFamily, f *FieldSchema, members []any, bind func(any) string) (string, error) {
	array, err := pgColumnArray(f, members)
	if err != nil {
		return "", err
	}
	if f.DataType == core.FieldTypeInterval {
		set := d.intervalArrayOrder(intervalParam(bind(array)))
		return set, nil
	}
	param, err := d.castArray(f, bind(array))
	if err != nil {
		return "", err
	}
	return param, nil
}

// KeyIn renders the key columns of table, each qualified by alias and
// typed by types, as a row IN keys — NOT IN when member is false — the
// keys bound as one JSON parameter whatever their number, read back by
// json_each. A column and each key's value compare as a filter compares
// the column's type (keyOperand): a decimal through DecimalOrder on both
// sides, a date by its calendar day. An unsigned key past SQLite's signed
// integers is refused.
func (d SQLiteDialect) KeyIn(table, alias string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	keyIn, err := d.keyIn(table, aliasColumns(d, alias), columns, types, keys, member, bind)
	return keyIn, err
}

// keyIn is KeyIn with each column read as read renders it.
func (d SQLiteDialect) keyIn(table string, read func(column string) string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error) {
	s, err := newKeySet(table, read, columns, types, keys)
	if err != nil {
		return "", err
	}
	arr, err := s.sqliteArray()
	if err != nil {
		return "", err
	}
	members := s.sqliteMembers("value")
	operands := make([]string, len(s.fields))
	for i, f := range s.fields {
		operands[i] = sqliteSetOperand(d, f, members[i])
	}
	keyIn := s.row(d) + keyInKeyword(member) + "(SELECT " + strings.Join(operands, ", ") + " FROM json_each(" + bind(arr) + "))"
	return keyIn, nil
}

// sqliteArray is the set's keys as the JSON array SQLite reads back by
// json_each, each member held as its column holds it (sqliteSetMembers):
// one column's members, or for several each key's array of them.
func (s keySetOn) sqliteArray() (string, error) {
	positions := make([][]any, len(s.fields))
	for i, f := range s.fields {
		values, err := sqliteSetMembers(f, s.position(i))
		if err != nil {
			err = fmt.Errorf("key set on %s: %w", s.table, err)
			return "", err
		}
		positions[i], _ = core.AnySlice(values)
	}
	var doc any = positions[0]
	if len(s.fields) > 1 {
		rows := make([][]any, len(s.keys))
		for k := range s.keys {
			rows[k] = make([]any, len(s.fields))
			for i := range s.fields {
				rows[k][i] = positions[i][k]
			}
		}
		doc = rows
	}
	arr, err := json.Marshal(doc)
	if err != nil {
		err = fmt.Errorf("key set on %s: %w", s.table, err)
		return "", err
	}
	sqliteArray := string(arr)
	return sqliteArray, nil
}

// sqliteMembers are each column's member of a key json_each reads from
// sqliteArray as value (sqliteArrayMembers).
func (s keySetOn) sqliteMembers(value string) []string {
	members := sqliteArrayMembers(value, len(s.fields))
	return members
}

// sqliteArrayMembers are each of a key's n columns' member, json_each
// reading the key from a JSON array as value, each an expression of no
// affinity, as a bound parameter is (sqliteMember): value itself for one
// column, its elements for several, which json_extract reads.
func sqliteArrayMembers(value string, n int) []string {
	out := make([]string, n)
	if n == 1 {
		out[0] = sqliteMember(value)
		return out
	}
	for i := range n {
		out[i] = "json_extract(" + value + ", '$[" + strconv.Itoa(i) + "]')"
	}
	return out
}

// sqliteSetOperand is a set member, read as expr from its JSON array, as
// f's operand compares it (keyOperand): a decimal's canonical text through
// DecimalOrder, any other member as json_each reads it.
func sqliteSetOperand(d SQLiteDialect, f *FieldSchema, expr string) string {
	if f.DataType == core.FieldTypeDecimal {
		setOperand := d.DecimalOrder(DecimalParam(expr))
		return setOperand
	}
	return expr
}

func keyInKeyword(member bool) string {
	if member {
		return " IN "
	}
	return " NOT IN "
}

// StoredKeyValue is a key column's canonical value (core.NormalizeScalar)
// as SQLite holds it: its canonical text, a timestamp's to the nanosecond.
func (SQLiteDialect) StoredKeyValue(_ core.TypeInfo, v any) (any, error) { return v, nil }

// StoredKeyValue is a key column's canonical value (core.NormalizeScalar)
// as PostgreSQL holds it: a timestamp to the microsecond
// (core.MicrosecondTimestamp), so two timestamps PostgreSQL holds equal
// have one value. A time of day is canonical at microseconds already
// (core.ParseLocalTime).
func (PostgresDialect) StoredKeyValue(t core.TypeInfo, v any) (any, error) {
	storedKeyValue, err := pgStoredKeyValue(t, v)
	return storedKeyValue, err
}

func pgStoredKeyValue(t core.TypeInfo, v any) (any, error) {
	if t.Type != core.FieldTypeTimestamp {
		return v, nil
	}
	text, ok := v.(string)
	if !ok {
		err := fmt.Errorf("timestamp key %v is not canonical text", v)
		return nil, err
	}
	storedKeyValue, err := core.MicrosecondTimestamp(text)
	return storedKeyValue, err
}

func (PostgresDialect) pairOrder(_ core.KeyColumn, order string, _ core.TypeInfo) (string, error) {
	return order, nil
}

func (SQLiteDialect) pairOrder(_ core.KeyColumn, order string, _ core.TypeInfo) (string, error) {
	return order, nil
}

func (d CockroachDialect) pairOrder(column core.KeyColumn, order string, t core.TypeInfo) (string, error) {
	if t.Type != core.FieldTypeString || t.Enum != nil {
		return order, nil
	}
	declared, err := d.columnType(column.Table, column.Column)
	if err != nil {
		return "", err
	}
	if declared.Base == "citext" {
		return column.Expr, nil
	}
	return order, nil
}
