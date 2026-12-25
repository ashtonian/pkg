package config

import (
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type remainVault struct {
	Addr  string            `config:"addr"`
	Paths map[string]string `config:",remain" sensitive:"true" validate:"dive,min=3"`
}

type remainCfg struct {
	Plugins configtest.RemainPlugins `config:"plugins"`
	Vault   remainVault              `config:"vault"`
	Typed   configtest.RemainTyped   `config:"typed"`
	Labels  configtest.RemainLabels  `config:"labels"`
	Rest    map[string]any           `config:",remain"`
}

// A key a remain field collects is owned by the field, as a key beneath an
// interface is owned by the interface's field.
func TestFieldFor_KeysARemainFieldCollects(t *testing.T) {
	for _, tt := range []struct {
		key       string
		path      string
		typ       reflect.Type
		index     []int
		reload    string
		sensitive bool
	}{
		{key: "plugins.foo", path: "plugins[*]", typ: reflect.TypeFor[map[string]any](), index: []int{0, 1}, reload: ReloadLive},
		{key: `plugins["a.b"]`, path: "plugins[*]", typ: reflect.TypeFor[map[string]any](), index: []int{0, 1}, reload: ReloadLive},
		{key: `plugins["foo"].bar[0]`, path: "plugins[*]", typ: reflect.TypeFor[map[string]any](), index: []int{0, 1}, reload: ReloadLive},
		{key: "plugins.api_token", path: "plugins[*]", typ: reflect.TypeFor[map[string]any](), index: []int{0, 1}, reload: ReloadLive, sensitive: true},
		{key: "vault.prod", path: "vault[*]", typ: reflect.TypeFor[map[string]string](), index: []int{1, 1}, reload: ReloadRestart, sensitive: true},
		{key: "typed.x", path: "typed[*]", typ: reflect.TypeFor[map[string]configtest.RemainItem](), index: []int{2, 1}, reload: ReloadRestart},
		{key: "typed.x.port", path: "typed[*].port", typ: reflect.TypeFor[int](), reload: ReloadRestart},
		{key: "other", path: "[*]", typ: reflect.TypeFor[map[string]any](), index: []int{4}, reload: ReloadRestart},
	} {
		t.Run(tt.key, func(t *testing.T) {
			f, err := FieldFor[remainCfg](tt.key)
			require.NoError(t, err)
			assert.Equal(t, tt.path, f.Path)
			assert.Equal(t, tt.typ, f.Type)
			assert.Equal(t, tt.index, f.Index)
			assert.Equal(t, tt.reload, f.Reload)
			assert.Equal(t, tt.sensitive, f.Sensitive)
		})
	}
	for _, bad := range []string{
		"plugins.HOST",       // the field host, spelled another way
		`plugins["host"]`,    // the field host, spelled as a map key
		"typed.x.nope",       // no field of the element type
		"vault.prod.x",       // a string has no keys beneath it
		"plugins[0]",         // a struct's keys are not indexed
		`labels.team["x"]`,   // beneath a declared field, not the remain field
		"typed.x.port.inner", // beneath an int
	} {
		_, err := FieldFor[remainCfg](bad)
		assert.ErrorIs(t, err, ErrKey, bad)
	}
}

// Every key CanonicalKey accepts, FieldFor resolves, spelled canonically:
// the walks share the one decision of what a remain field collects.
func TestCanonicalKey_AndFieldForAgreeOnRemainKeys(t *testing.T) {
	for key, want := range map[string]string{
		`plugins["foo"]`:    "plugins.foo",
		`plugins["a.b"].c`:  `plugins["a.b"].c`,
		"plugins.foo.x":     "plugins.foo.x",
		"typed.x.PORT":      "typed.x.port",
		"typed.x.listen":    "typed.x.port",
		"vault.prod":        "vault.prod",
		`["a.b"]`:           `["a.b"]`,
		"other.deeper":      "other.deeper",
		`labels["eng ops"]`: "labels.eng ops",
		"labels.team":       "labels.team",
		`typed["a b"].port`: "typed.a b.port",
	} {
		got, err := CanonicalKey[remainCfg](key)
		require.NoError(t, err, key)
		assert.Equal(t, want, got, key)
		_, err = FieldFor[remainCfg](got)
		require.NoError(t, err, got)
	}
	for _, bad := range []string{"typed.x.nope", "vault.prod.x", `plugins["host"]`, "plugins.Host.below"} {
		_, err := CanonicalKey[remainCfg](bad)
		assert.ErrorIs(t, err, ErrKey, bad)
	}
}

// A sensitive remain field's keys may themselves be secrets: diagnostics
// name only the struct holding them. A remain field that is not sensitive
// has its keys named exactly.
func TestRemain_DiagnosticsNameCollectedKeys(t *testing.T) {
	const secret = "prod_db_master"
	_, err := DecodeEdits[remainCfg](t.Context(), nil, map[string]any{"vault." + secret + ".x": 1, "labels.eng.x": 1})
	var ee *EditsError
	require.ErrorAs(t, err, &ee)
	keys := make([]string, len(ee.Refused))
	for i, r := range ee.Refused {
		keys[i] = r.Key
	}
	assert.Equal(t, []string{"labels.eng.x", "vault"}, keys)
	assert.NotContains(t, err.Error(), secret)

	_, err = Decode[remainCfg](t.Context(), map[string]any{"vault": map[string]any{secret: "ab"}})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "vault(min)")
	assert.NotContains(t, err.Error(), secret)

	_, err = Decode[remainCfg](t.Context(), map[string]any{"labels": map[string]any{"eng": "ab"}})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "labels.eng(min=3)")
}

// Each source names a remain field's typed entry by its element type's
// keys, so two spellings of one key merge by precedence.
func TestLoad_ARemainFieldsTypedEntriesAreSpelledByTheirType(t *testing.T) {
	got, err := Decode[remainCfg](t.Context(),
		map[string]any{"typed": map[string]any{"x": map[string]any{"port": 1}}},
		WithOverrideProvider(configtest.MapSource{"typed": map[string]any{"x": map[string]any{"PORT": 2}}}, nil))
	require.NoError(t, err)
	assert.Equal(t, 2, got.Typed.Items["x"].Port)
}

// A value under a key a remain field collects merges as an interface
// field's does: a struct with unexported state arrives whole.
func TestLoad_ARemainFieldsValuesSurviveTheMerge(t *testing.T) {
	got, err := Decode[remainCfg](t.Context(), map[string]any{"plugins": map[string]any{"addr": netip.MustParseAddr("10.0.0.1")}})
	require.NoError(t, err)
	assert.Equal(t, netip.MustParseAddr("10.0.0.1"), got.Plugins.Extra["addr"])
}

// A typed section a source sets carries the keys its sensitive remain field
// collects into the merge one by one, as any remain field's.
func TestLoad_ATypedSectionCarriesASensitiveRemainFieldsKeys(t *testing.T) {
	type cfg struct {
		Vault configtest.RemainSecrets `config:"vault"`
	}
	got, err := Load[cfg](t.Context(),
		WithDefaults(map[string]any{"vault": configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1"}}}),
		WithOverrideProvider(configtest.MapSource{"vault": map[string]any{"kv": "s2"}}, nil))
	require.NoError(t, err)
	assert.Equal(t, configtest.RemainSecrets{Addr: "a", Paths: map[string]string{"prod_db": "s1", "kv": "s2"}}, got.Vault)
}

// An origin provider may annotate a key a remain field collects.
func TestProvenance_AnnotatesAKeyARemainFieldCollects(t *testing.T) {
	data := map[string]any{"plugins": map[string]any{"foo": 1}, "typed": map[string]any{"x": map[string]any{"port": 2}}}
	annotations := map[string]Source{"plugins.foo": {Kind: SourceFlag, Name: "--foo"}, "typed.x.PORT": {Kind: SourceFlag, Name: "--port"}}
	_, err := LoadSnapshot[remainCfg](t.Context(), WithBaseProvider(&originProvider{data: data, annotations: annotations}, nil), WithSkipValidation())
	require.NoError(t, err)
}

// A remain field's sensitive and reload tags are the keys it collects', so
// they are checked as any field's are.
func TestSchema_ChecksARemainFieldsTags(t *testing.T) {
	type sensitiveTypo struct {
		Rest map[string]any `config:",remain" sensitive:"yes"`
	}
	type reloadTypo struct {
		Rest map[string]any `config:",remain" reload:"live now"`
	}
	type shared struct {
		Rest map[string]any `config:",remain" reload:"live"`
	}
	type sharedTwice struct {
		A shared `config:"a"`
		B shared `config:"b"`
	}
	_, err := Decode[sensitiveTypo](t.Context(), nil)
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldFor[reloadTypo]("x")
	require.ErrorIs(t, err, ErrSchema)
	_, err = FieldFor[sharedTwice]("a.x")
	assert.ErrorIs(t, err, ErrSchema)
}

func changeKeys(changes []Change) []string {
	keys := make([]string, len(changes))
	for i, c := range changes {
		keys[i] = c.Key
	}
	return keys
}

// A sensitive remain field's change is the one Change.Key that holds a
// pattern: it is its Field's Path, ParseKey reads it, it is Within its
// section, and CanonicalKey refuses it as not concrete. A remain field that
// is not sensitive has concrete keys.
func TestDiff_ASensitiveRemainFieldsKeyIsItsPattern(t *testing.T) {
	old := configtest.RemainConfig{Vault: &configtest.RemainSecrets{Paths: map[string]string{"prod_db": "s1"}}, Plugins: configtest.RemainPlugins{Extra: map[string]any{"foo": 1}}}
	next := configtest.RemainConfig{Vault: &configtest.RemainSecrets{Paths: map[string]string{"prod_db": "s2"}}, Plugins: configtest.RemainPlugins{Extra: map[string]any{"foo": 2}}}
	changes, err := Diff(&old, &next)
	require.NoError(t, err)
	require.Equal(t, []string{"plugins.foo", "vault[*]"}, changeKeys(changes))
	assert.Equal(t, "plugins[*]", changes[0].Field.Path, "a pattern only in its Field")
	assert.Equal(t, changes[1].Field.Path, changes[1].Key)

	key, err := ParseKey(changes[1].Key)
	require.NoError(t, err)
	assert.Equal(t, Key{{Kind: SegmentField, Name: "vault"}, {Kind: SegmentAny}}, key)
	assert.Equal(t, "vault[*]", key.String())
	section, err := ParseKey("vault")
	require.NoError(t, err)
	assert.True(t, key.Within(section))
	assert.True(t, key.Within(key))

	_, err = CanonicalKey[configtest.RemainConfig](changes[1].Key)
	require.ErrorIs(t, err, ErrKey)
	assert.Contains(t, errors.Unwrap(err).Error(), "key must be concrete")
	canonical, err := CanonicalKey[configtest.RemainConfig](changes[0].Key)
	require.NoError(t, err)
	assert.Equal(t, "plugins.foo", canonical)
}

type remainMisspeltItem struct {
	Port int `config:"port" defualt:"8"`
}

type remainMisspeltCfg struct {
	Plugins struct {
		Extra map[string]remainMisspeltItem `config:",remain"`
	} `config:"plugins"`
}

type remainBadExampleItem struct {
	Port int `config:"port" example:"eight"`
}

type remainBadExampleCfg struct {
	Plugins struct {
		Extra map[string]remainBadExampleItem `config:",remain"`
	} `config:"plugins"`
}

// A remain field's element holds a remain field of its own.
type remainNestedItem struct {
	Inner struct {
		Extra map[string]remainMisspeltItem `config:",remain"`
	} `config:"inner"`
}

type remainNestedCfg struct {
	Plugins struct {
		Extra map[string]remainNestedItem `config:",remain"`
	} `config:"plugins"`
}

// remainLoopRoot and remainLoopLeaf reach each other through their remain
// fields only.
type remainLoopRoot struct {
	Name string                    `config:"name"`
	Rest map[string]remainLoopLeaf `config:",remain"`
}

type remainLoopLeaf struct {
	Port int                       `config:"port" defualt:"8"`
	More map[string]remainLoopRoot `config:",remain"`
}

type remainLoopOKRoot struct {
	Name string                      `config:"name"`
	Rest map[string]remainLoopOKLeaf `config:",remain"`
}

type remainLoopOKLeaf struct {
	Port int                         `config:"port"`
	More map[string]remainLoopOKRoot `config:",remain"`
}

// A remain field's element type is a type of the config like any field's:
// every entry point checks its tags at the tier it checks the config's, so
// a load refuses the declaration Diff refuses, however deep the remain
// field, and a type reaching itself through remain fields is checked once.
func TestLoad_ChecksARemainFieldsElementTypeAsDiffDoes(t *testing.T) {
	ctx := t.Context()
	refused := func(t *testing.T, load, compare, key error, says string) {
		t.Helper()
		for name, err := range map[string]error{"Load": load, "Diff": compare, "CheckKey": key} {
			require.ErrorIs(t, err, ErrSchema, name)
			assert.Contains(t, err.Error(), says, name)
		}
	}

	t.Run("a misspelt tag key", func(t *testing.T) {
		_, load := Load[remainMisspeltCfg](ctx, WithSkipValidation())
		a, b := remainMisspeltCfg{}, remainMisspeltCfg{}
		b.Plugins.Extra = map[string]remainMisspeltItem{"foo": {Port: 1}}
		_, compared := Diff(&a, &b)
		refused(t, load, compared, CheckKey[remainMisspeltCfg](ctx, "plugins.foo.port", 1),
			`field Port of config.remainMisspeltItem has tag key "defualt"; did you mean "default"?`)
	})

	t.Run("an example its field cannot hold", func(t *testing.T) {
		_, load := Load[remainBadExampleCfg](ctx, WithSkipValidation())
		a, b := remainBadExampleCfg{}, remainBadExampleCfg{}
		b.Plugins.Extra = map[string]remainBadExampleItem{"foo": {Port: 1}}
		_, compared := Diff(&a, &b)
		refused(t, load, compared, CheckKey[remainBadExampleCfg](ctx, "plugins.foo.port", 1), "field Port of config.remainBadExampleItem has an example that does not decode into int")
	})

	t.Run("within a remain field's element", func(t *testing.T) {
		_, load := Load[remainNestedCfg](ctx, WithSkipValidation())
		a, b := remainNestedCfg{}, remainNestedCfg{}
		item := remainNestedItem{}
		item.Inner.Extra = map[string]remainMisspeltItem{"bar": {Port: 1}}
		b.Plugins.Extra = map[string]remainNestedItem{"foo": item}
		_, compared := Diff(&a, &b)
		refused(t, load, compared, CheckKey[remainNestedCfg](ctx, "plugins.foo.inner.bar.port", 1), `tag key "defualt"`)
	})

	t.Run("through remain fields that reach each other", func(t *testing.T) {
		_, load := Load[remainLoopRoot](ctx, WithSkipValidation())
		a, b := remainLoopRoot{}, remainLoopRoot{Rest: map[string]remainLoopLeaf{"foo": {Port: 1}}}
		_, compared := Diff(&a, &b)
		refused(t, load, compared, CheckKey[remainLoopRoot](ctx, "foo.port", 1), `field Port of config.remainLoopLeaf has tag key "defualt"`)

		got, err := Load[remainLoopOKRoot](ctx, WithDefaults(map[string]any{"foo": map[string]any{"port": 1, "bar": map[string]any{"name": "n"}}}))
		require.NoError(t, err)
		assert.Equal(t, "n", got.Rest["foo"].More["bar"].Name)
	})
}

// A key a remain field collects is compared as a key of its section, after
// the section's fields and by name, owned by the remain field.
func TestDiff_ComparesTheKeysARemainFieldCollects(t *testing.T) {
	old := &configtest.RemainConfig{
		Plugins: configtest.RemainPlugins{Host: "h", Extra: map[string]any{"foo": 1, "gone": "x", "api_token": "t1"}},
		Typed:   configtest.RemainTyped{Items: map[string]configtest.RemainItem{"x": {Port: 1}}},
	}
	next := &configtest.RemainConfig{
		Plugins: configtest.RemainPlugins{Host: "h", Extra: map[string]any{"foo": 2, "added": true, "api_token": "t2"}},
		Typed:   configtest.RemainTyped{Items: map[string]configtest.RemainItem{"x": {Port: 2}, "y": {Port: 3}}},
	}
	changes, err := Diff(old, next)
	require.NoError(t, err)
	require.Equal(t, []string{"plugins.added", "plugins.api_token", "plugins.foo", "plugins.gone", "typed.x.port", "typed.y", "typed.y.port"}, changeKeys(changes))

	added, token, foo, gone := changes[0], changes[1], changes[2], changes[3]
	assert.Equal(t, Value{}, added.Old)
	assert.Equal(t, Value{Present: true, Type: "bool", Text: "true"}, added.New)
	assert.Equal(t, "plugins[*]", added.Field.Path)
	assert.Equal(t, ReloadLive, added.Field.Reload)
	assert.Equal(t, redact.Placeholder, token.Old.Text, "a key named like a credential")
	assert.Equal(t, redact.Placeholder, token.New.Text)
	assert.True(t, token.Field.Sensitive)
	assert.Equal(t, "1", foo.Old.Text)
	assert.Equal(t, "2", foo.New.Text)
	assert.False(t, gone.New.Present)
	assert.Equal(t, "typed[*].port", changes[4].Field.Path)
	assert.True(t, changes[5].Structural)

	same, err := Diff(next, next)
	require.NoError(t, err)
	assert.Empty(t, same)
}

// A sensitive remain field is compared whole, as a sensitive map is: one
// change at section[*], redacted, so no key it holds is listed.
func TestDiff_ComparesASensitiveRemainFieldWhole(t *testing.T) {
	vault := func(paths map[string]string) *configtest.RemainConfig {
		cfg := &configtest.RemainConfig{Vault: &configtest.RemainSecrets{Addr: "a", Paths: paths}}
		return cfg
	}
	changes, err := Diff(vault(map[string]string{"prod_db": "s1"}), vault(map[string]string{"prod_db": "s2", "kv": "s3"}))
	require.NoError(t, err)
	require.Equal(t, []string{"vault[*]"}, changeKeys(changes))
	c := changes[0]
	assert.False(t, c.Structural)
	assert.Equal(t, Value{Present: true, Type: "map[string]string", Text: redact.Placeholder, Redacted: true}, c.Old)
	assert.Equal(t, Value{Present: true, Type: "map[string]string", Text: redact.Placeholder, Redacted: true}, c.New)
	assert.Equal(t, "vault[*]", c.Field.Path)
	assert.True(t, c.Field.Sensitive)
	assert.Equal(t, reflect.TypeFor[map[string]string](), c.Field.Type)

	changes, err = Diff(vault(nil), vault(map[string]string{}))
	require.NoError(t, err)
	assert.Empty(t, changes, "a remain field collecting nothing has no value, nil or empty")

	changes, err = Diff(&configtest.RemainConfig{}, vault(map[string]string{"prod_db": "s1"}))
	require.NoError(t, err)
	require.Equal(t, []string{"vault", "vault.addr", "vault[*]"}, changeKeys(changes))
	assert.True(t, changes[2].Structural)
	assert.False(t, changes[2].Old.Present)
	assert.Equal(t, redact.Placeholder, changes[2].New.Text)

	// A remain field beneath a sensitive section is sensitive too.
	changes, err = Diff(
		&configtest.RemainConfig{Locked: configtest.RemainLabels{Team: "a", Values: map[string]string{"k": "one"}}},
		&configtest.RemainConfig{Locked: configtest.RemainLabels{Team: "b", Values: map[string]string{"k": "two"}}},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"locked.team", "locked[*]"}, changeKeys(changes))
	assert.Equal(t, redact.Placeholder, changes[1].New.Text)
	assert.Equal(t, "locked[*]", changes[1].Field.Path)

	f, err := FieldFor[configtest.RemainConfig]("vault[*]")
	require.NoError(t, err)
	assert.Equal(t, c.Field, f, "the change's key resolves to its field")
}

// The config:"-" fields of a typed section a remain field collects are kept
// through the merge, as any section's are.
func TestLoad_KeepsTheUnkeyedFieldsOfASectionARemainFieldCollects(t *testing.T) {
	type item struct {
		Port  int    `config:"port"`
		State string `config:"-"`
	}
	type cfg struct {
		Items map[string]item `config:",remain"`
	}
	got, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"x": item{Port: 1, State: "kept"}}))
	require.NoError(t, err)
	assert.Equal(t, item{Port: 1, State: "kept"}, got.Items["x"])
}

// A remain key a higher source also sets is a shadowed input at its key; one
// a sensitive remain field collects is named only by its section.
func TestShadow_NamesTheKeysARemainFieldCollects(t *testing.T) {
	low := map[string]any{"plugins": map[string]any{"foo": 1}, "vault": map[string]any{"prod_db": "s1"}}
	high := map[string]any{"plugins": map[string]any{"foo": 2}, "vault": map[string]any{"prod_db": "s2"}}
	snap, err := LoadSnapshot[configtest.RemainConfig](t.Context(),
		WithBaseProvider(configtest.MapSource(low), nil),
		WithOverrideProvider(configtest.MapSource(high), nil),
		WithSkipValidation())
	require.NoError(t, err)
	var keys []string
	for _, s := range snap.Shadowed {
		keys = append(keys, s.Key)
	}
	assert.Equal(t, []string{"plugins.foo", "vault"}, keys)
	assert.NotContains(t, strings.Join(keys, " "), "prod_db")
}
