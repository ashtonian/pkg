//go:build unit

package pgxconn

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Each pgx provider refuses the product the other compiles for, naming the
// package that opens it, and leaves any other product to its own judgement.
func TestCheckProduct_RefusesTheOtherProvidersServer(t *testing.T) {
	for _, tc := range []struct {
		name, want, product, refusal string
	}{
		{"quarrypgx", ProductPostgreSQL, ProductPostgreSQL, ""},
		{"quarrypgx", ProductPostgreSQL, ProductCockroachDB, "quarrypgx: the server is CockroachDB, not PostgreSQL; open it with quarrycrdb"},
		{"quarrypgx", ProductPostgreSQL, "MySQL", ""},
		{"quarrycrdb", ProductCockroachDB, ProductCockroachDB, ""},
		{"quarrycrdb", ProductCockroachDB, ProductPostgreSQL, "quarrycrdb: the server is PostgreSQL, not CockroachDB; open it with quarrypgx"},
		{"quarrycrdb", ProductCockroachDB, "MySQL", ""},
	} {
		t.Run(tc.name+" on "+tc.product, func(t *testing.T) {
			err := checkProduct(tc.name, tc.want, tc.product)
			if tc.refusal == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tc.refusal)
		})
	}
}
