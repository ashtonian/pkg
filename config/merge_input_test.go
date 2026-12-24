package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type looseConfig struct {
	A any            `config:"a"`
	B any            `config:"b"`
	M map[string]int `config:"m"`
}

// A map a source holds under two keys merges as two maps: a higher source, or
// a dotted default, that sets a key of one leaves the other as it was.
func TestMerge_AMapHeldTwiceIsTwoMaps(t *testing.T) {
	shared := map[string]any{"x": 1}
	held := map[string]any{"a": shared, "b": shared}
	setA := WithOverrideProvider(configtest.MapSource{"a": map[string]any{"x": 2}}, nil)
	for name, opts := range map[string][]Option{
		"provider":         {WithBaseProvider(configtest.MapSource(held), nil), setA},
		"WithDefaults":     {WithDefaults(held), setA},
		"a dotted default": {WithDefaults(map[string]any{"a": shared, "b": shared, "a.x": 2})},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[looseConfig](t.Context(), opts...)
			require.NoError(t, err)
			assert.Equal(t, looseConfig{A: map[string]any{"x": 2}, B: map[string]any{"x": 1}}, *got)
			assert.Equal(t, map[string]any{"x": 1}, shared)
		})
	}
}

// A provider may return one map on every read. A load neither changes it nor
// hands any of it to the config, so changing a loaded config leaves the next
// load as the first.
func TestMerge_ConfigSharesNothingWithItsSource(t *testing.T) {
	source := func() configtest.MapSource {
		data := configtest.MapSource{
			"a": map[string]any{"hosts": []string{"h1"}, "list": []any{map[string]any{"k": 1}}},
			"b": &[]string{"p1"},
		}
		return data
	}
	data := source()
	opts := []Option{
		WithBaseProvider(data, nil),
		WithOverrideProvider(configtest.MapSource{"a": map[string]any{"added": true}}, nil),
	}
	first, err := Load[looseConfig](t.Context(), opts...)
	require.NoError(t, err)
	a := first.A.(map[string]any)
	assert.Equal(t, true, a["added"])
	a["hosts"].([]string)[0] = "changed"
	a["list"].([]any)[0].(map[string]any)["k"] = "changed"
	(*first.B.(*[]string))[0] = "changed"

	assert.Equal(t, source(), data)
	second, err := Load[looseConfig](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"hosts": []string{"h1"}, "list": []any{map[string]any{"k": 1}}, "added": true}, second.A)
}

// A source's nil map is a map a higher source sets keys of.
func TestMerge_OverANilMap(t *testing.T) {
	unset := map[string]any(nil)
	got, err := Load[looseConfig](t.Context(),
		WithBaseProvider(configtest.MapSource{"a": unset, "b": unset, "m": unset}, nil),
		WithOverrideProvider(configtest.MapSource{"a": map[string]any{"k": 1}, "m": map[string]any{"k": 1}}, nil))
	require.NoError(t, err)
	assert.Equal(t, looseConfig{A: map[string]any{"k": 1}, B: unset, M: map[string]int{"k": 1}}, *got)
}
