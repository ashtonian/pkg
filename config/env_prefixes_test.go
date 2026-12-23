package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/schema"
)

type layeredDB struct {
	Host string `koanf:"host"`
	Port int    `koanf:"port"`
}

type layeredCfg struct {
	DB     layeredDB         `koanf:"db"`
	Port   int               `koanf:"port" env:"PORT"`
	Labels map[string]string `koanf:"labels"`
}

func environ(vars ...string) config.Option {
	option := config.WithEnviron(func() []string { return vars })
	return option
}

// Each key reads the most specific prefix that sets it, then its env tag's
// names; keys a narrower prefix leaves unset come from a broader one.
func TestEnvPrefixes_Precedence(t *testing.T) {
	for _, tt := range []struct {
		name    string
		environ []string
		want    layeredCfg
	}{
		{
			name:    "the narrower prefix wins",
			environ: []string{"APP_DB_HOST=shared", "APP_WORKER_DB_HOST=worker"},
			want:    layeredCfg{DB: layeredDB{Host: "worker"}},
		},
		{
			name:    "a key the narrower prefix leaves unset is the shared one",
			environ: []string{"APP_WORKER_DB_HOST=worker", "APP_DB_PORT=5432"},
			want:    layeredCfg{DB: layeredDB{Host: "worker", Port: 5432}},
		},
		{
			name:    "every prefixed name outranks an env tag's",
			environ: []string{"PORT=80", "APP_PORT=81"},
			want:    layeredCfg{Port: 81},
		},
		{
			name:    "an env tag's name is read when no prefix sets the key",
			environ: []string{"PORT=80"},
			want:    layeredCfg{Port: 80},
		},
		{
			name:    "map entries merge across prefixes, the narrower winning on a shared key",
			environ: []string{"APP_LABELS_TEAM=core", "APP_LABELS_TIER=1", "APP_WORKER_LABELS_TIER=2"},
			want:    layeredCfg{Labels: map[string]string{"team": "core", "tier": "2"}},
		},
		{
			name:    "a whole map under the narrower prefix replaces the shared one",
			environ: []string{"APP_LABELS=team=core", "APP_WORKER_LABELS=team=worker"},
			want:    layeredCfg{Labels: map[string]string{"team": "worker"}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), environ(tt.environ...))
			require.NoError(t, err)
			assert.Equal(t, tt.want, *got)
		})
	}
}

// Prefixes are read as WithEnvPrefix reads one: a trailing "_" is optional,
// and empty or repeated prefixes are left out.
func TestEnvPrefixes_List(t *testing.T) {
	assert.Equal(t, []string{"APP_WORKER", "APP"}, schema.EnvPrefixList([]string{"APP_WORKER_", "", "APP", "APP_", "APP_WORKER"}))
	assert.Nil(t, schema.EnvPrefixList([]string{"", "_"}))

	got, err := config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes("", "APP_"), environ("APP_DB_HOST=h"))
	require.NoError(t, err)
	assert.Equal(t, "h", got.DB.Host, "an empty service prefix leaves the shared one")

	got, err = config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes(), environ("APP_DB_HOST=h", "PORT=80"))
	require.NoError(t, err)
	assert.Zero(t, *got, "with no prefix the environment, env tags included, is not read")

	got, err = config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), config.WithEnvPrefix("APP"), environ("APP_WORKER_DB_HOST=w", "APP_DB_HOST=h"))
	require.NoError(t, err)
	assert.Equal(t, "h", got.DB.Host, "the last call wins")
}

// A variable under a broader prefix that a narrower prefix's key reads is
// not unknown; one only a sibling service reads can be claimed, so a strict
// handler still reports a misspelling, with the variable it most likely
// meant.
func TestEnvPrefixes_UnknownVariables(t *testing.T) {
	var reported *config.UnknownKeysError
	strict := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
		reported = unknown
		return unknown
	})
	_, err := config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), strict,
		environ("APP_WORKER_DB_HOST=w", "APP_DB_HOST=h"))
	require.NoError(t, err, "APP_WORKER_DB_HOST is under APP too, and APP_WORKER's db.host reads it")

	_, err = config.Load[layeredCfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), strict,
		config.WithVariableFilter(func(name string) bool {
			claimed := strings.HasPrefix(name, "APP_API_")
			return claimed
		}),
		environ("APP_API_DB_HOST=api", "APP_WORKER_DB_HOTS=typo"))
	require.ErrorIs(t, err, config.ErrValidation)
	require.NotNil(t, reported)
	assert.Equal(t, []config.UnknownKey{{Key: "APP_WORKER_DB_HOTS", Suggestion: "APP_WORKER_DB_HOST"}}, reported.Variables)
}

type publisherCfg struct {
	QueueURL string            `koanf:"queue_url"`
	Region   string            `koanf:"region" env:"APP_REGION_NAME"`
	Topics   map[string]string `koanf:"topics"`
}

type auditCfg struct {
	Sink string `koanf:"sink"`
}

// A load claims what a sibling service's config reads under that service's
// prefixes: each key's variable under each prefix, its env tags' names and
// its map entries. A strict handler then reports only what no service reads,
// a sibling's misspelling included.
func TestWithVariablesOf_ClaimsASiblingsVariables(t *testing.T) {
	var reported []string
	strict := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
		reported = nil
		for _, v := range unknown.Variables {
			reported = append(reported, v.Key)
		}
		return nil
	})
	worker := []config.Option{config.WithEnvPrefixes("APP_WORKER", "APP"), strict, environ(
		"APP_WORKER_DB_HOST=w",
		"APP_PUBLISHER_QUEUE_URL=nats://pub",
		"APP_QUEUE_URL=nats://shared",
		"APP_REGION_NAME=eu",
		"APP_PUBLISHER_TOPICS_ORDERS=orders.v1",
		"APP_AUDIT_SINK=stdout",
		"APP_PUBLISHER_QUEUE_ULR=typo",
		"APP_DB_HSOT=typo",
	)}
	for _, tt := range []struct {
		name   string
		claims []config.Option
		want   []string
	}{
		{
			name: "no claim reports every variable the worker does not read",
			want: []string{"APP_AUDIT_SINK", "APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR", "APP_PUBLISHER_QUEUE_URL", "APP_PUBLISHER_TOPICS_ORDERS", "APP_QUEUE_URL", "APP_REGION_NAME"},
		},
		{
			name:   "the publisher's keys, env tag and map entries are claimed",
			claims: []config.Option{config.WithVariablesOf[publisherCfg]("APP_PUBLISHER", "APP")},
			want:   []string{"APP_AUDIT_SINK", "APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR"},
		},
		{
			name:   "calls accumulate",
			claims: []config.Option{config.WithVariablesOf[publisherCfg]("APP_PUBLISHER", "APP"), config.WithVariablesOf[auditCfg]("APP_AUDIT", "APP")},
			want:   []string{"APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR"},
		},
		{
			name: "a filter and a claim each claim their own",
			claims: []config.Option{
				config.WithVariablesOf[publisherCfg]("APP_PUBLISHER", "APP"),
				config.WithVariableFilter(func(name string) bool {
					claimed := strings.HasPrefix(name, "APP_AUDIT_")
					return claimed
				}),
			},
			want: []string{"APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR"},
		},
		{
			name:   "only the prefixes given are claimed, with the env tags' names",
			claims: []config.Option{config.WithVariablesOf[publisherCfg]("APP_PUBLISHER")},
			want:   []string{"APP_AUDIT_SINK", "APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR", "APP_QUEUE_URL"},
		},
		{
			name:   "with no prefix nothing is claimed, env tags included",
			claims: []config.Option{config.WithVariablesOf[publisherCfg]()},
			want:   []string{"APP_AUDIT_SINK", "APP_DB_HSOT", "APP_PUBLISHER_QUEUE_ULR", "APP_PUBLISHER_QUEUE_URL", "APP_PUBLISHER_TOPICS_ORDERS", "APP_QUEUE_URL", "APP_REGION_NAME"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts := append(slices.Clone(worker), tt.claims...)
			got, err := config.Load[layeredCfg](t.Context(), opts...)
			require.NoError(t, err)
			assert.Equal(t, "w", got.DB.Host)
			slices.Sort(reported)
			assert.Equal(t, tt.want, reported)
		})
	}
}

// A claimed type a load would refuse fails every load that claims it, before
// any source is read.
func TestWithVariablesOf_RefusedType(t *testing.T) {
	_, err := config.Load[layeredCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithVariablesOf[int]("APP"))
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "claiming the variables of int")

	type conflicting struct {
		A string `koanf:"port"`
		B string `koanf:"PORT"`
	}
	_, err = config.Load[layeredCfg](t.Context(), config.WithVariablesOf[conflicting]("APP"))
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "claiming the variables of config_test.conflicting")
}

// A name that reads one key under one prefix and another key under a second
// fails the load naming every reading and where it comes from.
func TestEnvPrefixes_AmbiguousAcrossPrefixes(t *testing.T) {
	type worker struct {
		DB layeredDB `koanf:"db"`
	}
	type cfg struct {
		DB     layeredDB `koanf:"db"`
		Worker worker    `koanf:"worker"`
		Port   int       `koanf:"port" env:"APP_WORKER_DB_PORT"`
	}
	_, err := config.Load[cfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), environ("APP_WORKER_DB_HOST=h"))
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "APP_WORKER_DB_HOST (could set db.host under APP_WORKER or worker.db.host under APP)")

	_, err = config.Load[cfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), environ("APP_WORKER_DB_PORT=1"))
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "APP_WORKER_DB_PORT (could set db.port under APP_WORKER or port by its env tag or worker.db.port under APP)")
}

// A whole map or format:"json" section and a key beneath it cannot both be
// set, under one prefix or across two: the load fails naming both variables.
func TestEnvPrefixes_ValueAndKeysBeneathIt(t *testing.T) {
	type cfg struct {
		DB     layeredDB         `koanf:"db" format:"json"`
		Labels map[string]string `koanf:"labels"`
	}
	for _, tt := range []struct {
		name    string
		environ []string
		names   []string
	}{
		{"shared map, narrower entry", []string{"APP_LABELS=team=core", "APP_WORKER_LABELS_TIER=2"}, []string{"APP_LABELS", "APP_WORKER_LABELS_TIER"}},
		{"narrower map, shared entry", []string{"APP_WORKER_LABELS=team=core", "APP_LABELS_TIER=2"}, []string{"APP_WORKER_LABELS", "APP_LABELS_TIER"}},
		{"shared section, narrower key", []string{`APP_DB={"host":"h"}`, "APP_WORKER_DB_PORT=1"}, []string{"APP_DB", "APP_WORKER_DB_PORT"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := config.Load[cfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"), environ(tt.environ...))
			require.ErrorIs(t, err, config.ErrValidation)
			assert.Contains(t, err.Error(), "set both a value and keys beneath it")
			for _, name := range tt.names {
				assert.Contains(t, err.Error(), name)
			}
		})
	}
}

// Provenance names the variable behind each value and the prefix it was
// read under; an env tag's name has none.
func TestEnvPrefixes_Provenance(t *testing.T) {
	snap, err := config.LoadSnapshot[layeredCfg](t.Context(), config.WithEnvPrefixes("APP_WORKER", "APP"),
		environ("APP_WORKER_DB_HOST=w", "APP_DB_HOST=h", "APP_DB_PORT=1", "PORT=80", "APP_WORKER_LABELS_TEAM=core"))
	require.NoError(t, err)
	env := func(name, prefix string) config.Origin {
		env := config.Origin{Input: config.Source{Kind: config.SourceEnv, Name: name, Prefix: prefix}, Exact: true}
		return env
	}
	assert.Equal(t, env("APP_WORKER_DB_HOST", "APP_WORKER"), snap.Provenance["db.host"])
	assert.Equal(t, env("APP_DB_PORT", "APP"), snap.Provenance["db.port"])
	assert.Equal(t, env("PORT", ""), snap.Provenance["port"])
	assert.Equal(t, env("APP_WORKER_LABELS_TEAM", "APP_WORKER"), snap.Provenance[`labels["team"]`])
}

// A reloader reads every prefix again on each reload.
func TestEnvPrefixes_Reload(t *testing.T) {
	var mu sync.Mutex
	vars := []string{"APP_DB_HOST=shared"}
	r, err := config.NewReloader[layeredCfg](t.Context(), []config.Option{
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return vars
		}),
	})
	require.NoError(t, err)
	assert.Equal(t, "shared", r.Config().DB.Host)

	mu.Lock()
	vars = []string{"APP_DB_HOST=shared", "APP_WORKER_DB_HOST=worker"}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "worker", r.Config().DB.Host)

	mu.Lock()
	vars = []string{"APP_DB_HOST=moved"}
	mu.Unlock()
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "moved", r.Config().DB.Host, "a narrower variable removed falls back to the shared one")
}

// Every diagnostic names a key's variables in the order a load reads them.
func TestEnvPrefixes_Diagnostics(t *testing.T) {
	fields := config.Fields[layeredCfg]()
	assert.Equal(t, []string{"APP_WORKER_PORT", "APP_PORT", "PORT"}, fields[2].EnvVars("APP_WORKER", "APP_"))
	assert.Equal(t, "APP_WORKER_PORT", fields[2].EnvVar("APP_WORKER"))
	assert.Nil(t, fields[2].EnvVars())

	rows, err := inspect.Usage[layeredCfg]("APP_WORKER", "APP")
	require.NoError(t, err)
	byKey := map[string]inspect.UsageEntry{}
	for _, r := range rows {
		byKey[r.Key] = r
	}
	port := byKey["port"]
	assert.Equal(t, "APP_WORKER_PORT", port.Env)
	assert.Equal(t, []string{"APP_PORT", "PORT"}, port.AlsoEnv)
	assert.Equal(t, []string{"APP_WORKER_PORT", "APP_PORT", "PORT"}, port.EnvVars)
	assert.Equal(t, []string{"APP_WORKER_LABELS_<KEY>", "APP_LABELS_<KEY>"}, byKey["labels[*]"].EnvVars)
	assert.Equal(t, []string{"APP_DB_HOST"}, byKey["db.host"].AlsoEnv, "no env tag: only the broader prefix")

	var table bytes.Buffer
	require.NoError(t, inspect.PrintUsage[layeredCfg]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"), inspect.WithWriter(&table)))
	assert.Contains(t, table.String(), "APP_WORKER_DB_HOST, APP_DB_HOST")
	assert.Contains(t, table.String(), "APP_WORKER_PORT, APP_PORT, PORT")

	var markdown bytes.Buffer
	require.NoError(t, inspect.PrintUsage[layeredCfg]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"), inspect.WithWriter(&markdown), inspect.WithFormat(inspect.FormatMarkdown)))
	assert.Contains(t, markdown.String(), "| APP_WORKER_PORT, APP_PORT, PORT |")

	var exports bytes.Buffer
	require.NoError(t, inspect.PrintUsage[layeredCfg]("", inspect.WithFallbackEnvPrefixes("APP_WORKER", "APP"), inspect.WithWriter(&exports), inspect.WithFormat(inspect.FormatEnv)))
	assert.Contains(t, exports.String(), "# export APP_WORKER_PORT=\n", "an export names the most specific variable")

	var tmpl bytes.Buffer
	require.NoError(t, inspect.PrintTemplate[layeredCfg]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"), inspect.WithWriter(&tmpl)))
	assert.Contains(t, tmpl.String(), "# int; env APP_WORKER_PORT, APP_PORT, PORT\n")
	assert.Contains(t, tmpl.String(), "# env APP_WORKER_LABELS_<KEY>, APP_LABELS_<KEY>\n")

	raw, err := inspect.JSONSchema[layeredCfg]("APP_WORKER", "APP")
	require.NoError(t, err)
	var doc struct {
		Properties map[string]struct {
			Env        []string `json:"x-config-env"`
			Properties map[string]struct {
				Env []string `json:"x-config-env"`
			} `json:"properties"`
			AnyOf []struct {
				AdditionalProperties struct {
					Env []string `json:"x-config-env"`
				} `json:"additionalProperties"`
			} `json:"anyOf"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.Equal(t, []string{"APP_WORKER_PORT", "APP_PORT", "PORT"}, doc.Properties["port"].Env)
	assert.Equal(t, []string{"APP_WORKER_DB_HOST", "APP_DB_HOST"}, doc.Properties["db"].Properties["host"].Env)
	assert.Nil(t, doc.Properties["db"].Env, "no variable sets a section whole")
	assert.Equal(t, []string{"APP_WORKER_LABELS", "APP_LABELS"}, doc.Properties["labels"].Env)
	assert.Equal(t, []string{"APP_WORKER_LABELS_<KEY>", "APP_LABELS_<KEY>"}, doc.Properties["labels"].AnyOf[0].AdditionalProperties.Env)

	raw, err = inspect.JSONSchema[layeredCfg]()
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "x-config-env", "without a prefix the environment is not read")
}

// PrintEnv writes each key under the first prefix, and leaves out a name
// that another key reads under any prefix of the load.
func TestEnvPrefixes_PrintEnv(t *testing.T) {
	type worker struct {
		DB layeredDB `koanf:"db"`
	}
	type cfg struct {
		DB     layeredDB `koanf:"db"`
		Worker worker    `koanf:"worker"`
	}
	c := cfg{DB: layeredDB{Host: "h", Port: 1}, Worker: worker{DB: layeredDB{Host: "w"}}}

	var single bytes.Buffer
	require.NoError(t, inspect.PrintEnv(c, "APP_WORKER", inspect.WithWriter(&single)))
	assert.Contains(t, single.String(), "export APP_WORKER_DB_HOST='h'\n", "alone, APP_WORKER reads it as db.host only")

	var layered bytes.Buffer
	require.NoError(t, inspect.PrintEnv(c, "APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"), inspect.WithWriter(&layered)))
	out := layered.String()
	assert.Contains(t, out, "# db.host: no variable sets it alone; set it in a config file\n", "under APP it is worker.db.host")
	assert.Contains(t, out, "export APP_WORKER_WORKER_DB_HOST='w'\n")

	assert.EqualError(t, inspect.PrintEnv(c, "", inspect.WithFallbackEnvPrefixes("")), "config: PrintEnv needs an environment prefix")
}
