//go:build unit || concurrency

package quarry

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec"
	"github.com/ashtonian/pkg/quarry/internal/sqlexec/sqlexectest"
)

// errNoDatabase is a statement sent to a provider newTestProvider opened.
var errNoDatabase = errors.New("quarry: the test's provider has no database")

// compiling is a provider for d with no database, for an internal test of
// what a resource builds; internal/providertest.Compile is its counterpart
// for the package's external tests, which can import a provider package.
func compiling(t testing.TB, d filter.Dialect) *Provider {
	t.Helper()
	provider := newTestProvider(t, sqlexec.Config{Name: d.Name(), Dialect: d})
	return provider
}

// newTestProvider is NewProvider of cfg on a database that sends nothing
// and answers every statement with errNoDatabase, under the default
// timeouts, which the test requires it to accept.
func newTestProvider(t testing.TB, cfg sqlexec.Config) *Provider {
	t.Helper()
	cfg.DB = sqlexectest.NoDatabase{Verdict: errNoDatabase}
	cfg.Settle = DefaultSettleTimeout
	cfg.CatalogTimeout = DefaultCatalogTimeout
	provider, err := NewProvider(cfg)
	require.NoError(t, err)
	return provider
}

// A provider without a dialect or a database, or whose timeouts are not
// positive, is refused as it is made, not when its first statement
// compiles or is sent.
func TestNewProvider_RefusesMissingParts(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  sqlexec.Config
		want string
	}{
		{"a nil dialect", sqlexec.Config{Name: "sqlite", DB: sqlexectest.NoDatabase{}}, `provider "sqlite": nil dialect`},
		{"a nil database", sqlexec.Config{Name: "sqlite", Dialect: filter.SQLiteDialect{}}, `provider "sqlite": nil database`},
		{"no settle timeout", sqlexec.Config{Name: "sqlite", Dialect: filter.SQLiteDialect{}, DB: sqlexectest.NoDatabase{}, CatalogTimeout: DefaultCatalogTimeout}, `provider "sqlite": settle timeout 0s: must be positive`},
		{"no catalog timeout", sqlexec.Config{Name: "sqlite", Dialect: filter.SQLiteDialect{}, DB: sqlexectest.NoDatabase{}, Settle: DefaultSettleTimeout}, `provider "sqlite": catalog timeout 0s: must be positive`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			provider, err := NewProvider(tt.cfg)
			require.Error(t, err)
			assert.Nil(t, provider)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}
