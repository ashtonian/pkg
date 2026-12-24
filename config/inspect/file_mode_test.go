package inspect

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type fileModes struct {
	Mode   fs.FileMode            `config:"mode" default:"0644"`
	Modes  []fs.FileMode          `config:"modes" default:"0600,0755"`
	ByMode map[string]fs.FileMode `config:"by_mode"`
	Limit  fs.FileMode            `config:"limit" default:"0640" validate:"omitempty,min=1,max=511"`
	One    fs.FileMode            `config:"one" default:"0600" example:"0400" validate:"oneof=384 256"`
}

// A file mode is written as its octal text, so a file holding the output
// loads as the config it was written from.
func TestFileMode_OutputLoadsBack(t *testing.T) {
	cfg := fileModes{Mode: 0o644, Modes: []fs.FileMode{0o600, 0o755}, ByMode: map[string]fs.FileMode{"a": 0o444}, Limit: 0o777, One: 0o400}
	tree, err := Tree(cfg)
	require.NoError(t, err)
	want := map[string]any{"mode": "0644", "modes": []any{"0600", "0755"}, "by_mode": map[string]any{"a": "0444"}, "limit": "0777", "one": "0400"}
	assert.Equal(t, want, tree)
	assert.Equal(t, want, RedactedTree(cfg))

	asYAML, err := yaml.Marshal(tree)
	require.NoError(t, err)
	asJSON, err := json.Marshal(tree)
	require.NoError(t, err)
	for name, body := range map[string][]byte{"c.yaml": asYAML, "c.json": asJSON} {
		file := filepath.Join(t.TempDir(), name)
		configtest.WriteFile(t, file, string(body))
		got, err := config.Load[fileModes](t.Context(), config.WithFile(file))
		require.NoError(t, err, name)
		assert.Equal(t, cfg, *got, name)
	}
}

func TestPrintTemplate_FileModeLoadsAsItsDefault(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, PrintTemplate[fileModes]("", WithWriter(&buf)))
	assert.Contains(t, buf.String(), "\nmode: \"0644\"\n")
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, buf.String())
	got, err := config.Load[fileModes](t.Context(), config.WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, fileModes{Mode: 0o644, Modes: []fs.FileMode{0o600, 0o755}, Limit: 0o640, One: 0o600}, *got)
}

// A file mode is its text or a number, and a rule on the number holds for one.
func TestJSONSchema_FileMode(t *testing.T) {
	b, err := JSONSchema[fileModes]()
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(b, &doc))
	either := []any{"string", "integer"}
	assert.Equal(t, map[string]any{"type": either, "minimum": 0.0, "x-config-type": "fs.FileMode", "x-reload": "restart", "default": "0644"}, configtest.SchemaProperty(t, doc, "mode"))
	one := configtest.SchemaProperty(t, doc, "one")
	assert.Equal(t, either, one["type"])
	assert.Equal(t, []any{384.0, 256.0, "0600", "0400"}, one["enum"])
	assert.Equal(t, []any{"0400"}, one["examples"])

	usage, err := Usage[fileModes]()
	require.NoError(t, err)
	for _, e := range usage {
		if e.Key == "limit" {
			assert.Contains(t, e.Bounds, UsageBounds{Target: "value", Minimum: "1", Maximum: "511", ZeroAllowed: true})
		}
	}
}
