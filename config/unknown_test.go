package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/keypath"
	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// customDecoded decodes itself from {raw: n}, a key no field of it has.
type customDecoded struct {
	Value int `config:"value"`
}

func (v *customDecoded) UnmarshalMapstructure(in any) error {
	m, ok := in.(map[string]any)
	if !ok {
		err := fmt.Errorf("want a map, got %T", in)
		return err
	}
	n, ok := m["raw"].(int)
	if !ok {
		err := errors.New("want raw")
		return err
	}
	v.Value = n
	return nil
}

// Strict keys judge what the decoder used, so input a custom decoder or a
// decode hook consumes is not reported as unknown.
func TestStrictKeys_InputACustomDecoderConsumes(t *testing.T) {
	type cfg struct {
		Item customDecoded `config:"item"`
	}
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"item": map[string]any{"raw": 42}}, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 42, got.Item.Value)
}

// A value that decodes itself, handed to the load already of its type —
// by a provider, WithDefaults or a baseline config — is set as it is: its
// UnmarshalMapstructure reads what a source writes, never the value.
func TestSources_ATypedSelfDecodingValueIsSetAsItIs(t *testing.T) {
	type cfg struct {
		Item customDecoded  `config:"item"`
		Ptr  *customDecoded `config:"ptr"`
		Name string         `config:"name"`
	}
	typed := map[string]any{"item": customDecoded{Value: 42}, "ptr": &customDecoded{Value: 7}}
	want := cfg{Item: customDecoded{Value: 42}, Ptr: &customDecoded{Value: 7}}
	for name, opt := range map[string]Option{
		"WithBaseProvider": WithBaseProvider(configtest.MapSource(typed), nil),
		"WithDefaults":     WithDefaults(typed),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[cfg](t.Context(), opt)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
			assert.NotSame(t, typed["ptr"], got.Ptr, "the config holds a copy")
		})
	}

	loaded, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"item": map[string]any{"raw": 42}, "ptr": map[string]any{"raw": 7}}, nil))
	require.NoError(t, err)
	got, err := DecodeEdits(t.Context(), loaded, map[string]any{"name": "x"})
	require.NoError(t, err, "the baseline's value is set as it is")
	assert.Equal(t, cfg{Item: customDecoded{Value: 42}, Ptr: &customDecoded{Value: 7}, Name: "x"}, *got)
}

func TestStrictKeys_InputAHookConsumes(t *testing.T) {
	type item struct{ Value int }
	type cfg struct {
		Item *item `config:"item"`
	}
	hook := mapstructure.DecodeHookFuncType(func(_, to reflect.Type, v any) (any, error) {
		typeFor := reflect.TypeFor[*item]()
		if to == typeFor {
			p := &item{Value: 42}
			return p, nil
		}
		return v, nil
	})
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"item": map[string]any{"external": 42}}, nil),
		WithDecodeHook(hook), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 42, got.Item.Value)
}

func TestStrictKeys_InputAHookReshapes(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Item item `config:"item"`
	}
	hook := mapstructure.DecodeHookFuncType(func(_, to reflect.Type, v any) (any, error) {
		m, ok := v.(map[string]any)
		matched := ok && to == reflect.TypeFor[item]()
		if matched {
			x, externalOK := m["external"]
			if externalOK {
				xes := map[string]any{"port": x}
				return xes, nil
			}
		}
		return v, nil
	})
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"item": map[string]any{"external": 42}}, nil),
		WithDecodeHook(hook), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 42, got.Item.Port)
}

type squashedPort struct {
	Port int `config:"port"`
}

func TestStrictKeys_SquashedEmbeddedStruct(t *testing.T) {
	type cfg struct {
		squashedPort `config:",squash"`
	}
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"port": 80}, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 80, got.Port)
}

// A typo inside a slice of structs fails strict keys whatever collection
// type the source holds it in.
func TestStrictKeys_TypoInsideSliceElements(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Items []item `config:"items"`
	}
	for _, items := range []any{
		[]map[string]any{{"prot": 80}},
		[1]map[string]any{{"prot": 80}},
		[]any{map[string]int{"prot": 80}},
	} {
		t.Run(fmt.Sprintf("%T", items), func(t *testing.T) {
			_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"items": items}, nil), WithSkipValidation())
			require.ErrorIs(t, err, ErrValidation)
		})
	}
}

// Shapes strict keys accept: maps of slices, slices of maps, a remain map,
// an interface and a squashed pointer, keyed in any letter case.
func TestStrictKeys_AcceptsEveryDecodableShape(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Named map[string][]item  `config:"named"`
		Rows  []map[string]*item `config:"rows"`
		Extra map[string]any     `config:",remain"`
		Any   any                `config:"any"`
		Embed *item              `config:",squash"`
	}
	src := configtest.MapSource{
		"Named":   map[any]any{"x": []any{map[any]any{"Port": 80}}},
		"rows":    []any{map[any]any{"a": map[any]any{"Port": 81}}},
		"unknown": true,
		"any":     map[string]any{"arbitrary": 1},
		"PORT":    82,
	}
	got, err := Load[cfg](t.Context(), WithBaseProvider(src, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 80, got.Named["x"][0].Port)
	assert.Equal(t, 81, got.Rows[0]["a"].Port)
	assert.Equal(t, 82, got.Embed.Port)
	assert.Equal(t, true, got.Extra["unknown"])
}

// Sources merge after their keys take the fields' spelling, while map keys
// stay as written: "x" and "X" are two entries.
func TestLoad_KeyCaseMergesAcrossSources(t *testing.T) {
	type item struct {
		Port int    `config:"port"`
		Name string `config:"name"`
	}
	type cfg struct {
		Named map[string]item `config:"named"`
	}
	got, err := Load[cfg](t.Context(),
		WithBaseProvider(configtest.MapSource{"NAMED": map[string]any{
			"x": map[any]any{"Port": 80, "Name": "base"},
			"X": map[string]any{"name": "case-key"},
		}}, nil),
		WithOverrideProvider(configtest.MapSource{"named": map[string]any{"x": map[string]any{"PORT": 81}}}, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 81, got.Named["x"].Port)
	assert.Equal(t, "base", got.Named["x"].Name)
	assert.Equal(t, "case-key", got.Named["X"].Name)
}

// Decode hooks run once, on the merged tree: a conversion is not applied
// twice, and a hook cannot change what a higher source overrides.
func TestLoad_DecodeHooksRunOnceAfterMerging(t *testing.T) {
	t.Run("one conversion per value", func(t *testing.T) {
		type cfg struct {
			Port int `config:"port"`
		}
		calls := 0
		hook := mapstructure.DecodeHookFuncType(func(_, to reflect.Type, v any) (any, error) {
			kind := to.Kind()
			if kind == reflect.Int {
				calls++
				if calls > 1 {
					err := errors.New("converted twice")
					return nil, err
				}
			}
			return v, nil
		})
		_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"port": 80}, nil), WithDecodeHook(hook), WithSkipValidation())
		require.NoError(t, err)
	})
	t.Run("override wins over a hook default", func(t *testing.T) {
		type block struct {
			Port int    `config:"port"`
			Name string `config:"name"`
		}
		type cfg struct {
			Block block `config:"block"`
		}
		hook := mapstructure.DecodeHookFuncType(func(_, to reflect.Type, v any) (any, error) {
			m, ok := v.(map[string]any)
			matched := ok && to == reflect.TypeFor[block]()
			if matched {
				_, ok = m["port"]
				if !ok {
					m["port"] = 99
				}
			}
			return v, nil
		})
		got, err := Load[cfg](t.Context(),
			WithBaseProvider(configtest.MapSource{"block": map[string]any{"port": 80}}, nil),
			WithOverrideProvider(configtest.MapSource{"block": map[string]any{"name": "override"}}, nil),
			WithDecodeHook(hook), WithSkipValidation())
		require.NoError(t, err)
		assert.Equal(t, 80, got.Block.Port)
		assert.Equal(t, "override", got.Block.Name)
	})
}

type elementEntry struct {
	Port    int  `config:"port" default:"50"`
	Enabled bool `config:"enabled" default:"true"`
	Child   *struct {
		Port int `config:"port" default:"51"`
	} `config:"child"`
}

// An explicit null stays null — an entry, or a field on the way to a
// default — and an explicit zero or false is not replaced by a default.
func TestElementDefaults_ExplicitNullAndZeroStay(t *testing.T) {
	type cfg struct {
		Items []*elementEntry          `config:"items"`
		Named map[string]*elementEntry `config:"named"`
	}
	got, err := Load[cfg](t.Context(),
		WithBaseProvider(configtest.RawBytes("items: [null, {port: 0, enabled: false, child: null}]\nnamed: {off: null}\n"), YAMLParser()),
		WithSkipValidation())
	require.NoError(t, err)
	require.Len(t, got.Items, 2)
	assert.Nil(t, got.Items[0])
	assert.Nil(t, got.Named["off"])
	assert.Nil(t, got.Items[1].Child)
	assert.Zero(t, got.Items[1].Port)
	assert.False(t, got.Items[1].Enabled)
}

// The weakly decoded shapes — a map for a one-element slice, a list of maps
// for one map — take element defaults too.
func TestElementDefaults_WeaklyDecodedShapes(t *testing.T) {
	type cfg struct {
		Items []elementEntry          `config:"items"`
		Named map[string]elementEntry `config:"named"`
	}
	tests := []struct {
		source string
		entry  func(*cfg) elementEntry
	}{
		{"items: {enabled: false}\n", func(c *cfg) elementEntry {
			item := c.Items[0]
			return item
		}},
		{"named: [{first: {enabled: false}}]\n", func(c *cfg) elementEntry {
			first := c.Named["first"]
			return first
		}},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes(tt.source), YAMLParser()), WithSkipValidation())
			require.NoError(t, err)
			e := tt.entry(got)
			assert.Equal(t, 50, e.Port)
			assert.False(t, e.Enabled)
			require.NotNil(t, e.Child)
			assert.Equal(t, 51, e.Child.Port)
		})
	}
}

// A struct whose keys cannot be told apart fails the load before any source
// is read.
func TestLoad_RejectsAnUnaddressableSchema(t *testing.T) {
	type cfg struct {
		A int `config:"a[0]"`
	}
	_, err := Load[cfg](t.Context())
	require.ErrorIs(t, err, ErrSchema)
}

// Unknown keys are named in the key grammar: a source key under a struct
// that cannot read as a field is named as a map key.
func TestStrictKeys_NamesUnknownKeys(t *testing.T) {
	type entry struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Server entry            `config:"server"`
		Named  map[string]entry `config:"named"`
	}
	src := configtest.MapSource{
		"server": map[string]any{"a.b": 1, "prot": 2},
		"named":  map[string]any{"x.y": map[string]any{"prot": 3}},
	}
	_, err := Load[cfg](t.Context(), WithBaseProvider(src, nil), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `decodes: named["x.y"].prot (did you mean named["x.y"].port?), server.prot (did you mean server.port?), server["a.b"]`)
}

// Every unknown key is named in the key grammar, whatever its name holds:
// it parses back to its place, a field when the name can be one and a map
// key otherwise, and so does its suggestion. A name that holds a separator
// after a field's key is the source's own key, not one beneath the field.
func TestUnknownKeys_NamesParseBackToTheirPlace(t *testing.T) {
	type entry struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Server entry            `config:"server"`
		Named  map[string]entry `config:"named"`
		Items  []entry          `config:"items"`
	}
	names := []string{"a.b", "a[0]", "a]b", `a"b`, `a\b`, "a*b", "a\tb", "a b", "größe", "", "prot", "port.x", "port[0]", "port]", "$", "$x"}
	for _, at := range []struct {
		where, key string
		source     func(entry map[string]any) configtest.MapSource
	}{
		{"at the root", "", func(e map[string]any) configtest.MapSource {
			source := configtest.MapSource(e)
			return source
		}},
		{"under a struct", "server", func(e map[string]any) configtest.MapSource {
			source := configtest.MapSource{"server": e}
			return source
		}},
		{"under a map entry", `named["x.y"]`, func(e map[string]any) configtest.MapSource {
			source := configtest.MapSource{"named": map[string]any{"x.y": e}}
			return source
		}},
		{"under a list element", "items[0]", func(e map[string]any) configtest.MapSource {
			source := configtest.MapSource{"items": []any{e}}
			return source
		}},
	} {
		var parent Key
		if at.key != "" {
			var err error
			parent, err = ParseKey(at.key)
			require.NoError(t, err)
		}
		for _, name := range names {
			t.Run(at.where+"/"+strconv.Quote(name), func(t *testing.T) {
				_, err := Load[cfg](t.Context(), WithBaseProvider(at.source(map[string]any{name: 1}), nil), WithSkipValidation())
				var unknown *UnknownKeysError
				require.ErrorAs(t, err, &unknown)
				require.Len(t, unknown.Keys, 1)
				got := unknown.Keys[0]
				key, err := ParseKey(got.Key)
				require.NoError(t, err)
				require.Len(t, key, len(parent)+1, got.Key)
				assert.Equal(t, parent.String(), key[:len(parent)].String())
				last := key[len(parent)]
				assert.Equal(t, name, last.Name)
				assert.Equal(t, keypath.ValidFieldKey(name), last.Kind == SegmentField, "a field when the name can be one")
				if got.Suggestion != "" {
					_, err := ParseKey(got.Suggestion)
					assert.NoError(t, err, got.Suggestion)
				}
			})
		}
	}
}

// $ is the root's name in every message, never a field's key: ParseKey and
// CanonicalKey refuse it, a struct may not key a field by it, and a source
// key spelled so is named as a map key, ["$"], apart from the root.
func TestKey_DollarNamesTheRootAndNoField(t *testing.T) {
	type dollarField struct {
		Dollar int `config:"$"`
	}
	type cfg struct {
		Server struct {
			Port int `config:"port"`
		} `config:"server"`
	}
	for _, key := range []string{"$", "server.$", "$.port"} {
		_, err := ParseKey(key)
		require.ErrorIs(t, err, ErrKey, key)
		_, err = CanonicalKey[cfg](key)
		require.ErrorIs(t, err, ErrKey, key)
	}
	_, err := Load[dollarField](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field Dollar has key "$", which no key can spell: $ names the root`)

	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"$": 1, "server": map[string]any{"$": 2}}, nil), WithSkipValidation())
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	var keys []string
	for _, k := range unknown.Keys {
		keys = append(keys, k.Key)
	}
	assert.ElementsMatch(t, []string{`["$"]`, `server["$"]`}, keys)
}

// A name the source tree holds in two readings, a field's key and the key
// beneath it or a key of its own, cannot be placed: it is named by the
// nearest key that holds it, and at the root by the root, $.
func TestUnknownKeys_AnAmbiguousNameIsNamedByItsNearestKey(t *testing.T) {
	type port struct {
		N int `config:"n"`
	}
	type nested struct {
		Server struct {
			Port port `config:"port"`
		} `config:"server"`
	}
	type root struct {
		Port port `config:"port"`
	}
	ambiguous := map[string]any{"port": map[string]any{"n": 1, "x": 2}, "port.x": 3}
	for _, tc := range []struct {
		name string
		load func() error
		want string
	}{
		{"beneath a struct", func() error {
			_, err := Load[nested](t.Context(), WithBaseProvider(configtest.MapSource{"server": ambiguous}, nil), WithSkipValidation())
			return err
		}, "server"},
		{"at the root", func() error {
			_, err := Load[root](t.Context(), WithBaseProvider(configtest.MapSource(ambiguous), nil), WithSkipValidation())
			return err
		}, "$"},
	} {
		var unknown *UnknownKeysError
		require.ErrorAs(t, tc.load(), &unknown, tc.name)
		require.NotEmpty(t, unknown.Keys, tc.name)
		for _, k := range unknown.Keys {
			assert.Equal(t, tc.want, k.Key, tc.name)
		}
	}
}

// An unknown key comes with the field of its struct it most likely
// misspells, in an *UnknownKeysError; a key no field is close to has none.
func TestStrictKeys_SuggestsTheClosestField(t *testing.T) {
	type entry struct {
		TimeoutPerRepo int    `config:"timeout_per_repo"`
		SSHKey         string `config:"ssh_key"`
		DB             string `config:"db"`
	}
	type cfg struct {
		Sync  entry            `config:"sync"`
		Items []entry          `config:"items"`
		Named map[string]entry `config:"named"`
		Port  int              `config:"port"`
	}
	src := configtest.MapSource{
		"sync":  map[string]any{"timout_per_repo": 1, "remote_name": "x", "x": 1, "dv": 1},
		"items": []any{map[string]any{"ssh-key": "k"}},
		"named": map[string]any{"a": map[string]any{"SSH-Key": "k"}},
		"prot":  1,
	}
	_, err := Load[cfg](t.Context(), WithBaseProvider(src, nil), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, reflect.TypeFor[cfg](), unknown.Type)
	assert.Equal(t, []UnknownKey{
		{Key: "items[0].ssh-key", Suggestion: "items[0].ssh_key"},
		{Key: `named["a"].SSH-Key`, Suggestion: `named["a"].ssh_key`},
		{Key: "prot", Suggestion: "port"},
		{Key: "sync.dv", Suggestion: "sync.db"},
		{Key: "sync.remote_name"},
		{Key: "sync.timout_per_repo", Suggestion: "sync.timeout_per_repo"},
		{Key: "sync.x"},
	}, unknown.Keys)
}

// Validation errors name map entries by their quoted key, whatever the key
// holds.
func TestValidation_NamesMapEntriesByKey(t *testing.T) {
	type entry struct {
		Limit int `config:"limit" validate:"min=1"`
	}
	type cfg struct {
		Limits map[string]entry `config:"limits" validate:"dive"`
	}
	src := configtest.MapSource{"limits": map[string]any{"a.b": map[string]any{"limit": 0}, "ok": map[string]any{"limit": 5}}}
	_, err := Load[cfg](t.Context(), WithBaseProvider(src, nil))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `limits["a.b"].limit(min=1)`)
}

// A WithUnknownKeys handler sees the unknown keys and the variables under
// the prefix that name no key, each with what it most likely misspells, and
// a nil return lets the load go on without them.
func TestUnknownKeys_HandlerSeesKeysAndVariables(t *testing.T) {
	type cfg struct {
		Server struct {
			Port int `config:"port"`
		} `config:"server"`
		Debug bool `config:"debug"`
	}
	var seen []*UnknownKeysError
	got, err := Load[cfg](t.Context(),
		WithBaseProvider(configtest.MapSource{"server": map[string]any{"port": 8080, "prot": 1}, "sidecar": 1}, nil),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			values := []string{"APP_DEBUG=true", "APP_SERVER_PROT=1", "APP_UNRELATED_SETTING=1"}
			return values
		}),
		WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
			seen = append(seen, unknown)
			return nil
		}),
		WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 8080, got.Server.Port)
	assert.True(t, got.Debug)
	require.Len(t, seen, 1)
	assert.Equal(t, []UnknownKey{{Key: "server.prot", Suggestion: "server.port"}, {Key: "sidecar"}}, seen[0].Keys)
	assert.Equal(t, []UnknownKey{
		{Key: "APP_SERVER_PROT", Suggestion: "APP_SERVER_PORT"},
		{Key: "APP_UNRELATED_SETTING"},
	}, seen[0].Variables)
	assert.Equal(t, "keys no field of config.cfg decodes: server.prot (did you mean server.port?), sidecar; "+
		"environment variables no field of config.cfg reads: APP_SERVER_PROT (did you mean APP_SERVER_PORT?), APP_UNRELATED_SETTING",
		seen[0].Error())
}

// The handler decides: here it ignores the legacy section and fails on the
// rest, with ErrValidation and the error it returned. A section no field
// holds is one key, not one per key beneath it.
func TestUnknownKeys_HandlerDecides(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	ignoreLegacy := WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
		rest := *unknown
		rest.Keys = slices.DeleteFunc(slices.Clone(unknown.Keys), func(k UnknownKey) bool {
			del := k.Key == "legacy" || strings.HasPrefix(k.Key, "legacy.")
			return del
		})
		if len(rest.Keys) == 0 {
			return nil
		}
		err := &rest
		return err
	})

	_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"legacy": map[string]any{"old": 1}}, nil), ignoreLegacy)
	require.NoError(t, err)

	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"legacy": map[string]any{"old": 1}, "prot": 1}, nil), ignoreLegacy)
	require.ErrorIs(t, err, ErrValidation)
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []UnknownKey{{Key: "prot", Suggestion: "port"}}, unknown.Keys)
}

// Without a handler, unknown keys fail and variables that name no key are
// ignored: they never fail a load and are not reported with its keys.
func TestUnknownKeys_DefaultRefusesVariables(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	environ := WithEnviron(func() []string {
		values := []string{"APP_PROT=1"}
		return values
	})
	misspelled := []UnknownKey{{Key: "APP_PROT", Suggestion: "APP_PORT"}}
	_, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), environ)
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorContains(t, err, "environment variables no field of config.cfg reads: APP_PROT (did you mean APP_PORT?)")
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Empty(t, unknown.Keys)
	assert.Equal(t, misspelled, unknown.Variables)

	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"prot": 1}, nil), WithEnvPrefix("APP"), environ)
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []UnknownKey{{Key: "prot", Suggestion: "port"}}, unknown.Keys)
	assert.Equal(t, misspelled, unknown.Variables)

	snap, err := LoadSnapshot[cfg](t.Context(), WithEnvPrefix("APP"), environ, WithAllowUnknownKeys())
	require.NoError(t, err)
	assert.Equal(t, misspelled, snap.UnknownKeys.Variables, "an accepted variable is on the snapshot")

	_, err = Load[cfg](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string {
		values := []string{"APP_PROT=", "APPLE=1", "PROT=1"}
		return values
	}))
	require.NoError(t, err, "an empty variable is not set, and one outside the prefix is not looked at")

	called := false
	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"port": 1}, nil),
		WithUnknownKeys(func(context.Context, *UnknownKeysError) error { called = true; return nil }))
	require.NoError(t, err)
	assert.False(t, called, "a load with nothing unknown does not call the handler")
}

// No variable addresses an element of a list of structs, and none is close
// to what one was meant to be, so the report says how the list is set.
func TestUnknownKeys_VariableIndexingAList(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Items  []item   `config:"items"`
		Routes []*item  `config:"routes" format:"json"`
		Hosts  []string `config:"hosts"`
	}
	const hint = `a list of structs takes one JSON value from a field tagged format:"json"; set `
	for name, want := range map[string]UnknownKey{
		"APP_ITEMS_0_PORT":      {Key: "APP_ITEMS_0_PORT", Hint: hint + "APP_ITEMS"},
		"APP_ITEMS_12":          {Key: "APP_ITEMS_12", Hint: hint + "APP_ITEMS"},
		"APP_ROUTES_0_PORT":     {Key: "APP_ROUTES_0_PORT", Hint: hint + "APP_ROUTES"},
		"APP_WEB_ITEMS_0_PORT":  {Key: "APP_WEB_ITEMS_0_PORT", Hint: hint + "APP_WEB_ITEMS"},
		"APP_ITEMS_0PORT":       {Key: "APP_ITEMS_0PORT"},
		"APP_HOSTS_0":           {Key: "APP_HOSTS_0", Suggestion: "APP_HOSTS"},
		"APP_ITEMS_PORT_NUMBER": {Key: "APP_ITEMS_PORT_NUMBER"},
	} {
		t.Run(name, func(t *testing.T) {
			vars := []string{name + "=1"}
			_, err := Load[cfg](t.Context(), WithEnvPrefixes("APP_WEB", "APP"), WithEnviron(func() []string { return vars }))
			var unknown *UnknownKeysError
			require.ErrorAs(t, err, &unknown)
			assert.Equal(t, []UnknownKey{want}, unknown.Variables)
			if want.Hint != "" {
				assert.ErrorContains(t, err, name+" ("+want.Hint+")")
			}
		})
	}
}

type unknownSection struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

type openSection struct {
	Name string         `config:"name"`
	Rest map[string]any `config:",remain"`
}

type unknownEntriesConfig struct {
	Port    int            `config:"port" default:"1"`
	Section unknownSection `config:"section"`
	Extra   any            `config:"extra"`
	Open    openSection    `config:"open"`
	Item    customDecoded  `config:"item"`
	Items   []struct {
		Port int `config:"port"`
	} `config:"items"`
}

// unknownReport is a WithUnknownEntries report recording what it receives
// in got, and failing with err.
func unknownReport(got *[]UnknownKey, err error) SourceOption {
	report := WithUnknownEntries(func(_ context.Context, keys []UnknownKey) error {
		*got = keys
		return err
	})
	return report
}

// Keys a source under WithUnknownEntries sets that no field reads go to its
// report and the load goes on: a removed field's stored row, and a key
// inside a stored section's value. The snapshot lists them as input the
// load accepted. The same keys in a file fail the load.
func TestUnknownEntries_ReportsTheSourcesUnknownKeys(t *testing.T) {
	var reported []UnknownKey
	entries := map[string]any{"prot": 8, "section": map[string]any{"host": "h", "hots": "x"}}
	snap, err := LoadSnapshot[unknownEntriesConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(entries), unknownReport(&reported, nil)))
	require.NoError(t, err)
	assert.Equal(t, unknownSection{Host: "h"}, snap.Config.Section)
	want := []UnknownKey{{Key: "prot", Suggestion: "port"}, {Key: "section.hots", Suggestion: "section.host"}}
	assert.Equal(t, want, reported)
	require.NotNil(t, snap.UnknownKeys)
	assert.Equal(t, want, snap.UnknownKeys.Keys)

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "prot: 8\nsection: {host: h, hots: x}\n")
	_, err = Load[unknownEntriesConfig](t.Context(), WithFile(file))
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, want, unknown.Keys)

	reported = nil
	_, err = Load[unknownEntriesConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(entries), WithUnknownEntries(nil)))
	require.NoError(t, err, "a nil report accepts them silently")
}

// What decoding accepts is not unknown, so nothing is reported: a key
// beneath an interface, one a remain field collects, and the keys a
// self-decoding value reads itself, which reach it untouched.
func TestUnknownEntries_ReportsOnlyWhatDecodingLeavesUnused(t *testing.T) {
	var reported []UnknownKey
	got, err := Load[unknownEntriesConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(map[string]any{
		"extra.anything": 1,
		"open.future":    2,
		"item":           map[string]any{"raw": 42},
	}), unknownReport(&reported, nil)))
	require.NoError(t, err)
	assert.Nil(t, reported)
	assert.Equal(t, map[string]any{"anything": 1}, got.Extra)
	assert.Equal(t, map[string]any{"future": 2}, got.Open.Rest)
	assert.Equal(t, 42, got.Item.Value)
}

// A report's error fails the load with ErrValidation, the error kept.
func TestUnknownEntries_ReportErrorFailsTheLoad(t *testing.T) {
	stale := errors.New("stale rows")
	var reported []UnknownKey
	_, err := Load[unknownEntriesConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(map[string]any{"prot": 8}), unknownReport(&reported, stale)))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorIs(t, err, stale)
	assert.Equal(t, []UnknownKey{{Key: "prot", Suggestion: "port"}}, reported)
}

// A key the merge holds is claimed only when every source that set any
// part of it claims its unknown keys, a source set over included, and no
// default is there; the highest of those reports it. Otherwise it is the
// load's and fails it: a claim never hides the same key in another source,
// beneath it or above it.
func TestUnknownEntries_AKeyIsClaimedOnlyWhenEverySetterClaims(t *testing.T) {
	var lower, higher []UnknownKey
	_, err := Load[unknownEntriesConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"prot": 1, "legacy": map[string]any{"a": 1}}, nil, unknownReport(&lower, nil)),
		WithOverrideEntries(configtest.ReadEntries(map[string]any{"prot": 2, "legacy": map[string]any{"b": 1}}), unknownReport(&higher, nil)))
	require.NoError(t, err)
	assert.Nil(t, lower)
	assert.Equal(t, []UnknownKey{{Key: "legacy"}, {Key: "prot", Suggestion: "port"}}, higher)

	lower, higher = nil, nil
	_, err = Load[unknownEntriesConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"legacy": map[string]any{"a": 1}}, nil, unknownReport(&lower, nil)),
		WithOverrideProvider(configtest.MapSource{"legacy": map[string]any{"b": 1}}, nil, unknownReport(&higher, nil)))
	require.NoError(t, err)
	assert.Nil(t, lower)
	assert.Equal(t, []UnknownKey{{Key: "legacy"}}, higher)

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "port: 5\nbogus: 1\n")
	var reported []UnknownKey
	claiming := func(data configtest.MapSource) Option {
		claiming := WithOverrideProvider(data, nil, unknownReport(&reported, nil))
		return claiming
	}
	for name, opts := range map[string][]Option{
		"a lower file sets it": {WithFile(file), claiming(configtest.MapSource{"bogus": 2})},
		"a lower source sets it": {
			WithBaseProvider(configtest.MapSource{"prot": 1}, nil),
			claiming(configtest.MapSource{"prot": 2}),
		},
		"a higher source sets it": {
			WithBaseProvider(configtest.MapSource{"prot": 1}, nil, unknownReport(&reported, nil)),
			WithOverrideProvider(configtest.MapSource{"prot": 2}, nil),
		},
		"a higher source sets a key of the section": {
			WithBaseProvider(configtest.MapSource{"legacy": map[string]any{"a": 1}}, nil, unknownReport(&reported, nil)),
			WithOverrideProvider(configtest.MapSource{"legacy": map[string]any{"b": 1}}, nil),
		},
		"a lower source sets a key of the section": {
			WithBaseProvider(configtest.MapSource{"legacy": map[string]any{"b": 1}}, nil),
			claiming(configtest.MapSource{"legacy": map[string]any{"a": 1}}),
		},
		"a default sets a key of the section": {
			WithDefaults(map[string]any{"legacy.b": 1}),
			claiming(configtest.MapSource{"legacy": map[string]any{"a": 1}}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			reported = nil
			_, loadErr := Load[unknownEntriesConfig](t.Context(), opts...)
			var unknown *UnknownKeysError
			require.ErrorAs(t, loadErr, &unknown, "the load's, which fails on it")
			assert.Nil(t, reported)
		})
	}

	// A lower source's entry naming the key never merges, but it set the
	// key: the load's handler receives it, and the claiming source does not.
	reported = nil
	var loadWide []UnknownKey
	_, err = Load[unknownEntriesConfig](t.Context(),
		WithBaseEntries(configtest.ReadEntries(map[string]any{"bogus": 1})), claiming(configtest.MapSource{"bogus": 2}),
		WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { loadWide = u.Keys; return nil }))
	require.NoError(t, err)
	assert.Nil(t, reported)
	assert.Equal(t, []UnknownKey{{Key: "bogus"}}, loadWide)
}

// With WithInvalidEntries on the same source, the keys inside a withheld
// entry's value go to this source's report too, and the load's handler
// sees none of them.
func TestUnknownEntries_WithInvalidEntriesReportsWithheldKeysToTheSource(t *testing.T) {
	var reported []UnknownKey
	var rejected []KeyError
	loadWide := false
	_, err := Load[unknownEntriesConfig](t.Context(),
		WithOverrideProvider(configtest.MapSource{
			"items":   []any{map[string]any{"port": "bad", "future": true}},
			"section": map[string]any{"host": "h", "hots": "x"},
		}, nil, unknownReport(&reported, nil), WithInvalidEntries(func(_ context.Context, entries []KeyError) error {
			rejected = entries
			return nil
		})),
		WithUnknownKeys(func(context.Context, *UnknownKeysError) error { loadWide = true; return nil }))
	require.NoError(t, err)
	require.Len(t, rejected, 1)
	assert.Equal(t, "items", rejected[0].Key)
	assert.Equal(t, []UnknownKey{{Key: "items[0].future"}, {Key: "section.hots", Suggestion: "section.host"}}, reported)
	assert.False(t, loadWide)
}

type claimServeCfg struct {
	ListenAddr string `config:"listen_addr"`
	DB         struct {
		Host string `config:"host"`
	} `config:"db"`
	Pools map[string]struct {
		Size int `config:"size"`
	} `config:"pools"`
}

type claimWorkerCfg struct {
	QueueURL string `config:"queue_url"`
	DB       struct {
		Host string `config:"host"`
		Pool int    `config:"pool"`
	} `config:"db"`
	Brokers map[string]struct {
		URL string `config:"url"`
	} `config:"brokers"`
	Pools struct {
		Primary struct {
			Size    int    `config:"size"`
			Timeout string `config:"timeout"`
		} `config:"primary"`
	} `config:"pools"`
}

type claimAuditCfg struct {
	Sink string `config:"sink"`
}

// A load claims the keys a sibling's config reads from a file they share:
// a key the loaded type has no field for, one beneath a section both read,
// a section only the sibling reads, and one beneath a section the two
// declare as a struct and a map. What neither reads still fails the load.
func TestWithKeysOf_ClaimsASiblingsKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.yaml")
	shared := `listen_addr: ":8080"
queue_url: amqp://queue
db:
  host: db.internal
  pool: 4
brokers:
  primary:
    url: tcp://broker
pools:
  primary:
    size: 2
    timeout: 5s
sink: stdout
`
	require.NoError(t, os.WriteFile(path, []byte(shared), 0o600))
	for _, tt := range []struct {
		name   string
		claims []Option
		want   []string
	}{
		{
			name: "no claim reports every key the loaded type does not read",
			want: []string{"brokers", "db.pool", `pools["primary"].timeout`, "queue_url", "sink"},
		},
		{
			name:   "the sibling's keys, sections and differently shaped sections are claimed",
			claims: []Option{WithKeysOf[claimWorkerCfg]()},
			want:   []string{"sink"},
		},
		{
			name:   "calls accumulate",
			claims: []Option{WithKeysOf[claimWorkerCfg](), WithKeysOf[claimAuditCfg]()},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := append([]Option{WithFile(path)}, tt.claims...)
			got, err := Load[claimServeCfg](t.Context(), opts...)
			if len(tt.want) == 0 {
				require.NoError(t, err)
				assert.Equal(t, ":8080", got.ListenAddr)
				assert.Equal(t, 2, got.Pools["primary"].Size)
				return
			}
			require.ErrorIs(t, err, ErrValidation)
			var unknown *UnknownKeysError
			require.ErrorAs(t, err, &unknown)
			var keys []string
			for _, k := range unknown.Keys {
				keys = append(keys, k.Key)
			}
			assert.Equal(t, tt.want, keys)
		})
	}
}

// A key neither type reads stays in the report, with its suggestion from the
// loaded type, while the sibling's keys beside it are claimed.
func TestWithKeysOf_KeepsAMisspellingNeitherReads(t *testing.T) {
	var reported []UnknownKey
	report := WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
		reported = unknown.Keys
		return nil
	})
	provider := WithBaseProvider(configtest.MapSource{
		"listen_adr": ":8080",
		"queue_url":  "amqp://queue",
		"db":         map[string]any{"hots": "typo", "pool": 4},
	}, nil)
	_, err := Load[claimServeCfg](t.Context(), provider, report, WithKeysOf[claimWorkerCfg]())
	require.NoError(t, err)
	assert.Equal(t, []UnknownKey{
		{Key: "db.hots", Suggestion: "db.host"},
		{Key: "listen_adr", Suggestion: "listen_addr"},
	}, reported)
}

// An entry naming a key only the sibling reads is dropped from its source,
// so it neither fails the load nor reaches the source's unknown-entries
// report; one neither reads still does.
func TestWithKeysOf_ClaimsEntries(t *testing.T) {
	var reported []string
	entries := WithOverrideEntries(func(context.Context) (map[string]any, error) {
		rows := map[string]any{"listen_addr": ":9090", "queue_url": "amqp://queue", "brokers.primary.url": "tcp://broker", "sinkk": "stdout"}
		return rows, nil
	}, WithUnknownEntries(func(_ context.Context, unknown []UnknownKey) error {
		reported = nil
		for _, k := range unknown {
			reported = append(reported, k.Key)
		}
		return nil
	}))

	got, err := Load[claimServeCfg](t.Context(), entries, WithKeysOf[claimWorkerCfg]())
	require.NoError(t, err)
	assert.Equal(t, ":9090", got.ListenAddr)
	assert.Equal(t, []string{"sinkk"}, reported)

	_, err = Load[claimServeCfg](t.Context(), entries)
	require.NoError(t, err)
	slices.Sort(reported)
	assert.Equal(t, []string{`brokers.primary.url`, "queue_url", "sinkk"}, reported)
}

// A claimed type a load would refuse fails every load that claims it, before
// any source is read.
func TestWithKeysOf_RefusedType(t *testing.T) {
	type misspelt struct {
		Port int `config:"port" defualt:"8080"`
	}
	_, err := Load[claimServeCfg](t.Context(), WithKeysOf[misspelt]())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "claiming the keys of config.misspelt")

	_, err = Load[claimServeCfg](t.Context(), WithKeysOf[int]())
	require.ErrorIs(t, err, ErrSchema)
}

func TestUnknownInput_AdjacentTranspositions(t *testing.T) {
	type mail struct {
		From string `config:"from"`
		Port int    `config:"port"`
		Host string `config:"host"`
	}
	type cfg struct {
		Mail mail `config:"mail"`
	}
	_, err := Decode[cfg](t.Context(), map[string]any{"mail": map[string]any{"prot": 25, "hots": "localhost"}})
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []UnknownKey{{Key: "mail.hots", Suggestion: "mail.host"}, {Key: "mail.prot", Suggestion: "mail.port"}}, unknown.Keys)
	_, err = Load[cfg](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string {
		values := []string{"APP_MAIL_HOTS=localhost", "APP_MAIL_PROT=25"}
		return values
	}), WithUnknownKeys(func(_ context.Context, report *UnknownKeysError) error {
		assert.Equal(t, []UnknownKey{{Key: "APP_MAIL_HOTS", Suggestion: "APP_MAIL_HOST"}, {Key: "APP_MAIL_PROT", Suggestion: "APP_MAIL_PORT"}}, report.Variables)
		return nil
	}))
	require.NoError(t, err)
}

func TestUnknownInput_ReferencedVariables(t *testing.T) {
	type ref struct {
		Name string `config:"name" envref:"true"`
	}
	type cfg struct {
		PasswordEnv string   `config:"password_env" envref:"true"`
		Names       []string `config:"names" envref:"true"`
		Items       []ref    `config:"items"`
	}
	var report *UnknownKeysError
	got, err := Decode[cfg](t.Context(), map[string]any{"password_env": "APP_PASSWORD", "names": []string{"APP_FIRST", "APP_SECOND"}, "items": []any{map[string]any{"name": "APP_ITEM"}}},
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_PASSWORD=s", "APP_FIRST=a", "APP_SECOND=b", "APP_ITEM=c", "APP_TYPO=x"}
			return values
		}),
		WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { report = u; return nil }))
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "APP_PASSWORD", got.PasswordEnv)
	require.NotNil(t, report)
	assert.Equal(t, []UnknownKey{{Key: "APP_TYPO"}}, report.Variables)
}

func TestUnknownInput_ClaimsAndEffectiveReferences(t *testing.T) {
	type ref struct {
		Name string `config:"name" envref:"true"`
	}
	type cfg struct {
		Name string         `config:"name" envref:"true" default:"APP_DEFAULT" env:"ref"`
		Refs map[string]ref `config:"refs"`
	}
	var report *UnknownKeysError
	opts := []Option{WithEnvPrefix("APP"), WithKnownVariables("APP_KNOWN"), WithVariableFilter(func(name string) bool {
		claimed := strings.HasPrefix(name, "APP_EXTERNAL_")
		return claimed
	}),
		WithEnviron(func() []string {
			values := []string{"ref=APP_REPLACED", "APP_DEFAULT=secret", "APP_REPLACED=secret", "APP_MAP=secret", "APP_KNOWN=secret", "APP_EXTERNAL_ONE=secret", "APP_WRONG=secret"}
			return values
		}),
		WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { report = u; return nil })}
	got, err := Decode[cfg](t.Context(), map[string]any{"refs": map[string]any{"a": map[string]any{"name": "APP_MAP"}}, "wrong_key": "secret"}, opts...)
	require.NoError(t, err)
	assert.Equal(t, "APP_REPLACED", got.Name, "env:ref retains its alternate-name meaning")
	require.NotNil(t, report)
	assert.Equal(t, []UnknownKey{{Key: "wrong_key"}}, report.Keys)
	var names []string
	for _, v := range report.Variables {
		names = append(names, v.Key)
	}
	assert.Equal(t, []string{"APP_DEFAULT", "APP_WRONG"}, names)
	assert.NotContains(t, report.Error(), "secret")
}

func TestUnknownInput_InvalidReferencesAreSchemaErrors(t *testing.T) {
	_, err := FieldsChecked[struct {
		Value int `config:"value" envref:"true"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldsChecked[struct {
		Value string `config:"value" envref:"yes"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldsChecked[struct {
		Ignored int `config:"-" envref:"true"`
	}]()
	require.NoError(t, err)
}

// A claimed variable is in no diagnostic: neither the error a load without a
// handler fails with nor the log of one whose handler accepts the rest.
func TestUnknownInput_ClaimsFilterDiagnostics(t *testing.T) {
	type cfg struct {
		Reference string `config:"reference" envref:"true" default:"APP_SECRET"`
	}
	for _, handler := range []bool{false, true} {
		var out bytes.Buffer
		opts := []Option{
			WithEnvPrefix("APP"),
			WithEnviron(func() []string {
				values := []string{"APP_SECRET=hidden", "APP_KNOWN=hidden", "APP_EXTERNAL=hidden", "APP_TYPO=hidden"}
				return values
			}),
			WithKnownVariables("APP_KNOWN"),
			WithVariableFilter(func(name string) bool {
				claimed := name == "APP_EXTERNAL"
				return claimed
			}),
			WithLogger(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		}
		if handler {
			opts = append(opts, WithAllowUnknownKeys())
		}
		_, err := Load[cfg](t.Context(), opts...)
		diagnostics := out.String()
		if handler {
			require.NoError(t, err)
		} else {
			assert.NotContains(t, diagnostics, "APP_TYPO", "the error names it, so the log does not")
			require.ErrorIs(t, err, ErrValidation)
			diagnostics += err.Error()
		}
		assert.Contains(t, diagnostics, "APP_TYPO")
		for _, name := range []string{"APP_SECRET", "APP_KNOWN", "APP_EXTERNAL", "hidden"} {
			assert.NotContains(t, diagnostics, name, "handler=%v", handler)
		}
	}
}

type ownExtensionCfg struct {
	Port   int    `config:"port"`
	Tenant string `config:"x-tenant" alias:"x-org"`
}

type aliasExtensionCfg struct {
	Port   int    `config:"port"`
	Tenant string `config:"tenant" alias:"X-Tenant"`
}

type remainExtensionCfg struct {
	Port int            `config:"port"`
	Rest map[string]int `config:",remain"`
}

// A top-level x- key is the file's own: the holder of an anchor loads
// without a field, and no report names it.
func TestExtensionKeys_HoldAnchors(t *testing.T) {
	const body = "x-db: &db\n  host: db.example.com\n  port: 1\nprimary: *db\nreplica:\n  <<: *db\n  port: 2\nx-owner.team: ops\nx-empty:\n"
	path := configtest.WriteYAML(t, body)
	var reported []UnknownKey
	report := WithUnknownKeys(func(_ context.Context, unknown *UnknownKeysError) error {
		reported = append(reported, unknown.Keys...)
		return nil
	})
	want := yamlConfig{Port: 8080, Primary: yamlDatabase{Host: "db.example.com", Port: 1}, Replica: yamlDatabase{Host: "db.example.com", Port: 2}}
	for name, opts := range map[string][]Option{"strict": nil, "reporting": {report}} {
		t.Run(name, func(t *testing.T) {
			snap, err := LoadSnapshot[yamlConfig](t.Context(), append(opts, WithRequiredFile(path))...)
			require.NoError(t, err)
			assert.Equal(t, want, *snap.Config)
			assert.Nil(t, snap.UnknownKeys)
		})
	}
	assert.Empty(t, reported)
}

func TestExtensionKeys_StayUnknown(t *testing.T) {
	key := func(k, suggestion string) []UnknownKey {
		keys := []UnknownKey{{Key: k, Suggestion: suggestion}}
		return keys
	}
	load := func(data map[string]any) func(context.Context) error {
		run := func(ctx context.Context) error {
			_, err := Decode[yamlConfig](ctx, data)
			return err
		}
		return run
	}
	for name, tc := range map[string]struct {
		load func(context.Context) error
		want []UnknownKey
	}{
		"below the top level": {load(map[string]any{"primary": map[string]any{"x-host": "a"}}), key("primary.x-host", "")},
		"in upper case":       {load(map[string]any{"X-Db": 1}), key("X-Db", "")},
		"without the dash":    {load(map[string]any{"xdb": 1}), key("xdb", "")},
		"misspelling a field": {func(ctx context.Context) error {
			_, err := Decode[ownExtensionCfg](ctx, map[string]any{"x-tenent": "a"})
			return err
		}, key("x-tenent", "x-tenant")},
		"beside an alias": {func(ctx context.Context) error {
			_, err := Decode[aliasExtensionCfg](ctx, map[string]any{"x-tenent": "a"})
			return err
		}, key("x-tenent", "")},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.load(t.Context())
			require.ErrorIs(t, err, ErrValidation)
			var unknown *UnknownKeysError
			require.ErrorAs(t, err, &unknown)
			assert.Equal(t, tc.want, unknown.Keys)
		})
	}
}

// A field whose key begins with x- is a setting, and a remain field takes
// every key it did.
func TestExtensionKeys_FieldsWin(t *testing.T) {
	own, err := Decode[ownExtensionCfg](t.Context(), map[string]any{"x-tenant": "a"})
	require.NoError(t, err)
	assert.Equal(t, "a", own.Tenant)
	aliased, err := Decode[aliasExtensionCfg](t.Context(), map[string]any{"x-tenant": "a"})
	require.NoError(t, err)
	assert.Equal(t, "a", aliased.Tenant)
	rest, err := Decode[remainExtensionCfg](t.Context(), map[string]any{"x-db": 1})
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"x-db": 1}, rest.Rest)
}

// An entry source's x- entries are dropped before any report, one whose key
// does not parse is refused as before, and an x- key is no setting to check.
func TestExtensionKeys_Entries(t *testing.T) {
	load := func(entries map[string]any) (*yamlConfig, []UnknownKey, error) {
		var reported []UnknownKey
		report := WithUnknownEntries(func(_ context.Context, unknown []UnknownKey) error {
			reported = append(reported, unknown...)
			return nil
		})
		cfg, err := Load[yamlConfig](t.Context(), WithBaseEntries(configtest.ReadEntries(entries), report))
		return cfg, reported, err
	}
	cfg, reported, err := load(map[string]any{"port": 1, "x-db": 1, "x-db.host": "a", "legacy": 1})
	require.NoError(t, err)
	assert.Equal(t, 1, cfg.Port)
	assert.Equal(t, []UnknownKey{{Key: "legacy"}}, reported)

	_, _, err = load(map[string]any{"x-db[": 1})
	require.Error(t, err)

	err = CheckKey[yamlConfig](t.Context(), "x-db", 1)
	require.ErrorIs(t, err, ErrKey)
}
