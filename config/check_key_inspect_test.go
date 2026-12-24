package config_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

type beneathInterfaceSection struct {
	Limits map[string]int `config:"limits" validate:"dive,max=5"`
}

type beneathInterfaceConfig struct {
	Extra any            `config:"extra"`
	Tags  map[string]any `config:"tags"`
}

// Every output names a key beneath an interface as CanonicalKey spells it: a
// field wherever its name can be one, a quoted map key otherwise, whatever
// shape the interface's value has. A map the schema declares keeps its
// quoted entries above the interface.
func TestCanonicalKey_IsHowEveryOutputNamesAKeyBeneathAnInterface(t *testing.T) {
	var want []string
	for _, key := range []string{`extra["a.b"]`, `extra["l"][0]["y"]`, `extra["s"]["limits"]["k"]`, `extra["x"]`, `tags["t"]["u"]`} {
		got, err := config.CanonicalKey[beneathInterfaceConfig](key)
		require.NoError(t, err)
		want = append(want, got)
	}
	require.Equal(t, []string{`extra["a.b"]`, "extra.l[0].y", "extra.s.limits.k", "extra.x", `tags["t"].u`}, want)
	cfg := func(n int) *beneathInterfaceConfig {
		cfg := &beneathInterfaceConfig{
			Extra: map[string]any{
				"x": n, "a.b": n,
				"l": []any{map[string]any{"y": n}},
				"s": beneathInterfaceSection{Limits: map[string]int{"k": n}},
			},
			Tags: map[string]any{"t": map[string]any{"u": n}},
		}
		return cfg
	}

	t.Run("printed", func(t *testing.T) {
		printed, err := inspect.RedactedMapChecked(cfg(1))
		require.NoError(t, err)
		assert.ElementsMatch(t, want, slices.Collect(maps.Keys(printed)))
	})
	t.Run("diffed", func(t *testing.T) {
		changes, err := config.Diff(cfg(1), cfg(2))
		require.NoError(t, err)
		var keys []string
		for _, c := range changes {
			keys = append(keys, c.Key)
		}
		assert.Equal(t, want, keys)
	})
	t.Run("a validation failure", func(t *testing.T) {
		key, err := config.CanonicalKey[beneathInterfaceConfig](`extra["limits"]["k"]`)
		require.NoError(t, err)
		require.Equal(t, "extra.limits.k", key)
		baseline := &beneathInterfaceConfig{Extra: beneathInterfaceSection{Limits: map[string]int{"k": 9}}}
		_, err = config.DecodeEdits(t.Context(), baseline, nil)
		var ee *config.EditsError
		require.ErrorAs(t, err, &ee)
		assert.Contains(t, ee.Err.Error(), key+"(max)")
	})
}
