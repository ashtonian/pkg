package config

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type loggedConfig struct {
	Port    int    `config:"port" default:"8080" alias:"listen"`
	Name    string `config:"name"`
	Tenants map[string]struct {
		Token string `config:"token" alias:"api_token"`
	} `config:"tenants" sensitive:"true" alias:"customers"`
}

func loggedOptions(t *testing.T) []Option {
	t.Helper()
	file := configtest.WriteYAML(t, "listen: 81\ncustomers: {acme: {api_token: s3cret}}\n")
	environ := func() []string {
		vars := []string{"APP_PORT=82", "APP_NAME=", "APP_PROT=1"}
		return vars
	}
	opts := []Option{WithFile(file), WithEnvPrefix("APP"), WithEnviron(environ), WithAllowUnknownKeys(), WithSkipValidation()}
	return opts
}

// levels is each message logged to buf with its level.
func levels(t *testing.T, buf *bytes.Buffer) map[string]string {
	t.Helper()
	seen := map[string]string{}
	decoder := json.NewDecoder(buf)
	for decoder.More() {
		var line struct{ Level, Msg string }
		require.NoError(t, decoder.Decode(&line))
		seen[line.Msg] = line.Level
	}
	return seen
}

// A load writes each of its lines to the logger it was given, and to nothing
// when given none, or a nil one.
func TestWithLogger(t *testing.T) {
	opts := loggedOptions(t)
	var given, byDefault bytes.Buffer
	debug := &slog.HandlerOptions{Level: slog.LevelDebug}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&byDefault, debug)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, silent := range [][]Option{opts, append(opts[:len(opts):len(opts)], WithLogger(nil))} {
		_, err := LoadSnapshot[loggedConfig](t.Context(), silent...)
		require.NoError(t, err)
	}
	logger := slog.New(slog.NewJSONHandler(&given, debug))
	_, err := LoadSnapshot[loggedConfig](t.Context(), append(opts, WithLogger(logger))...)
	require.NoError(t, err)

	assert.NotContains(t, given.String(), "s3cret")
	assert.NotContains(t, given.String(), "acme", "an entry's name is part of the sensitive value")
	assert.Equal(t, map[string]string{
		"config sources loaded":                                     "DEBUG",
		"environment variables are empty and set nothing":           "DEBUG",
		"environment variables under the prefix name no config key": "DEBUG",
		"config inputs a higher-precedence source outranks":         "DEBUG",
		"config keys set under a former name; rename them":          "WARN",
	}, levels(t, &given))
	assert.Empty(t, byDefault.String())
}

// panickingSource panics when read.
func panickingSource(context.Context) (map[string]any, error) {
	panic("no response")
}

// The stack of a source that panics needs a logger; the error does not.
func TestWithLogger_SourcePanic(t *testing.T) {
	source, err := NewMapProvider(panickingSource, "")
	require.NoError(t, err)
	var logs bytes.Buffer
	_, silentErr := Load[loggedConfig](t.Context(), WithBaseProvider(source, nil))
	_, loggedErr := Load[loggedConfig](t.Context(), WithBaseProvider(source, nil),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	require.ErrorIs(t, silentErr, ErrSource)
	require.EqualError(t, loggedErr, silentErr.Error())
	assert.Equal(t, map[string]string{"config source panicked": "ERROR"}, levels(t, &logs))
}

// A snapshot lists the keys set under a former name, sorted, each with the
// source that set it, and withholds the names inside a sensitive value.
func TestSnapshot_FormerKeys(t *testing.T) {
	opts := loggedOptions(t)
	snap, err := LoadSnapshot[loggedConfig](t.Context(), opts...)
	require.NoError(t, err)
	require.Len(t, snap.FormerKeys, 3)
	source := snap.FormerKeys[0].Source
	assert.Contains(t, source, "config file ")
	assert.Equal(t, []FormerKey{
		{Key: "port", Former: "listen", Source: source},
		{Key: "tenants", Former: "", Source: source},
		{Key: "tenants", Former: "customers", Source: source},
	}, snap.FormerKeys)
	assert.Equal(t, "listen (now port) in "+source, snap.FormerKeys[0].String())
	assert.Equal(t, "tenants (sensitive contents) in "+source, snap.FormerKeys[1].String())

	encoded, err := json.Marshal(snap.FormerKeys[:2])
	require.NoError(t, err)
	quoted, err := json.Marshal(source)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"key":"port","former":"listen","source":`+string(quoted)+`},{"key":"tenants","source":`+string(quoted)+`}]`, string(encoded))

	clean, err := LoadSnapshot[loggedConfig](t.Context(), WithDefaults(map[string]any{"port": 1}), WithSkipValidation())
	require.NoError(t, err)
	assert.Empty(t, clean.FormerKeys)
}
