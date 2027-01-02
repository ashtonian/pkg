package input

import (
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// BenchmarkDecode is the decode of the large benchmark config alone, from the
// tree a load hands it.
func BenchmarkDecode(b *testing.B) {
	t := reflect.TypeFor[configtest.BenchGateway]()
	root, err := schema.Of(t)
	if err != nil {
		b.Fatal(err)
	}
	walk := KeyWalk{Schema: root}
	tree, err := walk.Source("benchmark", t, configtest.BenchRoutes(configtest.BenchRouteName))
	if err != nil {
		b.Fatal(err)
	}
	b.Run("mapstructure", func(b *testing.B) {
		hook := schema.BuiltinDecodeHook()
		b.ReportAllocs()
		for b.Loop() {
			var out configtest.BenchGateway
			_, err := Decode(hook, root, tree, &out)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("plan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var out configtest.BenchGateway
			result := schema.PlanOf(t).Decode(tree, reflect.ValueOf(&out).Elem(), nil)
			if len(result.Failures) > 0 {
				b.Fatal(result.Failures[0].Cause)
			}
		}
	})
}
