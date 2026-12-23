package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type provItem struct {
	Port  int `koanf:"port"`
	Limit int `koanf:"limit" default:"50"`
}

type provDB struct {
	Host     string `koanf:"host" default:"localhost"`
	Port     int    `koanf:"port" default:"5432"`
	Password string `koanf:"password"`
}

type provCfg struct {
	Name     string              `koanf:"name" default:"app"`
	Region   string              `koanf:"region"`
	Zone     string              `koanf:"zone"`
	Replicas int                 `koanf:"replicas"`
	Debug    bool                `koanf:"debug"`
	Unset    string              `koanf:"unset"`
	DB       provDB              `koanf:"db"`
	Labels   map[string]string   `koanf:"labels"`
	Tags     []string            `koanf:"tags"`
	Items    map[string]provItem `koanf:"items"`
	Opt      *provItem           `koanf:"opt"`
}

func origin(kind SourceKind, name string) Origin {
	o := Origin{Input: Source{Kind: kind, Name: name}, Exact: true}
	return o
}

// Every layer is attributed to the source the merge kept — a later source
// that sets the value a lower one had still owns it — and a key no source
// set is the zero value's.
func TestProvenance_AllLayersAndEqualAssignments(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "region: eu\ndb:\n  port: 5432\n  password: s3cret\n")
	snap, err := LoadSnapshot[provCfg](t.Context(),
		WithDefaults(map[string]any{"zone": "a"}),
		WithBaseProvider(confmap.Provider(map[string]any{"replicas": 2, "region": "us"}, "."), nil),
		WithFile(file),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			values := []string{"APP_DEBUG=true"}
			return values
		}),
		WithOverrideProvider(confmap.Provider(map[string]any{"replicas": 3}, "."), nil),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	assert.Equal(t, uint64(0), snap.Generation)
	p := snap.Provenance
	assert.Equal(t, origin(SourceTag, ""), p["name"])
	assert.Equal(t, origin(SourceDefaults, ""), p["zone"])
	assert.Equal(t, origin(SourceFile, file), p["region"], "the file beats the base provider")
	assert.Equal(t, origin(SourceOverride, "0"), p["replicas"])
	assert.Equal(t, Origin{Input: Source{Kind: SourceEnv, Name: "APP_DEBUG", Prefix: "APP"}, Exact: true}, p["debug"])
	assert.Equal(t, origin(SourceZero, ""), p["unset"])
	assert.Equal(t, origin(SourceTag, ""), p["db.host"])
	assert.Equal(t, origin(SourceFile, file), p["db.port"], "set to its default, by the file")
	assert.Equal(t, origin(SourceFile, file), p["db.password"])
}

// The merge is koanf's: maps merge entry by entry, an empty map changes
// nothing, a list is replaced whole, and an explicit null is the source's.
func TestProvenance_MapMergeListReplaceNull(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "labels:\n  team: core\ntags: [c]\nopt: null\n")
	base := map[string]any{
		"labels": map[string]any{"team": "x", "tier": "1"},
		"tags":   []any{"a", "b"},
		"opt":    map[string]any{"port": 1},
	}
	empty := map[string]any{"labels": map[string]any{}}
	snap, err := LoadSnapshot[provCfg](t.Context(),
		WithBaseProvider(confmap.Provider(base, ""), nil),
		WithFile(file),
		WithOverrideProvider(confmap.Provider(empty, ""), nil),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	p := snap.Provenance
	assert.Equal(t, origin(SourceFile, file), p[`labels["team"]`])
	assert.Equal(t, origin(SourceBase, "0"), p[`labels["tier"]`], "an empty map over a map clears nothing")
	assert.Equal(t, origin(SourceFile, file), p["tags[0]"])
	_, stale := p["tags[1]"]
	assert.False(t, stale, "a replaced list leaves no element of the old one")
	assert.Equal(t, origin(SourceFile, file), p["opt"], "an explicit null is the file's")
	_, beneath := p["opt.port"]
	assert.False(t, beneath)
}

// An element default filled after the merge is the tag's, and a map decoded
// as a one-element list is that element.
func TestProvenance_ElementDefaultsAndReshaping(t *testing.T) {
	type cfg struct {
		Items map[string]provItem `koanf:"items"`
		List  []provItem          `koanf:"list"`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "items:\n  audit:\n    port: 1\nlist:\n  port: 2\n")
	snap, err := LoadSnapshot[cfg](t.Context(), WithFile(file), WithSkipValidation())
	require.NoError(t, err)
	p := snap.Provenance
	assert.Equal(t, origin(SourceFile, file), p[`items["audit"].port`])
	assert.Equal(t, origin(SourceTag, ""), p[`items["audit"].limit`])
	assert.Equal(t, origin(SourceFile, file), p["list[0].port"])
	assert.Equal(t, origin(SourceTag, ""), p["list[0].limit"])
}

// originProvider annotates its keys, and counts its reads.
type originProvider struct {
	data        map[string]any
	annotations map[string]Source
	reads       int
}

func (o *originProvider) Read() (map[string]any, error) {
	o.reads++
	return o.data, nil
}

func (o *originProvider) ReadBytes() ([]byte, error) {
	err := errors.New("map only")
	return nil, err
}

func (o *originProvider) ReadWithOrigins(context.Context) (map[string]any, map[string]Source, error) {
	o.reads++
	return o.data, o.annotations, nil
}

// An OriginProvider names its keys' sources, in one read; a key it does not
// annotate is the provider's, and an annotation naming no key it returned
// fails the load.
func TestProvenance_OriginProvider(t *testing.T) {
	op := &originProvider{
		data:        map[string]any{"db": map[string]any{"host": "h", "port": 1}, "labels": map[string]any{"team": "t"}},
		annotations: map[string]Source{"db.host": {Kind: SourceFlag, Name: "--db-host"}, "labels": {Kind: SourceFlag, Name: "--labels"}},
	}
	snap, err := LoadSnapshot[provCfg](t.Context(), WithOverrideProvider(op, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 1, op.reads, "one read for data and origins")
	p := snap.Provenance
	assert.Equal(t, origin(SourceFlag, "--db-host"), p["db.host"])
	assert.Equal(t, origin(SourceOverride, "0"), p["db.port"])
	assert.Equal(t, origin(SourceFlag, "--labels"), p[`labels["team"]`], "a section's annotation covers its keys")

	_, err = Load[provCfg](t.Context(), WithOverrideProvider(op, nil), WithSkipValidation())
	require.NoError(t, err)

	op.annotations = map[string]Source{"db.name": {Kind: SourceFlag, Name: "--db-name"}}
	_, err = LoadSnapshot[provCfg](t.Context(), WithOverrideProvider(op, nil), WithSkipValidation())
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "db.name")
}

// A stage that changes a value is listed after the input; one that writes
// the value the key already held is not.
func TestProvenance_Transforms(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "db:\n  password: from-file\n")
	snap, err := LoadSnapshot[provCfg](t.Context(),
		WithFile(file),
		WithSecretPopulator(func(_ context.Context, target any) error {
			target.(*provCfg).DB.Password = "from-store"
			return nil
		}),
		WithPostLoad(func(_ context.Context, c *provCfg) error {
			c.Name = "renamed"
			c.Region = "" // already empty: no change
			return nil
		}),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	p := snap.Provenance
	assert.Equal(t, Origin{Input: Source{Kind: SourceFile, Name: file}, Transforms: []Source{{Kind: SourceSecrets}}, Exact: true}, p["db.password"])
	assert.Equal(t, Origin{Input: Source{Kind: SourceTag}, Transforms: []Source{{Kind: SourcePostLoad, Name: "0"}}, Exact: true}, p["name"])
	assert.Equal(t, origin(SourceZero, ""), p["region"])
}

// A reloader WithProvenance publishes the origins of each config with it,
// and a refused reload keeps the previous ones.
func TestProvenance_Reloader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "region: eu\n")
	r, err := NewReloader[provCfg](t.Context(), []Option{WithFile(file), WithSkipValidation()}, WithProvenance())
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, origin(SourceFile, file), r.Snapshot().Provenance["region"])

	configtest.WriteFile(t, file, "replicas: 2\n")
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, origin(SourceZero, ""), r.Snapshot().Provenance["region"])
	assert.Equal(t, origin(SourceFile, file), r.Snapshot().Provenance["replicas"])

	configtest.WriteFile(t, file, "replicas: [\n")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrReload)
	assert.Equal(t, origin(SourceFile, file), r.Snapshot().Provenance["replicas"])

	_, err = NewReloaderFunc(t.Context(), func(context.Context) (*provCfg, error) {
		cfg := &provCfg{}
		return cfg, nil
	}, WithProvenance())
	require.Error(t, err)

	plain, err := NewReloader[provCfg](t.Context(), []Option{WithFile(file + ".absent"), WithSkipValidation()})
	require.NoError(t, err)
	assert.Nil(t, plain.Snapshot().Provenance, "recorded only on request")
}

// A map keyed by anything but strings merges as koanf merges it — by its
// keys' text, entry by entry — and is attributed the same way.
func TestProvenance_NormalizedMaps(t *testing.T) {
	type cfg struct {
		Labels map[string]string `koanf:"labels"`
	}
	base := &originProvider{data: map[string]any{"labels": map[any]any{"old": "base"}}}
	over := &originProvider{data: map[string]any{"labels": map[any]any{"new": "override"}}}
	snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(base, nil), WithOverrideProvider(over, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"old": "base", "new": "override"}, snap.Config.Labels)
	assert.Equal(t, origin(SourceBase, "0"), snap.Provenance[`labels["old"]`])
	assert.Equal(t, origin(SourceOverride, "0"), snap.Provenance[`labels["new"]`])
	assert.IsType(t, map[any]any{}, base.data["labels"], "the provider's map is not changed")
}

// An element default is the tag's in a list as in a map, and in a list of
// maps decoded into a map.
func TestProvenance_ListElementDefaults(t *testing.T) {
	type cfg struct {
		List []provItem          `koanf:"list"`
		Rows map[string]provItem `koanf:"rows"`
	}
	p := confmap.Provider(map[string]any{
		"list": []any{map[string]any{"port": 3}},
		"rows": []any{map[string]any{"a": map[string]any{"port": 4}}, map[string]any{"a": map[string]any{"port": 5}}},
	}, "")
	snap, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(p, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 50, snap.Config.List[0].Limit)
	assert.Equal(t, origin(SourceBase, "0"), snap.Provenance["list[0].port"])
	assert.Equal(t, origin(SourceTag, ""), snap.Provenance["list[0].limit"])
	assert.Equal(t, 5, snap.Config.Rows["a"].Port, "the later element wins")
	assert.Equal(t, origin(SourceBase, "0"), snap.Provenance[`rows["a"].port`])
	assert.Equal(t, origin(SourceTag, ""), snap.Provenance[`rows["a"].limit`])
}

// A decode hook that rebuilds a map leaves what is in it untraceable.
func TestProvenance_DecodeHookRebuildingIsInexact(t *testing.T) {
	type cfg struct {
		Left  string `koanf:"left"`
		Right string `koanf:"right"`
	}
	swap := func(from, to reflect.Type, v any) (any, error) {
		typeFor := reflect.TypeFor[cfg]()
		if to == typeFor {
			m := v.(map[string]any)
			swap := map[string]any{"left": m["right"], "right": m["left"]}
			return swap, nil
		}
		return v, nil
	}
	snap, err := LoadSnapshot[cfg](t.Context(),
		WithDefaults(map[string]any{"left": "default-left"}),
		WithBaseProvider(confmap.Provider(map[string]any{"right": "provider-right"}, ""), nil),
		WithDecodeHook(swap), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, "provider-right", snap.Config.Left)
	assert.False(t, snap.Provenance["left"].Exact)
	assert.False(t, snap.Provenance["right"].Exact)

	// A hook that converts values, and passes maps on as they came, keeps
	// every origin exact.
	passOn := func(from, to reflect.Type, v any) (any, error) { return v, nil }
	snap, err = LoadSnapshot[cfg](t.Context(), WithDefaults(map[string]any{"left": "l"}), WithDecodeHook(passOn), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, origin(SourceDefaults, ""), snap.Provenance["left"])
}

// What a key held when decoded is its input: a hook that sets a key no
// source set leaves it the zero value's, transformed.
func TestProvenance_HookSetKeysKeepTheirInput(t *testing.T) {
	type cfg struct {
		Region string            `koanf:"region"`
		Labels map[string]string `koanf:"labels"`
	}
	snap, err := LoadSnapshot[cfg](t.Context(),
		WithDefaults(map[string]any{"labels.left": "from-default"}),
		WithBaseProvider(confmap.Provider(map[string]any{"labels": map[string]any{"right": "from-provider"}}, ""), nil),
		WithPostLoad(func(_ context.Context, c *cfg) error {
			c.Region = "hook"
			c.Labels["left"], c.Labels["right"] = c.Labels["right"], c.Labels["left"]
			c.Labels["added"] = "hook"
			return nil
		}), WithSkipValidation())
	require.NoError(t, err)
	hook := []Source{{Kind: SourcePostLoad, Name: "0"}}
	assert.Equal(t, Origin{Input: Source{Kind: SourceZero}, Transforms: hook, Exact: true}, snap.Provenance["region"])
	assert.Equal(t, Origin{Input: Source{Kind: SourceDefaults}, Transforms: hook, Exact: true}, snap.Provenance[`labels["left"]`])
	assert.Equal(t, Origin{Input: Source{Kind: SourceZero}, Transforms: hook, Exact: true}, snap.Provenance[`labels["added"]`])
}

// Annotations name keys by the selectors the config's shape takes, and two
// spellings of one key cannot name two sources.
func TestProvenance_AnnotationsAreChecked(t *testing.T) {
	type cfg struct {
		Labels map[string]string `koanf:"labels"`
		Extra  any               `koanf:"extra"`
	}
	load := func(data map[string]any, annotations map[string]Source) error {
		_, err := LoadSnapshot[cfg](t.Context(), WithBaseProvider(&originProvider{data: data, annotations: annotations}, nil), WithSkipValidation())
		return err
	}
	labels := map[string]any{"labels": map[string]any{"team": "core"}}
	require.ErrorIs(t, load(labels, map[string]Source{"labels.team": {Kind: SourceFlag, Name: "--a"}}), ErrSource, "a map entry takes a quoted key")
	require.NoError(t, load(labels, map[string]Source{`labels["team"]`: {Kind: SourceFlag, Name: "--a"}}))

	extra := map[string]any{"extra": map[string]any{"a": 1}}
	err := load(extra, map[string]Source{"extra.a": {Kind: SourceFlag, Name: "--a"}, `extra["a"]`: {Kind: SourceFlag, Name: "--b"}})
	require.ErrorIs(t, err, ErrSource)
	assert.Contains(t, err.Error(), "different sources")
	require.NoError(t, load(extra, map[string]Source{"extra.a": {Kind: SourceFlag, Name: "--a"}, `extra["a"]`: {Kind: SourceFlag, Name: "--a"}}))
}

func TestPrintExplain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "region: eu\ndb:\n  password: SECRET_VALUE\n")
	snap, err := LoadSnapshot[provCfg](t.Context(), WithFile(file),
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_REPLICAS=3"}
			return values
		}), WithSkipValidation())
	require.NoError(t, err)

	var out bytes.Buffer
	require.NoError(t, PrintExplain(snap, WithWriter(&out)))
	text := out.String()
	assert.Contains(t, text, "region")
	assert.Contains(t, text, "file "+file)
	assert.Contains(t, text, "environment APP_REPLICAS")
	assert.Contains(t, text, "db.password")
	assert.Contains(t, text, "[REDACTED]")
	assert.NotContains(t, text, "SECRET_VALUE")

	out.Reset()
	require.NoError(t, PrintExplain(snap, WithWriter(&out), WithFormat(FormatJSON), WithSortByName()))
	var rows []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
		Input Source `json:"input"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &rows))
	require.NotEmpty(t, rows)
	assert.Equal(t, "db.host", rows[0].Key, "sorted by name")
	assert.NotContains(t, out.String(), "SECRET_VALUE")

	require.Error(t, PrintExplain(snap, WithFormat(FormatYAML)))
	require.Error(t, PrintExplain(Snapshot[provCfg]{Config: snap.Config}), "no provenance")
	require.Error(t, PrintExplain(snap, WithWriter(failingWriter{})))
}

func writeBenchFile(b *testing.B, path, data string) {
	b.Helper()
	err := os.WriteFile(path, []byte(data), 0o644)
	if err != nil {
		b.Fatal(err)
	}
}
