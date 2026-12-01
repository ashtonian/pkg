//go:build unit

package quarryhttp

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry"
)

// Every code the catalog defines has a status, and the table holds no
// other: a code added to core without one would answer 422 unnoticed.
func TestStatus_CoversTheCatalog(t *testing.T) {
	codes := quarry.Codes()
	for _, code := range codes {
		_, ok := statuses[code.String()]
		assert.True(t, ok, "%s has no status", code)
	}
	assert.Len(t, statuses, len(codes), "the status table holds a code the catalog does not define")
}
