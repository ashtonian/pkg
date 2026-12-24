package inspect

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Starter files, the JSON Schema and examples decode a tag's text with the
// field's separator too.
func TestSep_Outputs(t *testing.T) {
	type cfg struct {
		Greetings []string `config:"greetings" sep:";" default:"hello, world;hi"`
		Hosts     []string `config:"hosts" sep:";" example:"a.internal, b;c"`
	}
	var tmpl bytes.Buffer
	require.NoError(t, PrintTemplate[cfg]("", WithWriter(&tmpl)))
	assert.Contains(t, tmpl.String(), "greetings:\n  - hello, world\n  - hi\n")
	assert.Contains(t, tmpl.String(), "# hosts:\n#   - a.internal, b\n#   - c\n")

	raw, err := JSONSchema[cfg]()
	require.NoError(t, err)
	var doc struct {
		Properties map[string]struct {
			Default  any   `json:"default"`
			Examples []any `json:"examples"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.Equal(t, []any{"hello, world", "hi"}, doc.Properties["greetings"].Default)
	assert.Equal(t, []any{[]any{"a.internal, b", "c"}}, doc.Properties["hosts"].Examples)
}
