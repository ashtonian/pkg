package config

import (
	"path/filepath"
	"testing"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// koanf's providers and parsers, and values held as koanf's own interfaces,
// are this package's.
var (
	_ Provider = (*confmap.Confmap)(nil)
	_ Provider = (*file.File)(nil)
	_ Provider = koanf.Provider(nil)
	_ Parser   = (*yaml.YAML)(nil)
	_ Parser   = koanf.Parser(nil)
)

func TestLoad_TakesKoanfProvidersAndParsers(t *testing.T) {
	type cfg struct {
		Host string `koanf:"host"`
		Port int    `koanf:"port"`
		Name string `koanf:"name"`
	}
	dir := t.TempDir()
	provided, parsed := filepath.Join(dir, "provided"), filepath.Join(dir, "config.conf")
	configtest.WriteFile(t, provided, "host: provider\nport: 1\n")
	configtest.WriteFile(t, parsed, "port: 2\n")

	var (
		bytesProvider koanf.Provider = file.Provider(provided)
		mapProvider   koanf.Provider = confmap.Provider(map[string]any{"name": "override"}, ".")
		parser        koanf.Parser   = yaml.Parser()
	)
	got, err := Load[cfg](t.Context(),
		WithBaseProvider(bytesProvider, parser),
		WithFileParser(".conf", parser),
		WithRequiredFile(parsed),
		WithOverrideProvider(mapProvider, nil))
	require.NoError(t, err)
	assert.Equal(t, cfg{Host: "provider", Port: 2, Name: "override"}, *got)
}
