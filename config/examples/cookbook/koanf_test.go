package cookbook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
)

// config's Provider and Parser have koanf's method sets, neither more nor
// less, so a value of either package's interface is one of the other's.
var (
	_ config.Provider = koanf.Provider(nil)
	_ koanf.Provider  = config.Provider(nil)
	_ config.Parser   = koanf.Parser(nil)
	_ koanf.Parser    = config.Parser(nil)
)

type koanfConfig struct {
	Name string `config:"name" default:"app"`
	DB   struct {
		Host string `config:"host" default:"localhost"`
		Port int    `config:"port" default:"5432"`
	} `config:"db"`
}

func writeConfig(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	err := os.WriteFile(path, []byte(content), 0o600)
	require.NoError(t, err)
	return path
}

// koanf's file provider returns bytes, which the parser given with it reads,
// at either provider layer.
func TestKoanf_FileProvider(t *testing.T) {
	base := file.Provider(writeConfig(t, "base", "name: base\ndb: {host: base, port: 1}\n"))
	override := file.Provider(writeConfig(t, "override", "db: {port: 2}\n"))
	got, err := config.Load[koanfConfig](t.Context(),
		config.WithBaseProvider(base, yaml.Parser()),
		config.WithRequiredFile(writeConfig(t, "config.yaml", "db: {host: file, port: 3}\n")),
		config.WithOverrideProvider(override, yaml.Parser()))
	require.NoError(t, err)
	assert.Equal(t, "base", got.Name)
	assert.Equal(t, "file", got.DB.Host)
	assert.Equal(t, 2, got.DB.Port)
}

// koanf's confmap provider returns keys, nested or split on its delimiter,
// and takes no parser.
func TestKoanf_ConfmapProvider(t *testing.T) {
	base := confmap.Provider(map[string]any{"name": "base", "db": map[string]any{"host": "base", "port": 1}}, "")
	override := confmap.Provider(map[string]any{"db.port": 2}, ".")
	got, err := config.Load[koanfConfig](t.Context(),
		config.WithBaseProvider(base, nil),
		config.WithRequiredFile(writeConfig(t, "config.yaml", "db: {host: file, port: 3}\n")),
		config.WithOverrideProvider(override, nil))
	require.NoError(t, err)
	assert.Equal(t, "base", got.Name)
	assert.Equal(t, "file", got.DB.Host)
	assert.Equal(t, 2, got.DB.Port)
}

// koanf's YAML parser reads the config files of the suffix it is given, and
// a document it refuses fails the load with the line at fault.
func TestKoanf_YAMLParser(t *testing.T) {
	parser := config.WithFileParser(".conf", yaml.Parser())
	got, err := config.Load[koanfConfig](t.Context(), parser,
		config.WithRequiredFile(writeConfig(t, "app.conf", "name: api\ndb: {port: 2}\n")))
	require.NoError(t, err)
	assert.Equal(t, "api", got.Name)
	assert.Equal(t, "localhost", got.DB.Host)
	assert.Equal(t, 2, got.DB.Port)

	_, err = config.Load[koanfConfig](t.Context(), parser,
		config.WithRequiredFile(writeConfig(t, "app.conf", "name: api\ndb: [unclosed\n")))
	require.ErrorIs(t, err, config.ErrFileParse)
	var parseErr *config.ParseError
	require.ErrorAs(t, err, &parseErr)
	assert.Positive(t, parseErr.Line)
}

// exampleFile writes content to a config file in a new temporary directory
// and returns its path and a cleanup function.
func exampleFile(content string) (string, func()) {
	dir, err := os.MkdirTemp("", "cookbook-koanf")
	if err != nil {
		panic(err)
	}
	path := filepath.Join(dir, "config.yaml")
	err = os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		panic(err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	return path, cleanup
}

// Example_existingKoanfLoader keeps a koanf loader of its own and takes the
// reload lifecycle alone.
func Example_existingKoanfLoader() {
	type AppConfig struct {
		Rate int `koanf:"rate" config:"rate"`
	}
	path, cleanup := exampleFile("rate: 10\n")
	defer cleanup()
	ctx := context.Background()

	logger := slog.New(slog.DiscardHandler) // a service passes its own
	reloader, err := reload.NewFunc(ctx, func(context.Context) (*AppConfig, error) {
		k := koanf.New(".")
		err := k.Load(file.Provider(path), yaml.Parser())
		if err != nil {
			return nil, err
		}
		cfg := new(AppConfig)
		err = k.Unmarshal("", cfg)
		if err != nil {
			return nil, err
		}
		if cfg.Rate < 1 {
			err = errors.New("rate must be at least 1")
			return nil, err // return only a complete, valid config
		}
		return cfg, nil
	}, logger, reload.WithWatchedFiles(path), reload.WithFileWatch(0))
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() {
		stopErr := reloader.Stop(ctx)
		if stopErr != nil {
			fmt.Println(stopErr)
		}
	}()
	fmt.Println("rate:", reloader.Config().Rate)

	// Output:
	// rate: 10
}
