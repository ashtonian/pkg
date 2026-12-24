package reload

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

// jsonLog captures a logger's records as decoded JSON objects.
type jsonLog struct{ buf bytes.Buffer }

func (l *jsonLog) logger() *slog.Logger {
	logger := slog.New(slog.NewJSONHandler(&l.buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger
}

func (l *jsonLog) records(t *testing.T, level string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(l.buf.String()) {
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		if rec["level"] == level {
			out = append(out, rec)
		}
	}
	return out
}

func fileInput(path string) config.Source {
	in := config.Source{Kind: config.SourceFile, Name: path}
	return in
}

func envSource(name, prefix string) config.Source {
	source := config.Source{Kind: config.SourceEnv, Name: name, Prefix: prefix}
	return source
}

func changedKeys(changes []config.Change) []string {
	keys := make([]string, len(changes))
	for i, ch := range changes {
		keys[i] = ch.Key
	}
	return keys
}

var withAndWithoutProvenance = []struct { //nolint:gochecknoglobals // immutable
	name string
	opts []config.Option
}{
	{"without provenance", nil},
	{"with provenance", []config.Option{config.WithProvenance()}},
}

// The issue's repro: a deployment moved log_level into a file but left
// APP_LOG_LEVEL behind, so editing the file changes nothing. The reload
// reports it, the Warn log names both sources and no value, and an
// unshadowed edit stays a change.
func TestShadow_ReloadReportsAChangeAHigherSourceKeeps(t *testing.T) {
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			configtest.WriteFile(t, file, "log_level: info\nworkers: 4\n")
			env := configtest.NewEnvironment("APP_LOG_LEVEL=info")
			var logs jsonLog
			opts := append([]config.Option{config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env.Environ)}, tt.opts...)
			loader := config.NewLoader[configtest.ShadowConfig](opts...)
			r, err := New(t.Context(), loader, logs.logger())
			require.NoError(t, err)
			want := []config.Shadow{{Key: "log_level", Source: fileInput(file), By: envSource("APP_LOG_LEVEL", "APP")}}
			assert.Equal(t, want, r.Snapshot().Shadowed, "the initial load records what is shadowed")

			configtest.WriteFile(t, file, "log_level: FAKE_FILE_LEVEL\nworkers: 8\n")
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			assert.Equal(t, uint64(2), res.Snapshot.Generation)
			assert.Equal(t, []string{"workers"}, changedKeys(res.Changes))
			assert.Equal(t, want, res.Shadowed)
			assert.Equal(t, want, res.Snapshot.Shadowed)
			assert.Equal(t, "info", r.Config().LogLevel)

			warns := logs.records(t, "WARN")
			require.Len(t, warns, 1)
			assert.Equal(t, "log_level", warns[0]["key"])
			assert.Equal(t, "file "+file, warns[0]["source"])
			assert.Equal(t, "environment APP_LOG_LEVEL", warns[0]["by"])
			assert.Equal(t, TriggerManual, warns[0]["trigger"])
			assert.NotContains(t, logs.buf.String(), "FAKE_FILE_LEVEL", "no log line quotes a value")

			res, err = r.Reload(t.Context())
			require.NoError(t, err)
			assert.Empty(t, res.Shadowed, "an input reported once is not reported again until it changes")
			assert.Equal(t, want, res.Snapshot.Shadowed, "the snapshot still lists it")
		})
	}
}

// A typed flag outranks a file's key for the life of the process: the
// flag's annotation names it, with and without provenance.
func TestShadow_FlagOutranksAFileKey(t *testing.T) {
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "config.yaml")
			configtest.WriteFile(t, file, "log_level: info\n")
			flags := &originProvider{
				data:        map[string]any{"log_level": "warn"},
				annotations: map[string]config.Source{"log_level": {Kind: config.SourceFlag, Name: "--log-level"}},
			}
			opts := append([]config.Option{config.WithFile(file), config.WithOverrideProvider(flags, nil)}, tt.opts...)
			loader := config.NewLoader[configtest.ShadowConfig](opts...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)

			configtest.WriteFile(t, file, "log_level: debug\n")
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			assert.Empty(t, res.Changes)
			assert.Equal(t, []config.Shadow{{Key: "log_level", Source: fileInput(file), By: config.Source{Kind: config.SourceFlag, Name: "--log-level"}}}, res.Shadowed)
		})
	}
}

// Of two files, the later wins: an edit to the earlier one's shared key is
// reported naming both.
func TestShadow_EarlierFileEditKeptByALaterFile(t *testing.T) {
	dir := t.TempDir()
	base, over := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "over.yaml")
	configtest.WriteFile(t, base, "workers: 4\n")
	configtest.WriteFile(t, over, "workers: 5\n")
	loader := config.NewLoader[configtest.ShadowConfig](config.WithFiles(base, over))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)

	configtest.WriteFile(t, base, "workers: 40\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Changes)
	assert.Equal(t, []config.Shadow{{Key: "workers", Source: fileInput(base), By: fileInput(over)}}, res.Shadowed)
}

// A file that appears after the first load shifts every later source's
// merge position; sources are told apart by name, so the unchanged ones
// report nothing and the new one reports what a variable outranks.
func TestShadow_SourceNewToAReload(t *testing.T) {
	dir := t.TempDir()
	optional, main := filepath.Join(dir, "optional.yaml"), filepath.Join(dir, "main.yaml")
	configtest.WriteFile(t, main, "log_level: warn\n")
	env := configtest.NewEnvironment("APP_WORKERS=2", "APP_LOG_LEVEL=error")
	loader := config.NewLoader[configtest.ShadowConfig](config.WithFiles(optional, main), config.WithEnvPrefix("APP"), config.WithEnviron(env.Environ))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)

	configtest.WriteFile(t, optional, "workers: 9\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []config.Shadow{{Key: "workers", Source: fileInput(optional), By: envSource("APP_WORKERS", "APP")}}, res.Shadowed)
	assert.Len(t, res.Snapshot.Shadowed, 2, "main's log_level is still shadowed, but did not change")
}

// A key removed from a lower source while a higher one holds it is
// reported; so is a lower source's edit in a reload that also changes the
// higher source, whose change is in Changes.
func TestShadow_RemovedKeysAndChangesAboveThem(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\nworkers: 4\n")
	env := configtest.NewEnvironment("APP_LOG_LEVEL=info")
	loader := config.NewLoader[configtest.ShadowConfig](config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env.Environ))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	want := []config.Shadow{{Key: "log_level", Source: fileInput(file), By: envSource("APP_LOG_LEVEL", "APP")}}

	configtest.WriteFile(t, file, "workers: 4\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Changes)
	assert.Equal(t, want, res.Shadowed, "the removal does not take effect")
	assert.Empty(t, res.Snapshot.Shadowed, "nothing the file sets is shadowed now")

	configtest.WriteFile(t, file, "log_level: debug\nworkers: 4\n")
	env.Set("APP_LOG_LEVEL=warn")
	res, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"log_level"}, changedKeys(res.Changes), "the variable's change takes effect")
	assert.Equal(t, want, res.Shadowed, "the file's does not")
}

// A list or a typed map is merged whole, so one a higher source sets
// shadows every input a lower source set beneath its key — with or without
// provenance, which alone records the value's elements.
func TestShadow_ListAndTypedMapReplaceWhole(t *testing.T) {
	type cfg struct {
		Limits map[string]int `config:"limits"`
		Extra  any            `config:"extra"`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "limits:\n  a: 1\n  b: 2\nextra:\n  x: 1\n  y: 2\n")
	over := &originProvider{data: map[string]any{"limits": map[string]int{"a": 5}, "extra": []any{1, 2}}}
	opts := []config.Option{config.WithFile(file), config.WithOverrideProvider(over, nil)}
	provider := config.Source{Kind: config.SourceOverride, Name: "0"}
	want := []config.Shadow{
		{Key: "extra", Source: fileInput(file), By: provider},
		{Key: `limits["a"]`, Source: fileInput(file), By: provider},
		{Key: `limits["b"]`, Source: fileInput(file), By: provider},
	}

	snap, err := config.LoadSnapshot[cfg](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, want, snap.Shadowed, "with provenance")
	assert.Equal(t, map[string]int{"a": 5}, snap.Config.Limits)
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			loader := config.NewLoader[cfg](slices.Concat(opts, tt.opts)...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)
			assert.Equal(t, want, r.Snapshot().Shadowed)
			configtest.WriteFile(t, file, "limits:\n  a: 10\n  b: 20\nextra:\n  x: 10\n  y: 2\n")
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			assert.Empty(t, res.Changes)
			assert.Equal(t, want, res.Shadowed)
			configtest.WriteFile(t, file, "limits:\n  a: 1\n  b: 2\nextra:\n  x: 1\n  y: 2\n")
		})
	}
}

// Defaults beneath the sources change no answer, with or without
// provenance, which alone records them: a section tag defaults fill that a
// file and a variable set keys of, and a default map a file replaced with a
// value that a higher source made a map again.
func TestShadow_DefaultsBeneathDoNotChangeTheAnswer(t *testing.T) {
	type cfg struct {
		DB struct {
			Host string `config:"host" default:"localhost"`
			Port int    `config:"port" default:"5432"`
			Name string `config:"name" default:"app"`
		} `config:"db"`
		Extra any `config:"extra"`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "db:\n  host: file-host\n  port: 1\nextra: text\n")
	over := &originProvider{data: map[string]any{"extra": map[string]any{"b": 2}}}
	opts := []config.Option{
		config.WithDefaults(map[string]any{"extra": map[string]any{"a": 1}}),
		config.WithFile(file),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			values := []string{"APP_DB_HOST=env-host"}
			return values
		}),
		config.WithOverrideProvider(over, nil),
	}
	want := []config.Shadow{
		{Key: "db.host", Source: fileInput(file), By: envSource("APP_DB_HOST", "APP")},
		{Key: "extra", Source: fileInput(file), By: config.Source{Kind: config.SourceOverride, Name: "0"}},
	}

	snap, err := config.LoadSnapshot[cfg](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, want, snap.Shadowed, "with provenance")
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			loader := config.NewLoader[cfg](slices.Concat(opts, tt.opts)...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)
			assert.Equal(t, want, r.Snapshot().Shadowed)
			configtest.WriteFile(t, file, "db:\n  host: file-host-2\n  port: 1\nextra: other\n")
			res, err := r.Reload(t.Context())
			require.NoError(t, err)
			assert.Equal(t, want, res.Shadowed)
			configtest.WriteFile(t, file, "db:\n  host: file-host\n  port: 1\nextra: text\n")
		})
	}
}

// Designed overrides are never reported: defaults beneath any source, the
// layering inside the environment — narrower prefixes over broader ones —
// and input no field reads, which unknown-key handling owns.
func TestShadow_DesignedOverridesAreNotReported(t *testing.T) {
	dir := t.TempDir()
	base, over := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "over.yaml")
	configtest.WriteFile(t, base, "log_level: warn\nlegacy: 1\n")
	configtest.WriteFile(t, over, "legacy: 2\n")
	env := configtest.NewEnvironment("APP_WORKER_WORKERS=2", "APP_WORKERS=3")
	loader := config.NewLoader[configtest.ShadowConfig](
		config.WithDefaults(map[string]any{"log_level": "debug", "workers": 1}),
		config.WithFiles(base, over),
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(env.Environ),
		config.WithAllowUnknownKeys(),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	assert.Empty(t, r.Snapshot().Shadowed)
	assert.Equal(t, 2, r.Config().Workers)

	env.Set("APP_WORKER_WORKERS=2", "APP_WORKERS=30")
	configtest.WriteFile(t, base, "log_level: warn\nlegacy: 10\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Empty(t, res.Changes)
	assert.Empty(t, res.Shadowed)
}

// Sensitive keys are reported by key and source, never value; inside a
// sensitive map, the entry and the variable naming it are withheld.
func TestShadow_SensitiveKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "password: FAKE_FILE_SECRET\ntokens:\n  fake_entry: FAKE_FILE_TOKEN\n")
	env := configtest.NewEnvironment("APP_PASSWORD=FAKE_ENV_SECRET", "APP_TOKENS_FAKE_ENTRY=FAKE_ENV_TOKEN")
	want := []config.Shadow{
		{Key: "password", Source: fileInput(file), By: envSource("APP_PASSWORD", "APP")},
		{Key: "tokens", Source: fileInput(file), By: config.Source{Kind: config.SourceEnv, Prefix: "APP"}},
	}
	opts := []config.Option{config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env.Environ)}

	snap, err := config.LoadSnapshot[configtest.ShadowConfig](t.Context(), opts...)
	require.NoError(t, err)
	assert.Equal(t, want, snap.Shadowed)

	var logs jsonLog
	loader := config.NewLoader[configtest.ShadowConfig](opts...)
	r, err := New(t.Context(), loader, logs.logger())
	require.NoError(t, err)
	configtest.WriteFile(t, file, "password: FAKE_FILE_SECRET_2\ntokens:\n  fake_entry: FAKE_FILE_TOKEN_2\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, res.Shadowed)
	encoded, err := json.Marshal(res)
	require.NoError(t, err)
	for _, text := range []string{string(encoded), logs.buf.String()} {
		for _, secret := range []string{"FAKE_FILE_SECRET", "FAKE_ENV_SECRET", "FAKE_FILE_TOKEN", "FAKE_ENV_TOKEN", "fake_entry", "FAKE_ENTRY"} {
			assert.NotContains(t, text, secret)
		}
	}
}

// A WithShadowedInputs handler sees the shadowed inputs at every load and
// reload: nil accepts them, an error fails the load with ErrValidation.
func TestWithShadowedInputs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "workers: 4\n")
	env := func() []string {
		env := []string{"APP_WORKERS=8"}
		return env
	}
	want := []config.Shadow{{Key: "workers", Source: fileInput(file), By: envSource("APP_WORKERS", "APP")}}

	var seen []*config.ShadowedInputsError
	accept := func(_ context.Context, shadowed *config.ShadowedInputsError) error {
		seen = append(seen, shadowed)
		return nil
	}
	cfg, err := config.Load[configtest.ShadowConfig](t.Context(), config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env), config.WithShadowedInputs(accept))
	require.NoError(t, err)
	assert.Equal(t, 8, cfg.Workers)
	require.Len(t, seen, 1)
	assert.Equal(t, want, seen[0].Inputs)

	_, err = config.Load[configtest.ShadowConfig](t.Context(), config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env),
		config.WithShadowedInputs(func(_ context.Context, shadowed *config.ShadowedInputsError) error { return shadowed }))
	require.ErrorIs(t, err, config.ErrValidation)
	var shadowed *config.ShadowedInputsError
	require.ErrorAs(t, err, &shadowed)
	assert.Equal(t, want, shadowed.Inputs)
	assert.Contains(t, err.Error(), "workers (file "+file+", kept by environment APP_WORKERS)")

	seen = nil
	_, err = config.Load[configtest.ShadowConfig](t.Context(), config.WithFile(file), config.WithShadowedInputs(accept))
	require.NoError(t, err)
	assert.Empty(t, seen, "not called when nothing is shadowed")

	seen = nil
	loader := config.NewLoader[configtest.ShadowConfig](config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env), config.WithShadowedInputs(accept))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Len(t, seen, 2, "called at the initial load and at the reload")
}

// A handler that refuses keeps the previous config live.
func TestWithShadowedInputs_RefusedReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\n")
	env := &configtest.Environment{}
	loader := config.NewLoader[configtest.ShadowConfig](
		config.WithFile(file),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(env.Environ),
		config.WithShadowedInputs(func(_ context.Context, shadowed *config.ShadowedInputsError) error { return shadowed }),
	)
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)

	env.Set("APP_LOG_LEVEL=debug")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Equal(t, "info", r.Config().LogLevel)
	assert.Empty(t, r.Snapshot().Shadowed)
}

// A caller's own loader gives the reloader no view of its sources.
func TestShadow_NewReloaderFuncReportsNothing(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\n")
	env := []string{"APP_LOG_LEVEL=info"}
	r, err := NewFunc(t.Context(), func(ctx context.Context) (*configtest.ShadowConfig, error) {
		cfg, err := config.Load[configtest.ShadowConfig](ctx, config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return env }))
		return cfg, err
	}, configtest.DiscardLogger())
	require.NoError(t, err)
	configtest.WriteFile(t, file, "log_level: debug\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Nil(t, res.Shadowed)
	assert.Nil(t, res.Snapshot.Shadowed)
}

// A failed reload keeps the published snapshot's list and the inputs it is
// measured from, so the change is reported once the reload succeeds.
func TestShadow_FailedReloadKeepsTheComparison(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "log_level: info\n")
	env := func() []string {
		env := []string{"APP_LOG_LEVEL=info"}
		return env
	}
	loader := config.NewLoader[configtest.ShadowConfig](config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(env))
	r, err := New(t.Context(), loader, configtest.DiscardLogger())
	require.NoError(t, err)
	before := r.Snapshot().Shadowed
	require.Len(t, before, 1)

	configtest.WriteFile(t, file, "log_level: debug\nworkers: many\n")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, ErrFailed)
	assert.Equal(t, before, r.Snapshot().Shadowed)

	configtest.WriteFile(t, file, "log_level: debug\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before, res.Shadowed)
}

// A typed map removes every key beneath it that it lacks, so the input it
// removed is shadowed by its source, however many keys a higher source
// merged into it since: an entry the higher source set again, and one it
// did not.
func TestShadow_TypedMapRemovesWhatItLacks(t *testing.T) {
	type cfg struct {
		Addresses map[string]configtest.EditServer `config:"addresses"`
	}
	low := configtest.MapSource{"addresses": map[string]any{"third": map[string]any{"port": 5}, "fourth": map[string]any{"port": 4}}}
	mid := configtest.MapSource{"addresses": map[string]configtest.EditServer{"first": {Host: "a", Port: 1}}}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "addresses: {third: {host: x}}\n")
	opts := []config.Option{config.WithBaseProvider(low, nil), config.WithBaseProvider(mid, nil), config.WithFile(file)}
	lowSrc, midSrc := config.Source{Kind: config.SourceBase, Name: "0"}, config.Source{Kind: config.SourceBase, Name: "1"}
	want := []config.Shadow{
		{Key: `addresses["fourth"].port`, Source: lowSrc, By: midSrc},
		{Key: `addresses["third"].port`, Source: lowSrc, By: midSrc},
	}
	for _, tt := range withAndWithoutProvenance {
		t.Run(tt.name, func(t *testing.T) {
			loader := config.NewLoader[cfg](slices.Concat(opts, tt.opts)...)
			r, err := New(t.Context(), loader, configtest.DiscardLogger())
			require.NoError(t, err)
			assert.Equal(t, map[string]configtest.EditServer{"first": {Host: "a", Port: 1}, "third": {Host: "x"}}, r.Snapshot().Config.Addresses)
			assert.Equal(t, want, r.Snapshot().Shadowed)
		})
	}
}

// An input an entry sets in a list element is shadowed by a higher source
// setting the same key of that element, and only by it: a higher entry
// setting another key of the element shadows nothing.
func TestShadow_ListElementEntryUnderAHigherEntry(t *testing.T) {
	type cfg struct {
		Pool []configtest.EditServer `config:"pool"`
	}
	read := func(stored map[string]any) func(context.Context) (map[string]any, error) {
		fn := func(context.Context) (map[string]any, error) { return stored, nil }
		return fn
	}
	base := config.Source{Kind: config.SourceBase, Name: "0"}
	for _, tc := range []struct {
		name string
		high map[string]any
		want []config.Shadow
	}{
		{"the same key", map[string]any{"pool[0].port": 8}, []config.Shadow{{Key: "pool[0].port", Source: base, By: config.Source{Kind: config.SourceOverride, Name: "0"}}}},
		{"another key", map[string]any{"pool[0].host": "y"}, nil},
	} {
		for _, tt := range withAndWithoutProvenance {
			t.Run(tc.name+" "+tt.name, func(t *testing.T) {
				opts := []config.Option{
					config.WithDefaults(map[string]any{"pool": []configtest.EditServer{{Host: "a", Port: 1}}}),
					config.WithBaseEntries(read(map[string]any{"pool[0].port": 7})),
					config.WithOverrideEntries(read(tc.high)),
				}
				loader := config.NewLoader[cfg](slices.Concat(opts, tt.opts)...)
				r, err := New(t.Context(), loader, configtest.DiscardLogger())
				require.NoError(t, err)
				assert.Equal(t, tc.want, r.Snapshot().Shadowed)
			})
		}
	}
}
