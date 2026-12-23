package inspect

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

func TestPrintExplain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "region: eu\ndb:\n  password: SECRET_VALUE\n")
	snap, err := config.LoadSnapshot[configtest.ProvenanceConfig](t.Context(), config.WithFile(file),
		config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
			values := []string{"APP_REPLICAS=3"}
			return values
		}), config.WithSkipValidation())
	require.NoError(t, err)

	var out bytes.Buffer
	require.NoError(t, PrintExplain(snap.Config, snap.Provenance, WithWriter(&out)))
	text := out.String()
	assert.Contains(t, text, "region")
	assert.Contains(t, text, "file "+file)
	assert.Contains(t, text, "environment APP_REPLICAS")
	assert.Contains(t, text, "db.password")
	assert.Contains(t, text, "[REDACTED]")
	assert.NotContains(t, text, "SECRET_VALUE")

	out.Reset()
	require.NoError(t, PrintExplain(snap.Config, snap.Provenance, WithWriter(&out), WithFormat(FormatJSON), WithSortByName()))
	var rows []struct {
		Key   string        `json:"key"`
		Value string        `json:"value"`
		Input config.Source `json:"input"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
	require.NotEmpty(t, rows)
	assert.Equal(t, "db.host", rows[0].Key, "sorted by name")
	assert.NotContains(t, out.String(), "SECRET_VALUE")

	require.Error(t, PrintExplain(snap.Config, snap.Provenance, WithFormat(FormatYAML)))
	require.Error(t, PrintExplain(snap.Config, nil), "no provenance")
	require.Error(t, PrintExplain(snap.Config, snap.Provenance, WithWriter(failingWriter{})))
}
