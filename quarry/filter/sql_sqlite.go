package filter

import (
	"encoding/json"
	"fmt"
	"iter"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/internal/decimals"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
	"github.com/ashtonian/pkg/quarry/internal/geo"
)

// SQLiteDialect generates SQLite-compatible SQL. JSON documents and arrays
// are stored as JSON text; document operators compile the needle into
// json_each predicates with PostgreSQL jsonb semantics.
//
// Its exported write methods (AssignedParam, MergePatch, InsertRows and
// the rest) are provider plumbing for the internal write contract
// (internal/sqlwrite), exported because Go needs exported names to
// satisfy an interface declared in another package; they stay outside
// Dialect's contract and carry no compatibility promise.
type SQLiteDialect struct{ dialect.SQLite }

// WithCatalog is d: SQLite has no catalog of column types to type a
// parameter by, and reads every value it binds as its column's affinity
// takes it.
func (d SQLiteDialect) WithCatalog(core.Catalog) Dialect { return d }

// Typed is nil: SQLite needs no catalog to bind a parameter (WithCatalog).
func (SQLiteDialect) Typed(iter.Seq[string]) error { return nil }

// catalogColumn declares nothing: SQLite's catalog declares no column a
// type, and SQLite has no native array.
func (SQLiteDialect) catalogColumn(string, string) (core.CatalogColumn, error) {
	return core.CatalogColumn{}, nil
}

// AssignedParam is param: SQLite stores a written value as its column's
// affinity takes it.
func (SQLiteDialect) AssignedParam(_, _, param string) (string, error) { return param, nil }

// Condition renders one predicate; see Dialect.Condition.
func (d SQLiteDialect) Condition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	expr := FieldExpr(d, field)
	if op == OpNull || op == OpNotNull {
		sql, _, err := comparison(expr, op, nil, bind)
		return sql, err
	}
	if field.DataType != core.FieldTypeGeo && !core.IsDocument(field.DataType) {
		err := sqliteIntegers(field, value)
		if err != nil {
			return "", err
		}
	}
	switch {
	case field.DataType == core.FieldTypeGeo:
		condition, err := d.geoCondition(field, op, value, bind)
		return condition, err
	case core.IsDocument(field.DataType):
		switch op {
		case OpEq:
			condition := sqliteJSONMatch(expr, value, false, bind)
			return condition, nil
		case OpNe:
			condition := "NOT " + sqliteJSONMatch(expr, value, false, bind)
			return condition, nil
		case OpContains:
			condition := sqliteJSONMatch(expr, value, true, bind)
			return condition, nil
		case OpHasKey:
			key, err := textValue(op, value)
			if err != nil {
				return "", err
			}
			condition := sqliteHasKey(expr, key, bind)
			return condition, nil
		}
		err := unsupportedOperator(field, op)
		return "", err
	case field.DataType == core.FieldTypeArray:
		if op != OpContains {
			err := unsupportedOperator(field, op)
			return "", err
		}
		elems, ok := core.AnySlice(value)
		if !ok {
			err := fmt.Errorf("$contains on an array requires an array value, got %s", gowalker.TypeText(reflect.TypeOf(value)))
			return "", err
		}
		// The column's JSON text is read as its element type, as `$some`
		// reads it; a NULL column is Unknown, as PostgreSQL's `@>` is.
		held, err := containsAll(d, field, elems, "elem1__", bind)
		if err != nil {
			return "", err
		}
		condition := "(CASE WHEN " + expr + " IS NULL THEN NULL WHEN json_type(" + expr + ") = 'array' THEN " + held + " ELSE 0 END)"
		return condition, nil
	}

	switch op {
	case OpContains:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		condition := "instr(" + expr + ", " + bind(s) + ") > 0"
		return condition, nil
	case OpLike:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		// SQLite's LIKE ignores ASCII case; GLOB is the case-sensitive form.
		glob, err := likeToGlob(s)
		if err != nil {
			return "", err
		}
		condition := expr + " GLOB " + bind(glob)
		return condition, nil
	case OpILike:
		s, err := textValue(op, value)
		if err != nil {
			return "", err
		}
		err = checkLike(s)
		if err != nil {
			return "", err
		}
		// SQLite's LIKE folds ASCII letters alone; both sides folded by
		// Unicode's simple mapping, as MatchLike compares them, leave it
		// nothing to fold. Folding changes no %, _ or \.
		folded := core.FoldText(s)
		condition := d.fold(expr) + " LIKE " + bind(folded) + ` ESCAPE '\'`
		return condition, nil
	}
	if op == OpIn || op == OpNin {
		condition, err := membership(op, value, func(members []any, in bool) (string, error) {
			memberSet, err := d.memberSet(field, members, in, bind)
			return memberSet, err
		})
		return condition, err
	}
	if isOrdering(op) && orderedAsText(field) {
		expr = d.CodePointOrder(expr)
	}
	if field.DataType == core.FieldTypeDecimal {
		sql, ok, err := decimalComparison(d, field, op, value, bind)
		if ok {
			return sql, err
		}
		err = unsupportedOperator(field, op)
		return "", err
	}
	if field.DataType == core.FieldTypeInterval {
		sql, ok, err := intervalComparison(d, field, op, value, bind)
		if ok {
			return sql, err
		}
		err = unsupportedOperator(field, op)
		return "", err
	}
	sql, ok, err := comparison(expr, op, value, bind)
	if ok {
		return sql, err
	}
	err = unsupportedOperator(field, op)
	return "", err
}

// memberSet renders a set bound as one JSON array. A decimal's set is
// compared as its equality is (decimalComparison): the field's key against
// each member's, both read through DecimalOrder, so the index that serves
// its ranges, sorts and seeks serves the set too. Any other set is its
// rows (setRows), an interval's its members' keys, which the field's key
// meets (intervalOrder).
func (d SQLiteDialect) memberSet(field *FieldSchema, members []any, in bool, bind func(any) string) (string, error) {
	keyword := " IN "
	if !in {
		keyword = " NOT IN "
	}
	if field.DataType == core.FieldTypeDecimal {
		param, err := sqliteSetParam(field, members, bind)
		if err != nil {
			return "", err
		}
		memberSet := d.decimalOrder(fieldDecimal(d, field)) + keyword + "(SELECT " + d.decimalOrder(DecimalParam("value")) + " FROM json_each(" + param + "))"
		return memberSet, nil
	}
	set, err := d.setRows(field, members, bind)
	if err != nil {
		return "", err
	}
	memberSet := FieldExpr(d, field) + keyword + "(" + set + ")"
	return memberSet, nil
}

// setRows is a set's members, bound as one JSON array, read back by
// json_each as rows of v holding the values a scalar parameter binds:
// integers as INTEGER, floats as REAL, booleans as 1 and 0, text as TEXT,
// decimals as their canonical text, the value FieldExpr reads a decimal
// as, and intervals as their key (intervalOrder), as FieldExpr reads an
// interval. Every other member is read as a member of no affinity
// (sqliteMember), so the column's affinity applies to it as to $eq's
// parameter.
func (d SQLiteDialect) setRows(field *FieldSchema, members []any, bind func(any) string) (string, error) {
	param, err := sqliteSetParam(field, members, bind)
	if err != nil {
		return "", err
	}
	if field.DataType == core.FieldTypeInterval {
		key := d.intervalOrder(intervalParam("value"))
		setRows := "SELECT " + key + " AS v FROM json_each(" + param + ")"
		return setRows, nil
	}
	setRows := "SELECT " + sqliteMember("value") + " AS v FROM json_each(" + param + ")"
	return setRows, nil
}

// sqliteMember is json_each's value column, value, read as an expression
// of no affinity, as a bound parameter is. The column itself has BLOB
// affinity, under which a TEXT column converts no member: an integer member
// would miss the text '42' that $eq's integer parameter finds. Of no
// affinity, a member takes the column's, TEXT as INTEGER, REAL or NUMERIC,
// so a set selects what $eq selects for each of its members.
func sqliteMember(value string) string {
	member := "+" + value
	return member
}

// sqliteSetParam binds a set's members as one JSON array (sqliteSetMembers)
// and returns its placeholder.
func sqliteSetParam(field *FieldSchema, members []any, bind func(any) string) (string, error) {
	doc, err := sqliteSetMembers(field, members)
	if err != nil {
		err = fmt.Errorf("field %s: %w", field.ExternalName, err)
		return "", err
	}
	arr, err := json.Marshal(doc)
	if err != nil {
		err = fmt.Errorf("field %s: marshal set: %w", field.ExternalName, err)
		return "", err
	}
	setParam := bind(string(arr))
	return setParam, nil
}

// sqliteIntegers refuses an unsigned operand above int64, alone or in a
// list (core.ErrIntegerBeyondStorage), a document member's as well as a
// column's: SQLite's integers end there and its driver cannot bind one, so
// no row holds the value as an integer. It is E2073, the request's error,
// as a typed field whose Go kind cannot hold a value is.
func sqliteIntegers(field *FieldSchema, value any) error {
	err := core.StoredInteger(value)
	if err != nil {
		err = valueMismatch(field, err)
		return err
	}
	return nil
}

// sqliteSetMembers are a set's members, none NULL (membership), as its
// JSON array holds them.
func sqliteSetMembers(field *FieldSchema, members []any) (any, error) {
	if field.DataType == core.FieldTypeDecimal {
		setMembers, err := typedSlice(members, core.DecimalText)
		return setMembers, err
	}
	err := sqliteIntegers(field, members)
	if err != nil {
		return nil, err
	}
	doc := make([]any, len(members))
	for i, m := range members {
		switch v := m.(type) {
		case float64:
			doc[i] = sqliteReal(v)
		default:
			doc[i] = v
		}
	}
	return doc, nil
}

// sqliteReal is f as the JSON literal json_each reads as the REAL f, as a
// bound float64 is: the shortest text that reads back as f, a fraction or
// an exponent always. An integral float's text has neither (100), which
// json_each reads as the INTEGER 100: equal to the REAL in a numeric
// column, but in a TEXT column, which holds a REAL's text ('100.0'), it
// finds nothing.
func sqliteReal(f float64) json.Number {
	text := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(text, ".e") {
		text += ".0"
	}
	number := json.Number(text)
	return number
}

// sqliteJSONMatch compiles document equality (contains=false) or jsonb
// containment (contains=true) of needle against the JSON text in expr. A
// NULL column yields NULL, as PostgreSQL's operators do.
func sqliteJSONMatch(expr string, needle any, contains bool, bind func(any) string) string {
	c := &jsonCompiler{bind: bind}
	t := jsonTarget{typ: "json_type(" + expr + ")", atom: "json_extract(" + expr + ", '$')", doc: expr}
	var body string
	if contains {
		body = c.contains(t, needle, true)
	} else {
		body = c.equal(t, needle)
	}
	jsonMatch := "(CASE WHEN " + expr + " IS NULL THEN NULL ELSE " + body + " END)"
	return jsonMatch
}

// jsonTarget is a JSON value in SQL: its json_type, its SQL atom (scalars)
// and its JSON text (containers). A column and a json_each row expose all
// three.
type jsonTarget struct{ typ, atom, doc string }

func rowTarget(alias string) jsonTarget {
	target := jsonTarget{typ: alias + ".type", atom: alias + ".atom", doc: alias + ".value"}
	return target
}

// jsonCompiler turns a needle document into SQL. Container tests sit in
// CASE branches so json_each only ever reads a value already known to be a
// container — SQLite may evaluate the terms of a WHERE conjunction in any
// order, and json_each on a scalar's text errors.
type jsonCompiler struct {
	bind func(any) string
	n    int
}

func (c *jsonCompiler) alias() string {
	c.n++
	alias := "je" + strconv.Itoa(c.n)
	return alias
}

func (c *jsonCompiler) each(t jsonTarget, alias string) string {
	each := "json_each(" + t.doc + ") " + alias
	return each
}

// equal is jsonb equality: objects by key set, arrays in order, numbers by
// value.
func (c *jsonCompiler) equal(t jsonTarget, v any) string {
	switch x := v.(type) {
	case map[string]any:
		terms := []string{"(SELECT count(*) FROM json_each(" + t.doc + ")) = " + strconv.Itoa(len(x))}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			a := c.alias()
			terms = append(terms, "EXISTS (SELECT 1 FROM "+c.each(t, a)+" WHERE "+a+".key = "+c.bind(k)+" AND "+c.equal(rowTarget(a), x[k])+")")
		}
		equal := caseWhen(t.typ+" = 'object'", terms)
		return equal
	case []any:
		terms := []string{"json_array_length(" + t.doc + ") = " + strconv.Itoa(len(x))}
		for i, e := range x {
			a := c.alias()
			terms = append(terms, "EXISTS (SELECT 1 FROM "+c.each(t, a)+" WHERE "+a+".key = "+strconv.Itoa(i)+" AND "+c.equal(rowTarget(a), e)+")")
		}
		equal := caseWhen(t.typ+" = 'array'", terms)
		return equal
	}
	equal := c.scalar(t, v)
	return equal
}

// contains is jsonb `@>`; top enables the rule that an array contains a
// scalar that is one of its elements.
func (c *jsonCompiler) contains(t jsonTarget, v any, top bool) string {
	switch x := v.(type) {
	case map[string]any:
		var terms []string
		for _, k := range slices.Sorted(maps.Keys(x)) {
			a := c.alias()
			terms = append(terms, "EXISTS (SELECT 1 FROM "+c.each(t, a)+" WHERE "+a+".key = "+c.bind(k)+" AND "+c.contains(rowTarget(a), x[k], false)+")")
		}
		contains := caseWhen(t.typ+" = 'object'", terms)
		return contains
	case []any:
		var terms []string
		for _, e := range x {
			a := c.alias()
			terms = append(terms, "EXISTS (SELECT 1 FROM "+c.each(t, a)+" WHERE "+c.contains(rowTarget(a), e, false)+")")
		}
		contains := caseWhen(t.typ+" = 'array'", terms)
		return contains
	}
	eq := c.scalar(t, v)
	if !top {
		return eq
	}
	a := c.alias()
	member := caseWhen(t.typ+" = 'array'", []string{"EXISTS (SELECT 1 FROM " + c.each(t, a) + " WHERE " + c.scalar(rowTarget(a), v) + ")"})
	contains := "(" + eq + " OR " + member + ")"
	return contains
}

func (c *jsonCompiler) scalar(t jsonTarget, v any) string {
	switch x := v.(type) {
	case nil:
		scalar := "(" + t.typ + " = 'null')"
		return scalar
	case bool:
		if x {
			scalar := "(" + t.typ + " = 'true')"
			return scalar
		}
		scalar := "(" + t.typ + " = 'false')"
		return scalar
	case string:
		scalar := "(" + t.typ + " = 'text' AND " + t.atom + " = " + c.bind(x) + ")"
		return scalar
	}
	scalar := "(" + t.typ + " IN ('integer', 'real') AND " + t.atom + " = " + c.bind(v) + ")"
	return scalar
}

// caseWhen evaluates terms only when guard holds; no terms means the guard
// alone decides.
func caseWhen(guard string, terms []string) string {
	body := "1"
	if len(terms) > 0 {
		body = "(" + strings.Join(terms, " AND ") + ")"
	}
	when := "(CASE WHEN " + guard + " THEN " + body + " ELSE 0 END)"
	return when
}

// geoCondition renders the geo operators over a JSONB point through
// quarrysql's functions (internal/geo), so SQLite decides them as PostGIS
// and Evaluate do: $near by the WGS 84 geodesic distance, $within and
// $intersects a box or polygon planar in lon/lat, boundary included. Each
// function reads the point from its JSON text, with the member names bound,
// and is NULL when the point is. Native geometry storage needs PostGIS:
// E2115.
func (d SQLiteDialect) geoCondition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error) {
	err := validateGeoValue(field, value)
	if err != nil {
		return "", err
	}
	if field.GeoConfig != nil && field.GeoConfig.StorageType != GeoStorageJSONB {
		err = geoUnsupported(d, field, op, "native "+string(field.GeoConfig.StorageType)+" storage")
		return "", err
	}
	latKey, lonKey := geoKeys(field)
	call := func(fn string, operands ...any) string {
		args := []string{"json(" + field.sql(d) + ")", bind(latKey), bind(lonKey)}
		for _, o := range operands {
			args = append(args, bind(o))
		}
		s := fn + "(" + strings.Join(args, ", ") + ")"
		return s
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
		geoCondition := call(geo.SQLiteNearFunc, v.Lat, v.Lon, meters)
		return geoCondition, nil
	case *GeoBoundingBox:
		if op != OpWithin && op != OpIntersects {
			break
		}
		box := geoBox(v)
		geoCondition := call(geo.SQLiteInBoxFunc, box.South, box.North, box.West, box.East)
		return geoCondition, nil
	case *GeoPolygon:
		if op != OpWithin && op != OpIntersects {
			break
		}
		geoCondition := call(geo.SQLiteCoveredByFunc, geo.AppendPolygonWKB(nil, geoRing(v)))
		return geoCondition, nil
	}
	geoOperatorTakeErr := fmt.Errorf("geo operator %s does not take %s", op, gowalker.TypeText(reflect.TypeOf(value)))
	return "", geoOperatorTakeErr
}

func geoUnsupported(d dialect.Dialect, field *FieldSchema, op FilterOperator, shape string) error {
	err := core.NewError(ECodeGeoNotSupported, fmt.Sprintf("geo operator '%s' on %s is not supported by the %s dialect", op, shape, d.Name()),
		core.WithField(field.ExternalName))
	return err
}

// MarshalValue is value as a SQLite column of type t stores it
// (core.StorageValue), which the driver binds as it is: a timestamp as its
// canonical text, so text order is time order, and a document or an array
// as the one JSON text of its value (canonical.Stored), so a UNIQUE column,
// which compares text, holds equal ones equal.
func (SQLiteDialect) MarshalValue(value any, t core.TypeInfo) (any, error) {
	storageValue, err := core.StorageValue(t, value)
	if err != nil {
		return nil, err
	}
	stored := canonical.Stored(t, storageValue)
	return stored, nil
}

// StoresAsText reports the values MarshalValue writes as text: a
// timestamp's canonical text, a document's or an array's JSON.
func (SQLiteDialect) StoresAsText(t core.FieldType) bool {
	storesAsText := t == core.FieldTypeTimestamp || core.IsDocument(t) || t == core.FieldTypeArray
	return storesAsText
}

// CTEMaterializeHint returns "" — SQLite always materializes CTEs.
func (SQLiteDialect) CTEMaterializeHint() string { return "" }

// RowLock is empty: SQLite serializes writers, so a write transaction
// already holds what a row lock would.
func (SQLiteDialect) RowLock() string { return "" }

// EstimateRows is false: SQLite's query plan holds no row estimate, so an
// estimated total counts exactly.
func (SQLiteDialect) EstimateRows(string) (string, bool) { return "", false }

// ReadColumn returns column: SQLite stores network and interval values as
// TEXT, which a string field scans.
func (SQLiteDialect) ReadColumn(column string, t core.SQLType) string {
	if t == core.SQLDate {
		// Legacy SQLite DATE adapters stored midnight timestamps in TEXT.
		// Keep their written calendar components in reads, filters and keysets;
		// SQLite date() would instead apply the timestamp's UTC offset.
		s := "substr(" + column + ", 1, 10)"
		return s
	}
	return column
}

// DecimalValue reads a column or a member through parse_decimal
// (quarrysql): its canonical decimal text, exact for an INTEGER or for
// TEXT holding the number, where CAST(… AS NUMERIC) keeps 15 significant
// digits. A parameter is the canonical text already.
func (d SQLiteDialect) DecimalValue(o DecimalOperand) (string, error) {
	decimalValue, err := decimalSQL(o, d.decimalValue)
	return decimalValue, err
}

func (d SQLiteDialect) decimalValue(o DecimalOperand) string {
	switch o.source {
	case decimalFromMember:
		decimalValue := d.PathExpr(o.path, core.FieldTypeDecimal)
		return decimalValue
	case decimalFromParam:
		return o.sql
	}
	decimalValue := decimals.SQLiteValueFunc + "(" + o.sql + ")"
	return decimalValue
}

// DecimalOrder reads the operand through parse_decimal_key (quarrysql), a
// BLOB that orders bytewise as the decimal does. parse_decimal_key reads
// what parse_decimal reads, so a column and a member are keyed from their
// own text, one function call per row, not two.
func (d SQLiteDialect) DecimalOrder(o DecimalOperand) (string, error) {
	decimalOrder, err := decimalSQL(o, d.decimalOrder)
	return decimalOrder, err
}

func (d SQLiteDialect) decimalOrder(o DecimalOperand) string {
	operand := o.sql
	if o.source == decimalFromMember {
		_, _, operand = sqlitePathMember(d, o.path)
	}
	decimalOrder := decimals.SQLiteKeyFunc + "(" + operand + ")"
	return decimalOrder
}

// codePointPair collates the operand: SQLite seeks an index only on a row
// value's bare columns, and BINARY on the operand still overrides a column
// declared NOCASE or RTRIM, an explicit collation outranking a column's.
// The index must be BINARY-collated to serve the seek.
func (d SQLiteDialect) codePointPair(column, operand string) (string, string) {
	codePointOrder := d.CodePointOrder(operand)
	return column, codePointOrder
}

// CodePointOrder applies BINARY collation, overriding a column declared
// NOCASE or RTRIM.
func (SQLiteDialect) CodePointOrder(expr string) string {
	codePointOrder := expr + " COLLATE BINARY"
	return codePointOrder
}

// sqliteHasKey is jsonb `?` over JSON text: a top-level object key, a
// string element of a top-level array, or a scalar string equal to key; a
// NULL column is NULL.
func sqliteHasKey(expr, key string, bind func(any) string) string {
	t := "json_type(" + expr + ")"
	hasKey := "(CASE WHEN " + expr + " IS NULL THEN NULL" +
		" WHEN " + t + " = 'object' THEN EXISTS (SELECT 1 FROM json_each(" + expr + ") hk WHERE hk.key = " + bind(key) + ")" +
		" WHEN " + t + " = 'array' THEN EXISTS (SELECT 1 FROM json_each(" + expr + ") hk WHERE hk.type = 'text' AND hk.value = " + bind(key) + ")" +
		" WHEN " + t + " = 'text' THEN json_extract(" + expr + ", '$') = " + bind(key) +
		" ELSE 0 END)"
	return hasKey
}

// elementRows reads a JSON array, an array path's member or an array
// column's JSON text, with json_each when it is an array: json_each would
// read an object's members, or a scalar as one row.
func (d SQLiteDialect) elementRows(f *FieldSchema, alias string) string {
	p := f.Path
	if p != nil {
		path := sqlitePathLiteral(d, p.Segments)
		doc := p.document(d)
		elementRows := "json_each(CASE WHEN json_type(" + doc + ", " + path + ") = 'array' THEN " + doc + " END, " + path + ") AS " + alias
		return elementRows
	}
	elementRows := "json_each(CASE WHEN json_type(" + f.sql(d) + ") = 'array' THEN " + f.sql(d) + " END) AS " + alias
	return elementRows
}

// objectElement is an object element's JSON text; json_extract would refuse
// a scalar's text.
func (SQLiteDialect) objectElement(alias string) string {
	objectElement := "(CASE WHEN " + alias + ".type = 'object' THEN " + alias + ".value END)"
	return objectElement
}

// scalarElement reads every element as an element path (PathExpr): an
// array column is JSON text too.
func (SQLiteDialect) scalarElement(f *FieldSchema, alias string) *FieldSchema {
	e := bound(elementOf(f))
	e.Table, e.Column, e.Expr = "", "", ""
	e.Path = &JSONPath{alias: alias, Storage: StorageJSONB, element: true, columnElement: f.Path == nil}
	scalarElement := &e
	return scalarElement
}

// checkTermsFacet keys every terms facet.
func (SQLiteDialect) checkTermsFacet(*FieldSchema) error { return nil }

// checkKeyType orders every key type.
func (SQLiteDialect) checkKeyType(core.FieldType) error { return nil }

// networkOrder reads expr, a network value's text, through
// parse_network_key (quarrysql): core.NetworkKey as a BLOB, which SQLite
// orders bytewise, so an index on the expression serves the order.
func (SQLiteDialect) networkOrder(expr string, _ core.FieldType) string {
	order := dialect.SQLiteNetworkKeyFunc + "(" + expr + ")"
	return order
}

// intervalOrder reads o, an interval's ISO 8601 text, column and bound
// value alike, through parse_interval_key (quarrysql): core.IntervalKey as a
// BLOB, equal exactly where the values are, so an index on
// parse_interval_key(column) serves equality and sets. Text that is no
// interval is NULL.
func (SQLiteDialect) intervalOrder(o intervalOperand) string {
	order := dialect.SQLiteIntervalKeyFunc + "(" + o.sql + ")"
	return order
}

// enumOrder is expr's label's position among e's labels: SQLite holds an
// enum's labels as text, which orders by code point. The CASE names the
// labels as literals, so an index on the same expression serves the
// order; a text that is no label is NULL.
func (SQLiteDialect) enumOrder(expr string, e *core.Enum) string {
	var b strings.Builder
	b.WriteString("CASE ")
	b.WriteString(expr)
	for i, label := range e.Labels() {
		b.WriteString(" WHEN '")
		b.WriteString(escapeSQLString(label))
		b.WriteString("' THEN ")
		b.WriteString(strconv.Itoa(i))
	}
	b.WriteString(" END")
	order := b.String()
	return order
}

// nanLast is expr: SQLite stores a float's NaN as NULL, and a decimal
// column holds no NaN (readsAsNull).
func (SQLiteDialect) nanLast(expr string, _ core.FieldType) string { return expr }

// nanOrdered is comparison: SQLite holds no NaN.
func (SQLiteDialect) nanOrdered(_ *FieldSchema, _ string, _ bool, comparison string) string {
	return comparison
}

// sortClasses is nil: SQLite's lists read no segments.
func (SQLiteDialect) sortClasses(CursorKey, string) []keyClass { return nil }

// numberKey reads a number member's JSON literal as written through
// parse_decimal, which json_extract would round to a double, and a REAL
// column through parse_decimal (a double) or parse_decimal_float32 (a
// float32 field's). A decimal's FieldExpr is already its canonical text.
func (d SQLiteDialect) numberKey(f *FieldSchema) string {
	switch {
	case f.DataType == core.FieldTypeDecimal:
		numberKey := FieldExpr(d, f)
		return numberKey
	case f.Path != nil:
		kind, _, literal := sqlitePathMember(d, f.Path)
		numberKey := "(CASE WHEN " + kind + " IN ('integer', 'real') THEN " + decimals.SQLiteValueFunc + "(" + literal + ") END)"
		return numberKey
	case f.DataType == core.FieldTypeInt:
		numberKey := "CAST(" + f.sql(d) + " AS TEXT)"
		return numberKey
	case f.NumberKind == reflect.Float32:
		numberKey := decimals.SQLiteFloat32Func + "(" + f.sql(d) + ")"
		return numberKey
	}
	numberKey := decimals.SQLiteValueFunc + "(" + f.sql(d) + ")"
	return numberKey
}

// PathExpr renders p's typed value for SQLite, whose documents are JSON
// text: json_type selects the member's kind; json_extract reads it. A
// decimal member is read as the JSON literal `->` returns, which keeps the
// number as written where json_extract would round it to a double, through
// parse_decimal (quarrysql). An element path reads its json_each row: its
// type and value are json_type's and json_extract's of the element, and
// its literal is the source document's (the hidden json column) at its
// fullkey.
func (d SQLiteDialect) PathExpr(p *JSONPath, t core.FieldType) string {
	kind, val, literal := sqlitePathMember(d, p)
	pathExpr := sqliteTypedMember(t, kind, val, literal, !p.columnElement)
	return pathExpr
}

// TwoValuedCondition has no second rendering on SQLite.
func (SQLiteDialect) TwoValuedCondition(*FieldSchema, FilterOperator, any, func(any) string) (string, bool, error) {
	return "", false, nil
}

// containsElement reads the element table: SQLite has no containment an
// index serves.
func (SQLiteDialect) containsElement(*FieldSchema, *FilterNode, func(any) string) (string, bool, error) {
	return "", false, nil
}

// timestampKey is the column's text: SQLite holds a timestamp as the
// canonical text (MarshalValue).
func (d SQLiteDialect) timestampKey(expr string) string {
	timestampKey := d.textKey(expr)
	return timestampKey
}

func (SQLiteDialect) textKey(expr string) string {
	textKey := "CAST(" + expr + " AS TEXT)"
	return textKey
}

// languageSearch is false: search refuses SearchModeLanguage.
func (SQLiteDialect) languageSearch() bool { return false }

// search matches each field by substring through quarry_fold. SQLite has
// no stemmed full-text search the module can assume, so a schema with a
// Language is refused.
func (d SQLiteDialect) search(schema *SearchSchema, query string, startIdx int) (*searchCondition, error) {
	mode := schema.Mode()
	if mode == SearchModeLanguage {
		err := fmt.Errorf("search language %q: SQLite searches by substring alone: %w", schema.Language, ErrUnsupportedDialect)
		return nil, err
	}
	search := buildFoldSearch(schema, d, query, startIdx)
	return search, nil
}

// fold is expr lower-cased by Unicode's simple mapping (core.FoldText)
// through quarry_fold, which a SQLite connection quarrysql opens registers;
// SQLite's own lower() folds ASCII letters alone.
func (SQLiteDialect) fold(expr string) string {
	folded := dialect.SQLiteFoldFunc + "(" + expr + ")"
	return folded
}
