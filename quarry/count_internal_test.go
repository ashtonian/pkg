//go:build unit

package quarry

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
	"github.com/ashtonian/pkg/quarry/internal/sqlplan"
)

type existsRow struct {
	Region   string `json:"region"    db:"region"    quarry:"filter,sort"`
	ID       string `json:"id"        db:"id"        quarry:"filter,sort"`
	TenantID string `json:"tenant_id" db:"tenant_id"`
	Name     string `json:"name"      db:"name"      quarry:"filter"`
	Notes    string `json:"notes"     db:"notes"`
}

// An existence check reads the row of its key alone, of the key's
// columns: the statement a SQL provider runs selects nothing else, under
// the floor a get's does, and counts nothing.
func TestExists_SelectsTheKeysColumnsAlone(t *testing.T) {
	p := NewProvider(backend.Provider{Name: "sqlite", Dialect: filter.SQLiteDialect{}, Capabilities: backend.AllCapabilities})
	rows, err := New[existsRow](p, "exists_rows", PrimaryKey("region", "id"), TenantColumn("tenant_id"))
	require.NoError(t, err)
	list, err := rows.core.composeExists(Key{"eu", "a"}, Scope{Tenant: "t1"})
	require.NoError(t, err)
	assert.Equal(t, OperationExists, list.Operation())
	assert.Equal(t, []string{"region", "id"}, list.Columns)
	assert.Equal(t, []Key{{"eu", "a"}}, list.Keys)
	assert.False(t, list.Lock)

	compiled, err := sqlplan.CompileList(rows.core.dialect, list)
	require.NoError(t, err)
	assert.Regexp(t, `^SELECT "exists_rows"\."region", "exists_rows"\."id" FROM "exists_rows" WHERE \("exists_rows"\."tenant_id" = `, compiled.Page.SQL)
	assert.Nil(t, compiled.Count)
	assert.Nil(t, compiled.Facets)
}
