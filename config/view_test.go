package config

import (
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

type ViewInlineCycle struct {
	Next *ViewInlineCycle `config:",squash"`
}

func TestViewRejectsRecursiveSquash(t *testing.T) {
	_, err := Load[ViewInlineCycle](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	require.ErrorIs(t, err, gowalker.ErrSchema)
}

func TestViewRejectsFoldedCanonicalCollisions(t *testing.T) {
	for _, names := range [][2]string{{"Port", "PORT"}, {"S", "ſ"}, {"K", "K"}, {"σ", "ς"}} {
		t.Run(names[0]+"/"+names[1], func(t *testing.T) {
			typ := reflect.StructOf([]reflect.StructField{
				{Name: "A", Type: reflect.TypeFor[int](), Tag: reflect.StructTag(`config:"` + names[0] + `"`)},
				{Name: "B", Type: reflect.TypeFor[int](), Tag: reflect.StructTag(`config:"` + names[1] + `"`)},
			})
			_, err := schema.Of(typ)
			require.ErrorIs(t, err, ErrSchema)
			var conflict *gowalker.NameConflict
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, names[1], conflict.Name)
		})
	}
}

func TestViewValidatesEmptySquashOwnerTags(t *testing.T) {
	type config struct {
		Empty struct{} `config:",squash" sensitive:"yes"`
	}
	_, err := Load[config](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	require.Contains(t, err.Error(), `sensitive:"yes"`)
}

func TestViewConcurrentPublicationAndCopiedCatalog(t *testing.T) {
	type config struct {
		Port int `config:"port" alias:"listen"`
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			n, err := schema.Root(reflect.TypeFor[config]())
			if err != nil {
				t.Error(err)
				return
			}
			f, alias := n.Lookup("LISTEN")
			if f == nil || !alias || f.Key != "port" {
				t.Errorf("lookup returned %v, %v", f, alias)
			}
			fields := Fields[config]()
			fields[0].Index[0] = 99
		})
	}
	wg.Wait()
	require.Equal(t, []int{0}, Fields[config]()[0].Index)
}
