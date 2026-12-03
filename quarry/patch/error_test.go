//go:build unit || concurrency

package patch_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/core"
)

// requireCode asserts err is a *core.Error carrying code.
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	var pe *core.Error
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, code, pe.Code, pe.Message)
}
