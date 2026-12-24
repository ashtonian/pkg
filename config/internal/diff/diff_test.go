package diff

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// configs is Configs with each change as this layer builds it.
func configs[T any](old, next *T) ([]Change, error) {
	changes, err := Configs(old, next, func(c Change) Change { return c })
	return changes, err
}

func changeKeys(changes []Change) []string {
	keys := make([]string, len(changes))
	for i, c := range changes {
		keys[i] = c.Key
	}
	return keys
}

// Values that render to the same text are still different values.
func TestDiff_ComparesValuesNotText(t *testing.T) {
	type cfg struct {
		Tags  []string `config:"tags"`
		Value any      `config:"value"`
	}
	a := &cfg{Tags: []string{"a,b"}, Value: 1}
	b := &cfg{Tags: []string{"a", "b"}, Value: "1"}
	changes, err := configs(a, b)
	require.NoError(t, err)
	assert.Equal(t, []string{"tags[0]", "tags[1]", "value"}, changeKeys(changes))
	assert.Equal(t, "int", changes[2].Old.Type)
	assert.Equal(t, "string", changes[2].New.Type)

	changes, err = configs(a, a)
	require.NoError(t, err)
	assert.Empty(t, changes)
}

func TestDiff_Collections(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Items  []item          `config:"items"`
		Named  map[string]item `config:"named"`
		Limits map[string]int  `config:"limits"`
		Opt    *item           `config:"opt"`
	}
	a := &cfg{
		Items:  []item{{1}, {2}, {3}},
		Named:  map[string]item{"x": {1}, "a.b": {2}},
		Limits: nil,
	}
	b := &cfg{
		Items:  []item{{1}, {3}},
		Named:  map[string]item{"x": {9}},
		Limits: map[string]int{},
		Opt:    &item{Port: 5},
	}
	changes, err := configs(a, b)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"items[1].port",
		"items[2]", "items[2].port",
		`named["a.b"]`, `named["a.b"].port`,
		`named["x"].port`,
		"limits",
		"opt", "opt.port",
	}, changeKeys(changes))

	byKey := map[string]Change{}
	for _, c := range changes {
		byKey[c.Key] = c
	}
	removed := byKey["items[2]"]
	assert.True(t, removed.Structural)
	assert.True(t, removed.Old.Present)
	assert.False(t, removed.New.Present)
	assert.Equal(t, "items[*]", removed.Field.Path)

	assert.Equal(t, Value{Present: true, Type: "int", Text: "3"}, byKey["items[2].port"].Old)
	assert.Equal(t, Value{}, byKey["items[2].port"].New)

	limits := byKey["limits"]
	assert.True(t, limits.Structural, "nil and empty differ")
	assert.True(t, limits.Old.Nil)
	assert.Equal(t, "{}", limits.New.Text)

	opt := byKey["opt"]
	assert.True(t, opt.Structural)
	assert.True(t, opt.Old.Nil)
	assert.Equal(t, "opt.port", byKey["opt.port"].Field.Path)
	assert.Equal(t, []int{3, 0}, byKey["opt.port"].Field.Index)
}

func TestDiff_NilConfigs(t *testing.T) {
	type cfg struct {
		Port int `config:"port"`
	}
	changes, err := configs[cfg](nil, nil)
	require.NoError(t, err)
	assert.Empty(t, changes)

	changes, err = configs(nil, &cfg{Port: 1})
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, "port", changes[0].Key)
	assert.False(t, changes[0].Old.Present)
}

// A secret that changes is a change, with nothing of it shown; a sensitive
// map is compared whole so its keys, which may be secrets, are not listed.
func TestDiff_Sensitive(t *testing.T) {
	type creds struct {
		User string `config:"user"`
		Pass string `config:"pass"`
	}
	type cfg struct {
		Password string            `config:"password"`
		DB       creds             `config:"db" sensitive:"true"`
		Tokens   map[string]string `config:"tokens"`
		Settings map[string]any    `config:"settings"`
	}
	a := &cfg{Password: "SECRET_A", DB: creds{User: "u", Pass: "SECRET_B"}, Tokens: map[string]string{"SECRET_KEY_A": "x"}, Settings: map[string]any{"api_key": "SECRET_C", "region": "us"}}
	b := &cfg{Password: "SECRET_D", DB: creds{User: "u", Pass: "SECRET_E"}, Tokens: map[string]string{"SECRET_KEY_B": "x"}, Settings: map[string]any{"api_key": "SECRET_F", "region": "eu"}}
	changes, err := configs(a, b)
	require.NoError(t, err)
	assert.Equal(t, []string{"password", "db.pass", "tokens", `settings["api_key"]`, `settings["region"]`}, changeKeys(changes))
	for _, c := range changes[:4] {
		assert.True(t, c.Old.Redacted && c.New.Redacted, c.Key)
	}
	assert.Equal(t, "eu", changes[4].New.Text)
	text := ""
	for _, c := range changes {
		text += c.Key + c.Old.Text + c.New.Text
	}
	assert.NotContains(t, text, "SECRET_")
}

type diffNode struct {
	Name string    `config:"name"`
	Next *diffNode `config:"next"`
}

func TestDiff_CyclesAndUncomparableValues(t *testing.T) {
	type cfg struct {
		Root *diffNode `config:"root"`
		Hook any       `config:"hook"`
	}
	a := &diffNode{Name: "a"}
	a.Next = a
	b := &diffNode{Name: "a"}
	b.Next = b
	changes, err := configs(&cfg{Root: a}, &cfg{Root: b})
	require.NoError(t, err)
	assert.Empty(t, changes)

	c := &diffNode{Name: "a"}
	c.Next = &diffNode{Name: "c", Next: c}
	changes, err = configs(&cfg{Root: a}, &cfg{Root: c})
	require.NoError(t, err)
	assert.NotEmpty(t, changes)

	_, err = configs(&cfg{Hook: func() {}}, &cfg{Hook: func() {}})
	require.ErrorIs(t, err, cfgerr.ErrSchema)

	// A cycle on one side only ends where it leads back.
	changes, err = configs(nil, &cfg{Root: a})
	require.NoError(t, err)
	assert.Equal(t, []string{"root", "root.name", "root.next", "hook"}, changeKeys(changes))
	assert.Equal(t, redact.CyclePlaceholder, changes[2].New.Text)
}

// An interface whose value changes type is one change at its key, the keys
// either value holds left unlisted; one that keeps its type lists them.
func TestDiff_InterfaceValues(t *testing.T) {
	type inner struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Plugin any `config:"plugin"`
	}
	changes, err := configs(&cfg{Plugin: inner{Port: 1}}, &cfg{Plugin: map[string]any{"port": 1}})
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, "plugin", changes[0].Key)
	assert.True(t, changes[0].Structural)
	assert.Equal(t, "diff.inner", changes[0].Old.Type)

	changes, err = configs(&cfg{Plugin: inner{Port: 1}}, &cfg{Plugin: inner{Port: 2}})
	require.NoError(t, err)
	assert.Equal(t, []string{"plugin.port"}, changeKeys(changes))

	changes, err = configs(&cfg{Plugin: 1}, &cfg{Plugin: "1"})
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.False(t, changes[0].Structural)
	assert.Equal(t, "1", changes[0].New.Text)
}

func TestDiff_DoesNotChangeItsInputs(t *testing.T) {
	type cfg struct {
		Named map[string][]int `config:"named"`
	}
	a := &cfg{Named: map[string][]int{"x": {1}}}
	b := &cfg{Named: map[string][]int{"x": {2}, "y": nil}}
	_, err := configs(a, b)
	require.NoError(t, err)
	assert.Equal(t, &cfg{Named: map[string][]int{"x": {1}}}, a)
	assert.Equal(t, &cfg{Named: map[string][]int{"x": {2}, "y": nil}}, b)
}

// A cycle reached through an interface ends where it leads back, on either
// side, as one through a pointer does.
func TestDiff_CyclesThroughInterfaces(t *testing.T) {
	type cfg struct {
		Data any `config:"data"`
	}
	m := map[string]any{}
	m["next"] = m
	changes, err := configs(&cfg{Data: m}, &cfg{Data: m})
	require.NoError(t, err)
	assert.Empty(t, changes)

	other := map[string]any{"x": 1}
	other["next"] = other
	changes, err = configs(&cfg{Data: m}, &cfg{Data: other})
	require.NoError(t, err)
	assert.Equal(t, []string{"data.next", "data.x"}, changeKeys(changes))
	assert.Equal(t, redact.CyclePlaceholder, changes[0].Old.Text)
	assert.Equal(t, redact.CyclePlaceholder, changes[0].New.Text)

	// The cycle on one side meets a finite chain on the other.
	chain := map[string]any{"next": map[string]any{"next": map[string]any{}}}
	changes, err = configs(&cfg{Data: m}, &cfg{Data: chain})
	require.NoError(t, err)
	assert.Equal(t, []string{"data.next"}, changeKeys(changes))
}

func TestDiff_NilInterfacesAndCycleShapes(t *testing.T) {
	type cfg struct {
		Data any `config:"data"`
	}
	c := &cfg{Data: map[string]string(nil)}
	changes, err := configs(c, c)
	require.NoError(t, err)
	assert.Empty(t, changes, "equal typed nils are equal")

	changes, err = configs(&cfg{Data: map[string]string(nil)}, &cfg{Data: map[string]string{"a": "1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"data", "data.a"}, changeKeys(changes), "one type both sides compares key by key")
	assert.True(t, changes[0].Structural)

	a := &diffNode{Name: "a"}
	a.Next = a
	changes, err = configs(&struct {
		Root *diffNode `config:"root"`
	}{Root: a}, &struct {
		Root *diffNode `config:"root"`
	}{Root: &diffNode{Name: "a"}})
	require.NoError(t, err)
	require.Equal(t, []string{"root.next"}, changeKeys(changes))
	assert.True(t, changes[0].Structural, "a cycle turning nil is structural")
	assert.Equal(t, redact.CyclePlaceholder, changes[0].Old.Text)
	assert.True(t, changes[0].New.Nil)
}

// A func, channel or unsafe pointer inside a value compared whole is refused
// as anywhere else.
func TestDiff_RefusesUncomparableValuesComparedWhole(t *testing.T) {
	type cfg struct {
		Sensitive map[string]any `config:"sensitive" sensitive:"true"`
		Opaque    map[int]any    `config:"opaque"`
	}
	handler := func() {}
	_, err := configs(&cfg{Sensitive: map[string]any{"handler": handler}}, &cfg{Sensitive: map[string]any{"handler": handler}})
	require.ErrorIs(t, err, cfgerr.ErrSchema)
	assert.Contains(t, err.Error(), "sensitive")
	assert.Contains(t, err.Error(), "func()")

	_, err = configs(&cfg{}, &cfg{Opaque: map[int]any{1: make(chan int)}})
	require.ErrorIs(t, err, cfgerr.ErrSchema)

	// A cycle in a value compared whole ends the search too.
	m := map[string]any{"ok": 1}
	m["self"] = m
	_, err = configs(&cfg{Sensitive: m}, &cfg{Sensitive: m})
	require.NoError(t, err)
}
