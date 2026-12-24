package reload

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type reloadSection struct {
	Port int    `config:"port" reload:"restart"`
	Mode string `config:"mode" reload:"rebuild"`
	Rate int    `config:"rate"`
}

type reloadConfig struct {
	Section reloadSection `config:"section" reload:"live"`
	Name    string        `config:"name"`
}

func stopReloader[T any](t *testing.T, r *Reloader[T]) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		require.NoError(t, r.Stop(ctx))
	})
}

func TestReloadTags_MetadataAndRouting(t *testing.T) {
	for key, class := range map[string]string{
		"section.port": config.ReloadRestart, "section.mode": "rebuild", "section.rate": config.ReloadLive, "name": config.ReloadRestart,
	} {
		f, err := config.FieldFor[reloadConfig](key)
		require.NoError(t, err)
		assert.Equal(t, class, f.Reload, key)
	}
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "caller policy", true: "schema policy"}[enabled], func(t *testing.T) {
			value := reloadConfig{Section: reloadSection{Port: 80, Mode: "one", Rate: 1}}
			var events []ApplyEvent[reloadConfig]
			opts := []Option{WithApplier(Applier[reloadConfig]{Name: "section", Prefixes: []string{"section"}, ApplyInitial: true,
				Apply: func(_ context.Context, ev ApplyEvent[reloadConfig]) (ApplyResult, error) {
					events = append(events, ev)
					return ApplyResult{}, nil
				}})}
			if enabled {
				opts = append(opts, WithTagChecks())
			}
			r, err := NewFunc(t.Context(), func(context.Context) (*reloadConfig, error) {
				copy := value
				cfg := &copy
				return cfg, nil
			}, configtest.DiscardLogger(), opts...)
			require.NoError(t, err)
			stopReloader(t, r)
			require.Len(t, events, 1)
			if enabled {
				assert.NotContains(t, keysOf(events[0].Changes), "section.port")
			}
			value.Section = reloadSection{Port: 81, Mode: "two", Rate: 2}
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			require.Len(t, events, 2)
			assert.Equal(t, value, *res.Snapshot.Config)
			if enabled {
				assert.Equal(t, []string{"section.mode", "section.rate"}, keysOf(events[1].Changes))
				assert.Equal(t, []string{"section.port"}, keysOf(res.Snapshot.PendingRestart))
				assert.Equal(t, []string{"section.port"}, keysOf(config.RestartChanges(res.Changes)))
			} else {
				assert.Equal(t, []string{"section.port", "section.mode", "section.rate"}, keysOf(events[1].Changes))
				assert.Empty(t, res.Snapshot.PendingRestart)
			}
		})
	}
}

func TestReloadTags_UntaggedSchemaKeepsPrefixRouting(t *testing.T) {
	type cfg struct {
		Count int `config:"count"`
	}
	value, calls := 1, 0
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		p := &cfg{Count: value}
		return p, nil
	}, configtest.DiscardLogger(), WithTagChecks(),
		WithApplier(Applier[cfg]{Name: "count", Prefixes: []string{"count"}, Apply: func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) { calls++; return ApplyResult{}, nil }}))
	require.NoError(t, err)
	stopReloader(t, r)
	value++
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Empty(t, res.Snapshot.PendingRestart)
}

func TestReloadTags_RestartWithoutAppliers(t *testing.T) {
	type cfg struct {
		Count int `config:"count" reload:"restart"`
	}
	value := 1
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		p := &cfg{Count: value}
		return p, nil
	}, configtest.DiscardLogger(), WithTags())
	require.NoError(t, err)
	stopReloader(t, r)
	value++
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"count"}, keysOf(res.Snapshot.PendingRestart))
}

func TestReloadTags_OwnershipChecks(t *testing.T) {
	type item struct {
		Rate int `config:"rate"`
	}
	type cfg struct {
		Items map[string]item `config:"items" reload:"live"`
		Boot  int             `config:"boot" reload:"restart"`
	}
	for _, tt := range []struct {
		name     string
		prefixes [][]string
		want     string
	}{
		{"unowned", nil, "items[*].rate"},
		{"literal only", [][]string{{`items["one"]`}}, "items[*].rate"},
		{"restart only", [][]string{{"items"}, {"boot"}}, "owns no live key"},
		{"shadowed", [][]string{{"items"}, {"items[*].rate"}}, "owns no live key"},
		{"broad", [][]string{{"items"}}, ""},
		{"wildcard and literal", [][]string{{"items[*].rate"}, {`items["one"].rate`}}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := []Option{WithTagChecks()}
			for i, prefixes := range tt.prefixes {
				opts = append(opts, WithApplier(Applier[cfg]{Name: string(rune('a' + i)), Prefixes: prefixes,
					Apply: func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) { return ApplyResult{}, nil }}))
			}
			loaded := false
			r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
				loaded = true
				p := &cfg{}
				return p, nil
			}, configtest.DiscardLogger(), opts...)
			if tt.want != "" {
				require.ErrorIs(t, err, config.ErrSchema)
				assert.Contains(t, err.Error(), tt.want)
				assert.False(t, loaded)
				return
			}
			require.NoError(t, err)
			stopReloader(t, r)
		})
	}
}

func TestReloadTags_MixedStructuralChangeWaitsForRestart(t *testing.T) {
	type cfg struct {
		Section *reloadSection `config:"section" reload:"live"`
	}
	value := cfg{}
	calls := 0
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		copy := value
		p := &copy
		return p, nil
	}, configtest.DiscardLogger(), WithTagChecks(),
		WithApplier(Applier[cfg]{Name: "section", Prefixes: []string{"section"}, Apply: func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) { calls++; return ApplyResult{}, nil }}))
	require.NoError(t, err)
	stopReloader(t, r)
	value.Section = &reloadSection{Port: 80, Mode: "on", Rate: 2}
	result, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Zero(t, calls)
	assert.ElementsMatch(t, []string{"section", "section.port", "section.mode", "section.rate"}, keysOf(result.Snapshot.PendingRestart))
	value.Section = nil
	result, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, result.Snapshot.PendingRestart)
}

func TestReloadTags_FixedArrayOwnership(t *testing.T) {
	type cfg struct {
		Values [2]int `config:"values" reload:"live"`
	}
	opts := []Option{WithTagChecks()}
	for _, key := range []string{"values[0]", "values[1]"} {
		opts = append(opts, WithApplier(Applier[cfg]{Name: key, Prefixes: []string{key}, Apply: func(context.Context, ApplyEvent[cfg]) (ApplyResult, error) { return ApplyResult{}, nil }}))
	}
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		p := &cfg{}
		return p, nil
	}, configtest.DiscardLogger(), opts...)
	require.NoError(t, err)
	stopReloader(t, r)
}

func TestReloadTags_EmptyObjectHasLivePresence(t *testing.T) {
	type cfg struct {
		Switch *struct{} `config:"switch" reload:"live"`
	}
	value := cfg{}
	var keys []string
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		copy := value
		p := &copy
		return p, nil
	}, configtest.DiscardLogger(), WithTagChecks(),
		WithApplier(Applier[cfg]{Name: "switch", Prefixes: []string{"switch"}, Apply: func(_ context.Context, ev ApplyEvent[cfg]) (ApplyResult, error) {
			keys = keysOf(ev.Changes)
			return ApplyResult{}, nil
		}}))
	require.NoError(t, err)
	stopReloader(t, r)
	value.Switch = &struct{}{}
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"switch"}, keys)
}

func TestReloadTags_RecursiveObjectHasLivePresence(t *testing.T) {
	type node struct {
		Next *node `config:"next"`
	}
	type cfg struct {
		Root *node `config:"root" reload:"live"`
	}
	value := cfg{Root: &node{}}
	var keys []string
	r, err := NewFunc(t.Context(), func(context.Context) (*cfg, error) {
		copy := value
		p := &copy
		return p, nil
	}, configtest.DiscardLogger(), WithTagChecks(),
		WithApplier(Applier[cfg]{Name: "root", Prefixes: []string{"root"}, Apply: func(_ context.Context, ev ApplyEvent[cfg]) (ApplyResult, error) {
			keys = keysOf(ev.Changes)
			return ApplyResult{}, nil
		}}))
	require.NoError(t, err)
	stopReloader(t, r)
	value.Root = &node{Next: &node{}}
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Contains(t, keys, "root.next")
	assert.Empty(t, res.Snapshot.PendingRestart)
}
