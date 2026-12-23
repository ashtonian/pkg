package schema

import (
	"reflect"
	"testing"
)

// A type's schema compiles the type once: its sections, collection elements
// included, are nodes of that compiled graph, and their accessors read a
// section or element in hand.
func TestSchema_CompilesOnlyTheRoot(t *testing.T) {
	type section struct {
		Port int `koanf:"port"`
	}
	type entry struct {
		Name string `koanf:"name"`
	}
	type cfg struct {
		Server section            `koanf:"server"`
		Items  []entry            `koanf:"items"`
		ByName map[string]*entry  `koanf:"by_name"`
		Nested map[string][]entry `koanf:"nested"`
	}
	before := configView.CacheStats().Entries
	root, err := Root(reflect.TypeFor[cfg]())
	if err != nil {
		t.Fatal(err)
	}
	compiled := configView.CacheStats().Entries - before
	if compiled != 1 {
		t.Errorf("building the schema compiled %d types", compiled)
	}
	items := root.ByKey["items"].Node.Elem
	if items != root.ByKey["by_name"].Node.Elem || items != root.ByKey["nested"].Node.Elem.Elem {
		t.Error("one element type has several nodes")
	}
	name, err := items.ByKey["name"].Value(reflect.ValueOf(entry{Name: "x"}))
	unexpected := err != nil || name.Interface() != "x"
	if unexpected {
		t.Errorf("an element's field reads %v, %v", name, err)
	}
}
