package config_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type endpoint struct {
	Path string `config:"path"`
	Port int    `config:"port"`
}

type upstream struct {
	URL      string `config:"url"`
	Password string `config:"password"`
}

type vaulted struct {
	Routes []endpoint `config:"routes"`
}

type structTextCfg struct {
	Routes    []endpoint          `config:"routes"`
	Pointers  []*endpoint         `config:"pointers"`
	ByName    map[string]endpoint `config:"by_name"`
	One       endpoint            `config:"one"`
	Upstreams []upstream          `config:"upstreams"`
	Tagged    []endpoint          `config:"tagged" format:"json"`
	Ports     []int               `config:"ports"`
	Vault     map[string]vaulted  `config:"vault" sensitive:"true"`
}

const (
	listHint   = `a list of structs takes one JSON value from a field tagged format:"json"`
	mapHint    = `a map of structs takes one JSON value from a field tagged format:"json"`
	structHint = `a struct takes one JSON value from a field tagged format:"json"`
	anyHint    = `takes one JSON value`
)

func loadStructText(t *testing.T, values map[string]any, opts ...config.Option) error {
	t.Helper()
	_, err := config.Load[structTextCfg](t.Context(), append(opts, config.WithDefaults(values))...)
	return err
}

// Text set for a struct, or a list or map of them, fails naming the tag
// that lets one string set the field.
func TestStructFromText_NamesTheFormatTag(t *testing.T) {
	const got = `expected a map or struct, got "string"`
	for name, tc := range map[string]struct {
		key, text, want string
	}{
		"list":                   {"routes", `[{"path":"/api"}]`, "'routes[0]' " + got + "; routes: " + listHint},
		"list of pointers":       {"pointers", `[{"path":"/api"}]`, "'pointers[0]' " + got + "; pointers: " + listHint},
		"map":                    {"by_name", `{"a":{"path":"/api"}}`, "'by_name' expected type 'map[string]config_test.endpoint', got unconvertible type 'string'; by_name: " + mapHint},
		"struct":                 {"one", `{"path":"/api"}`, "'one' " + got + "; one: " + structHint},
		"that may hold a secret": {"upstreams", configtest.LeakedSecret, "'upstreams[0]' cannot be decoded into config_test.upstream (it may hold a sensitive value, so the value is not shown); upstreams: " + listHint},
	} {
		t.Run(name, func(t *testing.T) {
			err := loadStructText(t, map[string]any{tc.key: tc.text})
			require.ErrorIs(t, err, config.ErrValidation)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		})
	}
}

func TestStructFromText_Variable(t *testing.T) {
	vars := []string{`APP_ROUTES=[{"path":"/api","port":1}]`}
	environ := func() []string { return vars }
	_, err := config.Load[structTextCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
	require.ErrorIs(t, err, config.ErrValidation)
	want := "'routes[0]' expected a map or struct, got \"string\"; routes: " + listHint + "\n" +
		"'routes[1]' expected a map or struct, got \"string\""
	assert.Contains(t, err.Error(), want, "commas split the text, and the hint is given once")
	var de *mapstructure.DecodeError
	require.ErrorAs(t, err, &de)
	assert.Equal(t, "routes[0]", de.Name())
}

// A key inside a sensitive map is not named, by the hint either.
func TestStructFromText_WithheldKey(t *testing.T) {
	err := loadStructText(t, map[string]any{"vault": map[string]any{configtest.LeakedSecret: map[string]any{"routes": "/api"}}})
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'vault' cannot be decoded (sensitive contents are not shown); "+listHint)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
}

// The tag is no answer where the value is not one string set for the field.
func TestStructFromText_NoHint(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"a list holding text":     {"routes": []any{"/api"}},
		"a map holding text":      {"by_name": map[string]any{"a": "/api"}},
		"a number":                {"routes": 5},
		"a field already tagged":  {"tagged": `"text"`},
		"a list of plain values":  {"ports": "http"},
		"a value within a struct": {"one": map[string]any{"port": "http"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := loadStructText(t, values)
			require.ErrorIs(t, err, config.ErrValidation)
			assert.NotContains(t, err.Error(), anyHint)
		})
	}
}

// A decode hook that reads text for the struct reports what is wrong with
// the text itself.
func TestStructFromText_DecodeHookSpeaksForItself(t *testing.T) {
	target := reflect.TypeFor[endpoint]()
	hook := func(_, to reflect.Type, data any) (any, error) {
		_, isText := data.(string)
		if !isText || to != target {
			return data, nil
		}
		err := errors.New("an endpoint is host:port")
		return nil, err
	}
	err := loadStructText(t, map[string]any{"one": "db"}, config.WithDecodeHook(hook))
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'one' an endpoint is host:port")
	assert.NotContains(t, err.Error(), anyHint)
}
