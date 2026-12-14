//go:build integration

package corpus

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// A column's changed condition (sqlwrite.Dialect.ChangedCondition) is one
// operand: ANDed beside a tenant predicate in an UPDATE's WHERE, it
// changes the tenant's row and leaves another tenant's that holds the
// same value.
func changedConditionStaysInTheTenant(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		_, db := b.open(t)
		b.load(t, db, sqlTable{name: "cc_rows", key: []string{"id"}, columns: []sqlColumn{
			column[string]("id").required(), column[string]("tenant_id").required(), column[string]("name").required(),
		}}, [][]any{{"a1", "a", "old"}, {"b1", "b", "old"}})
		d := b.dialect
		changed, err := d.ChangedCondition(d.QuoteIdent("name"), d.Placeholder(2), core.TypeInfo{Type: core.FieldTypeString})
		require.NoError(t, err)

		update := "UPDATE " + d.QuoteIdent("cc_rows") + " SET " + d.QuoteIdent("name") + " = " + d.Placeholder(2) +
			" WHERE " + d.QuoteIdent("tenant_id") + " = " + d.Placeholder(1) + " AND " + changed
		res, err := db.ExecContext(t.Context(), update, "a", "new")
		require.NoError(t, err)
		updated, err := res.RowsAffected()
		require.NoError(t, err)
		assert.Equal(t, int64(1), updated, update)

		var name string
		err = db.QueryRowContext(t.Context(), "SELECT "+d.QuoteIdent("name")+" FROM "+d.QuoteIdent("cc_rows")+" WHERE "+d.QuoteIdent("id")+" = "+d.Placeholder(1), "b1").Scan(&name)
		require.NoError(t, err)
		assert.Equal(t, "old", name, "the other tenant's row")
	})
}
