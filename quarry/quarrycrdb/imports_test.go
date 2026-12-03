//go:build unit

package quarrycrdb_test

import (
	"testing"

	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
)

// The provider links no HTTP stack: a server's transport is quarryhttp's,
// or its own.
func TestProvider_ImportsNoNetHTTP(t *testing.T) {
	quarrytest.RequireNoImport(t, "net/http", "github.com/ashtonian/pkg/quarry/quarrycrdb")
}
