package reload

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type layeredCfg struct {
	DB struct {
		Host string `config:"host"`
	} `config:"db"`
}

// A reloader reads every prefix again on each reload.
func TestEnvPrefixes_Reload(t *testing.T) {
	var mu sync.Mutex
	vars := []string{"APP_DB_HOST=shared"}
	loader := config.NewLoader[layeredCfg](
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return vars
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	assert.Equal(t, "shared", r.Config().DB.Host)

	mu.Lock()
	vars = []string{"APP_DB_HOST=shared", "APP_WORKER_DB_HOST=worker"}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "worker", r.Config().DB.Host)

	mu.Lock()
	vars = []string{"APP_DB_HOST=moved"}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "moved", r.Config().DB.Host, "a narrower variable removed falls back to the shared one")
}
