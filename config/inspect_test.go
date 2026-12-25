package config_test

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type beneathInterfaceSection struct {
	Limits map[string]int `config:"limits" validate:"dive,max=5"`
}

type beneathInterfaceConfig struct {
	Extra any            `config:"extra"`
	Tags  map[string]any `config:"tags"`
}

// Every output names a key beneath an interface as CanonicalKey spells it: a
// field wherever its name can be one, a quoted map key otherwise, whatever
// shape the interface's value has. A map the schema declares keeps its
// quoted entries above the interface.
func TestCanonicalKey_IsHowEveryOutputNamesAKeyBeneathAnInterface(t *testing.T) {
	var want []string
	for _, key := range []string{`extra["a.b"]`, `extra["l"][0]["y"]`, `extra["s"]["limits"]["k"]`, `extra["x"]`, `tags["t"]["u"]`} {
		got, err := config.CanonicalKey[beneathInterfaceConfig](key)
		require.NoError(t, err)
		want = append(want, got)
	}
	require.Equal(t, []string{`extra["a.b"]`, "extra.l[0].y", "extra.s.limits.k", "extra.x", `tags["t"].u`}, want)
	cfg := func(n int) *beneathInterfaceConfig {
		cfg := &beneathInterfaceConfig{
			Extra: map[string]any{
				"x": n, "a.b": n,
				"l": []any{map[string]any{"y": n}},
				"s": beneathInterfaceSection{Limits: map[string]int{"k": n}},
			},
			Tags: map[string]any{"t": map[string]any{"u": n}},
		}
		return cfg
	}

	t.Run("printed", func(t *testing.T) {
		printed, err := inspect.RedactedMapChecked(cfg(1))
		require.NoError(t, err)
		assert.ElementsMatch(t, want, slices.Collect(maps.Keys(printed)))
	})
	t.Run("diffed", func(t *testing.T) {
		changes, err := config.Diff(cfg(1), cfg(2))
		require.NoError(t, err)
		var keys []string
		for _, c := range changes {
			keys = append(keys, c.Key)
		}
		assert.Equal(t, want, keys)
	})
	t.Run("a validation failure", func(t *testing.T) {
		key, err := config.CanonicalKey[beneathInterfaceConfig](`extra["limits"]["k"]`)
		require.NoError(t, err)
		require.Equal(t, "extra.limits.k", key)
		baseline := &beneathInterfaceConfig{Extra: beneathInterfaceSection{Limits: map[string]int{"k": 9}}}
		_, err = config.DecodeEdits(t.Context(), baseline, nil)
		var ee *config.EditsError
		require.ErrorAs(t, err, &ee)
		assert.Contains(t, ee.Err.Error(), key+"(max)")
	})
}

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

// Provenance and PrintExplain attribute each key a remain field collects,
// and a sensitive remain field whole.
func TestProvenance_AttributesTheKeysARemainFieldCollects(t *testing.T) {
	data := map[string]any{
		"plugins": map[string]any{"foo": 1},
		"vault":   map[string]any{"addr": "a", "prod_db": "s1"},
	}
	snap, err := config.LoadSnapshot[configtest.RemainConfig](t.Context(), config.WithBaseProvider(configtest.MapSource(data), nil), config.WithSkipValidation())
	require.NoError(t, err)
	for _, key := range []string{"plugins.foo", "vault[*]"} {
		o, ok := snap.Provenance[key]
		require.True(t, ok, key)
		assert.Equal(t, config.SourceBase, o.Input.Kind, key)
		assert.True(t, o.Exact, key)
	}
	assert.NotContains(t, snap.Provenance, "vault.prod_db")

	var out bytes.Buffer
	require.NoError(t, inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(&out)))
	assert.Contains(t, out.String(), "plugins.foo")
	assert.NotContains(t, out.String(), "prod_db")
	assert.NotContains(t, out.String(), "s1")
}
