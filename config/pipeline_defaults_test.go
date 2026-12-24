package config

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// A Validatable's Validate runs after the validator, on the config the
// post-load hooks produced; its error is ErrValidation with it as the cause.
func TestValidation_RootValidate(t *testing.T) {
	load := func(opts ...Option) error {
		_, err := Load[configtest.RangeConfig](t.Context(), opts...)
		return err
	}
	err := load(WithDefaults(map[string]any{"min": 5, "max": 1}))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, err, configtest.ErrMinMax)
	assert.Contains(t, err.Error(), "min must not exceed max")

	// The tag validator reports first.
	err = load(WithDefaults(map[string]any{"min": -1, "max": -5}))
	require.ErrorIs(t, err, ErrValidation)
	require.NotErrorIs(t, err, configtest.ErrMinMax)

	// Post-load normalization happens before Validate.
	err = load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithPostLoad(func(_ context.Context, c *configtest.RangeConfig) error {
		c.Max = c.Min
		return nil
	}))
	require.NoError(t, err)

	// A custom validator replaces the tag rules, not Validate; skipping
	// validation skips both.
	err = load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithValidator(nopValidator{}))
	require.ErrorIs(t, err, configtest.ErrMinMax)
	require.NoError(t, load(WithDefaults(map[string]any{"min": 5, "max": 1}), WithSkipValidation()))
}

type nopValidator struct{}

func (nopValidator) Struct(any) error { return nil }

func TestNewMapProvider(t *testing.T) {
	type cfg struct {
		DB struct {
			Host string `config:"host"`
			Port int    `config:"port"`
		} `config:"db"`
	}
	rows := map[string]any{"db.host": "a", "db.port": 1}
	var seen context.Context
	src, err := NewMapProvider(func(ctx context.Context) (map[string]any, error) {
		seen = ctx
		return rows, nil
	}, ".")
	require.NoError(t, err)

	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "load")
	got, err := Load[cfg](ctx, WithBaseProvider(src, nil))
	require.NoError(t, err)
	assert.Equal(t, "a", got.DB.Host)
	assert.Equal(t, "load", seen.Value(key{}), "read sees the load's context")

	rows["db.host"] = "b" // read afresh on every load
	got, err = Load[cfg](t.Context(), WithBaseProvider(src, nil))
	require.NoError(t, err)
	assert.Equal(t, "b", got.DB.Host)

	for _, bad := range []map[string]any{
		{"db": "x", "db.host": "y"},
		{"db.": "x"},
		{"db..host": "x"},
		{"db": "x", "db-x": "y", "db.host": "z"},
	} {
		p, providerErr := NewMapProvider(func(context.Context) (map[string]any, error) { return bad, nil }, ".")
		require.NoError(t, providerErr)
		_, providerErr = Load[cfg](t.Context(), WithBaseProvider(p, nil), WithAllowUnknownKeys())
		require.ErrorIs(t, providerErr, ErrSource, "%v", bad)
	}

	nested, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"db": map[string]any{"port": 5}}
		return entries, nil
	}, "")
	require.NoError(t, err)
	got, err = Load[cfg](t.Context(), WithBaseProvider(nested, nil))
	require.NoError(t, err)
	assert.Equal(t, 5, got.DB.Port)

	empty, err := NewMapProvider(func(context.Context) (map[string]any, error) { return nil, nil }, ".")
	require.NoError(t, err)
	_, err = Load[cfg](t.Context(), WithBaseProvider(empty, nil))
	require.NoError(t, err)

	failing, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		storeDownErr := errors.New("store down")
		return nil, storeDownErr
	}, ".")
	require.NoError(t, err)
	_, err = Load[cfg](t.Context(), WithBaseProvider(failing, nil))
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "store down")

	_, err = NewMapProvider(nil, ".")
	require.Error(t, err)
	_, err = NewMapProvider(func(context.Context) (map[string]any, error) { return nil, nil }, "/")
	require.Error(t, err)
}

// What read returns is copied: a load cannot change the caller's map.
func TestNewMapProvider_CopiesWhatReadReturns(t *testing.T) {
	tags := []any{"a"}
	src, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		tagses := map[string]any{"tags": tags}
		return tagses, nil
	}, "")
	require.NoError(t, err)
	m, err := src.ReadContext(t.Context())
	require.NoError(t, err)
	m["tags"].([]any)[0] = "changed"
	assert.Equal(t, "a", tags[0])
	_, err = src.ReadBytes()
	require.Error(t, err)
}
