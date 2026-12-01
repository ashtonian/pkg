package filter

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// InsertRows reads rows back as one document, a JSON array of an object
// per row keyed by column, through json_populate_recordset over the
// table's row type: each value converted by its column's own type, so the
// statement binds one parameter and its text names the columns alone,
// whatever the rows' number (pgInsertRows).
func (d PostgresDialect) InsertRows(table string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error) {
	insertRows, err := pgInsertRows(d, table, columns, types, rows, exprs, bind)
	return insertRows, err
}

// InsertParams is one: the rows bind as one document.
func (PostgresDialect) InsertParams(int, int) int { return 1 }

// ReturnsInsertOrder reports true: an INSERT … SELECT over
// json_populate_recordset returns its rows in the document's order.
func (PostgresDialect) ReturnsInsertOrder() bool { return true }

// InsertRows is PostgresDialect.InsertRows: CockroachDB reads the same
// SQL.
func (d CockroachDialect) InsertRows(table string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error) {
	insertRows, err := pgInsertRows(d, table, columns, types, rows, exprs, bind)
	return insertRows, err
}

// InsertParams is one, as on PostgreSQL.
func (CockroachDialect) InsertParams(int, int) int { return 1 }

// ReturnsInsertOrder reports false: CockroachDB spreads an insert across
// ranges and promises no order of the rows RETURNING reports.
func (CockroachDialect) ReturnsInsertOrder() bool { return false }

// pgInsertRows renders rows as the SELECT an INSERT INTO table (columns)
// writes: the columns of json_populate_recordset(NULL::table, document),
// the document a JSON array of an object per row holding each column's
// value (pgRecordValue), and then exprs. The row type is the table's, so
// each value is read by its column's type, a domain's or an enum's
// included, as an assignment reads it. A document written to a column that
// keeps text (postgresFamily.keepsText) is its JSON text, as an update
// binds it.
func pgInsertRows(d postgresFamily, table string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error) {
	asText := make([]bool, len(columns))
	for j, column := range columns {
		keeps, err := d.keepsText(table, column)
		if err != nil {
			err = fmt.Errorf("column %s: %w", column, err)
			return "", err
		}
		asText[j] = keeps
	}
	var doc strings.Builder
	doc.WriteByte('[')
	for i, row := range rows {
		if len(row) != len(columns) {
			err := fmt.Errorf("insert row %d holds %d values for %d columns", i, len(row), len(columns))
			return "", err
		}
		if i > 0 {
			doc.WriteByte(',')
		}
		doc.WriteByte('{')
		for j, column := range columns {
			value, err := pgRecordValue(row[j], types[j])
			if err == nil && asText[j] {
				value, err = textMember(value)
			}
			if err != nil {
				err = fmt.Errorf("insert row %d: column %s: %w", i, column, err)
				return "", err
			}
			name, err := json.Marshal(column)
			if err != nil {
				return "", err
			}
			if j > 0 {
				doc.WriteByte(',')
			}
			doc.Write(name)
			doc.WriteByte(':')
			doc.Write(value)
		}
		doc.WriteByte('}')
	}
	doc.WriteByte(']')
	selected := make([]string, len(columns), len(columns)+len(exprs))
	for i, column := range columns {
		selected[i] = d.QuoteIdent(column)
	}
	selected = append(selected, exprs...)
	source := "SELECT " + strings.Join(selected, ", ") + " FROM json_populate_recordset(NULL::" + quoteTable(d, table) + ", " + bind(doc.String()) + "::json)"
	return source, nil
}

// pgRecordValue is value, of a column of type t, as the member of a row's
// object json_populate_recordset reads: a scalar's text (pgValueText) as
// a JSON string, which the column's input reads, as a bound parameter's
// text is read; a native array of scalars as a JSON array of their texts;
// a document, a geo shape or a column declared JSON as the document
// itself; a Valuer's value as its driver value's text; NULL as null. A
// Valuer whose driver value is bytes has no text the document can carry
// and is an error.
func pgRecordValue(value any, t core.TypeInfo) (json.RawMessage, error) {
	if t.Type == core.FieldTypeInt || t.Type == core.FieldTypeArray && t.Elem == core.FieldTypeInt {
		err := core.StoredInteger(value)
		if err != nil {
			return nil, err
		}
	}
	held, err := core.Deref(value)
	if err != nil {
		return nil, err
	}
	if held == nil {
		null := json.RawMessage("null")
		return null, nil
	}
	if core.IsKeyType(t.Type) {
		text, present, err := pgValueText(t, value)
		if err != nil || !present {
			null := json.RawMessage("null")
			return null, err
		}
		member, err := json.Marshal(text)
		return member, err
	}
	_, valuer := value.(driver.Valuer)
	if valuer && !t.SQLType.IsJSON() {
		member, err := pgValuerMember(value)
		return member, err
	}
	if t.Type == core.FieldTypeArray && !t.SQLType.IsJSON() {
		elem := core.TypeInfo{Type: t.Elem, NumberKind: t.NumberKind}
		if elem.Type == "" {
			elem.Type = elementType(held) // a hand-built schema naming no element type
		}
		if core.IsKeyType(elem.Type) {
			texts, err := pgArrayTexts(elem, held)
			if err != nil {
				return nil, err
			}
			member, err := json.Marshal(texts)
			return member, err
		}
	}
	member, err := json.Marshal(value)
	return member, err
}

// textMember is member, a row's member, as a column that keeps text reads
// it: a string or null as it is, anything else its JSON text as a string.
func textMember(member json.RawMessage) (json.RawMessage, error) {
	if member[0] == '"' || string(member) == "null" {
		return member, nil
	}
	text, err := json.Marshal(string(member))
	return text, err
}

// keepsText is false: PostgreSQL reads the insert's document as json,
// whose members keep their text.
func (PostgresDialect) keepsText(string, string) (bool, error) { return false, nil }

// keepsText reports whether the catalog declares column of table a text
// type, through any domain: CockroachDB reads the insert's document as
// JSONB, which re-renders a document's text.
func (d CockroachDialect) keepsText(table, column string) (bool, error) {
	declared, err := d.columnType(table, column)
	if err != nil {
		return false, err
	}
	keeps := textTypeName(declared.Base)
	return keeps, nil
}

// textTypeName reports whether base, a type as format_type names it, is
// one of text.
func textTypeName(base string) bool {
	switch base {
	case "text", "citext", "name", `"char"`:
		return true
	}
	for _, prefix := range []string{"character varying", "character", "bpchar"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

// pgValuerMember is the driver value of a Valuer, as the column's input
// reads it: its text as a JSON string.
func pgValuerMember(value any) (json.RawMessage, error) {
	v, err := driver.DefaultParameterConverter.ConvertValue(value)
	if err != nil {
		return nil, err
	}
	var text string
	switch v := v.(type) {
	case nil:
		null := json.RawMessage("null")
		return null, nil
	case string:
		text = v
	case int64:
		text = strconv.FormatInt(v, 10)
	case float64:
		text = strconv.FormatFloat(v, 'g', -1, 64)
	case bool:
		text = strconv.FormatBool(v)
	case time.Time:
		text = core.FormatTimestamp(v)
	default:
		err = fmt.Errorf("a %s Valuer's driver value is %s, which a create's document holds no text of", gowalker.TypeText(reflect.TypeOf(value)), gowalker.TypeText(reflect.TypeOf(v)))
		return nil, err
	}
	member, err := json.Marshal(text)
	return member, err
}

// InsertRows renders rows as a VALUES list, a parameter per value, each
// as its column stores it (MarshalValue), then exprs.
func (d SQLiteDialect) InsertRows(_ string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error) {
	var b strings.Builder
	b.WriteString("VALUES ")
	for i, row := range rows {
		if len(row) != len(columns) {
			err := fmt.Errorf("insert row %d holds %d values for %d columns", i, len(row), len(columns))
			return "", err
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('(')
		for j, v := range row {
			stored, err := d.MarshalValue(v, types[j])
			if err != nil {
				err = fmt.Errorf("insert row %d: column %s: %w", i, columns[j], err)
				return "", err
			}
			if j > 0 {
				b.WriteString(", ")
			}
			b.WriteString(bind(stored))
		}
		for _, expr := range exprs {
			b.WriteString(", " + expr)
		}
		b.WriteByte(')')
	}
	values := b.String()
	return values, nil
}

// InsertParams is a parameter per value.
func (SQLiteDialect) InsertParams(columns, rows int) int {
	params := columns * rows
	return params
}

// ReturnsInsertOrder reports false: SQLite documents no order of the rows
// RETURNING reports.
func (SQLiteDialect) ReturnsInsertOrder() bool { return false }
