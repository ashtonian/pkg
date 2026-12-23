package config

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type shapeConfig struct {
	Endpoint string            `koanf:"endpoint" sensitive:"false"`
	Values   []string          `koanf:"values"`
	Named    map[string]string `koanf:"named"`
}

func TestCredentialShapesAcrossDiagnostics(t *testing.T) {
	for _, tc := range configtest.CredentialExamples() {
		t.Run(tc.Name, func(t *testing.T) {
			value := tc.Input
			cfg, err := LoadSnapshot[shapeConfig](t.Context(), WithDefaults(map[string]any{
				"endpoint": value, "values": []string{value}, "named": map[string]string{"service": value},
			}))
			require.NoError(t, err)
			var buf bytes.Buffer
			for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
				buf.Reset()
				require.NoError(t, PrintRedacted(cfg.Config, WithWriter(&buf), WithFormat(format)))
				assert.NotContains(t, buf.String(), tc.Secret)
				if format == FormatTable {
					assert.Contains(t, buf.String(), tc.Keep)
				}
			}
			buf.Reset()
			require.NoError(t, PrintExplain(cfg, WithWriter(&buf), WithFormat(FormatJSON)))
			assert.NotContains(t, buf.String(), tc.Secret)
			tree, err := RedactedTreeChecked(cfg.Config)
			require.NoError(t, err)
			b, err := json.Marshal(tree)
			require.NoError(t, err)
			assert.NotContains(t, string(b), tc.Secret)
			changes, err := Diff(&shapeConfig{}, cfg.Config)
			require.NoError(t, err)
			for _, c := range changes {
				assert.NotContains(t, c.New.Text, tc.Secret)
				if strings.Contains(c.New.Text, "api.test") {
					assert.True(t, c.New.Redacted)
				}
			}
			raw, err := Tree(cfg.Config)
			require.NoError(t, err)
			assert.Equal(t, value, raw["endpoint"])
			assert.Equal(t, value, cfg.Config.Endpoint, "rendering cannot mutate the source")
		})
	}
}

func TestCredentialDefaultsAreWithheldInsteadOfChangingTemplates(t *testing.T) {
	type config struct {
		Endpoint string `koanf:"endpoint" default:"https://alice:example-password@api.test/path"`
	}
	rows, err := Usage[config]("")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].Withheld)
	assert.Empty(t, rows[0].Default)
	schema := jsonSchemaOf[config](t)
	assert.NotContains(t, prop(t, schema, "endpoint"), "default")
	var buf bytes.Buffer
	require.NoError(t, PrintTemplate[config]("", WithFormat(FormatJSON), WithWriter(&buf)))
	assert.NotContains(t, buf.String(), "example-password")
	var input map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &input))
	got, err := Decode[config](t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, "https://alice:example-password@api.test/path", got.Endpoint)
}

func TestCredentialByteRepresentations(t *testing.T) {
	type config struct {
		Data  []byte
		Fixed [10]byte
	}
	var cfg config
	cfg.Data = []byte("Bearer abc")
	copy(cfg.Fixed[:], cfg.Data)
	tree, err := RedactedTreeChecked(&cfg)
	require.NoError(t, err)
	assert.Equal(t, "Bearer [REDACTED]", tree["data"])
	assert.Equal(t, "Bearer [REDACTED]", tree["fixed"])
	var buf bytes.Buffer
	require.NoError(t, PrintRedacted(&cfg, WithWriter(&buf)))
	assert.Equal(t, 2, strings.Count(buf.String(), "Bearer [REDACTED]"))
	diff, err := Diff(&config{}, &cfg)
	require.NoError(t, err)
	for _, change := range diff {
		assert.True(t, change.New.Redacted)
		assert.Equal(t, "Bearer [REDACTED]", change.New.Text)
	}
	raw, err := Tree(&cfg)
	require.NoError(t, err)
	assert.Equal(t, "Bearer abc", raw["data"])
	assert.Len(t, raw["fixed"], 10)
}
