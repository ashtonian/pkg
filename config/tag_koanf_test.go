package config_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/reload"
)

type koanfNamed struct {
	MaxConns int `koanf:"max_conns" default:"25"`
}

type koanfBase struct {
	Region string `config:"region"`
}

type koanfSquashed struct {
	koanfBase `koanf:",squash"`
}

// koanfSkipped's field would be a section named logger.
type koanfSkipped struct {
	Port   int          `config:"port"`
	Logger *slog.Logger `koanf:"-"`
}

type koanfRemain struct {
	Extra map[string]any `koanf:",remain"`
}

type koanfUnexported struct {
	Port int    `config:"port"`
	name string `koanf:"name"`
}

type koanfNested struct {
	Pools map[string][]koanfNamed `config:"pools"`
}

type bothTags struct {
	MaxConns int            `koanf:"max" config:"max_conns" default:"25"`
	Ignored  int            `koanf:"-" config:"ignored"`
	Extra    map[string]any `koanf:",remain" config:"-"`
}

func loadKoanfTag[T any](ctx context.Context) error {
	_, err := config.Load[T](ctx, config.WithSkipValidation())
	return err
}

// A field with a koanf tag alone would lose its key without a word, so every
// load of its type is refused, naming the field and the tag to write.
func TestKoanfTag_Refused(t *testing.T) {
	assert.Empty(t, koanfUnexported{}.name)
	for _, tt := range []struct {
		name string
		load func(context.Context) error
		want string
	}{
		{"a key", loadKoanfTag[koanfNamed], `field MaxConns of config_test.koanfNamed is tagged koanf:"max_conns", which config does not read; rename the tag to config:"max_conns"`},
		{"squash", loadKoanfTag[koanfSquashed], `rename the tag to config:",squash"`},
		{"skip", loadKoanfTag[koanfSkipped], `field Logger of config_test.koanfSkipped is tagged koanf:"-"`},
		{"remain", loadKoanfTag[koanfRemain], `rename the tag to config:",remain"`},
		{"an unexported field", loadKoanfTag[koanfUnexported], `field name of config_test.koanfUnexported is tagged koanf:"name"`},
		{"an element's field", loadKoanfTag[koanfNested], `field MaxConns of config_test.koanfNamed`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.load(t.Context())
			require.ErrorIs(t, err, config.ErrSchema)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// Decoding a map, the key catalog, the generators, printing and a reloader
// over another library's loader refuse it too.
func TestKoanfTag_RefusedEverywhere(t *testing.T) {
	_, err := config.Decode[koanfNamed](t.Context(), map[string]any{"maxconns": 1})
	require.ErrorIs(t, err, config.ErrSchema)
	_, err = config.FieldsChecked[koanfNamed]()
	require.ErrorIs(t, err, config.ErrSchema)
	_, err = inspect.JSONSchema[koanfNamed]()
	require.ErrorIs(t, err, config.ErrSchema)
	err = inspect.PrintRedacted(&koanfNamed{}, inspect.WithWriter(io.Discard))
	require.ErrorIs(t, err, config.ErrSchema)
	load := func(context.Context) (*koanfNamed, error) {
		cfg := new(koanfNamed)
		return cfg, nil
	}
	_, err = reload.NewFunc(t.Context(), load, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)
}

// A struct another library decodes too carries both tags, and config reads
// its own.
func TestKoanfTag_BesideAConfigTag(t *testing.T) {
	got, err := config.Decode[bothTags](t.Context(), map[string]any{"max_conns": 9, "ignored": 2})
	require.NoError(t, err)
	assert.Equal(t, bothTags{MaxConns: 9, Ignored: 2}, *got)
}
