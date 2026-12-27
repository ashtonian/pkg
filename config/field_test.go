package config

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/jsontext"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"
	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fieldsInner struct {
	Host string `config:"host" default:"localhost"`
}

type fieldsEmbedded struct {
	Region string `config:"region" default:"us"`
}

type fieldsCfg struct {
	Name       string            `config:"name,omitempty" default:"svc"`
	Ignored    string            `config:"-" default:"must-not-load"`
	Rest       map[string]any    `config:",remain"`
	Untagged   int               `default:"3"`
	Inner      fieldsInner       `config:"inner"`
	InnerPtr   *fieldsInner      `config:"inner_ptr"`
	Squashed   fieldsEmbedded    `config:",squash"`
	Started    time.Time         `config:"started"`
	ListenAddr netip.Addr        `config:"listen_addr"`
	Timeout    time.Duration     `config:"timeout" default:"5s"`
	Tags       []string          `config:"tags"`
	Labels     map[string]string `config:"labels"`
	Any        any               `config:"any"`
}

func fieldPaths(fields []Field) []string {
	paths := make([]string, 0, len(fields))
	for _, f := range fields {
		paths = append(paths, f.Path)
	}
	return paths
}

func TestFields_KeyRules(t *testing.T) {
	got := fieldPaths(Fields[fieldsCfg]())
	want := []string{
		"name",           // tag options are not part of the name
		"untagged",       // lowercased field name
		"inner.host",     // nested struct
		"inner_ptr.host", // pointer to struct
		"region",         // squash merges into the parent
		"started",        // TextUnmarshaler struct is one leaf
		"listen_addr",    // ditto
		"timeout",
		"tags",
		"labels",
		"any",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Fields paths = %v\nwant           %v", got, want)
	}
}

// DefaultsFromTags turned config:"-" into
// an "ignored" key and loaded the field's default.
func TestDefaultsFromTags_SkipsIgnoredField(t *testing.T) {
	defaults := DefaultsFromTags[fieldsCfg]()
	want := map[string]any{
		"name":           "svc",
		"untagged":       "3",
		"inner.host":     "localhost",
		"inner_ptr.host": "localhost",
		"region":         "us",
		"timeout":        "5s",
	}
	if !reflect.DeepEqual(defaults, want) {
		t.Errorf("DefaultsFromTags = %v\nwant             %v", defaults, want)
	}

}

// A TextUnmarshaler struct is a leaf for env mapping as well, so a key with
// an underscore resolves exactly (listen_addr, not listen.addr).
func TestGetConfig_TextUnmarshalerLeafFromEnv(t *testing.T) {
	t.Setenv("FLD_LISTEN_ADDR", "10.0.0.7")
	cfg, err := Load[fieldsCfg](t.Context(), WithEnvPrefix("FLD"), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	got := cfg.ListenAddr.String()
	if got != "10.0.0.7" {
		t.Errorf("ListenAddr = %s, want 10.0.0.7", got)
	}
}

type fieldsNode struct {
	Name string      `config:"name" default:"root"`
	Next *fieldsNode `config:"next"`
}

// A recursive type overflowed the stack.
// The walk now stops at the recursion; the recursive part still decodes
// from a file.
func TestFields_RecursiveTypeTerminates(t *testing.T) {
	got := fieldPaths(Fields[fieldsNode]())
	if !slices.Equal(got, []string{"name"}) {
		t.Errorf("Fields = %v, want [name]", got)
	}

	path := configtest.WriteYAML(t, "name: a\nnext:\n  name: b\n")
	cfg, err := Load[fieldsNode](t.Context(), WithRequiredFile(path), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if cfg.Next == nil || cfg.Next.Name != "b" {
		t.Errorf("Next = %+v, want the file's nested node", cfg.Next)
	}
}

// An interface T dereferenced a nil
// reflect.Type and panicked.
func TestFields_NonStructHasNoFields(t *testing.T) {
	got := Fields[any]()
	if len(got) != 0 {
		t.Errorf("Fields[any] = %v, want none", got)
	}
	got = Fields[int]()
	if len(got) != 0 {
		t.Errorf("Fields[int] = %v, want none", got)
	}
	defaultsFromTags := DefaultsFromTags[any]()
	if len(defaultsFromTags) != 0 {
		t.Errorf("DefaultsFromTags[any] = %v, want empty", defaultsFromTags)
	}
}

type envLimits struct {
	MaxPageSize     *int `config:"max_page_size"`
	DefaultPageSize int  `config:"default_page_size"`
	Enabled         bool `config:"enabled"`
}

type envMapCfg struct {
	Features map[string]envLimits `config:"features"`
	Labels   map[string]string    `config:"labels"`
}

// A map of structs has keys no schema names; its variables resolve by
// matching the element's field names, so a key with underscores (audit_logs)
// and a field with underscores (max_page_size) both survive.
func TestGetConfig_EnvIntoMapOfStructs(t *testing.T) {
	t.Setenv("MAPENV_FEATURES_AUDIT_LOGS_MAX_PAGE_SIZE", "500")
	t.Setenv("MAPENV_FEATURES_DEVICES_DEFAULT_PAGE_SIZE", "3")
	t.Setenv("MAPENV_FEATURES_DEVICES_ENABLED", "true")
	t.Setenv("MAPENV_LABELS_ENV", "prod")

	cfg, err := Load[envMapCfg](t.Context(), WithEnvPrefix("MAPENV"), WithSkipValidation())
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	audit := cfg.Features["audit_logs"]
	if audit.MaxPageSize == nil || *audit.MaxPageSize != 500 {
		t.Errorf("features[audit_logs].max_page_size = %v, want 500 (features = %+v)", audit.MaxPageSize, cfg.Features)
	}
	d := cfg.Features["devices"]
	if d.DefaultPageSize != 3 || !d.Enabled {
		t.Errorf("features[devices] = %+v, want default_page_size 3, enabled", d)
	}
	if cfg.Labels["env"] != "prod" {
		t.Errorf("labels = %v: a map of scalars takes the rest of the name as its key", cfg.Labels)
	}
}

// When one element field's name ends another's (size, max_page_size), a
// variable can name two different entries; it is refused, naming both,
// instead of setting the one a suffix rule happens to prefer.
func TestGetConfig_AmbiguousMapEnvIsRefused(t *testing.T) {
	type entry struct {
		Size        int `config:"size"`
		MaxPageSize int `config:"max_page_size"`
	}
	type cfg struct {
		Features map[string]entry `config:"features"`
	}
	t.Setenv("AMBIG_FEATURES_AUDIT_MAX_PAGE_SIZE", "7")
	t.Setenv("AMBIG_FEATURES_DEVICES_SIZE", "3") // one reading only
	_, err := Load[cfg](t.Context(), WithEnvPrefix("AMBIG"), WithSkipValidation())
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("GetConfig = %v, want ErrValidation for the ambiguous variable", err)
	}
	for _, want := range []string{"AMBIG_FEATURES_AUDIT_MAX_PAGE_SIZE", `features["audit"].max_page_size`, `features["audit_max_page"].size`} {
		msg := err.Error()
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "DEVICES_SIZE") {
		t.Errorf("an unambiguous variable was reported: %v", err)
	}
}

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

func TestFieldCatalogCopiesProtectCachedMetadata(t *testing.T) {
	type section struct {
		Port int
		Host string
	}
	type cfg struct {
		DB      section `config:"db" format:"json"`
		Enabled bool
	}
	first, err := FieldsChecked[cfg]()
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 3 {
		t.Fatal(first)
	}
	first[0].Index[0] = 99
	first[1].Index = append(first[1].Index, 99)
	first[0].Path = "changed"
	again, err := FieldsChecked[cfg]()
	if err != nil || again[0].Path != "db.port" || !slices.Equal(again[0].Index, []int{0, 0}) || !slices.Equal(again[2].Index, []int{1}) {
		t.Fatal(again, err)
	}
	variables := schema.VariableFields(reflect.TypeFor[cfg]())
	var paths []string
	for _, f := range variables {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"db", "db.port", "db.host", "enabled"}) {
		t.Fatal(variables)
	}
	variables[0].Index[0] = 99
	got := schema.VariableFields(reflect.TypeFor[cfg]())
	if got[0].Index[0] != 0 {
		t.Fatal(got)
	}
}

func TestMatchFieldsAnnotationsTargetsAndPointerChanges(t *testing.T) {
	type child struct {
		Value configtest.CountedText `config:"value" example:"example"`
	}
	type cfg struct {
		Child *child `config:"child" sensitive:"true"`
		Skip  int    `config:"-"`
	}
	c := cfg{Child: &child{Value: "live"}}
	old := c.Child
	target := reflect.ValueOf(&c.Child.Value).Elem()
	before := configtest.CountedTextDecodes.Load()
	matches, err := MatchFields(&c, []reflect.Value{target, target, {}, reflect.ValueOf(1), reflect.ValueOf(&c.Skip).Elem()})
	if err != nil {
		t.Fatal(err)
	}
	unexpected := matches[0].Path != "child.value" || !matches[0].Sensitive || matches[0].Tag.Get("example") != "example"
	if unexpected {
		t.Fatal(matches)
	}
	for _, i := range []int{2, 3, 4} {
		if matches[i].Path != "" {
			t.Fatal(matches)
		}
	}
	matches[0].Index[0] = 99
	if matches[1].Index[0] != 0 {
		t.Fatal("returned indexes alias")
	}
	_, err = KeyOf(&c, &c.Child.Value)
	if err != nil {
		t.Fatal(err)
	}
	_, err = FieldFor[cfg]("child.value")
	if err != nil {
		t.Fatal(err)
	}
	got := configtest.CountedTextDecodes.Load() - before
	if got != 0 {
		t.Fatalf("inspection decoded examples %d times", got)
	}
	c.Child = &child{Value: "new"}
	matches, err = MatchFields(&c, []reflect.Value{reflect.ValueOf(&old.Value).Elem(), reflect.ValueOf(&c.Child.Value).Elem()})
	if err != nil || matches[0].Path != "" || matches[1].Path != "child.value" {
		t.Fatal(matches, err)
	}
}

func TestMatchFieldsRejectsAmbiguityAndInvalidSchemas(t *testing.T) {
	type child struct{ Port int }
	c := struct{ First, Second *child }{}
	c.First = &child{}
	c.Second = c.First
	_, err := MatchFields(&c, []reflect.Value{reflect.ValueOf(&c.First.Port).Elem()})
	if !errors.Is(err, ErrKey) {
		t.Fatal(err)
	}
	_, err = MatchFields[child](nil, nil)
	if !errors.Is(err, ErrKey) {
		t.Fatal(err)
	}
	_, err = MatchFields(&conflictingInspection{}, nil)
	if !errors.Is(err, ErrSchema) {
		t.Fatal(err)
	}
	i := 1
	_, err = MatchFields(&i, nil)
	if !errors.Is(err, ErrSchema) {
		t.Fatal(err)
	}
}

func TestMatchTargets(t *testing.T) {
	type section struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	type cfg struct {
		DB    section  `config:"db" sensitive:"true"`
		Cache *section `config:"cache"`
		Skip  int      `config:"-"`
	}
	first := cfg{Cache: &section{}}
	second := cfg{Cache: &section{}}
	outside := 0
	targets := []reflect.Value{
		reflect.ValueOf(&second.Cache.Port).Elem(),
		reflect.ValueOf(&first.DB.Host).Elem(),
		reflect.ValueOf(&outside).Elem(),
		reflect.ValueOf(&first.Cache.Port).Elem(),
		{},
		reflect.ValueOf(1),
		reflect.ValueOf(&first.DB).Elem(),
		reflect.ValueOf(&first.Skip).Elem(),
		reflect.ValueOf(&first.DB.Host).Elem(),
		reflect.ValueOf(&second.DB.Host).Elem(),
	}
	index := IndexTargets(targets)
	keys := func(matches []TargetMatch) map[int]string {
		byTarget := map[int]string{}
		for _, match := range matches {
			byTarget[match.Target] = match.Field.Path
		}
		return byTarget
	}

	matches, err := MatchTargets(&first, index)
	require.NoError(t, err)
	assert.Equal(t, map[int]string{1: "db.host", 3: "cache.port", 6: "db", 8: "db.host"}, keys(matches))
	assert.True(t, slices.IsSortedFunc(matches, func(a, b TargetMatch) int {
		order := cmp.Compare(a.Target, b.Target)
		return order
	}), "matches are in target order: %v", matches)
	assert.True(t, matches[0].Field.Sensitive, "a match is the field MatchFields returns")
	matches[0].Field.Index[0] = 99
	assert.Equal(t, 0, matches[3].Field.Index[0], "targets at one address have fields of their own")

	positional, err := MatchFields(&first, targets)
	require.NoError(t, err)
	for target, field := range positional {
		assert.Equal(t, field.Path, keys(matches)[target], "target %d", target)
	}

	t.Run("one index serves another config", func(t *testing.T) {
		ofSecond, matchErr := MatchTargets(&second, index)
		require.NoError(t, matchErr)
		assert.Equal(t, map[int]string{0: "cache.port", 9: "db.host"}, keys(ofSecond))
	})
	t.Run("and a config of another type", func(t *testing.T) {
		ofSection, matchErr := MatchTargets(first.Cache, index)
		require.NoError(t, matchErr)
		assert.Equal(t, map[int]string{3: "port"}, keys(ofSection))
	})
	t.Run("a config none of the targets is in", func(t *testing.T) {
		ofNone, matchErr := MatchTargets(&cfg{}, index)
		require.NoError(t, matchErr)
		assert.Empty(t, ofNone)
	})
	t.Run("a pointer replaced after indexing", func(t *testing.T) {
		replaced := cfg{Cache: &section{}}
		before := IndexTargets([]reflect.Value{reflect.ValueOf(&replaced.Cache.Port).Elem()})
		replaced.Cache = &section{}
		ofReplaced, matchErr := MatchTargets(&replaced, before)
		require.NoError(t, matchErr)
		assert.Empty(t, ofReplaced, "the index holds the targets it was built from")
	})
	t.Run("no targets", func(t *testing.T) {
		for name, empty := range map[string]*TargetIndex{"nil": nil, "zero": {}, "none": IndexTargets(nil)} {
			ofEmpty, matchErr := MatchTargets(&first, empty)
			require.NoError(t, matchErr, name)
			assert.Empty(t, ofEmpty, name)
		}
	})
}

func TestMatchTargetsRejectsAmbiguityAndInvalidSchemas(t *testing.T) {
	type child struct{ Port int }
	c := struct{ First, Second, Third *child }{}
	c.First = &child{}
	c.Second = c.First
	c.Third = c.First
	other := 0
	index := IndexTargets([]reflect.Value{reflect.ValueOf(&other).Elem(), reflect.ValueOf(&c.First.Port).Elem()})
	_, err := MatchTargets(&c, index)
	require.ErrorIs(t, err, ErrKey)
	require.ErrorContains(t, err, "target 1 matches 3 config fields sharing an address")
	_, positionalErr := MatchFields(&c, []reflect.Value{reflect.ValueOf(&other).Elem(), reflect.ValueOf(&c.First.Port).Elem()})
	require.Error(t, positionalErr)
	assert.Equal(t, positionalErr.Error(), err.Error(), "MatchFields refuses it in the same words")

	_, err = MatchTargets[child](nil, index)
	require.ErrorIs(t, err, ErrKey)
	for name, empty := range map[string]*TargetIndex{"nil": nil, "none": IndexTargets(nil), "some": index} {
		_, err = MatchTargets(&conflictingInspection{}, empty)
		require.ErrorIs(t, err, ErrSchema, name)
	}
	i := 1
	_, err = MatchTargets(&i, index)
	require.ErrorIs(t, err, ErrSchema)
}

// TestMatchTargets_CostsTheConfigsFields holds the reason the index exists:
// matching a config allocates the same whatever the number of targets that
// are not its fields.
func TestMatchTargets_CostsTheConfigsFields(t *testing.T) {
	var cfg struct{ A, B, C, D int }
	root := reflect.ValueOf(&cfg).Elem()
	fields := root.NumField()
	allocsWith := func(others int) int {
		outside := make([]int, others)
		targets := make([]reflect.Value, 0, fields+others)
		for i := range fields {
			targets = append(targets, root.Field(i))
		}
		for i := range outside {
			targets = append(targets, reflect.ValueOf(&outside[i]).Elem())
		}
		index := IndexTargets(targets)
		allocs := testing.AllocsPerRun(20, func() {
			matches, err := MatchTargets(&cfg, index)
			if err != nil || len(matches) != fields {
				t.Fatal(matches, err)
			}
		})
		whole := int(allocs)
		return whole
	}
	assert.Equal(t, allocsWith(0), allocsWith(4096))
}

func BenchmarkFieldsChecked(b *testing.B) {
	type settings struct {
		Port  int
		Label string
		Debug bool
	}
	_, err := FieldsChecked[settings]()
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		_, err = FieldsChecked[settings]()
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMatchFields(b *testing.B) {
	var cfg struct{ A, B, C, D, E, F, G, H int }
	root := reflect.ValueOf(&cfg).Elem()
	targets := make([]reflect.Value, root.NumField())
	for i := range targets {
		targets[i] = root.Field(i)
	}
	_, err := MatchFields(&cfg, targets)
	if err != nil {
		b.Fatal(err)
	}
	b.Run("batch", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_, matchFieldsErr := MatchFields(&cfg, targets)
			if matchFieldsErr != nil {
				b.Fatal(matchFieldsErr)
			}
		}
	})
	b.Run("indexed", func(b *testing.B) {
		index := IndexTargets(targets)
		b.ReportAllocs()
		for b.Loop() {
			_, matchTargetsErr := MatchTargets(&cfg, index)
			if matchTargetsErr != nil {
				b.Fatal(matchTargetsErr)
			}
		}
	})
	b.Run("individual", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, target := range targets {
				_, keyOfValueErr := KeyOfValue(&cfg, target)
				if keyOfValueErr != nil {
					b.Fatal(keyOfValueErr)
				}
			}
		}
	})
}

type conflictingInspection struct {
	Port  int `config:"Port"`
	Other int `config:"PORT"`
}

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

func TestMapDefault_ElementEntriesMerge(t *testing.T) {
	type entry struct {
		Labels map[string]string `config:"labels" default:"team=core,tier=backend"`
	}
	type cfg struct {
		Items []entry           `config:"items"`
		Named map[string]*entry `config:"named"`
	}
	snap, err := LoadSnapshot[cfg](t.Context(), WithDefaults(map[string]any{
		"items": []any{map[string]any{"labels": map[string]any{"tier": "web"}}, map[string]any{"labels": nil}},
		"named": map[string]any{"a": map[string]any{"labels": map[string]any{"tier": "api"}}, "off": nil},
	}))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"team": "core", "tier": "web"}, snap.Config.Items[0].Labels)
	assert.Nil(t, snap.Config.Items[1].Labels)
	assert.Equal(t, map[string]string{"team": "core", "tier": "api"}, snap.Config.Named["a"].Labels)
	assert.Nil(t, snap.Config.Named["off"])
	assert.Equal(t, SourceTag, snap.Provenance[`items[0].labels["team"]`].Input.Kind)
	assert.Equal(t, SourceDefaults, snap.Provenance[`items[0].labels["tier"]`].Input.Kind)
}

func TestSep_TypedProviderContainers(t *testing.T) {
	type entry struct {
		Hosts []string `config:"hosts" alias:"old" sep:";"`
	}
	type cfg struct {
		Items  []entry          `config:"items"`
		Named  map[string]entry `config:"named"`
		Nested struct {
			Entry entry `config:"entry"`
		} `config:"nested"`
	}
	for _, data := range []configtest.MapSource{
		{"items": []map[string]string{{"old": "a;b"}}, "named": map[string]map[string]string{"x": {"old": "c;d"}}, "nested": map[string]map[string]string{"entry": {"old": "e;f"}}},
		{"items": [1]map[string]string{{"old": "a;b"}}, "named": map[string]map[string]any{"x": {"old": "c;d"}}, "nested": map[string]any{"entry": map[string]string{"old": "e;f"}}},
	} {
		snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(data, nil))
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b"}, snap.Config.Items[0].Hosts)
		assert.Equal(t, []string{"c", "d"}, snap.Config.Named["x"].Hosts)
		assert.Equal(t, []string{"e", "f"}, snap.Config.Nested.Entry.Hosts)
		assert.Equal(t, SourceBase, snap.Provenance["items[0].hosts[0]"].Input.Kind)
	}
}

func TestAlias_RefusesCaseFoldCollisions(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[struct {
			A int `config:"a" alias:"NAME"`
			B int `config:"name"`
		}](),
		reflect.TypeFor[struct {
			B int `config:"name"`
			A int `config:"a" alias:"NAME"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"old"`
			B int `config:"b" alias:"OLD"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"A"`
		}](),
		reflect.TypeFor[struct {
			A int `config:"a" alias:"K"`
			B int `config:"b" alias:"K"`
		}](),
	}
	for _, typ := range types {
		_, err := schema.Root(typ)
		require.ErrorIs(t, err, ErrSchema)
	}
}

func TestEnvTag_RecursiveSchemasTerminateAndValidate(t *testing.T) {
	type tree map[string]tree
	type list []list
	type cfg struct {
		Tree tree `config:"tree"`
		List list `config:"list"`
	}
	_, err := Load[cfg](t.Context())
	require.NoError(t, err)
	type node struct {
		Port     int    `config:"port" env:"PORT"`
		Children []node `config:"children"`
	}
	_, err = Load[node](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "children[*].port")
}

func TestDiagnostics_WithholdSensitiveMapContents(t *testing.T) {
	type badDefault struct {
		Secrets map[string]string `config:"secrets" default:"FAKE_CREDENTIAL=1,FAKE_CREDENTIAL=2"`
	}
	_, err := Load[badDefault](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
	type entry struct {
		Port int `config:"port" alias:"old"`
	}
	type cfg struct {
		Entries map[string]entry `config:"entries" sensitive:"true"`
	}
	for _, values := range []map[string]any{
		{"old": 1, "typo": 2}, {"old": 1, "port": 2}, {"port": "bad-value"},
	} {
		var logs bytes.Buffer
		var seen *UnknownKeysError
		_, err = Load[cfg](t.Context(), WithDefaults(map[string]any{"entries": map[string]any{"FAKE_CREDENTIAL": values}}),
			WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
			WithUnknownKeys(func(_ context.Context, u *UnknownKeysError) error { seen = u; return u }))
		require.ErrorIs(t, err, ErrValidation)
		assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
		assert.NotContains(t, logs.String(), "FAKE_CREDENTIAL")
		if seen != nil {
			assert.Equal(t, []UnknownKey{{Key: "entries"}}, seen.Keys)
		}
	}
}

func TestValidation_WithholdsSensitiveOperands(t *testing.T) {
	type cfg struct {
		Password string `config:"password" validate:"eq=FAKE_CREDENTIAL"`
		Count    int    `config:"count" validate:"min=1"`
	}
	_, err := Load[cfg](t.Context())
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
	assert.Contains(t, err.Error(), "password(eq)")
	assert.Contains(t, err.Error(), "count(min=1)")
}

func TestAlias_ProviderAnnotationsFollowRewrite(t *testing.T) {
	type cfg struct {
		Port int `config:"port" alias:"old"`
	}
	p := &originProvider{data: map[string]any{"OLD": 80}, annotations: map[string]Source{"old": {Kind: SourceFlag, Name: "--old"}}}
	snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.NoError(t, err)
	assert.Equal(t, 80, snap.Config.Port)
	assert.Equal(t, origin(SourceFlag, "--old"), snap.Provenance["port"])
	p.annotations["port"] = Source{Kind: SourceFlag, Name: "--port"}
	_, err = LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.ErrorIs(t, err, ErrSource)
}

func TestJSONParser_RejectsInexactIntegers(t *testing.T) {
	for _, number := range []string{"18446744073709551617", "-9223372036854775809"} {
		_, err := jsontext.Parser{}.Unmarshal([]byte(`{"number":` + number + `}`))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), number)
	}
	file := filepath.Join(t.TempDir(), "config.json")
	configtest.WriteFile(t, file, `{"password":1e400}`)
	_, err := Load[struct {
		Password float64 `config:"password"`
	}](t.Context(), WithFile(file))
	require.ErrorIs(t, err, ErrFileParse)
	var pe *ParseError
	require.ErrorAs(t, err, &pe)
	assert.NotContains(t, pe.Err.Error(), "1e400")
}

func TestSep_CustomHookSeesSplitInput(t *testing.T) {
	type cfg struct {
		Tagged []string `config:"tagged" sep:";"`
		Plain  []string `config:"plain"`
	}
	var sawSplit bool
	hook := mapstructure.DecodeHookFuncType(func(from, to reflect.Type, data any) (any, error) {
		typeFor := reflect.TypeFor[[]string]()
		if to == typeFor {
			kind := from.Kind()
			if kind == reflect.Slice {
				sawSplit = true
			}
			kind = from.Kind()
			if kind == reflect.String {
				values := []string{"hook"}
				return values, nil
			}
		}
		return data, nil
	})
	got, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"tagged": "a;b", "plain": "a,b"}), WithDecodeHook(hook))
	require.NoError(t, err)
	assert.True(t, sawSplit)
	assert.Equal(t, []string{"a", "b"}, got.Tagged)
	assert.Equal(t, []string{"hook"}, got.Plain)
}

func TestEnv_RefusesWholeMapAndEntryTogether(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels" env:"LABELS"`
	}
	for _, whole := range []string{"APP_LABELS", "LABELS"} {
		for _, environ := range [][]string{{whole + "=a=FAKE_CREDENTIAL", "APP_LABELS_B=entry"}, {"APP_LABELS_B=entry", whole + "=a=FAKE_CREDENTIAL"}} {
			called := false
			_, err := Load[cfg](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string { return environ }), WithUnknownKeys(func(context.Context, *UnknownKeysError) error { called = true; return nil }))
			require.ErrorIs(t, err, ErrValidation)
			assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
			assert.Contains(t, err.Error(), "set both a value and keys beneath it")
			assert.False(t, called)
		}
	}
}

func TestFileParser_SingleParserMigration(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
	}
	for _, suffix := range []string{".yaml", ".yml", ".json", ".custom"} {
		file := filepath.Join(t.TempDir(), "config"+suffix)
		configtest.WriteFile(t, file, "host=local\n")
		got, err := Load[cfg](t.Context(), WithRequiredFile(file), WithFileParser("", kvParser{}), WithFileParser(".yaml", nil), WithFileParser(".yml", nil), WithFileParser(".json", nil))
		require.NoError(t, err)
		assert.Equal(t, "local", got.Host)
	}
}

func TestProvenance_DiagnosticsWithholdSensitiveEntryNames(t *testing.T) {
	type cfg struct {
		Entries map[string]int `config:"entries" sensitive:"true"`
	}
	p := &originProvider{data: map[string]any{"entries": map[string]any{}}, annotations: map[string]Source{`entries["FAKE_CREDENTIAL"]`: {Kind: SourceFlag, Name: "--entry"}}}
	_, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil))
	require.ErrorIs(t, err, ErrSource)
	assert.NotContains(t, err.Error(), "FAKE_CREDENTIAL")
}

func TestTags_ValidateElementsOfNonStringMaps(t *testing.T) {
	types := []reflect.Type{
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" sensitive:"yes"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" env:"PORT"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" sep:";"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Port int `config:"port" example:"FAKE_EXAMPLE"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				A int `config:"a" alias:"b"`
				B int `config:"b"`
			}
		}](),
		reflect.TypeFor[struct {
			Entries map[int]struct {
				Labels map[string]string `config:"labels" default:"invalid"`
			}
		}](),
	}
	for _, typ := range types {
		_, err := schema.Root(typ)
		require.ErrorIs(t, err, ErrSchema)
		assert.NotContains(t, err.Error(), "FAKE_EXAMPLE")
	}
}

// An example its field cannot hold, or one on a section, is refused before
// anything loads, without quoting it.
func TestExample_Refused(t *testing.T) {
	type badType struct {
		Port int `config:"port" example:"not-a-port"`
	}
	_, err := Load[badType](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "example that does not decode into int")
	assert.NotContains(t, err.Error(), "not-a-port")

	type section struct {
		DB struct {
			Host string `config:"host"`
		} `config:"db" example:"x"`
	}
	_, err = Load[section](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "is a section")
}

// A map's default tag is key=value entries, which a file's entries merge
// with; values decode into the map's element type, and a variable holding
// the whole map reads the same way.
func TestMapDefault_EntriesMergeWithSources(t *testing.T) {
	type cfg struct {
		Labels  map[string]string  `config:"labels" default:"team=core,tier=backend"`
		Limits  map[string]int     `config:"limits" default:"read=100,write=10"`
		Routes  map[string]string  `config:"routes" default:"api=http://api:8080/v1?a=b"`
		Weights map[string]float64 `config:"weights"`
		Empty   map[string]string  `config:"empty" default:""`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "labels:\n  tier: frontend\n  owner: web\n")

	got, err := Load[cfg](t.Context(), WithFile(file),
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_WEIGHTS=a=0.5,b=1.5"}
			return values
		}),
		WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"team": "core", "tier": "frontend", "owner": "web"}, got.Labels)
	assert.Equal(t, map[string]int{"read": 100, "write": 10}, got.Limits)
	assert.Equal(t, map[string]string{"api": "http://api:8080/v1?a=b"}, got.Routes)
	assert.Equal(t, map[string]float64{"a": 0.5, "b": 1.5}, got.Weights)
	assert.Equal(t, map[string]string{}, got.Empty)
	assert.Equal(t, map[string]any{"team": "core", "tier": "backend"}, DefaultsFromTags[cfg]()["labels"])
}

// A map default that is not key=value entries is refused before anything
// loads, naming the field and not the entry's text.
func TestMapDefault_MalformedIsASchemaError(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels" default:"team=core,hunter2"`
	}
	_, err := Load[cfg](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "field Labels")
	assert.Contains(t, err.Error(), "map entry 2 is not key=value")
	assert.NotContains(t, err.Error(), "hunter2")

	type twice struct {
		Labels map[string]string `config:"labels" default:"a=1,a=2"`
	}
	_, err = Load[twice](t.Context(), WithSkipValidation())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `repeats a key`)
}

// A map set whole by one variable has its entries attributed to that
// variable, not to the prefix at large.
func TestMapDefault_WholeVariableProvenance(t *testing.T) {
	type cfg struct {
		Labels map[string]string `config:"labels"`
	}
	snap, err := LoadSnapshot[cfg](t.Context(), WithEnvPrefix("APP"), WithSkipValidation(),
		WithEnviron(func() []string {
			values := []string{"APP_LABELS=team=core,tier=1"}
			return values
		}))
	require.NoError(t, err)
	assert.Equal(t, Source{Kind: SourceEnv, Name: "APP_LABELS", Prefix: "APP"}, snap.Provenance[`labels["team"]`].Input)
}

type sepCfg struct {
	Greetings []string `config:"greetings" sep:";" default:"hello, world;hi, there"`
	Ports     []int    `config:"ports" sep:"|" default:"80|443"`
	Whole     []string `config:"whole" sep:"none" default:"a,b"`
	Plain     []string `config:"plain" default:"a,b"`
	Routes    []struct {
		Methods []string `config:"methods" sep:" " default:"GET HEAD"`
	} `config:"routes"`
}

// A sep tag splits a list's default on its separator, or not at all with
// "none"; a field without one still splits on commas; an element field's sep
// applies to the default filled into every element.
func TestSep_Defaults(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "routes:\n  - {}\n")
	got, err := Load[sepCfg](t.Context(), WithFile(file), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, []string{"hello, world", "hi, there"}, got.Greetings)
	assert.Equal(t, []int{80, 443}, got.Ports)
	assert.Equal(t, []string{"a,b"}, got.Whole)
	assert.Equal(t, []string{"a", "b"}, got.Plain)
	require.Len(t, got.Routes, 1)
	assert.Equal(t, []string{"GET", "HEAD"}, got.Routes[0].Methods)
	assert.Equal(t, []any{"hello, world", "hi, there"}, DefaultsFromTags[sepCfg]()["greetings"])
}

// A string a file, variable or env tag sets for the field splits the same
// way; a list a source gives is left as it is.
func TestSep_Sources(t *testing.T) {
	type cfg struct {
		Greetings []string `config:"greetings" sep:";" env:"GREETINGS"`
		Routes    []struct {
			Methods []string `config:"methods" sep:" "`
		} `config:"routes"`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "routes:\n  - methods: GET POST\n  - methods: [PUT, DELETE]\n")
	got, err := Load[cfg](t.Context(), WithFile(file), WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			values := []string{"GREETINGS=hello, world;bye"}
			return values
		}), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, []string{"hello, world", "bye"}, got.Greetings)
	require.Len(t, got.Routes, 2)
	assert.Equal(t, []string{"GET", "POST"}, got.Routes[0].Methods)
	assert.Equal(t, []string{"PUT", "DELETE"}, got.Routes[1].Methods)
}

// A sep tag on anything but a list of values, or an empty one, is refused.
func TestSep_Refused(t *testing.T) {
	type onString struct {
		Name string `config:"name" sep:";"`
	}
	_, err := Load[onString](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "only a list of values is split")

	type onBytes struct {
		Raw []byte `config:"raw" sep:";"`
	}
	_, err = Load[onBytes](t.Context())
	require.ErrorIs(t, err, ErrSchema)

	type onStructs struct {
		Items []struct {
			X int `config:"x"`
		} `config:"items" sep:";"`
	}
	_, err = Load[onStructs](t.Context())
	require.ErrorIs(t, err, ErrSchema)

	type empty struct {
		Hosts []string `config:"hosts" sep:""`
	}
	_, err = Load[empty](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "empty sep tag")
}

func TestReloadTags_CollectionInheritanceAndSharedType(t *testing.T) {
	type plain struct {
		Rate int `config:"rate"`
	}
	type cfg struct {
		Live map[string]plain `config:"live" reload:"live"`
		Boot []plain          `config:"boot"`
	}
	for key, class := range map[string]string{`live["x"].rate`: ReloadLive, "live[*].rate": ReloadLive, "boot[2].rate": ReloadRestart} {
		f, err := FieldFor[cfg](key)
		require.NoError(t, err)
		assert.Equal(t, class, f.Reload)
	}
	type shared struct {
		Rate int `config:"rate" reload:"live"`
	}
	type invalid struct {
		Left  shared `config:"left"`
		Right shared `config:"right"`
	}
	_, err := FieldsChecked[invalid]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "left")
	assert.Contains(t, err.Error(), "right")
}

func TestReloadTags_InlineInheritanceAndValidation(t *testing.T) {
	type inner struct {
		Live    int `config:"live" reload:"live"`
		Inherit int `config:"inherit"`
	}
	type cfg struct {
		Inline inner `config:",squash" reload:"restart"`
	}
	f, err := FieldFor[cfg]("live")
	require.NoError(t, err)
	assert.Equal(t, ReloadLive, f.Reload)
	f, err = FieldFor[cfg]("inherit")
	require.NoError(t, err)
	assert.Equal(t, ReloadRestart, f.Reload)
	type wrapper struct {
		Inline inner `config:",squash"`
	}
	type reused struct {
		Left  wrapper `config:"left"`
		Right wrapper `config:"right"`
	}
	_, err = FieldsChecked[reused]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "left")
	assert.Contains(t, err.Error(), "right")
	_, err = FieldsChecked[struct {
		Value int `config:"value" reload:""`
	}]()
	require.ErrorIs(t, err, ErrSchema)
}

type reloadEmptySection struct{}

type ReloadClassed struct {
	Port int `config:"port" reload:"live"`
}

// The reload check reads every declaration on every route: an empty squashed
// section's own tag, a squashed pointer's, and a section type reached through
// pointers, map entries and list elements, whose tags two keys would share.
func TestReloadTags_DeclarationsOnEveryRoute(t *testing.T) {
	_, err := FieldsChecked[struct {
		reloadEmptySection `config:",squash" reload:""`
		Port               int `config:"port"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field reloadEmptySection has invalid reload class ""`)

	_, err = FieldsChecked[struct {
		*ReloadClassed `config:",squash" reload:"two words"`
	}]()
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), `field ReloadClassed has invalid reload class "two words"`)

	for name, check := range map[string]func() error{
		"pointers": func() error {
			_, fieldsErr := FieldsChecked[struct {
				A *ReloadClassed `config:"a"`
				B *ReloadClassed `config:"b"`
			}]()
			return fieldsErr
		},
		"map entries and list elements": func() error {
			_, fieldsErr := FieldsChecked[struct {
				A map[string]ReloadClassed `config:"a"`
				B []*ReloadClassed         `config:"b"`
			}]()
			return fieldsErr
		},
	} {
		t.Run(name, func(t *testing.T) {
			checkErr := check()
			require.ErrorIs(t, checkErr, ErrSchema)
			assert.Contains(t, checkErr.Error(), "is shared by a")
			assert.Contains(t, checkErr.Error(), " and b")
		})
	}

	// One route to a classed section, however deep, is not shared.
	_, err = FieldsChecked[struct {
		Outer struct {
			reloadEmptySection `config:",squash"`
			Items              map[string][]ReloadClassed `config:"items"`
		} `config:"outer"`
	}]()
	require.NoError(t, err)
}

type reloadRecursive struct {
	Name  string           `config:"name" reload:"live"`
	Child *reloadRecursive `config:"child"`
}

type reloadRecursiveList struct {
	Name     string                 `config:"name" reload:"live"`
	Children []*reloadRecursiveList `config:"children"`
}

// A recursive section that declares reload tags is reached at every depth of
// its recursion, whether the cycle closes on the section or on a pointer to it.
func TestReloadTags_RecursiveSectionsAreShared(t *testing.T) {
	tests := []struct {
		name   string
		check  func() error
		shared string
	}{
		{"the root", func() error { _, err := FieldsChecked[reloadRecursive](); return err }, "$ and child"},
		{"a section", func() error {
			_, err := FieldsChecked[struct {
				N reloadRecursive `config:"n"`
			}]()
			return err
		}, "n and n.child"},
		{"a pointer section", func() error {
			_, err := FieldsChecked[struct {
				N *reloadRecursive `config:"n"`
			}]()
			return err
		}, "n and n.child"},
		{"list elements", func() error {
			_, err := FieldsChecked[struct {
				N []*reloadRecursive `config:"n"`
			}]()
			return err
		}, "n[*] and n[*].child"},
		{"map entries", func() error {
			_, err := FieldsChecked[struct {
				N map[string]*reloadRecursive `config:"n"`
			}]()
			return err
		}, "n[*] and n[*].child"},
		{"through its own list", func() error {
			_, err := FieldsChecked[struct {
				N *reloadRecursiveList `config:"n"`
			}]()
			return err
		}, "n and n.children[*]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.check()
			require.ErrorIs(t, err, ErrSchema)
			assert.Contains(t, err.Error(), "is shared by "+tt.shared+";")
		})
	}
}

type printedFields struct {
	Password string            `config:"password" default:"hunter2"`
	Endpoint string            `config:"endpoint" default:"https://app:hunter2@db.test/"`
	Proxy    string            `config:"proxy" example:"https://app:hunter2@proxy.test/"`
	Labels   map[string]string `config:"labels" default:"team=hunter2"`
	Mode     string            `config:"mode" default:"ephemeral" flag:"mode"`
}

// What may not be printed of a default stays out of a field however it is
// printed, and with it out of all that holds one.
func TestField_PrintsWithoutAWithheldDefault(t *testing.T) {
	changes, err := Diff(&printedFields{Password: "a", Mode: "a"}, &printedFields{Password: "b", Mode: "b"})
	require.NoError(t, err)
	require.Len(t, changes, 2)
	fields := Fields[printedFields]()
	require.Len(t, fields, 5)

	secret := "hunter2"
	hexSecret := hex.EncodeToString([]byte(secret))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%30v"} {
		for name, value := range map[string]any{"changes": changes, "fields": fields, "field": &fields[0]} {
			text := fmt.Sprintf(verb, value)
			assert.NotContains(t, text, secret, "%s of %s", verb, name)
			assert.NotContains(t, text, hexSecret, "%s of %s", verb, name)
		}
	}

	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("reloaded", slog.Any("changes", changes), slog.Any("fields", fields))
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("reloaded", slog.Any("changes", changes), slog.Any("fields", fields))
	assert.Contains(t, logs.String(), "password")
	assert.NotContains(t, logs.String(), secret)
}

// Code reads the tag as declared, and a field with nothing to withhold
// prints with it.
func TestField_KeepsItsTag(t *testing.T) {
	fields := Fields[printedFields]()
	require.Len(t, fields, 5)
	password, mode := fields[0], fields[4]
	assert.Equal(t, "hunter2", password.Tag.Get("default"))
	assert.Equal(t, `{Path:password Tag:[REDACTED] Type:string Sensitive:true EnvRef:false Reload:restart Index:[0]}`, fmt.Sprintf("%+v", password))
	assert.Equal(t, `{Path:mode Tag:config:"mode" default:"ephemeral" flag:"mode" Type:string Sensitive:false EnvRef:false Reload:restart Index:[4]}`, fmt.Sprintf("%+v", mode))
	assert.Equal(t, `{Path: Tag: Type:<nil> Sensitive:false EnvRef:false Reload: Index:[]}`, fmt.Sprintf("%+v", Field{}))
}
