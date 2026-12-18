package filter

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"iter"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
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
//
// Its exported write methods (AssignedParam, MergePatch, InsertRows and
// the rest) are provider plumbing for the internal write contract
// (internal/sqlwrite), exported because Go needs exported names to
// satisfy an interface declared in another package; they stay outside
// Dialect's contract and carry no compatibility promise.
type PostgresDialect struct {
	dialect.Postgres
	Collation            PostgresCollation
	ContainmentMaxValues int
	// catalog is what WithCatalog gave, nil for none: a pointer, so the
	// dialect stays comparable.
	catalog *core.Catalog
}

// DefaultContainmentMaxValues is the largest `$in` set a jsonb path
// compares by containment when PostgresDialect.ContainmentMaxValues is 0.
// A larger set joins its members as one unnested array, which a hash
// serves in any plan.
const DefaultContainmentMaxValues = 256

// PostgresCollation is a PostgreSQL collation that orders strings by code
// point — the order SQLite's BINARY, Evaluate and cursor values use — so
// the values are closed: CollationPgCUTF8 and CollationC. Another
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
	panic("quarry: PostgresCollation(" + strconv.Itoa(int(c)) + ") is no collation")
}

// Condition renders one predicate; see Dialect.Condition.
func (d PostgresDialect) Condition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	condition, err := pgCondition(d, field, op, value, bind)
	return condition, err
}

func pgCondition(d postgresFamily, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	expr := FieldExpr(d, field)
	if op == OpNull || op == OpNotNull {
		sql, _, err := comparison(expr, op, nil, bind)
		return sql, err
	}
	err := storedIntegers(field, value)
	if err != nil {
		return "", err
	}
	switch {
	case field.DataType == core.FieldTypeGeo:
		var condition string
		condition, err = d.geoCondition(field, op, value, bind)
		return condition, err
	case core.IsDocument(field.DataType):
		if op == OpHasKey {
			key, err := textValue(op, value)
			if err != nil {
				return "", err
			}
			// The ? operator, not jsonb_exists(): only the operator can use a
			// GIN index on the column.
			condition := pgDocument(d, field) + " ? " + bind(key)
			return condition, nil
		}
		doc, err := json.Marshal(value)
		if err != nil {
			err = fmt.Errorf("marshal %s document: %w", field.ExternalName, err)
			return "", err
		}
		col := pgDocument(d, field)
		switch op {
		case OpEq:
			condition := col + " = " + bind(string(doc)) + "::jsonb"
			return condition, nil
		case OpNe:
			condition := col + " <> " + bind(string(doc)) + "::jsonb"
			return condition, nil
		case OpContains:
			condition := col + " @> " + bind(string(doc)) + "::jsonb"
			return condition, nil
		}
		err = unsupportedOperator(field, op)
		return "", err
	case field.DataType == core.FieldTypeArray:
		if op != OpContains {
			err = unsupportedOperator(field, op)
			return "", err
		}
		array, err := pgTextArray(core.TypeInfo{Type: field.Elem, NumberKind: field.NumberKind}, value)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.ExternalName, err)
			return "", err
		}
		if field.Elem == core.FieldTypeInterval {
			column := d.intervalArrayOrder(intervalColumn(expr))
			contained := d.intervalArrayOrder(intervalParam(bind(array)))
			condition := column + " @> " + contained
			return condition, nil
		}
		// The parameter takes the column's array type, which reads the texts.
		param, err := d.castArray(field, bind(array))
		if err != nil {
			return "", err
		}
		condition := expr + " @> " + param
		return condition, nil
	}

	switch op {
	case OpContains:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		condition := expr + " LIKE " + bind("%"+EscapeLike(s)+"%") + ` ESCAPE '\'`
		return condition, nil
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
			condition := d.foldedLike(expr, s, bind)
			return condition, nil
		}
		condition := expr + " LIKE " + bind(s) + ` ESCAPE '\'`
		return condition, nil
	}
	if op == OpIn || op == OpNin {
		var condition string
		condition, err = membership(op, value, func(members []any, in bool) (string, error) {
			memberSet, memberSetErr := d.memberSet(field, members, in, bind)
			return memberSet, memberSetErr
		})
		return condition, err
	}
	if isOrdering(op) && orderedAsText(field) {
		expr = d.CodePointOrder(expr)
	}
	compare := expr
	var sql string
	var ok bool
	switch field.DataType {
	case core.FieldTypeDecimal:
		compare = d.decimalOrder(fieldDecimal(d, field))
		sql, ok, err = decimalComparison(d, field, op, value, bind)
	case core.FieldTypeInterval:
		sql, ok, err = intervalComparison(d, field, op, value, bind)
	default:
		operand := value
		if core.IsKeyType(field.DataType) {
			operand, err = pgParam(core.TypeInfo{Type: field.DataType, NumberKind: field.NumberKind}, value)
			if err != nil {
				err = fmt.Errorf("field %s: %w", field.ExternalName, err)
				return "", err
			}
		}
		sql, ok, err = comparison(expr, op, operand, bind)
	}
	switch {
	case !ok:
		err = unsupportedOperator(field, op)
		return "", err
	case err != nil:
		return "", err
	case isOrdering(op):
		condition := d.nanOrdered(field, compare, op == OpGt || op == OpGte, sql)
		return condition, nil
	}
	return sql, nil
}

// membership renders a set, bound as one array parameter. A column compares
// with `= ANY` its members, each bound as `$eq` binds it (pgSetParam), the
// parameter taking the column's own array type, so the column's equality
// applies and its index serves the set. A path's value has the type PathExpr renders,
// so its set joins the array unnested to that type (setRows): a hash serves
// it in every plan, where under a generic plan `= ANY` probes a parameter's
// array member by member for each row.
func (d PostgresDialect) memberSet(field *FieldSchema, members []any, in bool, bind func(any) string) (string, error) {
	memberSet, err := pgMemberSet(d, field, members, in, bind)
	return memberSet, err
}

func pgMemberSet(d postgresFamily, field *FieldSchema, members []any, in bool, bind func(any) string) (string, error) {
	expr := FieldExpr(d, field)
	if field.Path != nil {
		set, err := d.setRows(field, members, bind)
		if err != nil {
			return "", err
		}
		if in {
			memberSet := expr + " IN (" + set + ")"
			return memberSet, nil
		}
		memberSet := expr + " NOT IN (" + set + ")"
		return memberSet, nil
	}
	param, err := pgSetParam(d, field, members, bind)
	if err != nil {
		return "", err
	}
	if in {
		memberSet := expr + " = ANY(" + param + ")"
		return memberSet, nil
	}
	memberSet := expr + " <> ALL(" + param + ")"
	return memberSet, nil
}

// setRows is a path's set members, bound as one text array parameter,
// unnested to rows of v, the type PathExpr reads the path as.
func (d PostgresDialect) setRows(field *FieldSchema, members []any, bind func(any) string) (string, error) {
	setRows, err := pgSetRows(d, field, members, bind)
	return setRows, err
}

func pgSetRows(d postgresFamily, field *FieldSchema, members []any, bind func(any) string) (string, error) {
	if field.Path == nil {
		err := fmt.Errorf("field %s: a set is read as rows only for a path", field.ExternalName)
		return "", err
	}
	var text func(any) (string, error)
	cast := ""
	switch field.DataType {
	case core.FieldTypeInt, core.FieldTypeFloat, core.FieldTypeDecimal:
		// Exact decimal text, cast as the path's number is.
		text, cast = core.DecimalText, "::numeric"
	case core.FieldTypeBool:
		text = func(v any) (string, error) {
			conv, canonicalTextErr := core.CanonicalText(core.TypeInfo{Type: core.FieldTypeBool}, v)
			return conv, canonicalTextErr
		}
		cast = "::boolean"
	default: // string, timestamp and UUID members compare as their canonical text
		text = func(v any) (string, error) {
			conv, textValueErr := textValue(OpIn, v)
			return conv, textValueErr
		}
	}
	texts, err := typedSlice(members, text)
	if err != nil {
		err = fmt.Errorf("field %s: %w", field.ExternalName, err)
		return "", err
	}
	array := pgArray(texts)
	set := "unnest(" + bind(array) + "::text[])" + cast
	setRows := "SELECT " + set + " AS v"
	return setRows, nil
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
	twoValuedCondition, valuedCondition, err := pgTwoValuedCondition(d, field, op, value, bind)
	return twoValuedCondition, valuedCondition, err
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
			err = fmt.Errorf("field %s: %w", field.ExternalName, err)
			return "", false, err
		}
		s := p.document(d) + " @> " + bind(fragment) + "::jsonb"
		return s, true, nil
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
			err = fmt.Errorf("field %s: %w", field.ExternalName, err)
			return "", false, err
		}
		s := p.document(d) + " @> " + bind(fragment) + "::jsonb"
		return s, true, nil
	case OpIn:
		members, ok := core.AnySlice(value)
		matched := !ok || len(members) == 0 || len(members) > d.containmentMaxValues() || slices.Contains(members, nil)
		if matched {
			return "", false, nil
		}
		sql, err := d.memberIn(p, members, bind)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.ExternalName, err)
			return "", false, err
		}
		return sql, true, nil
	}
	return "", false, nil
}

// memberIn compares the member by containment of one of members'
// fragments, `doc @> ANY(fragments)` (containsAny).
func (d PostgresDialect) memberIn(p *JSONPath, members []any, bind func(any) string) (string, error) {
	fragments, err := typedSlice(members, func(v any) (string, error) {
		conv, err := containmentFragment(p.Segments, v)
		return conv, err
	})
	if err != nil {
		return "", err
	}
	memberIn := d.containsAny(p.document(d), fragments, bind)
	return memberIn, nil
}

// containsAny renders doc containing one of fragments, bound as one array
// literal (pgArray): `doc @> ANY(fragments)`, which a GIN index on doc
// serves.
func (PostgresDialect) containsAny(doc string, fragments []string, bind func(any) string) string {
	array := pgArray(fragments)
	containsAny := doc + " @> ANY(" + bind(array) + "::jsonb[])"
	return containsAny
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
		err = fmt.Errorf("marshal containment fragment: %w", err)
		return "", err
	}
	fragment := string(b)
	return fragment, nil
}

// pgParam is v, a value of a column of type t, as a PostgreSQL parameter
// carries it: NULL, or the value's text (pgText), which the parameter's
// type — the column's, or a cast's where no column types it — reads
// whatever type stores the field (a date in a text column, an integer in
// a text one). pgx encodes a typed Go value only into its own type's
// column, and into another as a text that differs by query mode (a
// time.Time's Go String in a text column), so no field value binds as one.
func pgParam(t core.TypeInfo, v any) (any, error) {
	text, present, err := pgValueText(t, v)
	if err != nil || !present {
		return nil, err
	}
	return text, nil
}

// pgValueText is v, a value of a column of type t, as its text (pgText),
// present false where v is NULL.
func pgValueText(t core.TypeInfo, v any) (text string, present bool, err error) {
	kind := t.NumberKind
	if t.Type == core.FieldTypeFloat {
		// The float as it is, not rounded to a float32 field's precision:
		// pgText writes it exactly, which a real column then rounds.
		kind = reflect.Invalid
	}
	held, present, err := core.StoredScalar(t.Type, kind, v)
	if err != nil || !present {
		return "", false, err
	}
	text, err = pgText(t, held)
	if err != nil {
		return "", false, err
	}
	return text, true, nil
}

// pgText is held, a value of a column of type t in its canonical form
// (core.StoredScalar), as text: its canonical text (core.CanonicalText),
// but a float's shortest text that reads back as the same float64
// (strconv's 'g', -1), -0 kept, and the non-finite values float8 holds as
// float8 and numeric spell them (NaN, Infinity, -Infinity), as is a
// decimal column's (core.NonFinite).
func pgText(t core.TypeInfo, held any) (string, error) {
	switch {
	case t.Type == core.FieldTypeFloat:
		f, ok := held.(float64)
		if !ok {
			err := fmt.Errorf("float value %s has no text", gowalker.TypeText(reflect.TypeOf(held)))
			return "", err
		}
		text := pgFloatText(f)
		return text, nil
	case core.NonFinite(t.Type, held):
		text := held.(string)
		return text, nil
	}
	text, err := core.CanonicalText(t, held)
	return text, err
}

// pgFloatText is f as float8's input reads it back bit for bit: the
// shortest decimal that rounds to f, NaN and the infinities as float8
// spells them.
func pgFloatText(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	floatText := strconv.FormatFloat(f, 'g', -1, 64)
	return floatText
}

// pgFloatParam binds f, a geo filter's coordinate or distance, as the text
// float8 reads back as f (pgFloatText), cast since no column types it.
func pgFloatParam(f float64, bind func(any) string) string {
	param := bind(pgFloatText(f)) + "::double precision"
	return param
}

// pgTextArray is value, a list of elem values, as the array literal
// (pgArray) a parameter of the column's array type reads: each element's
// text (pgArrayTexts).
func pgTextArray(elem core.TypeInfo, value any) (string, error) {
	texts, err := pgArrayTexts(elem, value)
	if err != nil {
		return "", err
	}
	literal := pgArray(texts)
	return literal, nil
}

// pgArrayTexts are the elements of value, a list of elem values, each as
// its text (pgValueText). No element type has a text for NULL, so a NULL
// element is an error.
func pgArrayTexts(elem core.TypeInfo, value any) ([]string, error) {
	items, ok := core.AnySlice(value)
	if !ok {
		err := fmt.Errorf("an array column requires an array value, got %s", gowalker.TypeText(reflect.TypeOf(value)))
		return nil, err
	}
	texts := make([]string, len(items))
	for i, v := range items {
		text, present, err := pgValueText(elem, v)
		if err != nil {
			err = fmt.Errorf("array element %d: %w", i, err)
			return nil, err
		}
		if !present {
			err = fmt.Errorf("array element %d is NULL, which a %s array parameter cannot hold", i, elem.Type)
			return nil, err
		}
		texts[i] = text
	}
	return texts, nil
}

// pgArray is texts as one array literal, written as PostgreSQL writes an
// array (array_out): an element quoted, its quotes and backslashes
// escaped, where it is empty, spells NULL or holds a delimiter, a brace, a
// quote, a backslash or white space, and bare otherwise (`{a,"b c",""}`).
// Every array parameter binds as one, a string, which pgx sends in the
// text format a parameter of any array type reads; a []string bound for an
// array of another type (bigint[], uuid[]) pgx encodes in binary first,
// which fails, formatting the whole slice into an error it discards before
// it sends the text. The simple protocol writes the literal into the
// statement untyped, where a change predicate's `(param)::text` is the
// literal's own text: written as array_out writes it, it is the text of a
// column holding those elements.
func pgArray(texts []string) string {
	size := len("{}")
	for _, text := range texts {
		size += len(`"",`) + len(text)
	}
	var b strings.Builder
	b.Grow(size)
	b.WriteByte('{')
	for i, text := range texts {
		if i > 0 {
			b.WriteByte(',')
		}
		if !pgArrayQuotes(text) {
			b.WriteString(text)
			continue
		}
		b.WriteByte('"')
		// A quote and a backslash are single bytes no UTF-8 sequence
		// holds otherwise, so the text is escaped byte by byte.
		for j := range len(text) {
			c := text[j]
			if c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	literal := b.String()
	return literal
}

// pgArrayQuotes reports whether array_out quotes text as an element: empty,
// NULL in any case, or holding a quote, a backslash, a brace, the comma
// delimiter or white space as PostgreSQL's scanner reads it.
func pgArrayQuotes(text string) bool {
	if text == "" || strings.EqualFold(text, "NULL") {
		return true
	}
	quoted := strings.ContainsAny(text, "\"\\{}, \t\n\r\v\f")
	return quoted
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
	geoCondition, err := pgGeoCondition(d, field, op, value, bind)
	return geoCondition, err
}

func pgGeoCondition(d postgresFamily, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	err := validateGeoValue(field, value)
	if err != nil {
		return "", err
	}
	number := func(f float64) string {
		number := pgFloatParam(f, bind)
		return number
	}
	switch v := value.(type) {
	case *GeoDistance:
		if op != OpNear {
			break
		}
		meters, err := parseDistance(v.Distance)
		if err != nil {
			return "", err
		}
		center := "ST_SetSRID(ST_MakePoint(" + number(v.Lon) + ", " + number(v.Lat) + "), 4326)::geography"
		geoCondition := "ST_DWithin(" + pgGeography(d, field) + ", " + center + ", " + number(meters) + ")"
		return geoCondition, nil
	case *GeoBoundingBox:
		envelope := "ST_MakeEnvelope(" + number(v.TopLeft.Lon) + ", " + number(v.BottomRight.Lat) + ", " +
			number(v.BottomRight.Lon) + ", " + number(v.TopLeft.Lat) + ", 4326)"
		geoCondition, pgShapePredicateErr := pgShapePredicate(d, field, op, envelope)
		return geoCondition, pgShapePredicateErr
	case *GeoPolygon:
		geoCondition, pgShapePredicateErr := pgShapePredicate(d, field, op, "ST_GeomFromText("+bind(polygonWKT(v))+", 4326)")
		return geoCondition, pgShapePredicateErr
	}
	geoOperatorErr := fmt.Errorf("geo operator %s: unexpected value %s", op, gowalker.TypeText(reflect.TypeOf(value)))
	return "", geoOperatorErr
}

func pgShapePredicate(d dialect.Dialect, field *FieldSchema, op FilterOperator, shape string) (string, error) {
	geom, srid := pgGeometry(d, field)
	if srid != wgs84 {
		shape = "ST_Transform(" + shape + ", " + strconv.Itoa(srid) + ")"
	}
	switch op {
	case OpWithin:
		shapePredicate := "ST_CoveredBy(" + geom + ", " + shape + ")"
		return shapePredicate, nil
	case OpIntersects:
		shapePredicate := "ST_Intersects(" + geom + ", " + shape + ")"
		return shapePredicate, nil
	}
	err := fmt.Errorf("geo operator %s does not take a shape", op)
	return "", err
}

// pgGeometry returns the field as geometry and the SRID it is in.
func pgGeometry(d dialect.Dialect, field *FieldSchema) (string, int) {
	cfg := field.GeoConfig
	switch {
	case cfg == nil || cfg.StorageType == GeoStorageJSONB:
		jsonbPoint := pgJSONBPoint(d, field)
		return jsonbPoint, wgs84
	case cfg.StorageType == GeoStorageGeography:
		s := field.sql(d) + "::geometry"
		return s, wgs84
	}
	sql := field.sql(d)
	return sql, cfg.SRID
}

// pgGeography returns the field as WGS 84 geography.
func pgGeography(d dialect.Dialect, field *FieldSchema) string {
	cfg := field.GeoConfig
	switch {
	case cfg == nil || cfg.StorageType == GeoStorageJSONB:
		geography := pgJSONBPoint(d, field) + "::geography"
		return geography
	case cfg.StorageType == GeoStorageGeography:
		geography := field.sql(d)
		return geography
	case cfg.SRID != wgs84:
		geography := "ST_Transform(" + field.sql(d) + ", 4326)::geography"
		return geography
	}
	geography := field.sql(d) + "::geography"
	return geography
}

// pgJSONBPoint builds the point geometry of a JSONB {lat, lon} column, each
// key a string literal (QuoteLiteral).
func pgJSONBPoint(d dialect.Dialect, field *FieldSchema) string {
	latKey, lonKey := geoKeys(field)
	jsonbPoint := fmt.Sprintf("ST_SetSRID(ST_MakePoint((%s->>%s)::float8, (%s->>%s)::float8), 4326)",
		field.sql(d), d.QuoteLiteral(lonKey), field.sql(d), d.QuoteLiteral(latKey))
	return jsonbPoint
}

// MarshalValue is value as a PostgreSQL parameter for a column of type t,
// which types the parameter: a scalar's text (pgParam), a native array's
// elements' texts, read by the column's array type, a document's JSON text.
// One text in every query mode, whatever type stores the field: pgx
// encodes a typed Go value only into its own type's column, and into any
// other as a text that differs by mode. A Valuer of an array or a
// document writes its own encoding, but to a native array
// (core.TypeInfo.NativeArray). An integer, or an integer array's
// element, above int64 is core.ErrIntegerBeyondStorage: no PostgreSQL
// integer column holds it, so the write would fail once it ran.
func (PostgresDialect) MarshalValue(value any, t core.TypeInfo) (any, error) {
	marshalValue, err := pgMarshalValue(value, t)
	return marshalValue, err
}

func pgMarshalValue(value any, t core.TypeInfo) (any, error) {
	if t.Type == core.FieldTypeInt || t.Type == core.FieldTypeArray && t.Elem == core.FieldTypeInt {
		err := core.StoredInteger(value)
		if err != nil {
			return nil, err
		}
	}
	if core.IsKeyType(t.Type) {
		marshalValue, err := pgParam(t, value)
		return marshalValue, err
	}
	_, ok := value.(driver.Valuer)
	if ok && !t.SQLType.IsJSON() && !t.NativeArray() {
		return value, nil
	}
	switch t.Type {
	case core.FieldTypeJSON, core.FieldTypeObject:
		b, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		marshalValue := string(b)
		return marshalValue, nil
	case core.FieldTypeArray:
		held, err := core.Deref(value)
		if err != nil || held == nil {
			return nil, err
		}
		elem := core.TypeInfo{Type: t.Elem, NumberKind: t.NumberKind}
		if elem.Type == "" {
			elem.Type = elementType(held) // a hand-built schema naming no element type
		}
		if !core.IsKeyType(elem.Type) {
			return value, nil
		}
		array, err := pgTextArray(elem, held)
		return array, err
	}
	return value, nil
}

// StoresAsText reports false: PostgreSQL stores every value in a type of
// its own, which the driver scans.
func (PostgresDialect) StoresAsText(t core.FieldType) bool {
	storesAsText := pgStoresAsText(t)
	return storesAsText
}

func pgStoresAsText(core.FieldType) bool { return false }

// CTEMaterializeHint returns " MATERIALIZED" so PG ≥ 12 doesn't inline a
// multi-referenced CTE. Critical for BuildFacetQuery so the policy-merged
// filter scan happens exactly once for the whole facet response.
func (PostgresDialect) CTEMaterializeHint() string {
	cteMaterializeHint := pgCTEMaterializeHint()
	return cteMaterializeHint
}

func pgCTEMaterializeHint() string { return " MATERIALIZED" }

// RowLock locks selected rows until the transaction ends.
func (PostgresDialect) RowLock() string {
	rowLock := pgRowLock()
	return rowLock
}

func pgRowLock() string { return " FOR UPDATE" }

// EstimateRows is EXPLAIN (FORMAT JSON) of query, which plans it with its
// bound values without running it.
func (PostgresDialect) EstimateRows(query string) (string, bool) {
	explain := "EXPLAIN (FORMAT JSON) " + query
	return explain, true
}

// ReadColumn reads network and interval values as text, since pgx scans
// their binary encoding into no string: an inet in its display form (abbrev
// drops a host's /32 or /128), a cidr in its output form, an interval as
// its canonical ISO 8601 text (isoInterval), and an array element by
// element, in order, with NULL kept.
func (d PostgresDialect) ReadColumn(column string, t core.SQLType) string {
	s := pgReadColumn(d, column, t)
	return s
}

func pgReadColumn(d postgresFamily, column string, t core.SQLType) string {
	switch t {
	case core.SQLInet:
		s := "abbrev(" + column + ")"
		return s
	case core.SQLCIDR:
		s := column + "::text"
		return s
	case core.SQLInterval:
		intervalText := d.intervalText(column)
		return intervalText
	case core.SQLInetArray:
		arrayOf := pgArrayOf(column, "abbrev(a)")
		return arrayOf
	case core.SQLCIDRArray:
		s := column + "::text[]"
		return s
	case core.SQLIntervalArray:
		arrayOf := pgArrayOf(column, d.intervalText("a"))
		return arrayOf
	}
	return column
}

// pgArrayOf maps each element a of an array column through expr, in order,
// NULL elements and a NULL array kept.
func pgArrayOf(column, expr string) string {
	arrayOf := "CASE WHEN " + column + " IS NULL THEN NULL ELSE ARRAY(SELECT " + expr + " FROM unnest(" + column +
		") WITH ORDINALITY AS u(a, n) ORDER BY n) END"
	return arrayOf
}

// foldedLike is `$ilike`: ILIKE, which lower-cases each character as
// MatchLike does under the column's code-point collation (pg_c_utf8), or
// ASCII letters alone under "C".
func (PostgresDialect) foldedLike(expr, pattern string, bind func(any) string) string {
	foldedLike := expr + " ILIKE " + bind(pattern) + ` ESCAPE '\'`
	return foldedLike
}

// intervalText reads an interval as its canonical ISO 8601 text
// (isoInterval). An infinite interval reads as "infinity" or "-infinity",
// which core.Interval refuses.
func (PostgresDialect) intervalText(column string) string {
	intervalText := isoInterval(column, "WHEN NOT isfinite("+column+") THEN "+column+"::text ", "", "")
	return intervalText
}

// isoInterval renders an interval as the text IntervalStyle iso_8601 writes,
// which is core.Interval's canonical text, under whatever style the session
// has: a cast to text would follow the session. Each field is extracted and
// written with its own sign; trim_scale drops the seconds' trailing zeros.
// nonFinite is the CASE branch, if any, that reads an infinite interval;
// whole and seconds cast the extracted fields to the types that write as
// written here, where extract's own type does not ("" where it does).
func isoInterval(column, nonFinite, whole, seconds string) string {
	interval := "(SELECT CASE WHEN " + column + " IS NULL THEN NULL " + nonFinite +
		"WHEN iso_y = 0 AND iso_mo = 0 AND iso_d = 0 AND iso_h = 0 AND iso_mi = 0 AND iso_s = 0 THEN 'PT0S'" +
		" ELSE 'P' || CASE WHEN iso_y <> 0 THEN iso_y || 'Y' ELSE '' END || CASE WHEN iso_mo <> 0 THEN iso_mo || 'M' ELSE '' END" +
		" || CASE WHEN iso_d <> 0 THEN iso_d || 'D' ELSE '' END || CASE WHEN iso_h <> 0 OR iso_mi <> 0 OR iso_s <> 0 THEN 'T' ELSE '' END" +
		" || CASE WHEN iso_h <> 0 THEN iso_h || 'H' ELSE '' END || CASE WHEN iso_mi <> 0 THEN iso_mi || 'M' ELSE '' END" +
		" || CASE WHEN iso_s <> 0 THEN trim_scale(iso_s) || 'S' ELSE '' END END" +
		" FROM (SELECT extract(year FROM " + column + ")" + whole + " AS iso_y, extract(month FROM " + column + ")" + whole + " AS iso_mo," +
		" extract(day FROM " + column + ")" + whole + " AS iso_d, extract(hour FROM " + column + ")" + whole + " AS iso_h," +
		" extract(minute FROM " + column + ")" + whole + " AS iso_mi, extract(second FROM " + column + ")" + seconds + " AS iso_s) AS iso_fields)"
	return interval
}

// DecimalValue reads a decimal column as it is (numeric is exact), a member
// as PathExpr's numeric, and a parameter cast to numeric: pgx sends a string
// in text format, which numeric parses exactly.
func (d PostgresDialect) DecimalValue(o DecimalOperand) (string, error) {
	decimalValue, err := decimalSQL(o, d.decimalValue)
	return decimalValue, err
}

func (d PostgresDialect) decimalValue(o DecimalOperand) string {
	decimalValue := pgDecimalValue(d, o)
	return decimalValue
}

func pgDecimalValue(d postgresFamily, o DecimalOperand) string {
	switch o.source {
	case decimalFromMember:
		decimalValue := d.PathExpr(o.path, core.FieldTypeDecimal)
		return decimalValue
	case decimalFromParam:
		decimalValue := o.sql + "::numeric"
		return decimalValue
	}
	return o.sql
}

// DecimalOrder is DecimalValue: numeric orders exactly.
func (d PostgresDialect) DecimalOrder(o DecimalOperand) (string, error) {
	decimalOrder, err := decimalSQL(o, d.decimalOrder)
	return decimalOrder, err
}

func (d PostgresDialect) decimalOrder(o DecimalOperand) string {
	decimalOrder := pgDecimalValue(d, o)
	return decimalOrder
}

// codePointPair collates the column, which an index in the same collation
// serves.
func (d PostgresDialect) codePointPair(column, operand string) (string, string) {
	codePointPair, pointPair := pgCodePointPair(d, column, operand)
	return codePointPair, pointPair
}

func pgCodePointPair(d postgresFamily, column, operand string) (string, string) {
	codePointOrder := d.CodePointOrder(column)
	return codePointOrder, operand
}

// CodePointOrder applies the dialect's Collation. A column declared with the
// same collation is indexed
// in the order every keyset sort and string range filter compiles to.
func (d PostgresDialect) CodePointOrder(expr string) string {
	codePointOrder := expr + " COLLATE " + d.Collation.String()
	return codePointOrder
}

// pgDocument is a document column read as jsonb, whatever its storage.
func pgDocument(d dialect.Dialect, field *FieldSchema) string {
	if field.Storage == "" || field.Storage == StorageJSONB {
		document := field.sql(d)
		return document
	}
	document := "(" + field.sql(d) + ")::jsonb"
	return document
}

// elementRows reads a JSON array as jsonb_array_elements, an array path's
// member when it is one, and an array column with unnest.
func (d PostgresDialect) elementRows(f *FieldSchema, alias string) string {
	elementRows := pgElementRows(d, f, alias)
	return elementRows
}

func pgElementRows(d postgresFamily, f *FieldSchema, alias string) string {
	var array string
	switch {
	case f.Path != nil:
		array = pgMember(d, pgPathDocument(d, f.Path), f.Path.Segments)
	case f.DataType == core.FieldTypeArray:
		elementRows := "unnest(" + f.sql(d) + ") AS " + alias + "(v)"
		return elementRows
	default:
		array = pgDocument(d, f)
	}
	elementRows := "jsonb_array_elements(CASE WHEN jsonb_typeof(" + array + ") = 'array' THEN " + array + " END) AS " + alias + "(v)"
	return elementRows
}

func (PostgresDialect) objectElement(alias string) string {
	objectElement := pgObjectElement(alias)
	return objectElement
}

func pgObjectElement(alias string) string {
	objectElement := alias + ".v"
	return objectElement
}

// scalarElement reads a native array column's element as it is, and a JSON
// array's as an element path (PathExpr).
func (PostgresDialect) scalarElement(f *FieldSchema, alias string) *FieldSchema {
	scalarElement := pgScalarElement(f, alias)
	return scalarElement
}

func pgScalarElement(f *FieldSchema, alias string) *FieldSchema {
	e := bound(elementOf(f))
	if f.Path == nil {
		// Each element is a value of the array column, which types it.
		e.stored, _ = f.storedColumn()
		e.Table, e.Column, e.Expr = "", "", alias+".v"
		scalarElement := &e
		return scalarElement
	}
	e.Table, e.Column, e.Expr = "", "", ""
	e.Path = &JSONPath{alias: alias, Storage: StorageJSONB, element: true}
	scalarElement := &e
	return scalarElement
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
	containsElement, element, err := pgContainsElement(d, f, cond, bind)
	return containsElement, element, err
}

func pgContainsElement(d postgresFamily, f *FieldSchema, cond *FilterNode, bind func(any) string) (string, bool, error) {
	p := f.Path
	if p == nil || p.Storage != StorageJSONB || !containable(f.Elem) ||
		cond == nil || cond.Field == nil || !isElement(cond.Field) {
		return "", false, nil
	}
	fragment := func(v any) (string, error) {
		fragment, err := containmentFragment(p.Segments, []any{v})
		return fragment, err
	}
	switch cond.Op {
	case OpEq:
		if cond.Value == nil {
			return "", false, nil // `= NULL` holds for no element; [null] would contain it
		}
		frag, err := fragment(cond.Value)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return "", false, err
		}
		s := "(" + p.document(d) + " IS NOT NULL AND " + p.document(d) + " @> " + bind(frag) + "::jsonb)"
		return s, true, nil
	case OpIn:
		members, ok := core.AnySlice(cond.Value)
		matched := !ok || len(members) == 0 || len(members) > d.containmentMaxValues() || slices.Contains(members, nil)
		if matched {
			return "", false, nil
		}
		frags, err := typedSlice(members, fragment)
		if err != nil {
			err = fmt.Errorf("field %s: %w", f.ExternalName, err)
			return "", false, err
		}
		s := "(" + p.document(d) + " IS NOT NULL AND " + d.containsAny(p.document(d), frags, bind) + ")"
		return s, true, nil
	}
	return "", false, nil
}

// timestampKey renders a TIMESTAMPTZ as its UTC wall time, which no session
// DateStyle or TimeZone changes, at microseconds, PostgreSQL's precision,
// padded to the canonical nine digits. An infinite timestamp has no key.
func (PostgresDialect) timestampKey(expr string) string {
	timestampKey := pgTimestampKey(expr)
	return timestampKey
}

func pgTimestampKey(expr string) string {
	timestampKey := "to_char((" + expr + ") AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"000Z\"')"
	return timestampKey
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
	order := "(" + expr + ")::" + string(t)
	return order
}

// intervalOrder is an interval column as it is: PostgreSQL compares its
// own type by value (interval_cmp_value), so the column's index serves
// equality and sets. A bound text is read as an interval, which parses ISO
// 8601.
func (PostgresDialect) intervalOrder(o intervalOperand) string {
	if o.text {
		order := o.sql + "::interval"
		return order
	}
	return o.sql
}

// intervalArrayOrder is an interval array column as it is, whose
// containment compares its elements by value, and a bound array literal of
// canonical texts (pgArray) read as one: text[] reads the literal, and
// interval parses each element.
func (PostgresDialect) intervalArrayOrder(o intervalOperand) string {
	if o.text {
		order := o.sql + "::text[]::interval[]"
		return order
	}
	return o.sql
}

// enumOrder is expr: PostgreSQL orders an enum by its labels' sort order,
// the order its type declares them in, so the column itself orders and
// its index, the primary key's included, serves the order. A bound is
// read as the column's enum type.
func (PostgresDialect) enumOrder(expr string, _ *core.Enum) string { return expr }

// numberMember is pgNumberMember: jsonb writes a number plain.
func (PostgresDialect) numberMember(kind, text string) string {
	numberMember := pgNumberMember(kind, text)
	return numberMember
}

// WithCatalog is the dialect writing a document as the json or text catalog
// declares its column: AssignedDocument, AssignedValue and InsertRows.
// PostgreSQL types every parameter pgx binds itself, an untyped literal (the
// simple protocol's) by the column it meets, a domain parameter as its base
// type is read, so no other render reads the catalog.
func (d PostgresDialect) WithCatalog(catalog core.Catalog) Dialect {
	d.catalog = &catalog
	return d
}

// Typed is nil, whatever catalog the dialect holds: PostgreSQL types every
// parameter itself (WithCatalog).
func (PostgresDialect) Typed(iter.Seq[string]) error { return nil }

// catalogColumn is what the dialect's catalog declares of column of table,
// and an error wrapping core.ErrCatalogUnchecked where it lacks table.
func (d PostgresDialect) catalogColumn(table, column string) (core.CatalogColumn, error) {
	if d.catalog == nil {
		refused := uncheckedTables([]string{table})
		return core.CatalogColumn{}, refused
	}
	columns, held := (*d.catalog)[table]
	if !held {
		refused := uncheckedTables([]string{table})
		return core.CatalogColumn{}, refused
	}
	declared := columns[column]
	return declared, nil
}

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
	numberKey := pgNumberKey(d, f)
	return numberKey
}

func pgNumberKey(d postgresFamily, f *FieldSchema) string {
	expr := FieldExpr(d, f)
	switch {
	case f.Path != nil:
		numberKey := "trim_scale(" + expr + ")::text"
		return numberKey
	case f.DataType == core.FieldTypeDecimal:
		text := "trim_scale(" + expr + ")::text"
		numberKey := finiteKey(text, text)
		return numberKey
	case f.DataType == core.FieldTypeInt:
		numberKey := "(" + expr + ")::text"
		return numberKey
	}
	text := "(" + expr + ")::float8::text"
	if f.NumberKind == reflect.Float32 {
		text = "(" + expr + ")::float4::text"
	}
	numberKey := finiteKey(text, text+"::numeric::text")
	return numberKey
}

// finiteKey is key, or NULL where text, the number's output, is NaN or an
// infinity, which no facet keys.
func finiteKey(text, key string) string {
	s := "(CASE WHEN " + text + " IN ('NaN', 'Infinity', '-Infinity') THEN NULL ELSE " + key + " END)"
	return s
}

// PathExpr renders p's typed value for PostgreSQL. The document is read as
// jsonb and the member one object key at a time (pgMember); jsonb_typeof
// selects the member's JSON kind before any cast, so a wrong-typed member is
// NULL rather than a cast error. An element path
// reads its row's element, jsonb_array_elements' v.
func (d PostgresDialect) PathExpr(p *JSONPath, t core.FieldType) string {
	pathExpr := pgPathExpr(d, p, t)
	return pathExpr
}

func pgPathExpr(d postgresFamily, p *JSONPath, t core.FieldType) string {
	if p.element {
		v := p.document(d) + ".v"
		pathExpr := pgTypedMember(d, t, "jsonb_typeof("+v+")", "("+v+" #>> '{}')")
		return pathExpr
	}
	doc := pgPathDocument(d, p)
	pathExpr := pgTypedMember(d, t, "jsonb_typeof("+pgMember(d, doc, p.Segments)+")", "("+pgMemberText(d, doc, p.Segments)+")")
	return pathExpr
}

func (PostgresDialect) textKey(expr string) string {
	textKey := pgTextKey(expr)
	return textKey
}

func pgTextKey(expr string) string {
	textKey := expr + "::text"
	return textKey
}

// languageSearch is true: search renders SearchModeLanguage.
func (PostgresDialect) languageSearch() bool { return true }

// search matches each field as `$ilike` does, or the fields' text search
// vector against the query's under the schema's Language.
func (d PostgresDialect) search(schema *SearchSchema, query string, startIdx int) (*searchCondition, error) {
	search, err := pgSearch(d, schema, query, startIdx)
	return search, err
}

func pgSearch(d postgresFamily, schema *SearchSchema, query string, startIdx int) (*searchCondition, error) {
	mode := schema.Mode()
	if mode == SearchModeLanguage {
		search, err := buildLanguageSearch(schema, d, query, startIdx)
		return search, err
	}
	search := buildFoldedLikeSearch(schema, d, query, startIdx)
	return search, nil
}
