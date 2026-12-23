package configtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SchemaProperty is the schema of key in the JSON Schema s of an object.
func SchemaProperty(t *testing.T, s map[string]any, key string) map[string]any {
	t.Helper()
	props, ok := s["properties"].(map[string]any)
	require.True(t, ok, "no properties in %v", s)
	p, ok := props[key].(map[string]any)
	require.True(t, ok, "no property %s", key)
	return p
}

// SchemaNonNull is the schema of a nullable key's value.
func SchemaNonNull(t *testing.T, s map[string]any) map[string]any {
	t.Helper()
	alts, ok := s["anyOf"].([]any)
	require.True(t, ok, "not nullable: %v", s)
	assert.Equal(t, map[string]any{"type": "null"}, alts[1])
	value := alts[0].(map[string]any)
	return value
}
