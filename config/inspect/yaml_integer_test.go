package inspect

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// Every report on a load shows the number the config holds for a YAML file's
// port: 010: the field's 10, and YAML's 8 where no field's type reads it.
func TestReports_OnAnUnquotedYAMLInteger(t *testing.T) {
	type cfg struct {
		Port  int            `config:"port"`
		Extra map[string]any `config:"extra"`
		Rest  map[string]any `config:",remain"`
	}
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "port: 010\nextra: {a: 010}\nother: 010\n")
	env := configtest.NewEnvironment()
	first, err := config.NewLoader[cfg](config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env.Environ), config.WithProvenance()).Load(t.Context())
	require.NoError(t, err)
	got := first.Snapshot
	assert.Equal(t, cfg{Port: 10, Extra: map[string]any{"a": 8}, Rest: map[string]any{"other": 8}}, *got.Config)

	assert.Equal(t, map[string]string{"port": "10", `extra["a"]`: "8", "other": "8"}, RedactedMap(got.Config))
	assert.Equal(t, map[string]any{"port": int64(10), "extra": map[string]any{"a": int64(8)}, "other": int64(8)}, RedactedTree(got.Config))
	var explained bytes.Buffer
	err = PrintExplain(got.Config, got.Provenance, WithWriter(&explained))
	require.NoError(t, err)
	assert.Regexp(t, `port\s+10\s.*c\.yaml`, explained.String())
	source := config.Source{Kind: config.SourceFile, Name: file}
	assert.Equal(t, config.Origin{Input: source, Exact: true}, got.Provenance["port"])

	// Respelled, the values are the same: nothing changed.
	configtest.WriteFile(t, file, "port: 10\nextra: {a: 0x8}\nother: 8\n")
	second, err := first.Reload(t.Context())
	require.NoError(t, err)
	changes, err := config.Diff(got.Config, second.Snapshot.Config)
	require.NoError(t, err)
	assert.Empty(t, changes)

	// Neither has a shadowed input that is only respelled.
	env.Set("APP_PORT=9")
	shadowed, err := second.Reload(t.Context())
	require.NoError(t, err)
	require.Len(t, shadowed.Snapshot.Shadowed, 1)
	assert.Equal(t, "port", shadowed.Snapshot.Shadowed[0].Key)
	configtest.WriteFile(t, file, "port: 0010\nextra: {a: 8}\nother: 010\n")
	respelled, err := shadowed.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, respelled.ShadowedChanges)
}

func TestReports_UnknownYAMLIntegerKeys(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "port: 010\nother: {010: 010}\n")
	snap, err := config.LoadSnapshot[cfg](t.Context(), config.WithFile(file), config.WithAllowUnknownKeys())
	require.NoError(t, err)
	require.NotNil(t, snap.UnknownKeys)
	assert.Equal(t, []config.UnknownKey{{Key: "other"}}, snap.UnknownKeys.Keys)
}
