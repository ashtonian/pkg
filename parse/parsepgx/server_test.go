//go:build unit

package parsepgx

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The provider refuses CockroachDB, which answers PostgreSQL's protocol and
// would run its SQL with other results.
func TestCheckProduct_RefusesCockroachDB(t *testing.T) {
	require.NoError(t, checkProduct("PostgreSQL"))
	require.EqualError(t, checkProduct("CockroachDB"), "parsepgx: the server is CockroachDB, not PostgreSQL; open it with parsecrdb")
}
