package config

import (
	"errors"
	"net/netip"
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errNoSuchRegion = errors.New("no such region")

// regionName reads text, and knows one region.
type regionName string

func (r *regionName) UnmarshalText(text []byte) error {
	if string(text) != "eu" {
		return errNoSuchRegion
	}
	*r = regionName(text)
	return nil
}

func TestDecodeError(t *testing.T) {
	type pool struct {
		Size int `config:"size"`
	}
	type cfg struct {
		Region regionName        `config:"region"`
		Secret regionName        `config:"secret"`
		Pools  map[string]pool   `config:"pools"`
		Tokens map[string]string `config:"tokens"`
	}
	for name, tt := range map[string]struct {
		source map[string]any
		key    string
		typ    reflect.Type
		text   string
		cause  bool // whether errors.Is reaches errNoSuchRegion
	}{
		"a type's own error": {
			source: map[string]any{"region": "mars"},
			key:    "region", typ: reflect.TypeFor[regionName](), text: "no such region", cause: true,
		},
		"a type's own error on a sensitive field": {
			source: map[string]any{"secret": "mars"},
			key:    "secret", typ: reflect.TypeFor[regionName](), text: "cannot be decoded into config.regionName (the value is sensitive and not shown)",
		},
		"a key holding a dot": {
			source: map[string]any{"pools": map[string]any{"a.b": map[string]any{"size": "many"}}},
			key:    `pools["a.b"].size`, typ: reflect.TypeFor[int](), text: "cannot parse value as 'int': strconv.ParseInt: invalid syntax",
		},
		"a key of a sensitive map": {
			source: map[string]any{"tokens": map[string]any{configtest.LeakedSecret: []any{1}}},
			key:    "tokens", typ: reflect.TypeFor[map[string]string](), text: "cannot be decoded (sensitive contents are not shown)",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource(tt.source), nil), WithSkipValidation())
			require.ErrorIs(t, err, ErrValidation)
			var failed *DecodeError
			require.ErrorAs(t, err, &failed)
			assert.Equal(t, tt.key, failed.Key)
			assert.Equal(t, tt.typ, failed.Type)
			require.EqualError(t, failed.Err, tt.text)
			assert.Equal(t, tt.cause, errors.Is(err, errNoSuchRegion))
		})
	}
}

// A map hands its entries over in no order, and a load's error still reads the
// same each time.
func TestLoad_DecodeErrorsOfAMapAreInKeyOrder(t *testing.T) {
	type cfg struct {
		Ports map[string]int `config:"ports"`
	}
	source := configtest.MapSource{"ports": map[string]any{"d": "x", "a": "x", "c": 1, "e": "x", "b": "x"}}
	want := `config validation: decoding failed due to the following error(s):

'ports["a"]' cannot parse value as 'int': strconv.ParseInt: invalid syntax
'ports["b"]' cannot parse value as 'int': strconv.ParseInt: invalid syntax
'ports["d"]' cannot parse value as 'int': strconv.ParseInt: invalid syntax
'ports["e"]' cannot parse value as 'int': strconv.ParseInt: invalid syntax`
	for range 20 {
		_, err := Load[cfg](t.Context(), WithBaseProvider(source, nil), WithSkipValidation())
		require.EqualError(t, err, want)
	}
}

// A hook that returns nil, or a reflect.Value of nothing, leaves its field
// unset.
func TestWithDecodeHook_ReturningNilLeavesTheFieldUnset(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	for name, nothing := range map[string]any{"nil": nil, "no value": reflect.Value{}} {
		t.Run(name, func(t *testing.T) {
			hook := func(from, to reflect.Value) (any, error) {
				kind := to.Kind()
				if kind == reflect.Int {
					return nothing, nil
				}
				data := from.Interface()
				return data, nil
			}
			source := configtest.MapSource{"port": 90}
			c, err := Load[cfg](t.Context(), WithBaseProvider(source, nil), WithDecodeHook(hook), WithSkipValidation())
			require.NoError(t, err)
			assert.Zero(t, c.Port)
		})
	}
}

// A value of another shape than its field's is refused, not reshaped into one
// that fits, whoever gives it.
func TestLoad_RefusesAnotherShape(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Labels map[string]string `config:"labels"`
		Named  map[string]item   `config:"named"`
		Items  []item            `config:"items"`
		Ports  []int             `config:"ports"`
		Pair   [2]item           `config:"pair"`
	}
	for name, tt := range map[string]struct {
		source map[string]any
		want   string
	}{
		"a list of maps for a map": {
			source: map[string]any{"labels": []any{map[string]any{"team": "core"}, map[string]any{"tier": "1"}}},
			want:   "'labels' expected type 'map[string]string', got unconvertible type '[]interface {}'",
		},
		"a list of entries' text for a map": {
			source: map[string]any{"labels": []any{"team=core", "tier=1"}},
			want:   "'labels' expected type 'map[string]string', got unconvertible type '[]interface {}'",
		},
		"a list of maps for a map of structs": {
			source: map[string]any{"named": []any{map[string]any{"a": map[string]any{"port": 80}}}},
			want:   "'named' expected type 'map[string]config.item', got unconvertible type '[]interface {}'",
		},
		"a map for a list of structs": {
			source: map[string]any{"items": map[string]any{"port": 80}},
			want:   "'items' expected type '[]config.item', got unconvertible type 'map[string]interface {}'",
		},
		"a map for a list": {
			source: map[string]any{"ports": map[string]any{"http": 80}},
			want:   "'ports' expected type '[]int', got unconvertible type 'map[string]interface {}'",
		},
		"a struct for a map": {
			source: map[string]any{"labels": item{Port: 80}},
			want:   "'labels' expected type 'map[string]string', got unconvertible type 'config.item'",
		},
		"a struct with nothing exported for a map": {
			source: map[string]any{"labels": netip.MustParseAddr("192.0.2.1")},
			want:   "'labels' expected type 'map[string]string', got unconvertible type 'netip.Addr'",
		},
		"a map for an array": {
			source: map[string]any{"pair": map[string]any{"port": 80}},
			want:   "'pair' expected type '[2]config.item', got unconvertible type 'map[string]interface {}'",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource(tt.source), nil), WithSkipValidation())
			require.EqualError(t, err, "config validation: decoding failed due to the following error(s):\n\n"+tt.want)
		})
	}
}

// A source that writes one word for no entries and no elements, as a
// language with one empty collection does, clears a map or a list with either.
func TestLoad_AnEmptyCollectionFillsEither(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels"`
		Ports  []int             `config:"ports"`
	}
	source := configtest.MapSource{"labels": []any{}, "ports": map[string]any{}}
	c, err := Load[cfg](t.Context(), WithBaseProvider(source, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, cfg{Labels: map[string]string{}, Ports: []int{}}, *c)
}
