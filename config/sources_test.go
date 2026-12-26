package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// testZone is a named zone a text round trip would lose the name of.
var testZone = time.FixedZone("TEST", 3600) //nolint:gochecknoglobals // immutable

// kvParser parses "key=value" lines, standing in for any non-YAML format.
type kvParser struct{}

func (kvParser) Unmarshal(b []byte) (map[string]any, error) {
	out := map[string]any{}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			err := errors.New("kv: line without '='")
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func (kvParser) Marshal(map[string]any) ([]byte, error) {
	err := errors.New("not used")
	return nil, err
}

type layered struct {
	A string `config:"a" default:"tag"`
	B string `config:"b" default:"tag"`
	C string `config:"c" default:"tag"`
	D string `config:"d" default:"tag"`
	E string `config:"e" default:"tag"`
}

// Every source sits at its documented layer: tag defaults < WithDefaults <
// base providers < files < environment < override providers.
func TestLoad_SourcePrecedence(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "c: file\nd: file\ne: file\n")
	got, err := Load[layered](t.Context(),
		WithDefaults(map[string]any{"a": "defaults", "b": "defaults", "c": "defaults", "d": "defaults", "e": "defaults"}),
		WithBaseProvider(configtest.RawBytes("b: base\nc: base\nd: base\ne: base\n"), YAMLParser()),
		WithFile(file),
		WithEnvPrefix("LAYER"),
		WithEnviron(func() []string {
			values := []string{"LAYER_D=env", "LAYER_E=env"}
			return values
		}),
		WithOverrideProvider(configtest.MapSource{"e": "override"}, nil),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	assert.Equal(t, layered{A: "defaults", B: "base", C: "file", D: "env", E: "override"}, *got)
}

// ctxProvider records the context its read was given, running during
// first.
type ctxProvider struct {
	got    *context.Context
	during func()
}

func (p ctxProvider) Read() (map[string]any, error) {
	err := errors.New("read without a context")
	return nil, err
}
func (p ctxProvider) ReadBytes() ([]byte, error) {
	err := errors.New("read without a context")
	return nil, err
}
func (p ctxProvider) ReadContext(ctx context.Context) (map[string]any, error) {
	*p.got = ctx
	if p.during != nil {
		p.during()
	}
	err := ctx.Err()
	if err != nil {
		return nil, err
	}
	entries := map[string]any{"a": "remote"}
	return entries, nil
}
func (p ctxProvider) ReadBytesContext(context.Context) ([]byte, error) {
	err := errors.New("not used")
	return nil, err
}

// A ContextProvider is read with the load's context, so a load cancelled
// during the read stops it.
func TestLoad_ContextProviderGetsTheLoadContext(t *testing.T) {
	type key struct{}
	var got context.Context
	ctx := context.WithValue(t.Context(), key{}, "load")
	cfg, err := Load[layered](ctx, WithBaseProvider(ctxProvider{got: &got}, nil), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, "remote", cfg.A)
	require.NotNil(t, got)
	assert.Equal(t, "load", got.Value(key{}))

	cancelled, cancel := context.WithCancel(t.Context())
	_, err = Load[layered](cancelled, WithOverrideProvider(ctxProvider{got: &got, during: cancel}, nil), WithSkipValidation())
	require.ErrorIs(t, err, ErrSource)
	assert.ErrorIs(t, err, context.Canceled)
}

// gatedProvider is a provider whose reads take no context. Each read reports
// on entered and returns once the test sends it how.
type gatedProvider struct {
	entered chan struct{}
	finish  chan func() (map[string]any, error)
}

func (p gatedProvider) Read() (map[string]any, error) {
	p.entered <- struct{}{}
	finish := <-p.finish
	entries, err := finish()
	return entries, err
}

func (gatedProvider) ReadBytes() ([]byte, error) {
	err := errors.New("not used")
	return nil, err
}

// lockedLog is a log a test reads while a load may still write it.
type lockedLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.text.Write(p)
	return n, err
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := l.text.String()
	return text
}

// A provider's Read takes no context, so a load whose context ends stops
// waiting for it and leaves it running. Until that read returns, a load
// fails at once and does not call the provider again; what the read returns
// in the end is dropped, a panic included.
func TestLoad_PlainProviderReadIsLeftBehindWhenTheContextEnds(t *testing.T) {
	synctest.Test(t, testPlainProviderReadIsLeftBehind)
}

func testPlainProviderReadIsLeftBehind(t *testing.T) {
	provider := gatedProvider{entered: make(chan struct{}), finish: make(chan func() (map[string]any, error))}
	remote := func() (map[string]any, error) {
		entries := map[string]any{"a": "remote"}
		return entries, nil
	}
	var logs lockedLog
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	loader := NewLoader[layered](WithBaseProvider(provider, nil), WithSkipValidation(), WithLogger(logger))

	type loadResult struct {
		loaded *Loaded[layered]
		err    error
	}
	load := func(ctx context.Context) <-chan loadResult {
		done := make(chan loadResult, 1)
		go func() {
			loaded, err := loader.Load(ctx)
			done <- loadResult{loaded: loaded, err: err}
		}()
		return done
	}

	first := load(t.Context())
	<-provider.entered
	provider.finish <- remote
	result := <-first
	require.NoError(t, result.err)
	assert.Equal(t, "remote", result.loaded.Snapshot.Config.A)

	why := errors.New("the caller gave up")
	ctx, cancel := context.WithCancelCause(t.Context())
	abandoned := load(ctx)
	<-provider.entered
	cancel(why)
	result = <-abandoned
	require.ErrorIs(t, result.err, context.Canceled)
	require.ErrorIs(t, result.err, why)
	require.NotErrorIs(t, result.err, ErrSource, "the source did not fail: the load stopped waiting for it")
	require.ErrorContains(t, result.err, "loading base provider 0: its read has not returned")

	// The read is still out: this load cannot reach entered, which nothing
	// receives from.
	result = <-load(t.Context())
	require.ErrorIs(t, result.err, context.DeadlineExceeded)
	assert.Equal(t, KindTimeout, Diagnose(result.err).Kind)
	require.EqualError(t, result.err, "loading base provider 0: config timeout: its read for an earlier load has not returned")

	provider.finish <- func() (map[string]any, error) { panic("the store answered after all") }
	synctest.Wait()
	assert.Contains(t, logs.String(), "config source panicked", "the panic of a read left behind is recovered and logged")

	again := load(t.Context())
	<-provider.entered
	provider.finish <- remote
	result = <-again
	require.NoError(t, result.err)
	assert.Equal(t, "remote", result.loaded.Snapshot.Config.A)
}

// exitingProvider is a provider whose read ends its goroutine, as a test
// double that fails its test from inside Read does.
type exitingProvider struct{}

func (exitingProvider) Read() (map[string]any, error) {
	runtime.Goexit()
	return nil, nil
}

func (exitingProvider) ReadBytes() ([]byte, error) {
	err := errors.New("not used")
	return nil, err
}

// A read that ends its goroutine fails the load, which does not wait for it
// for ever, and leaves the provider free for the next load.
func TestLoad_PlainProviderReadThatEndsItsGoroutineFailsTheLoad(t *testing.T) {
	loader := NewLoader[layered](WithBaseProvider(exitingProvider{}, nil), WithSkipValidation())
	for range 2 {
		_, err := loader.Load(t.Context())
		require.ErrorIs(t, err, ErrSource)
		require.EqualError(t, err, "loading base provider 0: config source: its read ended without returning")
	}
}

// A caller's decode hook runs before the built-ins, so it can take over a
// conversion: here a ";"-separated list the comma split would leave whole.
func TestLoad_DecodeHookRunsFirst(t *testing.T) {
	type cfg struct {
		Hosts []string `config:"hosts"`
	}
	semicolons := func(from, to reflect.Type, data any) (any, error) {
		matched := from.Kind() == reflect.String && to == reflect.TypeFor[[]string]()
		if matched {
			semicolons := strings.Split(data.(string), ";")
			return semicolons, nil
		}
		return data, nil
	}
	got, err := Load[cfg](t.Context(),
		WithDefaults(map[string]any{"hosts": "a;b,c"}),
		WithDecodeHook(mapstructure.DecodeHookFuncType(semicolons)),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b,c"}, got.Hosts)
}

// Each file takes the parser of the longest suffix its name ends in, so
// files of different formats load together, later files winning.
func TestLoad_FileParserBySuffix(t *testing.T) {
	type cfg struct {
		Host  string `config:"host"`
		Port  int    `config:"port"`
		Debug string `config:"debug"`
		Name  string `config:"name"`
	}
	dir := t.TempDir()
	yamlFile := filepath.Join(dir, "config.yaml")
	jsonFile := filepath.Join(dir, "overrides.JSON")
	envFile := filepath.Join(dir, "local.env")
	configtest.WriteFile(t, yamlFile, "host: yaml\nport: 1\nname: yaml\n")
	configtest.WriteFile(t, jsonFile, `{"port": 2, "debug": "json", "name": "json"}`)
	configtest.WriteFile(t, envFile, "name=env\n")

	got, err := Load[cfg](t.Context(),
		WithFiles(yamlFile, jsonFile, envFile),
		WithFileParser("env", kvParser{}),
		WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, cfg{Host: "yaml", Port: 2, Debug: "json", Name: "env"}, *got)
}

// A longer suffix wins over a shorter one; "" sets the parser for every file
// no other suffix matches; a nil parser hands a suffix's files to a shorter
// one.
func TestLoad_FileParserSuffixes(t *testing.T) {
	type cfg struct {
		Host string `config:"host"`
	}
	dir := t.TempDir()
	kvJSON := filepath.Join(dir, "app.kv.json")
	conf := filepath.Join(dir, "app.conf")
	yamlInJSON := filepath.Join(dir, "legacy.json")
	configtest.WriteFile(t, kvJSON, "host=kv\n")
	configtest.WriteFile(t, conf, "host=conf\n")
	configtest.WriteFile(t, yamlInJSON, "host: yaml\n")

	load := func(path string, opts ...Option) (*cfg, error) {
		p, err := Load[cfg](t.Context(), append(opts, WithRequiredFile(path), WithSkipValidation())...)
		return p, err
	}

	got, err := load(kvJSON, WithFileParser(".kv.json", kvParser{}))
	require.NoError(t, err)
	assert.Equal(t, "kv", got.Host)

	got, err = load(conf, WithFileParser("", kvParser{}))
	require.NoError(t, err)
	assert.Equal(t, "conf", got.Host)
	_, err = load(conf)
	require.ErrorIs(t, err, ErrFileParse, "an unregistered suffix is YAML")

	_, err = load(yamlInJSON)
	require.ErrorIs(t, err, ErrFileParse, ".json is JSON")
	got, err = load(yamlInJSON, WithFileParser(".json", nil))
	require.NoError(t, err)
	assert.Equal(t, "yaml", got.Host)
}

// A file its parser rejects fails with ErrFileParse, naming the file and,
// for JSON, the line.
func TestLoad_FileParserRejects(t *testing.T) {
	type cfg struct {
		Host     string `config:"host"`
		Password string `config:"password"`
	}
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.env")
	configtest.WriteFile(t, bad, "no separator\n")
	_, err := Load[cfg](t.Context(), WithFile(bad), WithFileParser(".env", kvParser{}), WithSkipValidation())
	require.ErrorIs(t, err, ErrFileParse)
	assert.Contains(t, err.Error(), bad)

	broken := filepath.Join(dir, "broken.json")
	configtest.WriteFile(t, broken, "{\n  \"host\": \"db\",\n  \"password\": \"hunter2\" oops\n}\n")
	_, err = Load[cfg](t.Context(), WithFile(broken), WithSkipValidation())
	require.ErrorIs(t, err, ErrFileParse)
	var pe *ParseError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, 3, pe.Line)
	assert.NotContains(t, err.Error(), "hunter2")
}

type strictCfg struct {
	Server struct {
		Port int `config:"port"`
	} `config:"server"`
	Labels  map[string]string `config:"labels"`
	Any     any               `config:"any"`
	Plugins struct {
		Name  string         `config:"name"`
		Extra map[string]any `config:",remain"`
	} `config:"plugins"`
}

// A load refuses a key no field decodes, naming it;
// keys under a map, an interface or a ,remain struct pass, and matching is
// case-insensitive like decoding.
func TestLoad_StrictKeys(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.yaml")
	configtest.WriteFile(t, file, "server:\n  prot: 80\n  Port: 81\nlabels:\n  any_key: v\nany:\n  deep:\n    x: 1\nplugins:\n  name: p\n  other: 1\n")

	_, err := Load[strictCfg](t.Context(), WithFile(file), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "server.prot")
	for _, accepted := range []string{"server.Port", "labels.any_key", "any.deep", "plugins.other"} {
		assert.NotContains(t, err.Error(), accepted)
	}

	configtest.WriteFile(t, file, "server:\n  Port: 81\n")
	got, err := Load[strictCfg](t.Context(), WithFile(file), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, 81, got.Server.Port)

	_, err = Load[strictCfg](t.Context(), WithDefaults(map[string]any{"servr.port": 1}), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "servr")

	// An environment variable that fits no key is refused as a file's key is.
	_, err = Load[strictCfg](t.Context(), WithEnvPrefix("STRICT"), WithSkipValidation(),
		WithEnviron(func() []string {
			values := []string{"STRICT_SERVR_PORT=1"}
			return values
		}))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorContains(t, err, "STRICT_SERVR_PORT (did you mean STRICT_SERVER_PORT?)")

	// WithAllowUnknownKeys lets them through.
	configtest.WriteFile(t, file, "server:\n  prot: 80\n")
	_, err = Load[strictCfg](t.Context(), WithFile(file), WithSkipValidation(), WithAllowUnknownKeys())
	require.NoError(t, err)
}

// A post-load hook written for another type fails the load before any
// source is read.
func TestLoad_PostLoadHookForAnotherType(t *testing.T) {
	type other struct{}
	_, err := Load[layered](t.Context(),
		WithRequiredFile(filepath.Join(t.TempDir(), "missing.yaml")),
		WithPostLoad(func(context.Context, *other) error { return nil }),
	)
	require.ErrorIs(t, err, ErrPostLoad)
	assert.NotErrorIs(t, err, ErrFileRead)
}

func TestLoad_RequiredFiles(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml")
	configtest.WriteFile(t, a, "a: one\n")
	_, err := Load[layered](t.Context(), WithRequiredFiles(a, b), WithSkipValidation())
	require.ErrorIs(t, err, ErrFileRead)
	assert.ErrorIs(t, err, os.ErrNotExist)

	configtest.WriteFile(t, b, "a: two\n")
	got, err := Load[layered](t.Context(), WithRequiredFiles(a, b), WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, "two", got.A, "a later file wins")
}

// A directory given as a config file fails as it did before files were read
// through a bound: by its first read.
func TestLoad_DirectoryGivenAsAFile(t *testing.T) {
	dir := t.TempDir()
	_, err := Load[layered](t.Context(), WithFile(dir))
	require.ErrorIs(t, err, ErrFileRead)
	require.EqualError(t, err, "config file read: read "+dir+": is a directory")
}

// A load reads at most WithMaxFileBytes of a config file and fails with
// ErrFileRead, before parsing, on one that holds more. The bound is raised,
// never removed.
func TestLoad_BoundsTheFileItReads(t *testing.T) {
	const content = "port: 9001\n"
	file := configtest.WriteYAML(t, content)
	size := int64(len(content))

	got, err := Load[configtest.PortConfig](t.Context(), WithFile(file), WithMaxFileBytes(size))
	require.NoError(t, err, "a file of exactly the bound loads")
	assert.Equal(t, 9001, got.Port)

	_, err = Load[configtest.PortConfig](t.Context(), WithFile(file), WithMaxFileBytes(size-1))
	require.ErrorIs(t, err, ErrFileRead)
	want := fmt.Sprintf("config file read: %s holds more than %d bytes, the most a load reads of one config file (see WithMaxFileBytes)", file, size-1)
	require.EqualError(t, err, want)

	for _, n := range []int64{0, -1} {
		_, err = Load[configtest.PortConfig](t.Context(), WithFile(file), WithMaxFileBytes(n))
		require.ErrorIs(t, err, ErrOption)
		want = fmt.Sprintf("loading config: invalid configuration option: WithMaxFileBytes(%d) is below one byte; the bound can be raised, not removed", n)
		require.EqualError(t, err, want)
	}
}

// Without the option the bound is DefaultMaxFileBytes, and the option raises
// it.
func TestLoad_DefaultFileBound(t *testing.T) {
	// One key, then blanks past the default bound that cost nothing to parse.
	file := filepath.Join(t.TempDir(), "app.kv")
	configtest.WriteFile(t, file, "a=file\n"+strings.Repeat(" ", int(DefaultMaxFileBytes)))
	parser := WithFileParser(".kv", kvParser{})

	_, err := Load[layered](t.Context(), WithFile(file), parser)
	require.ErrorIs(t, err, ErrFileRead)
	require.ErrorContains(t, err, "holds more than 16777216 bytes")

	got, err := Load[layered](t.Context(), WithFile(file), parser, WithMaxFileBytes(2*DefaultMaxFileBytes))
	require.NoError(t, err)
	assert.Equal(t, "file", got.A)
}

// Strict keys follow decoding exactly: keys inside slice elements and map
// entries of structs are checked against the element; a map's own keys, a
// weakly typed map-for-slice and input a decode hook consumes are not keys.
func TestLoad_StrictKeysFollowDecoding(t *testing.T) {
	type item struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Items   []item            `config:"items"`
		Named   map[string]item   `config:"named"`
		Labels  map[string]string `config:"labels"`
		Address string            `config:"address"`
	}
	strict := func(t *testing.T, source string, opts ...Option) (*cfg, error) {
		t.Helper()
		strict, err := Load[cfg](t.Context(), append([]Option{
			WithBaseProvider(configtest.RawBytes(source), YAMLParser()), WithSkipValidation(),
		}, opts...)...)
		return strict, err
	}

	for source, key := range map[string]string{
		"items:\n  - prot: 80\n":             "items[0].prot",
		"named:\n  primary:\n    prot: 80\n": `named["primary"].prot`,
	} {
		_, err := strict(t, source)
		require.ErrorIs(t, err, ErrValidation, source)
		assert.Contains(t, err.Error(), key)
	}

	got, err := strict(t, "labels:\n  example.com: ok\n")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"example.com": "ok"}, got.Labels, "a dotted map key is a key, not a path")

	got, err = strict(t, "items:\n  port: 80\n")
	require.NoError(t, err)
	assert.Equal(t, []item{{Port: 80}}, got.Items, "weak typing decodes a map as a one-element slice")

	asAddress := mapstructure.DecodeHookFuncType(func(from, to reflect.Type, data any) (any, error) {
		matched := from.Kind() == reflect.Map && to.Kind() == reflect.String
		if matched {
			return "decoded", nil
		}
		return data, nil
	})
	got, err = strict(t, "address:\n  host: example\n", WithDecodeHook(asAddress))
	require.NoError(t, err)
	assert.Equal(t, "decoded", got.Address)
}

// A key spelled in another letter case is rewritten to the field's own
// spelling before sources merge, so precedence holds whatever case a source
// used; one source spelling one field two ways is refused.
func TestLoad_KeySpellingFollowsTheField(t *testing.T) {
	type cfg struct {
		Port int `config:"port" default:"8080"`
	}
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes("Port: 9000\n"), YAMLParser()))
	require.NoError(t, err)
	assert.Equal(t, 9000, got.Port, "a higher source wins over the default whatever its letter case")

	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes("port: 1\nPort: 2\n"), YAMLParser()))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `port (as "Port" and "port")`)
}

// A parser's own message may quote the source, so a parse failure's message
// names the source and line only; the parser's error stays reachable.
func TestLoad_ParseErrorQuotesNothing(t *testing.T) {
	type cfg struct {
		Token string `config:"token" sensitive:"true"`
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "host: a\ntoken: !!int "+configtest.LeakedSecret+"\n")
	_, err := Load[cfg](t.Context(), WithFile(file))
	require.ErrorIs(t, err, ErrFileParse)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	var pe *ParseError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, file, pe.Source)
	assert.Contains(t, pe.Err.Error(), configtest.LeakedSecret, "the parser's error is kept for a trusted diagnostic")

	configtest.WriteFile(t, file, "host: a\ntoken: [unclosed\n")
	_, err = Load[cfg](t.Context(), WithFile(file))
	require.ErrorAs(t, err, &pe)
	assert.Positive(t, pe.Line, "the line the parser named")
	assert.Contains(t, err.Error(), fmt.Sprintf("at line %d", pe.Line))

	_, err = Load[cfg](t.Context(), WithOverrideProvider(configtest.RawBytes("token: !!int "+configtest.LeakedSecret+"\n"), YAMLParser()))
	require.ErrorIs(t, err, ErrSource)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, "override provider 0", pe.Source)

	// A value that reads like a location is not taken for one.
	_, err = Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes("token: !!int line 8421\n"), YAMLParser()))
	require.ErrorAs(t, err, &pe)
	assert.Zero(t, pe.Line)
	assert.NotContains(t, err.Error(), "8421")
}

// An element struct's default tags apply to every map entry and slice
// element a source creates, below what the sources set.
func TestLoad_ElementDefaults(t *testing.T) {
	type limits struct {
		Name  string `config:"name"`
		Limit int    `config:"limit" default:"50"`
		TLS   struct {
			Enabled bool `config:"enabled" default:"true"`
		} `config:"tls"`
	}
	type cfg struct {
		Features map[string]limits  `config:"features"`
		Pools    []limits           `config:"pools"`
		Optional map[string]*limits `config:"optional"`
	}
	got, err := Load[cfg](t.Context(),
		WithBaseProvider(configtest.RawBytes("features:\n  audit:\n    limit: 7\n  empty: {}\npools:\n  - name: a\noptional:\n  off: null\n"), YAMLParser()),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			values := []string{"APP_FEATURES_DEVICES_NAME=d"}
			return values
		}),
		WithSkipValidation(),
	)
	require.NoError(t, err)
	assert.Equal(t, 7, got.Features["audit"].Limit, "a value a source set wins")
	assert.True(t, got.Features["audit"].TLS.Enabled, "nested element defaults apply too")
	assert.Equal(t, 50, got.Features["devices"].Limit, "an entry the environment created")
	assert.Equal(t, 50, got.Features["empty"].Limit, "an entry written as {}")
	require.Len(t, got.Pools, 1)
	assert.Equal(t, 50, got.Pools[0].Limit)
	assert.Contains(t, got.Optional, "off")
	assert.Nil(t, got.Optional["off"], "an explicit null stays null")
}

// csv decodes itself, so a string bound for it is not split.
type csv []string

func (c *csv) UnmarshalText(b []byte) error {
	*c = csv{"whole:" + string(b)}
	return nil
}

// A comma-separated string fills a slice of any element type, from a
// default tag or the environment alike; []byte and a slice that decodes
// itself take it whole.
func TestLoad_CommaSeparatedSlices(t *testing.T) {
	type cfg struct {
		Hosts   []string        `config:"hosts" default:"a,b"`
		Ports   []int           `config:"ports" default:"80,443"`
		Waits   []time.Duration `config:"waits" default:"1s,2m"`
		Ratios  []float64       `config:"ratios"`
		Empty   []int           `config:"empty" default:""`
		Raw     []byte          `config:"raw" default:"a,b"`
		Decoded csv             `config:"decoded" default:"a,b"`
	}
	got, err := Load[cfg](t.Context(),
		WithEnvPrefix("APP"),
		WithEnviron(func() []string {
			values := []string{"APP_RATIOS=0.5,1.5", "APP_PORTS=8080,8443"}
			return values
		}),
		WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, cfg{
		Hosts:   []string{"a", "b"},
		Ports:   []int{8080, 8443},
		Waits:   []time.Duration{time.Second, 2 * time.Minute},
		Ratios:  []float64{0.5, 1.5},
		Empty:   []int{},
		Raw:     []byte("a,b"),
		Decoded: csv{"whole:a,b"},
	}, *got)
}

// A source that sets a struct with unexported state, such as netip.Addr,
// loads it whole — alone, in a list, behind a pointer or in a map. A typed
// map of them replaces the tag default's entries, as a map[string]string
// does, and a nil list stays nil. A time.Time keeps its location's name, in a
// field of interface type too.
func TestSources_ValuesWithUnexportedState(t *testing.T) {
	type cfg struct {
		Prefix   netip.Prefix            `config:"prefix"`
		Prefixes []netip.Prefix          `config:"prefixes"`
		Addr     *netip.Addr             `config:"addr"`
		Named    map[string]netip.Prefix `config:"named" default:"wan=10.0.0.0/8"`
		Labels   map[string]string       `config:"labels" default:"tier=1"`
		Lists    map[string][]netip.Addr `config:"lists"`
		At       time.Time               `config:"at"`
		Extra    any                     `config:"extra"`
	}
	addr := netip.MustParseAddr("10.0.0.5")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, testZone)
	values := map[string]any{
		"prefix":   netip.MustParsePrefix("10.1.0.0/16"),
		"prefixes": []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.0.0/16")},
		"addr":     &addr,
		"named":    map[string]netip.Prefix{"lan": netip.MustParsePrefix("192.168.1.0/24")},
		"labels":   map[string]string{"zone": "a"},
		"lists":    map[string][]netip.Addr{"none": nil},
		"at":       at,
		"extra":    at,
	}
	want := cfg{
		Prefix:   netip.MustParsePrefix("10.1.0.0/16"),
		Prefixes: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.168.0.0/16")},
		Addr:     &addr,
		Named:    map[string]netip.Prefix{"lan": netip.MustParsePrefix("192.168.1.0/24")},
		Labels:   map[string]string{"zone": "a"},
		Lists:    map[string][]netip.Addr{"none": nil},
		At:       at,
		Extra:    at,
	}
	for name, opt := range map[string]Option{
		"WithDefaults":         WithDefaults(values),
		"WithBaseProvider":     WithBaseProvider(configtest.MapSource(values), nil),
		"WithOverrideProvider": WithOverrideProvider(configtest.MapSource(values), nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[cfg](t.Context(), opt)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
		})
	}
}

// endpoint is a section holding a struct that has no keys: its User.
type endpoint struct {
	Host string        `config:"host"`
	User *url.Userinfo `config:"user"`
	Path string        `config:"path"`
}

type endpoints struct {
	Main   *endpoint            `config:"main"`
	Backup endpoint             `config:"backup"`
	Named  map[string]*endpoint `config:"named"`
	List   []endpoint           `config:"list"`
}

type defaultedEndpoints endpoints

func (d *defaultedEndpoints) SetDefaults() { *d = defaultedEndpoints(testEndpoints()) }

func testEndpoints() endpoints {
	at := endpoint{Host: "example.com", User: url.UserPassword("user", "example"), Path: "/a"}
	e := endpoints{Main: &at, Backup: at, Named: map[string]*endpoint{"x": &at}, List: []endpoint{at}}
	return e
}

// A section that merges by its keys keeps a struct inside it that has none,
// and a higher source still sets one key beside it.
func TestLoad_ASectionKeepsAStructWithoutKeys(t *testing.T) {
	want := testEndpoints()
	values := map[string]any{"main": want.Main, "backup": want.Backup, "named": want.Named, "list": want.List}
	for name, opt := range map[string]Option{
		"WithDefaults":     WithDefaults(values),
		"WithBaseProvider": WithBaseProvider(configtest.MapSource(values), nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[endpoints](t.Context(), opt)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
		})
	}
	t.Run("SetDefaults", func(t *testing.T) {
		got, err := Load[defaultedEndpoints](t.Context(),
			WithBaseProvider(configtest.MapSource{"main": map[string]any{"path": "/b"}}, nil))
		require.NoError(t, err)
		moved := *want.Main
		moved.Path = "/b"
		expected := want
		expected.Main = &moved
		assert.Equal(t, defaultedEndpoints(expected), *got)
	})
	t.Run("DecodeEdits", func(t *testing.T) {
		got, err := DecodeEdits(t.Context(), &want, map[string]any{"backup.path": "/b"})
		require.NoError(t, err)
		expected := want
		expected.Backup.Path = "/b"
		assert.Equal(t, expected, *got)
	})
}

type (
	officePrefix struct{ netip.Prefix }
	officeHours  struct{ time.Time }
)

// A struct bound for a field of another struct type that reads text gets
// there through text — alone, in a list, in a map or behind a pointer — since
// neither type's exported fields hold its state.
func TestSources_StructsCrossTypesThroughText(t *testing.T) {
	type cfg struct {
		Office  officePrefix            `config:"office"`
		Offices []officePrefix          `config:"offices"`
		Named   map[string]officePrefix `config:"named"`
		Pointer *officePrefix           `config:"pointer"`
		Prefix  netip.Prefix            `config:"prefix"`
		Opens   officeHours             `config:"opens"`
	}
	lan := netip.MustParsePrefix("10.0.0.0/8")
	opens := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	got, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{
		"office":  lan,
		"offices": []netip.Prefix{lan},
		"named":   map[string]netip.Prefix{"hq": lan},
		"pointer": &lan,
		"prefix":  officePrefix{lan},
		"opens":   opens,
	}, nil))
	require.NoError(t, err)
	assert.Equal(t, cfg{
		Office:  officePrefix{lan},
		Offices: []officePrefix{{lan}},
		Named:   map[string]officePrefix{"hq": {lan}},
		Pointer: &officePrefix{lan},
		Prefix:  lan,
		Opens:   officeHours{opens},
	}, *got)
}

// A struct of another type whose MarshalText fails fails the load, naming the
// key it was bound for.
func TestSources_StructWhoseTextFailsNamesItsKey(t *testing.T) {
	type cfg struct {
		Prefix netip.Prefix `config:"prefix"`
	}
	_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.MapSource{"prefix": failingText{n: -1}}, nil))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "'prefix'")
}

type addrServer struct {
	Name string     `config:"name" default:"unnamed"`
	Addr netip.Addr `config:"addr"`
}

// A typed section from a source keeps the structs inside it whole, alone, in
// a list or in a map, and replaces the section beneath it, as a typed value
// does. A field of interface type receives such a struct as it is.
func TestSources_TypedSectionsAndInterfaces(t *testing.T) {
	type cfg struct {
		Server  addrServer            `config:"server"`
		Servers []addrServer          `config:"servers"`
		ByName  map[string]addrServer `config:"by_name"`
		Any     any                   `config:"any"`
		Anys    []any                 `config:"anys"`
	}
	addr := netip.MustParseAddr("10.0.0.9")
	values := map[string]any{
		"server":  addrServer{Addr: addr},
		"servers": []addrServer{{Name: "a", Addr: addr}},
		"by_name": map[string]addrServer{"b": {Name: "b", Addr: addr}},
		"any":     addr,
		"anys":    []any{addr, 1},
	}
	want := cfg{
		Server:  addrServer{Addr: addr},
		Servers: []addrServer{{Name: "a", Addr: addr}},
		ByName:  map[string]addrServer{"b": {Name: "b", Addr: addr}},
		Any:     addr,
		Anys:    []any{addr, 1},
	}
	for name, opt := range map[string]Option{
		"WithDefaults":     WithDefaults(values),
		"WithBaseProvider": WithBaseProvider(configtest.MapSource(values), nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[cfg](t.Context(), opt)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
		})
	}
}

type serverDefaults struct {
	Servers map[string]addrServer `config:"servers"`
}

func (d *serverDefaults) SetDefaults() {
	d.Servers = map[string]addrServer{"a": {Name: "a"}}
}

// Whether a typed map replaces what lies beneath it depends on its type, not
// on what its values are.
func TestSources_TypedMapReplacesWhateverItHolds(t *testing.T) {
	for name, value := range map[string]any{
		"strings": map[string]map[string]string{"b": {"name": "b"}},
		"any":     map[string]map[string]any{"b": {"name": "b", "addr": netip.MustParseAddr("10.0.0.2")}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[serverDefaults](t.Context(), WithDefaults(map[string]any{"servers": value}))
			require.NoError(t, err)
			assert.Equal(t, []string{"b"}, slices.Sorted(maps.Keys(got.Servers)), "the typed map replaces SetDefaults' entries")
		})
	}
}

type editDefaulted struct {
	configtest.EditConfig `config:",squash"`
}

func (c *editDefaulted) SetDefaults() {
	c.Addresses = map[string]configtest.EditServer{"first": {Host: "a", Port: 1}, "second": {Host: "b", Port: 2}}
	c.Primary = configtest.EditServer{Host: "p", Port: 5}
}

// A typed map or section a source sets replaces what the layers beneath it
// set; a higher source then sets one key of it as it sets one key of a
// nested map, and the entries and fields it does not name keep their values.
func TestSources_HigherSourceSetsOneKeyOfATypedValue(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "addresses: {first: {port: 9}}\nprimary: {port: 6}\n")
	typed := map[string]any{"addresses": map[string]configtest.EditServer{"first": {Host: "a", Port: 1}, "second": {Host: "b", Port: 2}}, "primary": configtest.EditServer{Host: "p", Port: 5}}
	provider, err := NewMapProvider(func(context.Context) (map[string]any, error) { return typed, nil }, "")
	require.NoError(t, err)
	want := configtest.EditConfig{Addresses: map[string]configtest.EditServer{"first": {Host: "a", Port: 9}, "second": {Host: "b", Port: 2}}, Primary: configtest.EditServer{Host: "p", Port: 6}}
	for name, load := range map[string]func() (*configtest.EditConfig, error){
		"WithDefaults": func() (*configtest.EditConfig, error) {
			loaded, loadErr := Load[configtest.EditConfig](t.Context(), WithDefaults(typed), WithFile(file))
			return loaded, loadErr
		},
		"SetDefaults": func() (*configtest.EditConfig, error) {
			got, loadErr := Load[editDefaulted](t.Context(), WithFile(file))
			if loadErr != nil {
				return nil, loadErr
			}
			cfg := &got.EditConfig
			return cfg, nil
		},
		"base provider": func() (*configtest.EditConfig, error) {
			loaded, loadErr := Load[configtest.EditConfig](t.Context(), WithBaseProvider(provider, nil), WithFile(file))
			return loaded, loadErr
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, loadErr := load()
			require.NoError(t, loadErr)
			assert.Equal(t, want, *got)
		})
	}
	snap, err := LoadSnapshot[configtest.EditConfig](t.Context(), WithDefaults(typed), WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, SourceFile, snap.Provenance[`addresses["first"].port`].Input.Kind)
	assert.Equal(t, SourceDefaults, snap.Provenance[`addresses["first"].host`].Input.Kind)
	assert.Equal(t, SourceDefaults, snap.Provenance[`addresses["second"].port`].Input.Kind)
	assert.Empty(t, snap.Shadowed, "the file replaced no input")
}

type sectionBase struct {
	Host string `config:"host"`
}

type privatelySquashed struct {
	sectionBase `config:",squash"`
	Port        int `config:"port"`
}

// A typed section carries the fields a private squashed struct promotes.
func TestSources_TypedSectionKeepsPrivatelySquashedFields(t *testing.T) {
	type cfg struct {
		Section privatelySquashed `config:"section"`
	}
	got, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"section": privatelySquashed{sectionBase{"h"}, 1}}))
	require.NoError(t, err)
	assert.Equal(t, privatelySquashed{sectionBase{"h"}, 1}, got.Section)
}

type portServers struct {
	Ports map[int]configtest.EditServer `config:"ports"`
}

type portServersDefaulted struct {
	Ports map[int]configtest.EditServer `config:"ports"`
}

func (c *portServersDefaulted) SetDefaults() {
	c.Ports = map[int]configtest.EditServer{80: {Host: "a", Port: 1}, 443: {Host: "b", Port: 2}}
}

// An integer-keyed map merges by key whichever default layer set it: a
// higher source or a key edit sets one entry's key, and the other entries
// and fields keep their values.
func TestSources_IntegerKeyedMapMergesFromEveryDefaultLayer(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "ports: {80: {port: 9}}\n")
	typed := map[string]any{"ports": map[int]configtest.EditServer{80: {Host: "a", Port: 1}, 443: {Host: "b", Port: 2}}}
	want := map[int]configtest.EditServer{80: {Host: "a", Port: 9}, 443: {Host: "b", Port: 2}}
	for name, load := range map[string]func() (map[int]configtest.EditServer, error){
		"WithDefaults and a file": func() (map[int]configtest.EditServer, error) {
			got, err := Load[portServers](t.Context(), WithDefaults(typed), WithFile(file))
			if err != nil {
				return nil, err
			}
			return got.Ports, nil
		},
		"SetDefaults and a file": func() (map[int]configtest.EditServer, error) {
			got, err := Load[portServersDefaulted](t.Context(), WithFile(file))
			if err != nil {
				return nil, err
			}
			return got.Ports, nil
		},
		"WithDefaults and a key edit": func() (map[int]configtest.EditServer, error) {
			got, err := DecodeKey[portServers](t.Context(), `ports["80"].port`, 9, WithDefaults(typed))
			if err != nil {
				return nil, err
			}
			return got.Ports, nil
		},
		"SetDefaults and a key edit": func() (map[int]configtest.EditServer, error) {
			got, err := DecodeKey[portServersDefaulted](t.Context(), `ports["80"].port`, 9)
			if err != nil {
				return nil, err
			}
			return got.Ports, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := load()
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

type ownTextKeys struct {
	Timeouts map[time.Duration]string `config:"timeouts"`
	Levels   map[slog.Level]string    `config:"levels"`
}

// A map keyed by a named type — one with text methods, such as slog.Level,
// or time.Duration — loads from a typed default with its own keys, and a
// higher source replaces it whole: a caller's decode hook may read such a
// key its own way, which no text written for it would survive.
func TestSources_MapKeyedByATypeWithItsOwnTextStaysWhole(t *testing.T) {
	typed := map[string]any{
		"timeouts": map[time.Duration]string{time.Second: "s"},
		"levels":   map[slog.Level]string{slog.LevelWarn: "w"},
	}
	want := ownTextKeys{Timeouts: map[time.Duration]string{time.Second: "s"}, Levels: map[slog.Level]string{slog.LevelWarn: "w"}}
	for name, opt := range map[string]Option{
		"WithDefaults":     WithDefaults(typed),
		"WithBaseProvider": WithBaseProvider(configtest.MapSource(typed), nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[ownTextKeys](t.Context(), opt)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
		})
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "levels: {ERROR: e}\n")
	got, err := Load[ownTextKeys](t.Context(), WithDefaults(typed), WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, map[slog.Level]string{slog.LevelError: "e"}, got.Levels, "the file's map replaces the default's")
	assert.Equal(t, want.Timeouts, got.Timeouts)
}

// paintColor is an integer a caller's decode hook reads from its name.
type paintColor int

const paintRed paintColor = 1

// region is a string type of the caller's, decoded as its kind.
type region string

type namedKeys struct {
	Names   map[paintColor]string `config:"names"`
	Regions map[region]int        `config:"regions"`
}

// A map keyed by a named type keeps its own keys too, as a decode hook may
// read the type's text its own way ("red" for paintRed, where its kind's
// text is "1"): it loads from a typed default with those keys, and a higher
// source replaces it whole.
func TestSources_MapKeyedByANamedTypeStaysWhole(t *testing.T) {
	byName := WithDecodeHook(func(from, to reflect.Type, data any) (any, error) {
		matched := to != reflect.TypeFor[paintColor]() || from.Kind() != reflect.String
		if matched {
			return data, nil
		}
		if data == "red" {
			return paintRed, nil
		}
		err := fmt.Errorf("no color named %q", data)
		return nil, err
	})
	defaults := WithDefaults(map[string]any{
		"names":   map[paintColor]string{paintRed: "r"},
		"regions": map[region]int{"us": 1},
	})
	got, err := Load[namedKeys](t.Context(), byName, defaults)
	require.NoError(t, err)
	assert.Equal(t, map[paintColor]string{paintRed: "r"}, got.Names)
	assert.Equal(t, map[region]int{"us": 1}, got.Regions)

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "names: {red: x}\nregions: {eu: 2}\n")
	got, err = Load[namedKeys](t.Context(), byName, defaults, WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, map[paintColor]string{paintRed: "x"}, got.Names, "the file's map replaces the default's")
	assert.Equal(t, map[region]int{"eu": 2}, got.Regions, "the file's map replaces the default's")
}

// readOnlyKey reads text but writes none, so a map keyed by it has no key
// text to name an entry by.
type readOnlyKey struct{ name string }

func (k *readOnlyKey) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		err := errors.New("an empty name")
		return err
	}
	k.name = string(b)
	return nil
}

type readOnlyKeys struct {
	Readers map[readOnlyKey]string `config:"readers"`
}

// An entry whose key does not decode is named by the key as written where
// the map's keys have text; a map whose keys have none is decoded whole,
// and names itself and its type, never the entry.
func TestSources_AnEntryThatDoesNotDecodeIsNamedWhereItCanBe(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "timeouts: {soon: hunter2}\n")
	_, err := Load[ownTextKeys](t.Context(), WithFile(file))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `'timeouts["soon"]' time: invalid duration`)
	assert.NotContains(t, err.Error(), "hunter2")

	configtest.WriteFile(t, file, "readers: {\"\": hunter2}\n")
	_, err = Load[readOnlyKeys](t.Context(), WithFile(file))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "'readers' cannot be decoded into map[config.readOnlyKey]string: an entry's key or value does not decode")
	assert.NotContains(t, err.Error(), "hunter2")
}

type unkeyedTarget struct{ Name string }

type unkeyedBase struct {
	Note string `config:"-"`
}

type unkeyedSection struct {
	unkeyedBase `config:",squash"`
	Host        string         `config:"host"`
	Hook        string         `config:"-"`
	Target      *unkeyedTarget `config:"-"`
	Call        func() string  `config:"-"`
}

type unkeyedConfig struct {
	Section unkeyedSection            `config:"section"`
	Ptr     *unkeyedSection           `config:"ptr"`
	ByName  map[string]unkeyedSection `config:"by_name"`
	ByPort  map[int]unkeyedSection    `config:"by_port"`
	List    []unkeyedSection          `config:"list"`
}

// unkeyedOf is a section whose every field, keyed or not, names host.
func unkeyedOf(host string) unkeyedSection {
	section := unkeyedSection{
		unkeyedBase: unkeyedBase{Note: "note " + host}, Host: host, Hook: "hook " + host,
		Target: &unkeyedTarget{Name: "target " + host}, Call: func() string {
			s := "call " + host
			return s
		},
	}
	return section
}

// assertUnkeyedKept asserts got holds want's config:"-" fields and host.
func assertUnkeyedKept(t *testing.T, want, got unkeyedSection, host string) {
	t.Helper()
	assert.Equal(t, host, got.Host)
	assert.Equal(t, want.Note, got.Note)
	assert.Equal(t, want.Hook, got.Hook)
	assert.Equal(t, want.Target, got.Target)
	require.NotNil(t, got.Call)
	assert.Equal(t, want.Call(), got.Call())
}

// A typed section's exported config:"-" fields, which no key reaches, keep
// what the source that set the section holds, copied: alone, behind a
// pointer, in a map or a list, and through a squashed struct. A higher
// source that sets keys inside the section keeps them; one that replaces
// the section, or what holds it, drops them with the section's keys.
func TestSources_TypedSectionKeepsItsUnkeyedFields(t *testing.T) {
	section, kept := unkeyedOf, assertUnkeyedKept
	defaults := WithDefaults(map[string]any{
		"section": section("a"),
		"ptr":     new(section("b")),
		"by_name": map[string]unkeyedSection{"c": section("c")},
		"by_port": map[int]unkeyedSection{80: section("d")},
		"list":    []unkeyedSection{section("e")},
	})

	got, err := Load[unkeyedConfig](t.Context(), defaults)
	require.NoError(t, err)
	kept(t, section("a"), got.Section, "a")
	require.NotNil(t, got.Ptr)
	kept(t, section("b"), *got.Ptr, "b")
	kept(t, section("c"), got.ByName["c"], "c")
	kept(t, section("d"), got.ByPort[80], "d")
	require.Len(t, got.List, 1)
	kept(t, section("e"), got.List[0], "e")

	got.Section.Target.Name = "changed"
	again, err := Load[unkeyedConfig](t.Context(), defaults)
	require.NoError(t, err)
	assert.Equal(t, "target a", again.Section.Target.Name, "each load gets its own copy")

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "section: {host: f}\nptr: {host: f}\nby_name: {c: {host: f}}\nby_port: {80: {host: f}}\n")
	got, err = Load[unkeyedConfig](t.Context(), defaults, WithFile(file))
	require.NoError(t, err)
	kept(t, section("a"), got.Section, "f")
	kept(t, section("b"), *got.Ptr, "f")
	kept(t, section("c"), got.ByName["c"], "f")
	kept(t, section("d"), got.ByPort[80], "f")

	configtest.WriteFile(t, file, "section: null\nby_name: {c: null}\nlist: [{host: f}]\n")
	got, err = Load[unkeyedConfig](t.Context(), defaults, WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, unkeyedSection{}, got.Section, "a section replaced keeps nothing of it")
	assert.Equal(t, unkeyedSection{}, got.ByName["c"])
	assert.Equal(t, []unkeyedSection{{Host: "f"}}, got.List, "a list replaced keeps nothing of its elements")
	kept(t, section("d"), got.ByPort[80], "d")
}

type checkedSection struct {
	Host string `config:"host" validate:"hostname"`
	Hook string `config:"-"`
}

type checkedOuter struct {
	Inner checkedSection `config:"inner"`
	Port  int            `config:"port" validate:"max=100"`
}

type checkedUnkeyedConfig struct {
	Section checkedSection `config:"section"`
	Outer   checkedOuter   `config:"outer"`
}

// A provider's typed section keeps its config:"-" fields as a default's does:
// a higher file setting one key inside it keeps them, and a higher
// provider's typed section replaces them with its own.
func TestSources_ProviderTypedSectionKeepsItsUnkeyedFields(t *testing.T) {
	provider := func(host string) configtest.MapSource {
		source := configtest.MapSource{"section": unkeyedOf(host), "by_name": map[string]unkeyedSection{"c": unkeyedOf(host)}}
		return source
	}
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "section: {host: f}\nby_name: {c: {host: f}}\n")
	got, err := Load[unkeyedConfig](t.Context(), WithBaseProvider(provider("p"), nil), WithFile(file))
	require.NoError(t, err)
	assertUnkeyedKept(t, unkeyedOf("p"), got.Section, "f")
	assertUnkeyedKept(t, unkeyedOf("p"), got.ByName["c"], "f")

	got, err = Load[unkeyedConfig](t.Context(), WithDefaults(map[string]any{"section": unkeyedOf("d")}), WithOverrideProvider(provider("o"), nil))
	require.NoError(t, err)
	assertUnkeyedKept(t, unkeyedOf("o"), got.Section, "o")
}

// Under WithInvalidEntries a provider's tree is rebuilt from the entries the
// filter keeps, and a typed section is one entry: kept, its config:"-"
// fields apply, also beneath a key of a higher file and beside an entry the
// filter withholds; withheld, they do not, and the section beneath it stays
// in force with its own.
func TestSources_WithheldEntriesKeepUnkeyedFieldsOfTheSectionsKept(t *testing.T) {
	defaults := WithDefaults(map[string]any{
		"section": checkedSection{Host: "d.example", Hook: "default"},
		"outer":   map[string]any{"inner": checkedSection{Host: "d.example", Hook: "default inner"}},
	})
	load := func(t *testing.T, data configtest.MapSource, opts ...Option) (*checkedUnkeyedConfig, []KeyError) {
		t.Helper()
		var rejected []KeyError
		got, err := Load[checkedUnkeyedConfig](t.Context(), append([]Option{defaults,
			WithBaseProvider(data, nil, WithInvalidEntries(func(_ context.Context, entries []KeyError) error {
				rejected = entries
				return nil
			}))}, opts...)...)
		require.NoError(t, err)
		return got, rejected
	}
	t.Run("kept, a higher file sets a key inside it", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "config.yaml")
		configtest.WriteFile(t, file, "section: {host: f.example}\n")
		got, rejected := load(t, configtest.MapSource{"section": checkedSection{Host: "p.example", Hook: "provider"}}, WithFile(file))
		assert.Empty(t, rejected)
		assert.Equal(t, checkedSection{Host: "f.example", Hook: "provider"}, got.Section)
	})
	t.Run("kept beside a withheld entry", func(t *testing.T) {
		got, rejected := load(t, configtest.MapSource{"outer": map[string]any{"inner": checkedSection{Host: "p.example", Hook: "provider inner"}, "port": 500}})
		require.Len(t, rejected, 1)
		assert.Equal(t, "outer.port", rejected[0].Key)
		assert.Equal(t, checkedOuter{Inner: checkedSection{Host: "p.example", Hook: "provider inner"}}, got.Outer)
	})
	t.Run("withheld", func(t *testing.T) {
		got, rejected := load(t, configtest.MapSource{"section": checkedSection{Host: "not a host!", Hook: "invalid"}})
		require.Len(t, rejected, 1)
		assert.Equal(t, "section", rejected[0].Key)
		assert.Equal(t, checkedSection{Host: "d.example", Hook: "default"}, got.Section)
	})
}

// A higher source adds and changes entries of a typed default map but
// removes none; the documented ways to narrow one hold.
func TestSources_NarrowingATypedDefaultMap(t *testing.T) {
	type cfg struct {
		Origins map[string]bool `config:"origins"`
		List    []string        `config:"list"`
	}
	defaults := WithDefaults(map[string]any{"origins": map[string]bool{"*": true}, "list": []string{"*"}})
	load := func(t *testing.T, bodies ...string) *cfg {
		t.Helper()
		dir := t.TempDir()
		var files []string
		for i, body := range bodies {
			f := filepath.Join(dir, fmt.Sprintf("%d.yaml", i))
			configtest.WriteFile(t, f, body)
			files = append(files, f)
		}
		got, err := Load[cfg](t.Context(), defaults, WithFiles(files...))
		require.NoError(t, err)
		return got
	}
	t.Run("an entry merges", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"*": true, "example.com": true}, load(t, "origins: {example.com: true}\n").Origins)
	})
	t.Run("null keeps the key at its zero value", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"*": false, "example.com": true}, load(t, "origins: {'*': null, example.com: true}\n").Origins)
	})
	t.Run("a list replaces whole", func(t *testing.T) {
		assert.Equal(t, []string{"example.com"}, load(t, "list: [example.com]\n").List)
	})
	t.Run("null beneath a narrowed map", func(t *testing.T) {
		assert.Equal(t, map[string]bool{"example.com": true}, load(t, "origins: null\n", "origins: {example.com: true}\n").Origins)
	})
}

// A stored entry whose value is a typed section keeps the section's
// config:"-" fields as a provider's does, under a higher file's key too.
func TestSources_EntryTypedSectionKeepsItsUnkeyedFields(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "section: {host: f}\n")
	stored := WithBaseEntries(func(context.Context) (map[string]any, error) {
		entries := map[string]any{"section": unkeyedOf("e"), `by_name["c"]`: unkeyedOf("e")}
		return entries, nil
	})
	got, err := Load[unkeyedConfig](t.Context(), stored, WithFile(file))
	require.NoError(t, err)
	assertUnkeyedKept(t, unkeyedOf("e"), got.Section, "f")
	assertUnkeyedKept(t, unkeyedOf("e"), got.ByName["c"], "e")
}

// startsOnRead is an empty provider that runs start as it is read.
type startsOnRead func()

func (s startsOnRead) Read() (map[string]any, error) { s(); return map[string]any{}, nil }
func (startsOnRead) ReadBytes() ([]byte, error) {
	err := errors.New("startsOnRead: use Read")
	return nil, err
}

// A typed section's config:"-" fields are copied as its source is read: a
// provider whose data changes once its read returns changes nothing in the
// config, and the load does not race with the change.
func TestSources_UnkeyedFieldsAreCopiedAsTheSourceIsRead(t *testing.T) {
	shared := &unkeyedSection{Host: "h", Hook: "hook h", Target: &unkeyedTarget{Name: "target h"}}
	stop, started, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	mutate := startsOnRead(func() {
		go func() {
			defer close(done)
			for i := 0; ; i++ {
				shared.Hook = fmt.Sprint("hook ", i)
				shared.Target.Name = fmt.Sprint("target ", i)
				if i == 0 {
					close(started)
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		}()
		<-started
	})
	got, err := Load[unkeyedConfig](t.Context(), WithBaseProvider(configtest.MapSource{"ptr": shared}, nil), WithBaseProvider(mutate, nil))
	close(stop)
	<-done
	require.NoError(t, err)
	require.NotNil(t, got.Ptr)
	assert.Equal(t, "hook h", got.Ptr.Hook)
	require.NotNil(t, got.Ptr.Target)
	assert.Equal(t, "target h", got.Ptr.Target.Name)
	assert.NotSame(t, shared.Target, got.Ptr.Target)
}

// A load reads every source before it merges any, so a WithInvalidEntries
// report runs once the last source is read.
func TestSources_EverySourceIsReadBeforeAnyMerges(t *testing.T) {
	var events []string
	reading := func(name string, data map[string]any) func(context.Context) (map[string]any, error) {
		reading := func(context.Context) (map[string]any, error) {
			events = append(events, "read "+name)
			return data, nil
		}
		return reading
	}
	above, err := NewMapProvider(reading("override", map[string]any{"name": "above"}), "")
	require.NoError(t, err)
	got, err := Load[cancelJudgedCfg](t.Context(),
		WithBaseEntries(reading("base", map[string]any{"port": 0, "name": "below"}), WithInvalidEntries(func(context.Context, []KeyError) error {
			events = append(events, "report base")
			return nil
		})),
		WithOverrideProvider(above, nil))
	require.NoError(t, err)
	assert.Equal(t, cancelJudgedCfg{Port: 5, Name: "above"}, *got)
	assert.Equal(t, []string{"read base", "read override", "report base"}, events)
}

type mergeServer struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

type mergeCfg struct {
	Labels  map[string]int `config:"labels"`
	Section mergeServer    `config:"section"`
}

type droppedTagEntry struct {
	Labels map[string]int `config:"labels" default:"a=1,b=2"`
}

func (c *droppedTagEntry) SetDefaults() { c.Labels = map[string]int{"c": 3} }

type namedDroppedTagEntry struct {
	Added   map[region]int `config:"added" default:"us=1"`
	Dropped map[region]int `config:"dropped" default:"us=1,eu=2"`
}

func (c *namedDroppedTagEntry) SetDefaults() {
	c.Added["ap"] = 3
	c.Dropped = map[region]int{"ap": 3}
}

// What a higher source sets key by key merges into a typed map or section
// beneath it; a typed value, or a variable that sets the whole map, replaces
// it whole. A Defaulter's string-keyed map that drops an entry its tag sets
// replaces the tag's map, and a higher source then merges into it.
func TestSources_WhatMergesIntoATypedMapOrSection(t *testing.T) {
	defaults := WithDefaults(map[string]any{
		"labels":  map[string]int{"a": 1},
		"section": mergeServer{Host: "h", Port: 1},
	})
	env := func(vars ...string) []Option {
		opts := []Option{WithEnvPrefix("APP"), WithEnviron(func() []string { return vars })}
		return opts
	}
	for _, tc := range []struct {
		name    string
		opts    []Option
		labels  map[string]int
		section mergeServer
	}{
		{"variables naming keys merge", env("APP_LABELS_D=4", "APP_SECTION_PORT=9"),
			map[string]int{"a": 1, "d": 4}, mergeServer{Host: "h", Port: 9}},
		{"an override's map merges", []Option{WithOverrideProvider(configtest.MapSource{
			"labels": map[string]any{"d": 4}, "section": map[string]any{"port": 9},
		}, nil)}, map[string]int{"a": 1, "d": 4}, mergeServer{Host: "h", Port: 9}},
		{"a variable setting the whole map replaces it", env("APP_LABELS=d=4"),
			map[string]int{"d": 4}, mergeServer{Host: "h", Port: 1}},
		{"an override's typed values replace them", []Option{WithOverrideProvider(configtest.MapSource{
			"labels": map[string]int{"d": 4}, "section": mergeServer{Port: 9},
		}, nil)}, map[string]int{"d": 4}, mergeServer{Port: 9}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Load[mergeCfg](t.Context(), append([]Option{defaults}, tc.opts...)...)
			require.NoError(t, err)
			assert.Equal(t, tc.labels, got.Labels)
			assert.Equal(t, tc.section, got.Section)
		})
	}

	file := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, file, "labels: {d: 4}\n")
	got, err := Load[droppedTagEntry](t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"c": 3}, got.Labels, "the Defaulter's map replaces the tag's")
	got, err = Load[droppedTagEntry](t.Context(), WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"c": 3, "d": 4}, got.Labels, "a file merges into it")

	// Keyed by a named type, the map a Defaulter only adds to still merges
	// entry by entry; one that drops a tag's entry keeps its own keys.
	configtest.WriteFile(t, file, "added: {sa: 4}\ndropped: {sa: 4}\n")
	named, err := Load[namedDroppedTagEntry](t.Context(), WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, map[region]int{"us": 1, "ap": 3, "sa": 4}, named.Added)
	assert.Equal(t, map[region]int{"sa": 4}, named.Dropped, "a file replaces it whole")
}
