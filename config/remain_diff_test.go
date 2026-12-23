package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// A key a remain field collects is compared as a key of its section, after
// the section's fields and by name, owned by the remain field.
func TestDiff_ComparesTheKeysARemainFieldCollects(t *testing.T) {
	old := &configtest.RemainConfig{
		Plugins: configtest.RemainPlugins{Host: "h", Extra: map[string]any{"foo": 1, "gone": "x", "api_token": "t1"}},
		Typed:   configtest.RemainTyped{Items: map[string]configtest.RemainItem{"x": {Port: 1}}},
	}
	next := &configtest.RemainConfig{
		Plugins: configtest.RemainPlugins{Host: "h", Extra: map[string]any{"foo": 2, "added": true, "api_token": "t2"}},
		Typed:   configtest.RemainTyped{Items: map[string]configtest.RemainItem{"x": {Port: 2}, "y": {Port: 3}}},
	}
	changes, err := Diff(old, next)
	require.NoError(t, err)
	require.Equal(t, []string{"plugins.added", "plugins.api_token", "plugins.foo", "plugins.gone", "typed.x.port", "typed.y", "typed.y.port"}, changeKeys(changes))

	added, token, foo, gone := changes[0], changes[1], changes[2], changes[3]
	assert.Equal(t, Value{}, added.Old)
	assert.Equal(t, Value{Present: true, Type: "bool", Text: "true"}, added.New)
	assert.Equal(t, "plugins[*]", added.Field.Path)
	assert.Equal(t, ReloadLive, added.Field.Reload)
	assert.Equal(t, redact.Placeholder, token.Old.Text, "a key named like a credential")
	assert.Equal(t, redact.Placeholder, token.New.Text)
	assert.True(t, token.Field.Sensitive)
	assert.Equal(t, "1", foo.Old.Text)
	assert.Equal(t, "2", foo.New.Text)
	assert.False(t, gone.New.Present)
	assert.Equal(t, "typed[*].port", changes[4].Field.Path)
	assert.True(t, changes[5].Structural)

	same, err := Diff(next, next)
	require.NoError(t, err)
	assert.Empty(t, same)
}

// A sensitive remain field is compared whole, as a sensitive map is: one
// change at section[*], redacted, so no key it holds is listed.
func TestDiff_ComparesASensitiveRemainFieldWhole(t *testing.T) {
	vault := func(paths map[string]string) *configtest.RemainConfig {
		cfg := &configtest.RemainConfig{Vault: &configtest.RemainSecrets{Addr: "a", Paths: paths}}
		return cfg
	}
	changes, err := Diff(vault(map[string]string{"prod_db": "s1"}), vault(map[string]string{"prod_db": "s2", "kv": "s3"}))
	require.NoError(t, err)
	require.Equal(t, []string{"vault[*]"}, changeKeys(changes))
	c := changes[0]
	assert.False(t, c.Structural)
	assert.Equal(t, Value{Present: true, Type: "map[string]string", Text: redact.Placeholder, Redacted: true}, c.Old)
	assert.Equal(t, Value{Present: true, Type: "map[string]string", Text: redact.Placeholder, Redacted: true}, c.New)
	assert.Equal(t, "vault[*]", c.Field.Path)
	assert.True(t, c.Field.Sensitive)
	assert.Equal(t, reflect.TypeFor[map[string]string](), c.Field.Type)

	changes, err = Diff(vault(nil), vault(map[string]string{}))
	require.NoError(t, err)
	assert.Empty(t, changes, "a remain field collecting nothing has no value, nil or empty")

	changes, err = Diff(&configtest.RemainConfig{}, vault(map[string]string{"prod_db": "s1"}))
	require.NoError(t, err)
	require.Equal(t, []string{"vault", "vault.addr", "vault[*]"}, changeKeys(changes))
	assert.True(t, changes[2].Structural)
	assert.False(t, changes[2].Old.Present)
	assert.Equal(t, redact.Placeholder, changes[2].New.Text)

	// A remain field beneath a sensitive section is sensitive too.
	changes, err = Diff(
		&configtest.RemainConfig{Locked: configtest.RemainLabels{Team: "a", Values: map[string]string{"k": "one"}}},
		&configtest.RemainConfig{Locked: configtest.RemainLabels{Team: "b", Values: map[string]string{"k": "two"}}},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"locked.team", "locked[*]"}, changeKeys(changes))
	assert.Equal(t, redact.Placeholder, changes[1].New.Text)
	assert.Equal(t, "locked[*]", changes[1].Field.Path)

	f, err := FieldFor[configtest.RemainConfig]("vault[*]")
	require.NoError(t, err)
	assert.Equal(t, c.Field, f, "the change's key resolves to its field")
}

// The koanf:"-" fields of a typed section a remain field collects are kept
// through the merge, as any section's are.
func TestLoad_KeepsTheUnkeyedFieldsOfASectionARemainFieldCollects(t *testing.T) {
	type item struct {
		Port  int    `koanf:"port"`
		State string `koanf:"-"`
	}
	type cfg struct {
		Items map[string]item `koanf:",remain"`
	}
	got, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"x": item{Port: 1, State: "kept"}}))
	require.NoError(t, err)
	assert.Equal(t, item{Port: 1, State: "kept"}, got.Items["x"])
}

// A remain key a higher source also sets is a shadowed input at its key; one
// a sensitive remain field collects is named only by its section.
func TestShadow_NamesTheKeysARemainFieldCollects(t *testing.T) {
	low := map[string]any{"plugins": map[string]any{"foo": 1}, "vault": map[string]any{"prod_db": "s1"}}
	high := map[string]any{"plugins": map[string]any{"foo": 2}, "vault": map[string]any{"prod_db": "s2"}}
	snap, err := LoadSnapshot[configtest.RemainConfig](t.Context(),
		WithBaseProvider(confmap.Provider(low, ""), nil),
		WithOverrideProvider(confmap.Provider(high, ""), nil),
		WithSkipValidation())
	require.NoError(t, err)
	var keys []string
	for _, s := range snap.Shadowed {
		keys = append(keys, s.Key)
	}
	assert.Equal(t, []string{"plugins.foo", "vault"}, keys)
	assert.NotContains(t, strings.Join(keys, " "), "prod_db")
}
