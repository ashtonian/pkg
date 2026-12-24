package config_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type aliasCfg struct {
	DB struct {
		MaxConns int `config:"max_conns" alias:"maxconns,max_connections"`
	} `config:"db" alias:"database"`
	Items []struct {
		Port int `config:"port" alias:"listen"`
	} `config:"items"`
}

// A key an alias names sets its field, in any section and in list
// elements, and the load warns that it should be renamed.
func TestAlias_ReadsFormerKeysAndWarns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "database:\n  Max_Connections: 50\nitems:\n  - listen: 80\n")
	var logs bytes.Buffer
	got, err := config.Load[aliasCfg](t.Context(), config.WithFile(file), config.WithSkipValidation(),
		config.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	require.NoError(t, err)
	assert.Equal(t, 50, got.DB.MaxConns)
	require.Len(t, got.Items, 1)
	assert.Equal(t, 80, got.Items[0].Port)
	assert.Contains(t, logs.String(), "set under a former name")
	assert.Contains(t, logs.String(), "database (now db) in config file "+file)
	assert.Contains(t, logs.String(), "db.Max_Connections (now db.max_conns)")
	assert.Contains(t, logs.String(), "items[0].listen (now items[0].port)")
}

// Sources merge after the rewrite, so the current key in a later source
// wins over an alias in an earlier one; one source setting both fails.
func TestAlias_PrecedenceAndConflicts(t *testing.T) {
	dir := t.TempDir()
	old, current := filepath.Join(dir, "old.yaml"), filepath.Join(dir, "new.yaml")
	configtest.WriteFile(t, old, "db:\n  maxconns: 10\n")
	configtest.WriteFile(t, current, "db:\n  max_conns: 20\n")
	got, err := config.Load[aliasCfg](t.Context(), config.WithFiles(old, current), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 20, got.DB.MaxConns)

	both := filepath.Join(dir, "both.yaml")
	configtest.WriteFile(t, both, "db:\n  maxconns: 10\n  max_conns: 20\n")
	_, err = config.Load[aliasCfg](t.Context(), config.WithFile(both), config.WithSkipValidation())
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "keys spelled two ways set one key: db.max_conns")
}

// An alias the key grammar cannot hold, or one that collides with a key or
// another alias, is refused before anything loads.
func TestAlias_Refused(t *testing.T) {
	type collides struct {
		A int `config:"a" alias:"b"`
		B int `config:"b"`
	}
	_, err := config.Load[collides](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `field B of config_test.collides uses the name "b", which is an alias of field A`)

	type shared struct {
		A int `config:"a" alias:"old"`
		B int `config:"b" alias:"old"`
	}
	_, err = config.Load[shared](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `fields A and B of config_test.shared both have the alias "old"`)

	type Inner struct {
		X int `config:"x"`
	}
	type squashed struct {
		Inner `config:",squash" alias:"old"`
	}
	_, err = config.Load[squashed](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "is squashed")

	type bad struct {
		A int `config:"a" alias:"x.y"`
	}
	_, err = config.Load[bad](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `alias "x.y"`)
}

// The JSON Schema accepts an alias, marked deprecated, so an editor does not
// reject a file the loader reads.
func TestAlias_JSONSchemaListsDeprecatedNames(t *testing.T) {
	raw, err := inspect.JSONSchema[aliasCfg]()
	require.NoError(t, err)
	var doc struct {
		Properties map[string]struct {
			Deprecated  bool   `json:"deprecated"`
			Description string `json:"description"`
			Properties  map[string]struct {
				Deprecated bool `json:"deprecated"`
			} `json:"properties"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.False(t, doc.Properties["db"].Deprecated)
	assert.True(t, doc.Properties["database"].Deprecated)
	assert.Equal(t, "Renamed to db.", doc.Properties["database"].Description)
	assert.True(t, doc.Properties["db"].Properties["maxconns"].Deprecated)
	assert.True(t, doc.Properties["db"].Properties["max_connections"].Deprecated)
}
