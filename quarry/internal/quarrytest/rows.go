//go:build unit || integration

package quarrytest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
)

// ResourceRows runs st, a statement over r's Columns, on r's provider and
// scans its rows through r's row contract (Resource.QueryStatement).
func ResourceRows[T any](t testing.TB, r *quarry.Resource[T], st quarry.Statement) []T {
	t.Helper()
	rows, err := r.QueryStatement(t.Context(), st)
	require.NoError(t, err, st.SQL)
	return rows
}

// Checked runs p's catalog check (Provider.Check), as main runs it once
// every resource is built and related: the SQL builders type their
// statements by what it reads, and on CockroachDB refuse a resource whose
// tables it has not read (quarry.ErrCatalogUnchecked).
func Checked(t testing.TB, p *quarry.Provider) {
	t.Helper()
	err := p.Check(t.Context())
	require.NoError(t, err)
}

// JoinColumns is a SELECT list.
func JoinColumns(columns []string) string {
	joinColumns := strings.Join(columns, ", ")
	return joinColumns
}

// ItemIDs is each item's id, in the items' order, or nil for none.
func ItemIDs[T, K any](items []T, id func(T) K) []K {
	var out []K
	for _, item := range items {
		out = append(out, id(item))
	}
	return out
}
