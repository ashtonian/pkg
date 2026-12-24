package config

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/jsontext"
	"github.com/ashtonian/pkg/config/internal/schema"
)

func TestMapDefault_ElementEntriesMerge(t *testing.T) {
	type entry struct {
		Labels map[string]string `config:"labels" default:"team=core,tier=backend"`
	}
	type cfg struct {
		Items []entry           `config:"items"`
		Named map[string]*entry `config:"named"`
	}
	snap, err := LoadSnapshot[cfg](t.Context(), WithDefaults(map[string]any{
		"items": []any{map[string]any{"labels": map[string]any{"tier": "web"}}, map[string]any{"labels": nil}},
		"named": map[string]any{"a": map[string]any{"labels": map[string]any{"tier": "api"}}, "off": nil},
	}))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"team": "core", "tier": "web"}, snap.Config.Items[0].Labels)
	assert.Nil(t, snap.Config.Items[1].Labels)
	assert.Equal(t, map[string]string{"team": "core", "tier": "api"}, snap.Config.Named["a"].Labels)
	assert.Nil(t, snap.Config.Named["off"])
	assert.Equal(t, SourceTag, snap.Provenance[`items[0].labels["team"]`].Input.Kind)
	assert.Equal(t, SourceDefaults, snap.Provenance[`items[0].labels["tier"]`].Input.Kind)
}

func TestSep_TypedProviderContainers(t *testing.T) {
	type entry struct {
		Hosts []string `config:"hosts" alias:"old" sep:";"`
	}
	type cfg struct {
		Items  []entry          `config:"items"`
		Named  map[string]entry `config:"named"`
		Nested struct {
			Entry entry `config:"entry"`
		} `config:"nested"`
	}
	for _, data := range []configtest.MapSource{
		{"items": []map[string]string{{"old": "a;b"}}, "named": map[string]map[string]string{"x": {"old": "c;d"}}, "nested": map[string]map[string]string{"entry": {"old": "e;f"}}},
		{"items": [1]map[string]string{{"old": "a;b"}}, "named": map[string]map[string]any{"x": {"old": "c;d"}}, "nested": map[string]any{"entry": map[string]string{"old": "e;f"}}},
	} {
		snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(data, nil))
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b"}, snap.Config.Items[0].Hosts)
		assert.Equal(t, []string{"c", "d"}, snap.Config.Named["x"].Hosts)
		assert.Equal(t, []string{"e", "f"}, snap.Config.Nested.Entry.Hosts)
		assert.Equal(t, SourceBase, snap.Provenance["items[0].hosts[0]"].Input.Kind)
	}
}

func TestAlias_RefusesCaseFoldCollisions(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[struct {
			A int `config:"a" alias:"NAME"`
			B int `config:"name"`
		}](),
		reflect.TypeFor[struct {
			B int `config:"name"`
			A int `config:"a" alias:"NAME"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"old"`
			B int `config:"b" alias:"OLD"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"A"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"K"`
			B int `config:"b" alias:"K"`
		}](),
	}
	for _, typ := range types {
		_, err := schema.Root(typ)
		require.ErrorIs(t, err, ErrSchema)
	}
}

func TestEnvTag_RecursiveSchemasTerminateAndValidate(t *testing.T) {
	type tree map[string]tree
	type list []list
	type cfg struct {
		Tree tree `config:"tree"`
		List list `config:"list"`
	}
	_, err := Load[cfg](t.Context())
	require.NoError(t, err)
	type node struct {
		Port     int    `config:"port" env:"PORT"`
		Children []node `config:"children"`
	}
	_, err = Load[node](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "children[*].port")
}

func TestDiagnostics_WithholdSensitiveMapContents(t *testing.T) {
	type badDefault struct {
		Secrets map[string]string `config:"secrets" default:"FAKE_CREDENTIAL=1,FAKE_CREDENTIAL=2"`
	}
	_, err := Load[badDefault](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
	type entry struct {
		Port int `config:"port" alias:"old"`
	}
	type cfg struct {
		Entries map[string]entry `config:"entries" sensitive:"true"`
	}
	for _, values := range []map[string]any{
		{"old": 1, "typo": 2}, {"old": 1, "port": 2}, {"port": "bad-value"},
	} {
		var logs bytes.Buffer
		var seen *UnknownKeysError
		_, err = Load[cfg](t.Context(), WithDefaults(map[string]any{"entries": map[string]any{"FAKE_CREDENTIAL": values}}),
			WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
			WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { seen = u; return u }))
		require.ErrorIs(t, err, ErrValidation)
		assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
		assert.NotContains(t, logs.String(), "FAKE_CREDENTIAL")
		if seen != nil {
			assert.Equal(t, []UnknownKey{{Key: "entries"}}, seen.Keys)
		}
	}
}

func TestValidation_WithholdsSensitiveOperands(t *testing.T) {
	type cfg struct {
		Password string `config:"password" validate:"eq=FAKE_CREDENTIAL"`
		Count    int    `config:"count" validate:"min=1"`
	}
	_, err := Load[cfg](t.Context())
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
	assert.Contains(t, err.Error(), "password(eq)")
	assert.Contains(t, err.Error(), "count(min=1)")
}

func TestAlias_ProviderAnnotationsFollowRewrite(t *testing.T) {
	type cfg struct {
		Port int `config:"port" alias:"old"`
	}
	p := &originProvider{data: map[string]any{"OLD": 80}, annotations: map[string]Source{"old": {Kind: SourceFlag, Name: "--old"}}}
	snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.NoError(t, err)
	assert.Equal(t, 80, snap.Config.Port)
	assert.Equal(t, origin(SourceFlag, "--old"), snap.Provenance["port"])
	p.annotations["port"] = Source{Kind: SourceFlag, Name: "--port"}
	_, err = LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.ErrorIs(t, err, ErrSource)
}

func TestJSONParser_RejectsInexactIntegers(t *testing.T) {
	for _, number := range []string{"18446744073709551617", "-9223372036854775809"} {
		_, err := jsontext.Parser{}.Unmarshal([]byte(`{"number":` + number + `}`))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), number)
	}
	file := filepath.Join(t.TempDir(), "config.json")
	configtest.WriteFile(t, file, `{"password":1e400}`)
	_, err := Load[struct {
		Password float64 `config:"password"`
	}](t.Context(), WithFile(file))
	require.ErrorIs(t, err, ErrFileParse)
	var pe *ParseError
	require.ErrorAs(t, err, &pe)
	assert.NotContains(t, pe.Err.Error(), "1e400")
}

func TestSep_CustomHookSeesSplitInput(t *testing.T) {
	type cfg struct {
		Tagged []string `config:"tagged" sep:";"`
		Plain  []string `config:"plain"`
	}
	var sawSplit bool
	hook := mapstructure.DecodeHookFuncType(func(from, to reflect.Type, data any) (any, error) {
		typeFor := reflect.TypeFor[[]string]()
		if to == typeFor {
			kind := from.Kind()
			if kind == reflect.Slice {
				sawSplit = true
			}
			kind = from.Kind()
			if kind == reflect.String {
				values := []string{"hook"}
				return values, nil
			}
		}
		return data, nil
	})
	got, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"tagged": "a;b", "plain": "a,b"}), WithDecodeHook(hook))
	require.NoError(t, err)
	assert.True(t, sawSplit)
	assert.Equal(t, []string{"a", "b"}, got.Tagged)
	assert.Equal(t, []string{"hook"}, got.Plain)
}

func TestEnv_RefusesWholeMapAndEntryTogether(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels" env:"LABELS"`
	}
	for _, whole := range []string{"APP_LABELS", "LABELS"} {
		for _, environ := range [][]string{{whole + "=a=FAKE_CREDENTIAL", "APP_LABELS_B=entry"}, {"APP_LABELS_B=entry", whole + "=a=FAKE_CREDENTIAL"}} {
			called := false
			_, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string { return environ }), WithUnknownKeys(func(context.Context, *UnknownKeysError) error { called = true; return nil }))
			require.ErrorIs(t, err, ErrValidation)
			assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
			assert.Contains(t, err.Error(), "set both a value and keys beneath it")
			assert.False(t, called)
		}
	}
}

func TestFileParser_SingleParserMigration(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
	}
	for _, suffix := range []string{".yaml", ".yml", ".json", ".custom"} {
		file := filepath.Join(t.TempDir(), "config"+suffix)
		configtest.WriteFile(t, file, "host=local\n")
		got, err := Load[cfg](t.Context(), WithRequiredFile(file), WithFileParser("", kvParser{}), WithFileParser(".yaml", nil), WithFileParser(".yml", nil), WithFileParser(".json", nil))
		require.NoError(t, err)
		assert.Equal(t, "local", got.Host)
	}
}

func TestProvenance_DiagnosticsWithholdSensitiveEntryNames(t *testing.T) {
	type cfg struct {
		Entries map[string]int `config:"entries" sensitive:"true"`
	}
	p := &originProvider{data: map[string]any{"entries": map[string]any{}}, annotations: map[string]Source{`entries["FAKE_CREDENTIAL"]`: {Kind: SourceFlag, Name: "--entry"}}}
	_, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.ErrorIs(t, err, ErrSource)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
}

func TestTags_ValidateElementsOfNonStringMaps(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" sensitive:"yes"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" env:"PORT"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" sep:";"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" example:"FAKE_EXAMPLE"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				A int `config:"a" alias:"b"`
				B int `config:"b"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Labels map[string]string `config:"labels" default:"invalid"`
			}
		}](),
	}
	for _, typ := range types {
		_, err := schema.Root(typ)
		require.ErrorIs(t, err, ErrSchema)
		assert.NotContains(t, err.Error(), "FAKE_EXAMPLE")
	}
}
