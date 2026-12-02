package core

import (
	"errors"
	"strings"
)

// FieldType represents the data type of a field in filter and patch schemas.
type FieldType string

const (
	FieldTypeString    FieldType = "string"
	FieldTypeInt       FieldType = "int"
	FieldTypeFloat     FieldType = "float"
	FieldTypeDecimal   FieldType = "decimal"
	FieldTypeBool      FieldType = "bool"
	FieldTypeTimestamp FieldType = "timestamp"
	FieldTypeDate      FieldType = "date"
	FieldTypeTime      FieldType = "time"
	FieldTypeInterval  FieldType = "interval"
	FieldTypeInet      FieldType = "inet"
	FieldTypeCIDR      FieldType = "cidr"
	FieldTypeMACAddr   FieldType = "macaddr"
	FieldTypeUUID      FieldType = "uuid"
	FieldTypeJSON      FieldType = "json"
	FieldTypeArray     FieldType = "array"
	FieldTypeObject    FieldType = "object"
	FieldTypeAny       FieldType = "any"
	FieldTypeGeo       FieldType = "geo"
)

// ErrIntervalKey is why an interval is no key column, which a list's
// keyset and a resource refuse it as: PostgreSQL and CockroachDB compare
// an interval as months of 30 days and days of 24 hours, so a PostgreSQL
// primary key holds one of 1 mon and 30 days, and CockroachDB's index
// holds both, finding one through the index where a scan finds both,
// while the canonical text Go and the memory provider tell keys apart by
// (KeyTextOf) holds both.
var ErrIntervalKey = errors.New("PostgreSQL and CockroachDB compare 1 mon and 30 days as one interval, " +
	"which quarry's canonical text tells apart, so an interval does not name one row on every backend")

// IsKeyType reports a type a relation, a key set or a membership may
// compare by, and a key column may have but for an interval
// (ErrIntervalKey): a scalar, whose equality tells rows apart. A document,
// an array, a geometry or an opaque value has none to identify a row by.
func IsKeyType(t FieldType) bool {
	switch t {
	case FieldTypeString, FieldTypeUUID, FieldTypeInt, FieldTypeFloat, FieldTypeDecimal, FieldTypeBool,
		FieldTypeTimestamp, FieldTypeDate, FieldTypeTime, FieldTypeInterval, FieldTypeInet, FieldTypeCIDR, FieldTypeMACAddr:
		return true
	}
	return false
}

// SQLType declares a resource column's storage role and any dialect read cast.
// JSON and native arrays remain distinct even when their Go shapes coincide.
type SQLType string

const (
	SQLDate          SQLType = "date"
	SQLInet          SQLType = "inet"
	SQLCIDR          SQLType = "cidr"
	SQLInterval      SQLType = "interval"
	SQLInetArray     SQLType = "inet[]"
	SQLCIDRArray     SQLType = "cidr[]"
	SQLIntervalArray SQLType = "interval[]"
	SQLJSON          SQLType = "json"
	SQLJSONB         SQLType = "jsonb"
	SQLTextArray     SQLType = "text[]"
	SQLInt32Array    SQLType = "integer[]"
	SQLUUIDArray     SQLType = "uuid[]"
	// SQLEnum is a string column of a database enum type, which its
	// field declares with storage:"enum" (StorageEnum) and its labels,
	// in the type's order, in the enum tag (TypeInfo.Enum).
	SQLEnum SQLType = "enum"
)

// Valid reports whether t is one of the SQLType constants.
func (t SQLType) Valid() bool {
	switch t {
	case SQLDate, SQLInet, SQLCIDR, SQLInterval, SQLInetArray, SQLCIDRArray, SQLIntervalArray,
		SQLJSON, SQLJSONB, SQLTextArray, SQLInt32Array, SQLUUIDArray, SQLEnum:
		return true
	}
	return false
}

// IsArray reports a declared native SQL array storage role.
func (t SQLType) IsArray() bool {
	isArray := strings.HasSuffix(string(t), "[]")
	return isArray
}

// IsJSON reports a declared JSON document storage role, including scalar JSON.
func (t SQLType) IsJSON() bool {
	isJSON := t == SQLJSON || t == SQLJSONB
	return isJSON
}
