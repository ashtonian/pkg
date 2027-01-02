package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/validate"
	"github.com/go-playground/validator/v10"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An optional file may be absent; it may not be broken. Before the fix every
// load error on an optional file was swallowed, so a syntax error booted (or
// reloaded) on defaults and reported success.
func TestGetConfig_MalformedOptionalFileFails(t *testing.T) {
	path := configtest.WriteYAML(t, "port: [unterminated\n")

	_, err := Load[configtest.PortConfig](t.Context(), WithFile(path), WithSkipValidation())
	if !errors.Is(err, ErrFileParse) {
		t.Fatalf("err = %v, want ErrFileParse", err)
	}
	if errors.Is(err, ErrFileRead) {
		t.Error("a YAML syntax error must not read as ErrFileRead")
	}
	unexpected := !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "line")
	if unexpected {
		t.Errorf("err = %q, want the path and the parser's line position", err)
	}
}

func TestGetConfig_UnreadableOptionalFileFails(t *testing.T) {
	dir := t.TempDir() // a directory exists but cannot be read as a file

	_, err := Load[configtest.PortConfig](t.Context(), WithFile(dir), WithSkipValidation())
	if !errors.Is(err, ErrFileRead) {
		t.Fatalf("err = %v, want ErrFileRead", err)
	}
	_, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		t.Errorf("err = %v, want an *fs.PathError in the chain", err)
	}
}

type secretValidatedCfg struct {
	Password string `config:"password" sensitive:"true" validate:"min=20"`
}

// A validation failure logs no field values: they can be credentials.
func TestGetConfig_ValidationFailureDoesNotLogValues(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_, err := Load[secretValidatedCfg](t.Context(),
		WithLogger(logger),
		WithDefaults(map[string]any{"password": "SECRET_LOG"}),
	)
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	logsString := logs.String()
	if strings.Contains(logsString, "SECRET_LOG") {
		t.Errorf("the failing value reached the log:\n%s", logs.String())
	}
	msg := err.Error()
	if strings.Contains(msg, "SECRET_LOG") {
		t.Errorf("the failing value reached the error: %v", err)
	}
}

func TestGetConfig_UsesInjectedLogger(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_, err := Load[configtest.PortConfig](t.Context(), WithLogger(logger))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	logsString := logs.String()
	if !strings.Contains(logsString, "config sources loaded") {
		t.Errorf("loader diagnostics did not reach the injected logger:\n%s", logs.String())
	}
}

func TestWithDefaults_Merges(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
		Port int    `config:"port"`
	}
	first := map[string]any{"host": "a", "port": 1}
	got, err := Load[cfg](t.Context(),
		WithDefaults(first),
		WithDefaults(map[string]any{"port": 2}),
		WithSkipValidation(),
	)
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	if got.Host != "a" || got.Port != 2 {
		t.Errorf("got %+v, want host from the first call and port from the second", *got)
	}
	if first["port"] != 1 {
		t.Error("WithDefaults modified the caller's map")
	}
}

type ctxRecordingValidator struct{ got context.Context }

func (v *ctxRecordingValidator) Struct(any) error {
	err := errors.New("Struct called instead of StructCtx")
	return err
}
func (v *ctxRecordingValidator) StructCtx(ctx context.Context, _ any) error {
	v.got = ctx
	return nil
}

type ctxKey struct{}

func TestGetConfig_PassesCtxToContextAwareValidator(t *testing.T) {
	v := &ctxRecordingValidator{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "load")
	_, err := Load[configtest.PortConfig](ctx, WithValidator(v))
	if err != nil {
		t.Fatalf("GetConfig: %v", err)
	}
	unexpected := v.got == nil || v.got.Value(ctxKey{}) != "load"
	if unexpected {
		t.Error("StructCtx did not receive the load's ctx")
	}
}

// A value of the wrong type is a validation error, not an uncategorized one.
func TestGetConfig_UndecodableValueIsAValidationError(t *testing.T) {
	path := configtest.WriteYAML(t, "port: not-a-number\n")
	_, err := Load[configtest.PortConfig](t.Context(), WithRequiredFile(path), WithSkipValidation())
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "port") {
		t.Errorf("err = %q, want the key named", err)
	}
}

type namedCfg struct {
	DB struct {
		MaxConns int `config:"max_conns" validate:"min=1"`
	} `config:"db"`
	Region string `validate:"required"`
}

// The default validator names a failing field by the key the operator wrote.
func TestGetConfig_ValidationNamesFieldsByKey(t *testing.T) {
	path := configtest.WriteYAML(t, "db:\n  max_conns: 0\n")
	_, err := Load[namedCfg](t.Context(), WithRequiredFile(path))
	if !errors.Is(err, ErrValidation) {
		t.Fatalf("err = %v, want ErrValidation", err)
	}
	for _, want := range []string{"db.max_conns(min=1)", "region(required)"} {
		msg := err.Error()
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
}

func TestFieldName(t *testing.T) {
	type s struct {
		Tagged   int `config:"max_conns"`
		Options  int `config:"opts,omitempty"`
		Untagged int
		Skipped  int `config:"-"`
	}
	typ := reflect.TypeFor[s]()
	for field, want := range map[string]string{
		"Tagged":   "max_conns",
		"Options":  "opts",
		"Untagged": "untagged",
		"Skipped":  "Skipped",
	} {
		f, _ := typ.FieldByName(field)
		got := FieldName(f)
		if got != want {
			t.Errorf("FieldName(%s) = %q, want %q", field, got, want)
		}
	}
}

var errPolicy = errors.New("policy violation")

// wrappingValidator returns go-playground's field errors inside a wrapper that
// adds its own sentinel, as a policy layer over the validator would.
type wrappingValidator struct{ inner *validator.Validate }

func (w wrappingValidator) Struct(v any) error {
	err := w.inner.Struct(v)
	if err != nil {
		err = fmt.Errorf("%w: %w", errPolicy, err)
		return err
	}
	return nil
}

// A custom validator's whole error stays in the chain: its own sentinel as
// well as the field errors inside it.
func TestValidation_KeepsTheValidatorsWholeError(t *testing.T) {
	type cfg struct {
		Port int `config:"port" validate:"min=1"`
	}
	v := validator.New()
	v.RegisterTagNameFunc(FieldName)
	_, err := Load[cfg](t.Context(), WithValidator(wrappingValidator{v}))
	var fields validator.ValidationErrors
	if !errors.Is(err, ErrValidation) || !errors.Is(err, errPolicy) || !errors.As(err, &fields) {
		t.Fatalf("err = %v: want ErrValidation, the validator's sentinel and its field errors", err)
	}
}

// A squashed struct contributes no key segment, so a validation message
// names the field by the key an operator writes.
func TestValidation_NamesSquashedFieldsByKey(t *testing.T) {
	type shared struct {
		Port int `config:"port" validate:"min=1"`
	}
	type cfg struct {
		Shared shared `config:",squash"`
		DB     struct {
			Pools []struct {
				Max int `config:"max" validate:"min=1"`
			} `config:"pools" validate:"dive"`
		} `config:"db"`
	}
	_, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"db.pools": []map[string]any{{"max": 0}}}))
	if err == nil {
		t.Fatal("want a validation error")
	}
	for _, want := range []string{"port(min=1)", "db.pools[0].max(min=1)"} {
		msg := err.Error()
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	msg := err.Error()
	if strings.Contains(msg, "shared.port") {
		t.Errorf("error %q invents a key for the squashed struct", err)
	}
}

type failingProvider struct{ err error }

func (p failingProvider) ReadBytes() ([]byte, error)    { return nil, p.err }
func (p failingProvider) Read() (map[string]any, error) { return nil, p.err }

// A failing source carries its category and its cause like every other stage.
func TestSourceFailureIsCategorized(t *testing.T) {
	cause := errors.New("store unavailable")
	_, err := Load[struct{}](t.Context(), WithOverrideProvider(failingProvider{cause}, nil))
	if !errors.Is(err, ErrSource) || !errors.Is(err, cause) {
		t.Fatalf("err = %v: want ErrSource with its cause", err)
	}
}

// stageCounts counts the calls a load makes into the caller's code.
type stageCounts struct {
	base, environ, override, decodeHook, secrets, postLoad, validator int
}

type cancelCfg struct {
	Port int `config:"port"`
}

// cancelDefaultedCfg records in the config it loads that its Defaulter ran.
type cancelDefaultedCfg struct {
	Port      int  `config:"port"`
	Defaulted bool `config:"defaulted"`
}

func (c *cancelDefaultedCfg) SetDefaults() { c.Defaulted = true }

// cancelUncalledDefaulterCfg has a Defaulter a load must not call.
type cancelUncalledDefaulterCfg struct {
	Port int `config:"port"`
}

func (c *cancelUncalledDefaulterCfg) SetDefaults() { panic("SetDefaults ran on an ended context") }

type countingValidator struct{ calls *int }

func (v countingValidator) Struct(any) error { *v.calls++; return nil }

// stagedOptions builds a load that touches every caller-supplied stage,
// counting each call, and runs midway when the base provider reads.
func stagedOptions[T any](t *testing.T, n *stageCounts, midway func()) []Option {
	t.Helper()
	provider := func(count *int, data map[string]any, then func()) ContextProvider {
		p, err := NewMapProvider(func(context.Context) (map[string]any, error) {
			*count++
			if then != nil {
				then()
			}
			return data, nil
		}, "")
		require.NoError(t, err)
		return p
	}
	opts := []Option{
		WithBaseProvider(provider(&n.base, map[string]any{"port": 1}, midway), nil),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			n.environ++
			environ := []string{"APP_PORT=2"}
			return environ
		}),
		WithOverrideProvider(provider(&n.override, map[string]any{"port": 3}, nil), nil),
		WithDecodeHook(func(from, to reflect.Type, data any) (any, error) { n.decodeHook++; return data, nil }),
		WithSecretPopulator(func(context.Context, any) error { n.secrets++; return nil }),
		WithPostLoad(func(context.Context, *T) error { n.postLoad++; return nil }),
		WithValidator(countingValidator{&n.validator}),
	}
	return opts
}

var errShutdown = errors.New("shutting down")

// A load whose context has ended runs nothing of the caller's and reports
// the cancellation with its cause; one that ends while a source is read
// runs no later stage. A live context runs every stage.
func TestLoad_EndedContextRunsNoFurtherStage(t *testing.T) {
	ended, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)

	var n stageCounts
	var err error
	require.NotPanics(t, func() {
		_, err = Load[cancelUncalledDefaulterCfg](ended, stagedOptions[cancelUncalledDefaulterCfg](t, &n, nil)...)
	}, "the Defaulter is not called")
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)

	_, err = Decode[cancelCfg](ended, map[string]any{"port": 1}, stagedOptions[cancelCfg](t, &n, nil)...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)
	_, err = LoadSnapshot[cancelCfg](ended, stagedOptions[cancelCfg](t, &n, nil)...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{}, n)

	midway, cancel := context.WithCancelCause(context.Background())
	_, err = Load[cancelCfg](midway, stagedOptions[cancelCfg](t, &n, func() { cancel(errShutdown) })...)
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, stageCounts{base: 1}, n, "the provider already running finishes; nothing after it starts")

	n = stageCounts{}
	got, err := Load[cancelDefaultedCfg](t.Context(), stagedOptions[cancelDefaultedCfg](t, &n, nil)...)
	require.NoError(t, err)
	assert.Equal(t, 3, got.Port)
	assert.True(t, got.Defaulted, "the Defaulter ran")
	assert.Equal(t, 1, n.base)
	assert.Equal(t, 1, n.environ)
	assert.Equal(t, 1, n.override)
	assert.Positive(t, n.decodeHook)
	assert.Equal(t, 1, n.secrets)
	assert.Equal(t, 1, n.postLoad)
	assert.Equal(t, 1, n.validator)
}

// cancellingParser parses every file to port 1, counting the files, and
// ends the load's context on the first.
type cancellingParser struct {
	calls  *int
	cancel func()
}

func (p cancellingParser) Unmarshal([]byte) (map[string]any, error) {
	*p.calls++
	p.cancel()
	data := map[string]any{"port": 1}
	return data, nil
}

func (p cancellingParser) Marshal(map[string]any) ([]byte, error) { return nil, nil }

// A load whose context ends while one config file parses parses no other:
// a parser is the caller's code.
func TestLoad_EndedContextParsesNoFurtherFile(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for _, name := range []string{"a.cfg", "b.cfg"} {
		f := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(f, []byte("port"), 0o600))
		files = append(files, f)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	calls := 0
	parser := cancellingParser{calls: &calls, cancel: func() { cancel(errShutdown) }}
	_, err := Load[cancelCfg](ctx, WithFileParser(".cfg", parser), WithFiles(files...), WithSkipValidation())
	require.ErrorIs(t, err, errShutdown)
	assert.Equal(t, 1, calls)
}

// A load whose context ends while a decode hook runs calls no variable
// filter, which is the caller's code too.
func TestLoad_EndedContextCallsNoVariableFilter(t *testing.T) {
	filtered := 0
	opts := func(hook func()) []Option {
		options := []Option{
			WithEnvPrefix("APP"),
			WithEnviron(func() []string {
				environ := []string{"APP_PORT=2", "APP_UNCLAIMED=1"}
				return environ
			}),
			WithDecodeHook(func(_, _ reflect.Type, data any) (any, error) { hook(); return data, nil }),
			WithVariableFilter(func(string) bool { filtered++; return true }),
			WithSkipValidation(),
		}
		return options
	}
	got, err := Load[cancelCfg](t.Context(), opts(func() {})...)
	require.NoError(t, err)
	assert.Equal(t, 2, got.Port)
	require.Equal(t, 1, filtered, "a live load asks the filter about the unmatched variable")

	filtered = 0
	ctx, cancel := context.WithCancelCause(context.Background())
	_, err = Load[cancelCfg](ctx, opts(func() { cancel(errShutdown) })...)
	require.ErrorIs(t, err, errShutdown)
	assert.Zero(t, filtered)
}

// cancelJudgedCfg has a rule an entry can break, so WithInvalidEntries
// judges a source's entries, and a key a higher source can shadow.
type cancelJudgedCfg struct {
	Port int    `config:"port" default:"5" validate:"min=1"`
	Name string `config:"name"`
}

// A load whose context ends while a WithInvalidEntries source is read
// returns the context's cause and reports nothing of that source or after
// it: no withheld entries, not even none, and no shadowed or unknown
// input. A live load reports each.
func TestWithInvalidEntries_EndedContextReportsNothing(t *testing.T) {
	type reports struct{ withheld, shadowed, unknown int }
	sources := map[string]func(read func(context.Context) (map[string]any, error), opts ...SourceOption) Option{
		"a provider": func(read func(context.Context) (map[string]any, error), opts ...SourceOption) Option {
			p, err := NewMapProvider(read, "")
			require.NoError(t, err)
			option := WithBaseProvider(p, nil, opts...)
			return option
		},
		"entries": WithBaseEntries,
	}
	for name, source := range sources {
		t.Run(name, func(t *testing.T) {
			load := func(ctx context.Context, data map[string]any, reading func()) (reports, error) {
				var n reports
				above, err := NewMapProvider(func(context.Context) (map[string]any, error) {
					aboveData := map[string]any{"name": "above"}
					return aboveData, nil
				}, "")
				require.NoError(t, err)
				_, err = Load[cancelJudgedCfg](ctx,
					source(func(context.Context) (map[string]any, error) { reading(); return data, nil },
						WithInvalidEntries(func(context.Context, []KeyError) error { n.withheld++; return nil })),
					WithOverrideProvider(above, nil),
					WithShadowedInputs(func(context.Context, *ShadowedInputsError) error { n.shadowed++; return nil }),
					WithUnknownKeys(func(context.Context, *UnknownKeysError) error { n.unknown++; return nil }),
				)
				return n, err
			}
			invalid := map[string]any{"port": 0, "name": "below", "bogus": 1}
			n, err := load(t.Context(), invalid, func() {})
			require.NoError(t, err)
			assert.Equal(t, reports{withheld: 1, shadowed: 1, unknown: 1}, n)

			for _, data := range []map[string]any{{}, invalid} {
				ctx, cancel := context.WithCancelCause(context.Background())
				n, err := load(ctx, data, func() { cancel(errShutdown) })
				require.ErrorIs(t, err, errShutdown, "%v", data)
				assert.Equal(t, reports{}, n, "%v", data)
			}
		})
	}
}

// cancelingValidator ends the load's context as it validates, and passes.
type cancelingValidator struct{ cancel context.CancelCauseFunc }

func (v cancelingValidator) Struct(any) error {
	v.cancel(errShutdown)
	return nil
}

// cancelingLater runs the default validator's rules and ends the load's
// context as it validates for the second time: the judge's test of an entry
// its first judgement blamed.
type cancelingLater struct {
	cancel context.CancelCauseFunc
	calls  *int
}

func (v cancelingLater) Struct(cfg any) error {
	*v.calls++
	if *v.calls == 2 {
		v.cancel(errShutdown)
	}
	err := validate.DefaultValidator().Struct(cfg)
	return err
}

// A load whose context ends inside a stage — the validator as the judge or
// the load runs it, or a report a later source's report would follow —
// fails as abandoned, as at every other stage, the cause still reachable.
func TestLoad_EndedInsideAStageFailsAsAbandoned(t *testing.T) {
	entries := func(data map[string]any, opts ...SourceOption) Option {
		entries := WithBaseEntries(configtest.ReadEntries(data), opts...)
		return entries
	}
	tests := []struct {
		name string
		opts func(cancel context.CancelCauseFunc) []Option
	}{
		{"judging entries", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				entries(map[string]any{"name": "a"}, WithInvalidEntries(func(context.Context, []KeyError) error { return nil })),
				WithValidator(cancelingValidator{cancel}),
			}
			return opts
		}},
		{"testing a blamed entry", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				entries(map[string]any{"port": 0, "name": "a"}, WithInvalidEntries(func(context.Context, []KeyError) error { return nil })),
				WithValidator(cancelingLater{cancel: cancel, calls: new(int)}),
			}
			return opts
		}},
		{"reporting withheld entries", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				entries(map[string]any{"name": "a"}, WithInvalidEntries(func(context.Context, []KeyError) error { cancel(errShutdown); return nil })),
				entries(map[string]any{"port": 2}, WithInvalidEntries(func(context.Context, []KeyError) error { return nil })),
			}
			return opts
		}},
		{"reporting unknown keys", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{
				entries(map[string]any{"bogus": 1}, WithUnknownEntries(func(context.Context, []UnknownKey) error { cancel(errShutdown); return nil })),
				entries(map[string]any{"stale": 1}, WithUnknownEntries(func(context.Context, []UnknownKey) error { return nil })),
			}
			return opts
		}},
		{"validating", func(cancel context.CancelCauseFunc) []Option {
			opts := []Option{WithValidator(cancelingValidator{cancel})}
			return opts
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			_, err := Load[cancelJudgedCfg](ctx, tt.opts(cancel)...)
			require.ErrorIs(t, err, errShutdown)
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, 1, strings.Count(err.Error(), "loading config abandoned"), err.Error())
		})
	}
}

// softDeletedSecret reads a KV v2 response as koanf's vault provider does,
// asserting its data map without a check: a read of a soft-deleted latest
// version answers {"data": null} and panics there.
type softDeletedSecret struct {
	deleted atomic.Bool
}

func (s *softDeletedSecret) response() map[string]any {
	if s.deleted.Load() {
		deleted := map[string]any{"data": nil}
		return deleted
	}
	live := map[string]any{"data": map[string]any{"a": "remote"}}
	return live
}

func (s *softDeletedSecret) Read() (map[string]any, error) {
	data := s.response()["data"].(map[string]any)
	return data, nil
}

func (s *softDeletedSecret) ReadBytes() ([]byte, error) {
	data := s.response()["data"].(map[string]any)
	b, err := json.Marshal(data)
	return b, err
}

func (s *softDeletedSecret) ReadWithOrigins(context.Context) (map[string]any, map[string]Source, error) {
	data := s.response()["data"].(map[string]any)
	return data, nil, nil
}

// quotingParser panics with the bytes it was given, as a parser's message
// may quote the source.
type quotingParser struct{}

func (quotingParser) Unmarshal(b []byte) (map[string]any, error) {
	panic("unexpected token in " + string(b))
}

func (quotingParser) Marshal(map[string]any) ([]byte, error) {
	err := errors.New("quotingParser: Unmarshal only")
	return nil, err
}

// bytesOf is a provider that returns b for a parser.
type bytesOf []byte

func (b bytesOf) ReadBytes() ([]byte, error) { return b, nil }

func (bytesOf) Read() (map[string]any, error) {
	err := errors.New("bytesOf: ReadBytes only")
	return nil, err
}

// panicLog is the "config source panicked" entry logs holds, decoded.
func panicLog(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	for line := range strings.Lines(logs.String()) {
		var entry map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry["msg"] == "config source panicked" {
			return entry
		}
	}
	t.Fatalf("no config source panicked entry in %s", logs.String())
	return nil
}

// A read that panics fails the load with its stage's error and the panic's
// value, and logs where it was raised. A parser's panic is a rejection of
// the bytes, its value kept out of the message as a parser's message is.
func TestLoad_SourcePanicFailsTheLoad(t *testing.T) {
	deleted := &softDeletedSecret{}
	deleted.deleted.Store(true)
	confFile := filepath.Join(t.TempDir(), "app.conf")
	require.NoError(t, os.WriteFile(confFile, []byte("password: hunter2"), 0o600))

	tests := []struct {
		name    string
		load    func(ctx context.Context, opts ...Option) error
		opts    []Option
		want    error
		source  string
		parse   bool   // the panic is a parser's
		stackFn string // a function the logged stack passes through
		value   string // what the panic's value reads as, in no error or entry
	}{
		{
			name:    "base provider Read",
			opts:    []Option{WithBaseProvider(deleted, nil)},
			want:    ErrSource,
			source:  "base provider 0",
			stackFn: "(*softDeletedSecret).Read",
			value:   "interface conversion",
		},
		{
			name:    "override provider ReadBytes",
			opts:    []Option{WithOverrideProvider(deleted, quotingParser{})},
			want:    ErrSource,
			source:  "override provider 0",
			stackFn: "(*softDeletedSecret).ReadBytes",
			value:   "interface conversion",
		},
		{
			name: "origin provider ReadWithOrigins",
			load: func(ctx context.Context, opts ...Option) error {
				_, err := LoadSnapshot[layered](ctx, opts...)
				return err
			},
			opts:    []Option{WithBaseProvider(deleted, nil)},
			want:    ErrSource,
			source:  "base provider 0",
			stackFn: "(*softDeletedSecret).ReadWithOrigins",
			value:   "interface conversion",
		},
		{
			name:    "provider parser",
			opts:    []Option{WithBaseProvider(bytesOf("password: hunter2"), quotingParser{})},
			want:    ErrSource,
			source:  "base provider 0",
			parse:   true,
			stackFn: "quotingParser.Unmarshal",
		},
		{
			name:    "file parser",
			opts:    []Option{WithFile(confFile), WithFileParser(".conf", quotingParser{})},
			want:    ErrFileParse,
			source:  confFile,
			parse:   true,
			stackFn: "quotingParser.Unmarshal",
		},
		{
			name: "entries",
			opts: []Option{WithOverrideEntries(func(context.Context) (map[string]any, error) {
				panic("store answered nothing")
			})},
			want:    ErrSource,
			source:  "override provider 0",
			stackFn: "TestLoad_SourcePanicFailsTheLoad",
			value:   "store answered nothing",
		},
		{
			name: "environ",
			opts: []Option{WithEnvPrefix("APP"), WithEnviron(func() []string {
				panic("no environment")
			})},
			want:    ErrSource,
			source:  "env APP_*",
			stackFn: "TestLoad_SourcePanicFailsTheLoad",
			value:   "no environment",
		},
		{
			name: "secret populator",
			opts: []Option{WithSecretPopulator(func(context.Context, any) error {
				panic("secret store answered nothing")
			})},
			want:    ErrSecretProvider,
			source:  "secret populator",
			stackFn: "TestLoad_SourcePanicFailsTheLoad",
			value:   "secret store answered nothing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			opts := append([]Option{WithLogger(logger), WithSkipValidation()}, tt.opts...)
			load := tt.load
			if load == nil {
				load = func(ctx context.Context, opts ...Option) error {
					_, err := Load[layered](ctx, opts...)
					return err
				}
			}

			err := load(t.Context(), opts...)
			require.ErrorIs(t, err, tt.want)
			if tt.parse {
				var pe *ParseError
				require.ErrorAs(t, err, &pe)
				assert.Equal(t, tt.source, pe.Source)
				require.EqualError(t, pe.Err, "panicked")
			} else {
				assert.Regexp(t, "panicked$", err.Error())
				assert.NotContains(t, err.Error(), tt.value)
				assert.NotContains(t, logs.String(), tt.value)
			}
			assert.NotContains(t, err.Error(), "hunter2")

			entry := panicLog(t, &logs)
			assert.Equal(t, "ERROR", entry["level"])
			assert.Equal(t, tt.source, entry["source"])
			stack, ok := entry["stack"].(string)
			require.True(t, ok, "the entry has no stack")
			assert.Contains(t, stack, tt.stackFn)
			assert.NotContains(t, logs.String(), "hunter2")
		})
	}
}

// brittleConfig has a bug of the caller's own that only some input reaches:
// its Validate writes to a map the source may not have set.
type brittleConfig struct {
	Mode   string         `config:"mode" default:"ok"`
	Limits map[string]int `config:"limits"`
}

func (c *brittleConfig) Validate() error {
	if c.Mode == "strict" {
		c.Limits["requests"] = 100
	}
	return nil
}

// A panic in the caller's code is recovered by Reload and by nothing else: a
// process that is serving a config keeps it and gets an error, and one that
// cannot validate the config it starts with stops.
func TestLoad_PanicInTheCallersCodeIsRecoveredOnlyByReload(t *testing.T) {
	entries := map[string]any{"mode": "ok"}
	provider, err := NewMapProvider(func(context.Context) (map[string]any, error) { return entries, nil }, "")
	require.NoError(t, err)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	loader := NewLoader[brittleConfig](WithOverrideProvider(provider, nil), WithLogger(logger))
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	entries = map[string]any{"mode": "strict"}
	_, err = loaded.Reload(t.Context())
	require.ErrorIs(t, err, ErrValidation)
	require.EqualError(t, err, "config validation: panicked while validating")
	assert.Equal(t, map[string]string{"config reload panicked": "ERROR"}, levels(t, &logs))

	first := map[string]func(){
		"Load":         func() { _, _ = Load[brittleConfig](t.Context(), WithOverrideProvider(provider, nil)) },
		"LoadSnapshot": func() { _, _ = LoadSnapshot[brittleConfig](t.Context(), WithOverrideProvider(provider, nil)) },
		"Loader.Load":  func() { _, _ = loader.Load(t.Context()) },
	}
	for name, load := range first {
		assert.Panics(t, load, name)
	}
}

// What recovers is the reload, not a wrapper around each callback, so a
// panic in the package's own code fails the reload as well.
func TestReload_PanicInThePackagesOwnCodeFailsTheReload(t *testing.T) {
	broken := false
	// As a bug of the package's own would leave it: a hook that asserts the
	// wrong type.
	corrupt := Option(func(o *options) {
		if broken {
			o.postLoad = append(o.postLoad, postLoadHook{
				target: reflect.TypeFor[*configtest.PortConfig](),
				run: func(_ context.Context, cfg any) error {
					_ = cfg.(*keyConfig)
					return nil
				},
			})
		}
	})
	loader := NewLoader[configtest.PortConfig](corrupt, WithSkipValidation())
	loaded, err := loader.Load(t.Context())
	require.NoError(t, err)

	broken = true
	_, err = loaded.Reload(t.Context())
	require.ErrorIs(t, err, ErrPostLoad)
	require.EqualError(t, err, "config post-load hook: panicked while running hook 0")
}

func TestLoad_RefusesAnOptionGivenNil(t *testing.T) {
	tests := []struct {
		name   string
		option Option
		want   string
	}{
		{"WithBaseProvider", WithBaseProvider(nil, nil), "base provider 1 is nil"},
		{"WithOverrideProvider", WithOverrideProvider(nil, nil), "override provider 0 is nil"},
		{"WithBaseEntries", WithBaseEntries(nil), "base provider 1 is nil"},
		{"WithOverrideEntries", WithOverrideEntries(nil), "override provider 0 is nil"},
		{"WithDecodeHook", WithDecodeHook((func(from, to reflect.Type, data any) (any, error))(nil)), "WithDecodeHook hook 0 is nil"},
		{"WithPostLoad", WithPostLoad[keyConfig](nil), "WithPostLoad hook 0 is nil"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reads := 0
			counted := WithBaseEntries(func(context.Context) (map[string]any, error) {
				reads++
				return nil, nil
			})
			_, err := Load[keyConfig](t.Context(), counted, tt.option)
			require.ErrorIs(t, err, ErrOption)
			require.ErrorContains(t, err, tt.want)
			assert.Zero(t, reads, "no source is read")
		})
	}
}
