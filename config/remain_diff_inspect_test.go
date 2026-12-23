package config_test

import (
	"bytes"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// Provenance and PrintExplain attribute each key a remain field collects,
// and a sensitive remain field whole.
func TestProvenance_AttributesTheKeysARemainFieldCollects(t *testing.T) {
	data := map[string]any{
		"plugins": map[string]any{"foo": 1},
		"vault":   map[string]any{"addr": "a", "prod_db": "s1"},
	}
	snap, err := config.LoadSnapshot[configtest.RemainConfig](t.Context(), config.WithBaseProvider(confmap.Provider(data, ""), nil), config.WithSkipValidation())
	require.NoError(t, err)
	for _, key := range []string{"plugins.foo", "vault[*]"} {
		o, ok := snap.Provenance[key]
		require.True(t, ok, key)
		assert.Equal(t, config.SourceBase, o.Input.Kind, key)
		assert.True(t, o.Exact, key)
	}
	assert.NotContains(t, snap.Provenance, "vault.prod_db")

	var out bytes.Buffer
	require.NoError(t, inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(&out)))
	assert.Contains(t, out.String(), "plugins.foo")
	assert.NotContains(t, out.String(), "prod_db")
	assert.NotContains(t, out.String(), "s1")
}
