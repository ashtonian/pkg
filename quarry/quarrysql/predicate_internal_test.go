//go:build unit

package quarrysql

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIndexPredicate(t *testing.T) {
	for _, tc := range []struct {
		name, statement, want string
		partial               bool
	}{
		{"a partial index", `CREATE UNIQUE INDEX w_name ON w (tenant_id, name) WHERE deleted_at IS NULL`, " deleted_at IS NULL", true},
		{"a lower-case keyword and quotes", `CREATE UNIQUE INDEX "w(x" ON "w" ("name")where("deleted_at" IS NULL)`, `("deleted_at" IS NULL)`, true},
		{"a full index", `CREATE UNIQUE INDEX w_name ON w (name)`, "", false},
		{"a collation's parentheses", `CREATE UNIQUE INDEX w_name ON w (name COLLATE NOCASE) WHERE deleted_at IS NULL`, " deleted_at IS NULL", true},
		{"a word that starts with WHERE", `CREATE UNIQUE INDEX w_name ON w (name) WHEREVER`, "", false},
		{"no statement", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			predicate, partial := indexPredicate(tc.statement)
			assert.Equal(t, tc.partial, partial)
			assert.Equal(t, tc.want, predicate)
		})
	}
}
