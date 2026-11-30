//go:build integration

package corpus

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/ordertest"
)

// keyedRow is a row keyed by Key, a value of one key type, and named by N.
type keyedRow[K any] struct {
	Key K     `json:"key" db:"key"`
	N   int64 `json:"n"   db:"n"`
}

// keyTypeWalks lists a resource keyed by each key type no sort orders, an
// inet, a cidr and a MAC address, holding ordertest's values for the type,
// and walks its pages in key order forwards and backwards at every page
// size. The case lists the values in PostgreSQL's native order of them, so
// every engine pages in that order. CockroachDB, which orders an INET
// otherwise, refuses a network key (NetworkKeys); every engine refuses an
// interval key (IntervalKeys).
func keyTypeWalks(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		for _, c := range ordertest.Cases() {
			if c.Sortable {
				continue
			}
			t.Run(c.Name, func(t *testing.T) { runOrderCaseKeyWalk(t, b, c) })
		}
	})
}

// runOrderCaseKeyWalk walks a resource keyed by c's values (runKeyWalk),
// read from their canonical texts as the key's Go type, or holds the
// engine to its refusal of the key.
func runOrderCaseKeyWalk(t *testing.T, b sqlBackend, c ordertest.Case) {
	p, db := b.open(t)
	table := "kw_" + c.Name
	switch c.Type.Type {
	case core.FieldTypeInterval:
		require.False(t, b.supports(IntervalKeys))
		_, err := parse.NewResource[keyedRow[core.Interval]](p, table, parse.PrimaryKey("key"))
		require.ErrorIs(t, err, core.ErrIntervalKey)
	case core.FieldTypeInet:
		if !b.supports(NetworkKeys) {
			requireNetworkKeyRefused[core.Inet](t, p, table)
			return
		}
		runKeyWalk(t, b, p, db, table, column[core.Inet]("key"), parsedValues(t, c, core.ParseInet), keyedN[core.Inet])
	case core.FieldTypeCIDR:
		if !b.supports(NetworkKeys) {
			requireNetworkKeyRefused[core.CIDR](t, p, table)
			return
		}
		runKeyWalk(t, b, p, db, table, column[core.CIDR]("key"), parsedValues(t, c, core.ParseCIDR), keyedN[core.CIDR])
	case core.FieldTypeMACAddr:
		runKeyWalk(t, b, p, db, table, column[core.MACAddr]("key"), parsedValues(t, c, core.ParseMACAddr), keyedN[core.MACAddr])
	default:
		t.Fatalf("no key walk for %s keys", c.Type.Type)
	}
}

// requireNetworkKeyRefused holds p to its refusal of a resource keyed by a
// network value of type K, when the resource is built.
func requireNetworkKeyRefused[K any](t *testing.T, p *parse.Provider, table string) {
	t.Helper()
	_, err := parse.NewResource[keyedRow[K]](p, table, parse.PrimaryKey("key"))
	require.ErrorIs(t, err, parse.ErrUnsupported)
	require.ErrorIs(t, err, filter.ErrUnsupportedDialect)
}

// parsedValues are c's values read from their canonical texts by parse.
func parsedValues[K any](t *testing.T, c ordertest.Case, parse func(string) (K, error)) []K {
	t.Helper()
	values := make([]K, len(c.Values))
	for i, v := range c.Values {
		value, err := parse(v.Text)
		require.NoError(t, err, "%s %s", c.Name, v.Text)
		values[i] = value
	}
	return values
}

// runKeyWalk stores values, ascending in the key's order, in table, keyed
// by key, the i-th named i and stored last to first so no order is the
// insertion order, and walks the resource T keyed by it in key order
// (listWalk.check), each row named by id: the walk meets the rows in the
// order values lists them.
func runKeyWalk[T, K any](t *testing.T, b sqlBackend, p *parse.Provider, db *sql.DB, table string, key sqlColumn, values []K, id func(T) int64) {
	t.Helper()
	rows := make([][]any, len(values))
	for i := range values {
		at := len(values) - 1 - i
		rows[i] = []any{values[at], int64(at)}
	}
	b.load(t, db, sqlTable{name: table, key: []string{"key"}, columns: []sqlColumn{key.required(), column[int64]("n").required()}}, rows)

	want := make([]int64, len(values))
	for i := range want {
		want[i] = int64(i)
	}
	res := parse.MustResource[T](p, table, parse.PrimaryKey("key"), parse.PageSize(1, len(values)))
	w := resourceWalk(res, id)
	w.check(t, "", want)
}

// keyedN is a keyed row's N.
func keyedN[K any](row keyedRow[K]) int64 { return row.N }
