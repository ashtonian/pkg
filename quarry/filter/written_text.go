package filter

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
)

// writtenText is a column that holds whatever text its Go type's
// driver.Valuer writes (core.TypeInfo.WritesItself), which need not be JSON
// or an array: the database can test it for NULL and reach nothing inside
// it. A document's column holds that text by its resource's declaration
// (settled), so its field takes the NULL tests alone and offers no path,
// element or member sort key. A list of scalars' column holds it unless the
// database's catalog declares the column a native array
// (core.TypeInfo.StoredIn), which only a compiled statement's dialect
// knows (elementsHeld).
type writtenText struct {
	// t is the field's type as its resource declares the column.
	t core.TypeInfo
	// column is the field's column, and goType its Go type, as a refusal
	// names them.
	column, goType string
	// elements reports a list of documents whose element paths generation
	// withheld, which `$some`, `$none` and `$every` would test were the
	// column JSON.
	elements bool
}

// fieldWrittenText is the written text field's column holds, field being
// filtered as dataType; nil where the column holds a value the database
// reads: a type that does not write itself, one declared JSON or a native
// array, one whose storage tag declares it a scalar (dataType), which
// compares as its text, and a relation, which reads its target's key.
func fieldWrittenText(g *core.SchemaGenerator, field *core.Field, dataType core.FieldType) (*writtenText, error) {
	held := core.IsDocument(dataType) || dataType == core.FieldTypeArray
	tags := field.Tags()
	if !held || tags.Relation != "" {
		return nil, nil
	}
	info, err := g.FieldType(field)
	if err != nil || !info.WritesItself() {
		return nil, err
	}
	column, ok, err := g.FieldColumn(field)
	if err != nil || !ok {
		return nil, err
	}
	w := &writtenText{t: info, column: column, goType: gowalker.TypeText(valueType(field.Type()))}
	return w, nil
}

// valueType is t without its pointers and its nullable wrapper: the type
// whose Value writes the column.
func valueType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	w, wrapped := core.NullWrapperOf(t)
	if wrapped {
		value := valueType(w.ValueType())
		return value
	}
	return t
}

// settled reports a document's column, which holds the written text by
// its declaration alone; a list's catalog may declare its column a native
// array.
func (w *writtenText) settled() bool {
	settled := w != nil && core.IsDocument(w.t.Type)
	return settled
}

// reason is why the database reaches nothing inside the column, and the
// declaration that makes it hold what the database reads: JSON for a
// document, as a JSON Patch below one names, and a native array of its
// elements for a list, as an append to one names.
func (w *writtenText) reason() string {
	if w.settled() {
		reason := fmt.Sprintf("column %q holds whatever text %s's Value method writes, which need not be JSON, so the database cannot reach inside it; "+
			"declare the column JSON so that it holds the value's JSON: quarry.ColumnType(%q, core.SQLJSONB), or storage:%q or storage:%q on the field for a column of text or json",
			w.column, w.goType, w.column, core.StorageText, core.StorageJSON)
		return reason
	}
	reason := fmt.Sprintf("column %q holds whatever text %s's Value method writes, which need not be an array, so the database cannot reach its elements; "+
		"keep it in a native array of its elements, as the column's type in the database or quarry.ColumnType(%q, core.SQLTextArray) for text declares it",
		w.column, w.goType, w.column)
	return reason
}

// refuses reports whether f does not take op because its column holds the
// text f's document type writes (writtenText.settled): op is one f would
// take were the column JSON, its type's (OperatorsFor) and its withheld
// elements', and every one but the NULL tests reads more of the column
// than whether it is NULL.
func (f *FieldSchema) refuses(op FilterOperator) bool {
	if !f.written.settled() || isNullTest(op) {
		return false
	}
	elements := f.written.elements && (op == OpSome || op == OpNone || op == OpEvery)
	refuses := elements || slices.Contains(OperatorsFor(f.DataType, false), op)
	return refuses
}

// operatorRefusal is E2072 for op on f, a field that does not take it,
// saying why where f's column holds the text its type writes (refuses).
func operatorRefusal(f *FieldSchema, op FilterOperator) *core.Error {
	message := fmt.Sprintf("operator '%s' not allowed on field '%s'", op, f.ExternalName)
	if f.refuses(op) {
		message += ": " + f.written.reason()
	}
	refusal := core.NewError(ECodeInvalidOperator, message, core.WithField(f.ExternalName))
	return refusal
}

// withheldReason is why s offers no field name, for a refusal's message to
// end with, where name is a member path generation withheld below a
// document column that holds the text its type writes; "" for any other
// name.
func (s *ResourceSchema) withheldReason(name string) string {
	w, ok := s.withheld[name]
	if !ok {
		return ""
	}
	reason := ": " + w.reason()
	return reason
}

// withhold is withheld with names, paths below a column that holds w, the
// text its type writes, which the schema does not offer: a request naming
// one is refused with why.
func withhold(withheld map[string]*writtenText, w *writtenText, names []string) map[string]*writtenText {
	if len(names) == 0 {
		return withheld
	}
	if withheld == nil {
		withheld = map[string]*writtenText{}
	}
	for _, name := range names {
		withheld[name] = w
	}
	return withheld
}

// pathNames are the names a request filters paths by.
func pathNames(paths []*FieldSchema) []string {
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = p.ExternalName
	}
	return names
}

// declaresBelowWrittenText refuses the paths and elements tags, tags, of a
// document field whose column holds w, the text its type writes: each
// declares members the database cannot reach. The paths its type's
// members' own tags imply are withheld instead (withhold).
func declaresBelowWrittenText(w *writtenText, tags core.Tags) error {
	if !w.settled() {
		return nil
	}
	for _, declared := range []struct{ key, value string }{{"paths", tags.Paths}, {"elements", tags.Elements}} {
		if declared.value != "" {
			err := fmt.Errorf("%s:%q: %s", declared.key, declared.value, w.reason())
			return err
		}
	}
	return nil
}

// belowWrittenText refuses path, declared below doc, where doc's column
// holds the text its document type writes.
func belowWrittenText(path string, doc *FieldSchema) error {
	if !doc.written.settled() {
		return nil
	}
	err := fmt.Errorf("path %q: %s", path, doc.written.reason())
	return err
}

// elementsHeld refuses what, a condition on f's elements or f's facet,
// with code where f is a list of scalars that writes itself whose column
// the catalog d holds does not declare a native array, which would hold the
// elements (core.TypeInfo.StoredIn). A document's column holds the text by
// its declaration alone, so a filter reading inside it is refused when it
// parses.
func elementsHeld(d Dialect, f *FieldSchema, code core.Code, what string) error {
	if f.written == nil || f.written.settled() {
		return nil
	}
	ref, stored := f.storedColumn()
	if !stored {
		ref = ColumnRef{Table: f.Table, Column: f.Column}
	}
	declared, err := d.catalogColumn(ref.Table, ref.Column)
	if err != nil {
		err = fmt.Errorf("field %s: %w", f.ExternalName, err)
		return err
	}
	held := f.written.t.StoredIn(declared)
	if !held.WritesItself() {
		return nil
	}
	message := what + ": " + f.written.reason()
	refused := core.NewError(code, message, core.WithField(f.ExternalName))
	return refused
}
