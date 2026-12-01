//go:build unit

package quarryhttp

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/internal/httpstatus"
)

// Every code the catalog defines has a status, and the table holds no
// other: a code added to core without one would answer 422 unnoticed.
func TestStatus_CoversTheCatalog(t *testing.T) {
	codes := quarry.Codes()
	for _, code := range codes {
		assert.True(t, httpstatus.Has(code.String()), "%s has no status", code)
	}
	assert.Equal(t, len(codes), httpstatus.Len(), "the status table holds a code the catalog does not define")
}
