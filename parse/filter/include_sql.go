package filter

import (
	"fmt"
	"strconv"
	"strings"
)

// Aliases an include's and an expansion's statements read their owners by,
// beside the junction's (junctionAlias): the owners' rows, SQLite's JSON
// array members they are read from, and SQLite's junction rows an include
// reads by its list of each owner's pairs.
const (
	ownersAlias = "owners__"
	keysAlias   = "keys__"
	pairAlias   = "pair__"
)

// includeSQL renders an include as pgInclude does.
func (d PostgresDialect) includeSQL(r *pairRead) (string, error) { return pgInclude(d, r) }

// expandSQL renders an expansion as pgExpand does.
func (d PostgresDialect) expandSQL(r *pairRead) (expandSQL, error) { return pgExpand(d, r) }

// pgOwners are r's owners as rows of the junction's own row type, read
// from one JSON parameter (jsonb_populate_recordset), so each source
// column's value takes its column's type and the key index serves the
// correlation. The rows are not numbered: WITH ORDINALITY's column would
// collide with a junction column of its name, and ordering by the owners'
// values costs less (ownerRows.order).
func pgOwners(d Dialect, r *pairRead) (ownerRows, error) {
	set, err := r.sources()
	if err != nil {
		return ownerRows{}, err
	}
	rel := r.pairs.field.Relation
	records, err := set.records(rel.SourceColumns)
	if err != nil {
		return ownerRows{}, fmt.Errorf("owner keys: %w", err)
	}
	rows := ownerRows{
		from:   "jsonb_populate_recordset(NULL::" + quoteTable(d, rel.JoinTable) + ", " + r.pairs.s.binder(d)(records) + ") AS " + d.QuoteIdent(ownersAlias),
		fields: set.fields,
	}
	for i, c := range rel.SourceColumns {
		value := qualified(d, ownersAlias, c)
		rows.values = append(rows.values, value)
		rows.operands = append(rows.operands, keyOperand(d, keyField(c, value, rel.SourceTypes[i])))
	}
	return rows, nil
}

// pgInclude reads each owner's first pairs as a LATERAL subquery
// (BuildIncludeQuery), stopping at r.limit, distinct on what orders them:
// equal orders are equal keys, and the index serving the order serves the
// distinct without a sort.
func pgInclude(d Dialect, r *pairRead) (string, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	body, err := p.body(p.correlate(junctionAlias, owners.operands))
	if err != nil {
		return "", err
	}
	orders := strings.Join(p.orders, ", ")
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, owners.texts(d)) + ", " + includeText(d, prefixed("include__.", p.targets)))
	b.WriteString(" FROM " + owners.from + " CROSS JOIN LATERAL (SELECT DISTINCT ON (" + orders + ") " + strings.Join(p.columns(junctionAlias), ", ") + body)
	b.WriteString(" ORDER BY " + orders + " LIMIT " + strconv.Itoa(r.limit) + ") include__")
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, owners.values), prefixed("include__.", p.orders)...), ", "))
	return b.String(), nil
}

// pgExpand reads each owner's first pairs as pgInclude does, one past the
// cap, ranks them in the LATERAL subquery, which orders no partition, and
// joins the related rows of those within the cap: the pair past it only
// flags the owner (include_more, on the pair at the cap).
func pgExpand(d Dialect, r *pairRead) (expandSQL, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return expandSQL{}, err
	}
	p := r.pairs
	body, err := p.body(p.correlate(junctionAlias, owners.operands))
	if err != nil {
		return expandSQL{}, err
	}
	orders := strings.Join(p.orders, ", ")
	limit := strconv.Itoa(r.limit)
	var b strings.Builder
	b.WriteString(" FROM " + owners.from + " CROSS JOIN LATERAL (SELECT " + strings.Join(p.passed, ", ") +
		", ROW_NUMBER() OVER w AS include_rank, (ROW_NUMBER() OVER w = " + limit + " AND LEAD(1) OVER w IS NOT NULL) AS include_more")
	b.WriteString(" FROM (SELECT DISTINCT ON (" + orders + ") " + strings.Join(p.columns(junctionAlias), ", ") + body +
		" ORDER BY " + orders + " LIMIT " + strconv.Itoa(r.limit+1) + ") pairs__ WINDOW w AS (ORDER BY " + orders + ")) include__")
	keys := r.tableKeys()
	on := make([]string, len(keys))
	for i, k := range keys {
		on[i] = k.operand + " = include__." + p.targets[i]
	}
	b.WriteString(" JOIN " + d.QuoteIdent(r.table) + " ON " + strings.Join(on, " AND ") + " WHERE include__.include_rank <= " + limit)
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, owners.values), prefixed("include__.", p.orders)...), ", "))
	x := expandSQL{
		pairs: includeText(d, owners.texts(d)) + ", " + includeText(d, prefixed("include__.", p.texts)) + ", include__.include_more",
		from:  b.String(),
	}
	return x, nil
}

// sqliteOwners are r's owners read from one JSON array (json_each, as
// keys__), each value compared through sqliteSetOperand.
func sqliteOwners(d SQLiteDialect, r *pairRead) (ownerRows, error) {
	set, err := r.sources()
	if err != nil {
		return ownerRows{}, err
	}
	arr, err := set.sqliteArray()
	if err != nil {
		return ownerRows{}, fmt.Errorf("owner keys: %w", err)
	}
	rows := ownerRows{
		from:   "json_each(" + r.pairs.s.binder(d)(arr) + ") AS " + d.QuoteIdent(keysAlias),
		values: set.sqliteMembers(qualified(d, keysAlias, "value")),
		fields: set.fields,
	}
	rows.operands = sqliteOwnerOperands(d, rows)
	return rows, nil
}

func sqliteOwnerOperands(d SQLiteDialect, o ownerRows) []string {
	out := make([]string, len(o.values))
	for i, v := range o.values {
		out[i] = sqliteSetOperand(d, o.fields[i], v)
	}
	return out
}

// sqliteFirstPairs is the list of one owner's distinct related keys, the
// owner's operands owners, in key order, as an IN list holds them
// (relatedKey.listed), limited to limit. SQLite has no LATERAL: a
// correlated list is how a statement reads each owner's first pairs, and
// the index serving the order stops the read at the limit.
func sqliteFirstPairs(p ownerPairs, owners []string, limit string) (string, error) {
	body, err := p.body(p.correlate(junctionAlias, owners))
	if err != nil {
		return "", err
	}
	keys := p.keys(junctionAlias)
	listed, orders := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		listed[i], orders[i] = k.listed(), k.order
	}
	return "SELECT DISTINCT " + strings.Join(listed, ", ") + body + " ORDER BY " + strings.Join(orders, ", ") + " " + limit, nil
}

// inList is keys, as their list holds them (relatedKey.listed), in list:
// one key column's own IN, several columns' row value IN.
func inList(keys []relatedKey, list string) string {
	exprs := make([]string, len(keys))
	for i, k := range keys {
		exprs[i] = k.listed()
	}
	lhs := exprs[0]
	if len(exprs) > 1 {
		lhs = "(" + strings.Join(exprs, ", ") + ")"
	}
	return lhs + " IN (" + list + ")"
}

// includeSQL reads, for each owner, the junction's rows of its first
// r.limit distinct pairs (sqliteFirstPairs), each by its source and
// related key, distinct again since a pair may have several rows, and
// orders them by owner and then key (BuildIncludeQuery).
func (d SQLiteDialect) includeSQL(r *pairRead) (string, error) {
	owners, err := sqliteOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	first, err := sqliteFirstPairs(p, owners.operands, "LIMIT "+strconv.Itoa(r.limit))
	if err != nil {
		return "", err
	}
	ownerColumns := includeColumns("owner_pk", len(owners.values))
	selected := make([]string, 0, len(ownerColumns)+len(p.passed))
	for i, text := range owners.texts(d) {
		selected = append(selected, text+" AS "+ownerColumns[i])
	}
	selected = append(selected, p.columns(pairAlias)...)
	rel := p.field.Relation
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, prefixed("include__.", ownerColumns)) + ", " + includeText(d, prefixed("include__.", p.targets)))
	b.WriteString(" FROM (SELECT DISTINCT " + strings.Join(selected, ", ") + " FROM " + owners.from)
	b.WriteString(" JOIN " + d.QuoteIdent(rel.JoinTable) + " " + pairAlias + " ON " + p.correlate(pairAlias, owners.operands))
	b.WriteString(" WHERE " + inList(p.keys(pairAlias), first) + ") include__")
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, prefixed("include__.", ownerColumns)), prefixed("include__.", p.orders)...), ", "))
	return b.String(), nil
}

// expandSQL reads, for each owner, the related rows its first r.limit
// distinct pairs name (sqliteFirstPairs), by their key: a list of keys
// per owner yields no duplicate row and no row past the cap. Whether the
// owner has more is a second list of its pairs alone, one past the cap,
// read once per owner in a materialized CTE.
func (d SQLiteDialect) expandSQL(r *pairRead) (expandSQL, error) {
	owners, err := sqliteOwners(d, r)
	if err != nil {
		return expandSQL{}, err
	}
	p := r.pairs
	limit := strconv.Itoa(r.limit)
	more, err := sqliteFirstPairs(p, owners.operands, "LIMIT 1 OFFSET "+limit)
	if err != nil {
		return expandSQL{}, err
	}
	columns := includeColumns("owner_v", len(owners.values))
	defined := make([]string, len(columns))
	for i, v := range owners.values {
		defined[i] = v + " AS " + columns[i]
	}
	with := "WITH " + ownersAlias + " AS MATERIALIZED (SELECT " + strings.Join(defined, ", ") +
		", EXISTS (SELECT 1 FROM (" + more + ")) AS include_more FROM " + owners.from + ") "

	outer := ownerRows{values: prefixed(ownersAlias+".", columns), fields: owners.fields}
	outer.operands = sqliteOwnerOperands(d, outer)
	first, err := sqliteFirstPairs(p, outer.operands, "LIMIT "+limit)
	if err != nil {
		return expandSQL{}, err
	}
	keys := r.tableKeys()
	texts, orders := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		texts[i], orders[i] = k.value, k.order
	}
	x := expandSQL{
		with:  with,
		pairs: includeText(d, outer.texts(d)) + ", " + includeText(d, texts) + ", " + ownersAlias + ".include_more",
		from: " FROM " + ownersAlias + " JOIN " + d.QuoteIdent(r.table) + " ON " + inList(keys, first) +
			" ORDER BY " + strings.Join(append(outer.order(d, outer.values), orders...), ", "),
	}
	return x, nil
}
