package config

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/keypath"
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
		WithBaseProvider(configtest.RawBytes("items: [null, {port: 0, enabled: false, child: null}]\nnamed: {off: null}\n"), yamlParser{}),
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
			got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes(tt.source), yamlParser{}), WithSkipValidation())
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
