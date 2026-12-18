package quarryopenapi

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
)

// The spellings quarry reads, as patterns (ECMA-262 regular expressions
// Go's regexp also reads, without lookaround): each states the text the
// type's parser accepts, so a request a client builds to the document is
// one the server reads.
const (
	// patternNumber is a JSON number's text, as a member written with
	// ,string holds one: an integer's is any spelling of an integral value
	// (1000, 1.0e3), which no pattern tells from a fraction.
	patternNumber = `^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`
	// patternUnsigned is an unsigned integer's: a JSON number's text
	// without a sign.
	patternUnsigned = `^(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`
	// patternDecimal is a decimal's text (core.DecimalText): a JSON
	// number's spelling.
	patternDecimal = patternNumber
	// patternTimestamp is RFC 3339 as core reads a timestamp: an upper-case
	// T, up to nine fractional digits, Z or a ±hh:mm offset.
	patternTimestamp = `^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`
	// patternRelativeTime is a filter's relative instant, now or now±N
	// in seconds, minutes, hours, days, weeks or 30-day months, as the
	// filter grammar resolves one.
	patternRelativeTime = `^now([-+][0-9]+[smhdwM])?$`
	// patternDate is a civil date, YYYY-MM-DD (core.ParseDate).
	patternDate = `^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`
	// patternTime is a time of day, HH:MM:SS with up to nine fractional
	// digits (core.ParseLocalTime).
	patternTime = `^([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9](\.[0-9]{1,9})?$`
	// patternInterval is an ISO 8601 duration in the designator format,
	// each field signed on its own (core.ParseInterval).
	patternInterval = `^P(-?[0-9]+Y)?(-?[0-9]+M)?(-?[0-9]+W)?(-?[0-9]+D)?(T(-?[0-9]+H)?(-?[0-9]+M)?(-?[0-9]+(\.[0-9]+)?S)?)?$`
	// patternIPv4 and patternIPv6 are an address's text; the prefix
	// length follows a "/".
	patternIPv4   = `((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])`
	patternIPv6   = `[0-9A-Fa-f]{0,4}(:[0-9A-Fa-f]{0,4}){2,7}(:` + patternIPv4 + `)?`
	patternBits4  = `/([0-9]|[12][0-9]|3[0-2])`
	patternBits6  = `/([0-9]|[1-9][0-9]|1[01][0-9]|12[0-8])`
	patternInet   = `^(` + patternIPv4 + `(` + patternBits4 + `)?|` + patternIPv6 + `(` + patternBits6 + `)?)$`
	patternCIDR   = `^(` + patternIPv4 + patternBits4 + `|` + patternIPv6 + patternBits6 + `)$`
	patternMACHex = `[0-9A-Fa-f]`
	// patternMACAddr is a 48-bit hardware address in the forms
	// net.ParseMAC reads (core.ParseMACAddr).
	patternMACAddr = `^((` + patternMACHex + `{2}:){5}` + patternMACHex + `{2}|(` + patternMACHex + `{2}-){5}` + patternMACHex + `{2}|(` +
		patternMACHex + `{4}\.){2}` + patternMACHex + `{4}|` + patternMACHex + `{12})$`
	// patternUUID is a UUID in the forms uuid.Parse reads: hyphenated,
	// braced, as a URN, or 32 hexadecimal digits.
	patternUUIDHex = `[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`
	patternUUID    = `^(` + patternUUIDHex + `|\{` + patternUUIDHex + `\}|[Uu][Rr][Nn]:[Uu][Uu][Ii][Dd]:` + patternUUIDHex + `|[0-9A-Fa-f]{32})$`
	// patternLike is a LIKE pattern: a backslash escapes the character
	// after it, so none ends one.
	patternLike = `^([^\\]|\\[\s\S])*$`
)

// value is what one member, operand or element is: its data type as a
// schema document states it (client.ValueSchema, client.FilterFieldSchema)
// or as a Go type encodes it, with its wire form and its bounds.
type value struct {
	dataType core.FieldType
	// wire is core.WireString for a number or bool written as a string
	// (,string).
	wire core.Wire
	// numberKind is the Go kind of a number, or of an array's elements:
	// "int64", "uint8", "float32".
	numberKind string
	// elem is an array's element type.
	elem     core.FieldType
	nullable bool
	enum     []string
	// bounds are the declared constraints of a body member.
	minLength, maxLength *int
	minimum, maximum     string
	minItems, maxItems   *int
	// object is a document member's schema, from its Go type; nil for a
	// document whose type the document does not know.
	object *Schema
	// elemSchema is an array's element schema, from its Go type; nil when
	// it is elem's.
	elemSchema *Schema
	// read reports a value the server reads, a body's, rather than one it
	// writes: a ,string bool is read from a JSON boolean too.
	read bool
}

// bodyValue is the value a create or replace body member, or a patch
// path, holds, as the schema document states it.
func bodyValue(v client.ValueSchema) value {
	val := value{
		dataType: core.FieldType(v.DataType), wire: core.Wire(v.Wire), numberKind: v.NumberKind, elem: core.FieldType(v.Elem),
		nullable: v.Nullable, enum: v.EnumValues,
		minLength: v.MinLength, maxLength: v.MaxLength, minimum: v.Minimum, maximum: v.Maximum,
		minItems: v.MinItems, maxItems: v.MaxItems, read: true,
	}
	if len(v.Key) > 0 {
		val.elemSchema = compositeKey(v.Key)
	}
	return val
}

// compositeKey is one key of a relation whose target has several key
// columns: an array of a value per column, in key order.
func compositeKey(columns []client.RelationKeySchema) *Schema {
	prefix := make([]*Schema, len(columns))
	for i, column := range columns {
		v := value{dataType: core.FieldType(column.DataType), wire: core.Wire(column.Wire), numberKind: column.NumberKind}
		prefix[i] = v.base(false)
	}
	n := len(columns)
	key := &Schema{Type: Types{"array"}, PrefixItems: prefix, Items: Boolean(false), MinItems: &n}
	return key
}

// filterValue is the value a filter field compares, as the schema
// document states it: never null, which only the null tests name.
func filterValue(f client.FilterFieldSchema) value {
	val := value{dataType: core.FieldType(f.DataType), wire: core.Wire(f.Wire), numberKind: f.NumberKind, elem: core.FieldType(f.Elem), enum: f.EnumValues}
	return val
}

// schema is the JSON Schema of a value as a response or a body holds it.
func (v value) schema() *Schema {
	s := v.base(false)
	if v.nullable {
		s = nullable(s)
	}
	return s
}

// operand is the JSON Schema of a value as a filter compares it: never
// null, a ,string bool also as a JSON boolean, and a timestamp also as a
// relative instant.
func (v value) operand() *Schema {
	s := v.base(true)
	return s
}

// base is v's schema without null. operand widens it to what a filter
// reads.
func (v value) base(operand bool) *Schema {
	switch v.dataType {
	case core.FieldTypeString:
		s := &Schema{Type: Types{"string"}, MinLength: v.minLength, MaxLength: v.maxLength}
		s.Enum = enumOf(v.enum)
		return s
	case core.FieldTypeInt:
		s := v.integer()
		return s
	case core.FieldTypeFloat:
		s := v.float()
		return s
	case core.FieldTypeDecimal:
		s := &Schema{Type: Types{"string", "number"}, Pattern: patternDecimal, Minimum: number(v.minimum), Maximum: number(v.maximum)}
		return s
	case core.FieldTypeBool:
		s := v.boolean(operand || v.read)
		return s
	case core.FieldTypeTimestamp:
		s := &Schema{Type: Types{"string"}, Format: "date-time", Pattern: patternTimestamp}
		if !operand {
			return s
		}
		relative := &Schema{Type: Types{"string"}, Pattern: patternRelativeTime}
		either := &Schema{AnyOf: []*Schema{s, relative}}
		return either
	case core.FieldTypeDate:
		s := &Schema{Type: Types{"string"}, Format: "date", Pattern: patternDate}
		return s
	case core.FieldTypeTime:
		s := &Schema{Type: Types{"string"}, Pattern: patternTime}
		return s
	case core.FieldTypeInterval:
		// No "duration" format: an interval's fields carry their own signs
		// (P1DT-1H), which RFC 3339's durations do not.
		s := &Schema{Type: Types{"string"}, Pattern: patternInterval}
		return s
	case core.FieldTypeInet:
		s := &Schema{Type: Types{"string"}, Pattern: patternInet}
		return s
	case core.FieldTypeCIDR:
		s := &Schema{Type: Types{"string"}, Pattern: patternCIDR}
		return s
	case core.FieldTypeMACAddr:
		s := &Schema{Type: Types{"string"}, Pattern: patternMACAddr}
		return s
	case core.FieldTypeUUID:
		s := &Schema{Type: Types{"string"}, Format: "uuid", Pattern: patternUUID}
		return s
	case core.FieldTypeArray:
		s := v.array(operand)
		return s
	case core.FieldTypeObject:
		if v.object != nil {
			return v.object
		}
		s := &Schema{Type: Types{"object"}}
		return s
	case core.FieldTypeJSON:
		if v.object != nil {
			s := v.counted(v.object)
			return s
		}
	case core.FieldTypeGeo:
		s := geoSchema()
		return s
	}
	// json and any: whatever JSON the member holds.
	s := v.counted(&Schema{})
	if operand {
		s.Not = &Schema{Type: Types{"null"}}
	}
	return s
}

// counted is s, the schema of a document v describes, with the element
// counts v states of the list it holds, each in place of s's own; s itself
// where v states none.
func (v value) counted(s *Schema) *Schema {
	if v.minItems == nil && v.maxItems == nil {
		return s
	}
	held := new(*s)
	if v.minItems != nil {
		held.MinItems = v.minItems
	}
	if v.maxItems != nil {
		held.MaxItems = v.maxItems
	}
	return held
}

// integer is an int's schema: a JSON integer within its Go kind's range,
// or under ,string its text, in a filter as in a body.
func (v value) integer() *Schema {
	low, high := integerRange(v.numberKind)
	if v.wire != core.WireString {
		s := &Schema{Type: Types{"integer"}, Format: integerFormat(v.numberKind), Minimum: low, Maximum: high}
		s.Minimum = tighter(s.Minimum, number(v.minimum), false)
		s.Maximum = tighter(s.Maximum, number(v.maximum), true)
		return s
	}
	pattern := patternNumber
	unsigned := low != nil && low.String() == "0"
	if unsigned {
		pattern = patternUnsigned
	}
	text := &Schema{Type: Types{"string"}, Pattern: pattern}
	return text
}

// float is a float's schema: a JSON number, or under ,string its text,
// in a filter as in a body.
func (v value) float() *Schema {
	if v.wire != core.WireString {
		n := &Schema{Type: Types{"number"}, Format: floatFormat(v.numberKind), Minimum: number(v.minimum), Maximum: number(v.maximum)}
		return n
	}
	text := &Schema{Type: Types{"string"}, Pattern: patternNumber}
	return text
}

// boolean is a bool's schema: true or false, or under ,string their text,
// which the server also reads from a JSON boolean.
func (v value) boolean(read bool) *Schema {
	b := &Schema{Type: Types{"boolean"}}
	if v.wire != core.WireString {
		return b
	}
	text := &Schema{Type: Types{"string"}, Enum: []any{"true", "false"}}
	if !read {
		return text
	}
	either := &Schema{AnyOf: []*Schema{text, b}}
	return either
}

// array is an array's schema: its elements of its element type, each held
// to the enum, wire form and bounds the document states for an array's
// elements, and their count to minItems and maxItems.
func (v value) array(operand bool) *Schema {
	items := v.elemSchema
	if items == nil {
		elem := value{
			dataType: v.elem, wire: v.wire, numberKind: v.numberKind, enum: v.enum,
			minLength: v.minLength, maxLength: v.maxLength, minimum: v.minimum, maximum: v.maximum, read: v.read,
		}
		items = elem.base(operand)
	}
	s := &Schema{Type: Types{"array"}, Items: items, MinItems: v.minItems, MaxItems: v.maxItems}
	return s
}

// geoSchema is a geo member's value: the GeoJSON point or the {lat, lon}
// document a geo column holds, an object either way.
func geoSchema() *Schema {
	s := &Schema{Type: Types{"object"}}
	return s
}

// withoutNull is s, a schema nullable widened, refusing null again: its types
// without "null". A schema of no type (any JSON) is returned as it is.
func withoutNull(s *Schema) *Schema {
	at := slices.Index(s.Type, "null")
	if at < 0 {
		return s
	}
	narrowed := *s
	narrowed.Type = slices.Delete(slicesClone(s.Type), at, at+1)
	schema := &narrowed
	return schema
}

// nullable is s admitting null too: its types with "null", or, for a
// schema without one type (a reference, a union), s or null.
func nullable(s *Schema) *Schema {
	if s.boolean != nil || slices.Contains(s.Type, "null") {
		return s
	}
	if len(s.Type) > 0 && len(s.AnyOf) == 0 && len(s.OneOf) == 0 {
		widened := *s
		widened.Type = append(slicesClone(s.Type), "null")
		if widened.Enum != nil {
			widened.Enum = append(slicesClone(widened.Enum), nil)
		}
		nullable := &widened
		return nullable
	}
	null := &Schema{Type: Types{"null"}}
	either := &Schema{AnyOf: []*Schema{s, null}}
	return either
}

// slicesClone is a copy of s with room for one more element.
func slicesClone[S ~[]E, E any](s S) S {
	clone := make(S, len(s), len(s)+1)
	copy(clone, s)
	return clone
}

// enumOf is values as an enum's members, nil for none.
func enumOf(values []string) []any {
	if len(values) == 0 {
		return nil
	}
	enum := make([]any, len(values))
	for i, v := range values {
		enum[i] = v
	}
	return enum
}

// number is text, a bound as the schema document writes it, as a JSON
// number; nil for none.
func number(text string) *json.Number {
	if text == "" {
		return nil
	}
	n := json.Number(text)
	bound := &n
	return bound
}

// tighter is the tighter of two bounds, a maximum's the lower: declared
// when the kind's range holds it.
func tighter(kind, declared *json.Number, upper bool) *json.Number {
	if declared == nil {
		return kind
	}
	if kind == nil {
		return declared
	}
	k, kindErr := strconv.ParseFloat(kind.String(), 64)
	d, declaredErr := strconv.ParseFloat(declared.String(), 64)
	if kindErr != nil || declaredErr != nil {
		return declared
	}
	if upper == (d < k) {
		return declared
	}
	return kind
}

// integerRange is the range of the Go integer kind named numberKind, nil
// bounds for a kind the document does not name.
func integerRange(numberKind string) (*json.Number, *json.Number) {
	var low, high string
	switch numberKind {
	case reflect.Int8.String():
		low, high = strconv.Itoa(math.MinInt8), strconv.Itoa(math.MaxInt8)
	case reflect.Int16.String():
		low, high = strconv.Itoa(math.MinInt16), strconv.Itoa(math.MaxInt16)
	case reflect.Int32.String():
		low, high = strconv.Itoa(math.MinInt32), strconv.Itoa(math.MaxInt32)
	case reflect.Int.String(), reflect.Int64.String():
		low, high = strconv.FormatInt(math.MinInt64, 10), strconv.FormatInt(math.MaxInt64, 10)
	case reflect.Uint8.String():
		low, high = "0", strconv.Itoa(math.MaxUint8)
	case reflect.Uint16.String():
		low, high = "0", strconv.Itoa(math.MaxUint16)
	case reflect.Uint32.String():
		low, high = "0", strconv.FormatUint(math.MaxUint32, 10)
	case reflect.Uint.String(), reflect.Uint64.String(), reflect.Uintptr.String():
		low, high = "0", strconv.FormatUint(math.MaxUint64, 10)
	default:
		return nil, nil
	}
	lowNumber := json.Number(low)
	highNumber := json.Number(high)
	minimum, maximum := &lowNumber, &highNumber
	return minimum, maximum
}

// integerFormat is OpenAPI's format of an integer of numberKind: int32 for
// the kinds int32 holds, int64 for the others.
func integerFormat(numberKind string) string {
	switch numberKind {
	case reflect.Int8.String(), reflect.Int16.String(), reflect.Int32.String(), reflect.Uint8.String(), reflect.Uint16.String():
		return "int32"
	case "":
		return ""
	}
	return "int64"
}

// floatFormat is OpenAPI's format of a float of numberKind.
func floatFormat(numberKind string) string {
	switch numberKind {
	case reflect.Float32.String():
		return "float"
	case reflect.Float64.String():
		return "double"
	}
	return ""
}
