package filter

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"math"
	"reflect"
	"slices"
	"strconv"
	"time"
	"uuid"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/internal/dialect"
)

// PostgresDialect generates PostgreSQL-compatible SQL. JSON documents are
// jsonb columns and arrays native array columns (core.TypeOf); geo
// operators use PostGIS. Collation is the code-point collation string sorts,
// keyset seeks and string ranges compile under; the zero value is
// pg_c_utf8 (PostgreSQL 17+).
//
// ContainmentMaxValues bounds the `$in` sets a jsonb path compares by
// containment, which a GIN index serves member by member
// (TwoValuedCondition): 0 is DefaultContainmentMaxValues, and a negative
// value compares no set by containment.
type PostgresDialect struct {
	dialect.Postgres
	Collation            PostgresCollation
	ContainmentMaxValues int
}

// DefaultContainmentMaxValues is the largest `$in` set a jsonb path
// compares by containment when PostgresDialect.ContainmentMaxValues is 0.
// A larger set joins its members as one unnested array, which a hash
// serves in any plan.
const DefaultContainmentMaxValues = 256

// PostgresCollation is a PostgreSQL collation that orders strings by code
// point — the order SQLite's BINARY, the memory backend and cursor values
// use — so the values are closed: CollationPgCUTF8 and CollationC. Another
// integer converted to one names no collation, and SQL rendered with it
// panics.
type PostgresCollation uint8

const (
	// CollationPgCUTF8 is pg_c_utf8 (PostgreSQL 17+), the zero value:
	// code-point order with Unicode case mapping, so ILIKE on a column
	// declared with it still folds non-ASCII letters.
	CollationPgCUTF8 PostgresCollation = iota
	// CollationC is "C", for PostgreSQL 14–16: the same order (UTF-8 bytes
	// sort as their code points), but a column declared with it folds only
	// ASCII letters under ILIKE.
	CollationC
)

// String is the collation's SQL name.
func (c PostgresCollation) String() string {
	switch c {
	case CollationPgCUTF8:
		return "pg_c_utf8"
	case CollationC:
		return `"C"`
	}
	panic("parse: PostgresCollation(" + strconv.Itoa(int(c)) + ") is no collation")
}

// Condition renders one predicate; see Dialect.Condition.
func (d PostgresDialect) Condition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	return pgCondition(d, field, op, value, bind)
}

func pgCondition(d postgresFamily, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	expr := FieldExpr(d, field)
	if op == OpNull || op == OpNotNull {
		sql, _, err := comparison(expr, op, nil, bind)
		return sql, err
	}
	switch {
	case field.DataType == core.FieldTypeGeo:
		return d.geoCondition(field, op, value, bind)
	case core.IsDocument(field.DataType):
		if op == OpHasKey {
			key, err := textValue(op, value)
			if err != nil {
				return "", err
			}
			// The ? operator, not jsonb_exists(): only the operator can use a
			// GIN index on the column.
			return pgDocument(d, field) + " ? " + bind(key), nil
		}
		doc, err := json.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("marshal %s document: %w", field.ExternalName, err)
		}
		col := pgDocument(d, field)
		switch op {
		case OpEq:
			return col + " = " + bind(string(doc)) + "::jsonb", nil
		case OpNe:
			return col + " <> " + bind(string(doc)) + "::jsonb", nil
		case OpContains:
			return col + " @> " + bind(string(doc)) + "::jsonb", nil
		}
		return "", unsupportedOperator(field, op)
	case field.DataType == core.FieldTypeArray:
		if op != OpContains {
			return "", unsupportedOperator(field, op)
		}
		arr, err := pgFieldArray(field, field.Elem, value)
		if err != nil {
			return "", err
		}
		if field.Elem == core.FieldTypeInterval {
			column := d.intervalArrayOrder(intervalColumn(expr))
			contained := d.intervalArrayOrder(intervalParam(bind(arr)))
			return column + " @> " + contained, nil
		}
		// The parameter takes the column's array type; the typed Go slice
		// encodes into it.
		param, err := d.castArray(field, bind(arr))
		if err != nil {
			return "", err
		}
		return expr + " @> " + param, nil
	}

	switch op {
	case OpContains:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		return expr + " LIKE " + bind("%"+EscapeLike(s)+"%") + ` ESCAPE '\'`, nil
	case OpLike, OpILike:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		err = checkLike(s)
		if err != nil {
			return "", err
		}
		if op == OpILike {
			return d.foldedLike(expr, s, bind), nil
		}
		return expr + " LIKE " + bind(s) + ` ESCAPE '\'`, nil
	}
	if op == OpIn || op == OpNin {
		return membership(op, value, func(members []any, in bool) (string, error) {
			return d.memberSet(field, members, in, bind)
		})
	}
	if isOrdering(op) && orderedAsText(field) {
		expr = d.CodePointOrder(expr)
	}
	compare := expr
	var sql string
	var ok bool
	var err error
	switch field.DataType {
	case core.FieldTypeDecimal:
		compare = d.DecimalOrder(fieldDecimal(d, field))
		sql, ok, err = decimalComparison(d, field, op, value, bind)
	case core.FieldTypeInterval:
		sql, ok, err = intervalComparison(d, field, op, value, bind)
	default:
		sql, ok, err = comparison(expr, op, value, bind)
	}
	switch {
	case !ok:
		return "", unsupportedOperator(field, op)
	case err != nil:
		return "", err
	case isOrdering(op):
		return d.nanOrdered(field, compare, op == OpGt || op == OpGte, sql), nil
	}
	return sql, nil
}

// membership renders a set, bound as one array parameter. A column compares
// with `= ANY`, the parameter taking the column's own array type, so the
// column's equality applies and its index serves the set. A path's value
// has the type PathExpr renders, so its set joins the array unnested to
// that type (setRows): a hash serves it in every plan, where under a
// generic plan `= ANY` probes a parameter's array member by member for each
// row.
func (d PostgresDialect) memberSet(field *FieldSchema, members []any, in bool, bind func(any) string) (string, error) {
	return pgMemberSet(d, field, members, in, bind)
}

func pgMemberSet(d postgresFamily, field *FieldSchema, members []any, in bool, bind func(any) string) (string, error) {
	expr := FieldExpr(d, field)
	if field.Path != nil {
		set, err := d.setRows(field, members, bind)
		if err != nil {
			return "", err
		}
		if in {
			return expr + " IN (" + set + ")", nil
		}
		return expr + " NOT IN (" + set + ")", nil
	}
	param, err := pgSetParam(d, field, members, bind)
	if err != nil {
		return "", err
	}
	if in {
		return expr + " = ANY(" + param + ")", nil
	}
	return expr + " <> ALL(" + param + ")", nil
}

// setRows is a path's set members, bound as one array parameter, unnested
// to rows of v, the type PathExpr reads the path as.
func (d PostgresDialect) setRows(field *FieldSchema, members []any, bind func(any) string) (string, error) {
	return pgSetRows(d, field, members, bind)
}

func pgSetRows(d postgresFamily, field *FieldSchema, members []any, bind func(any) string) (string, error) {
	if field.Path == nil {
		return "", fmt.Errorf("field %s: a set is read as rows only for a path", field.ExternalName)
	}
	var set string
	var arr any
	var err error
	switch field.DataType {
	case core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal:
		// Exact decimal text, cast as the path's number is.
		arr, err = typedSlice(members, core.DecimalText)
		set = "unnest(" + bind(arr) + "::text[])::numeric"
	case core.FieldTypeBool:
		arr, err = pgArray(core.FieldTypeBool, members)
		set = "unnest(" + bind(arr) + "::boolean[])"
	default: // string, timestamp and UUID members compare as their canonical text
		arr, err = typedSlice(members, func(v any) (string, error) { return textValue(OpIn, v) })
		set = "unnest(" + bind(arr) + "::text[])"
	}
	if err != nil {
		return "", fmt.Errorf("field %s: %w", field.ExternalName, err)
	}
	return "SELECT " + set + " AS v", nil
}

// TwoValuedCondition compares a string, boolean or number member of a jsonb
// path by containment, which a GIN index on the document serves: `$eq` as
// `doc @> fragment`, and `$in` with at most ContainmentMaxValues members as
// `doc @> ANY(fragments)`, each fragment the path's objects down to the
// value. Containment is False where the typed comparison is Unknown (a
// missing member, or one of another JSON type), and compares numbers by
// value and a member holding an array apart from its elements, as the typed
// comparison does. An array member of such elements takes `$contains` as
// `doc @> fragment`, the fragment's array holding the listed elements: it is
// False where the member has no element of its type, where `$contains` is
// Unknown. Decimals keep the typed comparison (a decimal member may be held
// as a string), as does an array's element: containment of a scalar holds
// for an element that is an array holding it. A fragment's members are
// object keys, as the typed comparison's are (pgMember).
func (d PostgresDialect) TwoValuedCondition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, bool, error) {
	return pgTwoValuedCondition(d, field, op, value, bind)
}

func pgTwoValuedCondition(d postgresFamily, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, bool, error) {
	p := field.Path
	if p == nil || p.element || p.Storage != StorageJSONB {
		return "", false, nil
	}
	if field.DataType == core.FieldTypeArray {
		elems, ok := core.AnySlice(value)
		if op != OpContains || !containable(field.Elem) || !ok || len(elems) == 0 || slices.Contains(elems, nil) {
			return "", false, nil // `[]` is in every array, an empty one too
		}
		fragment, err := containmentFragment(p.Segments, elems)
		if err != nil {
			return "", false, fmt.Errorf("field %s: %w", field.ExternalName, err)
		}
		return p.document(d) + " @> " + bind(fragment) + "::jsonb", true, nil
	}
	if !containable(field.DataType) {
		return "", false, nil
	}
	switch op {
	case OpEq:
		if value == nil {
			return "", false, nil // `= NULL` is Unknown; {"k": null} would hold
		}
		fragment, err := containmentFragment(p.Segments, value)
		if err != nil {
			return "", false, fmt.Errorf("field %s: %w", field.ExternalName, err)
		}
		return p.document(d) + " @> " + bind(fragment) + "::jsonb", true, nil
	case OpIn:
		members, ok := core.AnySlice(value)
		if !ok || len(members) == 0 || len(members) > d.containmentMaxValues() || slices.Contains(members, nil) {
			return "", false, nil
		}
		sql, err := d.memberIn(p, members, bind)
		if err != nil {
			return "", false, fmt.Errorf("field %s: %w", field.ExternalName, err)
		}
		return sql, true, nil
	}
	return "", false, nil
}

// memberIn compares the member by containment of one of members'
// fragments, `doc @> ANY(fragments)` (containsAny).
func (d PostgresDialect) memberIn(p *JSONPath, members []any, bind func(any) string) (string, error) {
	fragments, err := typedSlice(members, func(v any) (string, error) { return containmentFragment(p.Segments, v) })
	if err != nil {
		return "", err
	}
	return d.containsAny(p.document(d), fragments, bind), nil
}

// containsAny renders doc containing one of fragments, bound as one array:
// `doc @> ANY(fragments)`, which a GIN index on doc serves.
func (PostgresDialect) containsAny(doc string, fragments []string, bind func(any) string) string {
	return doc + " @> ANY(" + bind(fragments) + "::jsonb[])"
}

func (d PostgresDialect) containmentMaxValues() int {
	if d.ContainmentMaxValues == 0 {
		return DefaultContainmentMaxValues
	}
	return d.ContainmentMaxValues // negative: no set qualifies
}

// containable reports the member types whose typed comparison containment
// reproduces.
func containable(t core.FieldType) bool {
	switch t {
	case core.FieldTypeString, core.FieldTypeBool, core.FieldTypeInt, core.FieldTypeFloat:
		return true
	}
	return false
}

// containmentFragment is the JSON document holding value at segs, objects
// nested from the outermost member down.
func containmentFragment(segs []string, value any) (string, error) {
	doc := value
	for _, seg := range slices.Backward(segs) {
		doc = map[string]any{seg: doc}
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("marshal containment fragment: %w", err)
	}
	return string(b), nil
}

// errNoCommonInteger is a set of integers no PostgreSQL integer array holds:
// a negative value beside one above int64.
var errNoCommonInteger = errors.New("no PostgreSQL integer type holds every value")

// pgFieldArray is pgArray for a request operand of field: a set no
// PostgreSQL integer array holds is the request's E2073, as a typed field's
// Go kind refuses one of its values.
func pgFieldArray(field *FieldSchema, elem core.FieldType, value any) (any, error) {
	arr, err := pgArray(elem, value)
	if errors.Is(err, errNoCommonInteger) {
		return nil, valueMismatch(field, err)
	}
	if err != nil {
		return nil, fmt.Errorf("field %s: %w", field.ExternalName, err)
	}
	return arr, nil
}

// pgArray converts normalized array elements into the typed slice pgx
// encodes as the column's array type. UUIDs bind as their canonical text:
// pgx encodes a []string into uuid[] in every query mode, while a slice of a
// UUID type needs a type registration the caller's connection may not have.
func pgArray(elem core.FieldType, value any) (any, error) {
	items, ok := core.AnySlice(value)
	if !ok {
		return nil, fmt.Errorf("an array column requires an array value, got %s", gowalker.TypeText(reflect.TypeOf(value)))
	}
	switch elem {
	case core.FieldTypeString:
		return typedSlice(items, func(v any) (string, error) { return textValue(OpContains, v) })
	case core.FieldTypeUUID:
		return typedSlice(items, func(v any) (string, error) {
			s, err := textValue(OpContains, v)
			if err != nil {
				return "", err
			}
			id, err := uuid.Parse(s)
			if err != nil {
				return "", err
			}
			return id.String(), nil
		})
	case core.FieldTypeDate:
		return typedSlice(items, func(v any) (time.Time, error) {
			normalized, err := core.NormalizeScalar(core.FieldTypeDate, reflect.Invalid, v)
			if err != nil {
				return time.Time{}, err
			}
			return time.Parse(time.DateOnly, normalized.(string))
		})
	case core.FieldTypeTimestamp:
		return typedSlice(items, func(v any) (time.Time, error) {
			s, err := textValue(OpContains, v)
			if err != nil {
				return time.Time{}, err
			}
			return time.Parse(time.RFC3339Nano, s)
		})
	case core.FieldTypeTime, core.FieldTypeInterval, core.FieldTypeInet, core.FieldTypeCIDR, core.FieldTypeMACAddr:
		// Canonical text, which the column's array type parses; an
		// interval's is read as interval[] (intervalArrayOrder).
		return typedSlice(items, func(v any) (string, error) {
			canonical, err := core.NormalizeScalar(elem, reflect.Invalid, v)
			if err != nil {
				return "", err
			}
			s, ok := canonical.(string)
			if !ok {
				return "", fmt.Errorf("array element %v has no %s text", v, elem)
			}
			return s, nil
		})
	case core.FieldTypeInt:
		if i := slices.IndexFunc(items, func(v any) bool { n, ok := v.(uint64); return ok && n > math.MaxInt64 }); i >= 0 {
			// An unsigned field's values above int64, for a numeric column.
			return typedSlice(items, func(v any) (uint64, error) {
				switch n := v.(type) {
				case uint64:
					return n, nil
				case int64:
					if n >= 0 {
						return uint64(n), nil
					}
					return 0, fmt.Errorf("%w: %d and %v", errNoCommonInteger, n, items[i])
				}
				return 0, fmt.Errorf("array element %v is not an integer", v)
			})
		}
		return typedSlice(items, func(v any) (int64, error) {
			switch n := v.(type) {
			case int64:
				return n, nil
			case uint64:
				return int64(n), nil // at most math.MaxInt64: checked above
			}
			return 0, fmt.Errorf("array element %v is not an integer", v)
		})
	case core.FieldTypeFloat:
		return typedSlice(items, func(v any) (float64, error) { return core.NormalizeFloat(v, 0) })
	case core.FieldTypeBool:
		return typedSlice(items, func(v any) (bool, error) {
			b, ok := v.(bool)
			if !ok {
				return false, fmt.Errorf("array element %v is not a boolean", v)
			}
			return b, nil
		})
	}
	return nil, fmt.Errorf("arrays of %s have no PostgreSQL array type", elem)
}

// elementType is the one scalar type every normalized element of value has,
// or "" when they differ or value is not an array.
func elementType(value any) core.FieldType {
	items, ok := core.AnySlice(value)
	if !ok {
		return ""
	}
	var elem core.FieldType
	for _, v := range items {
		var t core.FieldType
		switch v.(type) {
		case string:
			t = core.FieldTypeString
		case int64, uint64:
			t = core.FieldTypeInt
		case float64:
			t = core.FieldTypeFloat
		case bool:
			t = core.FieldTypeBool
		default:
			return ""
		}
		if elem != "" && t != elem {
			return ""
		}
		elem = t
	}
	return elem
}

func typedSlice[T any](items []any, conv func(any) (T, error)) ([]T, error) {
	out := make([]T, len(items))
	for i, v := range items {
		t, err := conv(v)
		if err != nil {
			return nil, err
		}
		out[i] = t
	}
	return out, nil
}

// geoCondition renders PostGIS predicates. Filter coordinates are WGS 84:
// `$near` measures on the geography type (meters); `$within` (boundary
// inclusive) and `$intersects` compare planar geometry in the column's
// SRID. SQLiteDialect and Evaluate decide JSONB points alike through
// internal/geo.
func (d PostgresDialect) geoCondition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	return pgGeoCondition(d, field, op, value, bind)
}

func pgGeoCondition(d postgresFamily, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	err := validateGeoValue(field, value)
	if err != nil {
		return "", err
	}
	switch v := value.(type) {
	case *GeoDistance:
		if op != OpNear {
			break
		}
		meters, err := ParseDistance(v.Distance)
		if err != nil {
			return "", err
		}
		center := "ST_SetSRID(ST_MakePoint(" + bind(v.Lon) + ", " + bind(v.Lat) + "), 4326)::geography"
		return "ST_DWithin(" + pgGeography(d, field) + ", " + center + ", " + bind(meters) + ")", nil
	case *GeoBoundingBox:
		envelope := "ST_MakeEnvelope(" + bind(v.TopLeft.Lon) + ", " + bind(v.BottomRight.Lat) + ", " +
			bind(v.BottomRight.Lon) + ", " + bind(v.TopLeft.Lat) + ", 4326)"
		return pgShapePredicate(d, field, op, envelope)
	case *GeoPolygon:
		return pgShapePredicate(d, field, op, "ST_GeomFromText("+bind(polygonWKT(v))+", 4326)")
	}
	return "", fmt.Errorf("geo operator %s: unexpected value %s", op, gowalker.TypeText(reflect.TypeOf(value)))
}

func pgShapePredicate(d dialect.Dialect, field *FieldSchema, op FilterOperator, shape string) (string, error) {
	geom, srid := pgGeometry(d, field)
	if srid != wgs84 {
		shape = "ST_Transform(" + shape + ", " + strconv.Itoa(srid) + ")"
	}
	switch op {
	case OpWithin:
		return "ST_CoveredBy(" + geom + ", " + shape + ")", nil
	case OpIntersects:
		return "ST_Intersects(" + geom + ", " + shape + ")", nil
	}
	return "", fmt.Errorf("geo operator %s does not take a shape", op)
}

// pgGeometry returns the field as geometry and the SRID it is in.
func pgGeometry(d dialect.Dialect, field *FieldSchema) (string, int) {
	cfg := field.GeoConfig
	switch {
	case cfg == nil || cfg.StorageType == GeoStorageJSONB:
		return pgJSONBPoint(d, field), wgs84
	case cfg.StorageType == GeoStorageGeography:
		return field.sql(d) + "::geometry", wgs84
	}
	return field.sql(d), cfg.SRID
}

// pgGeography returns the field as WGS 84 geography.
func pgGeography(d dialect.Dialect, field *FieldSchema) string {
	cfg := field.GeoConfig
	switch {
	case cfg == nil || cfg.StorageType == GeoStorageJSONB:
		return pgJSONBPoint(d, field) + "::geography"
	case cfg.StorageType == GeoStorageGeography:
		return field.sql(d)
	case cfg.SRID != wgs84:
		return "ST_Transform(" + field.sql(d) + ", 4326)::geography"
	}
	return field.sql(d) + "::geography"
}

// pgJSONBPoint builds the point geometry of a JSONB {lat, lon} column, each
// key a string literal (QuoteLiteral).
func pgJSONBPoint(d dialect.Dialect, field *FieldSchema) string {
	latKey, lonKey := geoKeys(field)
	return fmt.Sprintf("ST_SetSRID(ST_MakePoint((%s->>%s)::float8, (%s->>%s)::float8), 4326)",
		field.sql(d), d.QuoteLiteral(lonKey), field.sql(d), d.QuoteLiteral(latKey))
}

// MarshalValue serializes a value for PostgreSQL parameter binding.
//
// pgx handles per-column-type encoding from Go values: Go slices like
// []string / []int become native PG arrays (text[], int[], uuid[]),
// while maps and unknown structs become JSONB via pgx's default codec.
// Pre-marshaling to JSON text breaks native array columns, which reject
// the JSON literal `"[]"` (PG expects `'{}'`).
//
// Map/object payloads still need an up-front JSON encode because pgx
// can't decide between a hstore and a JSONB column for an arbitrary
// map[string]any without an OID hint, and the project standardizes on
// JSONB for those.
func (d PostgresDialect) MarshalValue(value any, t core.TypeInfo) (any, error) {
	return pgMarshalValue(d, value, t)
}

func pgMarshalValue(d postgresFamily, value any, t core.TypeInfo) (any, error) {
	if t.Type == core.FieldTypeDate {
		normalized, err := boundScalar(core.FieldTypeDate, value)
		if err != nil || normalized == nil {
			return normalized, err
		}
		return time.Parse(time.DateOnly, normalized.(string))
	}

	if _, ok := value.(driver.Valuer); ok && !t.SQLType.IsJSON() {
		return value, nil // a database value the driver encodes, not a document
	}
	switch t.Type {
	case core.FieldTypeJSON, core.FieldTypeObject:
		b, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case core.FieldTypeArray:
		// A typed slice: pgx encodes it in every query mode, including
		// QueryExecModeExec and the simple protocol, where no statement
		// description tells it the column's type and []any cannot be encoded.
		elem := t.Elem
		if elem == "" {
			elem = elementType(value) // a hand-built schema naming no element type
		}
		if elem == "" {
			return value, nil
		}
		return pgArray(elem, value)
	default:
		return value, nil
	}
}

// StoresAsText reports false: PostgreSQL stores every value in a type of
// its own, which the driver scans.
func (PostgresDialect) StoresAsText(t core.FieldType) bool {
	return pgStoresAsText(t)
}

func pgStoresAsText(core.FieldType) bool { return false }

// CTEMaterializeHint returns " MATERIALIZED" so PG ≥ 12 doesn't inline a
// multi-referenced CTE. Critical for BuildFacetQuery so the policy-merged
// filter scan happens exactly once for the whole facet response.
func (PostgresDialect) CTEMaterializeHint() string {
	return pgCTEMaterializeHint()
}

func pgCTEMaterializeHint() string { return " MATERIALIZED" }

// RowLock locks selected rows until the transaction ends.
func (PostgresDialect) RowLock() string {
	return pgRowLock()
}

func pgRowLock() string { return " FOR UPDATE" }

// ReadColumn reads network and interval values as text, since pgx scans
// their binary encoding into no string: an inet in its display form (abbrev
// drops a host's /32 or /128), a cidr in its output form, an interval as
// its canonical ISO 8601 text (isoInterval), and an array element by
// element, in order, with NULL kept.
func (d PostgresDialect) ReadColumn(column string, t core.SQLType) string {
	return pgReadColumn(d, column, t)
}

func pgReadColumn(d postgresFamily, column string, t core.SQLType) string {
	switch t {
	case core.SQLInet:
		return "abbrev(" + column + ")"
	case core.SQLCIDR:
		return column + "::text"
	case core.SQLInterval:
		return d.intervalText(column)
	case core.SQLInetArray:
		return pgArrayOf(column, "abbrev(a)")
	case core.SQLCIDRArray:
		return column + "::text[]"
	case core.SQLIntervalArray:
		return pgArrayOf(column, d.intervalText("a"))
	}
	return column
}

// pgArrayOf maps each element a of an array column through expr, in order,
// NULL elements and a NULL array kept.
func pgArrayOf(column, expr string) string {
	return "CASE WHEN " + column + " IS NULL THEN NULL ELSE ARRAY(SELECT " + expr + " FROM unnest(" + column +
		") WITH ORDINALITY AS u(a, n) ORDER BY n) END"
}

// foldedLike is `$ilike`: ILIKE, which lower-cases each character as
// MatchLike does under the column's code-point collation (pg_c_utf8), or
// ASCII letters alone under "C".
func (PostgresDialect) foldedLike(expr, pattern string, bind func(any) string) string {
	return expr + " ILIKE " + bind(pattern) + ` ESCAPE '\'`
}

// intervalText reads an interval as its canonical ISO 8601 text
// (isoInterval). An infinite interval reads as "infinity" or "-infinity",
// which core.Interval refuses.
func (PostgresDialect) intervalText(column string) string {
	return isoInterval(column, "WHEN NOT isfinite("+column+") THEN "+column+"::text ", "", "")
}

// isoInterval renders an interval as the text IntervalStyle iso_8601 writes,
// which is core.Interval's canonical text, under whatever style the session
// has: a cast to text would follow the session. Each field is extracted and
// written with its own sign; trim_scale drops the seconds' trailing zeros.
// nonFinite is the CASE branch, if any, that reads an infinite interval;
// whole and seconds cast the extracted fields to the types that write as
// written here, where extract's own type does not ("" where it does).
func isoInterval(column, nonFinite, whole, seconds string) string {
	return "(SELECT CASE WHEN " + column + " IS NULL THEN NULL " + nonFinite +
		"WHEN iso_y = 0 AND iso_mo = 0 AND iso_d = 0 AND iso_h = 0 AND iso_mi = 0 AND iso_s = 0 THEN 'PT0S'" +
		" ELSE 'P' || CASE WHEN iso_y <> 0 THEN iso_y || 'Y' ELSE '' END || CASE WHEN iso_mo <> 0 THEN iso_mo || 'M' ELSE '' END" +
		" || CASE WHEN iso_d <> 0 THEN iso_d || 'D' ELSE '' END || CASE WHEN iso_h <> 0 OR iso_mi <> 0 OR iso_s <> 0 THEN 'T' ELSE '' END" +
		" || CASE WHEN iso_h <> 0 THEN iso_h || 'H' ELSE '' END || CASE WHEN iso_mi <> 0 THEN iso_mi || 'M' ELSE '' END" +
		" || CASE WHEN iso_s <> 0 THEN trim_scale(iso_s) || 'S' ELSE '' END END" +
		" FROM (SELECT extract(year FROM " + column + ")" + whole + " AS iso_y, extract(month FROM " + column + ")" + whole + " AS iso_mo," +
		" extract(day FROM " + column + ")" + whole + " AS iso_d, extract(hour FROM " + column + ")" + whole + " AS iso_h," +
		" extract(minute FROM " + column + ")" + whole + " AS iso_mi, extract(second FROM " + column + ")" + seconds + " AS iso_s) AS iso_fields)"
}

// DecimalValue reads a decimal column as it is (numeric is exact), a member
// as PathExpr's numeric, and a parameter cast to numeric: pgx sends a string
// in text format, which numeric parses exactly.
func (d PostgresDialect) DecimalValue(o DecimalOperand) string {
	return pgDecimalValue(d, o)
}

func pgDecimalValue(d postgresFamily, o DecimalOperand) string {
	switch o.source {
	case decimalFromColumn:
		return o.sql
	case decimalFromMember:
		return d.PathExpr(o.path, core.FieldTypeDecimal)
	case decimalFromParam:
		return o.sql + "::numeric"
	}
	panic(o.invalid())
}

// DecimalOrder is DecimalValue: numeric orders exactly.
func (d PostgresDialect) DecimalOrder(o DecimalOperand) string {
	return pgDecimalOrder(d, o)
}

func pgDecimalOrder(d postgresFamily, o DecimalOperand) string { return d.DecimalValue(o) }

// codePointPair collates the column, which an index in the same collation
// serves.
func (d PostgresDialect) codePointPair(column, operand string) (string, string) {
	return pgCodePointPair(d, column, operand)
}

func pgCodePointPair(d postgresFamily, column, operand string) (string, string) {
	return d.CodePointOrder(column), operand
}

// CodePointOrder applies the dialect's Collation. A column declared with the
// same collation is indexed
// in the order every keyset sort and string range filter compiles to.
func (d PostgresDialect) CodePointOrder(expr string) string {
	return expr + " COLLATE " + d.Collation.String()
}

// pgDocument is a document column read as jsonb, whatever its storage.
func pgDocument(d dialect.Dialect, field *FieldSchema) string {
	if field.Storage == "" || field.Storage == StorageJSONB {
		return field.sql(d)
	}
	return "(" + field.sql(d) + ")::jsonb"
}

// elementRows reads a JSON array as jsonb_array_elements, an array path's
// member when it is one, and an array column with unnest.
func (d PostgresDialect) elementRows(f *FieldSchema, alias string) string {
	return pgElementRows(d, f, alias)
}

func pgElementRows(d postgresFamily, f *FieldSchema, alias string) string {
	var array string
	switch {
	case f.Path != nil:
		array = pgMember(d, pgPathDocument(d, f.Path), f.Path.Segments)
	case f.DataType == core.FieldTypeArray:
		return "unnest(" + f.sql(d) + ") AS " + alias + "(v)"
	default:
		array = pgDocument(d, f)
	}
	return "jsonb_array_elements(CASE WHEN jsonb_typeof(" + array + ") = 'array' THEN " + array + " END) AS " + alias + "(v)"
}

func (PostgresDialect) objectElement(alias string) string {
	return pgObjectElement(alias)
}

func pgObjectElement(alias string) string { return alias + ".v" }

// scalarElement reads a native array column's element as it is, and a JSON
// array's as an element path (PathExpr).
func (PostgresDialect) scalarElement(f *FieldSchema, alias string) *FieldSchema {
	return pgScalarElement(f, alias)
}

func pgScalarElement(f *FieldSchema, alias string) *FieldSchema {
	e := bound(elementOf(f))
	if f.Path == nil {
		// Each element is a value of the array column, which types it.
		e.stored, _ = f.storedColumn()
		e.Table, e.Column, e.Expr = "", "", alias+".v"
		return &e
	}
	e.Table, e.Column, e.Expr = "", "", ""
	e.Path = &JSONPath{alias: alias, Storage: StorageJSONB, element: true}
	return &e
}

// containsElement renders `$some` of a string, boolean or number element of
// a jsonb array path equal to a value (`$eq`) as `doc @> fragment`, and to
// one of at most ContainmentMaxValues values (`$in`) as `doc @> ANY(...)`,
// each fragment the path's objects down to a one-element array. Containment
// holds exactly when the member is an array with an equal element; the
// document's NULL test keeps a NULL document False rather than Unknown, so
// `$some` stays two-valued under any negation. Decimals keep the element
// table (a decimal element may be held as a string).
func (d PostgresDialect) containsElement(f *FieldSchema, cond *FilterNode, bind func(any) string) (string, bool, error) {
	return pgContainsElement(d, f, cond, bind)
}

func pgContainsElement(d postgresFamily, f *FieldSchema, cond *FilterNode, bind func(any) string) (string, bool, error) {
	p := f.Path
	if p == nil || p.Storage != StorageJSONB || !containable(f.Elem) ||
		cond == nil || cond.Field == nil || !isElement(cond.Field) {
		return "", false, nil
	}
	fragment := func(v any) (string, error) { return containmentFragment(p.Segments, []any{v}) }
	switch cond.Op {
	case OpEq:
		if cond.Value == nil {
			return "", false, nil // `= NULL` holds for no element; [null] would contain it
		}
		frag, err := fragment(cond.Value)
		if err != nil {
			return "", false, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
		return "(" + p.document(d) + " IS NOT NULL AND " + p.document(d) + " @> " + bind(frag) + "::jsonb)", true, nil
	case OpIn:
		members, ok := core.AnySlice(cond.Value)
		if !ok || len(members) == 0 || len(members) > d.containmentMaxValues() || slices.Contains(members, nil) {
			return "", false, nil
		}
		frags, err := typedSlice(members, fragment)
		if err != nil {
			return "", false, fmt.Errorf("field %s: %w", f.ExternalName, err)
		}
		return "(" + p.document(d) + " IS NOT NULL AND " + d.containsAny(p.document(d), frags, bind) + ")", true, nil
	}
	return "", false, nil
}

// timestampKey renders a TIMESTAMPTZ as its UTC wall time, which no session
// DateStyle or TimeZone changes, at microseconds, PostgreSQL's precision,
// padded to the canonical nine digits. An infinite timestamp has no key.
func (PostgresDialect) timestampKey(expr string) string {
	return pgTimestampKey(expr)
}

func pgTimestampKey(expr string) string {
	return "to_char((" + expr + ") AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"000Z\"')"
}

// checkTermsFacet keys every terms facet.
func (PostgresDialect) checkTermsFacet(*FieldSchema) error { return nil }

// checkKeyType orders every key type.
func (PostgresDialect) checkKeyType(core.FieldType) error { return nil }

// networkOrder is expr read as its type, inet or cidr, which PostgreSQL
// orders as core.NetworkKey does (network_cmp). On a column of that type
// the cast is no expression at all, so the column's index, the primary
// key's included, serves the order; a text column holding the values is
// read as the type.
func (PostgresDialect) networkOrder(expr string, t core.FieldType) string {
	return "(" + expr + ")::" + string(t)
}

// intervalOrder is an interval column as it is: PostgreSQL compares its
// own type by value (interval_cmp_value), so the column's index serves
// equality and sets. A bound text is read as an interval, which parses ISO
// 8601.
func (PostgresDialect) intervalOrder(o intervalOperand) string {
	if o.text {
		return o.sql + "::interval"
	}
	return o.sql
}

// intervalArrayOrder is an interval array column as it is, whose
// containment compares its elements by value, and a bound array of
// canonical texts read as one: pgx sends a []string as text[], whose
// elements interval parses.
func (PostgresDialect) intervalArrayOrder(o intervalOperand) string {
	if o.text {
		return o.sql + "::text[]::interval[]"
	}
	return o.sql
}

// enumOrder is expr: PostgreSQL orders an enum by its labels' sort order,
// the order its type declares them in, so the column itself orders and
// its index, the primary key's included, serves the order. A bound is
// read as the column's enum type.
func (PostgresDialect) enumOrder(expr string, _ *core.Enum) string { return expr }

// numberMember is pgNumberMember: jsonb writes a number plain.
func (PostgresDialect) numberMember(kind, text string) string { return pgNumberMember(kind, text) }

// WithCatalog is d: PostgreSQL types every parameter pgx binds itself, an
// untyped literal (the simple protocol's) by the column it meets, a domain
// parameter as its base type is read.
func (d PostgresDialect) WithCatalog(core.Catalog) Dialect { return d }

// Typed is nil: PostgreSQL types every parameter itself (WithCatalog).
func (PostgresDialect) Typed(iter.Seq[string]) error { return nil }

// castArray is param: PostgreSQL types an array by the column it meets.
func (PostgresDialect) castArray(_ *FieldSchema, param string) (string, error) { return param, nil }

// AssignedParam is param: PostgreSQL types a written value by its column.
func (PostgresDialect) AssignedParam(_, _, param string) (string, error) { return param, nil }

// nanLast is expr: float8 and numeric order NaN after +Infinity.
func (PostgresDialect) nanLast(expr string, _ core.FieldType) string { return expr }

// sortClasses is nil: an index orders NaN after +Infinity and NULLs last
// (CREATE INDEX … NULLS LAST), as the keyset walks.
func (PostgresDialect) sortClasses(CursorKey, string) []keyClass { return nil }

// nanOrdered is comparison: PostgreSQL holds NaN greater than every number.
func (PostgresDialect) nanOrdered(_ *FieldSchema, _ string, _ bool, comparison string) string {
	return comparison
}

// numberKey reads a path member and a decimal as the numeric FieldExpr
// renders, exactly; trim_scale drops the scale a literal was written with
// (7.0, 1.50). A float column's key is its shortest text at the field's
// precision, which float8 and float4 output give while extra_float_digits
// is positive (PostgreSQL's default), read as numeric for plain notation.
// A float's or a decimal column's NaN and infinities have none
// (core.NonFinite); a JSON member holds none.
func (d PostgresDialect) numberKey(f *FieldSchema) string {
	return pgNumberKey(d, f)
}

func pgNumberKey(d postgresFamily, f *FieldSchema) string {
	expr := FieldExpr(d, f)
	switch {
	case f.Path != nil:
		return "trim_scale(" + expr + ")::text"
	case f.DataType == core.FieldTypeDecimal:
		text := "trim_scale(" + expr + ")::text"
		return finiteKey(text, text)
	case f.DataType == core.FieldTypeInt:
		return "(" + expr + ")::text"
	}
	text := "(" + expr + ")::float8::text"
	if f.NumberKind == reflect.Float32 {
		text = "(" + expr + ")::float4::text"
	}
	return finiteKey(text, text+"::numeric::text")
}

// finiteKey is key, or NULL where text, the number's output, is NaN or an
// infinity, which no facet keys.
func finiteKey(text, key string) string {
	return "(CASE WHEN " + text + " IN ('NaN', 'Infinity', '-Infinity') THEN NULL ELSE " + key + " END)"
}

// PathExpr renders p's typed value for PostgreSQL. The document is read as
// jsonb and the member one object key at a time (pgMember); jsonb_typeof
// selects the member's JSON kind before any cast, so a wrong-typed member is
// NULL rather than a cast error. An element path
// reads its row's element, jsonb_array_elements' v.
func (d PostgresDialect) PathExpr(p *JSONPath, t core.FieldType) string {
	return pgPathExpr(d, p, t)
}

func pgPathExpr(d postgresFamily, p *JSONPath, t core.FieldType) string {
	if p.element {
		v := p.document(d) + ".v"
		return pgTypedMember(d, t, "jsonb_typeof("+v+")", "("+v+" #>> '{}')")
	}
	doc := pgPathDocument(d, p)
	return pgTypedMember(d, t, "jsonb_typeof("+pgMember(d, doc, p.Segments)+")", "("+pgMemberText(d, doc, p.Segments)+")")
}

func (PostgresDialect) textKey(expr string) string {
	return pgTextKey(expr)
}

func pgTextKey(expr string) string { return expr + "::text" }

// search matches the fields' text search vector against the query's.
func (d PostgresDialect) search(schema *SearchSchema, query string, startIdx int) (*searchCondition, error) {
	return pgSearch(d, schema, query, startIdx)
}

func pgSearch(d postgresFamily, schema *SearchSchema, query string, startIdx int) (*searchCondition, error) {
	return buildPostgresSearch(schema, d, query, startIdx)
}
