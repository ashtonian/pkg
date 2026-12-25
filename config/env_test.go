package config

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A variable is ambiguous whenever two destinations share its name, wherever
// they come from: two static fields, a static field and a map entry, or two
// maps whose names prefix one another.
func TestLoad_EnvAmbiguityAcrossDestinations(t *testing.T) {
	type entry struct {
		Limit int `config:"limit"`
	}
	type db struct {
		Port int `config:"port"`
	}
	type cfg struct {
		DB        db               `config:"db"`
		DBPort    int              `config:"db_port"`
		Limits    map[string]entry `config:"limits"`
		LimitsPer map[string]entry `config:"limits_per"`
		Features  map[string]entry `config:"features"`
		Flags     map[string]bool  `config:"features_flags"`
	}
	for _, tt := range []struct {
		name, env string
		readings  []string
	}{
		{"static fields", "AMB_DB_PORT", []string{"db.port", "db_port"}},
		{"two maps", "AMB_LIMITS_PER_TENANT_LIMIT", []string{`limits["per_tenant"].limit`, `limits_per["tenant"].limit`}},
		{"map of structs and map of scalars", "AMB_FEATURES_FLAGS_X_LIMIT", []string{`features["flags_x"].limit`, `features_flags["x_limit"]`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.env, "7")
			_, err := Load[cfg](t.Context(), WithEnvPrefix("AMB"), WithSkipValidation())
			require.ErrorIs(t, err, ErrValidation)
			assert.Contains(t, err.Error(), tt.env)
			for _, r := range tt.readings {
				assert.Contains(t, err.Error(), r)
			}
		})
	}
}

// Unambiguous variables still reach every kind of destination, and a
// variable that fits no key is not loaded.
func TestLoad_EnvDestinations(t *testing.T) {
	type entry struct {
		MaxConns int `config:"max_conns"`
	}
	type cfg struct {
		MaxConns int               `config:"max_conns"`
		Pools    map[string]entry  `config:"pools"`
		Labels   map[string]string `config:"labels"`
		Extra    map[string]any    `config:"extra"`
	}
	t.Setenv("DEST_MAX_CONNS", "5")
	t.Setenv("DEST_POOLS_READ_REPLICA_MAX_CONNS", "8")
	t.Setenv("DEST_LABELS_TEAM_NAME", "core")
	t.Setenv("DEST_EXTRA_A_B", "c")
	got, err := Load[cfg](t.Context(), WithEnvPrefix("DEST"), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 5, got.MaxConns)
	assert.Equal(t, map[string]entry{"read_replica": {MaxConns: 8}}, got.Pools)
	assert.Equal(t, map[string]string{"team_name": "core"}, got.Labels, "a map key keeps its underscores")
	assert.Equal(t, map[string]any{"a_b": "c"}, got.Extra)
}

type emptyEnvConfig struct {
	Port    int               `config:"port" default:"8080"`
	Workers uint              `config:"workers" default:"4"`
	Ratio   float64           `config:"ratio" default:"0.5"`
	Debug   bool              `config:"debug" default:"true"`
	Timeout time.Duration     `config:"timeout" default:"30s"`
	Name    string            `config:"name" default:"svc"`
	Tags    []string          `config:"tags" default:"a,b"`
	Hosts   []string          `config:"hosts" default:"x;y" sep:";"`
	Labels  map[string]string `config:"labels" default:"team=core"`
	Routes  []string          `config:"routes" default:"[\"/\"]" format:"json"`
	Addr    netip.Addr        `config:"addr" default:"192.0.2.1"`
	Mode    fs.FileMode       `config:"mode" default:"0600"`
	Limit   *int              `config:"limit" default:"3"`
	Listen  int               `config:"listen" default:"80" env:"LISTEN"`
	Note    string            `config:"note"`
}

func loadEmptyEnv(t *testing.T, opts []Option, vars ...string) *emptyEnvConfig {
	t.Helper()
	opts = append(opts, WithEnvPrefix("APP"), WithEnviron(func() []string { return vars }))
	cfg, err := Load[emptyEnvConfig](t.Context(), opts...)
	require.NoError(t, err)
	return cfg
}

// An empty variable is not set, whatever the type of the field it names: a
// default stays, and so does a file's value.
func TestLoad_EmptyVariableIsNotSet(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, `
port: 9000
workers: 8
ratio: 0.25
debug: false
timeout: 10s
name: api
tags: [c]
hosts: [z]
labels: {team: edge}
routes: [/api]
addr: 192.0.2.7
mode: "0640"
limit: 5
listen: 81
note: hello
`)
	defaults, fromFile := loadEmptyEnv(t, nil), loadEmptyEnv(t, []Option{WithFile(file)})
	require.Equal(t, 8080, defaults.Port)
	require.Equal(t, 9000, fromFile.Port)

	for _, name := range []string{
		"APP_PORT", "APP_WORKERS", "APP_RATIO", "APP_DEBUG", "APP_TIMEOUT", "APP_NAME", "APP_TAGS", "APP_HOSTS",
		"APP_LABELS", "APP_LABELS_TEAM", "APP_ROUTES", "APP_ADDR", "APP_MODE", "APP_LIMIT", "APP_LISTEN", "LISTEN", "APP_NOTE",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, defaults, loadEmptyEnv(t, nil, name+"="), "the default stays")
			assert.Equal(t, fromFile, loadEmptyEnv(t, []Option{WithFile(file)}, name+"="), "the file's value stays")
		})
	}
	assert.Empty(t, defaults.Note, "a string with no default is empty, its variable set to nothing or not set")
}

// An empty variable leaves its key to the next name that reads it, and
// clashes with none.
func TestLoad_EmptyVariableHidesNoOther(t *testing.T) {
	type cfg struct {
		Port   int                `config:"port" default:"8080" env:"PORT,HTTP_PORT"`
		DBPort int                `config:"db_port"`
		DB     struct{ Port int } `config:"db"`
		Labels map[string]string  `config:"labels"`
	}
	for _, tt := range []struct {
		name string
		vars []string
		want cfg
	}{
		{"a wider prefix", []string{"APP_WORKER_PORT=", "APP_PORT=9000", "PORT=1"}, cfg{Port: 9000}},
		{"an env tag", []string{"APP_WORKER_PORT=", "APP_PORT=", "PORT=", "HTTP_PORT=81"}, cfg{Port: 81}},
		{"a repeated name", []string{"APP_PORT=", "APP_PORT=82"}, cfg{Port: 82}},
		{"a name two keys read", []string{"APP_DB_PORT="}, cfg{Port: 8080}},
		{"a whole map above an entry", []string{"APP_LABELS=", "APP_LABELS_TEAM=core"}, cfg{Port: 8080, Labels: map[string]string{"team": "core"}}},
		{"an entry beneath a whole map", []string{"APP_LABELS=team=core", "APP_LABELS_TEAM="}, cfg{Port: 8080, Labels: map[string]string{"team": "core"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Load[cfg](t.Context(), WithEnvPrefixes("APP_WORKER", "APP"), WithEnviron(func() []string { return tt.vars }))
			require.NoError(t, err)
			assert.Equal(t, tt.want, *got)
		})
	}
}

// An empty variable is no value's source, shadows nothing and is not an
// unknown name; the debug log is where an operator finds it.
func TestLoadSnapshot_EmptyVariableIsAbsent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "port: 9000\n")
	var logs bytes.Buffer
	snap, err := LoadSnapshot[emptyEnvConfig](t.Context(), WithFile(file), WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			vars := []string{"APP_PORT=", "APP_NAME=", "APP_PROT=", "LISTEN=", "OTHER="}
			return vars
		}),
		WithAllowUnknownKeys(),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	require.NoError(t, err)
	assert.Equal(t, fileInput(file), snap.Provenance["port"].Input)
	assert.Equal(t, SourceTag, snap.Provenance["name"].Input.Kind)
	assert.Empty(t, snap.Shadowed)
	assert.Nil(t, snap.UnknownKeys)

	var named []string
	for line := range bytes.Lines(logs.Bytes()) {
		var entry struct {
			Level, Msg string
			Names      []string
		}
		require.NoError(t, json.Unmarshal(line, &entry))
		assert.NotEqual(t, "environment variables under the prefix name no config key", entry.Msg)
		if entry.Msg == "environment variables are empty and set nothing" {
			assert.Equal(t, "DEBUG", entry.Level)
			named = append(named, entry.Names...)
		}
	}
	assert.Equal(t, []string{"APP_PORT", "APP_NAME", "APP_PROT", "LISTEN"}, named)
}

// Empty is a value a file can still set.
func TestLoad_FileSetsEmptyAndZero(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "name: \"\"\ntags: []\nport: 0\ndebug: false\n")
	got := loadEmptyEnv(t, []Option{WithFile(file)}, "APP_NAME=", "APP_TAGS=", "APP_PORT=")
	assert.Empty(t, got.Name)
	assert.Empty(t, got.Tags)
	assert.Zero(t, got.Port)
	assert.False(t, got.Debug)
}
