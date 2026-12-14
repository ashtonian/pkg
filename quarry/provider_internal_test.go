//go:build unit || concurrency

package quarry

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/backend"
)

// compiling is a provider for d with no database, for an internal test of
// what a resource builds; internal/providertest.Compile is its counterpart
// for the package's external tests, which can import a provider package.
func compiling(t testing.TB, d filter.Dialect) *Provider {
	t.Helper()
	provider := newTestProvider(t, backend.Provider{Name: d.Name(), Dialect: d})
	return provider
}

// newTestProvider is NewProvider of p, which the test requires it to accept.
func newTestProvider(t testing.TB, p backend.Provider) *Provider {
	t.Helper()
	provider, err := NewProvider(p)
	require.NoError(t, err)
	return provider
}

// A provider without a dialect is refused as it is made, not when its
// first statement compiles.
func TestNewProvider_RefusesANilDialect(t *testing.T) {
	provider, err := NewProvider(backend.Provider{Name: "sqlite"})
	require.Error(t, err)
	assert.Nil(t, provider)
	assert.ErrorContains(t, err, `provider "sqlite": nil dialect`)
}
