package filter

import (
	"fmt"
	"strconv"
	"strings"
)

// Aliases an include's and an expansion's statements read their owners by,
// beside the junction's (junctionAlias): the owners' rows, SQLite's JSON
// array members they are read from, SQLite's junction rows an include
// reads by its list of each owner's pairs, and PostgreSQL's first pairs of
// one owner an expansion ranks.
const (
	ownersAlias = "owners__"
	keysAlias   = "keys__"
	pairAlias   = "pair__"
	pairsAlias  = "pairs__"
)

// The columns an include's and an expansion's statements compute, each
// under ComputedColumnPrefix: the related key, a column per key column
// (includeColumns), the owner's key, and an expansion's rank of each pair
// within its owner and whether the owner has pairs past the cap.
const (
	targetColumn = ComputedColumnPrefix + "target"
	ownerColumn  = ComputedColumnPrefix + "owner"
	rankColumn   = ComputedColumnPrefix + "rank"
	moreColumn   = ComputedColumnPrefix + "more"
)

// includeSQL renders an include as pgInclude does.
func (d PostgresDialect) includeSQL(r *pairRead) (string, error) { return pgInclude(d, r) }

// expandSQL renders an expansion as pgExpand does.
func (d PostgresDialect) expandSQL(r *pairRead) (string, error) { return pgExpand(d, r) }

// pgOwners are r's owners, a row each holding the owner's key alone (a
// column per source column, includeColumns), bound as one parameter per
// column (keySetOn.pgRows): each value takes its column's type, so the
// key index serves the correlation, and no other column of the junction
// reaches the statement. The rows are not numbered: ordering by the
// owners' values costs less (ownerRows.order).
func pgOwners(d Dialect, r *pairRead) (ownerRows, error) {
	set, err := r.sources()
	if err != nil {
		return ownerRows{}, err
	}
	rel := r.pairs.field.Relation
	columns := includeColumns(ownerColumn, len(rel.SourceColumns))
	from, err := set.pgRows(d, ownersAlias, columns, r.pairs.s.binder(d))
	if err != nil {
		return ownerRows{}, fmt.Errorf("owner keys: %w", err)
	}
	rows := ownerRows{from: from, fields: set.fields, types: rel.SourceTypes}
	for i, c := range columns {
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
	body, err := p.body(junctionAlias, p.correlate(junctionAlias, owners.operands), false)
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
// cap, and ranks them in the LATERAL subquery, which orders no partition:
// the pair past the cap only flags the owner (moreColumn, on the pair at
// the cap). A has-many's pairs are its related rows, so the subquery reads
// the expansion's columns with them, from the table alone under its own
// name, and the owner's row a row tenant reads joins the owners instead;
// joining the rows back by key would read each a second time, through the
// key's index. Any other relation joins the related rows of the pairs
// within the cap and reads the columns over them.
func pgExpand(d Dialect, r *pairRead) (string, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	rows := p.field.Relation.TargetTable == ""
	alias, passed := junctionAlias, strings.Join(p.passed, ", ")
	if rows {
		alias, passed = r.table, pairsAlias+".*"
	}
	body, err := p.body(alias, p.correlate(alias, owners.operands), rows)
	if err != nil {
		return "", err
	}
	read, projected := p.columns(alias), make([]string, len(r.columns))
	for i, c := range r.columns {
		projected[i] = c.Term
		if rows {
			read = append(read, c.Term)
			projected[i] = "include__." + d.QuoteIdent(c.Name)
		}
	}
	orders := strings.Join(p.orders, ", ")
	limit := strconv.Itoa(r.limit)
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, owners.texts(d)) + ", " + includeText(d, prefixed("include__.", p.texts)) + ", include__." + moreColumn + ", " + strings.Join(projected, ", "))
	b.WriteString(" FROM " + owners.from)
	if rows {
		b.WriteString(p.ownerRow(owners.operands))
	}
	b.WriteString(" CROSS JOIN LATERAL (SELECT " + passed + ", " + pgRanked(limit))
	b.WriteString(" FROM (SELECT DISTINCT ON (" + orders + ") " + strings.Join(read, ", ") + body +
		" ORDER BY " + orders + " LIMIT " + strconv.Itoa(r.limit+1) + ") " + pairsAlias + " WINDOW w AS (ORDER BY " + orders + ")) include__")
	if !rows {
		keys := r.tableKeys()
		on := make([]string, len(keys))
		for i, k := range keys {
			on[i] = k.operand + " = include__." + p.targets[i]
		}
		b.WriteString(" JOIN " + d.QuoteIdent(r.table) + " ON " + strings.Join(on, " AND "))
	}
	b.WriteString(" WHERE include__." + rankColumn + " <= " + limit)
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, owners.values), prefixed("include__.", p.orders)...), ", "))
	return b.String(), nil
}

// pgRanked are the computed columns of an expansion's pairs, window w
// ordering an owner's first pairs: each pair's rank, and on the pair at
// the cap whether a pair follows it, which the read one past the cap
// tells.
func pgRanked(limit string) string {
	return "ROW_NUMBER() OVER w AS " + rankColumn + ", (ROW_NUMBER() OVER w = " + limit + " AND LEAD(1) OVER w IS NOT NULL) AS " + moreColumn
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
		types:  r.pairs.field.Relation.SourceTypes,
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
// (relatedKey.listed) under the pairs' target aliases, limited to limit.
// SQLite has no LATERAL: a correlated list is how a statement reads each
// owner's first pairs, and the index serving the order stops the read at
// the limit.
func sqliteFirstPairs(p ownerPairs, owners []string, limit string) (string, error) {
	body, err := p.body(junctionAlias, p.correlate(junctionAlias, owners), false)
	if err != nil {
		return "", err
	}
	keys := p.keys(junctionAlias)
	listed, orders := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		listed[i], orders[i] = k.listed()+" AS "+p.targets[i], k.order
	}
	return "SELECT DISTINCT " + strings.Join(listed, ", ") + body + " ORDER BY " + strings.Join(orders, ", ") + " " + limit, nil
}

// inList is exprs, a key's columns, in list: one column's own IN, several
// columns' row value IN.
func inList(exprs []string, list string) string {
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
	ownerColumns := includeColumns(ownerColumn, len(owners.values))
	selected := make([]string, 0, len(ownerColumns)+len(p.passed))
	for i, text := range owners.texts(d) {
		selected = append(selected, text+" AS "+ownerColumns[i])
	}
	selected = append(selected, p.columns(pairAlias)...)
	keys := p.keys(pairAlias)
	listed := make([]string, len(keys))
	for i, k := range keys {
		listed[i] = k.listed()
	}
	rel := p.field.Relation
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, prefixed("include__.", ownerColumns)) + ", " + includeText(d, prefixed("include__.", p.targets)))
	b.WriteString(" FROM (SELECT DISTINCT " + strings.Join(selected, ", ") + " FROM " + owners.from)
	b.WriteString(" JOIN " + d.QuoteIdent(rel.JoinTable) + " " + pairAlias + " ON " + p.correlate(pairAlias, owners.operands))
	b.WriteString(" WHERE " + inList(listed, first) + ") include__")
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, prefixed("include__.", ownerColumns)), prefixed("include__.", p.orders)...), ", "))
	return b.String(), nil
}

// expandSQL reads, for each owner, the related rows its first r.limit
// distinct pairs name (sqliteFirstPairs), by their key: a list of keys
// per owner yields no duplicate row and no row past the cap. The table's
// key columns compare with the list as the include's join compares them,
// by the columns' own collation, which the list's values read back
// through its subquery's columns leave in force where the list's own
// COLLATE BINARY would override it; the key's index then serves the
// lookup. Whether the owner has more is a second list of its pairs alone,
// one past the cap, read once per owner in a materialized CTE. The
// computed columns stay on the owners' rows, never beside the related
// rows: SQLite resolves a name two columns of a subquery share to the
// first of them, without an error, so a table column of a computed
// column's name would be read in its place.
func (d SQLiteDialect) expandSQL(r *pairRead) (string, error) {
	owners, err := sqliteOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	limit := strconv.Itoa(r.limit)
	more, err := sqliteFirstPairs(p, owners.operands, "LIMIT 1 OFFSET "+limit)
	if err != nil {
		return "", err
	}
	columns := includeColumns(ownerColumn, len(owners.values))
	defined := make([]string, len(columns))
	for i, v := range owners.values {
		defined[i] = v + " AS " + columns[i]
	}
	outer := ownerRows{values: prefixed(ownersAlias+".", columns), fields: owners.fields, types: owners.types}
	outer.operands = sqliteOwnerOperands(d, outer)
	first, err := sqliteFirstPairs(p, outer.operands, "LIMIT "+limit)
	if err != nil {
		return "", err
	}
	keys := r.tableKeys()
	texts, orders, operands := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		texts[i], orders[i], operands[i] = k.value, k.order, k.operand
	}
	terms := make([]string, len(r.columns))
	for i, c := range r.columns {
		terms[i] = c.Term
	}
	var b strings.Builder
	b.WriteString("WITH " + ownersAlias + " AS MATERIALIZED (SELECT " + strings.Join(defined, ", ") +
		", EXISTS (SELECT 1 FROM (" + more + ")) AS " + moreColumn + " FROM " + owners.from + ") ")
	b.WriteString("SELECT " + includeText(d, outer.texts(d)) + ", " + includeText(d, texts) + ", " + ownersAlias + "." + moreColumn + ", " + strings.Join(terms, ", "))
	b.WriteString(" FROM " + ownersAlias + " JOIN " + d.QuoteIdent(r.table) + " ON " + inList(operands, "SELECT "+strings.Join(p.targets, ", ")+" FROM ("+first+")"))
	b.WriteString(" ORDER BY " + strings.Join(append(outer.order(d, outer.values), orders...), ", "))
	return b.String(), nil
}
