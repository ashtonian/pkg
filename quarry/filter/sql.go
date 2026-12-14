package filter

import (
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
)

// rawPlaceholderRe matches a `$N` positional placeholder as a whole token so a
// renumber of `$1` never substring-corrupts a multi-digit `$10` / `$11`.
var rawPlaceholderRe = regexp.MustCompile(`\$(\d+)`)

// Dialect generates database-specific SQL: every piece of SQL quarry writes
// whose form differs between databases is one of its methods, for filters,
// lists, facets and includes here, for patches (the methods
// patch.SQLDialect and patch.RelationDialect name), and for a row scan
// (StoresAsText). Nothing chooses SQL by which dialect it has, so a SQL
// provider is one type implementing Dialect; PostgresDialect,
// CockroachDialect and SQLiteDialect are the three there are.
type Dialect interface {
	dialect.Dialect

	// Condition renders the predicate `field <op> value`. bind appends one
	// argument and returns its placeholder, so SQL text and arguments are
	// built together and cannot disagree in count or order. value is the
	// parser's normalized value (see FilterParser.normalizeValue); a shape
	// the dialect cannot evaluate is a *core.Error (E2115 for geo).
	// Every predicate is NULL when the field is NULL, except the NULL tests
	// and an empty `$in` / `$nin`, so negation keeps SQL's three-valued
	// meaning.
	Condition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (string, error)

	// CTEMaterializeHint returns the dialect-specific hint string emitted
	// after a facet query's "WITH quarry__base AS" so the planner does not inline a CTE referenced
	// multiple times. Postgres returns " MATERIALIZED" (PG ≥ 12); SQLite
	// returns "" (CTEs are always materialized).
	//
	// Used by BuildFacetQuery when composing the single CTE + UNION ALL
	// facet plan; the filter scan must happen exactly once.
	CTEMaterializeHint() string

	// CodePointOrder returns expr under code-point (bytewise) collation, the
	// order string comparisons, keyset walks and Evaluate share; a
	// column's linguistic collation would order "B" before "a".
	CodePointOrder(expr string) string

	// RowLock is the clause that locks the rows a SELECT reads until its
	// transaction ends — " FOR UPDATE" — or "" where the database locks
	// writers as a whole (SQLite).
	RowLock() string

	// EstimateRows renders the statement that reads the planner's estimate
	// of the rows query selects: one row of one column, the plan as a JSON
	// array whose first element's "Plan" node holds the estimate as "Plan
	// Rows" (PostgreSQL's EXPLAIN (FORMAT JSON)). False where the database
	// has no estimate in a form it promises to keep (SQLite, CockroachDB).
	EstimateRows(query string) (string, bool)

	// PathExpr renders a JSON path's typed value: the member when it has
	// type t's JSON kind (and shape), else NULL.
	PathExpr(p *JSONPath, t core.FieldType) string

	// ReadColumn renders how a statement reads column, whose database type
	// the resource declared as t: an expression the column's string field
	// scans, or column itself when the database's own encoding scans.
	ReadColumn(column string, t core.SQLType) string

	// DecimalValue renders a decimal operand as the dialect's exact decimal
	// value: equal decimals are equal values, whether a column, a document
	// member (the value PathExpr reads a decimal member as) or a bound
	// canonical text holds them. FieldExpr reads a decimal through it. An
	// operand naming nothing to read, the zero DecimalOperand among them,
	// is ErrDecimalOperandInvalid.
	DecimalValue(o DecimalOperand) (string, error)

	// DecimalOrder renders a decimal operand as what compares and orders
	// decimals exactly: the exact value itself where the database's own
	// type orders it; where there is none, a key read from the operand that
	// orders as the value does and is equal exactly where the values are.
	// Filters and lookups compare decimals through it, equality and sets
	// included, as sorts and keyset seeks do, so one index on it serves
	// them all. An operand naming nothing to read, the zero DecimalOperand
	// among them, is ErrDecimalOperandInvalid.
	DecimalOrder(o DecimalOperand) (string, error)

	// TwoValuedCondition renders `field <op> value` a second way, one an
	// index serves better, True exactly where Condition's is True: it is
	// exact only where a predicate's Unknown and False select alike.
	// SQLBuilder uses it for a condition an even number of negations
	// (usually none) enclose within its statement or subquery: the
	// statement is then monotone in the condition (False < Unknown <
	// True), and a Kleene result that is True with the condition Unknown is
	// True whatever it is, so a row is selected exactly when it would be
	// with the condition False. ok is false when the dialect has no second
	// rendering of the predicate; it then binds nothing.
	TwoValuedCondition(field *FieldSchema, op FilterOperator, value any, bind func(any) string) (sql string, ok bool, err error)

	// MarshalValue converts a value to the form the dialect binds for a
	// column of type t: composite values (arrays, documents) as the
	// database's driver takes them.
	MarshalValue(value any, t core.TypeInfo) (any, error)

	// WithCatalog is the dialect binding the parameters its database
	// cannot type itself as catalog, the database's own catalog of the
	// columns statements compare them with or write them to, declares
	// those columns typed: a SQL provider compiles each request for the
	// dialect its check's catalog types (quarry.Provider.Check), and a
	// statement compiled for the dialect without one binds as the database
	// types it. CockroachDialect casts what CockroachDB types otherwise; a
	// dialect whose database types every parameter is itself.
	WithCatalog(catalog core.Catalog) Dialect

	// Typed reports whether the dialect binds the parameters of a
	// statement over tables as its database takes them in every execution
	// mode: nil for a dialect whose database types every parameter itself,
	// and for CockroachDialect once its catalog (WithCatalog) holds each of
	// tables; otherwise an error wrapping core.ErrCatalogUnchecked that
	// names each table it lacks. The SQL providers compile no statement over
	// a resource's tables that it refuses. tables may name a table more
	// than once.
	Typed(tables iter.Seq[string]) error

	// elementRows is a FROM item yielding a row aliased alias per element
	// of the array f holds — a JSON array document, an array path member or
	// an array column — and none when f holds no array. `$some` / `$none`,
	// an array path's NULL tests and `$contains`, and list facets read it.
	elementRows(f *FieldSchema, alias string) string
	// objectElement is row alias's element as the document its element
	// paths read, NULL for an element that is not an object.
	objectElement(alias string) string
	// scalarElement is row alias's element as a field of f's element type
	// (f.Element), NULL for an element of another kind.
	scalarElement(f *FieldSchema, alias string) *FieldSchema
	// containsElement answers `$some` of an element equal to a value, or to
	// one of a set, by containment, which an index on the document serves;
	// ok is false where the dialect reads the element table instead.
	containsElement(f *FieldSchema, cond *FilterNode, bind func(any) string) (sql string, ok bool, err error)
	// codePointPair is column and operand, an element pair of a row-value
	// comparison, compared by code point (CodePointOrder). column is a bare
	// column, which declares at most an implicit collation, so either side
	// may carry the explicit one; the dialect puts it where its planner
	// still seeks an index on the column. A key read through an expression
	// is collated on the expression instead (keyExpr).
	codePointPair(column, operand string) (string, string)
	// setRows binds a set's members as one parameter and reads them back
	// as rows of one column, v, of the type FieldExpr reads field as.
	setRows(field *FieldSchema, members []any, bind func(any) string) (string, error)
	// memberSet tests field for membership in members (in) or absence
	// from them, the set bound as one parameter and compared as field's
	// equality compares: a decimal through DecimalOrder. `$in` / `$nin`
	// and a lookup's WhereIn render through it.
	memberSet(field *FieldSchema, members []any, in bool, bind func(any) string) (string, error)
	// KeyIn renders the key columns of table, each qualified by alias (none
	// when "") and typed by types, as a row IN keys — NOT IN when member is
	// false — the keys bound as one parameter whatever their number. Each
	// column and each key's value compare as a filter compares the
	// column's type: a decimal by value, a date by its calendar day. A key
	// constraint over several columns, an include's owners and a relation
	// patch's pairs render through it.
	KeyIn(table, alias string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error)
	// keyIn is KeyIn with each column read as read renders it, table
	// possibly schema-qualified: a lookup's WhereKeyIn renders through it.
	keyIn(table string, read func(column string) string, columns []string, types []core.TypeInfo, keys []core.Key, member bool, bind func(any) string) (string, error)

	// KeyOperand renders what a key column, read as expr and typed t,
	// compares by: the operand a filter's equality on the type compares,
	// a decimal through DecimalOrder and a date by its calendar day. Two
	// key columns are equal where their operands are.
	KeyOperand(expr string, t core.TypeInfo) string
	// EquatedKey renders key column c, typed t, as a statement reads it
	// where it equates c with other, before KeyOperand: c.Expr, but on
	// CockroachDB, which compares no CITEXT with a STRING, a CITEXT
	// column equated with a column of another type is read as a STRING,
	// so the two compare as PostgreSQL resolves citext = text, byte for
	// byte. A key of a type that holds no text, or a side no column holds,
	// reads as it is; otherwise a CockroachDB dialect without the catalog
	// of either column's table refuses it with core.ErrCatalogUnchecked.
	EquatedKey(c, other core.KeyColumn, t core.TypeInfo) (string, error)

	// StoredKeyValue is a key column of type t's canonical value
	// (core.NormalizeScalar) as the database holds it, so two values the
	// database holds equal have one: a timestamp at the database's
	// precision.
	StoredKeyValue(t core.TypeInfo, v any) (any, error)
	// readsAsNull reports a page boundary value v of a key of type t that
	// the database reads as NULL, so the boundary seeks as a NULL one: a
	// float's NaN where a float column stores NaN as NULL, a decimal's NaN
	// or infinity (core.NonFinite) where a decimal column holds none.
	readsAsNull(t core.FieldType, v any) bool
	// param is v, a value of a column of type t in its canonical form, as
	// the dialect binds it in a parameter the column types: a seek's
	// bound, a relation table's tenant.
	param(t core.TypeInfo, v any) (any, error)
	// rangeBound is a range facet's bound, a finite number the schema
	// declares, as the argument placeholder ph binds and the operand a
	// number field's value compares with, by value: a fractional bound
	// meets an integer column as itself.
	rangeBound(bound float64, ph string) (arg any, operand string, err error)
	// pathNumberBound renders a seek's bound for an int or float path key,
	// bound at ph as the member's canonical decimal text
	// (KeyValueOrder.Value), as the
	// dialect compares the member the key orders by.
	pathNumberBound(ph string) string
	// nanLast renders what orders expr, a float or decimal column's value
	// of type t or a bound of one, with NaN after +Infinity, as PostgreSQL
	// and Evaluate order it: expr itself where the database orders NaN so,
	// or holds none.
	nanLast(expr string, t core.FieldType) string
	// nanOrdered is comparison, expr compared with a finite bound and
	// holding the values above it (>, >=) when above is set or below it
	// (<, <=) otherwise, with a NaN of field's float or decimal column
	// greater than every bound, as nanLast orders it.
	nanOrdered(field *FieldSchema, expr string, above bool, comparison string) string
	// sortClasses splits key k's values, read by expr, into the classes
	// the dialect's indexes order apart from the order the keyset walks:
	// each class's rows an index orders as the walk does, the classes in
	// the walk's ascending order (sortSplit). nil where an index orders
	// all of k's values as the walk does, and on a dialect whose lists
	// read no segments.
	sortClasses(k CursorKey, expr string) []keyClass

	// checkTermsFacet refuses a terms facet on f whose keys the dialect
	// cannot render as FacetKeys gives them, wrapping
	// ErrUnsupportedDialect; nil for any facet it keys.
	checkTermsFacet(f *FieldSchema) error
	// checkKeyType refuses a key column of type t whose values the dialect
	// cannot order as CompareKeyValues orders them, wrapping
	// ErrUnsupportedDialect; nil for any key it orders.
	checkKeyType(t core.FieldType) error
	// networkOrder renders expr, an inet or cidr value of type t (a key
	// column or a bound of one), as what orders it as core.NetworkKey
	// does: the family, the network address, the prefix length, then the
	// address.
	networkOrder(expr string, t core.FieldType) string
	// intervalOrder renders o, an interval operand, as what compares
	// intervals as PostgreSQL does, by value (core.IntervalKey): a month as
	// 30 days and a day as 24 hours, so P1M, P30D and PT720H are equal, and
	// in PostgreSQL's interval order. FieldExpr reads an interval through
	// it, and filters compare its bound values through it, so an index on
	// the column's rendering serves equality and sets.
	intervalOrder(o intervalOperand) string
	// decimalValue is DecimalValue of an operand this package built, which
	// is never invalid.
	decimalValue(o DecimalOperand) string
	// decimalOrder is DecimalOrder of an operand this package built.
	decimalOrder(o DecimalOperand) string
	// enumOrder renders expr, a label of database enum e (a column of it,
	// or a bound of one), as what orders it by its position among e's
	// labels.
	enumOrder(expr string, e *core.Enum) string
	// numberKey renders an int, float or decimal field's value as its
	// terms facet key: the canonical decimal text (core.DecimalText)
	// FacetKeys gives the same value.
	numberKey(f *FieldSchema) string
	// timestampKey renders a timestamp column's value as its terms facet
	// key: the canonical text (core.FormatTimestamp) FacetKeys gives the
	// same instant.
	timestampKey(expr string) string
	// textKey renders any other value's facet key as TEXT, so the UNION
	// ALL branches of a facet query share one key column type.
	textKey(expr string) string
	// keyText renders the text core.KeyText gives a key of several
	// columns, the columns' values being exprs: includes and facets name a
	// row of such a key by it.
	keyText(exprs []string) string

	// includeSQL renders an include's statement (BuildIncludeQuery): r's
	// first pairs of each owner, each row an owner's text and a related
	// key's, an owner's rows together and in key order.
	// pairOrder preserves the equality a junction column applies before a cap.
	pairOrder(column core.KeyColumn, order string, t core.TypeInfo) (string, error)
	includeSQL(r *pairRead) (string, error)
	// expandSQL renders an expansion's statement (BuildExpandQuery): r's
	// first pairs of each owner, each with r's columns of the related row
	// its key names, read once per pair, and whether the owner has more.
	expandSQL(r *pairRead) (string, error)
	// pairSpelling is how includeSQL and expandSQL read a junction that
	// spells a target row's key otherwise than the row does.
	pairSpelling() pairSpelling

	// search renders a free-text search of schema's fields for query, its
	// parameters numbered after startIdx.
	search(schema *SearchSchema, query string, startIdx int) (*searchCondition, error)
	// languageSearch reports whether search renders SearchModeLanguage.
	languageSearch() bool

	// The SQL a patch writes, documented method by method where patch
	// consumes it (patch.SQLDialect, patch.RelationDialect): a value
	// written whole as its column takes it, a changed column's condition,
	// written whole or by its members, an RFC 7396 merge, a native array
	// append, a JSON document member's read, set, removal and
	// preconditions, a monotonic stamp, and the rows a pair table's
	// insert reads when no target table holds its values.
	AssignedParam(table, column, param string) (string, error)
	ChangedCondition(column, expr string, t core.TypeInfo) (string, error)
	ChangedDocumentCondition(column, doc string) (string, error)
	MergePatch(doc string, patch map[string]any, bind func(any) string) (string, error)
	ArrayAppend(table, column, array string, element any, t core.TypeInfo, bind func(any) string) (string, error)
	MemberDocument(expr string) (string, error)
	SetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error)
	RemoveMember(doc string, member []string, bind func(any) string) (string, error)
	HasMember(doc string, member []string, bind func(any) string) (string, error)
	IsObject(doc string, member []string, bind func(any) string) (string, error)
	MonotonicStamp(column, bound string, step time.Duration) (string, error)
	RelationRows(rel *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error)
	RelationPairRows(rel *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error)

	// InsertRows renders what an INSERT INTO table (columns, then a
	// column per exprs) writes: rows, each a value per column of the type
	// types names, in its storage form (core.StorageValue, as a patch
	// writes it), then exprs, expressions the database evaluates for every row
	// alike (the server's trusted SQL, such as NOW()), as a SELECT reading
	// one bound document (PostgreSQL, CockroachDB), whose text names the
	// columns alone, or a VALUES list of a parameter per value (SQLite).
	// InsertParams is how many parameters it binds for rows rows of
	// columns columns, and ReturnsInsertOrder whether the database's
	// RETURNING reports the rows in the order InsertRows lists them, which
	// an insert whose keys the database fills relies on to tell its rows
	// apart.
	InsertRows(table string, columns []string, types []core.TypeInfo, rows [][]any, exprs []string, bind func(any) string) (string, error)
	InsertParams(columns, rows int) int
	ReturnsInsertOrder() bool

	// StoresAsText reports whether the database stores a value of type t,
	// in a column declared no JSON type, as text a row scan decodes rather
	// than the driver's own value. A scan decodes two such texts: a
	// timestamp's canonical text (core.FormatTimestamp) and a document's or
	// an array's JSON, as SQLite stores them and MarshalValue writes them.
	// quarry.RowScanner refuses a dialect reporting true for any other type
	// a field the driver cannot scan itself holds.
	StoresAsText(t core.FieldType) bool
}

// DecimalOperand is what a decimal value is read from: a column, a document
// member or a bound parameter. A dialect renders it as the exact decimal
// value (Dialect.DecimalValue) or as what compares and orders it
// (Dialect.DecimalOrder), each from the operand itself, so the key of a
// value never re-reads the value's own SQL. Build one with DecimalColumn,
// DecimalMember or DecimalParam of an expression, a path or a placeholder;
// one naming nothing to read, the zero DecimalOperand among them, is
// ErrDecimalOperandInvalid.
type DecimalOperand struct {
	source decimalSource
	sql    string
	path   *JSONPath
}

type decimalSource uint8

const (
	decimalFromColumn decimalSource = iota + 1
	decimalFromMember
	decimalFromParam
)

// DecimalColumn is a decimal column, or a column mapper's expression, as
// expr reads it: the database's own encoding of the value.
func DecimalColumn(expr string) DecimalOperand {
	decimalColumn := DecimalOperand{source: decimalFromColumn, sql: expr}
	return decimalColumn
}

// DecimalMember is a decimal member of a document: a JSON number, or a
// string holding a decimal.
func DecimalMember(p *JSONPath) DecimalOperand {
	decimalMember := DecimalOperand{source: decimalFromMember, path: p}
	return decimalMember
}

// DecimalParam is a bound decimal's placeholder: its canonical text
// (core.DecimalText).
func DecimalParam(placeholder string) DecimalOperand {
	decimalParam := DecimalOperand{source: decimalFromParam, sql: placeholder}
	return decimalParam
}

// ErrDecimalOperandInvalid is a DecimalOperand that names nothing to read:
// the zero value, a DecimalMember of no path, or a DecimalColumn or
// DecimalParam of no SQL.
var ErrDecimalOperandInvalid = errors.New("filter: a decimal operand is DecimalColumn, DecimalMember or DecimalParam of an expression, a path or a placeholder")

// check is ErrDecimalOperandInvalid for an operand that names nothing to
// read.
func (o DecimalOperand) check() error {
	var named bool
	switch o.source {
	case decimalFromColumn, decimalFromParam:
		named = o.sql != ""
	case decimalFromMember:
		named = o.path != nil
	}
	if named {
		return nil
	}
	return ErrDecimalOperandInvalid
}

// decimalSQL is render of o, refusing an operand that names nothing to
// read: the exported decimal methods of every dialect.
func decimalSQL(o DecimalOperand, render func(DecimalOperand) string) (string, error) {
	err := o.check()
	if err != nil {
		return "", err
	}
	sql := render(o)
	return sql, nil
}

// fieldDecimal is the operand a decimal field's value is read from.
func fieldDecimal(d Dialect, f *FieldSchema) DecimalOperand {
	if f.Path != nil {
		decimal := DecimalMember(f.Path)
		return decimal
	}
	decimal := DecimalColumn(f.sql(d))
	return decimal
}

// decimalComparison renders a decimal field's equality or ordering: the
// field and its canonical text, bound as a parameter, both read through
// Dialect.DecimalOrder. ok is false for any other operator.
func decimalComparison(d Dialect, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (sql string, ok bool, err error) {
	switch op {
	case OpEq, OpNe, OpGt, OpGte, OpLt, OpLte:
	default:
		return "", false, nil
	}
	if value != nil {
		value, err = core.DecimalText(value)
		if err != nil {
			err = fmt.Errorf("field %s: %w", field.ExternalName, err)
			return "", true, err
		}
	}
	param := func(v any) string {
		param := d.decimalOrder(DecimalParam(bind(v)))
		return param
	}
	sql, ok, err = comparison(d.decimalOrder(fieldDecimal(d, field)), op, value, param)
	return sql, ok, err
}

// intervalOperand is what an interval is compared from: a column, an array
// column's element or an element path's member, as the database holds the
// value (intervalColumn), or an expression holding an interval's canonical
// ISO 8601 text, a bound parameter or a set's member (intervalParam). A
// dialect renders either as what compares intervals by value
// (Dialect.intervalOrder).
type intervalOperand struct {
	sql  string
	text bool
}

// intervalColumn is the interval value expr reads as the database holds it.
func intervalColumn(expr string) intervalOperand {
	o := intervalOperand{sql: expr}
	return o
}

// intervalParam is expr, which holds an interval's canonical ISO 8601 text
// (core.Interval.String).
func intervalParam(expr string) intervalOperand {
	o := intervalOperand{sql: expr, text: true}
	return o
}

// intervalComparison renders an interval field's equality: the field, which
// FieldExpr reads through Dialect.intervalOrder, and the value's canonical
// text, bound as a parameter and read through it too. ok is false for any
// other operator.
func intervalComparison(d Dialect, field *FieldSchema, op FilterOperator, value any, bind func(any) string) (sql string, ok bool, err error) {
	switch op {
	case OpEq, OpNe:
	default:
		return "", false, nil
	}
	param := func(v any) string {
		order := d.intervalOrder(intervalParam(bind(v)))
		return order
	}
	expr := FieldExpr(d, field)
	sql, ok, err = comparison(expr, op, value, param)
	return sql, ok, err
}

// comparison renders the operators every dialect spells alike: equality,
// ordering and the NULL tests. ok is false for the rest.
func comparison(expr string, op FilterOperator, value any, bind func(any) string) (sql string, ok bool, err error) {
	switch op {
	case OpEq:
		sql = expr + " = " + bind(value)
		return sql, true, nil
	case OpNe:
		sql = expr + " <> " + bind(value)
		return sql, true, nil
	case OpGt:
		sql = expr + " > " + bind(value)
		return sql, true, nil
	case OpGte:
		sql = expr + " >= " + bind(value)
		return sql, true, nil
	case OpLt:
		sql = expr + " < " + bind(value)
		return sql, true, nil
	case OpLte:
		sql = expr + " <= " + bind(value)
		return sql, true, nil
	case OpNull:
		sql = expr + " IS NULL"
		return sql, true, nil
	case OpNotNull:
		sql = expr + " IS NOT NULL"
		return sql, true, nil
	}
	return "", false, nil
}

// membership renders `$in` / `$nin` through render, which receives the
// set's members, each as a parameter binds it (core.StoredValue), none
// NULL and at least one, bound as one parameter so a statement's parameter
// count is independent of the set's size. An empty set matches nothing
// (`$in`) or everything (`$nin`), NULL or not. A NULL member — nil, a nil
// pointer or a NULL Valuer — makes a miss Unknown, as it does in
// `x IN (…, NULL)`, on every dialect: no typed array need hold it.
func membership(op FilterOperator, value any, render func(members []any, in bool) (string, error)) (string, error) {
	arr, err := memberList(op, value)
	if err != nil {
		return "", err
	}
	if len(arr) == 0 {
		if op == OpIn {
			return "1=0", nil
		}
		return "1=1", nil
	}
	members := make([]any, 0, len(arr))
	for i, m := range arr {
		stored, null, err := core.StoredValue(m)
		if err != nil {
			err = fmt.Errorf("$%s member %d: %w", op, i, err)
			return "", err
		}
		if !null {
			members = append(members, stored)
		}
	}
	if len(members) == 0 {
		return unknownSQL, nil // x IN (NULL) and x NOT IN (NULL) are Unknown for every x
	}
	sql, err := render(members, op == OpIn)
	if err != nil || len(members) == len(arr) {
		return sql, err
	}
	if op == OpIn {
		s := "(" + sql + " OR NULL)"
		return s, nil
	}
	s := "(" + sql + " AND NULL)"
	return s, nil
}

// memberList is a `$in` / `$nin`'s members: its value, a list.
func memberList(op FilterOperator, value any) ([]any, error) {
	members, ok := core.AnySlice(value)
	if !ok {
		err := fmt.Errorf("$%s requires an array value, got %s", op, gowalker.TypeText(reflect.TypeOf(value)))
		return nil, err
	}
	return members, nil
}

// errNilNode, noChildren, checkOneChild, noFieldSchema and noElements refuse a
// filter whose shape no statement renders and no plan evaluates
// (CompileFilter): the parser never builds one, a programmatic AST can.
var errNilNode = errors.New("filter: nil AST node")

func noChildren(n *FilterNode) error {
	err := fmt.Errorf("filter: %s node has no children", n.Op)
	return err
}

// checkOneChild refuses an OpNot or OpIsNotTrue node of other than one
// child.
func checkOneChild(n *FilterNode) error {
	switch len(n.Children) {
	case 1:
		return nil
	case 0:
		err := noChildren(n)
		return err
	}
	err := fmt.Errorf("filter: %s node has %d children, want 1", n.Op, len(n.Children))
	return err
}

func noFieldSchema(n *FilterNode) error {
	err := fmt.Errorf("filter: $%s condition has no field schema", n.Op)
	return err
}

func noElements(n *FilterNode) error {
	err := fmt.Errorf("filter: $%s on %s: the field has no elements", n.Op, n.Field.ExternalName)
	return err
}

// isOrdering reports the range operators; on strings they compare by code
// point on every backend.
func isOrdering(op FilterOperator) bool {
	ok := op == OpGt || op == OpGte || op == OpLt || op == OpLte
	return ok
}

// textValue returns a `$contains` / `$like` / `$ilike` operand.
func textValue(op FilterOperator, value any) (string, error) {
	s, ok := value.(string)
	if !ok {
		err := fmt.Errorf("$%s requires a string value, got %s", op, gowalker.TypeText(reflect.TypeOf(value)))
		return "", err
	}
	return s, nil
}

// unsupportedOperator is the error for an operator the field type does not
// define; parsed filters never reach it (CheckOperators), programmatic
// ASTs can.
func unsupportedOperator(field *FieldSchema, op FilterOperator) error {
	err := fmt.Errorf("operator %q is not defined for %s field %q", op, field.DataType, field.ExternalName)
	return err
}

// SQLBuilderOption configures a SQLBuilder.
type SQLBuilderOption func(*sqlBuilderConfig)

type sqlBuilderConfig struct {
	startParam int
	scope      relationScope
	related    relatedPolicies
}

// RelationScope is how a statement reaches related rows: which tenant's
// rows a tenant-scoped relation holds, and which rows of a policy-scoped
// relation's target the server's policy admits. Every builder takes one
// (WithRelationScope, ListRelationScope, WithFacetRelationScope,
// WithIncludeRelationScope, ResolveRelationScope), so a list's page,
// count, facets and includes are scoped alike. The zero value scopes no
// tenant, and a relation declaring a tenant column fails closed.
type RelationScope struct {
	// Tenant binds every tenant-scoped relation, at every depth, to one
	// tenant, in its tenant column's type. Nil or an empty string binds
	// none, as BuildBaseConstraints reads them.
	Tenant any
	// RowTenant holds every tenant-scoped relation to the tenant of the
	// row it hangs from, read from this column of the owner's table: for
	// rows of more than one tenant, such as a governed list's
	// (ComposeConstraints). It excludes Tenant and Unscoped.
	RowTenant string
	// Unscoped deliberately reaches tenant-scoped relations without a
	// tenant predicate, for platform tooling that works across tenants.
	// Never set it on a request path.
	Unscoped bool
	// Related is the server's policy for each policy-scoped relation's
	// target table (core.RelationSchema.Policy), by table. A relation
	// predicate on one without its table's policy is
	// ErrRelatedPolicyRequired.
	Related map[string]*PolicyConstraints
	// Now is the instant Related's relative-time tokens (`now-30d`)
	// resolve against: the request's, so its page, count, facets and
	// includes admit the same related rows. Zero is one reading per
	// statement: the list's own instant (ListNow), the wall clock
	// elsewhere.
	Now time.Time
}

// tenancy is s's hold on tenant-scoped relations.
func (s RelationScope) tenancy() relationScope {
	tenancy := relationScope{tenant: s.Tenant, unscoped: s.Unscoped, row: rowTenant{column: s.RowTenant}}
	return tenancy
}

// policies is s's policy for policy-scoped relations.
func (s RelationScope) policies() relatedPolicies {
	policies := relatedPolicies{byTable: s.Related, now: s.Now}
	return policies
}

// relationScope is how a builder scopes tenant-scoped junctions: bound to a
// tenant, held to the tenant of the row they hang from, or explicitly
// unscoped. The zero value is none of them, and any relation declaring a
// TenantColumn fails closed.
type relationScope struct {
	tenant   any
	unscoped bool
	row      rowTenant
}

// rowTenant is the owner's tenant column a list whose rows span tenants
// holds every tenant-scoped relation to (RelationScope.RowTenant): each related row
// is in the tenant of the row it hangs from, at every depth.
type rowTenant struct {
	column string
	// typ is column's type, "" when the schema does not declare it.
	typ core.FieldType
	// expr names column where the statement can see the owner's row: the
	// owner's table in a filter, the facet base's projection, the include
	// query's join.
	expr string
}

// over is sc for a statement over schema's table: a row tenant names the
// table's column, typed as schema declares it.
func (sc relationScope) over(d Dialect, schema *ResourceSchema) relationScope {
	if sc.row.column != "" && schema != nil {
		sc.row.typ = tenantColumnType(schema, sc.row.column)
		sc.row.expr = qualified(d, schema.Name, sc.row.column)
	}
	return sc
}

// tenantColumnType is the declared type of schema's column, "" when schema
// declares none: a pair table's tenant column, or a hand-built schema.
func tenantColumnType(schema *ResourceSchema, column string) core.FieldType {
	if schema == nil {
		return ""
	}
	systemField, ok := schema.SystemFields[column]
	if ok {
		return systemField.DataType
	}
	for _, f := range schema.Fields {
		matched := f.Relation == nil && f.Path == nil && f.RowColumn() == column
		if matched {
			return f.DataType
		}
	}
	return ""
}

// check refuses a scope that holds relations two ways, or a row tenant
// column that is no identifier.
func (sc relationScope) check() error {
	if sc.row.column == "" {
		return nil
	}
	if sc.bindsTenant() || sc.unscoped {
		err := errors.New("filter: relations follow the row's tenant, a bound tenant or none; more than one was set")
		return err
	}
	if !core.IsIdentifier(sc.row.column) {
		err := fmt.Errorf("filter: row tenant column %q is not an identifier", sc.row.column)
		return err
	}
	return nil
}

// ErrRelationTenantRequired is a tenant-scoped pair table joined under a
// scope that names no tenant and does not opt out: the server built the
// list without the tenant it must hold relations to.
var ErrRelationTenantRequired = errors.New("filter: a tenant-scoped pair table is joined without a tenant; bind one or opt out with an unscoped relation scope")

// clause returns " AND <alias>.<column>" compared with the tenant for
// table's tenant column of type typ ("" when undeclared): the bound tenant
// (through bind), or the owner row's tenant column. It is "" for a table
// without one or an unscoped scope, and an error when no scope was chosen.
func (sc relationScope) clause(d Dialect, table, column, alias string, typ core.FieldType, bind func(any) string) (string, error) {
	err := sc.tenantMissing(table, column)
	if err != nil {
		return "", err
	}
	switch {
	case column == "" || sc.unscoped:
		return "", nil
	case sc.row.column != "":
		clause := sc.row.match(qualified(d, alias, column), typ)
		return clause, nil
	}
	t := core.TypeInfo{Type: typ}
	if typ == "" {
		t = core.TypeOf(reflect.TypeOf(sc.tenant))
	}
	tenant, err := d.param(t, sc.tenant)
	if err != nil {
		err = fmt.Errorf("relation table %s tenant: %w", table, err)
		return "", err
	}
	clause := " AND " + qualified(d, alias, column) + " = " + bind(tenant)
	return clause, nil
}

// bindsTenant reports whether sc binds a tenant: its tenant names one
// (namesTenant).
func (sc relationScope) bindsTenant() bool {
	binds := namesTenant(sc.tenant)
	return binds
}

// tenantMissing is ErrRelationTenantRequired for a relation table whose
// tenant column sc holds to no tenant: sc binds none, follows no row's and
// does not opt out. Every reader of a relation table, its SQL and its
// lookups outside SQL, refuses it alike.
func (sc relationScope) tenantMissing(table, column string) error {
	if column == "" || sc.unscoped || sc.row.column != "" || sc.bindsTenant() {
		return nil
	}
	err := fmt.Errorf("relation table %s (tenant column %s): %w", table, column, ErrRelationTenantRequired)
	return err
}

// match is " AND <col> = <the row's tenant>". A UUID column and a string
// column compare by the UUID's canonical text, which the string column
// holds (a tenant key binds a UUID's canonical text to both): PostgreSQL
// has no operator between the two types. The string side is left bare so
// its index serves the comparison.
func (rt rowTenant) match(col string, typ core.FieldType) string {
	row := rt.expr
	switch {
	case typ == core.FieldTypeUUID && rt.typ == core.FieldTypeString:
		col = "CAST(" + col + " AS TEXT)"
	case typ == core.FieldTypeString && rt.typ == core.FieldTypeUUID:
		row = "CAST(" + row + " AS TEXT)"
	}
	s := " AND " + col + " = " + row
	return s
}

// WithStartParam sets the starting parameter index offset. The first generated
// placeholder will be startParam+1. For example, WithStartParam(3) produces
// $4, $5, ... (Postgres) or ?4, ?5, ... (SQLite). Default is 0 (first param $1).
// A negative offset is an error from Build.
func WithStartParam(n int) SQLBuilderOption {
	sqlBuilderOption := func(c *sqlBuilderConfig) { c.startParam = n }
	return sqlBuilderOption
}

// WithRelationScope scopes the relations the filter reaches
// (RelationScope).
func WithRelationScope(s RelationScope) SQLBuilderOption {
	sqlBuilderOption := func(c *sqlBuilderConfig) { c.scope, c.related = s.tenancy(), s.policies() }
	return sqlBuilderOption
}

// checkStartParam refuses a negative placeholder offset: the first
// placeholder, n+1, would be one no dialect numbers.
func checkStartParam(n int) error {
	if n < 0 {
		err := fmt.Errorf("filter: start parameter %d is negative: the first placeholder is the offset plus one", n)
		return err
	}
	return nil
}

// SQLBuilder generates parameterized SQL from a filter AST using a dialect.
type SQLBuilder struct {
	schema *ResourceSchema
	// table is the table schema's rows are read from, as the catalog
	// knows it, where the statement reads it through an alias, schema's
	// Name: a relation's target under its predicate (rowsTable).
	table      string
	dialect    Dialect
	startParam int
	scope      relationScope
	related    relatedPolicies
	// depth and visible are a relation predicate's nesting and the table
	// names its enclosing queries already use (buildRelated).
	depth   int
	visible []string
	// exprs are the computed columns of the schema the builder compiles,
	// resolved for its dialect.
	exprs columnExprs
}

type buildState struct {
	paramIndex int
	args       []any
	// bind, when set, binds values instead: a predicate rendered into a
	// statement another package numbers (VisibleRelated).
	bind func(any) string
	// negated is whether an odd number of $not enclose the node being built
	// within its statement or subquery, where a condition's Unknown and
	// False may select differently (Dialect.TwoValuedCondition).
	negated bool
}

// selecting builds a predicate a WHERE clause selects with: Unknown and
// False agree there, whatever negation encloses the subquery it filters.
func (s *buildState) selecting(build func() (string, error)) (string, error) {
	enclosing := s.negated
	s.negated = false
	defer func() { s.negated = enclosing }()
	selecting, err := build()
	return selecting, err
}

func (s *buildState) nextParam() int {
	s.paramIndex++
	return s.paramIndex
}

// binder returns the bind callback Dialect.Condition uses: append the value,
// return its placeholder.
func (s *buildState) binder(d Dialect) func(any) string {
	if s.bind != nil {
		return s.bind
	}
	binder := func(v any) string {
		s.args = append(s.args, v)
		binder := d.Placeholder(s.nextParam())
		return binder
	}
	return binder
}

// NewSQLBuilder creates a new SQLBuilder for the given schema and dialect.
func NewSQLBuilder(schema *ResourceSchema, dialect Dialect, opts ...SQLBuilderOption) *SQLBuilder {
	cfg := &sqlBuilderConfig{}
	for _, o := range opts {
		o(cfg)
	}
	sqlBuilder := &SQLBuilder{
		schema:     schema,
		dialect:    dialect,
		startParam: cfg.startParam,
		scope:      cfg.scope.over(dialect, schema),
		related:    cfg.related,
	}
	return sqlBuilder
}

// rowsTable is the table b's schema reads its rows from, as the catalog
// knows it: the aliased table's (SQLBuilder.table), or the schema's Name.
func (b *SQLBuilder) rowsTable() string {
	if b.table != "" {
		return b.table
	}
	return b.schema.Name
}

// targetTable is the table rel's target rows are read from: its target
// table, or a has-many's join table, which holds them.
func targetTable(rel *core.RelationSchema) string {
	if rel.TargetTable != "" {
		return rel.TargetTable
	}
	return rel.JoinTable
}

// Build walks the AST and generates a parameterized SQL WHERE clause. A
// *core.Error means the request is at fault; anything the server
// supplied that cannot be built — scope, policy, a relation's declaration,
// a programmatic AST, the dialect — is a plain error wrapping its cause,
// such as ErrRelatedPolicyRequired or ErrPolicyInvalid.
func (b *SQLBuilder) Build(ast *FilterAST) (*SQLResult, error) {
	sqlResult, err := b.build(ast, b.schema.ComputedSQL())
	return sqlResult, err
}

// build is Build with the schema's computed columns read (ComputedSQL).
func (b *SQLBuilder) build(ast *FilterAST, exprs columnExprs) (*SQLResult, error) {
	err := checkStartParam(b.startParam)
	if err != nil {
		return nil, err
	}
	err = b.scope.check()
	if err != nil {
		return nil, err
	}
	if ast == nil || ast.Root == nil {
		sqlResult := &SQLResult{Where: "1=1"}
		return sqlResult, nil
	}
	root := *b
	root.exprs = exprs
	root.related = b.related.at(time.Now().UTC())

	s := &buildState{paramIndex: b.startParam, args: make([]any, 0, 8)}

	where, err := root.buildNode(s, ast.Root)
	if err != nil {
		pe, ok := errors.AsType[*core.Error](err)
		if ok {
			return nil, pe
		}
		err = fmt.Errorf("filter: building SQL: %w", err)
		return nil, err
	}

	sqlResult := &SQLResult{
		Where:      where,
		Args:       s.args,
		ParamCount: s.paramIndex - b.startParam,
	}
	return sqlResult, nil
}

func (b *SQLBuilder) buildNode(s *buildState, node *FilterNode) (string, error) {
	if node == nil { // backstop: the parser rejects nil-producing inputs, but programmatic ASTs may not
		return "", errNilNode
	}
	switch node.Op {
	case OpAnd:
		logical, err := b.buildLogical(s, node, " AND ")
		return logical, err
	case OpOr:
		logical, err := b.buildLogical(s, node, " OR ")
		return logical, err
	case OpNot:
		text, err := b.buildNot(s, node)
		return text, err
	case OpIsNotTrue:
		text, err := b.buildIsNotTrue(s, node)
		return text, err
	case OpRawSQL:
		rawSQL, err := b.buildRawSQL(s, node)
		return rawSQL, err
	case OpUnknown:
		return unknownSQL, nil
	case OpMember:
		member, err := b.buildMember(s, node)
		return member, err
	case OpKeyIn:
		keySet, err := b.buildKeySet(s, node)
		return keySet, err
	default:
		condition, err := b.buildCondition(s, node)
		return condition, err
	}
}

// buildRawSQL injects a pre-built SQL expression in parentheses, so it is one
// operand of whatever joins it: a raw `a OR b` ANDed with the tenant floor
// must not bind the floor to `a` alone. Its local `$N` placeholders are
// renumbered to the builder's parameter indices, each bound to the matching
// RawArgs entry.
//
// Each `$N` occurrence, left to right, gets its own parameter slot and its own
// RawArgs[N-1] append, so the result is correct for numbered (`$K`) and
// positional (`?`) dialects, repeated and out-of-order placeholders included.
// rawPlaceholderRe matches whole tokens, so `$1` never matches inside `$10`.
func (b *SQLBuilder) buildRawSQL(s *buildState, node *FilterNode) (string, error) {
	trimmed := strings.TrimSpace(node.RawSQL) // an empty predicate would admit every row
	if trimmed == "" {
		err := errors.New("filter: raw SQL node has no SQL")
		return "", err
	}
	var rebuildErr error
	out := rawPlaceholderRe.ReplaceAllStringFunc(node.RawSQL, func(tok string) string {
		n, err := strconv.Atoi(tok[1:])
		if err != nil || n < 1 || n > len(node.RawArgs) {
			rebuildErr = fmt.Errorf("raw SQL placeholder %s out of range [1,%d]", tok, len(node.RawArgs))
			return tok
		}
		idx := s.nextParam()
		s.args = append(s.args, node.RawArgs[n-1])
		repl := b.dialect.Placeholder(idx)
		return repl
	})
	if rebuildErr != nil {
		return "", rebuildErr
	}
	rawSQL := "(" + out + ")"
	return rawSQL, nil
}

func (b *SQLBuilder) buildLogical(s *buildState, node *FilterNode, joiner string) (string, error) {
	if len(node.Children) == 0 { // never emit `()` — parser rejects these; programmatic ASTs fail loud
		err := noChildren(node)
		return "", err
	}
	if len(node.Children) == 1 {
		logical, err := b.buildNode(s, node.Children[0])
		return logical, err
	}
	var sb strings.Builder
	sb.WriteByte('(')
	for i, child := range node.Children {
		if i > 0 {
			sb.WriteString(joiner)
		}
		sql, err := b.buildNode(s, child)
		if err != nil {
			return "", err
		}
		sb.WriteString(sql)
	}
	sb.WriteByte(')')
	logical := sb.String()
	return logical, nil
}

func (b *SQLBuilder) buildNot(s *buildState, node *FilterNode) (string, error) {
	err := checkOneChild(node) // parser guarantees one child; programmatic ASTs fail loud
	if err != nil {
		return "", err
	}
	s.negated = !s.negated
	sql, err := b.buildNode(s, node.Children[0])
	s.negated = !s.negated
	if err != nil {
		return "", err
	}
	text := "NOT (" + sql + ")"
	return text, nil
}

// buildIsNotTrue compiles OpIsNotTrue to `(child) IS NOT TRUE`, which maps
// the child's False and Unknown alike to true. Its child is therefore
// built as a selection predicate, whatever negation encloses it: where it
// is Unknown a two-valued rendering is False, which IS NOT TRUE reads the
// same.
func (b *SQLBuilder) buildIsNotTrue(s *buildState, node *FilterNode) (string, error) {
	err := checkOneChild(node)
	if err != nil {
		return "", err
	}
	sql, err := s.selecting(func() (string, error) {
		child, buildErr := b.buildNode(s, node.Children[0])
		return child, buildErr
	})
	if err != nil {
		return "", err
	}
	text := "(" + sql + ") IS NOT TRUE"
	return text, nil
}

func (b *SQLBuilder) buildCondition(s *buildState, node *FilterNode) (string, error) {
	if node.Field == nil {
		err := noFieldSchema(node)
		return "", err
	}
	node = b.computed(node)
	if node.Field.Relation == nil && (node.Op == OpSome || node.Op == OpNone) {
		if node.Field.Elements == nil && !isScalarArray(node.Field) {
			err := noElements(node)
			return "", err
		}
		condition, err := b.buildElements(s, node)
		return condition, err
	}
	if node.Field.Relation != nil {
		if node.Field.Related != nil && node.Op != OpSome && node.Op != OpNone {
			// A key comparison built without the parser — a policy, a
			// programmatic AST — still reaches only the visible related rows.
			n, err := relatedShorthand(node)
			if err != nil {
				return "", err
			}
			node = n
		}
		if node.Field.Related == nil {
			condition, err := b.buildPairTable(s, node)
			return condition, err
		}
		condition, err := b.buildRelated(s, node)
		return condition, err
	}
	bind := s.binder(b.dialect)
	if !s.negated {
		sql, ok, err := b.dialect.TwoValuedCondition(node.Field, node.Op, node.Value, bind)
		if err != nil || ok {
			return sql, err
		}
	}
	if node.Field.Path != nil && node.Field.DataType == core.FieldTypeArray {
		condition, err := b.buildArrayPath(s, node)
		return condition, err
	}
	condition, err := b.dialect.Condition(node.Field, node.Op, node.Value, bind)
	return condition, err
}

// computed is n reading its field through the computed column's expression
// when the field is one.
func (b *SQLBuilder) computed(n *FilterNode) *FilterNode {
	f := b.exprs.field(n.Field)
	if f == n.Field {
		return n
	}
	out := *n
	out.Field = f
	computed := &out
	return computed
}

// buildPairTable compiles a key comparison on a pair table the relation tag
// declares as the relation predicate it is, through buildRelated: the pair
// table is the target, its typed key the target columns. A key of several
// columns takes only the NULL tests (checkPairKeyOp).
//
//	$eq / $in / other ops  EXISTS     (… AND <tgt> <op> …)
//	$ne / $nin             NOT EXISTS (… AND <tgt> = / IN …)
//	$null: true            NOT EXISTS (…)   — no related rows
//	$null: false           EXISTS     (…)   — at least one related row
//
// An empty `$in` matches no owner and an empty `$nin` every owner, without
// a subquery.
func (b *SQLBuilder) buildPairTable(s *buildState, node *FilterNode) (string, error) {
	f := node.Field
	rel := f.Relation
	err := checkPairKeyOp(f, node.Op)
	if err != nil {
		return "", err
	}
	op, cond := OpSome, node.Op
	switch node.Op {
	case OpNull:
		op, cond = OpNone, ""
	case OpNotNull:
		cond = ""
	case OpNe:
		op, cond = OpNone, OpEq
	case OpIn, OpNin:
		arr, ok := core.AnySlice(node.Value)
		if !ok {
			err = fmt.Errorf("$%s requires an array value, got %s", node.Op, gowalker.TypeText(reflect.TypeOf(node.Value)))
			return "", err
		}
		if len(arr) == 0 {
			if node.Op == OpIn {
				return "1=0", nil
			}
			return "1=1", nil
		}
		if node.Op == OpNin {
			op, cond = OpNone, OpIn
		}
	}
	pair := *f
	pair.Related = &ResourceSchema{Name: rel.JoinTable, PrimaryKey: slices.Clone(rel.TargetColumns)}
	lowered := &FilterNode{Field: &pair, Op: op}
	if len(rel.TargetColumns) == 1 {
		target := rel.TargetColumns[0]
		key := &FieldSchema{
			ExternalName: f.ExternalName, Table: rel.JoinTable, Column: target,
			DataType: f.DataType, NumberKind: f.NumberKind,
		}
		pair.Related.SystemFields = map[string]*FieldSchema{target: key}
		if cond != "" {
			lowered.Children = []*FilterNode{{Field: key, Op: cond, Value: node.Value}}
		}
	}
	pairTable, err := b.buildRelated(s, lowered)
	return pairTable, err
}

// checkPairKeyOp refuses a comparison on a pair table compared by a target
// key of several columns, which one value cannot name: such a field takes
// only the NULL tests, whether the owner has pairs.
func checkPairKeyOp(f *FieldSchema, op FilterOperator) error {
	if len(f.Relation.TargetColumns) == 1 || op == OpNull || op == OpNotNull {
		return nil
	}
	err := invalidRelation(f, fmt.Sprintf("compares a key of several columns, which $%s cannot name; it takes $null", op))
	return err
}
