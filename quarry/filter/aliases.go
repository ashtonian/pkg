package filter

import (
	"slices"
	"strconv"
	"strings"
)

// statementNames chooses the names one statement gives the rows it reads
// under names of its own (subquery, CTE and join aliases), apart from the
// application's tables the statement names, which may take any name. A
// table named as an alias beside it in one FROM list fails the statement
// (PostgreSQL's 42712); one read deeper than an alias the statement refers
// to from there takes the reference, which then reads the wrong rows; and
// a CTE hides a table of its name from all of the statement, so a CTE's
// name also begins with ComputedColumnPrefix, which raw SQL the statement
// carries (a ReadExpr term, a raw policy) leaves to quarry.
type statementNames struct {
	dialect Dialect
	// taken are the tables the statement names and the names chosen so far.
	taken []string
}

func newStatementNames(d Dialect, tables ...string) *statementNames {
	n := &statementNames{dialect: d}
	for _, table := range tables {
		if table != "" {
			n.taken = append(n.taken, table)
		}
	}
	return n
}

// name is base, or base_N for the least N from 1 that sets it apart from
// every name taken and every table the dialect's catalog holds
// (CockroachDialect.WithCatalog), and takes it.
func (n *statementNames) name(base string) string {
	name := nameApart(base, n.held)
	n.taken = append(n.taken, name)
	return name
}

func (n *statementNames) held(name string) bool {
	if namedIn(n.taken, name) {
		return true
	}
	catalog, ok := n.dialect.(tableCatalog)
	held := ok && catalog.catalogHolds(name)
	return held
}

// readableTables are the tables a filter or a policy on s may read through
// its relations, at any depth: each relation's pair and target tables and
// those its target's relations read in turn.
func readableTables(s *ResourceSchema) []string {
	var tables []string
	walked := map[*ResourceSchema]bool{}
	pending := []*ResourceSchema{s}
	for len(pending) > 0 {
		next := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if next == nil || walked[next] {
			continue
		}
		walked[next] = true
		for _, f := range next.Fields {
			if f.Relation == nil {
				continue
			}
			tables = append(tables, f.Relation.JoinTable, f.Relation.TargetTable)
			if f.Related != nil {
				tables = append(tables, f.Related.Name)
				pending = append(pending, f.Related)
			}
		}
	}
	return tables
}

// tableCatalog is a dialect that knows the database's tables, beyond those
// a statement names.
type tableCatalog interface {
	catalogHolds(table string) bool
}

// nameApart is base, or base_N for the least N from 1 that held does not
// hold.
func nameApart(base string, held func(string) bool) string {
	name := base
	for n := 1; held(name); n++ {
		name = base + "_" + strconv.Itoa(n)
	}
	return name
}

// namedIn reports whether names hold name in any case: SQLite takes an
// identifier in any case, quoted or not, so a name apart from every
// spelling of the others is apart on every dialect.
func namedIn(names []string, name string) bool {
	named := slices.ContainsFunc(names, func(n string) bool {
		same := strings.EqualFold(n, name)
		return same
	})
	return named
}
