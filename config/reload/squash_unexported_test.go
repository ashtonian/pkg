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

type shared struct {
	Order int `config:"order" default:"5"`
}

type withShared struct {
	shared `config:",squash"`
	Port   int `config:"port"`
}

// A reloader publishes and applies changes to the promoted keys.
func TestUnexportedSquash_Reloads(t *testing.T) {
	var mu sync.Mutex
	settings := map[string]any{"order": 1}
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		entries := maps.Clone(settings)
		return entries, nil
	}, "")
	require.NoError(t, err)
	var applied []int
	loader := config.NewLoader[withShared](config.WithBaseProvider(src, nil), config.WithSkipValidation())
	r, err := New(t.Context(), loader, configtest.DiscardLogger(),
		WithApplier(Applier[withShared]{Name: "order", Prefixes: []string{"order"},
			Apply: func(_ context.Context, ev ApplyEvent[withShared]) (ApplyResult, error) {
				applied = append(applied, ev.Desired.Order)
				return ApplyResult{}, nil
			}}))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })

	mu.Lock()
	settings = map[string]any{"order": 2}
	mu.Unlock()
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, r.Config().Order)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "order", res.Changes[0].Key)
	assert.Equal(t, []int{2}, applied)
}
