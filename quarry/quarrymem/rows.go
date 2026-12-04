package quarrymem

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"iter"
	"slices"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// rows are records served to a sink over a resource's Columns
// (backend.Rows), each value assigned to its destination as database/sql
// assigns a driver's (sql.ConvertAssign). A timestamp, held as its
// canonical text, is handed over as the time.Time it names, as a driver
// hands over a timestamp column's, so a time.Time, a *time.Time and a
// scanner of one (sql.NullTime) all read it.
type rows struct {
	columns   []string
	positions []int
	// stamps reports, by destination, a timestamp column.
	stamps  []bool
	records []*record
	at      int
}

// newRows serves records of def's table over columns.
func newRows(def *tableDef, columns []string, records []*record) (*rows, error) {
	positions := make([]int, len(columns))
	stamps := make([]bool, len(columns))
	for i, c := range columns {
		at, ok := def.index[c]
		if !ok {
			err := fmt.Errorf("quarrymem: table %q has no column %q", def.name, c)
			return nil, err
		}
		positions[i] = at
		stamps[i] = def.columns[at].typ.Type == core.FieldTypeTimestamp
	}
	r := &rows{columns: columns, positions: positions, stamps: stamps, records: records}
	return r, nil
}

func (r *rows) Next() bool {
	if r.at >= len(r.records) {
		return false
	}
	r.at++
	return true
}

func (r *rows) Scan(dest ...any) error {
	if r.at == 0 || r.at > len(r.records) {
		err := errors.New("quarrymem: Scan called without a row")
		return err
	}
	if len(dest) != len(r.positions) {
		err := fmt.Errorf("quarrymem: %d destinations for the %d columns", len(dest), len(r.positions))
		return err
	}
	rec := r.records[r.at-1]
	for i, d := range dest {
		v := rec.value(r.positions[i])
		text, isText := v.(string)
		if r.stamps[i] && isText {
			at, err := time.Parse(core.TimestampLayout, text)
			if err != nil {
				err = fmt.Errorf("column %s: %w", r.columns[i], err)
				return err
			}
			v = at
		}
		err := sql.ConvertAssign(driver.ScanContext{}, d, v)
		if err != nil {
			err = fmt.Errorf("column %s: %w", r.columns[i], err)
			return err
		}
	}
	return nil
}

func (r *rows) Err() error { return nil }

// Documents is nil: the store holds documents as JSON text, which the
// resource's row contract decodes as it decodes SQLite's.
func (r *rows) Documents() []string { return nil }

// rowReader reads the rows of def's table, one at a time: as a filter or a
// lookup reads a row, by position (filter.PositionRow, record.read), and as
// a patch does, by bare column. A scan builds one and points it at each row
// it reads, so no row allocates a reader of its own.
type rowReader struct {
	def  *tableDef
	rec  *record
	at   filter.PositionRow
	bare func(string) (any, bool)
}

func newRowReader(def *tableDef) *rowReader {
	r := &rowReader{def: def}
	r.at = r.read
	r.bare = r.column
	return r
}

// read is the value the row holds at position i, as a filter reads it.
func (r *rowReader) read(i int) any {
	rec := r.rec.read(i)
	return rec
}

// column reads a column by bare name, in its storage form (record.value).
func (r *rowReader) column(name string) (any, bool) {
	at, ok := r.def.index[name]
	if !ok {
		return nil, false
	}
	rec := r.rec.value(at)
	return rec, true
}

// bareOf is the reader pointed at rec by bare column
// (patch.ComposedPatch.Apply), valid until it is pointed at another row.
func (r *rowReader) bareOf(rec *record) func(string) (any, bool) {
	r.rec = rec
	return r.bare
}

// truth is where's truth on rec, a filter compiled for the table's rows
// (compiled).
func (r *rowReader) truth(where filter.CompiledFilter, rec *record) (filter.Truth, error) {
	r.rec = rec
	truth, err := where.EvaluateAt(r.at)
	return truth, err
}

// evaluate reports whether where selects rec: True, as a WHERE clause
// admits a row. The zero CompiledFilter selects every row.
func (r *rowReader) evaluate(where filter.CompiledFilter, rec *record) (bool, error) {
	truth, err := r.truth(where, rec)
	if err != nil {
		return false, err
	}
	ok := truth == filter.True
	return ok, nil
}

// compiled is ast compiled to evaluate the rows of def's table, the zero
// CompiledFilter for no filter.
func compiled(def *tableDef, ast *filter.FilterAST) (filter.CompiledFilter, error) {
	if ast == nil {
		return filter.CompiledFilter{}, nil
	}
	root, err := compiledRoot(def, ast.Root)
	return root, err
}

// compiledRoot is root compiled to evaluate the rows of def's table, each
// column read at its position. A filter the SQL builders refuse is
// refused (refuse) before any row is read, as theirs is before any
// statement runs.
func compiledRoot(def *tableDef, root *filter.FilterNode) (filter.CompiledFilter, error) {
	where, err := filter.CompileFilterAt(root, def.filterAt)
	if err != nil {
		err = refuse(err)
		return filter.CompiledFilter{}, err
	}
	return where, nil
}

// compiledLookup is l, a lookup of def's table, compiled to evaluate its
// rows: l.Where's columns read at their positions and compared as the
// table declares them, and l.Filter. A lookup the store refuses is
// refused (refuse) before any row is read.
func compiledLookup(def *tableDef, l *filter.Lookup) (filter.CompiledFilter, error) {
	where, err := filter.CompileLookupAt(l, def.filterAt, def.typeOf)
	if err != nil {
		err = refuse(err)
		return filter.CompiledFilter{}, err
	}
	return where, nil
}

// errRawSQL is a filter holding a policy constraint of raw SQL
// (filter.PolicyConstraint.RawSQL), which only a SQL database evaluates.
func errRawSQL(table string) error {
	unsupported := &quarry.UnsupportedError{Provider: Name, Capability: "raw SQL policy constraints"}
	err := fmt.Errorf("quarry: %s: %w", table, unsupported)
	return err
}

// checkEvaluable refuses a filter the store cannot evaluate: one holding
// raw SQL, which filter.Evaluate would take as unknown. It refuses an
// operand no provider stores as SQL refuses it (filter.CheckStoredOperand).
func checkEvaluable(table string, n *filter.FilterNode) error {
	if n == nil {
		return nil
	}
	if n.Op == filter.OpRawSQL {
		err := errRawSQL(table)
		return err
	}
	err := filter.CheckStoredOperand(n)
	if err != nil {
		return err
	}
	for _, c := range n.Children {
		err := checkEvaluable(table, c)
		if err != nil {
			return err
		}
	}
	return nil
}

// noTenant is the tenant a governed list's row without one binds its
// tenant-scoped relations to: SQL compares their tenant columns with the
// row's NULL, which no pair matches, so a lookup bound to noTenant selects
// no row.
type noTenant struct{}

// lookup answers the lookups of relation and membership predicates,
// includes and relation facets (filter.RelationLookup,
// filter.IncludeLookup) from the tables of one view.
type lookup struct {
	catalog *catalog
	view    view
}

// selected are the rows of l.Table that l.Where and l.Filter select: of
// the access path l.Where's conjuncts plan (tableDef.accessFor), each
// decided by l compiled once (compiledLookup).
func (lk lookup) selected(ctx context.Context, l *filter.Lookup) (*tableDef, []*record, error) {
	def, ok := lk.catalog.table(l.Table)
	if !ok {
		err := fmt.Errorf("quarrymem: lookup of %q: no resource declares the table", l.Table)
		return nil, nil, err
	}
	var ast *filter.FilterAST
	if l.Filter != nil {
		ast = l.Filter.AST()
	}
	if ast != nil {
		err := checkEvaluable(l.Table, ast.Root)
		if err != nil {
			return nil, nil, err
		}
	}
	if selectsNone(l.Where) {
		_, err := compiled(def, ast)
		return def, nil, err
	}
	where, err := compiledLookup(def, l)
	if err != nil {
		return nil, nil, err
	}
	t := lk.view.rows(l.Table)
	if t == nil {
		return def, nil, nil
	}
	var out []*record
	n := 0
	reader := newRowReader(def)
	path := def.accessFor(lk.view, t.Len(), lookupConjuncts(l.Where))
	pathErr := path.each(def, t, func(rec *record) bool {
		n++
		if n%checkEvery == 0 {
			err = ctx.Err()
			if err != nil {
				return false
			}
		}
		var ok bool
		ok, err = reader.evaluate(where, rec)
		if err != nil {
			return false
		}
		if ok {
			out = append(out, rec)
		}
		return true
	})
	err = errors.Join(err, pathErr)
	if err != nil {
		return nil, nil, err
	}
	return def, out, nil
}

// checkEvery is how many rows a scan reads between checks of its context.
const checkEvery = 1024

// selectsNone reports a condition bound to noTenant under AND, which no row
// satisfies.
func selectsNone(cond *filter.LookupCond) bool {
	if cond == nil {
		return false
	}
	if cond.Op == filter.LookupOpEq {
		_, none := cond.Value.(noTenant)
		return none
	}
	containsFunc := slices.ContainsFunc(cond.And, selectsNone)
	return containsFunc
}

func (lk lookup) LookupValues(ctx context.Context, l *filter.Lookup) ([]any, error) {
	def, recs, err := lk.selected(ctx, l)
	if err != nil {
		return nil, err
	}
	columns := projected(l)
	out := make([]any, len(recs))
	for i, rec := range recs {
		out[i], err = project(def, rec, columns)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (lk lookup) LookupFilteredValues(ctx context.Context, l *filter.Lookup) ([]any, error) {
	filteredValues, err := lk.LookupValues(ctx, l)
	return filteredValues, err
}

func (lk lookup) LookupPairs(ctx context.Context, l *filter.Lookup, owner []string) (iter.Seq2[filter.IncludePair, error], error) {
	def, recs, err := lk.selected(ctx, l)
	if err != nil {
		return nil, err
	}
	columns := projected(l)
	pairs := func(yield func(filter.IncludePair, error) bool) {
		for _, rec := range recs {
			o, err := project(def, rec, owner)
			if err != nil {
				yield(filter.IncludePair{}, err)
				return
			}
			target, err := project(def, rec, columns)
			if err != nil {
				yield(filter.IncludePair{}, err)
				return
			}
			if !yield(filter.IncludePair{Owner: o, Target: target}, nil) {
				return
			}
		}
	}
	return pairs, nil
}

// projected are the columns l projects.
func projected(l *filter.Lookup) []string {
	if l.ProjectKey != nil {
		return l.ProjectKey
	}
	columns := []string{l.Project}
	return columns
}

// project is rec's value of its one column, or a core.Key of a value per
// column for several, as a lookup answers a projection.
func project(def *tableDef, rec *record, columns []string) (any, error) {
	key := make(core.Key, len(columns))
	for i, c := range columns {
		at, ok := def.index[c]
		if !ok {
			err := fmt.Errorf("quarrymem: table %q has no column %q", def.name, c)
			return nil, err
		}
		key[i] = rec.value(at)
	}
	if len(key) == 1 {
		v := key[0]
		return v, nil
	}
	return key, nil
}

var _ backend.Rows = (*rows)(nil)

var _ filter.IncludeLookup = lookup{}

var _ filter.RelationLookup = lookup{}
