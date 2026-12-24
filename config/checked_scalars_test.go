package config

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

// narrow is an integer type of a config's own.
type narrow int8

type scalarFields struct {
	Small   int8            `config:"small"`
	Wide    int64           `config:"wide"`
	U16     uint16          `config:"u16"`
	U64     uint64          `config:"u64"`
	Port    int             `config:"port" default:"8080"`
	Ratio   float64         `config:"ratio"`
	Ratio32 float32         `config:"ratio32"`
	Timeout time.Duration   `config:"timeout" default:"30s"`
	Debug   bool            `config:"debug"`
	Name    string          `config:"name"`
	Named   narrow          `config:"named"`
	Maybe   *int8           `config:"maybe"`
	Ports   []uint16        `config:"ports"`
	Limits  map[string]int8 `config:"limits"`

	Labels map[string]string `config:"labels"`
	Tags   []string          `config:"tags"`
	Raw    json.Number       `config:"raw"`
}

// loadsOf loads {key: value} from every kind of source that holds typed
// values: literal is the value as YAML and JSON both write it.
func loadsOf(key, literal string, value any) map[string]func(*testing.T) (*scalarFields, error) {
	fromFile := func(name string) func(*testing.T) (*scalarFields, error) {
		load := func(t *testing.T) (*scalarFields, error) {
			t.Helper()
			path := filepath.Join(t.TempDir(), name)
			configtest.WriteFile(t, path, fmt.Sprintf(`{"%s": %s}`, key, literal))
			got, err := Load[scalarFields](t.Context(), WithRequiredFile(path))
			return got, err
		}
		return load
	}
	loads := map[string]func(*testing.T) (*scalarFields, error){
		"yaml file": fromFile("config.yaml"),
		"json file": fromFile("config.json"),
		"base provider": func(t *testing.T) (*scalarFields, error) {
			t.Helper()
			provider, err := NewMapProvider(func(context.Context) (map[string]any, error) {
				data := map[string]any{key: value}
				return data, nil
			}, "")
			require.NoError(t, err)
			got, err := Load[scalarFields](t.Context(), WithBaseProvider(provider, nil))
			return got, err
		},
		"decode": func(t *testing.T) (*scalarFields, error) {
			t.Helper()
			got, err := Decode[scalarFields](t.Context(), map[string]any{key: value})
			return got, err
		},
	}
	return loads
}

// A number or bool a field cannot hold fails the load, whichever source it
// comes from, naming the key, the field's type and the reason.
func TestLoad_ScalarsThatDoNotFitAreRefused(t *testing.T) {
	tests := []struct {
		name, key, literal string
		value              any
		want               string
	}{
		{"above int8", "small", "300", 300, `'small' does not decode into int8: 300 is out of range`},
		{"below int8", "small", "-129", -129, `'small' does not decode into int8: -129 is out of range`},
		{"negative into unsigned", "u16", "-1", -1, `'u16' does not decode into uint16: -1 is out of range`},
		{"above uint16", "u16", "70000", 70000, `'u16' does not decode into uint16: 70000 is out of range`},
		{"negative into uint64", "u64", "-1", -1, `'u64' does not decode into uint64: -1 is out of range`},
		{"uint64 above int64", "wide", "9223372036854775808", uint64(1) << 63, `'wide' does not decode into int64: 9223372036854775808 is out of range`},
		{"fraction into int", "port", "80.9", 80.9, `'port' does not decode into int: 80.9 is not a whole number`},
		{"float above int", "port", "1e30", 1e30, `'port' does not decode into int: 1e+30 is out of range`},
		{"float just above int64", "wide", "9223372036854775808.0", float64(1 << 63), `'wide' does not decode into int64: 9.223372036854776e+18 is out of range`},
		{"negative float into uint64", "u64", "-1.0", -1.0, `'u64' does not decode into uint64: -1 is out of range`},
		{"whole float above int8", "small", "300.0", 300.0, `'small' does not decode into int8: 300 is out of range`},
		{"integer no float64 holds", "ratio", "9007199254740993", 9007199254740993, `'ratio' does not decode into float64: 9007199254740993 cannot be held exactly`},
		{"integer no float32 holds", "ratio32", "16777217", 16777217, `'ratio32' does not decode into float32: 16777217 cannot be held exactly`},
		{"float above float32", "ratio32", "1e60", 1e60, `'ratio32' does not decode into float32: 1e+60 is out of range`},
		{"integer into duration", "timeout", "30", 30, `'timeout' does not decode into time.Duration: 30 has no unit; write a duration with one, such as "30s"`},
		{"float into duration", "timeout", "1.5", 1.5, `'timeout' does not decode into time.Duration: 1.5 has no unit; write a duration with one, such as "30s"`},
		{"zero into duration", "timeout", "0", 0, `'timeout' does not decode into time.Duration: 0 has no unit; write a duration with one, such as "30s"`},
		{"bool into duration", "timeout", "true", true, `'timeout' does not decode into time.Duration: true is a bool, not a duration`},
		{"bool into int", "port", "true", true, `'port' does not decode into int: true is a bool, not a number`},
		{"bool into float", "ratio", "false", false, `'ratio' does not decode into float64: false is a bool, not a number`},
		{"number into bool", "debug", "1", 1, `'debug' does not decode into bool: 1 is a number, not a bool; write true or false`},
		{"number into string", "name", "123", 123, `'name' does not decode into string: 123 is a number, not a string; quote it`},
		{"float into string", "name", "1.10", 1.10, `'name' does not decode into string: 1.1 is a number, not a string; quote it`},
		{"bool into string", "name", "true", true, `'name' does not decode into string: true is a bool, not a string; quote it`},
		{"number in a string list", "tags", `["a", 7]`, []any{"a", 7}, `'tags[1]' does not decode into string: 7 is a number, not a string; quote it`},
		{"bool in a string map", "labels", `{"canary": true}`, map[string]any{"canary": true}, `'labels["canary"]' does not decode into string: true is a bool, not a string; quote it`},
		{"bool into json.Number", "raw", "true", true, `'raw' does not decode into json.Number: true is a bool, not a number`},
		{"a type of the config's own", "named", "300", 300, `'named' does not decode into config.narrow: 300 is out of range`},
		{"through a pointer", "maybe", "300", 300, `'maybe' does not decode into int8: 300 is out of range`},
		{"a list's element", "ports", "[80, 70000]", []any{80, 70000}, `'ports[1]' does not decode into uint16: 70000 is out of range`},
		{"a map's entry", "limits", `{"a": 1, "b": 300}`, map[string]any{"a": 1, "b": 300}, `'limits["b"]' does not decode into int8: 300 is out of range`},
	}
	for _, tt := range tests {
		for source, load := range loadsOf(tt.key, tt.literal, tt.value) {
			t.Run(tt.name+"/"+source, func(t *testing.T) {
				_, err := load(t)
				require.ErrorIs(t, err, ErrValidation)
				assert.Contains(t, err.Error(), tt.want)
			})
		}
	}
}

// A number that fits its field loads as itself from every source, whatever
// number type the source holds it in, and text keeps its own parsing.
func TestLoad_ScalarsThatFitLoad(t *testing.T) {
	seven := int8(7)
	tests := []struct {
		name, key, literal string
		value              any
		set                func(*scalarFields)
	}{
		{"int8 bound", "small", "-128", -128, func(c *scalarFields) { c.Small = -128 }},
		{"uint16 bound", "u16", "65535", 65535, func(c *scalarFields) { c.U16 = math.MaxUint16 }},
		{"int64 bound", "wide", "9223372036854775807", int64(math.MaxInt64), func(c *scalarFields) { c.Wide = math.MaxInt64 }},
		{"uint64 bound", "u64", "18446744073709551615", uint64(math.MaxUint64), func(c *scalarFields) { c.U64 = math.MaxUint64 }},
		{"whole float into int", "port", "80.0", 80.0, func(c *scalarFields) { c.Port = 80 }},
		{"exponent into int", "port", "1e3", 1e3, func(c *scalarFields) { c.Port = 1000 }},
		{"integer into float", "ratio", "1", 1, func(c *scalarFields) { c.Ratio = 1 }},
		{"wide integer a float64 holds", "ratio", "9007199254740994", 9007199254740994, func(c *scalarFields) { c.Ratio = 9007199254740994 }},
		{"float rounded to float32", "ratio32", "0.1", 0.1, func(c *scalarFields) { c.Ratio32 = 0.1 }},
		{"float32 bound", "ratio32", "3.4028235e38", 3.4028235e38, func(c *scalarFields) { c.Ratio32 = math.MaxFloat32 }},
		{"bool", "debug", "true", true, func(c *scalarFields) { c.Debug = true }},
		{"quoted number", "port", `"8081"`, "8081", func(c *scalarFields) { c.Port = 8081 }},
		{"duration text", "timeout", `"90s"`, "90s", func(c *scalarFields) { c.Timeout = 90 * time.Second }},
		{"a type of the config's own", "named", "7", 7, func(c *scalarFields) { c.Named = 7 }},
		{"through a pointer", "maybe", "7", 7, func(c *scalarFields) { c.Maybe = &seven }},
		{"list", "ports", "[80, 443.0]", []any{80, 443.0}, func(c *scalarFields) { c.Ports = []uint16{80, 443} }},
		{"quoted digits into string", "name", `"1.10"`, "1.10", func(c *scalarFields) { c.Name = "1.10" }},
		{"number into json.Number", "raw", "1.5", 1.5, func(c *scalarFields) { c.Raw = "1.5" }},
	}
	for _, tt := range tests {
		for source, load := range loadsOf(tt.key, tt.literal, tt.value) {
			t.Run(tt.name+"/"+source, func(t *testing.T) {
				want := scalarFields{Port: 8080, Timeout: 30 * time.Second}
				tt.set(&want)
				got, err := load(t)
				require.NoError(t, err)
				assert.Equal(t, want, *got)
			})
		}
	}
}

// Values a program hands over typed: one already of the field's type is set
// as it is, a time.Duration included, and one of another number type loads
// when it fits.
func TestDecode_TypedScalars(t *testing.T) {
	five := 5
	got, err := Decode[scalarFields](t.Context(), map[string]any{
		"timeout": 2 * time.Second, "small": int64(5), "named": narrow(3), "wide": &five,
		"ratio32": float32(0.1), "ratio": float32(0.5), "u16": uint8(9), "maybe": narrow(4),
	})
	require.NoError(t, err)
	four := int8(4)
	assert.Equal(t, scalarFields{
		Port: 8080, Timeout: 2 * time.Second, Small: 5, Named: 3, Wide: 5,
		Ratio32: 0.1, Ratio: 0.5, U16: 9, Maybe: &four,
	}, *got)

	wide := 300
	_, err = Decode[scalarFields](t.Context(), map[string]any{"small": &wide})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `'small' does not decode into int8: 300 is out of range`)

	for _, notWhole := range []float64{math.NaN(), 0.5} {
		_, err = Decode[scalarFields](t.Context(), map[string]any{"port": notWhole})
		require.ErrorIs(t, err, ErrValidation)
		assert.Contains(t, err.Error(), "is not a whole number")
	}
	_, err = Decode[scalarFields](t.Context(), map[string]any{"port": math.Inf(1)})
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "+Inf is out of range")
}

// Entry keys are text whatever a source holds them as, so a number or bool
// naming an entry of a string-keyed map is not refused as a value is.
func TestLoad_ScalarMapKeysAreText(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	configtest.WriteFile(t, path, "labels: {80: web, true: canary}\n")
	got, err := Load[scalarFields](t.Context(), WithRequiredFile(path))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"80": "web", "true": "canary"}, got.Labels)

	for name, labels := range map[string]any{
		"map[any]any":    map[any]any{80: "web"},
		"map[int]string": map[int]string{80: "web"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Decode[scalarFields](t.Context(), map[string]any{"labels": labels})
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"80": "web"}, got.Labels)
		})
	}
}

// A json.Number fits a field exactly when the number it holds does.
func TestDecode_JSONNumbersAreChecked(t *testing.T) {
	for key, tt := range map[string]struct {
		number json.Number
		want   string
	}{
		"small":   {"300", "300 is out of range"},
		"port":    {"80.9", "80.9 is not a whole number"},
		"timeout": {"30", "30 has no unit"},
		"debug":   {"1", "1 is a number, not a bool"},
	} {
		t.Run(key, func(t *testing.T) {
			_, err := Decode[scalarFields](t.Context(), map[string]any{key: tt.number})
			require.ErrorIs(t, err, ErrValidation)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
	got, err := Decode[scalarFields](t.Context(), map[string]any{"port": json.Number("80.0"), "name": json.Number("1.10")})
	require.NoError(t, err)
	assert.Equal(t, 80, got.Port)
	assert.Equal(t, "1.10", got.Name, "it still holds the text the source wrote")
}

// The JSON a format:"json" field reads from a variable or a default tag holds
// typed values, so it is held to the same rules.
func TestLoad_JSONTextIsChecked(t *testing.T) {
	type fromVariable struct {
		Limits []int8 `config:"limits" format:"json"`
	}
	env := configtest.NewEnvironment("APP_LIMITS=[1, 300]")
	_, err := Load[fromVariable](t.Context(), WithEnvPrefix("APP"), WithEnviron(env.Environ))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `'limits[1]' does not decode into int8: 300 is out of range`)

	type fromTag struct {
		Waits []time.Duration `config:"waits" format:"json" default:"[30]"`
	}
	_, err = Load[fromTag](t.Context())
	require.ErrorIs(t, err, ErrSchema)
	assert.Contains(t, err.Error(), "field Waits of config.fromTag has a default that does not decode into []time.Duration")
}

// A refused value of a sensitive field is never quoted: its error names the
// key and the type, and says a number or bool was given only where the field
// takes neither.
func TestLoad_ScalarErrorWithholdsSensitiveValues(t *testing.T) {
	type vault struct {
		Slot int8 `config:"slot"`
	}
	type cfg struct {
		Pin   int8            `config:"pin" sensitive:"true"`
		Vault vault           `config:"vault" sensitive:"true"`
		Codes map[string]int8 `config:"codes" sensitive:"true"`
		Hold  time.Duration   `config:"hold" sensitive:"true"`

		Password string `config:"password"`
	}
	for _, tt := range []struct {
		name, want string
		data       map[string]any
	}{
		{"tagged field", `'pin' cannot be decoded into int8 (the value is sensitive and not shown)`, map[string]any{"pin": 31337}},
		{"beneath a tagged struct", `'vault.slot' cannot be decoded into int8 (the value is sensitive and not shown)`, map[string]any{"vault": map[string]any{"slot": 31337}}},
		{"in a tagged map", `'codes' cannot be decoded (sensitive contents are not shown)`, map[string]any{"codes": map[string]any{"door": 31337}}},
		{"tagged duration", `'hold' does not decode into time.Duration: it has no unit; write a duration with one, such as "30s" (the value is sensitive and not shown)`, map[string]any{"hold": 31337}},
		{"digits for a password", `'password' does not decode into string: it is a number, not a string; quote it (the value is sensitive and not shown)`, map[string]any{"password": 31337}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Decode[cfg](t.Context(), tt.data)
			require.ErrorIs(t, err, ErrValidation)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "31337")
		})
	}
}

// CheckKey refuses what a load would.
func TestCheckKey_ScalarThatDoesNotFit(t *testing.T) {
	require.NoError(t, CheckKey[scalarFields](t.Context(), "small", 100))
	require.NoError(t, CheckKey[scalarFields](t.Context(), "timeout", "30s"))
	require.ErrorIs(t, CheckKey[scalarFields](t.Context(), "small", 300), ErrValidation)
	require.ErrorIs(t, CheckKey[scalarFields](t.Context(), "timeout", 30), ErrValidation)
}

// A source given WithInvalidEntries loses the entry that does not fit and
// keeps the rest.
func TestWithInvalidEntries_ScalarThatDoesNotFit(t *testing.T) {
	provider, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		data := map[string]any{"small": 300, "port": 9090}
		return data, nil
	}, "")
	require.NoError(t, err)
	var rejected []KeyError
	got, err := Load[scalarFields](t.Context(), WithDefaults(map[string]any{"small": 3}),
		WithOverrideProvider(provider, nil, WithInvalidEntries(func(_ context.Context, entries []KeyError) error {
			rejected = entries
			return nil
		})))
	require.NoError(t, err)
	assert.Equal(t, int8(3), got.Small)
	assert.Equal(t, 9090, got.Port)
	require.Len(t, rejected, 1)
	assert.Equal(t, "small", rejected[0].Key)
}

// millis reads a number of milliseconds, a fraction included.
type millis int64

func (m *millis) UnmarshalMapstructure(input any) error {
	f, ok := input.(float64)
	if !ok {
		err := fmt.Errorf("want a float64, got %T", input)
		return err
	}
	*m = millis(f * 1000)
	return nil
}

// A caller's decode hook, and a type that reads its own input, get the value
// as the source holds it.
func TestLoad_CallersReadScalarsBeforeTheCheck(t *testing.T) {
	seconds := func(_, to reflect.Type, data any) (any, error) {
		n, ok := data.(int)
		durationType := reflect.TypeFor[time.Duration]()
		if !ok || to != durationType {
			return data, nil
		}
		wait := time.Duration(n) * time.Second
		return wait, nil
	}
	got, err := Decode[scalarFields](t.Context(), map[string]any{"timeout": 45}, WithDecodeHook(seconds))
	require.NoError(t, err)
	assert.Equal(t, 45*time.Second, got.Timeout)

	unlimited := func(_, _ reflect.Type, data any) (any, error) {
		if data != "unlimited" {
			return data, nil
		}
		infinity := math.Inf(1)
		return infinity, nil
	}
	got, err = Decode[scalarFields](t.Context(), map[string]any{"ratio32": "unlimited"}, WithDecodeHook(unlimited))
	require.NoError(t, err)
	assert.True(t, math.IsInf(float64(got.Ratio32), 1), "an infinity is not a number too large for a float32")

	type cfg struct {
		Pause millis `config:"pause"`
	}
	own, err := Decode[cfg](t.Context(), map[string]any{"pause": 1.5})
	require.NoError(t, err)
	assert.Equal(t, millis(1500), own.Pause)
}
