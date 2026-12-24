package config_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// squashedRest holds a remain map inside an unexported squashed struct,
// which decoding fills as it fills any squashed struct.
type squashedRest struct {
	Rest map[string]any `config:",remain"`
}

type squashedRestItem struct {
	squashedRest `config:",squash"`
	Port         int `config:"port"`
}

type squashedRestCfg struct {
	Items []squashedRestItem `config:"items"`
}

// The keys a remain map inside an unexported squashed struct collects are
// accepted everywhere decoding accepts them: in a load, in the JSON Schema,
// and inside an entry a source's report withholds.
func TestStrictKeys_RemainInUnexportedSquashedStruct(t *testing.T) {
	got, err := config.Load[squashedRestCfg](t.Context(), config.WithBaseProvider(configtest.MapSource{"items": []any{map[string]any{"port": 1, "future": true}}}, nil), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, true, got.Items[0].Rest["future"])

	item := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, jsonSchemaOf[squashedRestCfg](t), "items"))["items"].(map[string]any)
	assert.Equal(t, true, item["additionalProperties"])

	var rejected []config.KeyError
	_, err = config.Load[squashedRestCfg](t.Context(), config.WithBaseProvider(configtest.MapSource{"items": []any{map[string]any{"port": "bad", "future": true}}}, nil,
		config.WithInvalidEntries(func(_ context.Context, entries []config.KeyError) error { rejected = entries; return nil })), config.WithSkipValidation())
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "items", rejected[0].Key)
}

type privateRemainCfg struct {
	Name string `config:"name"`
	//lint:ignore U1000 an unexported remain field is what a load refuses
	extra map[string]any `config:",remain"`
}

type promotedRemain struct {
	Extra map[string]string `config:",remain"`
}

type promotedRemainCfg struct {
	promotedRemain `config:",squash"`
	Name           string `config:"name"`
}

// A remain field decoding cannot fill is refused before any source is read,
// by a load and by the JSON Schema alike, rather than advertised as taking
// every key and then panicking when one arrives.
func TestRemain_DestinationDecodingCannotFillIsRefused(t *testing.T) {
	read := 0
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		read++
		values := map[string]any{"name": "x", "other": 1}
		return values, nil
	}, "")
	require.NoError(t, err)
	_, err = config.Load[privateRemainCfg](t.Context(), config.WithBaseProvider(src, nil))
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `field extra of config_test.privateRemainCfg is tagged config:",remain", but decoding cannot set an unexported field`)
	assert.Zero(t, read)
	_, err = config.Decode[privateRemainCfg](t.Context(), map[string]any{"name": "x", "other": 1})
	require.ErrorIs(t, err, config.ErrSchema)
	_, schemaErr := inspect.JSONSchema[privateRemainCfg]()
	require.ErrorIs(t, schemaErr, config.ErrSchema)
	assert.Equal(t, err.Error(), "loading config: "+schemaErr.Error())

	type twice struct {
		promotedRemain `config:",squash"`
		More           map[string]any `config:",remain"`
	}
	type notMap struct {
		Rest string `config:",remain"`
	}
	type intKeys struct {
		Rest map[int]any `config:",remain"`
	}
	type pointer struct {
		Rest *map[string]any `config:",remain"`
	}
	type squashed struct {
		promotedRemain `config:",squash,remain"`
	}
	for name, load := range map[string]func() error{
		"two remain fields": func() error { _, err := config.Decode[twice](t.Context(), nil); return err },
		"not a map":         func() error { _, err := config.Decode[notMap](t.Context(), nil); return err },
		"keyed by ints":     func() error { _, err := config.Decode[intKeys](t.Context(), nil); return err },
		"map pointer":       func() error { _, err := config.Decode[pointer](t.Context(), nil); return err },
		"squash and remain": func() error { _, err := config.Decode[squashed](t.Context(), nil); return err },
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, load(), config.ErrSchema)
		})
	}
}

// An exported remain field, promoted through an unexported embedded struct
// or not, takes and keeps every key no other field reads; without one,
// unknown keys still fail.
func TestRemain_ExportedDestinationKeepsUnknownKeys(t *testing.T) {
	got, err := config.Decode[promotedRemainCfg](t.Context(), map[string]any{"name": "x", "other": "1", "more": "2"})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"other": "1", "more": "2"}, got.Extra)
	assert.Equal(t, "x", got.Name)
	assert.Equal(t, true, jsonSchemaOf[promotedRemainCfg](t)["additionalProperties"])

	type strict struct {
		Name string `config:"name"`
	}
	_, err = config.Decode[strict](t.Context(), map[string]any{"name": "x", "other": 1})
	var unknown *config.UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []config.UnknownKey{{Key: "other"}}, unknown.Keys)
	assert.Equal(t, false, jsonSchemaOf[strict](t)["additionalProperties"])
}
