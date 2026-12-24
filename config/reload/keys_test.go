package reload

import (
	"context"
	"maps"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// Under a Reloader the handler runs on every reload, so a key added to a
// live source is reported and the reload still publishes.
func TestUnknownKeys_HandlerRunsOnReload(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	var mu sync.Mutex
	settings := map[string]any{"port": 1}
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		entries := maps.Clone(settings)
		return entries, nil
	}, "")
	require.NoError(t, err)

	var reported [][]config.UnknownKey
	loader := config.NewLoader[cfg](
		config.WithBaseProvider(src, nil),
		config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
			reported = append(reported, unknown.Keys)
			return nil
		}),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })

	mu.Lock()
	settings = map[string]any{"port": 2, "prot": 3}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, r.Config().Port)
	assert.Equal(t, [][]config.UnknownKey{{{Key: "prot", Suggestion: "port"}}}, reported)
}

// A reload refuses an unknown variable as the first load does, and keeps the
// config in use.
func TestUnknownKeys_VariableFailsTheReload(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	var mu sync.Mutex
	environ := []string{"APP_PORT=1"}
	loader := config.NewLoader[cfg](config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
		mu.Lock()
		defer mu.Unlock()
		return environ
	}))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })

	mu.Lock()
	environ = []string{"APP_PORT=2", "APP_PROT=3"}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.ErrorContains(t, err, "APP_PROT (did you mean APP_PORT?)")
	assert.Equal(t, 1, r.Config().Port)

	_, err = New(t.Context(), loader, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrValidation)
}
