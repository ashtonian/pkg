package config

import (
	"context"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// loadYAML loads T from a file holding body.
func loadYAML[T any](t *testing.T, body string, opts ...Option) (*T, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, body)
	opts = append(opts, WithFile(file))
	cfg, err := Load[T](t.Context(), opts...)
	return cfg, err
}

// An integer in a YAML file is read by its field's type, with quotes and
// without.
func TestLoad_YAMLIntegerIsReadByItsField(t *testing.T) {
	limit := 10
	for _, tt := range []struct {
		body string
		want numberTextConfig
	}{
		{"port: 8081", numberTextConfig{Port: 8081}},
		{"port: 010", numberTextConfig{Port: 10}},
		{"port: 0080", numberTextConfig{Port: 80}},
		{"port: -010", numberTextConfig{Port: -10}},
		{"port: +010", numberTextConfig{Port: 10}},
		{"port: 0", numberTextConfig{}},
		{"port: 0x10", numberTextConfig{Port: 16}},
		{"port: 0o10", numberTextConfig{Port: 8}},
		{"port: 0b101", numberTextConfig{Port: 5}},
		{"port: 1_000", numberTextConfig{Port: 1000}},
		{"port: 0__10", numberTextConfig{Port: 10}},
		{"port: !!int 010", numberTextConfig{Port: 10}},
		{"port: &p 010\nany: *p", numberTextConfig{Port: 10, Any: 8}},
		{"small: 0127", numberTextConfig{Small: 127}},
		{"workers: 0100", numberTextConfig{Workers: 100}},
		{"limit: 010", numberTextConfig{Limit: &limit}},
		{"ports: [010, 0x10]", numberTextConfig{Ports: []int{10, 16}}},
		{"ports: 010", numberTextConfig{Ports: []int{10}}},
		{"ratio: 010", numberTextConfig{Ratio: 10}},
		{"ratio: 0.5", numberTextConfig{Ratio: 0.5}},
		{"ratio: 100000000000000000000", numberTextConfig{Ratio: 1e20}},
		{"share: 0080", numberTextConfig{Share: 80}},
		{"ratios: [010, 1.5]", numberTextConfig{Ratios: []float64{10, 1.5}}},
		{"mode: 644", numberTextConfig{Mode: 0o644}},
		{"mode: 0644", numberTextConfig{Mode: 0o644}},
		{"mode: 0o644", numberTextConfig{Mode: 0o644}},
		{"mode: 0x1a4", numberTextConfig{Mode: 0o644}},
		{"mode: 420", numberTextConfig{Mode: 0o420}},
	} {
		t.Run(tt.body, func(t *testing.T) {
			got, err := loadYAML[numberTextConfig](t, tt.body+"\n")
			require.NoError(t, err)
			assert.Equal(t, tt.want, *got)
		})
	}
}

func TestLoad_YAMLIntegerItsFieldRefuses(t *testing.T) {
	type text struct {
		Name string `config:"name"`
	}
	for _, body := range []string{"mode: 800", "mode: 0800", "mode: -644", "small: 0300", "workers: -010", "port: 100000000000000000000", "timeout: 010", "pin: 0x1ffffffffffffffff"} {
		t.Run(body, func(t *testing.T) {
			_, err := loadYAML[numberTextConfig](t, body+"\n")
			require.ErrorIs(t, err, ErrValidation)
		})
	}
	_, err := loadYAML[text](t, "name: 010\n")
	require.ErrorIs(t, err, ErrValidation)
}

// selfDecoded keeps the input it is decoded from.
type selfDecoded struct{ got any }

func (s *selfDecoded) UnmarshalMapstructure(in any) error {
	s.got = in
	return nil
}

// Where no field's type reads an integer, it is the number YAML makes of it.
func TestLoad_UntypedYAMLIntegerIsYAMLs(t *testing.T) {
	type section struct {
		Port int `config:"port"`
	}
	type cfg struct {
		Any     any            `config:"any"`
		Map     map[string]any `config:"map"`
		List    []any          `config:"list"`
		Self    selfDecoded    `config:"self"`
		Section section        `config:"section"`
		Rest    map[string]any `config:",remain"`
	}
	const tree = "{a: 010, b: 0x10, c: 0080, d: 1.5, e: text, f: [010, {g: 010}], h: null, i: 8080}"
	want := map[string]any{"a": 8, "b": 16, "c": 80.0, "d": 1.5, "e": "text", "f": []any{8, map[string]any{"g": 8}}, "h": nil, "i": 8080}

	got, err := loadYAML[cfg](t, "any: "+tree+"\nmap: "+tree+"\nlist: [010, "+tree+"]\nself: "+tree+"\nother: "+tree+"\nsection: {port: 010}\n")
	require.NoError(t, err)
	assert.Equal(t, cfg{
		Any: want, Map: want, List: []any{8, want}, Self: selfDecoded{got: want},
		Section: section{Port: 10}, Rest: map[string]any{"other": want},
	}, *got)
}

// A decode hook sees plain values, never what carries an integer's text.
func TestLoad_DecodeHookSeesPlainYAMLNumbers(t *testing.T) {
	durationType := reflect.TypeFor[time.Duration]()
	seconds := func(_, to reflect.Type, data any) (any, error) {
		n, ok := data.(int)
		if ok && to == durationType {
			d := time.Duration(n) * time.Second
			return d, nil
		}
		return data, nil
	}
	got, err := loadYAML[numberTextConfig](t, "timeout: 30\nport: 010\n", WithDecodeHook(seconds))
	require.NoError(t, err)
	assert.Equal(t, numberTextConfig{Timeout: 30 * time.Second, Port: 10}, *got)
}

// A provider's entries, judged one by one, are read as a file's are.
func TestLoad_YAMLIntegerInAWithheldProvider(t *testing.T) {
	var withheld []string
	got, err := Load[numberTextConfig](t.Context(),
		WithOverrideProvider(configtest.RawBytes("port: 010\nmode: 800\nany: {a: 010}\nports: [010]\nother: 010\n"), YAMLParser(),
			WithInvalidEntries(func(_ context.Context, refused []KeyError) error {
				for i := range refused {
					withheld = append(withheld, refused[i].Key)
				}
				return nil
			})),
		WithAllowUnknownKeys())
	require.NoError(t, err)
	assert.Equal(t, numberTextConfig{Port: 10, Any: map[string]any{"a": 8}, Ports: []int{10}}, *got)
	assert.Equal(t, []string{"mode"}, withheld)
}

// YAMLParser reads a provider's bytes, and files of another suffix, as a .yaml
// file is read. Called directly, it returns plain numbers.
func TestYAMLParser_ReadsAsAFileIsRead(t *testing.T) {
	const body = "port: 010\nmode: 644\nany: {010: 010}\nratio:\n"
	want := numberTextConfig{Port: 10, Mode: 0o644, Any: map[string]any{"010": 8}, Ratio: 0.5}
	file := filepath.Join(t.TempDir(), "c.conf")
	configtest.WriteFile(t, file, body)
	for name, source := range map[string]Option{
		"base provider":     WithBaseProvider(configtest.RawBytes(body), YAMLParser()),
		"override provider": WithOverrideProvider(configtest.RawBytes(body), YAMLParser()),
		"file":              WithFile(file),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[numberTextConfig](t.Context(), WithDefaults(map[string]any{"ratio": 0.5}), WithFileParser(".conf", YAMLParser()), source)
			require.NoError(t, err)
			assert.Equal(t, want, *got)
		})
	}

	tree, err := YAMLParser().Unmarshal([]byte(body))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"port": 8, "mode": 644, "any": map[string]any{"010": 8}}, tree)
	empty, err := YAMLParser().Unmarshal(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	_, err = YAMLParser().Unmarshal([]byte("port: 1\nport: 2\n"))
	require.Error(t, err)
}

// A mapping's key is the text the file writes, read by the map's key type.
func TestLoad_YAMLKeyIsItsText(t *testing.T) {
	type cfg struct {
		Names  map[string]string      `config:"names"`
		Ports  map[int]string         `config:"ports"`
		Modes  map[fs.FileMode]string `config:"modes"`
		Ratios map[float64]string     `config:"ratios"`
		Times  map[time.Time]string   `config:"times"`
		Any    any                    `config:"any"`
	}
	for _, tt := range []struct {
		body string
		want cfg
	}{
		{"names: {80: a, 010: b, 8: c, 0x10: d, 1_000: e}", cfg{Names: map[string]string{"80": "a", "010": "b", "8": "c", "0x10": "d", "1_000": "e"}}},
		{"names: {1.10: a, 2026-01-02: b, True: c, yes: d, null: e, .inf: f, ~: g}", cfg{Names: map[string]string{"1.10": "a", "2026-01-02": "b", "True": "c", "yes": "d", "null": "e", ".inf": "f", "~": "g"}}},
		{"names: {<<: {010: a, 1.10: b}, 010: c}", cfg{Names: map[string]string{"010": "c", "1.10": "b"}}},
		{"names: {&k 010: a}\nany: *k", cfg{Names: map[string]string{"010": "a"}, Any: 8}},
		{"any: &v 010\nnames: {*v : a}", cfg{Names: map[string]string{"010": "a"}, Any: 8}},
		{"any: {010: a, b: {1.10: c}}", cfg{Any: map[string]any{"010": "a", "b": map[string]any{"1.10": "c"}}}},
		{"ports: {010: a, 0x10: b, 8: c}", cfg{Ports: map[int]string{10: "a", 16: "b", 8: "c"}}},
		{"modes: {644: a, 0755: b}", cfg{Modes: map[fs.FileMode]string{0o644: "a", 0o755: "b"}}},
		{"ratios: {1.10: a, 2: b}", cfg{Ratios: map[float64]string{1.1: "a", 2: "b"}}},
		{"times: {2026-01-02T03:04:05Z: a}", cfg{Times: map[time.Time]string{time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC): "a"}}},
	} {
		t.Run(tt.body, func(t *testing.T) {
			got, err := loadYAML[cfg](t, tt.body+"\n")
			require.NoError(t, err)
			assert.Equal(t, tt.want, *got)
		})
	}

	_, err := loadYAML[cfg](t, "ports: {16: a, 0x10: b}\n")
	require.Error(t, err, "two spellings of one key")
}
