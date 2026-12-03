//go:build unit && !wasip1

package quarrymem_test

import (
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The provider links no HTTP stack: a server's transport is quarryhttp's,
// or its own. (wasip1 runs no go command to list it.)
func TestProvider_ImportsNoNetHTTP(t *testing.T) {
	quarrytest.RequireNoImport(t, "net/http", "github.com/ashtonian/pkg/quarry/quarrymem")
}
