//go:build integration

package quarrysql_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

func TestCheck_LiveUnique(t *testing.T) {
	type item struct {
		ID        string     `json:"id" db:"id"`
		SKU       string     `json:"sku" db:"sku"`
		DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
	}
	for _, tc := range []struct {
		name, index, shadow string
		wantMismatch        bool
	}{
		{"quoted column", `(sku) WHERE"deleted_at" IS NULL`, "", false},
		{"bracketed column", `(sku) WHERE[deleted_at] IS NULL`, "", false},
		{"backtick column", "(sku) WHERE`deleted_at` IS NULL", "", false},
		{"temp index cannot supply the column", "(other) WHERE deleted_at IS NULL", "sku", true},
		{"temp index cannot hide the column", "(sku) WHERE deleted_at IS NULL", "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := quarrysql.MemoryDB(t)
			dbtest.Exec(t, db,
				"CREATE TABLE items (id TEXT PRIMARY KEY, sku TEXT, other TEXT, deleted_at TEXT)",
				"CREATE UNIQUE INDEX items_sku ON items "+tc.index)
			if tc.shadow != "" {
				dbtest.Exec(t, db, "CREATE TEMP TABLE unrelated (sku TEXT, other TEXT)",
					"CREATE UNIQUE INDEX temp.items_sku ON unrelated ("+tc.shadow+")")
			}
			p, err := quarrysql.New(t.Context(), db)
			require.NoError(t, err)
			quarry.MustNew[item](p, "items", quarry.DeletedColumn("deleted_at"), quarry.LiveUnique("items_sku", "sku"))
			err = p.Check(t.Context())
			if tc.wantMismatch {
				var mismatch *quarry.DeclarationError
				require.ErrorAs(t, err, &mismatch)
				require.Contains(t, mismatch.Declared, "items_sku")
				return
			}
			require.NoError(t, err)
		})
	}
}
