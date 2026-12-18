package filter

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/internal/canonical"
)

// ChangedCondition is column IS DISTINCT FROM expr and, where a type's
// equality is coarser than the text a read returns, their texts compared
// under "C" collation; a document compares by its canonical jsonb text,
// whatever its column's type, a decimal by value alone, and what a type
// writes itself by the column's text (pgStoredChanged). It is one operand,
// which a caller may AND or OR.
func (PostgresDialect) ChangedCondition(column, expr string, t core.TypeInfo) (string, error) {
	changedCondition, err := pgChangedCondition(column, expr, t)
	return changedCondition, err
}

func pgChangedCondition(column, expr string, t core.TypeInfo) (string, error) {
	if t.WritesItself() {
		changedCondition := pgStoredChanged(column, expr)
		return changedCondition, nil
	}
	kind, byForm := canonical.KindOf(t)
	switch {
	case byForm && kind == canonical.Document:
		changedCondition := pgDocumentChanged(column, expr)
		return changedCondition, nil
	case t.Type == core.FieldTypeDecimal:
		// A decimal's value has no scale (core.DecimalText binds 1.50 as
		// 1.5), and a numeric(p,s) column pads every value to s: its text
		// would differ from the bound value's on every write.
		changedCondition := column + " IS DISTINCT FROM " + expr
		return changedCondition, nil
	}
	// A type's equality can be coarser than the text a read returns — an
	// interval's units, a float's zero sign, citext, a nondeterministic
	// collation — so the text decides. Every other type quarry writes, an
	// array's elements included, has one output text per value, so the text
	// is the value. The equality goes first because PostgreSQL types a
	// placeholder at its first use and the WHERE precedes the SET clause: it
	// types the placeholder as the column (an enum, a domain), where a first
	// use as text would not. Parenthesized, the OR stays one operand when a
	// caller ANDs it beside a tenant predicate.
	changedCondition := "(" + column + " IS DISTINCT FROM " + expr + " OR " + column + `::text COLLATE "C" IS DISTINCT FROM (` + expr + ")::text)"
	return changedCondition, nil
}

// pgStoredChanged compares a column whose type writes its own value
// (core.TypeInfo.WritesItself) with expr by the text the column's type
// gives each. It asks nothing else of either: the value may be no JSON, and
// the column's type may have no equality operator, as json has none.
func pgStoredChanged(column, expr string) string {
	written := pgTypedAs(column, expr)
	storedChanged := column + `::text COLLATE "C" IS DISTINCT FROM (` + written + ")::text"
	return storedChanged
}

// pgTypedAs is expr, a value written to column, typed as the column where it
// is a bare placeholder: a cast would type the placeholder itself, which the
// SET clause then assigns, and a CASE gives its branches one type without
// comparing them.
func pgTypedAs(column, expr string) string {
	if !pgPlaceholder(expr) {
		return expr
	}
	typed := "(CASE WHEN false THEN " + column + " ELSE " + expr + " END)"
	return typed
}

// pgPlaceholder reports whether expr is a bare placeholder ($n).
func pgPlaceholder(expr string) bool {
	digits, ok := strings.CutPrefix(expr, "$")
	matched := ok && digits != "" && strings.Trim(digits, "0123456789") == ""
	return matched
}

// MonotonicStamp is the later of bound and the stored stamp plus step
// (pgMonotonicStamp).
func (PostgresDialect) MonotonicStamp(column, bound string, step time.Duration) (string, error) {
	stamp := pgMonotonicStamp(column, bound, step)
	return stamp, nil
}

// pgMonotonicStamp is GREATEST(bound, column + INTERVAL 'n microseconds'),
// which PostgreSQL and CockroachDB read alike. GREATEST skips a NULL
// stored stamp, and an UPDATE that waited for the row's lock evaluates it
// on the version it locks, so the writer that locks the row second stamps
// it later whichever read its clock first.
func pgMonotonicStamp(column, bound string, step time.Duration) string {
	micros := strconv.FormatInt(step.Microseconds(), 10)
	stamp := "GREATEST(" + bound + ", " + column + " + INTERVAL '" + micros + " microseconds')"
	return stamp
}

// ChangedDocumentCondition compares the column and the jsonb document a
// merge or the member methods built by their canonical jsonb text, whatever
// type the column has.
func (PostgresDialect) ChangedDocumentCondition(column, doc string) (string, error) {
	changedDocumentCondition := pgDocumentChanged(column, doc)
	return changedDocumentCondition, nil
}

// pgDocumentChanged compares a document column with expr as documents, the
// column read as jsonb: json has no equality operator, a text column's
// equality is its text's, and jsonb's text is canonical — key order and
// whitespace do not count, a number's written form does. A text column
// that holds no JSON fails the cast, and so the statement. The cast
// alone would type a placeholder as json, which a batch's CASE over its
// rows cannot hold beside a jsonb or text column, so it takes the column's
// type first.
func pgDocumentChanged(column, expr string) string {
	written := pgTypedAs(column, expr)
	documentChanged := column + `::jsonb::text COLLATE "C" IS DISTINCT FROM (` + written + ")::json::jsonb::text"
	return documentChanged
}

// AssignedDocument is doc in its column's type, where the dialect's catalog
// (WithCatalog) declares it (pgAssignedDocument), and doc otherwise: jsonb
// and a typed array compare by value.
func (d PostgresDialect) AssignedDocument(table, column, doc string, t core.TypeInfo) string {
	assigned := pgAssignedDocument(d.catalog, table, column, doc, t)
	return assigned
}

// AssignedValue is value as MarshalValue binds it, as text where the catalog
// the dialect holds declares column of table json, jsonb or one of text, and
// as a native array's elements where it declares one, whatever the list's type
// writes itself.
func (d PostgresDialect) AssignedValue(table, column string, value any, t core.TypeInfo) (any, error) {
	bound, err := pgAssignedValue(d.catalog, table, column, value, t)
	return bound, err
}

// pgAssignedValue is value as MarshalValue binds it for column as catalog,
// nil for none, declares it (core.TypeInfo.StoredIn), but for a type that
// writes its text as bytes, bound as a string for a column declared json,
// jsonb or one of text: pgx sends bytes to a parameter whose type it does not
// know (a citext, a CockroachDB domain, any parameter in the exec and simple
// protocol modes) as bytea's hex.
func pgAssignedValue(catalog *core.Catalog, table, column string, value any, t core.TypeInfo) (any, error) {
	var declared core.CatalogColumn
	if catalog != nil {
		declared, _ = catalog.Column(table, column)
	}
	t = t.StoredIn(declared)
	bound, err := pgMarshalValue(value, t)
	if err != nil {
		return nil, err
	}
	_, valuer := bound.(driver.Valuer)
	if !valuer || !t.WritesItself() || !readsDocumentText(declared) {
		return bound, nil
	}
	written, err := core.StorageValue(t, bound)
	if err != nil {
		return nil, err
	}
	raw, isBytes := written.([]byte)
	if !isBytes {
		return bound, nil
	}
	text := string(raw)
	return text, nil
}

// readsDocumentText reports whether declared, a column's type, reads a
// document from its text, through any domain: json, jsonb or one of text.
func readsDocumentText(declared core.CatalogColumn) bool {
	reads := declared.Base == "json" || declared.Base == "jsonb" || textTypeName(declared.Base)
	return reads
}

// pgAssignedDocument is doc, the jsonb document a merge or the member
// methods built, cast to json or text where catalog declares column of table
// one, through any domain. A SET clause assigns jsonb to either, but a batch
// assigns through a CASE beside the stored column, whose branches need one
// type. Every type of text but citext takes text: a cast to the column's own
// would cut the document to a character's default width of one. CockroachDB
// reads no placeholder as both citext and text, so citext takes its own.
func pgAssignedDocument(catalog *core.Catalog, table, column, doc string, t core.TypeInfo) string {
	if catalog == nil || !core.IsDocument(t.Type) {
		return doc
	}
	declared, _ := catalog.Column(table, column)
	switch {
	case declared.Base == "json", declared.Base == "citext":
		assigned := doc + "::" + declared.Base
		return assigned
	case textTypeName(declared.Base):
		assigned := doc + "::text"
		return assigned
	}
	return doc
}

// MergePatch compiles the merge level by level over jsonb (pgMerge):
// PostgreSQL has no RFC 7396 function. The document is read as jsonb
// whatever its column's type (MemberDocument), since no cast makes a json
// or text column a jsonb function's argument, and the jsonb result assigns
// back to a jsonb, json or text column.
func (d PostgresDialect) MergePatch(doc string, patch map[string]any, bind func(any) string) (string, error) {
	mergePatch, err := pgMergePatch(d, doc, patch, bind)
	return mergePatch, err
}

func pgMergePatch(d postgresFamily, doc string, patch map[string]any, bind func(any) string) (string, error) {
	doc, err := d.MemberDocument(doc)
	if err != nil {
		return "", err
	}
	levels := 0
	mergePatch, err := pgMerge(doc, patch, bind, &levels)
	return mergePatch, err
}

// pgMerge compiles the merge of patch into the document target: the target
// when it is an object (else {}), minus the deleted keys, joined with one
// bound jsonb object holding the scalar and array members and one
// two-argument jsonb_build_object per nested object. A level with nested
// objects names its target once in a scalar subquery, and each nested level
// reads its own target from that name, so target is evaluated once, the SQL
// and its arguments grow linearly with the patch, and no call nears
// PostgreSQL's 100-argument limit however wide a level is.
func pgMerge(target string, patch map[string]any, bind func(any) string, levels *int) (string, error) {
	self := "COALESCE(jsonb_path_query_first(" + target + `, 'strict $ ? (@.type() == "object")'), '{}'::jsonb)`
	alias := ""
	if hasNestedObject(patch) {
		alias = fmt.Sprintf("_merge%d", *levels)
		*levels++
		self, target = alias+".doc", self
	}
	var deleted []string
	members := map[string]any{}
	var nested []string
	for _, k := range slices.Sorted(maps.Keys(patch)) {
		switch v := patch[k].(type) {
		case nil:
			deleted = append(deleted, k)
		case map[string]any:
			key := bind(k) + "::text"
			sub, err := pgMerge("("+self+" -> "+key+")", v, bind, levels)
			if err != nil {
				return "", err
			}
			nested = append(nested, "jsonb_build_object("+key+", "+sub+")")
		default:
			members[k] = v
		}
	}
	var expr strings.Builder
	expr.WriteString(self)
	if len(deleted) > 0 {
		removed := pgArray(deleted)
		expr.WriteString(" - ")
		expr.WriteString(bind(removed))
		expr.WriteString("::text[]")
	}
	if len(members) > 0 {
		doc, err := json.Marshal(members)
		if err != nil {
			err = fmt.Errorf("merge members: %w", err)
			return "", err
		}
		expr.WriteString(" || ")
		expr.WriteString(bind(string(doc)))
		expr.WriteString("::jsonb")
	}
	for _, n := range nested {
		expr.WriteString(" || ")
		expr.WriteString(n)
	}
	if alias == "" {
		merge := "(" + expr.String() + ")"
		return merge, nil
	}
	merge := "(SELECT " + expr.String() + " FROM (SELECT " + target + " AS doc) AS " + alias + ")"
	return merge, nil
}

func hasNestedObject(patch map[string]any) bool {
	for _, v := range patch {
		_, ok := v.(map[string]any)
		if ok {
			return true
		}
	}
	return false
}

// ArrayAppend is array_append over the array, a NULL one as the untyped
// '{}', which takes the column's array type, so BIGINT[] and UUID[] columns
// append as well as TEXT[]. The element binds as a value of the column's
// element type (MarshalValue), which types the parameter. It keeps element
// order; the UPDATE's row lock serialises concurrent appenders without
// losing values.
func (d PostgresDialect) ArrayAppend(_, _, array string, element any, t core.TypeInfo, bind func(any) string) (string, error) {
	arrayAppend, err := pgArrayAppend(d, array, element, t, bind)
	return arrayAppend, err
}

func pgArrayAppend(d postgresFamily, array string, element any, t core.TypeInfo, bind func(any) string) (string, error) {
	value, err := d.MarshalValue(element, t)
	if err != nil {
		return "", err
	}
	arrayAppend := "array_append(COALESCE(" + array + ", '{}'), " + bind(value) + ")"
	return arrayAppend, nil
}

// MemberDocument reads expr as jsonb, whatever type its column has (jsonb,
// json or text): jsonb_set, #- and #> take jsonb.
func (PostgresDialect) MemberDocument(expr string) (string, error) {
	memberDocument, err := pgMemberDocument(expr)
	return memberDocument, err
}

func pgMemberDocument(expr string) (string, error) {
	memberDocument := expr + "::jsonb"
	return memberDocument, nil
}

// SetMember is jsonb_set, which creates a missing last member: the
// member's path bound as text[], its value as jsonb.
func (PostgresDialect) SetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error) {
	setMember, err := pgSetMember(doc, member, value, bind)
	return setMember, err
}

func pgSetMember(doc string, member []string, value json.RawMessage, bind func(any) string) (string, error) {
	path := pgMemberPath(member, bind)
	setMember := "jsonb_set(" + doc + ", " + path + ", " + bind(string(value)) + "::jsonb, true)"
	return setMember, nil
}

// RemoveMember is #-, the member's path bound as text[].
func (PostgresDialect) RemoveMember(doc string, member []string, bind func(any) string) (string, error) {
	removeMember, err := pgRemoveMember(doc, member, bind)
	return removeMember, err
}

func pgRemoveMember(doc string, member []string, bind func(any) string) (string, error) {
	removeMember := "(" + doc + " #- " + pgMemberPath(member, bind) + ")"
	return removeMember, nil
}

// HasMember reads the member with #>, NULL where it is missing.
func (PostgresDialect) HasMember(doc string, member []string, bind func(any) string) (string, error) {
	s, err := pgHasMember(doc, member, bind)
	return s, err
}

func pgHasMember(doc string, member []string, bind func(any) string) (string, error) {
	s := "((" + doc + " #> " + pgMemberPath(member, bind) + ") IS NOT NULL)"
	return s, nil
}

// IsObject is jsonb_typeof of the member, read with #>.
func (PostgresDialect) IsObject(doc string, member []string, bind func(any) string) (string, error) {
	isObject, err := pgIsObject(doc, member, bind)
	return isObject, err
}

func pgIsObject(doc string, member []string, bind func(any) string) (string, error) {
	if len(member) > 0 {
		doc = "(" + doc + " #> " + pgMemberPath(member, bind) + ")"
	}
	isObject := "COALESCE(jsonb_typeof(" + doc + ") = 'object', FALSE)"
	return isObject, nil
}

// DropEmptyMember names doc once in a scalar subquery, as pgMerge names a
// level's target, and compares the member with jsonb's empty object and
// array.
func (PostgresDialect) DropEmptyMember(doc string, member []string, bind func(any) string) (string, error) {
	dropped, err := pgDropEmptyMember(doc, member, bind)
	return dropped, err
}

func pgDropEmptyMember(doc string, member []string, bind func(any) string) (string, error) {
	path := pgMemberPath(member, bind)
	dropped := "(SELECT CASE WHEN _emptied.doc #> " + path + " IN ('{}'::jsonb, '[]'::jsonb) THEN _emptied.doc #- " + path +
		" ELSE _emptied.doc END FROM (SELECT " + doc + " AS doc) AS _emptied)"
	return dropped, nil
}

// pgMemberPath binds member as the text[] path #>, #- and jsonb_set take.
// No token holds U+0000, which a text element cannot: patch refuses one
// where it parses the path.
func pgMemberPath(member []string, bind func(any) string) string {
	path := pgArray(member)
	memberPath := bind(path) + "::text[]"
	return memberPath
}

// RelationRows reads the owners and the values back as rows of their key
// columns alone (keySetOn.pgRows), each column's values one parameter
// typed as rel.JoinTable's column: a key's Go type does not name its
// column's type (a string key of a uuid column), and no other column of
// the pair table is read, so one the pairs leave out takes its default
// whatever its type. The tenant binds as one parameter typed as its
// column (pgColumnTyped).
func (d PostgresDialect) RelationRows(rel *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	relationRows, err := pgRelationRows(d, rel, owners, values, tenant, bind)
	return relationRows, err
}

func pgRelationRows(d postgresFamily, rel *core.RelationSchema, owners, values []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	read := aliasColumns(d, "")
	ownerSet, err := newKeySet(rel.JoinTable, read, rel.SourceColumns, rel.SourceTypes, owners)
	if err != nil {
		err = fmt.Errorf("owners: %w", err)
		return core.PairRows{}, err
	}
	valueSet, err := newKeySet(rel.JoinTable, read, rel.TargetColumns, rel.TargetTypes, values)
	if err != nil {
		err = fmt.Errorf("values: %w", err)
		return core.PairRows{}, err
	}
	ownerRows, err := ownerSet.pgRows(d, "o", rel.SourceColumns, bind)
	if err != nil {
		err = fmt.Errorf("owners: %w", err)
		return core.PairRows{}, err
	}
	valueRows, err := valueSet.pgRows(d, "v", rel.TargetColumns, bind)
	if err != nil {
		err = fmt.Errorf("values: %w", err)
		return core.PairRows{}, err
	}
	rows := core.PairRows{
		Sources: make([]string, len(rel.SourceColumns)),
		Targets: make([]string, len(rel.TargetColumns)),
		From:    " FROM " + ownerRows + ", " + valueRows,
	}
	for i, c := range rel.SourceColumns {
		rows.Sources[i] = qualified(d, "o", c)
	}
	for i, c := range rel.TargetColumns {
		rows.Targets[i] = qualified(d, "v", c)
	}
	rows.Tenant, err = pgPairTenant(d, rel, tenant, bind)
	if err != nil {
		return core.PairRows{}, err
	}
	return rows, nil
}

// RelationPairRows reads the pairs back as rows of the pair table's source
// and target columns, each column's values one parameter typed as its
// column, as RelationRows reads owners and values.
func (d PostgresDialect) RelationPairRows(rel *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	pairRows, err := pgRelationPairRows(d, rel, pairs, tenant, bind)
	return pairRows, err
}

func pgRelationPairRows(d postgresFamily, rel *core.RelationSchema, pairs []core.Key, tenant *core.PairTenant, bind func(any) string) (core.PairRows, error) {
	columns := slices.Concat(rel.SourceColumns, rel.TargetColumns)
	types := slices.Concat(rel.SourceTypes, rel.TargetTypes)
	read := aliasColumns(d, "")
	set, err := newKeySet(rel.JoinTable, read, columns, types, pairs)
	if err != nil {
		err = fmt.Errorf("pairs: %w", err)
		return core.PairRows{}, err
	}
	names := pairColumnNames(columns)
	pairRows, err := set.pgRows(d, "p", names, bind)
	if err != nil {
		err = fmt.Errorf("pairs: %w", err)
		return core.PairRows{}, err
	}
	rows := core.PairRows{
		Sources: make([]string, len(rel.SourceColumns)),
		Targets: make([]string, len(rel.TargetColumns)),
		From:    " FROM " + pairRows,
	}
	for i := range rel.SourceColumns {
		rows.Sources[i] = qualified(d, "p", names[i])
	}
	for i := range rel.TargetColumns {
		rows.Targets[i] = qualified(d, "p", names[len(rel.SourceColumns)+i])
	}
	rows.Tenant, err = pgPairTenant(d, rel, tenant, bind)
	if err != nil {
		return core.PairRows{}, err
	}
	return rows, nil
}

// pairColumnNames are the names pairs' rows read columns, a pair table's
// source and then its target columns, under: each its own, but the second
// of a column that holds the tenant in both keys, named apart.
func pairColumnNames(columns []string) []string {
	names := make([]string, len(columns))
	for i, c := range columns {
		names[i] = c
		if slices.Contains(columns[:i], c) {
			names[i] = nameApart(c, func(name string) bool {
				held := namedIn(columns, name)
				return held
			})
		}
	}
	return names
}

// pgPairTenant is the tenant every pair is written for, bound as one
// parameter typed as rel's tenant column (pgColumnTyped); empty without
// one.
func pgPairTenant(d postgresFamily, rel *core.RelationSchema, tenant *core.PairTenant, bind func(any) string) (string, error) {
	if tenant == nil {
		return "", nil
	}
	value := tenant.Value
	var err error
	if value != nil {
		value, err = d.param(core.TypeOf(reflect.TypeOf(value)), value)
		if err != nil {
			err = fmt.Errorf("tenant: %w", err)
			return "", err
		}
	}
	typed, err := pgColumnTyped(d, rel.JoinTable, rel.TenantColumn, bind(value), false)
	if err != nil {
		return "", err
	}
	return typed, nil
}
