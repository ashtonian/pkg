package schema

import (
	"reflect"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type keyedLimits struct {
	Max    int `config:"max"`
	hidden int
}

type keyedBase struct {
	Region string `config:"region"`
	Skip   string `config:"-"`
}

type keyedNested struct {
	Base   keyedBase    `config:",squash"`
	Zone   *string      `config:"zone"`
	Limits *keyedLimits `config:",squash"`
}

type keyedService struct {
	Nested keyedNested            `config:",squash"`
	Name   string                 `config:"name"`
	Peers  map[string]keyedLimits `config:"peers"`
	Origin keyedLimits            `config:"origin"`
	Rest   map[string]any         `config:",remain"`
}

// The decoder sets the keys the schema names, and no others.
func TestStructShapes_KeysAreTheSchemas(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[keyedLimits](), reflect.TypeFor[keyedBase](), reflect.TypeFor[keyedNested](), reflect.TypeFor[keyedService](),
	} {
		t.Run(typ.Name(), func(t *testing.T) {
			root, err := Of(typ)
			require.NoError(t, err)
			var named []string
			for _, f := range root.Fields {
				named = append(named, f.Key)
			}
			section := structShapes{}.Section(typ)
			var set []string
			for _, f := range section.Fields {
				set = append(set, f.Key)
				held := typ.FieldByIndex(f.Index)
				assert.Equal(t, held.Type, f.Type)
			}
			slices.Sort(named)
			slices.Sort(set)
			assert.Equal(t, named, set)
		})
	}
}

func TestStructShapes_Entries(t *testing.T) {
	zone := "a"
	v := keyedService{
		Nested: keyedNested{Base: keyedBase{Region: "eu", Skip: "s"}, Zone: &zone, Limits: &keyedLimits{Max: 3, hidden: 1}},
		Name:   "api",
		Rest:   map[string]any{"extra": 1},
	}
	entries := structShapes{}.Entries(reflect.ValueOf(v))
	want := map[string]any{
		"region": "eu", "zone": &zone, "max": 3, "name": "api", "peers": map[string]keyedLimits(nil), "origin": keyedLimits{}, "extra": 1,
	}
	assert.Equal(t, want, entries)
}
