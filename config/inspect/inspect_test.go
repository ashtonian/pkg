package inspect

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

type appConfig struct {
	Port     int    `koanf:"port" default:"8080" validate:"min=1" desc:"HTTP listen port"`
	Name     string `koanf:"name" default:"api"`
	Password string `koanf:"password" sensitive:"true"`
}

func loadApp(t *testing.T) config.Snapshot[appConfig] {
	t.Helper()
	environ := func() []string {
		vars := []string{"APP_PORT=9000", "APP_PASSWORD=not-printed"}
		return vars
	}
	snap, err := config.LoadSnapshot[appConfig](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
	require.NoError(t, err)
	return snap
}

// assertSameOutput compares what a printer here wrote with what config's wrote.
func assertSameOutput(t *testing.T, want, got *bytes.Buffer) {
	t.Helper()
	assert.NotEmpty(t, got.String())
	assert.Equal(t, want.String(), got.String())
	assert.NotContains(t, got.String(), "not-printed")
}

func TestPrintRedacted(t *testing.T) {
	cfg := loadApp(t).Config
	var want, got bytes.Buffer
	options := []PrintOption{WithSortByName(), WithIncludeDescriptions(), WithFormat(FormatJSON)}
	require.NoError(t, config.PrintRedacted(cfg, append(options, WithWriter(&want))...))
	require.NoError(t, PrintRedacted(cfg, append(options, WithWriter(&got))...))
	assertSameOutput(t, &want, &got)
	require.ErrorIs(t, PrintRedacted(cfg, WithWriter(failingWriter{})), errWrite)
}

func TestPrintEnv(t *testing.T) {
	cfg := loadApp(t).Config
	var want, got bytes.Buffer
	require.NoError(t, config.PrintEnv(cfg, "APP_WORKER", config.WithFallbackEnvPrefixes("APP"), config.WithWriter(&want)))
	require.NoError(t, PrintEnv(cfg, "APP_WORKER", WithFallbackEnvPrefixes("APP"), WithWriter(&got)))
	assertSameOutput(t, &want, &got)
}

func TestPrintExplain(t *testing.T) {
	snap := loadApp(t)
	var want, got bytes.Buffer
	require.NoError(t, config.PrintExplain(snap, config.WithWriter(&want)))
	require.NoError(t, PrintExplain(snap.Config, snap.Provenance, WithWriter(&got)))
	assertSameOutput(t, &want, &got)
	require.Error(t, PrintExplain(snap.Config, nil), "no provenance")
}

func TestPrintUsage(t *testing.T) {
	flag := func(e UsageEntry) string {
		name := "--" + e.Key
		return name
	}
	var want, got bytes.Buffer
	require.NoError(t, config.PrintUsage[appConfig]("APP", config.WithFormat(config.FormatMarkdown), config.WithUsageColumn("Flag", flag), config.WithWriter(&want)))
	require.NoError(t, PrintUsage[appConfig]("APP", WithFormat(FormatMarkdown), WithUsageColumn("Flag", flag), WithWriter(&got)))
	assertSameOutput(t, &want, &got)
	assert.Contains(t, got.String(), "--port")
}

func TestPrintTemplate(t *testing.T) {
	var want, got bytes.Buffer
	require.NoError(t, config.PrintTemplate[appConfig]("APP", config.WithWriter(&want)))
	require.NoError(t, PrintTemplate[appConfig]("APP", WithWriter(&got)))
	assertSameOutput(t, &want, &got)
}

type failingWriter struct{}

var errWrite = errors.New("write")

func (failingWriter) Write([]byte) (int, error) { return 0, errWrite }

func TestDataFunctions(t *testing.T) {
	cfg := loadApp(t).Config

	entries, err := Usage[appConfig]("APP")
	require.NoError(t, err)
	wantEntries, err := config.Usage[appConfig]("APP")
	require.NoError(t, err)
	assert.Equal(t, wantEntries, entries)

	schema, err := JSONSchema[appConfig]("APP")
	require.NoError(t, err)
	wantSchema, err := config.JSONSchema[appConfig]("APP")
	require.NoError(t, err)
	assert.JSONEq(t, string(wantSchema), string(schema))
	assert.Contains(t, string(schema), JSONSchemaDraft)

	values, err := RedactedMapChecked(cfg)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"port": "9000", "name": "api", "password": "[REDACTED]"}, values)
	assert.Equal(t, values, RedactedMap(cfg))

	redacted, err := RedactedTreeChecked(cfg)
	require.NoError(t, err)
	assert.Equal(t, config.RedactedTree(cfg), redacted)
	assert.Equal(t, redacted, RedactedTree(cfg))

	tree, err := Tree(cfg)
	require.NoError(t, err)
	assert.Equal(t, "not-printed", tree["password"])
	keys, err := TreeFunc(cfg, func(key string, _ config.Field, _ any) any { return key })
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"port": "port", "name": "name", "password": "password"}, keys)
}
