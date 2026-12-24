package config

import (
	"context"
	"io/fs"
	"log/slog"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

type numberTextConfig struct {
	Port    int           `config:"port"`
	Small   int8          `config:"small"`
	Workers uint16        `config:"workers"`
	Limit   *int          `config:"limit"`
	Ports   []int         `config:"ports"`
	Ratio   float64       `config:"ratio"`
	Share   float32       `config:"share"`
	Ratios  []float64     `config:"ratios"`
	Debug   bool          `config:"debug"`
	Timeout time.Duration `config:"timeout"`
	Level   slog.Level    `config:"level"`
	Mode    fs.FileMode   `config:"mode"`
	Any     any           `config:"any"`
	Pin     int           `config:"pin" sensitive:"true"`

	ByMode map[fs.FileMode]string `config:"by_mode"`
}

// textSources loads key set to text by each kind of source that holds text.
func textSources(t *testing.T, key, text string) map[string]func() (*numberTextConfig, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, key+": '"+text+"'\n")
	variable := map[string]string{"port": "APP_PORT", "small": "APP_SMALL", "workers": "APP_WORKERS", "limit": "APP_LIMIT", "ports": "APP_PORTS", "ratio": "APP_RATIO", "share": "APP_SHARE", "mode": "APP_MODE"}[key]
	require.NotEmpty(t, variable, key)
	sources := map[string]func() (*numberTextConfig, error){
		"variable": func() (*numberTextConfig, error) {
			vars := []string{variable + "=" + text}
			cfg, err := Load[numberTextConfig](t.Context(), WithEnvPrefix("APP"), WithEnviron(func() []string { return vars }))
			return cfg, err
		},
		"file": func() (*numberTextConfig, error) {
			cfg, err := Load[numberTextConfig](t.Context(), WithFile(file))
			return cfg, err
		},
		"provider": func() (*numberTextConfig, error) {
			cfg, err := Load[numberTextConfig](t.Context(), WithOverrideProvider(configtest.MapSource{key: text}, nil))
			return cfg, err
		},
		"stored entry": func() (*numberTextConfig, error) {
			cfg, err := Load[numberTextConfig](t.Context(), WithOverrideEntries(configtest.ReadEntries(map[string]any{key: text})))
			return cfg, err
		},
	}
	return sources
}

// The field's type reads integer text, whatever source holds it: decimal
// for an integer, octal for a file mode, and any base a prefix names.
func TestLoad_IntegerTextIsReadByItsField(t *testing.T) {
	limit := 10
	for _, tt := range []struct {
		key, text string
		want      numberTextConfig
	}{
		{"port", "8081", numberTextConfig{Port: 8081}},
		{"port", "010", numberTextConfig{Port: 10}},
		{"port", "0080", numberTextConfig{Port: 80}},
		{"port", "-010", numberTextConfig{Port: -10}},
		{"port", "+010", numberTextConfig{Port: 10}},
		{"port", "0", numberTextConfig{}},
		{"port", "000", numberTextConfig{}},
		{"port", "0x10", numberTextConfig{Port: 16}},
		{"port", "0o10", numberTextConfig{Port: 8}},
		{"port", "0b101", numberTextConfig{Port: 5}},
		{"port", "1_000", numberTextConfig{Port: 1000}},
		{"port", "0_010", numberTextConfig{Port: 10}},
		{"port", "-7", numberTextConfig{Port: -7}},
		{"small", "0127", numberTextConfig{Small: 127}},
		{"workers", "0100", numberTextConfig{Workers: 100}},
		{"limit", "010", numberTextConfig{Limit: &limit}},
		{"ports", "010,0x10", numberTextConfig{Ports: []int{10, 16}}},
		{"mode", "644", numberTextConfig{Mode: 0o644}},
		{"mode", "0644", numberTextConfig{Mode: 0o644}},
		{"mode", "0o644", numberTextConfig{Mode: 0o644}},
		{"mode", "0x1a4", numberTextConfig{Mode: 0o644}},
		{"mode", "0", numberTextConfig{}},
	} {
		for source, load := range textSources(t, tt.key, tt.text) {
			t.Run(tt.key+"="+tt.text+" from a "+source, func(t *testing.T) {
				got, err := load()
				require.NoError(t, err)
				assert.Equal(t, tt.want, *got)
			})
		}
	}
}

// A default tag's text is read by the same rules.
func TestLoad_DefaultTextIsReadByItsField(t *testing.T) {
	type cfg struct {
		Port int         `config:"port" default:"0080"`
		Mode fs.FileMode `config:"mode" default:"644"`
	}
	got, err := Load[cfg](t.Context())
	require.NoError(t, err)
	assert.Equal(t, cfg{Port: 80, Mode: 0o644}, *got)

	type empty struct {
		Port int `config:"port" default:""`
	}
	_, err = Load[empty](t.Context())
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorContains(t, err, "'port' cannot parse value as 'int': empty text")

	type infinite struct {
		Ratio float64 `config:"ratio" default:"inf"`
	}
	_, err = Load[infinite](t.Context())
	require.ErrorIs(t, err, ErrValidation)
	assert.ErrorContains(t, err, "'ratio' cannot parse value as 'float64': not a finite number")
}

// Text that is no value of its field's type fails the load, naming the key
// and quoting nothing.
func TestLoad_NumberTextRefused(t *testing.T) {
	for _, tt := range []struct{ key, text, want string }{
		{"port", "0x", "'port' cannot parse value as 'int': strconv.ParseInt: invalid syntax"},
		{"port", "0_", "'port' cannot parse value as 'int': strconv.ParseInt: invalid syntax"},
		{"port", "00x10", "'port' cannot parse value as 'int': strconv.ParseInt: invalid syntax"},
		{"port", "080.5", "'port' cannot parse value as 'int': strconv.ParseInt: invalid syntax"},
		{"small", "300", "'small' cannot parse value as 'int8': strconv.ParseInt: value out of range"},
		{"small", "0128", "'small' cannot parse value as 'int8': strconv.ParseInt: value out of range"},
		{"workers", "-010", "'workers' cannot parse value as 'uint16': strconv.ParseUint: invalid syntax"},
		{"mode", "888", "'mode' cannot parse value as 'fs.FileMode': strconv.ParseUint: invalid syntax"},
		{"mode", "-644", "'mode' cannot parse value as 'fs.FileMode': strconv.ParseUint: invalid syntax"},
		{"ratio", "NaN", "'ratio' cannot parse value as 'float64': not a finite number"},
		{"ratio", "Inf", "'ratio' cannot parse value as 'float64': not a finite number"},
		{"ratio", "+Inf", "'ratio' cannot parse value as 'float64': not a finite number"},
		{"ratio", "-infinity", "'ratio' cannot parse value as 'float64': not a finite number"},
		{"share", "nan", "'share' cannot parse value as 'float32': not a finite number"},
		{"ratio", "1e400", "'ratio' cannot parse value as 'float64': strconv.ParseFloat: value out of range"},
	} {
		for source, load := range textSources(t, tt.key, tt.text) {
			t.Run(tt.key+"="+tt.text+" from a "+source, func(t *testing.T) {
				_, err := load()
				require.ErrorIs(t, err, ErrValidation)
				assert.ErrorContains(t, err, tt.want)
			})
		}
	}
}

// Empty text from a source other than a variable is no number, bool or
// duration.
func TestLoad_EmptyTextIsRefused(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	for key, want := range map[string]string{
		"port":    "'port' cannot parse value as 'int': empty text",
		"workers": "'workers' cannot parse value as 'uint16': empty text",
		"limit":   "'limit' cannot parse value as 'int': empty text",
		"ratio":   "'ratio' cannot parse value as 'float64': empty text",
		"debug":   "'debug' cannot parse value as 'bool': empty text",
		"mode":    "'mode' cannot parse value as 'fs.FileMode': empty text",
		"timeout": "'timeout' time: invalid duration",
		"pin":     "'pin' cannot be decoded into int (the value is sensitive and not shown)",
	} {
		t.Run(key, func(t *testing.T) {
			configtest.WriteFile(t, file, key+": \"\"\n")
			_, err := Load[numberTextConfig](t.Context(), WithFile(file))
			require.ErrorIs(t, err, ErrValidation)
			assert.ErrorContains(t, err, want)
		})
	}
	configtest.WriteFile(t, file, "ports: [1, \"\"]\n")
	_, err := Load[numberTextConfig](t.Context(), WithFile(file))
	assert.ErrorContains(t, err, "'ports[1]' cannot parse value as 'int': empty text")
}

// Text behind a pointer, or of a named string type, is text.
func TestLoad_NumberTextIsReadHoweverItIsHeld(t *testing.T) {
	type name string
	text := "010"
	for _, value := range []any{&text, name(text)} {
		got, err := Load[numberTextConfig](t.Context(), WithOverrideProvider(configtest.MapSource{"port": value}, nil))
		require.NoError(t, err)
		assert.Equal(t, 10, got.Port, "%T", value)
	}
}

// A number a source holds as a number is not text: it loads as it is. So
// does text bound for a type that reads its own.
func TestLoad_TypedNumbersAreNotText(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "port: 0x10\nmode: 0644\nlevel: warn\nany: .inf\n")
	got, err := Load[numberTextConfig](t.Context(), WithFile(file), WithOverrideProvider(configtest.MapSource{"small": 8, "limit": 420}, nil))
	require.NoError(t, err)
	limit := 420
	assert.Equal(t, numberTextConfig{Port: 16, Mode: 0o644, Level: slog.LevelWarn, Any: math.Inf(1), Small: 8, Limit: &limit}, *got)
}

// No source sets a float to NaN or an infinity, however it is held; the
// failure names the source and the key.
func TestLoad_NonFiniteFloatIsRefused(t *testing.T) {
	file := filepath.Join(t.TempDir(), "c.yaml")
	for body, key := range map[string]string{
		"ratio: .nan\n":         "ratio",
		"ratio: .inf\n":         "ratio",
		"share: -.inf\n":        "share",
		"ratios: [0.5, .inf]\n": "ratios[1]",
	} {
		t.Run(body, func(t *testing.T) {
			configtest.WriteFile(t, file, body)
			_, err := Load[numberTextConfig](t.Context(), WithFile(file))
			require.ErrorIs(t, err, ErrValidation)
			require.ErrorContains(t, err, "loading config file "+file)
			assert.ErrorContains(t, err, "floats that are not finite numbers: "+key)
		})
	}

	infinite := configtest.MapSource{"ratio": math.Inf(1), "port": 81}
	_, err := Load[numberTextConfig](t.Context(), WithBaseProvider(infinite, nil))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorContains(t, err, "loading base provider 0: configuration validation failed: floats that are not finite numbers: ratio")

	_, err = Load[numberTextConfig](t.Context(), WithDefaults(map[string]any{"ratio": math.Inf(1)}))
	require.ErrorIs(t, err, ErrValidation)
	require.ErrorContains(t, err, "floats that are not finite numbers: ratio")

	var rejected []KeyError
	got, err := Load[numberTextConfig](t.Context(), WithBaseProvider(infinite, nil,
		WithInvalidEntries(func(_ context.Context, entries []KeyError) error { rejected = entries; return nil })))
	require.NoError(t, err)
	assert.Equal(t, numberTextConfig{Port: 81}, *got)
	if assert.Len(t, rejected, 1) {
		assert.Equal(t, "ratio", rejected[0].Key)
		assert.ErrorContains(t, &rejected[0], "floats that are not finite numbers: ratio")
	}

	_, err = DecodeKey[numberTextConfig](t.Context(), "ratio", math.NaN())
	require.ErrorIs(t, err, ErrValidation)
	assert.ErrorContains(t, err, "floats that are not finite numbers: ratio")
}

type infiniteDefault struct {
	Ratio float64 `config:"ratio"`
	Port  int     `config:"port"`
}

func (c *infiniteDefault) SetDefaults() { c.Ratio = math.Inf(1) }

// An infinity the program's own code sets is not a source's: a Defaulter
// may mean "no limit" by it, and a running config holding one takes edits.
func TestLoad_CodeMaySetAnInfinity(t *testing.T) {
	got, err := Load[infiniteDefault](t.Context(), WithBaseProvider(configtest.MapSource{"port": 1}, nil))
	require.NoError(t, err)
	assert.Equal(t, infiniteDefault{Ratio: math.Inf(1), Port: 1}, *got)

	edited, err := DecodeEdits(t.Context(), got, map[string]any{"port": 2})
	require.NoError(t, err)
	assert.Equal(t, infiniteDefault{Ratio: math.Inf(1), Port: 2}, *edited)
}

// A map key's text is a source's text: a file mode's is octal, written and
// read.
func TestMapKeys_FileModeTextIsOctal(t *testing.T) {
	for _, key := range []string{`by_mode["644"]`, `by_mode["0644"]`, `by_mode["0o644"]`} {
		got, err := CanonicalKey[numberTextConfig](key)
		require.NoError(t, err, key)
		assert.Equal(t, `by_mode["0644"]`, got)
	}
	file := filepath.Join(t.TempDir(), "c.yaml")
	configtest.WriteFile(t, file, "by_mode: {\"644\": x}\n")
	got, err := Load[numberTextConfig](t.Context(), WithFile(file))
	require.NoError(t, err)
	assert.Equal(t, map[fs.FileMode]string{0o644: "x"}, got.ByMode)
}
