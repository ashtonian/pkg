package config

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type fieldForInner struct {
	Port  int    `config:"port" desc:"listen port"`
	Token string `config:"token"`
}

type FieldForSquashed struct {
	Region string `config:"region"`
}

type fieldForCfg struct {
	FieldForSquashed `config:",squash"`
	DB               fieldForInner            `config:"db"`
	Items            []fieldForInner          `config:"items"`
	Named            map[string]fieldForInner `config:"named"`
	Limits           map[string]int           `config:"limits"`
	Fixed            [2]int                   `config:"fixed"`
	Value            any                      `config:"value"`
	Started          time.Time                `config:"started"`
	Secret           fieldForInner            `config:"secret" sensitive:"true"`
}

func TestFieldFor(t *testing.T) {
	f, err := FieldFor[fieldForCfg]("db.port")
	require.NoError(t, err)
	assert.Equal(t, "db.port", f.Path)
	assert.Equal(t, "listen port", f.Tag.Get("desc"))
	assert.Equal(t, []int{1, 0}, f.Index)

	f, err = FieldFor[fieldForCfg]("region")
	require.NoError(t, err)
	assert.Equal(t, []int{0, 0}, f.Index, "a squashed struct's field keeps its index through the squash")

	f, err = FieldFor[fieldForCfg]("items[3].port")
	require.NoError(t, err)
	assert.Equal(t, "items[*].port", f.Path)
	assert.Equal(t, reflect.TypeFor[int](), f.Type)
	assert.Nil(t, f.Index)

	f, err = FieldFor[fieldForCfg](`named["password"].port`)
	require.NoError(t, err)
	assert.Equal(t, "named[*].port", f.Path)
	assert.True(t, f.Sensitive, "a credential-named map key covers what is beneath it")

	f, err = FieldFor[fieldForCfg](`limits["/upload"]`)
	require.NoError(t, err)
	assert.Equal(t, "limits[*]", f.Path)

	f, err = FieldFor[fieldForCfg](`value["x"][0]`)
	require.NoError(t, err)
	assert.Equal(t, "value", f.Path, "the interface's field owns what its value holds")

	f, err = FieldFor[fieldForCfg]("secret.port")
	require.NoError(t, err)
	assert.True(t, f.Sensitive)

	f, err = FieldFor[fieldForCfg]("db.token")
	require.NoError(t, err)
	assert.True(t, f.Sensitive)

	for _, bad := range []string{"db.nope", "db[0]", `items["a"]`, "fixed[2]", "db.port.x", "named[0]"} {
		_, err := FieldFor[fieldForCfg](bad)
		assert.ErrorIs(t, err, ErrKey, bad)
	}
}

func TestSchema_RejectsKeysThatCannotBeToldApart(t *testing.T) {
	type dotted struct {
		A int `config:"a.b"`
	}
	type twice struct {
		A int `config:"x"`
		B int `config:"x"`
	}
	_, err := FieldFor[dotted]("a")
	require.ErrorIs(t, err, ErrSchema)
	_, err = Diff[twice](nil, nil)
	require.ErrorIs(t, err, ErrSchema)
	_, err = Diff[int](nil, nil)
	require.ErrorIs(t, err, ErrSchema)
}

func TestDiff_ChangeCarriesEveryField(t *testing.T) {
	configtest.AssertCarried(t, asChange)
}
