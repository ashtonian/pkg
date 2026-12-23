package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// shared is unexported, as a package's common settings often are.
type shared struct {
	Order    int    `koanf:"order" default:"5" desc:"Sort order"`
	Name     string `koanf:"name"`
	Password string `koanf:"password" secret:"db#password"`
}

type withShared struct {
	shared `koanf:",squash"`
	Port   int `koanf:"port"`
}

// An unexported embedded struct that is squashed contributes its fields to
// every part of the package, as decoding already filled them: tag defaults,
// variables, strict keys, secrets and every output.
func TestUnexportedSquash_IsPromoted(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "name: x\nport: 1\n")
	fetch := func(context.Context, string) (string, error) { return `{"password":"s3cret"}`, nil }
	opts := []config.Option{config.WithFile(file), config.WithEnvPrefix("APP"), config.WithSkipValidation(),
		config.WithEnviron(func() []string {
			values := []string{"APP_ORDER=7"}
			return values
		}),
		config.WithSecretPopulator(config.SecretsFrom(fetch))}

	got, err := config.Load[withShared](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, withShared{shared: shared{Order: 7, Name: "x", Password: "s3cret"}, Port: 1}, *got)

	got, err = config.Load[withShared](t.Context(), config.WithFile(file), config.WithSkipValidation())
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

// A reloader publishes and applies changes to the promoted keys.
func TestUnexportedSquash_Reloads(t *testing.T) {
	var mu sync.Mutex
	settings := map[string]any{"order": 1}
	src, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		entries := maps.Clone(settings)
		return entries, nil
	}, "")
	require.NoError(t, err)
	var applied []int
	r, err := config.NewReloader[withShared](t.Context(), []config.Option{config.WithBaseProvider(src, nil), config.WithSkipValidation()},
		config.WithApplier(config.Applier[withShared]{Name: "order", Prefixes: []string{"order"},
			Apply: func(_ context.Context, ev config.ApplyEvent[withShared]) (config.ApplyResult, error) {
				applied = append(applied, ev.Desired.Order)
				return config.ApplyResult{}, nil
			}}))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.Background())) })

	mu.Lock()
	settings = map[string]any{"order": 2}
	mu.Unlock()
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 2, r.Config().Order)
	require.Len(t, res.Changes, 1)
	assert.Equal(t, "order", res.Changes[0].Key)
	assert.Equal(t, []int{2}, applied)
}

// An embedded pointer to an unexported struct cannot be allocated, so it is
// refused rather than silently left unset.
func TestUnexportedSquash_PointerRefused(t *testing.T) {
	type viaPointer struct {
		*shared `koanf:",squash"`
		Port    int `koanf:"port"`
	}
	_, err := config.Load[viaPointer](t.Context())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "squashes a pointer to an unexported struct")
}

// promotedLists is unexported; its lists and map reach the config only by
// promotion through a squashed embedding.
type promotedLists struct {
	Hosts  []string          `koanf:"hosts" default:"a,b"`
	Labels map[string]string `koanf:"labels" default:"team=core"`
}

type promotedListsCfg struct {
	promotedLists `koanf:",squash"`
	Port          int `koanf:"port"`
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
	promotedLists `koanf:",squash"`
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
