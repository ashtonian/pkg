//go:build unit

package backend

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLiveColumn(t *testing.T) {
	for _, tc := range []struct {
		name, predicate, want string
		live                  bool
	}{
		{"PostgreSQL's rendering", "(deleted_at IS NULL)", "deleted_at", true},
		{"CockroachDB's rendering", "deleted_at IS NULL", "deleted_at", true},
		{"a quoted column", `("Deleted At" IS NULL)`, "Deleted At", true},
		{"a doubled quote", `"a""b" IS NULL`, `a"b`, true},
		{"backticks", "`deleted_at` is null", "deleted_at", true},
		{"brackets", "[deleted_at] IS NULL", "deleted_at", true},
		{"nested parentheses and spacing", " ((\n\tdeleted_at  IS\tNULL ) ) ", "deleted_at", true},
		{"ISNULL", "deleted_at ISNULL", "deleted_at", true},
		{"IS NOT NULL", "deleted_at IS NOT NULL", "", false},
		{"another test", "status = 'x'", "", false},
		{"two tests", "deleted_at IS NULL AND archived_at IS NULL", "", false},
		{"two enclosed tests", "(deleted_at IS NULL) AND (archived_at IS NULL)", "", false},
		{"a qualified column", "items.deleted_at IS NULL", "", false},
		{"a parenthesis in a quoted column", `("a)" IS NULL)`, "a)", true},
		{"an empty quoted column", `"" IS NULL`, "", false},
		{"a number", "1 IS NULL", "", false},
		{"nothing", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			column, live := LiveColumn(tc.predicate)
			assert.Equal(t, tc.live, live)
			assert.Equal(t, tc.want, column)
		})
	}
}
