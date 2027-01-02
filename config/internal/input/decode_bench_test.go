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
	b.ReportAllocs()
	for b.Loop() {
		var out configtest.BenchGateway
		_, err := Decode(nil, root, tree, reflect.ValueOf(&out).Elem())
		if err != nil {
			b.Fatal(err)
		}
	}
}
