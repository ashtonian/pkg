package config

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

func changeKeys(changes []Change) []string {
	keys := make([]string, len(changes))
	for i, c := range changes {
		keys[i] = c.Key
	}
	return keys
}

// A sensitive remain field's change is the one Change.Key that holds a
// pattern: it is its Field's Path, ParseKey reads it, it is Within its
// section, and CanonicalKey refuses it as not concrete. A remain field that
// is not sensitive has concrete keys.
func TestDiff_ASensitiveRemainFieldsKeyIsItsPattern(t *testing.T) {
	old := configtest.RemainConfig{Vault: &configtest.RemainSecrets{Paths: map[string]string{"prod_db": "s1"}}, Plugins: configtest.RemainPlugins{Extra: map[string]any{"foo": 1}}}
	next := configtest.RemainConfig{Vault: &configtest.RemainSecrets{Paths: map[string]string{"prod_db": "s2"}}, Plugins: configtest.RemainPlugins{Extra: map[string]any{"foo": 2}}}
	changes, err := Diff(&old, &next)
	require.NoError(t, err)
	require.Equal(t, []string{"plugins.foo", "vault[*]"}, changeKeys(changes))
	assert.Equal(t, "plugins[*]", changes[0].Field.Path, "a pattern only in its Field")
	assert.Equal(t, changes[1].Field.Path, changes[1].Key)

	key, err := ParseKey(changes[1].Key)
	require.NoError(t, err)
	assert.Equal(t, Key{{Kind: SegmentField, Name: "vault"}, {Kind: SegmentAny}}, key)
	assert.Equal(t, "vault[*]", key.String())
	section, err := ParseKey("vault")
	require.NoError(t, err)
	assert.True(t, key.Within(section))
	assert.True(t, key.Within(key))

	_, err = CanonicalKey[configtest.RemainConfig](changes[1].Key)
	require.ErrorIs(t, err, ErrKey)
	assert.Contains(t, errors.Unwrap(err).Error(), "key must be concrete")
	canonical, err := CanonicalKey[configtest.RemainConfig](changes[0].Key)
	require.NoError(t, err)
	assert.Equal(t, "plugins.foo", canonical)
}
