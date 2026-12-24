package schema

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/gowalker"
)

func TestViewAccessPreservesCapabilitiesAndMissingState(t *testing.T) {
	type Inner struct {
		Port int `config:"port"`
	}
	type config struct {
		*Inner `config:",squash" sensitive:"true"`
	}
	n, err := Root(reflect.TypeFor[config]())
	require.NoError(t, err)
	f := n.ByKey["port"]
	require.True(t, f.tagged)
	var missing config
	_, err = f.Value(reflect.ValueOf(&missing).Elem())
	require.ErrorIs(t, err, gowalker.ErrMissing)
	require.Nil(t, missing.Inner)
	got := config{Inner: &Inner{Port: 80}}
	v, err := f.Value(reflect.ValueOf(&got).Elem())
	require.NoError(t, err)
	require.True(t, v.CanAddr())
	require.True(t, v.CanSet())
	require.Same(t, &got.Port, v.Addr().Interface())
}
