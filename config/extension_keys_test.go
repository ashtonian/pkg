package config

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type ownExtensionCfg struct {
	Port   int    `config:"port"`
	Tenant string `config:"x-tenant" alias:"x-org"`
}

type aliasExtensionCfg struct {
	Port   int    `config:"port"`
	Tenant string `config:"tenant" alias:"X-Tenant"`
}

type remainExtensionCfg struct {
	Port int            `config:"port"`
	Rest map[string]int `config:",remain"`
}

// A top-level x- key is the file's own: the holder of an anchor loads
// without a field, and no report names it.
func TestExtensionKeys_HoldAnchors(t *testing.T) {
	const body = "x-db: &db\n  host: db.example.com\n  port: 1\nprimary: *db\nreplica:\n  <<: *db\n  port: 2\nx-owner.team: ops\nx-empty:\n"
	path := configtest.WriteYAML(t, body)
	var reported []UnknownKey
	report := WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
		reported = append(reported, unknown.Keys...)
		return nil
	})
	want := yamlConfig{Port: 8080, Primary: yamlDatabase{Host: "db.example.com", Port: 1}, Replica: yamlDatabase{Host: "db.example.com", Port: 2}}
	for name, opts := range map[string][]Option{"strict": nil, "reporting": {report}} {
		t.Run(name, func(t *testing.T) {
			snap, err := LoadSnapshot[yamlConfig](t.Context(), append(opts, WithRequiredFile(path))...)
			require.NoError(t, err)
			assert.Equal(t, want, *snap.Config)
			assert.Nil(t, snap.UnknownKeys)
		})
	}
	assert.Empty(t, reported)
}

func TestExtensionKeys_StayUnknown(t *testing.T) {
	key := func(k, suggestion string) []UnknownKey {
		keys := []UnknownKey{{Key: k, Suggestion: suggestion}}
		return keys
	}
	load := func(data map[string]any) func(context.Context) error {
		run := func(ctx context.Context) error {
			_, err := Decode[yamlConfig](ctx, data)
			return err
		}
		return run
	}
	for name, tc := range map[string]struct {
		load func(context.Context) error
		want []UnknownKey
	}{
		"below the top level": {load(map[string]any{"primary": map[string]any{"x-host": "a"}}), key("primary.x-host", "")},
		"in upper case":       {load(map[string]any{"X-Db": 1}), key("X-Db", "")},
		"without the dash":    {load(map[string]any{"xdb": 1}), key("xdb", "")},
		"misspelling a field": {func(ctx context.Context) error {
			_, err := Decode[ownExtensionCfg](ctx, map[string]any{"x-tenent": "a"})
			return err
		}, key("x-tenent", "x-tenant")},
		"beside an alias": {func(ctx context.Context) error {
			_, err := Decode[aliasExtensionCfg](ctx, map[string]any{"x-tenent": "a"})
			return err
		}, key("x-tenent", "")},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.load(t.Context())
			require.ErrorIs(t, err, ErrValidation)
			var unknown *UnknownKeysError
			require.ErrorAs(t, err, &unknown)
			assert.Equal(t, tc.want, unknown.Keys)
		})
	}
}

// A field whose key begins with x- is a setting, and a remain field takes
// every key it did.
func TestExtensionKeys_FieldsWin(t *testing.T) {
	own, err := Decode[ownExtensionCfg](t.Context(), map[string]any{"x-tenant": "a"})
	require.NoError(t, err)
	assert.Equal(t, "a", own.Tenant)
	aliased, err := Decode[aliasExtensionCfg](t.Context(), map[string]any{"x-tenant": "a"})
	require.NoError(t, err)
	assert.Equal(t, "a", aliased.Tenant)
	rest, err := Decode[remainExtensionCfg](t.Context(), map[string]any{"x-db": 1})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"x-db": 1}, rest.Rest)
}

// An entry source's x- entries are dropped before any report, one whose key
// does not parse is refused as before, and an x- key is no setting to check.
func TestExtensionKeys_Entries(t *testing.T) {
	load := func(entries map[string]any) (*yamlConfig, []UnknownKey, error) {
		var reported []UnknownKey
		report := WithUnknownEntries(func(_ context.Context, unknown []UnknownKey) error {
			reported = append(reported, unknown...)
			return nil
		})
		cfg, err := Load[yamlConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(entries), report))
		return cfg, reported, err
	}
	cfg, reported, err := load(map[string]any{"port": 1, "x-db": 1, "x-db.host": "a", "legacy": 1})
	require.NoError(t, err)
	assert.Equal(t, 1, cfg.Port)
	assert.Equal(t, []UnknownKey{{Key: "legacy"}}, reported)

	_, _, err = load(map[string]any{"x-db[": 1})
	require.Error(t, err)

	err = CheckKey[yamlConfig](t.Context(), "x-db", 1)
	require.ErrorIs(t, err, ErrKey)
}
