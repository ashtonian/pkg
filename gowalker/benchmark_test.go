package gowalker_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/ashtonian/pkg/gowalker"
	"github.com/ashtonian/pkg/gowalker/path"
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

func BenchmarkReadModes(b *testing.B) {
	row := accessRoot{Child: &child{N: 7}, Rows: map[string]child{}}
	s := schemaFor[accessRoot](b, engine(b))
	a := accessor(b, s, "Child.N")
	b.Run("typed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			n, err := a.GetAs[int](&row)
			if err != nil || n != 7 {
				b.Fatal(n, err)
			}
		}
	})
	b.Run("typed_pointer", func(b *testing.B) {
		pointerAccess := accessor(b, s, "Child")
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			got, err := pointerAccess.GetAs[*child](&row)
			if err != nil || got != row.Child {
				b.Fatal(got, err)
			}
		}
	})
	b.Run("typed_nil_interface", func(b *testing.B) {
		interfaceAccess := accessor(b, s, "Dynamic")
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			got, err := interfaceAccess.GetAs[any](&row)
			if err != nil || got != nil {
				b.Fatal(got, err)
			}
		}
	})
	b.Run("reflected", func(b *testing.B) {
		root := reflect.ValueOf(&row).Elem()
		b.ReportAllocs()
		for b.Loop() {
			_, err := a.GetValue(root)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("nil_ancestor", func(b *testing.B) {
		emptyRow := accessRoot{}
		b.ReportAllocs()
		for b.Loop() {
			v, err := a.Get(&emptyRow)
			if err != nil || v.State != gowalker.Missing {
				b.Fatal(v, err)
			}
		}
	})
	b.Run("missing_map_entry", func(b *testing.B) {
		a := accessor(b, s, `Rows["absent"].N`)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			v, err := a.Get(&row)
			if err != nil || v.State != gowalker.Missing {
				b.Fatal(v, err)
			}
		}
	})
}

func BenchmarkWriteModes(b *testing.B) {
	s := schemaFor[accessRoot](b, engine(b))
	a := accessor(b, s, "Child.N")
	b.Run("allocate_pointer", func(b *testing.B) {
		row := accessRoot{}
		option := gowalker.WithPointerAllocation()
		b.ReportAllocs()
		for b.Loop() {
			row.Child = nil
			err := a.Set(&row, 7, option)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("checked_number", func(b *testing.B) {
		row := accessRoot{Child: &child{}}
		option := gowalker.WithCheckedNumbers()
		b.ReportAllocs()
		for b.Loop() {
			err := a.Set(&row, int64(7), option)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkResolve(b *testing.B) {
	s := schemaFor[accessRoot](b, engine(b))
	p := path.Of(path.Field("Rows"), path.Key("one"), path.Field("N"))
	b.Run("typed", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := s.Resolve(p)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("text", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := s.ResolveText(`Rows["one"].N`)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkOneCall(b *testing.B) {
	row := accessRoot{Child: &child{N: 7}}
	b.ReportAllocs()
	for b.Loop() {
		_, err := gowalker.Get(&row, "Child.N")
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkWalkCollection(b *testing.B) {
	for _, size := range []int{0, 32, 1024} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			values := make(map[string]int, size)
			for i := range size {
				values[fmt.Sprintf("key-%04d", i)] = i
			}
			s := schemaFor[map[string]int](b, engine(b))
			visitor := func(gowalker.ValueVisit) (gowalker.Control, error) { return gowalker.Continue, nil }
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				err := s.WalkValue(&values, visitor)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

type deepNode struct {
	Name string
	Next *deepNode
}

// BenchmarkWalkDepth walks the same number of values as one chain and as many
// short ones, so what a path costs by its depth shows.
func BenchmarkWalkDepth(b *testing.B) {
	schema := schemaFor[[]*deepNode](b, engine(b))
	for _, depth := range []int{1, 4, 16} {
		roots := make([]*deepNode, 16/depth)
		for i := range roots {
			for range depth {
				roots[i] = &deepNode{Name: "node", Next: roots[i]}
			}
		}
		for _, reads := range []bool{false, true} {
			b.Run(fmt.Sprintf("%d/reads=%t", depth, reads), func(b *testing.B) {
				visitor := func(visit gowalker.ValueVisit) (gowalker.Control, error) {
					if reads {
						visit.Path.Steps()
					}
					return gowalker.Continue, nil
				}
				b.ReportAllocs()
				for b.Loop() {
					err := schema.WalkValue(&roots, visitor)
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkFullCache(b *testing.B) {
	types := make([]reflect.Type, 257)
	for i := range types {
		types[i] = reflect.StructOf([]reflect.StructField{{Name: "N", Type: reflect.TypeFor[int](), Tag: reflect.StructTag(fmt.Sprintf(`fixture:"%d"`, i))}})
	}
	e := engine(b)
	for _, typ := range types[:256] {
		_, err := e.CompileType(typ)
		if err != nil {
			b.Fatal(err)
		}
	}
	for _, fixture := range []struct {
		name string
		typ  reflect.Type
	}{{"hit", types[0]}, {"uncached", types[256]}} {
		b.Run(fixture.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, err := e.CompileType(fixture.typ)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkAccessField(b *testing.B) {
	s := schemaFor[accessRoot](b, engine(b))
	field, _ := s.Root().Lookup("Child")
	_, accessFieldErr := s.AccessField(field)
	if accessFieldErr != nil {
		b.Fatal(accessFieldErr)
	}
	b.Run("serial", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := s.AccessField(field)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				_, err := s.AccessField(field)
				if err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

func BenchmarkAccessName(b *testing.B) {
	s := schemaFor[accessRoot](b, engine(b))
	_, err := s.AccessName("Child")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		_, err = s.AccessName("Child")
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkFieldTags(b *testing.B) {
	type row struct {
		ID int `db:"id"`
	}
	s := schemaFor[row](b, engine(b))
	f, _ := s.Root().Lookup("ID")
	b.ReportAllocs()
	for b.Loop() {
		value, ok := f.Tags().Lookup("db")
		if !ok || value != "id" {
			b.Fatal(value, ok)
		}
	}
}

func BenchmarkFieldTag(b *testing.B) {
	type row struct {
		ID int `db:"id,pk"`
	}
	s := schemaFor[row](b, engine(b))
	f, _ := s.Root().Lookup("ID")
	b.ReportAllocs()
	for b.Loop() {
		tag, ok := f.Tag("db")
		if !ok || !tag.Has("pk") {
			b.Fatal(tag, ok)
		}
	}
}

func BenchmarkTypeCacheHit(b *testing.B) {
	cache := gowalker.NewTypeCache(engine(b), func(s *gowalker.Schema) (int, error) {
		n := len(s.Root().Fields())
		return n, nil
	})
	_, forErr := cache.For[accessRoot]()
	if forErr != nil {
		b.Fatal(forErr)
	}
	b.Run("serial", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, err := cache.For[accessRoot]()
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	// Concurrent row scans read one type's entry from every goroutine.
	b.Run("parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				_, err := cache.For[accessRoot]()
				if err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

func BenchmarkCachedCompileParallel(b *testing.B) {
	e := engine(b)
	_, err := e.Compile[accessRoot]()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_, err := e.Compile[accessRoot]()
			if err != nil {
				b.Error(err)
				return
			}
		}
	})
}

func BenchmarkLocate(b *testing.B) {
	s := schemaFor[accessRoot](b, engine(b))
	a := accessor(b, s, "Child.N")
	b.Run("through_pointer", func(b *testing.B) {
		row := accessRoot{Child: &child{}}
		root := reflect.ValueOf(&row).Elem()
		b.ReportAllocs()
		for b.Loop() {
			_, err := a.Locate(root)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("allocate_pointer", func(b *testing.B) {
		row := accessRoot{}
		root := reflect.ValueOf(&row).Elem()
		option := gowalker.WithPointerAllocation()
		b.ReportAllocs()
		for b.Loop() {
			row.Child = nil
			_, err := a.Locate(root, option)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
	// The same location by hand, as a library walking an index route does.
	b.Run("reflect_baseline", func(b *testing.B) {
		row := accessRoot{Child: &child{}}
		root := reflect.ValueOf(&row).Elem()
		b.ReportAllocs()
		for b.Loop() {
			v := root.Field(0)
			if v.IsNil() {
				b.Fatal("nil")
			}
			field := v.Elem().Field(0)
			if !field.CanSet() {
				b.Fatal("unsettable")
			}
		}
	})
}
