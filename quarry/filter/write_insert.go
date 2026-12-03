package filter

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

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

// pgRecordValue is stored, a value of a column of type t in its storage
// form (core.StorageValue), as the member of a row's object
// json_populate_recordset reads: NULL as null; a document, a geo shape or
// a column declared JSON as its JSON text (pgJSONMember); a native array
// as a JSON array of its elements' texts, which the element type's input
// reads; bytes as bytea's hex text (\x…), which bytea's input reads; and
// a scalar as its text (pgValueText) in a JSON string, which the column's
// input reads, as a bound parameter's text is read.
func pgRecordValue(stored any, t core.TypeInfo) (json.RawMessage, error) {
	if stored == nil {
		null := json.RawMessage("null")
		return null, nil
	}
	if t.Type == core.FieldTypeInt {
		err := core.StoredInteger(stored)
		if err != nil {
			return nil, err
		}
	}
	raw, isBytes := stored.([]byte)
	storedAsJSON := core.IsDocument(t.Type) || t.Type == core.FieldTypeGeo || t.SQLType.IsJSON()
	switch {
	case storedAsJSON:
		member, err := pgJSONMember(stored)
		return member, err
	case isBytes && !core.IsKeyType(t.Type):
		text := `\x` + hex.EncodeToString(raw)
		member, err := json.Marshal(text)
		return member, err
	case t.Type == core.FieldTypeArray:
		member, err := pgArrayMember(stored)
		return member, err
	case core.IsKeyType(t.Type):
		text, present, err := pgValueText(t, stored)
		if err != nil || !present {
			null := json.RawMessage("null")
			return null, err
		}
		member, err := json.Marshal(text)
		return member, err
	}
	member, err := json.Marshal(stored)
	return member, err
}

// pgJSONMember is stored, a document's storage form, as the member that
// writes it: its JSON text itself, whether a string or bytes, as a
// Valuer of a column declared JSON may write it; text that is no JSON, as
// a Valuer of a column not declared JSON may write, as a JSON string of
// it. Bytes that are no JSON text have no text the document can carry.
func pgJSONMember(stored any) (json.RawMessage, error) {
	var text []byte
	switch v := stored.(type) {
	case string:
		text = []byte(v)
	case []byte:
		text = v
	default:
		member, err := json.Marshal(stored)
		return member, err
	}
	if json.Valid(text) {
		member := json.RawMessage(text)
		return member, nil
	}
	_, isBytes := stored.([]byte)
	if isBytes {
		err := errors.New("a document's stored bytes are no JSON text, which a create's document cannot carry")
		return nil, err
	}
	member, err := json.Marshal(string(text))
	return member, err
}

// pgArrayMember is stored, a native array's storage form, its JSON text,
// as a JSON array of its elements' texts: a string as itself, a number or
// a boolean as its literal, an object or an array as its JSON text. A NULL
// element is an error, as an array parameter refuses one.
func pgArrayMember(stored any) (json.RawMessage, error) {
	text, ok := stored.(string)
	if !ok {
		err := fmt.Errorf("an array column's stored value is %s, not its JSON text", gowalker.TypeText(reflect.TypeOf(stored)))
		return nil, err
	}
	var elements []json.RawMessage
	err := json.Unmarshal([]byte(text), &elements)
	if err != nil {
		err = fmt.Errorf("an array column's stored value is no JSON array: %w", err)
		return nil, err
	}
	texts := make([]string, len(elements))
	for i, element := range elements {
		switch element[0] {
		case 'n':
			err = fmt.Errorf("array element %d is NULL, which an array parameter cannot hold", i)
			return nil, err
		case '"':
			err = json.Unmarshal(element, &texts[i])
			if err != nil {
				return nil, err
			}
		default:
			texts[i] = string(element)
		}
	}
	member, err := json.Marshal(texts)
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

// InsertRows renders rows as a VALUES list, a parameter per value, then
// exprs. Each value is in its storage form already, which is what SQLite
// binds (MarshalValue), so it is bound as it is.
func (d SQLiteDialect) InsertRows(_ string, columns []string, _ []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error) {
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
		for j, stored := range row {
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
