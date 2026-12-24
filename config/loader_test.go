package config

import (
	"crypto/sha256"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type loaderCfg struct {
	LogLevel string `config:"log_level"`
	Workers  int    `config:"workers" default:"2"`
}

func TestLoader_ReadsNothingUntilLoad(t *testing.T) {
	dir := t.TempDir()
	base, local := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "local.yaml")
	configtest.WriteFile(t, base, "workers: [\n")
	logger := slog.New(slog.DiscardHandler)
	opts := []Option{WithFile(base), WithFile(local), WithLogger(logger)}

	loader := NewLoader[loaderCfg](opts...)
	opts[0] = WithFile("elsewhere.yaml")
	assert.Equal(t, []string{base, local}, loader.Files(), "in merge order, missing or not")
	assert.Same(t, logger, loader.Logger())

	loader.Files()[0] = "changed"
	assert.Equal(t, []string{base, local}, loader.Files(), "each call returns its own list")

	_, err := loader.Load(t.Context())
	require.ErrorIs(t, err, ErrFileParse, "the options given to NewLoader, not the caller's slice as it is now")
	assert.Nil(t, NewLoader[loaderCfg]().Logger())
}

func TestLoader_LoadMatchesLoadSnapshot(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\nworker: 4\n")
	env := configtest.NewEnvironment("APP_LOG_LEVEL=warn")
	opts := []Option{WithFile(file), WithEnvPrefix("APP"), WithEnviron(env.Environ), WithLogger(slog.New(slog.DiscardHandler)),
		WithAllowUnknownKeys()}

	want, err := LoadSnapshot[loaderCfg](t.Context(), opts...)
	require.NoError(t, err)
	require.NotEmpty(t, want.Shadowed)
	require.NotNil(t, want.UnknownKeys)
	want.Provenance = nil

	loaded, err := NewLoader[loaderCfg](opts...).Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, loaded.Snapshot)
	assert.Nil(t, loaded.ShadowedChanges, "a first load has nothing to compare with")
}

func TestLoader_WithProvenanceRecordsOriginsOnEveryLoad(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\n")
	loader := NewLoader[loaderCfg](WithFile(file), WithProvenance())
	first, err := loader.Load(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Source{Kind: SourceFile, Name: file}, first.Snapshot.Provenance["log_level"].Input)

	configtest.WriteFile(t, file, "workers: 4\n")
	second, err := first.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Source{Kind: SourceFile, Name: file}, second.Snapshot.Provenance["workers"].Input)
	assert.Equal(t, SourceZero, second.Snapshot.Provenance["log_level"].Input.Kind)
}

// A caller that rejects a reload reloads the load it kept, and sees again
// everything that changed since.
func TestLoaded_ReloadComparesWithTheLoadItIsCalledOn(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\n")
	env := configtest.NewEnvironment("APP_LOG_LEVEL=warn")
	loader := NewLoader[loaderCfg](WithFile(file), WithEnvPrefix("APP"), WithEnviron(env.Environ))
	first, err := loader.Load(t.Context())
	require.NoError(t, err)

	same, err := first.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, same.ShadowedChanges)

	configtest.WriteFile(t, file, "log_level: debug\nworkers: 8\n")
	want := []Shadow{{Key: "log_level", Source: fileInput(file), By: envSource("APP_LOG_LEVEL", "APP")}}
	for range 2 {
		second, reloadErr := first.Reload(t.Context())
		require.NoError(t, reloadErr)
		assert.Equal(t, want, second.ShadowedChanges)
		assert.Equal(t, &loaderCfg{LogLevel: "warn", Workers: 8}, second.Snapshot.Config)

		third, reloadErr := second.Reload(t.Context())
		require.NoError(t, reloadErr)
		assert.Empty(t, third.ShadowedChanges, "nothing changed since the second load")
	}
	assert.Equal(t, 2, first.Snapshot.Config.Workers, "a reload leaves the earlier load as it was")
}

func TestLoaded_ReloadRequiresTheFilesItRead(t *testing.T) {
	dir := t.TempDir()
	base, local := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "local.yaml")
	configtest.WriteFile(t, base, "workers: 4\n")
	loader := NewLoader[loaderCfg](WithFile(base), WithFile(local))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	require.NoError(t, os.Remove(base))
	_, err = loaded.Reload(t.Context())
	require.ErrorIs(t, err, ErrFileRead)
	require.ErrorContains(t, err, base)

	fresh, err := loader.Load(t.Context())
	require.NoError(t, err, "a first load requires no optional file")
	assert.Equal(t, 2, fresh.Snapshot.Config.Workers)
}

func TestLoaded_FileDigestIsOfTheBytesParsed(t *testing.T) {
	dir := t.TempDir()
	base, local := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "local.yaml")
	configtest.WriteFile(t, base, "workers: 4\n")
	loaded, err := NewLoader[loaderCfg](WithFile(base), WithFile(local)).Load(t.Context())
	require.NoError(t, err)
	configtest.WriteFile(t, base, "workers: 8\n")

	digest, read := loaded.FileDigest(base)
	assert.True(t, read)
	assert.Equal(t, sha256.Sum256([]byte("workers: 4\n")), digest)

	_, read = loaded.FileDigest(local)
	assert.False(t, read, "an optional file that was not there")
}

func TestLoaded_NotFromALoader(t *testing.T) {
	_, err := new(Loaded[loaderCfg]).Reload(t.Context())
	require.ErrorIs(t, err, ErrOption)

	loaded, err := new(Loader[loaderCfg]).Load(t.Context())
	require.NoError(t, err, "a zero Loader has no options: it loads the defaults")
	again, err := loaded.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, &loaderCfg{Workers: 2}, again.Snapshot.Config)
	assert.Empty(t, again.ShadowedChanges)
}

func TestFilePaths_Empty(t *testing.T) {
	paths := buildOptions(nil).filePaths()
	if len(paths) != 0 {
		t.Errorf("expected empty paths, got %v", paths)
	}
}

func TestFilePaths_ExtractsAllPaths(t *testing.T) {
	opts := []Option{
		WithFile("/a.yaml"),
		WithRequiredFile("/b.yaml"),
		WithFiles("/c.yaml", "/d.yaml"),
	}
	paths := buildOptions(opts).filePaths()
	if len(paths) != 4 {
		t.Fatalf("expected 4 paths, got %d: %v", len(paths), paths)
	}
	expected := []string{"/a.yaml", "/b.yaml", "/c.yaml", "/d.yaml"}
	for i, want := range expected {
		if paths[i] != want {
			t.Errorf("paths[%d] = %q, want %q", i, paths[i], want)
		}
	}
}
