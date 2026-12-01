package filter

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// Aliases an include's and an expansion's statements read their owners by,
// beside the junction's (junctionAlias): the owners' rows, SQLite's JSON
// array members they are read from, SQLite's junction rows an include
// reads by its list of each owner's pairs, SQLite's rows of each owner's
// listed pairs and the JSON array members they are read from
// (sqliteListed), and PostgreSQL's first pairs of one owner an expansion
// ranks.
const (
	ownersAlias = "owners__"
	keysAlias   = "keys__"
	pairAlias   = "pair__"
	listedAlias = "listed__"
	eachAlias   = "each__"
	pairsAlias  = "pairs__"
)

// The columns an include's and an expansion's statements compute, each
// under ComputedColumnPrefix: the related key, a column per key column
// (includeColumns), the owner's key, an expansion's rank of each pair
// within its owner and whether the owner has pairs past the cap, the
// junction's related key columns as PostgreSQL's expansion through a target
// table reads them (ownerPairs.targetBody), and a column per key column of
// an owner's listed pair as SQLite reads the rows it names (sqliteListed).
const (
	targetColumn = ComputedColumnPrefix + "target"
	ownerColumn  = ComputedColumnPrefix + "owner"
	rankColumn   = ComputedColumnPrefix + "rank"
	moreColumn   = ComputedColumnPrefix + "more"
	pairColumn   = ComputedColumnPrefix + "pair"
	listedColumn = ComputedColumnPrefix + "listed"
)

// pairSpelling is how a dialect's reads of a relation with a target table
// take a junction that spells a target row's key otherwise than the row
// does, as a key compared case-insensitively lets one ("ABC" for the row
// "abc", which quarry's own writes never store, patch.RenderRelationOp
// writing the row's key). Either way each pair is named by its row's key.
type pairSpelling int

const (
	// spellingsNamed names each pair by the key of the target row it joins,
	// read through the pairs' join of their rows, and counts the pairs by
	// the junction's spelling. The DISTINCT over the pairs' order merges
	// the spellings the junction column's own comparison merges, as
	// citext's does; two spellings it keeps apart, as a text column's or a
	// nondeterministic collation's byte-for-byte order does, name one row
	// twice, which the scans name once (IncludeQuery.Scan,
	// ExpandPairs.Scan), the cap counting both: such an owner's rows may
	// fall short of the cap while it is reported truncated. PostgreSQL's: a
	// check of each pair against the owner's others before the cap is a
	// lookup per pair, which its planner costs on every pair and answers
	// with a read of all of an owner's pairs.
	spellingsNamed pairSpelling = iota
	// spellingsFirst holds each target row an owner pairs to one spelling
	// before the cap counts it (ownerPairs.firstSpelling), and the pairs
	// keep the junction's spelling, by which the statement reads the rows
	// that name them (sqliteKeyedRows). SQLite's: its BINARY DISTINCT keeps
	// every spelling apart, and its planner keeps the check to the pairs
	// that misspell their rows.
	spellingsFirst
)

// includeSQL renders an include as pgInclude does.
func (d PostgresDialect) includeSQL(r *pairRead) (string, error) {
	includeSQL, err := pgInclude(d, r)
	return includeSQL, err
}

// expandSQL renders an expansion as pgExpand does.
func (d PostgresDialect) expandSQL(r *pairRead) (string, error) {
	expandSQL, err := pgExpand(d, r)
	return expandSQL, err
}

// pairSpelling is spellingsNamed.
func (PostgresDialect) pairSpelling() pairSpelling {
	spelling := pgPairSpelling()
	return spelling
}

func pgPairSpelling() pairSpelling { return spellingsNamed }

// pairSpelling is spellingsFirst.
func (SQLiteDialect) pairSpelling() pairSpelling { return spellingsFirst }

// pgOwners are r's owners, a row each holding the owner's key alone (a
// column per source column, includeColumns), bound as one parameter per
// column (keySetOn.pgRows): each value takes its column's type, so the
// key index serves the correlation, and no other column of the junction
// reaches the statement. The rows are not numbered: ordering by the
// owners' values costs less (ownerRows.order).
func pgOwners(d Dialect, r *pairRead) (ownerRows, error) {
	owners, err := pgOwnersAlias(d, r, ownersAlias)
	return owners, err
}

func pgOwnersAlias(d Dialect, r *pairRead, alias string) (ownerRows, error) {
	set, err := r.sources()
	if err != nil {
		return ownerRows{}, err
	}
	rel := r.pairs.field.Relation
	columns := includeColumns(ownerColumn, len(rel.SourceColumns))
	from, err := set.pgRows(d, alias, columns, r.pairs.s.binder(d))
	if err != nil {
		err = fmt.Errorf("owner keys: %w", err)
		return ownerRows{}, err
	}
	rows := ownerRows{from: from, fields: set.fields, types: rel.SourceTypes}
	for i, c := range columns {
		value := qualified(d, alias, c)
		rows.values = append(rows.values, value)
		rows.operands = append(rows.operands, keyOperand(d, keyField(c, value, rel.SourceTypes[i])))
	}
	return rows, nil
}

// pgInclude reads each owner's first pairs as a LATERAL subquery
// (BuildIncludeQuery), stopping at r.limit, distinct on what orders them:
// equal orders are equal keys, and the index serving the order serves the
// distinct without a sort. A relation with a target table names each pair
// by its row's key (spellingsNamed) and ranks an owner's pairs in their
// order: the pairs within the cap come in their rows' keys' order, which
// is the pairs' own wherever a pair spells its row's key byte for byte,
// and the pair past the cap after them, where Scan cuts it.
func pgInclude(d Dialect, r *pairRead) (string, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	body, err := p.body(junctionAlias, owners.operands, false)
	if err != nil {
		return "", err
	}
	orders := strings.Join(p.orders, ", ")
	columns, err := p.columns(junctionAlias)
	if err != nil {
		return "", err
	}
	first := "SELECT DISTINCT ON (" + orders + ") " + strings.Join(columns, ", ") + body +
		" ORDER BY " + orders + " LIMIT " + strconv.Itoa(r.limit)
	order := append(owners.order(d, owners.values), prefixed("include__.", p.orders)...)
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, owners.texts(d)) + ", " + includeText(d, prefixed("include__.", p.targets)))
	if r.table == "" {
		b.WriteString(" FROM " + owners.from + " CROSS JOIN LATERAL (" + first + ") include__")
	} else {
		b.WriteString(" FROM " + owners.from + " CROSS JOIN LATERAL (SELECT " + pairsAlias + ".*, ROW_NUMBER() OVER (ORDER BY " + orders + ") AS " + rankColumn +
			" FROM (" + first + ") " + pairsAlias + ") include__")
		order = append(owners.order(d, owners.values), "include__."+rankColumn+" > "+strconv.Itoa(r.limit-1))
		order = append(order, p.keyOrder("include__.")...)
	}
	b.WriteString(" ORDER BY " + strings.Join(order, ", "))
	include := b.String()
	return include, nil
}

// pgExpand reads each owner's first pairs as pgInclude does, one past the
// cap, and ranks them in the LATERAL subquery, which orders no partition:
// the pair past the cap only flags the owner (moreColumn, on the pair at
// the cap). The subquery reads the expansion's columns with the pairs,
// over the related rows under their table's own name, so each row is read
// once: a has-many's pairs are its related rows (body), and any other
// relation's pairs join the target rows they name, which the scope already
// reads (targetBody). Joining the rows back by key after the cap would
// read each a second time, through the key's index. The owner's row a row
// tenant reads joins the owners. The rows come in their keys' order: a
// has-many's pairs' own, any other relation's the target rows' keys', as
// pgInclude's.
func pgExpand(d Dialect, r *pairRead) (string, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	body, keys, err := pgExpandPairs(p, r.table, owners.operands)
	if err != nil {
		return "", err
	}
	read, err := p.columnsOf(keys)
	if err != nil {
		return "", err
	}
	projected := make([]string, len(r.columns))
	for i, c := range r.columns {
		read = append(read, c.Term)
		projected[i] = "include__." + d.QuoteIdent(c.Name)
	}
	ownerRow, err := p.ownerRow(owners.values)
	if err != nil {
		return "", err
	}
	orders := strings.Join(p.orders, ", ")
	limit := strconv.Itoa(r.limit)
	var b strings.Builder
	b.WriteString("SELECT " + includeText(d, owners.texts(d)) + ", " + includeText(d, prefixed("include__.", p.texts)) + ", include__." + moreColumn + ", " + strings.Join(projected, ", "))
	b.WriteString(" FROM " + owners.from + ownerRow)
	b.WriteString(" CROSS JOIN LATERAL (SELECT " + pairsAlias + ".*, " + pgRanked(limit))
	b.WriteString(" FROM (SELECT DISTINCT ON (" + orders + ") " + strings.Join(read, ", ") + body +
		" ORDER BY " + orders + " LIMIT " + strconv.Itoa(r.limit+1) + ") " + pairsAlias + " WINDOW w AS (ORDER BY " + orders + ")) include__")
	b.WriteString(" WHERE include__." + rankColumn + " <= " + limit)
	// A has-many's pairs are its rows, in their keys' order; any other
	// relation's come in the junction's.
	order := prefixed("include__.", p.orders)
	if p.field.Relation.TargetTable != "" {
		order = p.keyOrder("include__.")
	}
	b.WriteString(" ORDER BY " + strings.Join(append(owners.order(d, owners.values), order...), ", "))
	expand := b.String()
	return expand, nil
}

// pgExpandPairs is the FROM and WHERE of one owner's pairs as pgExpand
// reads them with their rows' columns, table being the related rows', and
// the pairs' related key columns there: a has-many's over its table
// (body), any other relation's over its junction and the target rows it
// joins (targetBody).
func pgExpandPairs(p ownerPairs, table string, owners []string) (string, []relatedKey, error) {
	if p.field.Relation.TargetTable != "" {
		targetBody, body, err := p.targetBody(table, owners)
		return targetBody, body, err
	}
	body, err := p.body(table, owners, true)
	if err != nil {
		return "", nil, err
	}
	keys := p.keys(table)
	return body, keys, nil
}

// pgRanked are the computed columns of an expansion's pairs, window w
// ordering an owner's first pairs: each pair's rank, and on the pair at
// the cap whether a pair follows it, which the read one past the cap
// tells.
func pgRanked(limit string) string {
	ranked := "ROW_NUMBER() OVER w AS " + rankColumn + ", (ROW_NUMBER() OVER w = " + limit + " AND LEAD(1) OVER w IS NOT NULL) AS " + moreColumn
	return ranked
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
		err = fmt.Errorf("owner keys: %w", err)
		return ownerRows{}, err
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
// (relatedKey.listed) under the pairs' target aliases, limited to limit:
// for a relation with a target table, the junction's spelling of each
// target row, one per row (ownerPairs.firstSpelling), by which a statement
// reads the rows (sqliteKeyedRows). SQLite has no LATERAL: a correlated
// list is how a statement reads each owner's first pairs, and the index
// serving the order stops the read at the limit.
func sqliteFirstPairs(p ownerPairs, owners []string, limit string) (string, error) {
	body, err := p.body(junctionAlias, owners, false)
	if err != nil {
		return "", err
	}
	keys := p.keys(junctionAlias)
	listed, orders := make([]string, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		listed[i], orders[i] = k.listed()+" AS "+p.targets[i], k.order
	}
	firstPairs := "SELECT DISTINCT " + strings.Join(listed, ", ") + body + " ORDER BY " + strings.Join(orders, ", ") + " " + limit
	return firstPairs, nil
}

// sqliteListed continues a FROM whose rows the list first correlates to
// (sqliteFirstPairs, one owner's): it reads the list's pairs as rows under
// eachAlias, and members are each key column of a listed pair as those
// rows read it (sqliteArrayMembers). SQLite has no LATERAL; json_each over
// the list gathered into one JSON array is how a statement reads a
// correlated list row by row. CROSS JOIN, whose order SQLite keeps, runs
// the list once for each row to its left, before any table joined after
// it, which each listed pair then searches by key. A correlated IN list in
// its place would leave the order to the planner, which scans a table of a
// page or two and runs the list again for each row it scans, 2,000 lists
// for an include of 25 owners over 80 target rows. JSON holds a listed
// integer, real (to its 17 digits) and text as they were; it cannot hold a
// decimal's, the BLOB DecimalOrder makes of it, so a decimal travels as its
// hex and reads back through unhex.
func sqliteListed(p ownerPairs, first string) (string, []string) {
	types := p.field.Relation.TargetTypes
	elements := make([]string, len(p.targets))
	for i, target := range p.targets {
		elements[i] = target
		if types[i].Type == core.FieldTypeDecimal {
			elements[i] = "hex(" + target + ")"
		}
	}
	element := elements[0]
	if len(elements) > 1 {
		element = "json_array(" + strings.Join(elements, ", ") + ")"
	}
	each := " CROSS JOIN json_each((SELECT json_group_array(" + element + ") FROM (" + first + "))) AS " + eachAlias
	members := sqliteArrayMembers(eachAlias+".value", len(p.targets))
	for i, member := range members {
		if types[i].Type == core.FieldTypeDecimal {
			members[i] = "unhex(" + member + ")"
		}
	}
	return each, members
}

// sqliteKeyedRows is the read of r's related rows of r.table by key, each
// owner's first limit pairs naming them (sqliteFirstPairs): with is the
// materialized CTE of the owners, read once each, with whether each has a
// pair past the limit (moreColumn, a list of its pairs alone, one past the
// limit), and owners the owners as a statement reads them from it; from is
// the FROM of each owner's listed pairs (sqliteListed), one row each under
// listedAlias, joined to the row each names, and listed the owners as its
// rows read them; keys are r.table's key columns. A list of keys per owner
// yields no duplicate row and no row past the limit. The listed pairs are
// a subquery of their own so that the statement's bare names are the
// related rows' columns and the computed ones alone: json_each's (id, key,
// value, type, …) would make an expansion term's bare id ambiguous. Each
// key column compares with its member as the include's join compares them,
// by the column's own collation and affinity, a member having neither
// (sqliteMember); the key's index then serves the lookup.
type sqliteKeyedRows struct {
	with, from     string
	owners, listed ownerRows
	keys           []relatedKey
}

func newSQLiteKeyedRows(d SQLiteDialect, r *pairRead, limit int) (sqliteKeyedRows, error) {
	owners, err := sqliteOwners(d, r)
	if err != nil {
		return sqliteKeyedRows{}, err
	}
	p := r.pairs
	more, err := sqliteFirstPairs(p, owners.operands, "LIMIT 1 OFFSET "+strconv.Itoa(limit))
	if err != nil {
		return sqliteKeyedRows{}, err
	}
	columns := includeColumns(ownerColumn, len(owners.values))
	defined := make([]string, len(columns))
	for i, v := range owners.values {
		defined[i] = v + " AS " + columns[i]
	}
	materialized := ownerRows{values: prefixed(ownersAlias+".", columns), fields: owners.fields, types: owners.types}
	materialized.operands = sqliteOwnerOperands(d, materialized)
	first, err := sqliteFirstPairs(p, materialized.operands, "LIMIT "+strconv.Itoa(limit))
	if err != nil {
		return sqliteKeyedRows{}, err
	}
	each, members := sqliteListed(p, first)
	listedColumns := includeColumns(listedColumn, len(members))
	passed := make([]string, 0, len(columns)+1+len(members))
	for i, v := range materialized.values {
		passed = append(passed, v+" AS "+columns[i])
	}
	passed = append(passed, ownersAlias+"."+moreColumn+" AS "+moreColumn)
	for i, m := range members {
		passed = append(passed, m+" AS "+listedColumns[i])
	}
	keys := r.tableKeys()
	named := make([]string, len(keys))
	for i, k := range keys {
		named[i] = k.operand + " = " + listedAlias + "." + listedColumns[i]
	}
	listed := ownerRows{values: prefixed(listedAlias+".", columns), fields: owners.fields, types: owners.types}
	rows := sqliteKeyedRows{
		with: "WITH " + ownersAlias + " AS MATERIALIZED (SELECT " + strings.Join(defined, ", ") +
			", EXISTS (SELECT 1 FROM (" + more + ")) AS " + moreColumn + " FROM " + owners.from + ") ",
		from: " FROM (SELECT " + strings.Join(passed, ", ") + " FROM " + ownersAlias + each + ") " + listedAlias +
			" CROSS JOIN " + d.QuoteIdent(r.table) + " ON " + strings.Join(named, " AND "),
		owners: materialized,
		listed: listed,
		keys:   keys,
	}
	return rows, nil
}

// inList is exprs, a key's columns, in list: one column's own IN, several
// columns' row value IN.
func inList(exprs []string, list string) string {
	lhs := exprs[0]
	if len(exprs) > 1 {
		lhs = "(" + strings.Join(exprs, ", ") + ")"
	}
	s := lhs + " IN (" + list + ")"
	return s
}

// includeSQL reads, for each owner, the junction's rows of its first
// r.limit distinct pairs (sqliteFirstPairs), each by its source and
// related key, distinct again since a pair may have several rows, and
// orders them by owner and then key (BuildIncludeQuery). A relation with a
// target table reads the rows its pairs name instead (sqliteTargetInclude).
func (d SQLiteDialect) includeSQL(r *pairRead) (string, error) {
	if r.table != "" {
		includeSQL, err := sqliteTargetInclude(d, r)
		return includeSQL, err
	}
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
	columns, err := p.columns(pairAlias)
	if err != nil {
		return "", err
	}
	selected = append(selected, columns...)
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
	includeSQL := b.String()
	return includeSQL, nil
}

// sqliteTargetInclude reads an include of a relation with a target table
// as expandSQL reads its rows, with no columns of them: each owner's rows
// of its first pairs to the cap, named by their keys and in their keys'
// order, and for an owner with a pair past the cap a last row of no key,
// read from the owners' rows, which IncludeQuery.Scan reads as the cut
// list's.
func sqliteTargetInclude(d SQLiteDialect, r *pairRead) (string, error) {
	rows, err := newSQLiteKeyedRows(d, r, r.limit-1)
	if err != nil {
		return "", err
	}
	p := r.pairs
	ownerColumns := includeColumns(ownerColumn, len(rows.owners.values))
	kept := make([]string, 0, len(ownerColumns)+2*len(rows.keys)+1)
	past := make([]string, 0, cap(kept))
	for i, text := range rows.listed.texts(d) {
		kept = append(kept, text+" AS "+ownerColumns[i])
	}
	for i, text := range rows.owners.texts(d) {
		past = append(past, text+" AS "+ownerColumns[i])
	}
	for i, k := range rows.keys {
		kept, past = append(kept, k.value+" AS "+p.targets[i]), append(past, "NULL AS "+p.targets[i])
		if p.orders[i] != p.targets[i] {
			kept, past = append(kept, k.order+" AS "+p.orders[i]), append(past, "NULL AS "+p.orders[i])
		}
	}
	kept, past = append(kept, "0 AS "+rankColumn), append(past, "1 AS "+rankColumn)
	order := append(rows.owners.order(d, prefixed("include__.", ownerColumns)), "include__."+rankColumn)
	var b strings.Builder
	b.WriteString(rows.with + "SELECT " + includeText(d, prefixed("include__.", ownerColumns)) + ", " + includeText(d, prefixed("include__.", p.targets)))
	b.WriteString(" FROM (SELECT " + strings.Join(kept, ", ") + rows.from)
	b.WriteString(" UNION ALL SELECT " + strings.Join(past, ", ") + " FROM " + ownersAlias + " WHERE " + ownersAlias + "." + moreColumn + ") include__")
	b.WriteString(" ORDER BY " + strings.Join(append(order, prefixed("include__.", p.orders)...), ", "))
	targetInclude := b.String()
	return targetInclude, nil
}

// expandSQL reads, for each owner, the related rows its first r.limit
// distinct pairs name, by their key, and whether the owner has more
// (sqliteKeyedRows), in key order. The computed columns stay on the
// listed pairs' rows, never beside the related rows: SQLite resolves a
// name two columns of a subquery share to the first of them, without an
// error, so a table column of a computed column's name would be read in
// its place.
func (d SQLiteDialect) expandSQL(r *pairRead) (string, error) {
	rows, err := newSQLiteKeyedRows(d, r, r.limit)
	if err != nil {
		return "", err
	}
	texts, orders := make([]string, len(rows.keys)), make([]string, len(rows.keys))
	for i, k := range rows.keys {
		texts[i], orders[i] = k.value, k.order
	}
	terms := make([]string, len(r.columns))
	for i, c := range r.columns {
		terms[i] = c.Term
	}
	var b strings.Builder
	b.WriteString(rows.with + "SELECT " + includeText(d, rows.listed.texts(d)) + ", " + includeText(d, texts) + ", " + listedAlias + "." + moreColumn + ", " + strings.Join(terms, ", "))
	b.WriteString(rows.from)
	b.WriteString(" ORDER BY " + strings.Join(append(rows.listed.order(d, rows.listed.values), orders...), ", "))
	expandSQL := b.String()
	return expandSQL, nil
}
