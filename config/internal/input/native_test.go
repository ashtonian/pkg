package input

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/schema"
)

// TreeKey reads a decoder name against the keys present, so a map key
// holding "." or "]" is placed exactly, a source key under a struct holding
// one is not read as a field's key it begins with, and one that cannot be
// told apart is reported by its proven prefix.
func TestTreeKey(t *testing.T) {
	type inner struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Pools  []inner          `config:"pools"`
		Byname map[string]inner `config:"byname"`
		Value  any              `config:"value"`
		Server inner            `config:"server"`
		Other  inner            `config:"other"`
		Both   inner            `config:"both"`
	}
	root, err := schema.Root(reflect.TypeFor[cfg]())
	require.NoError(t, err)
	tree := map[string]any{
		"pools":  []any{map[string]any{"port": 1}},
		"byname": map[string]any{"a.b": map[string]any{"port": 1}, "x]": map[string]any{}, "x": map[string]any{}, "x].y[x": map[string]any{}},
		"value":  map[string]any{"k": 1},
		"server": map[string]any{"port": 1},
		"other":  map[string]any{"port.x": 1, "port[0]": 2},
		"both":   map[string]any{"port": 1, "port.x": 2},
	}
	for _, tt := range []struct {
		name  string
		key   string
		exact bool
	}{
		{"pools[0].port", "pools[0].port", true},
		{"byname[a.b].port", `byname["a.b"].port`, true},
		{"byname[x]]", `byname["x]"]`, true},
		{"byname[x].y[x].port", "byname", false}, // two present keys fit: x, and x].y[x
		{"byname[missing].port", "byname", false},
		{"value[k]", "value", false}, // beneath an interface, the value's own keys
		{"server.port", "server.port", true},
		{"other.port.x", "other", false}, // the tree holds port.x, not port
		{"other.port[0]", "other", false},
		{"both.port.x", "both", false}, // two present keys fit: port, and port.x
	} {
		p, _, _, exact := TreeKey(root, tree, tt.name)
		assert.Equal(t, tt.key, p.String(), tt.name)
		assert.Equal(t, tt.exact, exact, tt.name)
	}
}
