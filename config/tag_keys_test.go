package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
)

type misspeltBase struct {
	Region string `config:"region" defualt:"eu"`
}

type misspeltItem struct {
	Port int `config:"port" vaildate:"min=1"`
}

type misspeltCfg struct {
	misspeltBase `config:",squash"`

	Host  string         `config:"host" json:"host" yaml:"host" help:"the host"`
	Items []misspeltItem `config:"items"`
}

// foreignBase lists the key another library reads on its field.
type foreignBase struct {
	Region string `config:"region" defualt:"eu"`
}

func (foreignBase) ForeignTagKeys() []string {
	keys := []string{"defualt"}
	return keys
}

type foreignItem struct {
	Port int `config:"port" vaildate:"min=1"`
}

func (*foreignItem) ForeignTagKeys() []string {
	keys := []string{"vaildate"}
	return keys
}

// foreignOther carries the key its own type does not list: foreignBase's
// list covers foreignBase's fields only.
type foreignOther struct {
	Other string `config:"other" defualt:"x"`
}

type foreignCfg struct {
	foreignBase `config:",squash"`

	Host  string        `config:"host" defualt:"inherited"`
	Items []foreignItem `config:"items"`
	More  foreignOther  `config:"more"`
}

type partlyForeignCfg struct {
	foreignBase `config:",squash"`
	Items       []misspeltItem `config:"items"`
}

// A load refuses every misspelt key of its type's graph, through squashed
// structs and list elements, naming the field, the key written and the key
// meant, unless the struct declaring the field lists it as another
// library's.
func TestLoad_RefusesMisspeltTagKeys(t *testing.T) {
	_, err := Load[misspeltCfg](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field Region of config.misspeltBase has tag key "defualt"; did you mean "default"? List a key another library reads in config.misspeltBase's ForeignTagKeys method`)
	assert.Contains(t, err.Error(), `field Port of config.misspeltItem has tag key "vaildate"; did you mean "validate"?`)
	assert.NotContains(t, err.Error(), `"json"`)

	err = CheckKey[partlyForeignCfg](t.Context(), "region", "h")
	require.ErrorIs(t, err, ErrSchema)
	assert.NotContains(t, err.Error(), "defualt")
	assert.Contains(t, err.Error(), "vaildate")

	_, err = Load[foreignCfg](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field Other of config.foreignOther has tag key "defualt"`)
	assert.Contains(t, err.Error(), `field Host of config.foreignCfg has tag key "defualt"`, "an embedding struct is promoted the method, not the allowance")
	assert.NotContains(t, err.Error(), "Region")
	assert.NotContains(t, err.Error(), "vaildate")

	type allForeign struct {
		foreignBase `config:",squash"`
		Items       []foreignItem `config:"items"`
	}
	got, err := Load[allForeign](t.Context(), WithDefaults(map[string]any{"items": []any{map[string]any{"port": 0}}}), WithSkipValidation())
	require.NoError(t, err)
	assert.Empty(t, got.Region, "a foreign key is not config's")
	assert.Equal(t, 0, got.Items[0].Port)
}

// A tag reflect cannot read whole, or one that repeats a key, is refused
// before anything loads: reflect would read only part of it. The types are
// built at run time, as vet refuses such tags in source.
func TestLoad_RefusesUnreadableTags(t *testing.T) {
	for _, tag := range []reflect.StructTag{`config:port default:"8"`, `config:"port" default:"8" default:"9"`} {
		t.Run(string(tag), func(t *testing.T) {
			typ := reflect.StructOf([]reflect.StructField{{Name: "Port", Type: reflect.TypeFor[int](), Tag: tag}})
			_, err := loadSchema(typ, buildOptions(nil))
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), "Port")
		})
	}
}

type repeatedSecretCfg struct {
	//lint:ignore SA5008 the repeated key is what a load refuses
	Password string `config:"password" sensitive:"true" default:"SECRET-MARKER" default:"x"` //nolint:staticcheck // as the line above
}

// A schema error names the field and the tag key, never a tag's value: a
// default on a sensitive field is the secret itself. An unnamed section's
// type prints without its tags.
func TestLoad_SchemaErrorsLeaveTagValuesOut(t *testing.T) {
	_, err := Load[repeatedSecretCfg](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.NotContains(t, err.Error(), "SECRET-MARKER")
	assert.Contains(t, err.Error(), `field Password: struct tag repeats the key "default"`)

	for _, tag := range []reflect.StructTag{
		`config:"token" default:"SECRET-MARKER" env: "TOKEN"`,
		`config:"token" default:"SECRET-MARKER" default:"x"`,
	} {
		section := reflect.StructOf([]reflect.StructField{{Name: "Token", Type: reflect.TypeFor[string](), Tag: tag}})
		root := reflect.StructOf([]reflect.StructField{
			{Name: "Auth", Type: section, Tag: `config:"auth"`},
			{Name: "Other", Type: reflect.TypeFor[string](), Tag: `config:"other" default:"SECRET-MARKER"`},
		})
		_, err := loadSchema(root, buildOptions(nil))
		require.ErrorIs(t, err, ErrSchema)
		assert.NotContains(t, err.Error(), "SECRET-MARKER")
		assert.Contains(t, err.Error(), "field Token")
	}
}

type sharedDeclarations struct {
	Name string `config:"name" defualt:"x" sensitive:"maybe"`
}

type recursiveDeclarations struct {
	Name     string                           `config:"name"`
	Children []recursiveDeclarations          `config:"children"`
	ByName   map[string]recursiveDeclarations `config:"by_name"`
}

type sharedDeclarationsCfg struct {
	misspeltBase `config:",squash"`

	First  sharedDeclarations            `config:"first"`
	Second *sharedDeclarations           `config:"second"`
	Items  []misspeltItem                `config:"items"`
	Named  map[string]sharedDeclarations `config:"named"`
	Tree   recursiveDeclarations         `config:"tree"`
}

// The declaration checks read every struct of a graph once, whatever the
// paths that reach it: a type held at several paths, behind a pointer or in
// a collection is one set of declarations, and a recursive type ends.
func TestDeclarationChecks_VisitEachStructOnce(t *testing.T) {
	root, err := schema.MetadataOf(reflect.TypeFor[sharedDeclarationsCfg]())
	require.NoError(t, err)
	var visited []string
	root.EachBranch(func(n *schema.Node) {
		visited = append(visited, gowalker.TypeText(n.View.Root().Type()))
	})
	assert.Equal(t, []string{
		"config.sharedDeclarationsCfg", "config.sharedDeclarations", "config.misspeltItem", "config.recursiveDeclarations",
	}, visited)

	_, err = schema.DeclaredOf(reflect.TypeFor[sharedDeclarationsCfg]())
	require.ErrorIs(t, err, ErrSchema)
	var written []string
	for line := range strings.SplitSeq(err.Error(), "\n") {
		field, _, _ := strings.Cut(strings.TrimPrefix(line, ErrSchema.Error()+": field "), " has tag key")
		key, _, _ := strings.Cut(strings.SplitN(line, `has tag key "`, 2)[1], `"`)
		written = append(written, strings.Fields(field)[0]+":"+key)
	}
	assert.Equal(t, []string{"Region:defualt", "Name:defualt", "Port:vaildate"}, written, "squashed and element declarations are checked, a shared one once")

	_, err = schema.Root(reflect.TypeFor[sharedDeclarationsCfg]())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field Name of config.sharedDeclarations has sensitive:"maybe"`)
}

// foreignColumn lists a key another library reads on its own field.
type foreignColumn struct {
	Name string `config:"name" defaults:"id"`
}

func (foreignColumn) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

type foreignPointerColumn struct {
	Name string `config:"name" defaults:"id"`
}

func (*foreignPointerColumn) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

// ForeignColumn is foreignColumn for a struct embedding it as a section,
// which decoding fills only when its type is exported.
type ForeignColumn struct {
	Name string `config:"name" defaults:"id"`
}

func (ForeignColumn) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

// promotedSquashed, promotedSection and promotedPointer embed a declarer and
// misspell default on a field of their own.
type promotedSquashed struct {
	foreignColumn `config:",squash"`
	Port          int `config:"port" defaults:"80"`
}

type promotedSection struct {
	ForeignColumn `config:"col"`
	Port          int `config:"port" defaults:"80"`
}

type promotedPointer struct {
	foreignPointerColumn `config:",squash"`
	Port                 int `config:"port" defaults:"80"`
}

// shadowingDeclarer embeds a declarer and declares a list of its own.
type shadowingDeclarer struct {
	foreignColumn `config:",squash"`
	Port          int `config:"port" defaults:"80"`
}

func (shadowingDeclarer) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

type genericDeclarer[T any] struct {
	Value T `config:"value" defaults:"v"`
}

func (genericDeclarer[T]) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

// A ForeignTagKeys list covers the fields of the struct declaring the
// method, wherever they are reached. A struct embedding a declarer is
// promoted the method but not the allowance, so a misspelt key on its own
// field is refused rather than load the field as its zero value; a struct
// declaring its own method, a generic one included, covers its fields.
func TestForeignTagKeys_CoverTheDeclaringStructOnly(t *testing.T) {
	for name, load := range map[string]func() error{
		"squashed":       func() error { _, err := Load[promotedSquashed](t.Context(), WithSkipValidation()); return err },
		"section":        func() error { _, err := Load[promotedSection](t.Context(), WithSkipValidation()); return err },
		"pointer method": func() error { _, err := Load[promotedPointer](t.Context(), WithSkipValidation()); return err },
	} {
		t.Run(name, func(t *testing.T) {
			err := load()
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), `field Port of config.`)
			assert.Contains(t, err.Error(), `has tag key "defaults"; did you mean "default"?`)
			assert.NotContains(t, err.Error(), "field Name", "the declarer's own field stays covered")
		})
	}
	got, err := Load[shadowingDeclarer](t.Context(), WithSkipValidation())
	require.NoError(t, err)
	assert.Zero(t, got.Port, "another library's key is not config's")
	_, err = Load[genericDeclarer[string]](t.Context(), WithSkipValidation())
	require.NoError(t, err)
}
