package gowalker_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
)

func BenchmarkCompile(b *testing.B) {
	fields := make([]reflect.StructField, 128)
	for i := range fields {
		fields[i] = reflect.StructField{Name: fmt.Sprintf("Field%d", i), Type: reflect.TypeFor[string]()}
	}
	for _, fixture := range []struct {
		name string
		typ  reflect.Type
	}{
		{"recursive", reflect.TypeFor[recursive]()},
		{"128_fields", reflect.StructOf(fields)},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			e := engine(b, gowalker.WithCacheCapacity(0))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, err := e.CompileType(fixture.typ)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCachedCompile(b *testing.B) {
	e := engine(b)
	schemaFor[accessRoot](b, e)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := e.Compile[accessRoot]()
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGet(b *testing.B) {
	row := accessRoot{Child: &child{N: 7}, Rows: map[string]child{"one": {N: 7}}, Dynamic: &child{N: 7}}
	schema := schemaFor[accessRoot](b, engine(b))
	for _, text := range []string{"Child.N", "Rows[\"one\"].N", "Dynamic.N"} {
		b.Run(text, func(b *testing.B) {
			a := accessor(b, schema, text)
			_, err := a.Get(&row)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, err = a.Get(&row)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkSet(b *testing.B) {
	row := accessRoot{Child: &child{}, Rows: map[string]child{"one": {}}, Dynamic: child{}}
	schema := schemaFor[accessRoot](b, engine(b))
	for _, text := range []string{"Child.N", "Rows[\"one\"].N", "Dynamic.N"} {
		b.Run(text, func(b *testing.B) {
			a := accessor(b, schema, text)
			err := a.Set(&row, 1)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				err = a.Set(&row, 2)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkWalk(b *testing.B) {
	row := accessRoot{Child: &child{}, Rows: map[string]child{"one": {}}, Dynamic: child{}}
	schema := schemaFor[accessRoot](b, engine(b))
	b.Run("type", func(b *testing.B) {
		visitor := func(gowalker.TypeVisit) (gowalker.Control, error) { return gowalker.Continue, nil }
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			err := schema.WalkType(visitor)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("value", func(b *testing.B) {
		visitor := func(gowalker.ValueVisit) (gowalker.Control, error) { return gowalker.Continue, nil }
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			err := schema.WalkValue(&row, visitor)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkShapeIsCanonicalJSONKey(b *testing.B) {
	for _, probe := range []struct {
		name string
		typ  reflect.Type
		key  string
	}{
		{"string", reflect.TypeFor[string](), "tenant-42"},
		{"int64", reflect.TypeFor[int64](), "-9223372036854775808"},
		{"uint8/noncanonical", reflect.TypeFor[uint8](), "007"},
	} {
		b.Run(probe.name, func(b *testing.B) {
			schema, err := gowalker.CompileType(probe.typ)
			if err != nil {
				b.Fatal(err)
			}
			key, name := schema.Root(), []byte(probe.key)
			b.ReportAllocs()
			for b.Loop() {
				key.IsCanonicalJSONKey(name)
			}
		})
	}
}

func BenchmarkShapeMatch(b *testing.B) {
	root := schemaFor[matchPromoted](b, engine(b, gowalker.WithJSONFields("json"), gowalker.DropTies())).Root()
	for _, name := range []string{"ALPHA", "Alpha", "epsilon"} {
		b.Run(name, func(b *testing.B) {
			bytes := []byte(name)
			b.ReportAllocs()
			for b.Loop() {
				root.MatchBytes(bytes)
			}
		})
	}
}
