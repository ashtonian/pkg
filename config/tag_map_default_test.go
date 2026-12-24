package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A map's default tag is key=value entries, which a file's entries merge
// with; values decode into the map's element type, and a variable holding
// the whole map reads the same way.
func TestMapDefault_EntriesMergeWithSources(t *testing.T) {
	type cfg struct {
		Labels  map[string]string  `config:"labels" default:"team=core,tier=backend"`
		Limits  map[string]int     `config:"limits" default:"read=100,write=10"`
		Routes  map[string]string  `config:"routes" default:"api=http://api:8080/v1?a=b"`
		Weights map[string]float64 `config:"weights"`
		Empty   map[string]string  `config:"empty" default:""`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "labels:\n  tier: frontend\n  owner: web\n")

	got, err := Load[cfg](t.Context(), WithFile(file),
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_WEIGHTS=a=0.5,b=1.5"}
			return values
		}),
		WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"team": "core", "tier": "frontend", "owner": "web"}, got.Labels)
	assert.Equal(t, map[string]int{"read": 100, "write": 10}, got.Limits)
	assert.Equal(t, map[string]string{"api": "http://api:8080/v1?a=b"}, got.Routes)
	assert.Equal(t, map[string]float64{"a": 0.5, "b": 1.5}, got.Weights)
	assert.Equal(t, map[string]string{}, got.Empty)
	assert.Equal(t, map[string]any{"team": "core", "tier": "backend"}, DefaultsFromTags[cfg]()["labels"])
}

// A map default that is not key=value entries is refused before anything
// loads, naming the field and not the entry's text.
func TestMapDefault_MalformedIsASchemaError(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels" default:"team=core,hunter2"`
	}
	_, err := Load[cfg](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "field Labels")
	assert.Contains(t, err.Error(), "map entry 2 is not key=value")
	assert.NotContains(t, err.Error(), "hunter2")

	type twice struct {
		Labels map[string]string `config:"labels" default:"a=1,a=2"`
	}
	_, err = Load[twice](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `repeats a key`)
}

// A map set whole by one variable has its entries attributed to that
// variable, not to the prefix at large.
func TestMapDefault_WholeVariableProvenance(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels"`
	}
	snap, err := LoadSnapshot[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation(),
		WithEnviron(func() []string {
			values := []string{"APP_LABELS=team=core,tier=1"}
			return values
		}))
	require.NoError(t, err)
	assert.Equal(t, Source{Kind: SourceEnv, Name: "APP_LABELS", Prefix: "APP"}, snap.Provenance[`labels["team"]`].Input)
}
