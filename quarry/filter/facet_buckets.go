package filter

import (
	"fmt"
	"strings"

	"github.com/ashtonian/pkg/quarry/core"
)

// rangeBucketProjection generates the CASE expression that maps field's
// value to a range-bucket key, the placeholder args appended in declaration
// order, and the number of placeholder slots consumed. Every field compares
// with its bounds by value: a decimal through Dialect.DecimalOrder, any
// other number as Dialect.rangeBound binds a bound, so a fractional bound
// on an integer column is not truncated to the column's type.
//
// Output shape:
//
//	CASE
//	  WHEN <expr> >= $N AND <expr> < $N+1 THEN '0-50'
//	  WHEN <expr> >= $N+2                 THEN '50+'
//	END
//
// Used by BuildFacetQuery's CTE projection.
func rangeBucketProjection(field *FieldSchema, ranges []FacetRange, dialect Dialect, paramOffset int) (caseSQL string, args []any, paramsConsumed int, err error) {
	expr := FieldExpr(dialect, field)
	bound := dialect.rangeBound
	if field.DataType == core.FieldTypeDecimal {
		expr = dialect.DecimalOrder(fieldDecimal(dialect, field))
		bound = func(v float64, ph string) (any, string, error) {
			text, err := core.DecimalText(v)
			decimalOrder := dialect.DecimalOrder(DecimalParam(ph))
			return text, decimalOrder, err
		}
	}
	var b strings.Builder
	paramIdx := paramOffset
	compare := func(op string, v float64) error {
		arg, operand, err := bound(v, dialect.Placeholder(paramIdx+1))
		if err != nil {
			err = fmt.Errorf("facet %s: range bound: %w", field.ExternalName, err)
			return err
		}
		paramIdx++
		args = append(args, arg)
		b.WriteString(dialect.nanOrdered(field, expr, op == ">=", expr+" "+op+" "+operand))
		return nil
	}
	b.WriteString("CASE")
	for _, r := range ranges {
		b.WriteString(" WHEN ")
		if r.Min != nil {
			compareErr := compare(">=", *r.Min)
			if compareErr != nil {
				return "", nil, 0, compareErr
			}
		}
		if r.Min != nil && r.Max != nil {
			b.WriteString(" AND ")
		}
		if r.Max != nil {
			compareErr := compare("<", *r.Max)
			if compareErr != nil {
				return "", nil, 0, compareErr
			}
		}
		b.WriteString(" THEN '")
		b.WriteString(escapeSQLString(r.Key))
		b.WriteString("'")
	}
	b.WriteString(" END")
	caseSQL = b.String()
	paramsConsumed = paramIdx - paramOffset
	return caseSQL, args, paramsConsumed, nil
}

// rangeBound is the bound's exact decimal text read as numeric, which
// PostgreSQL compares with an integer column by value and casts to a float
// column's type; a parameter the column typed would read 2.5 as bigint's 2.
// The bound is in the CASE of the select list alone, never a WHERE an
// index serves.
func (PostgresDialect) rangeBound(bound float64, ph string) (any, string, error) {
	rangeBound, s, err := pgRangeBound(bound, ph)
	return rangeBound, s, err
}

func pgRangeBound(bound float64, ph string) (any, string, error) {
	text, err := core.DecimalText(bound)
	s := ph + "::numeric"
	return text, s, err
}

// rangeBound is the bound as a REAL, which SQLite compares with an INTEGER
// or a REAL by value.
func (SQLiteDialect) rangeBound(bound float64, ph string) (any, string, error) {
	return bound, ph, nil
}

// escapeSQLString escapes single quotes for inclusion in a SQL string
// literal: facet names and range bucket keys, which schemas declare and
// requests only select, are written into the statement as literals. Doubling
// the quote is the whole escape only where backslashes are ordinary
// characters in literals: SQLite always, PostgreSQL under
// standard_conforming_strings = on, its default since 9.1. A PostgreSQL
// session that turns it off is not supported.
func escapeSQLString(s string) string {
	if !strings.ContainsRune(s, '\'') {
		return s
	}
	sqlString := strings.ReplaceAll(s, "'", "''")
	return sqlString
}
