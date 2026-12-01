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
	inputAlias := cockroachPairAlias(d, "quarry__owners")
	owners, err := pgOwnersAlias(d, r, inputAlias)
	if err != nil {
		return "", err
	}
	p := r.pairs
	var body string
	var keys []relatedKey
	if expand {
		body, keys, err = pgExpandPairs(p, r.table, owners.operands)
	} else {
		body, err = p.body(junctionAlias, owners.operands, true)
		keys = p.keys(junctionAlias)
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
	firstAlias := cockroachPairAlias(d, "quarry__first")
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
	keptAlias := cockroachPairAlias(d, "quarry__kept")
	listColumn := ComputedColumnPrefix + "rows"
	list := qualified(d, keptAlias, listColumn)
	// Materialize the per-owner array once: both unnest and the truncation
	// test use it, and neither may repeat its related-row read.
	buffer := "WITH " + d.QuoteIdent(keptAlias) + " AS MATERIALIZED (SELECT " + strings.Join(ownerProjection, ", ") +
		", " + array + " AS " + listColumn + " FROM " + owners.from + ownerJoin + ") "
	read := prefixed(d.QuoteIdent(keptAlias)+".", ownerColumns)
	for i, name := range names {
		column := "(each__.entry).@" + strconv.Itoa(i+1) + " AS " + d.QuoteIdent(name)
		read = append(read, column)
	}
	sizeColumn := ComputedColumnPrefix + "size"
	read = append(read, "each__.position AS "+rankColumn, "cardinality("+list+") AS "+sizeColumn)
	ranked := "SELECT " + strings.Join(read, ", ") + " FROM " + d.QuoteIdent(keptAlias) +
		" CROSS JOIN LATERAL unnest(" + list + ") WITH ORDINALITY AS each__(entry, position)"
	owners.values = prefixed("include__.", ownerColumns)
	selected := []string{includeText(d, owners.texts(d)), includeText(d, prefixed("include__.", p.texts))}
	order := owners.order(d, owners.values)
	if expand {
		more := "(include__." + rankColumn + " = " + strconv.Itoa(r.limit) + " AND include__." + sizeColumn + " > " + strconv.Itoa(r.limit) + ")"
		selected = append(selected, more)
		for _, column := range r.columns {
			selected = append(selected, "include__."+d.QuoteIdent(column.Name))
		}
	} else if r.table != "" {
		order = append(order, "include__."+rankColumn+" > "+strconv.Itoa(r.limit-1))
	}
	if p.field.Relation.TargetTable != "" {
		order = append(order, p.keyOrder("include__.")...)
	} else {
		order = append(order, prefixed("include__.", p.orders)...)
	}
	query := buffer + "SELECT " + strings.Join(selected, ", ") + " FROM (" + ranked + ") include__"
	if expand {
		query += " WHERE include__." + rankColumn + " <= " + strconv.Itoa(r.limit)
	}
	query += " ORDER BY " + strings.Join(order, ", ")
	return query, nil
}

func cockroachPairAlias(d CockroachDialect, base string) string {
	alias := base
	for suffix := 1; ; suffix++ {
		_, held := d.catalogTable(alias)
		if !held {
			return alias
		}
		alias = base + "_" + strconv.Itoa(suffix)
	}
}
