package filter

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
	"github.com/ashtonian/pkg/quarry/internal/dialect"
)

// ChangedCondition is column COLLATE BINARY IS NOT expr: the stored value
// and the written one differ as stored. IS NOT is SQLite's null-safe
// inequality on every version that runs the SQL (IS DISTINCT FROM is a
// 3.39 alias). BINARY overrides a NOCASE or RTRIM column and keeps its
// affinity, which converts the value for the comparison as it does on
// store. A column of a type whose text spells one value more than one way
// (canonical.KindOf: a document, an array, a decimal, a UUID, a timestamp,
// a value type) must also differ by value: their parse_canonical forms
// (quarrysql), which patch.ComposedPatch.Apply compares too. The stored
// comparison goes first, so a row holding the very value written costs no
// call.
func (SQLiteDialect) ChangedCondition(column, expr string, t core.TypeInfo) (string, error) {
	stored := column + " COLLATE BINARY IS NOT " + expr
	kind, byValue := canonical.StoredKind(t)
	if !byValue {
		return stored, nil
	}
	changedCondition := "(" + stored + " AND " + sqliteCanonical(column, kind) + " IS NOT " + sqliteCanonical(expr, kind) + ")"
	return changedCondition, nil
}

// MonotonicStamp is quarry_stamp(bound, column, n), which quarrysql
// registers: the later of the stamp's time and the stored stamp plus n
// microseconds, in canonical text (core.StampAfter). SQLite has no
// arithmetic over its text timestamps; the UPDATE evaluates the function
// on the row it writes, under the database's write lock.
func (SQLiteDialect) MonotonicStamp(column, bound string, step time.Duration) (string, error) {
	micros := strconv.FormatInt(step.Microseconds(), 10)
	stamp := dialect.SQLiteStampFunc + "(" + bound + ", " + column + ", " + micros + ")"
	return stamp, nil
}

// ChangedDocumentCondition compares the document a merge or the member
// methods built with the stored one as ChangedCondition compares a document
// column: by their text, then by their JSON value, since json_patch,
// json_set and json_remove return the stored document's text unspaced.
func (d SQLiteDialect) ChangedDocumentCondition(column, doc string) (string, error) {
	changedDocumentCondition, err := d.ChangedCondition(column, doc, core.TypeInfo{Type: core.FieldTypeJSON})
	return changedDocumentCondition, err
}

// AssignedValue is MarshalValue's: SQLite stores the value bound, of any type,
// in a column of any type.
func (d SQLiteDialect) AssignedValue(_, _ string, value any, t core.TypeInfo) (any, error) {
	bound, err := d.MarshalValue(value, t)
	return bound, err
}

// AssignedDocument is doc's parse_canonical form (quarrysql), the one text
// MarshalValue writes its value in: json_patch, json_set, json_remove and
// json_insert keep the stored text's member order and each number as it was
// written, and a UNIQUE column compares text.
func (SQLiteDialect) AssignedDocument(_, _, doc string, t core.TypeInfo) string {
	kind, ok := canonical.KindOf(t)
	if !ok {
		return doc
	}
	assigned := sqliteCanonical(doc, kind)
	return assigned
}

// sqliteCanonical is expr's form as a value of kind, whose name holds no
// quote.
func sqliteCanonical(expr string, kind canonical.Kind) string {
	s := canonical.SQLiteFunc + "(" + expr + ", '" + string(kind) + "')"
	return s
}

// MergePatch is json_patch, SQLite's RFC 7396, with the patch bound as its
// JSON text and a NULL document merged as {}.
func (SQLiteDialect) MergePatch(doc string, patch map[string]any, bind func(any) string) (string, error) {
	text, err := json.Marshal(patch)
	if err != nil {
		return "", err
	}
	s := "json_patch(COALESCE(" + doc + ", '{}'), " + bind(string(text)) + ")"
	return s, nil
}

// ArrayAppend inserts at '$[#]' of the JSON text array, a NULL one as []. The
// element is bound as its JSON encoding — the one a full replace writes —
// and read back through json(): a bound SQL value would be inserted as a
// SQL scalar, so a Go true would land as the integer 1. An integer element
// above int64 is core.ErrIntegerBeyondStorage, as a whole array's is.
func (SQLiteDialect) ArrayAppend(_, _, array string, element any, t core.TypeInfo, bind func(any) string) (string, error) {
	if t.Type == core.FieldTypeInt {
		err := core.StoredInteger(element)
		if err != nil {
			return "", err
		}
	}
	data, err := json.Marshal(element)
	if err != nil {
		err = fmt.Errorf("encoding the appended element: %w", err)
		return "", err
	}
	arrayAppend := "json_insert(COALESCE(" + array + ", '[]'), '$[#]', json(" + bind(string(data)) + "))"
	return arrayAppend, nil
}

// MemberDocument is expr itself: SQLite's JSON functions read its text.
func (SQLiteDialect) MemberDocument(expr string) (string, error) { return expr, nil }

// SetMember is json_set at the member's JSON path (sqliteMemberPath), its
// value read back through json() so a document stays one.
func (SQLiteDialect) SetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error) {
	path := sqliteMemberPath(member, bind)
	setMember := "json_set(" + doc + ", " + path + ", json(" + bind(string(value)) + "))"
	return setMember, nil
}

// RemoveMember is json_remove at the member's JSON path.
func (SQLiteDialect) RemoveMember(doc string, member []string, bind func(any) string) (string, error) {
	path := sqliteMemberPath(member, bind)
	removeMember := "json_remove(" + doc + ", " + path + ")"
	return removeMember, nil
}

// HasMember reads the member's json_type, NULL where it is missing.
func (SQLiteDialect) HasMember(doc string, member []string, bind func(any) string) (string, error) {
	path := sqliteMemberPath(member, bind)
	s := "(json_type(" + doc + ", " + path + ") IS NOT NULL)"
	return s, nil
}

// IsObject compares the member's json_type with 'object'.
func (SQLiteDialect) IsObject(doc string, member []string, bind func(any) string) (string, error) {
	if len(member) == 0 {
		isObject := "COALESCE(json_type(" + doc + ") = 'object', FALSE)"
		return isObject, nil
	}
	path := sqliteMemberPath(member, bind)
	isObject := "COALESCE(json_type(" + doc + ", " + path + ") = 'object', FALSE)"
	return isObject, nil
}

// DropEmptyMember names doc once in a scalar subquery and looks for an
// entry of the member with json_each, which walks an object's members and
// an array's elements alike.
func (SQLiteDialect) DropEmptyMember(doc string, member []string, bind func(any) string) (string, error) {
	path := sqliteMemberPath(member, bind)
	dropped := "(SELECT CASE WHEN json_type(_emptied.doc, " + path + ") IN ('object', 'array') AND NOT EXISTS (SELECT 1 FROM json_each(_emptied.doc, " + path + "))" +
		" THEN json_remove(_emptied.doc, " + path + ") ELSE _emptied.doc END FROM (SELECT " + doc + " AS doc) AS _emptied)"
	return dropped, nil
}

// sqliteMemberPath binds member's JSON path (dialect.SQLiteJSONPath). It
// escapes a double quote or a backslash inside a quoted label, which SQLite
// reads as written from dialect.SQLiteMinVersion, the oldest release
// quarrysql.New opens a provider on.
func sqliteMemberPath(member []string, bind func(any) string) string {
	memberPath := bind(dialect.SQLiteJSONPath(member))
	return memberPath
}

// RelationRows reads the owners and the values each from one bound JSON
// array with json_each: a one-column key as each row's value, a longer
// key's columns by position from each row's array, each of no affinity
// (sqliteMember). SQLite types values by the column's affinity on insert,
// so no row type is needed, and a pair's column compares with them as with
// a bound parameter. The tenant binds as a parameter of its own, and the
// condition true makes a WHERE that parts the upsert's ON CONFLICT from a
// join's ON.
func (d SQLiteDialect) RelationRows(rel *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	bindKeys := func(keys []core.Key) (string, error) {
		var doc any = keys
		if len(keys) > 0 && len(keys[0]) == 1 {
			scalars := make([]any, len(keys))
			for i, k := range keys {
				scalars[i] = k[0]
			}
			doc = scalars
		}
		arr, err := core.StorageValue(core.TypeInfo{Type: core.FieldTypeArray}, doc)
		if err != nil {
			return "", err
		}
		bindKeys := bind(arr)
		return bindKeys, nil
	}
	ownersParam, err := bindKeys(owners)
	if err != nil {
		return core.PairRows{}, err
	}
	valuesParam, err := bindKeys(values)
	if err != nil {
		return core.PairRows{}, err
	}
	read := func(alias string, width int) []string {
		if width == 1 {
			columns := []string{sqliteMember(alias + ".value")}
			return columns
		}
		positions := make([]string, width)
		for i := range positions {
			positions[i] = "json_extract(" + alias + ".value, '$[" + strconv.Itoa(i) + "]')"
		}
		return positions
	}
	rows := core.PairRows{
		Sources: read("o", len(rel.SourceColumns)),
		Targets: read("v", len(rel.TargetColumns)),
		From:    " FROM json_each(" + ownersParam + ") AS o, json_each(" + valuesParam + ") AS v",
		Where:   []string{"true"},
	}
	if tenant != nil {
		rows.Tenant = bind(tenant.Value)
	}
	return rows, nil
}

// RelationPairRows reads the pairs from one bound JSON array of an array
// per pair, its source columns then its target columns by position, each
// of no affinity, as RelationRows reads a longer key.
func (d SQLiteDialect) RelationPairRows(rel *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	arr, err := core.StorageValue(core.TypeInfo{Type: core.FieldTypeArray}, pairs)
	if err != nil {
		err = fmt.Errorf("pairs: %w", err)
		return core.PairRows{}, err
	}
	param := bind(arr)
	position := func(i int) string {
		extracted := "json_extract(p.value, '$[" + strconv.Itoa(i) + "]')"
		return extracted
	}
	rows := core.PairRows{
		Sources: make([]string, len(rel.SourceColumns)),
		Targets: make([]string, len(rel.TargetColumns)),
		From:    " FROM json_each(" + param + ") AS p",
		Where:   []string{"true"},
	}
	for i := range rel.SourceColumns {
		rows.Sources[i] = position(i)
	}
	for i := range rel.TargetColumns {
		rows.Targets[i] = position(len(rel.SourceColumns) + i)
	}
	if tenant != nil {
		rows.Tenant = bind(tenant.Value)
	}
	return rows, nil
}
