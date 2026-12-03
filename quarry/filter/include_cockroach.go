package filter

import (
	"slices"
	"strconv"
	"strings"
)

// A correlated ARRAY keeps the limit inside each owner's execution. A
// LATERAL limit decorrelates into an unbounded window, and a union driven
// by scalar array subscripts cannot seek its index in a generic plan.
// Tuples preserve each selected column's SQL type, without JSON encoding.
func cockroachPairs(d CockroachDialect, r *pairRead, expand bool) (string, error) {
	owners, err := pgOwners(d, r)
	if err != nil {
		return "", err
	}
	p := r.pairs
	aliases := p.names
	include := aliases.include + "."
	var body string
	var keys []relatedKey
	if expand {
		body, keys, err = pgExpandPairs(p, r.table, owners.operands)
	} else {
		body, err = p.body(aliases.junction, owners.operands, true)
		keys = p.keys(aliases.junction)
	}
	if err != nil {
		return "", err
	}
	columns, err := p.columnsOf(keys)
	if err != nil {
		return "", err
	}
	names := slices.Clone(p.passed)
	if expand {
		for _, column := range r.columns {
			columns = append(columns, column.Term)
			names = append(names, column.Name)
		}
	}
	limit := r.limit
	if expand {
		limit++
	}
	orders := strings.Join(p.orders, ", ")
	first := "SELECT DISTINCT ON (" + orders + ") " + strings.Join(columns, ", ") + body +
		" ORDER BY " + orders + " LIMIT " + strconv.Itoa(limit)
	firstAlias := aliases.first
	packed := make([]string, len(names))
	for i, name := range names {
		packed[i] = qualified(d, firstAlias, name)
	}
	array := "ARRAY(SELECT ROW(" + strings.Join(packed, ", ") + ") FROM (" + first + ") " + d.QuoteIdent(firstAlias) +
		" ORDER BY " + strings.Join(prefixed(d.QuoteIdent(firstAlias)+".", p.orders), ", ") + ")"
	ownerJoin, err := p.ownerRow(owners.values)
	if err != nil {
		return "", err
	}
	ownerColumns := includeColumns(ownerColumn, len(owners.values))
	ownerProjection := make([]string, len(ownerColumns))
	for i, value := range owners.values {
		ownerProjection[i] = value + " AS " + ownerColumns[i]
	}
	keptAlias := aliases.kept
	listColumn := ComputedColumnPrefix + "rows"
	list := qualified(d, keptAlias, listColumn)
	// Materialize the per-owner array once: both unnest and the truncation
	// test use it, and neither may repeat its related-row read.
	buffer := "WITH " + d.QuoteIdent(keptAlias) + " AS MATERIALIZED (SELECT " + strings.Join(ownerProjection, ", ") +
		", " + array + " AS " + listColumn + " FROM " + owners.from + ownerJoin + ") "
	read := prefixed(d.QuoteIdent(keptAlias)+".", ownerColumns)
	for i, name := range names {
		column := "(" + aliases.each + ".entry).@" + strconv.Itoa(i+1) + " AS " + d.QuoteIdent(name)
		read = append(read, column)
	}
	sizeColumn := ComputedColumnPrefix + "size"
	read = append(read, aliases.each+".position AS "+rankColumn, "cardinality("+list+") AS "+sizeColumn)
	ranked := "SELECT " + strings.Join(read, ", ") + " FROM " + d.QuoteIdent(keptAlias) +
		" CROSS JOIN LATERAL unnest(" + list + ") WITH ORDINALITY AS " + aliases.each + "(entry, position)"
	owners.values = prefixed(include, ownerColumns)
	selected := []string{includeText(d, owners.texts(d)), includeText(d, prefixed(include, p.texts))}
	order := owners.order(d, owners.values)
	if expand {
		more := "(" + include + rankColumn + " = " + strconv.Itoa(r.limit) + " AND " + include + sizeColumn + " > " + strconv.Itoa(r.limit) + ")"
		selected = append(selected, more)
		for _, column := range r.columns {
			selected = append(selected, include+d.QuoteIdent(column.Name))
		}
	} else if r.table != "" {
		order = append(order, include+rankColumn+" > "+strconv.Itoa(r.limit-1))
	}
	if p.field.Relation.TargetTable != "" {
		order = append(order, p.keyOrder(include)...)
	} else {
		order = append(order, prefixed(include, p.orders)...)
	}
	query := buffer + "SELECT " + strings.Join(selected, ", ") + " FROM (" + ranked + ") " + aliases.include
	if expand {
		query += " WHERE " + include + rankColumn + " <= " + strconv.Itoa(r.limit)
	}
	query += " ORDER BY " + strings.Join(order, ", ")
	return query, nil
}
