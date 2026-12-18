package core

import (
	"fmt"
	"maps"

	"github.com/ashtonian/pkg/gowalker"
)

// WithColumnTypes supplies physical storage declarations keyed by column name.
// The generator owns a copy of the map.
func WithColumnTypes(types map[string]SQLType) GeneratorOption {
	generatorOption := func(o *GeneratorOptions) { o.ColumnTypes = maps.Clone(types) }
	return generatorOption
}

// The storage tags that say how a document field's column holds its JSON,
// as jsonb, json or text: a filter reads a member of the last two through a
// cast to jsonb. On a document that writes itself the tag declares the
// column JSON (FieldType).
const (
	StorageJSONB = "jsonb"
	StorageJSON  = "json"
	StorageText  = "text"
)

// FieldType combines a field's Go representation with its declared storage.
// JSON scalar and scalar-slice fields use document operators, while typed
// objects retain their member schema and native arrays retain array semantics.
// A field declared a database enum (StorageEnum) is a string of SQLType
// SQLEnum whose Enum is its enum tag's labels; its column declares no other
// type. A document that writes itself (TypeInfo.Valuer) whose column
// declares no type takes the JSON type its storage tag declares
// (taggedJSON). A storage tag naming another JSON storage than the column's
// declared JSON type is refused.
func (g *SchemaGenerator) FieldType(field *Field) (TypeInfo, error) {
	info := TypeOf(field.typ)
	if field.tags.Relation != "" {
		return info, nil
	}
	column, storage, declared, err := g.declaredColumnType(field)
	if err != nil {
		return TypeInfo{}, err
	}
	if field.dbEnum != nil {
		if declared {
			err := fmt.Errorf("column %q declares type %s besides storage:%q", column, storage, StorageEnum)
			return TypeInfo{}, err
		}
		info.SQLType, info.Enum = SQLEnum, field.dbEnum
		return info, nil
	}
	if !declared {
		tagged, ok := taggedJSON(info, field.tags.Storage)
		if ok {
			info.SQLType = tagged
		}
		return info, nil
	}
	if storage == SQLEnum {
		err := fmt.Errorf("column %q declares %s: a database enum column is declared by its field, with storage:%q and its labels in the %s tag",
			column, storage, StorageEnum, ConstraintEnum)
		return TypeInfo{}, err
	}
	if !storage.Valid() {
		err = fmt.Errorf("column %q declares type %q, which has no read rule", column, storage)
		return TypeInfo{}, err
	}
	if storage == SQLDate && info.Type != FieldTypeDate {
		err = fmt.Errorf("column %q declares a civil date; use core.Date, not %s", column, gowalker.TypeText(field.typ))
		return TypeInfo{}, err
	}
	err = CheckValueStorage(column, info, storage)
	if err != nil {
		return TypeInfo{}, err
	}
	tag := field.tags.Storage
	if storage.IsJSON() && tag != "" && tag != string(storage) {
		err = fmt.Errorf("storage %q conflicts with declared column type %q", tag, storage)
		return TypeInfo{}, err
	}
	if storage.IsJSON() && !IsDocument(info.Type) {
		fieldType := TypeInfo{Type: FieldTypeJSON, SQLType: storage}
		return fieldType, nil
	}
	info.SQLType = storage
	return info, nil
}

// taggedJSON is the JSON type a storage tag, tag, declares the column of a
// document that writes itself, info (TypeInfo.Valuer): SQLJSONB for
// StorageJSONB, and SQLJSON for StorageJSON and StorageText, which hold
// the JSON's text as PostgreSQL's json does. The tag says the column holds
// JSON, so it holds the value's JSON, as a column ColumnType declares JSON
// does, rather than what Value writes (TypeInfo.WritesItself). ok is false
// for any other tag, and for a type that writes no text of its own, whose
// column holds its JSON whatever the tag says.
func taggedJSON(info TypeInfo, tag string) (SQLType, bool) {
	if !info.Valuer || !IsDocument(info.Type) {
		return "", false
	}
	switch tag {
	case StorageJSONB:
		return SQLJSONB, true
	case StorageJSON, StorageText:
		return SQLJSON, true
	}
	return "", false
}

// declaredColumnType is the type WithColumnTypes declares field's column,
// and the column; declared is false for a field with no column or whose
// column declares none.
func (g *SchemaGenerator) declaredColumnType(field *Field) (column string, storage SQLType, declared bool, err error) {
	if len(g.opts.ColumnTypes) == 0 {
		return "", "", false, nil
	}
	column, ok, err := g.FieldColumn(field)
	if err != nil || !ok {
		return "", "", false, err
	}
	storage, declared = g.opts.ColumnTypes[column]
	return column, storage, declared, nil
}

// valueStorage is the storage declaration a value type's column may make
// other than a JSON document: the SQLType PostgreSQL reads it through, or ""
// for a type whose column needs none. valueArrayStorage is the same for a
// native array of the type.
var (
	valueStorage = map[FieldType]SQLType{
		FieldTypeDate: SQLDate, FieldTypeInterval: SQLInterval, FieldTypeInet: SQLInet, FieldTypeCIDR: SQLCIDR,
		FieldTypeTime: "", FieldTypeMACAddr: "",
	}
	valueArrayStorage = map[FieldType]SQLType{
		FieldTypeInterval: SQLIntervalArray, FieldTypeInet: SQLInetArray, FieldTypeCIDR: SQLCIDRArray,
		FieldTypeTime: "", FieldTypeMACAddr: "",
	}
)

// IsValueType reports a value type with one canonical text (Date,
// LocalTime, Interval, Inet, CIDR, MACAddr), or a native array of one other
// than Date, whose column declarations CheckValueStorage governs.
func IsValueType(info TypeInfo) bool {
	if info.Type == FieldTypeArray {
		_, ok := valueArrayStorage[info.Elem]
		return ok
	}
	_, ok := valueStorage[info.Type]
	return ok
}

// CheckValueStorage refuses a declaration that disagrees with a value type
// or an array of one, such as SQLInet on a CIDR: other than a JSON type, the
// only declaration it takes is the one PostgreSQL reads it through.
func CheckValueStorage(column string, info TypeInfo, storage SQLType) error {
	if storage.IsJSON() || !IsValueType(info) {
		return nil
	}
	want, held := valueStorage[info.Type], string(info.Type)
	if info.Type == FieldTypeArray {
		want, held = valueArrayStorage[info.Elem], "an array of "+string(info.Elem)
	}
	switch {
	case storage == want:
		return nil
	case want == "":
		err := fmt.Errorf("column %q declares %s, which %s does not use; declare none, or a JSON type", column, storage, held)
		return err
	}
	err := fmt.Errorf("column %q declares %s; %s is stored as %s", column, storage, held, want)
	return err
}

// ImpliedSQLType is the declaration a column of a value type takes when it
// declares none: SQLDate for a Date, whose legacy SQLite text reads through
// it, and SQLInterval or SQLIntervalArray for an Interval or an array of
// them, which PostgreSQL then reads as ISO 8601 text under any
// IntervalStyle. Other types imply none.
func ImpliedSQLType(info TypeInfo) (SQLType, bool) {
	switch {
	case info.Type == FieldTypeDate:
		return SQLDate, true
	case info.Type == FieldTypeInterval:
		return SQLInterval, true
	case info.Type == FieldTypeArray && info.Elem == FieldTypeInterval:
		return SQLIntervalArray, true
	}
	return "", false
}
