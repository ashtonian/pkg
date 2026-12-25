package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type aliasCfg struct {
	DB struct {
		MaxConns int `config:"max_conns" alias:"maxconns,max_connections"`
	} `config:"db" alias:"database"`
	Items []struct {
		Port int `config:"port" alias:"listen"`
	} `config:"items"`
}

// A key an alias names sets its field, in any section and in list
// elements, and the load warns that it should be renamed.
func TestAlias_ReadsFormerKeysAndWarns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "database:\n  Max_Connections: 50\nitems:\n  - listen: 80\n")
	var logs bytes.Buffer
	got, err := config.Load[aliasCfg](t.Context(), config.WithFile(file), config.WithSkipValidation(),
		config.WithLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))))
	require.NoError(t, err)
	assert.Equal(t, 50, got.DB.MaxConns)
	require.Len(t, got.Items, 1)
	assert.Equal(t, 80, got.Items[0].Port)
	assert.Contains(t, logs.String(), "set under a former name")
	assert.Contains(t, logs.String(), "database (now db) in config file "+file)
	assert.Contains(t, logs.String(), "db.Max_Connections (now db.max_conns)")
	assert.Contains(t, logs.String(), "items[0].listen (now items[0].port)")
}

// Sources merge after the rewrite, so the current key in a later source
// wins over an alias in an earlier one; one source setting both fails.
func TestAlias_PrecedenceAndConflicts(t *testing.T) {
	dir := t.TempDir()
	old, current := filepath.Join(dir, "old.yaml"), filepath.Join(dir, "new.yaml")
	configtest.WriteFile(t, old, "db:\n  maxconns: 10\n")
	configtest.WriteFile(t, current, "db:\n  max_conns: 20\n")
	got, err := config.Load[aliasCfg](t.Context(), config.WithFiles(old, current), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 20, got.DB.MaxConns)

	both := filepath.Join(dir, "both.yaml")
	configtest.WriteFile(t, both, "db:\n  maxconns: 10\n  max_conns: 20\n")
	_, err = config.Load[aliasCfg](t.Context(), config.WithFile(both), config.WithSkipValidation())
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "keys spelled two ways set one key: db.max_conns")
}

// An alias the key grammar cannot hold, or one that collides with a key or
// another alias, is refused before anything loads.
func TestAlias_Refused(t *testing.T) {
	type collides struct {
		A int `config:"a" alias:"b"`
		B int `config:"b"`
	}
	_, err := config.Load[collides](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `field B of config_test.collides uses the name "b", which is an alias of field A`)

	type shared struct {
		A int `config:"a" alias:"old"`
		B int `config:"b" alias:"old"`
	}
	_, err = config.Load[shared](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `fields A and B of config_test.shared both have the alias "old"`)

	type Inner struct {
		X int `config:"x"`
	}
	type squashed struct {
		Inner `config:",squash" alias:"old"`
	}
	_, err = config.Load[squashed](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "is squashed")

	type bad struct {
		A int `config:"a" alias:"x.y"`
	}
	_, err = config.Load[bad](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `alias "x.y"`)
}

// The JSON Schema accepts an alias, marked deprecated, so an editor does not
// reject a file the loader reads.
func TestAlias_JSONSchemaListsDeprecatedNames(t *testing.T) {
	raw, err := inspect.JSONSchema[aliasCfg]()
	require.NoError(t, err)
	var doc struct {
		Properties map[string]struct {
			Deprecated  bool   `json:"deprecated"`
			Description string `json:"description"`
			Properties  map[string]struct {
				Deprecated bool `json:"deprecated"`
			} `json:"properties"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.False(t, doc.Properties["db"].Deprecated)
	assert.True(t, doc.Properties["database"].Deprecated)
	assert.Equal(t, "Renamed to db.", doc.Properties["database"].Description)
	assert.True(t, doc.Properties["db"].Properties["maxconns"].Deprecated)
	assert.True(t, doc.Properties["db"].Properties["max_connections"].Deprecated)
}

type envTagCfg struct {
	Port   int               `config:"port" env:"PORT,HTTP_PORT" desc:"Listen port"`
	DSN    string            `config:"dsn" env:"DATABASE_URL"`
	Labels map[string]string `config:"labels" env:"LABELS"`
	Debug  bool              `config:"debug"`
}

func loadEnvTag(t *testing.T, environ ...string) (*envTagCfg, error) {
	t.Helper()
	envTag, err := config.Load[envTagCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return environ }), config.WithSkipValidation())
	return envTag, err
}

// An env tag's variables are read as written, without the prefix. The
// prefixed variable wins over them, and an earlier tagged one over a later.
func TestEnvTag_ReadsNamedVariables(t *testing.T) {
	got, err := loadEnvTag(t, "HTTP_PORT=81", "PORT=80", "DATABASE_URL=postgres://db", "LABELS=team=core,tier=1")
	require.NoError(t, err)
	assert.Equal(t, 80, got.Port, "PORT is listed before HTTP_PORT")
	assert.Equal(t, "postgres://db", got.DSN)
	assert.Equal(t, map[string]string{"team": "core", "tier": "1"}, got.Labels)

	got, err = loadEnvTag(t, "PORT=80", "APP_PORT=9090", "HTTP_PORT=81")
	require.NoError(t, err)
	assert.Equal(t, 9090, got.Port, "the prefixed variable wins")

	got, err = loadEnvTag(t, "HTTP_PORT=81")
	require.NoError(t, err)
	assert.Equal(t, 81, got.Port)
}

// The environment is read only under WithEnvPrefix, tagged names included.
func TestEnvTag_NotReadWithoutAPrefix(t *testing.T) {
	got, err := config.Load[envTagCfg](t.Context(), config.WithEnviron(func() []string {
		values := []string{"PORT=80"}
		return values
	}), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Zero(t, got.Port)
}

// A tagged name that is another key's own variable could set either: the
// load fails naming both, as for any ambiguous variable.
func TestEnvTag_AmbiguousWithAnotherKey(t *testing.T) {
	type cfg struct {
		Port  int  `config:"port" env:"APP_DEBUG"`
		Debug bool `config:"debug"`
	}
	_, err := config.Load[cfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string {
		values := []string{"APP_DEBUG=1"}
		return values
	}), config.WithSkipValidation())
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "APP_DEBUG (could set debug or port)")
}

// An env tag that no variable can address is refused before anything loads.
func TestEnvTag_Refused(t *testing.T) {
	type section struct {
		DB struct {
			Host string `config:"host"`
		} `config:"db" env:"DB"`
	}
	_, err := config.Load[section](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "no variable can set a struct")

	type item struct {
		Port int `config:"port" env:"ITEM_PORT"`
	}
	type inList struct {
		Items []item `config:"items"`
	}
	_, err = config.Load[inList](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "items[*].port is a key of every list element or map entry")

	type listOfSections struct {
		Items []item `config:"items" env:"ITEMS"`
	}
	_, err = config.Load[listOfSections](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "no variable can set a []config_test.item")

	type twice struct {
		A string `config:"a" env:"SHARED"`
		B string `config:"b" env:"SHARED"`
	}
	_, err = config.Load[twice](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "a and b both name the environment variable SHARED")

	type badName struct {
		A string `config:"a" env:"PORT,2FAST"`
	}
	_, err = config.Load[badName](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `"2FAST" is not a variable name`)
}

// Usage tables, starter files and EnvVars list every variable a key reads.
func TestEnvTag_Listed(t *testing.T) {
	fields := config.Fields[envTagCfg]()
	assert.Equal(t, []string{"APP_PORT", "PORT", "HTTP_PORT"}, fields[0].EnvVars("APP"))
	assert.Nil(t, fields[0].EnvVars(""))

	var usage bytes.Buffer
	require.NoError(t, inspect.PrintUsage[envTagCfg]("APP", inspect.WithWriter(&usage)))
	assert.Contains(t, usage.String(), "APP_PORT, PORT, HTTP_PORT")

	var export bytes.Buffer
	require.NoError(t, inspect.PrintUsage[envTagCfg]("APP", inspect.WithWriter(&export), inspect.WithFormat(inspect.FormatEnv)))
	assert.Contains(t, export.String(), "# export APP_PORT=\n", "an export line names one variable")

	var rows bytes.Buffer
	require.NoError(t, inspect.PrintUsage[envTagCfg]("APP", inspect.WithWriter(&rows), inspect.WithFormat(inspect.FormatJSON)))
	assert.Contains(t, rows.String(), `"env": "APP_PORT",
    "also_env": [
      "PORT",
      "HTTP_PORT"
    ]`)

	var tmpl bytes.Buffer
	require.NoError(t, inspect.PrintTemplate[envTagCfg]("APP", inspect.WithWriter(&tmpl)))
	assert.Contains(t, tmpl.String(), "env APP_PORT, PORT, HTTP_PORT")
	assert.Contains(t, tmpl.String(), "env APP_DSN, DATABASE_URL")
}

type route struct {
	Path    string `config:"path"`
	Timeout string `config:"timeout" default:"5s" alias:"wait"`
}

type formatCfg struct {
	Routes []route          `config:"routes" format:"json" desc:"Routes to serve"`
	Limits map[string]route `config:"limits" format:"json"`
	Tags   []string         `config:"tags" format:"json" default:"[\"a,b\",\"c\"]"`
	DB     formatDB         `config:"db" format:"json" env:"DATABASE"`
}

type formatDB struct {
	Host string `config:"host" default:"localhost"`
	Port int    `config:"port" default:"5432"`
}

func loadFormat(t *testing.T, environ ...string) (*formatCfg, error) {
	t.Helper()
	cfg, err := config.Load[formatCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return environ }), config.WithSkipValidation())
	return cfg, err
}

// A JSON string set for a format:"json" field is parsed before decoding, so
// its keys take the field's aliases and element defaults like any source's.
func TestFormatJSON_Variables(t *testing.T) {
	got, err := loadFormat(t,
		`APP_ROUTES=[{"path":"/a"},{"path":"/b","wait":"1s"}]`,
		`APP_LIMITS={"x":{"path":"/x"}}`,
		`DATABASE={"host":"db.internal"}`)
	require.NoError(t, err)
	assert.Equal(t, []route{{Path: "/a", Timeout: "5s"}, {Path: "/b", Timeout: "1s"}}, got.Routes)
	assert.Equal(t, map[string]route{"x": {Path: "/x", Timeout: "5s"}}, got.Limits)
	assert.Equal(t, formatDB{Host: "db.internal", Port: 5432}, got.DB)
	assert.Equal(t, []string{"a,b", "c"}, got.Tags, "the default is JSON too")
}

// A file may give the value itself, or its JSON text as a string.
func TestFormatJSON_Files(t *testing.T) {
	dir := t.TempDir()
	structured, text := filepath.Join(dir, "structured.yaml"), filepath.Join(dir, "text.yaml")
	configtest.WriteFile(t, structured, "routes:\n  - path: /a\n")
	configtest.WriteFile(t, text, "routes: '[{\"path\":\"/a\"}]'\n")
	for _, file := range []string{structured, text} {
		got, err := config.Load[formatCfg](t.Context(), config.WithFile(file), config.WithSkipValidation())
		require.NoError(t, err)
		assert.Equal(t, []route{{Path: "/a", Timeout: "5s"}}, got.Routes, file)
	}
}

// Keys inside the JSON are checked as any source's: an unknown one fails
// the load with its key and a suggestion.
func TestFormatJSON_StrictKeys(t *testing.T) {
	_, err := loadFormat(t, `APP_ROUTES=[{"pth":"/a"}]`)
	var unknown *config.UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []config.UnknownKey{{Key: "routes[0].pth", Suggestion: "routes[0].path"}}, unknown.Keys)
}

// Text that is not JSON fails with ErrValidation naming the key and the
// line, never quoting the text.
func TestFormatJSON_Malformed(t *testing.T) {
	_, err := loadFormat(t, "APP_ROUTES=[\n{\"path\": hunter2}]")
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "routes (line 2)")
	assert.NotContains(t, err.Error(), "hunter2")
}

// One variable for a section and another for a key inside it cannot both
// be set; JSON null is an explicit null.
func TestFormatJSON_SectionAndNull(t *testing.T) {
	_, err := loadFormat(t, `APP_DB={"host":"a"}`, `APP_DB_PORT=1`)
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "APP_DB and APP_DB_PORT set both a value and keys beneath it")

	got, err := loadFormat(t, `APP_ROUTES=null`)
	require.NoError(t, err)
	assert.Nil(t, got.Routes)
}

// Provenance names the variable that set each element; Diff compares
// element by element.
func TestFormatJSON_ProvenanceAndDiff(t *testing.T) {
	snap, err := config.LoadSnapshot[formatCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithSkipValidation(),
		config.WithEnviron(func() []string {
			values := []string{`APP_ROUTES=[{"path":"/a"}]`}
			return values
		}))
	require.NoError(t, err)
	assert.Equal(t, config.Source{Kind: config.SourceEnv, Name: "APP_ROUTES", Prefix: "APP"}, snap.Provenance["routes[0].path"].Input)
	assert.Equal(t, config.SourceTag, snap.Provenance["routes[0].timeout"].Input.Kind)

	next := *snap.Config
	next.Routes = []route{{Path: "/b", Timeout: "5s"}}
	changes, err := config.Diff(snap.Config, &next)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, "routes[0].path", changes[0].Key)
}

// Usage tables, starter files, the JSON Schema and PrintEnv say a variable
// takes JSON, and PrintEnv writes it.
func TestFormatJSON_Outputs(t *testing.T) {
	var usage bytes.Buffer
	require.NoError(t, inspect.PrintUsage[formatCfg]("APP", inspect.WithWriter(&usage)))
	assert.Contains(t, usage.String(), "APP_ROUTES (JSON)")
	assert.Contains(t, usage.String(), "APP_DB, DATABASE (JSON)")

	var tmpl bytes.Buffer
	require.NoError(t, inspect.PrintTemplate[formatCfg]("APP", inspect.WithWriter(&tmpl)))
	assert.Contains(t, tmpl.String(), "env APP_ROUTES (JSON)")
	assert.Contains(t, tmpl.String(), "env APP_DB, DATABASE (JSON)")

	raw, err := inspect.JSONSchema[formatCfg]()
	require.NoError(t, err)
	var doc struct {
		Properties map[string]struct {
			AnyOf []map[string]any `json:"anyOf"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	require.Len(t, doc.Properties["routes"].AnyOf, 2)
	assert.Equal(t, "application/json", doc.Properties["routes"].AnyOf[1]["contentMediaType"])

	cfg, err := loadFormat(t, `APP_ROUTES=[{"path":"/a"}]`)
	require.NoError(t, err)
	var env bytes.Buffer
	require.NoError(t, inspect.PrintEnv(cfg, "APP", inspect.WithWriter(&env)))
	assert.Contains(t, env.String(), `export APP_ROUTES='[{"path":"/a","timeout":"5s"}]'`)
	assert.Contains(t, env.String(), `export APP_TAGS='["a,b","c"]'`)

	type secretRoutes struct {
		Routes []struct {
			Token string `config:"token"`
		} `config:"routes" format:"json"`
	}
	sec, err := config.Load[secretRoutes](t.Context(), config.WithEnvPrefix("APP"), config.WithSkipValidation(),
		config.WithEnviron(func() []string {
			values := []string{`APP_ROUTES=[{"token":"hunter2"}]`}
			return values
		}))
	require.NoError(t, err)
	env.Reset()
	require.NoError(t, inspect.PrintEnv(sec, "APP", inspect.WithWriter(&env)))
	assert.Contains(t, env.String(), "# routes holds sensitive values and is not shown")
	assert.NotContains(t, env.String(), "hunter2")
}

// A format tag that cannot mean what it says, and a default on a section,
// are refused before anything loads.
func TestFormatJSON_Refused(t *testing.T) {
	type anotherFormat struct {
		Routes []route `config:"routes" format:"yaml"`
	}
	type scalar struct {
		Port int `config:"port" format:"json"`
	}
	type withSep struct {
		Tags []string `config:"tags" format:"json" sep:";"`
	}
	type badDefault struct {
		Routes []route `config:"routes" format:"json" default:"[{\"pth\":\"/a\"}]"`
	}
	type sectionDefault struct {
		DB formatDB `config:"db" default:"x"`
	}
	for want, err := range map[string]error{
		`the one format is "json"`:               loadErr[anotherFormat](t),
		"for a section, map, list or interface":  loadErr[scalar](t),
		"JSON is not split":                      loadErr[withSep](t),
		"has a default that does not decode":     loadErr[badDefault](t),
		"is a section; give its fields defaults": loadErr[sectionDefault](t),
	} {
		require.ErrorIs(t, err, config.ErrSchema, want)
		assert.Contains(t, err.Error(), want)
	}
}

func loadErr[T any](t *testing.T) error {
	_, err := config.Load[T](t.Context())
	return err
}

type koanfNamed struct {
	MaxConns int `koanf:"max_conns" default:"25"`
}

type koanfBase struct {
	Region string `config:"region"`
}

type koanfSquashed struct {
	koanfBase `koanf:",squash"`
}

// koanfSkipped's field would be a section named logger.
type koanfSkipped struct {
	Port   int          `config:"port"`
	Logger *slog.Logger `koanf:"-"`
}

type koanfRemain struct {
	Extra map[string]any `koanf:",remain"`
}

type koanfUnexported struct {
	Port int    `config:"port"`
	name string `koanf:"name"`
}

type koanfNested struct {
	Pools map[string][]koanfNamed `config:"pools"`
}

type bothTags struct {
	MaxConns int            `koanf:"max" config:"max_conns" default:"25"`
	Ignored  int            `koanf:"-" config:"ignored"`
	Extra    map[string]any `koanf:",remain" config:"-"`
}

func loadKoanfTag[T any](ctx context.Context) error {
	_, err := config.Load[T](ctx, config.WithSkipValidation())
	return err
}

// A field with a koanf tag alone would lose its key without a word, so every
// load of its type is refused, naming the field and the tag to write.
func TestKoanfTag_Refused(t *testing.T) {
	assert.Empty(t, koanfUnexported{}.name)
	for _, tt := range []struct {
		name string
		load func(context.Context) error
		want string
	}{
		{"a key", loadKoanfTag[koanfNamed], `field MaxConns of config_test.koanfNamed is tagged koanf:"max_conns", which config does not read; rename the tag to config:"max_conns"`},
		{"squash", loadKoanfTag[koanfSquashed], `rename the tag to config:",squash"`},
		{"skip", loadKoanfTag[koanfSkipped], `field Logger of config_test.koanfSkipped is tagged koanf:"-"`},
		{"remain", loadKoanfTag[koanfRemain], `rename the tag to config:",remain"`},
		{"an unexported field", loadKoanfTag[koanfUnexported], `field name of config_test.koanfUnexported is tagged koanf:"name"`},
		{"an element's field", loadKoanfTag[koanfNested], `field MaxConns of config_test.koanfNamed`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.load(t.Context())
			require.ErrorIs(t, err, config.ErrSchema)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// Decoding a map, the key catalog, the generators, printing and a reloader
// over another library's loader refuse it too.
func TestKoanfTag_RefusedEverywhere(t *testing.T) {
	_, err := config.Decode[koanfNamed](t.Context(), map[string]any{"maxconns": 1})
	require.ErrorIs(t, err, config.ErrSchema)
	_, err = config.FieldsChecked[koanfNamed]()
	require.ErrorIs(t, err, config.ErrSchema)
	_, err = inspect.JSONSchema[koanfNamed]()
	require.ErrorIs(t, err, config.ErrSchema)
	err = inspect.PrintRedacted(&koanfNamed{}, inspect.WithWriter(io.Discard))
	require.ErrorIs(t, err, config.ErrSchema)
	load := func(context.Context) (*koanfNamed, error) {
		cfg := new(koanfNamed)
		return cfg, nil
	}
	_, err = reload.NewFunc(t.Context(), load, configtest.DiscardLogger())
	require.ErrorIs(t, err, config.ErrSchema)
}

// A struct another library decodes too carries both tags, and config reads
// its own.
func TestKoanfTag_BesideAConfigTag(t *testing.T) {
	got, err := config.Decode[bothTags](t.Context(), map[string]any{"max_conns": 9, "ignored": 2})
	require.NoError(t, err)
	assert.Equal(t, bothTags{MaxConns: 9, Ignored: 2}, *got)
}

//lint:file-ignore U1000 the unexported fields are what these configs declare

type unexportedKey struct {
	port int    `config:"port"`
	Name string `config:"name"`
}

type unexportedDefault struct {
	port int    `default:"8080"`
	Name string `config:"name"`
}

type unexportedRule struct {
	port int    `validate:"required"`
	Name string `config:"name"`
}

type unexportedInSection struct {
	Name string        `config:"name"`
	Main unexportedKey `config:"main"`
}

type unexportedInElement struct {
	Name  string          `config:"name"`
	Items []unexportedKey `config:"items"`
}

type unexportedBase struct {
	Region string `config:"region" default:"us"`
	zone   string `config:"zone"`
}

type unexportedInSquashed struct {
	unexportedBase `config:",squash"`
	Name           string `config:"name"`
}

type unexportedSection struct {
	promotedBase `config:"base"`
	Name         string `config:"name"`
}

// A tag config reads on a field decoding cannot set would be ignored, so a
// load refuses it wherever the config's structs reach the field.
func TestUnexportedField_TagIsRefused(t *testing.T) {
	data := map[string]any{"name": "svc"}
	for name, tc := range map[string]struct {
		load func() error
		want string
	}{
		"its key": {
			func() error { _, err := config.Decode[unexportedKey](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"a default": {
			func() error { _, err := config.Decode[unexportedDefault](t.Context(), data); return err },
			"field port of config_test.unexportedDefault is tagged default",
		},
		"a rule": {
			func() error { _, err := config.Decode[unexportedRule](t.Context(), data); return err },
			"field port of config_test.unexportedRule is tagged validate",
		},
		"in a section": {
			func() error { _, err := config.Decode[unexportedInSection](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"in a list element": {
			func() error { _, err := config.Decode[unexportedInElement](t.Context(), data); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
		"in a squashed struct": {
			func() error { _, err := config.Decode[unexportedInSquashed](t.Context(), data); return err },
			"field zone of config_test.unexportedBase is tagged config",
		},
		"an embedded struct with a key": {
			func() error { _, err := config.Decode[unexportedSection](t.Context(), data); return err },
			"field promotedBase of config_test.unexportedSection is tagged config",
		},
		"by a generator": {
			func() error { _, err := inspect.Usage[unexportedKey](); return err },
			"field port of config_test.unexportedKey is tagged config",
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := tc.load()
			require.ErrorIs(t, err, config.ErrSchema)
			assert.Contains(t, err.Error(), tc.want+", but decoding cannot set an unexported field; export it or drop the tag")
		})
	}
	assert.Len(t, config.Fields[unexportedKey](), 1, "raw inspection still lists the type's keys")
}

type promotedBase struct {
	Region string `config:"region" default:"us"`
}

type unexportedState struct {
	promotedBase `config:",squash"`
	Name         string `config:"name"`

	mu     sync.Mutex
	cached string `db:"cached"`
	state  string `config:"-"`
	checks string `config:"-" validate:"required"`
}

// An unexported field with no tag of config's, or one that says it is no
// key, is the program's own, and an embedded struct squashed is promoted.
func TestUnexportedField_WithoutATagIsIgnored(t *testing.T) {
	cfg, err := config.Decode[unexportedState](t.Context(), map[string]any{"name": "svc"})
	require.NoError(t, err)
	assert.Equal(t, "svc", cfg.Name)
	assert.Equal(t, "us", cfg.Region)
}

// shared is unexported, as a package's common settings often are.
type shared struct {
	Order    int    `config:"order" default:"5" desc:"Sort order"`
	Name     string `config:"name"`
	Password string `config:"password" secret:"db#password"`
}

type withShared struct {
	shared `config:",squash"`
	Port   int `config:"port"`
}

// An unexported embedded struct that is squashed contributes its fields to
// every part of the package, as decoding already filled them: tag defaults,
// variables, strict keys, secrets and every output.
func TestUnexportedSquash_IsPromoted(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "name: x\nport: 1\n")
	fetch := func(context.Context, string) (string, error) { return `{"password":"s3cret"}`, nil }
	populator := config.WithSecretPopulator(config.SecretsFrom(fetch))
	opts := []config.Option{config.WithFile(file), config.WithEnvPrefix("APP"), config.WithSkipValidation(),
		config.WithEnviron(func() []string {
			values := []string{"APP_ORDER=7"}
			return values
		}),
		populator}

	got, err := config.Load[withShared](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, withShared{shared: shared{Order: 7, Name: "x", Password: "s3cret"}, Port: 1}, *got)

	got, err = config.Load[withShared](t.Context(), config.WithFile(file), config.WithSkipValidation(), populator)
	require.NoError(t, err)
	assert.Equal(t, 5, got.Order, "the embedded struct's default tag applies")

	typo := filepath.Join(t.TempDir(), "typo.yaml")
	configtest.WriteFile(t, typo, "nmae: x\n")
	_, err = config.Load[withShared](t.Context(), config.WithFile(typo), config.WithSkipValidation())
	var unknown *config.UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, []config.UnknownKey{{Key: "nmae", Suggestion: "name"}}, unknown.Keys)

	paths := []string{}
	for _, f := range config.Fields[withShared]() {
		paths = append(paths, f.Path)
	}
	assert.Equal(t, []string{"order", "name", "password", "port"}, paths)

	key, err := config.KeyOf(got, &got.Order)
	require.NoError(t, err)
	assert.Equal(t, "order", key)

	var usage bytes.Buffer
	require.NoError(t, inspect.PrintUsage[withShared]("APP", inspect.WithWriter(&usage)))
	assert.Contains(t, usage.String(), "APP_ORDER")
	assert.Contains(t, usage.String(), "Sort order")

	raw, err := inspect.JSONSchema[withShared]()
	require.NoError(t, err)
	var doc struct {
		Properties map[string]any `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.ElementsMatch(t, []string{"order", "name", "password", "port"}, slices.Collect(maps.Keys(doc.Properties)))

	var tmpl bytes.Buffer
	require.NoError(t, inspect.PrintTemplate[withShared]("APP", inspect.WithWriter(&tmpl)))
	assert.Contains(t, tmpl.String(), "order: 5\n")

	loaded, err := config.Load[withShared](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"order": "7", "name": "x", "password": redact.Placeholder, "port": "1"}, inspect.RedactedMap(loaded))
	var env bytes.Buffer
	require.NoError(t, inspect.PrintEnv(loaded, "APP", inspect.WithWriter(&env)))
	assert.Contains(t, env.String(), "export APP_ORDER='7'")
	assert.NotContains(t, env.String(), "s3cret")

	next := *loaded
	next.Order = 9
	changes, err := config.Diff(loaded, &next)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, "order", changes[0].Key)

	snap, err := config.LoadSnapshot[withShared](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, "APP_ORDER", snap.Provenance["order"].Input.Name)
	var explain bytes.Buffer
	require.NoError(t, inspect.PrintExplain(snap.Config, snap.Provenance, inspect.WithWriter(&explain)))
	assert.Contains(t, explain.String(), "environment APP_ORDER")
}

// An embedded pointer to an unexported struct cannot be allocated, so it is
// refused rather than silently left unset.
func TestUnexportedSquash_PointerRefused(t *testing.T) {
	type viaPointer struct {
		*shared `config:",squash"`
		Port    int `config:"port"`
	}
	_, err := config.Load[viaPointer](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "squashes a pointer to an unexported struct")
}

// promotedLists is unexported; its lists and map reach the config only by
// promotion through a squashed embedding.
type promotedLists struct {
	Hosts  []string          `config:"hosts" default:"a,b"`
	Labels map[string]string `config:"labels" default:"team=core"`
}

type promotedListsCfg struct {
	promotedLists `config:",squash"`
	Port          int `config:"port"`
}

// A post-load hook editing a list or map in place, promoted through an
// unexported squashed struct, is the hook's change: provenance names it,
// as it does for a direct field, rather than the defaults it replaced.
func TestProvenance_InPlaceEditThroughUnexportedSquash(t *testing.T) {
	snap, err := config.LoadSnapshot[promotedListsCfg](t.Context(),
		config.WithPostLoad(func(_ context.Context, c *promotedListsCfg) error {
			c.Hosts[0] = "hook"
			c.Labels["team"] = "hook"
			return nil
		}), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, []string{"hook", "b"}, snap.Config.Hosts)
	hook := []config.Source{{Kind: config.SourcePostLoad, Name: "0"}}
	assert.Equal(t, hook, snap.Provenance["hosts[0]"].Transforms)
	assert.Equal(t, config.Source{Kind: config.SourceTag}, snap.Provenance["hosts[0]"].Input)
	assert.Empty(t, snap.Provenance["hosts[1]"].Transforms)
	assert.Equal(t, hook, snap.Provenance[`labels["team"]`].Transforms)
}

type promotedListsDefaulted struct {
	promotedLists `config:",squash"`
}

func (c *promotedListsDefaulted) SetDefaults() {
	c.Hosts[0] = "code"
	c.Labels["team"] = "code"
}

// SetDefaults editing a promoted list or map in place sets the defaults it
// wrote: the value it is compared with afterwards is a copy of its own.
func TestDefaulter_InPlaceEditThroughUnexportedSquash(t *testing.T) {
	got, err := config.Load[promotedListsDefaulted](t.Context(), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, []string{"code", "b"}, got.Hosts)
	assert.Equal(t, map[string]string{"team": "code"}, got.Labels)
}

type endpoint struct {
	Path string `config:"path"`
	Port int    `config:"port"`
}

type upstream struct {
	URL      string `config:"url"`
	Password string `config:"password"`
}

type vaulted struct {
	Routes []endpoint `config:"routes"`
}

type structTextCfg struct {
	Routes    []endpoint          `config:"routes"`
	Pointers  []*endpoint         `config:"pointers"`
	ByName    map[string]endpoint `config:"by_name"`
	One       endpoint            `config:"one"`
	Upstreams []upstream          `config:"upstreams"`
	Tagged    []endpoint          `config:"tagged" format:"json"`
	Ports     []int               `config:"ports"`
	Vault     map[string]vaulted  `config:"vault" sensitive:"true"`
}

const (
	listHint   = `a list of structs takes one JSON value from a field tagged format:"json"`
	mapHint    = `a map of structs takes one JSON value from a field tagged format:"json"`
	structHint = `a struct takes one JSON value from a field tagged format:"json"`
	anyHint    = `takes one JSON value`
)

func loadStructText(t *testing.T, values map[string]any, opts ...config.Option) error {
	t.Helper()
	_, err := config.Load[structTextCfg](t.Context(), append(opts, config.WithDefaults(values))...)
	return err
}

// Text set for a struct, or a list or map of them, fails naming the tag
// that lets one string set the field.
func TestStructFromText_NamesTheFormatTag(t *testing.T) {
	const got = `expected a map or struct, got "string"`
	for name, tc := range map[string]struct {
		key, text, want string
	}{
		"list":                   {"routes", `[{"path":"/api"}]`, "'routes[0]' " + got + "; routes: " + listHint},
		"list of pointers":       {"pointers", `[{"path":"/api"}]`, "'pointers[0]' " + got + "; pointers: " + listHint},
		"map":                    {"by_name", `{"a":{"path":"/api"}}`, "'by_name' expected type 'map[string]config_test.endpoint', got unconvertible type 'string'; by_name: " + mapHint},
		"struct":                 {"one", `{"path":"/api"}`, "'one' " + got + "; one: " + structHint},
		"that may hold a secret": {"upstreams", configtest.LeakedSecret, "'upstreams[0]' cannot be decoded into config_test.upstream (it may hold a sensitive value, so the value is not shown); upstreams: " + listHint},
	} {
		t.Run(name, func(t *testing.T) {
			err := loadStructText(t, map[string]any{tc.key: tc.text})
			require.ErrorIs(t, err, config.ErrValidation)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		})
	}
}

func TestStructFromText_Variable(t *testing.T) {
	vars := []string{`APP_ROUTES=[{"path":"/api","port":1}]`}
	environ := func() []string { return vars }
	_, err := config.Load[structTextCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
	require.ErrorIs(t, err, config.ErrValidation)
	want := "'routes[0]' expected a map or struct, got \"string\"; routes: " + listHint + "\n" +
		"'routes[1]' expected a map or struct, got \"string\""
	assert.Contains(t, err.Error(), want, "commas split the text, and the hint is given once")
	var de *mapstructure.DecodeError
	require.ErrorAs(t, err, &de)
	assert.Equal(t, "routes[0]", de.Name())
}

// A key inside a sensitive map is not named, by the hint either.
func TestStructFromText_WithheldKey(t *testing.T) {
	err := loadStructText(t, map[string]any{"vault": map[string]any{configtest.LeakedSecret: map[string]any{"routes": "/api"}}})
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'vault' cannot be decoded (sensitive contents are not shown); "+listHint)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
}

// The tag is no answer where the value is not one string set for the field.
func TestStructFromText_NoHint(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"a list holding text":     {"routes": []any{"/api"}},
		"a map holding text":      {"by_name": map[string]any{"a": "/api"}},
		"a number":                {"routes": 5},
		"a field already tagged":  {"tagged": `"text"`},
		"a list of plain values":  {"ports": "http"},
		"a value within a struct": {"one": map[string]any{"port": "http"}},
	} {
		t.Run(name, func(t *testing.T) {
			err := loadStructText(t, values)
			require.ErrorIs(t, err, config.ErrValidation)
			assert.NotContains(t, err.Error(), anyHint)
		})
	}
}

// A decode hook that reads text for the struct reports what is wrong with
// the text itself.
func TestStructFromText_DecodeHookSpeaksForItself(t *testing.T) {
	target := reflect.TypeFor[endpoint]()
	hook := func(_, to reflect.Type, data any) (any, error) {
		_, isText := data.(string)
		if !isText || to != target {
			return data, nil
		}
		err := errors.New("an endpoint is host:port")
		return nil, err
	}
	err := loadStructText(t, map[string]any{"one": "db"}, config.WithDecodeHook(hook))
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'one' an endpoint is host:port")
	assert.NotContains(t, err.Error(), anyHint)
}

func TestListElements(t *testing.T) {
	tests := []struct {
		name  string
		parts []string
		want  []string
	}{
		{"trimmed", []string{"a", " b", "c "}, []string{"a", "b", "c"}},
		{"empty dropped", []string{"a", "", "  ", "b", ""}, []string{"a", "b"}},
		{"inner space kept", []string{" hello world "}, []string{"hello world"}},
		{"tabs and newlines", []string{"\ta\n", "b\r\n"}, []string{"a", "b"}},
		{"nothing", nil, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, config.ListElements(tt.parts))
		})
	}
}

type listCfg struct {
	Hosts  []string          `config:"hosts" default:"a, b,"`
	Ports  []int             `config:"ports"`
	Paths  []string          `config:"paths" sep:";"`
	Whole  []string          `config:"whole" sep:"none"`
	Labels map[string]string `config:"labels"`
	Items  []struct {
		Tags []string `config:"tags" default:" x , y "`
	} `config:"items"`
}

// Every source that sets a list from a string trims its elements and drops
// the empty ones; sep:"none" keeps the string as written; a list a file
// writes as a list keeps its elements.
func TestListElements_EverySource(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		environ []string
		check   func(t *testing.T, got *listCfg)
	}{
		{
			name:  "tag default",
			check: func(t *testing.T, got *listCfg) { assert.Equal(t, []string{"a", "b"}, got.Hosts) },
		},
		{
			name:    "variable",
			environ: []string{"APP_HOSTS= c ,d", "APP_PORTS=80, 443,"},
			check: func(t *testing.T, got *listCfg) {
				assert.Equal(t, []string{"c", "d"}, got.Hosts)
				assert.Equal(t, []int{80, 443}, got.Ports)
			},
		},
		{
			name:    "sep tag",
			environ: []string{"APP_PATHS=/a ; /b;;"},
			check:   func(t *testing.T, got *listCfg) { assert.Equal(t, []string{"/a", "/b"}, got.Paths) },
		},
		{
			name:    "sep none",
			environ: []string{"APP_WHOLE= a, b "},
			check:   func(t *testing.T, got *listCfg) { assert.Equal(t, []string{" a, b "}, got.Whole) },
		},
		{
			name:    "map entries",
			environ: []string{"APP_LABELS=team=core, tier=1,"},
			check: func(t *testing.T, got *listCfg) {
				assert.Equal(t, map[string]string{"team": "core", "tier": "1"}, got.Labels)
			},
		},
		{
			name: "file string",
			file: "hosts: 'e, f'\n",
			check: func(t *testing.T, got *listCfg) {
				assert.Equal(t, []string{"e", "f"}, got.Hosts)
			},
		},
		{
			name: "file list kept as written",
			file: "hosts: [' e', 'f ']\n",
			check: func(t *testing.T, got *listCfg) {
				assert.Equal(t, []string{" e", "f "}, got.Hosts)
			},
		},
		{
			name: "element default",
			file: "items:\n  - {}\n",
			check: func(t *testing.T, got *listCfg) {
				require.Len(t, got.Items, 1)
				assert.Equal(t, []string{"x", "y"}, got.Items[0].Tags)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := []config.Option{config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return tt.environ })}
			if tt.file != "" {
				file := filepath.Join(t.TempDir(), "config.yaml")
				configtest.WriteFile(t, file, tt.file)
				opts = append(opts, config.WithFile(file))
			}
			got, err := config.Load[listCfg](t.Context(), opts...)
			require.NoError(t, err)
			tt.check(t, got)
		})
	}
}

// PrintEnv writes no variable for a list whose elements splitting would
// change: an empty element, or one with surrounding white space.
func TestPrintEnv_ListElementsSplittingWouldChange(t *testing.T) {
	tests := []struct {
		name  string
		hosts []string
		want  string
	}{
		{"plain", []string{"a", "b"}, "export APP_HOSTS='a,b'"},
		{"surrounding space", []string{" a", "b"}, "# hosts: its list cannot be represented by a variable"},
		{"empty element", []string{"a", ""}, "# hosts: its list cannot be represented by a variable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, inspect.PrintEnv(&listCfg{Hosts: tt.hosts}, "APP", inspect.WithWriter(&out)))
			assert.Contains(t, out.String(), tt.want)
		})
	}
}
