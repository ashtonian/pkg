package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type plugin struct {
	Name    string        `config:"name" validate:"required"`
	Timeout time.Duration `config:"timeout" default:"5s"`
	Hosts   []string      `config:"hosts" alias:"servers"`
}

// Decode runs data through Load's pipeline: defaults beneath it, aliases,
// strict keys and validation; a source opts add loads above it.
func TestDecode(t *testing.T) {
	got, err := Decode[plugin](t.Context(), map[string]any{"name": "audit", "servers": "a,b"})
	require.NoError(t, err)
	assert.Equal(t, plugin{Name: "audit", Timeout: 5 * time.Second, Hosts: []string{"a", "b"}}, *got)

	got, err = Decode[plugin](t.Context(), map[string]any{"name": "audit"},
		WithDefaults(map[string]any{"timeout": "1s"}),
		WithEnvPrefix("APP"), WithEnviron(func() []string {
			values := []string{"APP_NAME=override"}
			return values
		}))
	require.NoError(t, err)
	assert.Equal(t, "override", got.Name, "a variable loads above data")
	assert.Equal(t, time.Second, got.Timeout, "WithDefaults loads above the tag default")

	_, err = Decode[plugin](t.Context(), map[string]any{"nmae": "audit"})
	var unknown *UnknownKeysError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, "name", unknown.Keys[0].Suggestion)

	_, err = Decode[plugin](t.Context(), nil)
	require.ErrorIs(t, err, ErrValidation, "name is required")
}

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

// A section's keys are text too, so two keys a source holds apart that read
// the same are one key, not one spelled twice. Which value it takes is the
// source map's to say.
func TestDecode_SectionKeysWithOneTextAreOneKey(t *testing.T) {
	type spelled string
	type server struct {
		Port int `config:"port"`
	}
	type root struct {
		Server server `config:"server"`
	}
	for range 50 { // a map yields its keys in a new order each time
		section := map[any]any{"port": 80, spelled("port"): 81}
		got, err := Decode[root](t.Context(), map[string]any{"server": section})
		require.NoError(t, err)
		assert.Contains(t, []int{80, 81}, got.Server.Port)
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

// echoText fails to decode, quoting its input the way time.Parse and many
// hand-written decoders do.
type echoText string

func (e *echoText) UnmarshalText(b []byte) error {
	err := fmt.Errorf("bad value %q", b)
	return err
}

// A value given to a sensitive field never reaches the load error, whichever
// rule makes the field sensitive; the error still names the field and is an
// ErrValidation.
func TestLoad_DecodeErrorWithholdsSensitiveValues(t *testing.T) {
	type creds struct {
		Pin echoText `config:"pin"`
	}
	type cfg struct {
		Tagged   time.Time           `config:"tagged" sensitive:"true"`
		Password echoText            `config:"password"`
		Vault    creds               `config:"vault" sensitive:"true"`
		Labels   map[string]echoText `config:"labels"`
	}
	for _, tt := range []struct {
		name, env, field string
	}{
		{"tag", "DECODE_TAGGED", "tagged"},
		{"field name", "DECODE_PASSWORD", "password"},
		{"beneath a tagged struct", "DECODE_VAULT_PIN", "vault.pin"},
		{"map key name", "DECODE_LABELS_TOKEN", `labels["token"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.env, configtest.LeakedSecret)
			_, err := Load[cfg](t.Context(), WithEnvPrefix("DECODE"), WithSkipValidation())
			require.Error(t, err)
			require.ErrorIs(t, err, ErrValidation)
			assert.NotContains(t, err.Error(), configtest.LeakedSecret)
			assert.Contains(t, err.Error(), "'"+tt.field+"'")
			assert.Contains(t, err.Error(), "sensitive and not shown")
		})
	}
}

// A failure on an ordinary field keeps its decoder's detail and stays
// reachable as a *mapstructure.DecodeError, even beside a withheld one.
func TestLoad_DecodeErrorKeepsOrdinaryDetail(t *testing.T) {
	type cfg struct {
		Plain  echoText `config:"plain"`
		Secret echoText `config:"secret"`
	}
	t.Setenv("DECODE_PLAIN", "visible-input")
	_, err := Load[cfg](t.Context(), WithEnvPrefix("DECODE"), WithSkipValidation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "visible-input")
	var de *mapstructure.DecodeError
	require.ErrorAs(t, err, &de)
	assert.Equal(t, "plain", de.Name())

	t.Setenv("DECODE_SECRET", configtest.LeakedSecret)
	_, err = Load[cfg](t.Context(), WithEnvPrefix("DECODE"), WithSkipValidation())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "visible-input")
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	require.ErrorAs(t, err, &de)
	assert.Equal(t, "plain", de.Name())
}

// Decode failures name keys in the package's grammar; a map key named like a
// credential covers the value beneath it, and a struct field named like one
// covers a value given to the struct itself.
func TestLoad_DecodeErrorKeysAndWithholding(t *testing.T) {
	type inner struct {
		Port  int       `config:"port"`
		Start time.Time `config:"start"`
	}
	type authBlock struct {
		Mode string `config:"mode"`
	}
	type cfg struct {
		Byname map[string]inner `config:"byname"`
		Auth   authBlock        `config:"auth"`
	}
	quoting := func(_, to reflect.Type, data any) (any, error) {
		typeFor := reflect.TypeFor[authBlock]()
		if to == typeFor {
			_, ok := data.(map[string]any)
			if !ok {
				err := fmt.Errorf("bad auth block %v", data)
				return nil, err
			}
		}
		return data, nil
	}
	load := func(yamlText string) error {
		_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes(yamlText), YAMLParser()), WithDecodeHook(quoting), WithSkipValidation())
		return err
	}
	err := load("byname:\n  a.b:\n    port: abc\n")
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `'byname["a.b"].port'`)
	var de *mapstructure.DecodeError
	require.ErrorAs(t, err, &de)

	err = load("byname:\n  credential:\n    start: " + configtest.LeakedSecret + "\n")
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	assert.Contains(t, err.Error(), `'byname["credential"].start' cannot be decoded into time.Time (the value is sensitive and not shown)`)

	err = load("auth: " + configtest.LeakedSecret + "\n")
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
}

// A struct squashed into its parent keeps its sensitive tag over the fields
// it contributes.
func TestLoad_DecodeErrorWithholdsThroughSquash(t *testing.T) {
	type inner struct {
		Rotated time.Time `config:"rotated"`
	}
	type cfg struct {
		Inner inner `config:",squash" sensitive:"true"`
	}
	_, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"rotated": configtest.LeakedSecret}), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	assert.Contains(t, err.Error(), "'rotated'")
}

// nestedDecode decodes itself with a decode of its own, whose errors carry
// names relative to it.
type nestedDecode struct {
	Rows []struct {
		Token time.Time `config:"token"`
	} `config:"rows"`
}

func (v *nestedDecode) UnmarshalMapstructure(in any) error {
	type raw nestedDecode
	d, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		TagName: "config", Result: (*raw)(v), DecodeHook: mapstructure.TextUnmarshallerHookFunc(),
	})
	if err != nil {
		return err
	}
	err = fmt.Errorf("nested conversion: %w", d.Decode(in))
	return err
}

// A failure on a field whose type could hold a sensitive value anywhere
// beneath it — here a slice of structs with a token — is withheld whole.
func TestLoad_DecodeErrorWithholdsANestedDecode(t *testing.T) {
	type cfg struct {
		Block nestedDecode `config:"block"`
	}
	_, err := Load[cfg](t.Context(),
		WithBaseProvider(configtest.RawBytes("block:\n  rows:\n    - token: "+configtest.LeakedSecret+"\n"), YAMLParser()), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	assert.Contains(t, err.Error(), "'block'")
	assert.Contains(t, err.Error(), "may hold a sensitive value")
}

// remainDecode decodes itself into a remain map of times, so whatever key a
// source writes under it — a token — reaches a value-quoting decoder.
type remainDecode struct {
	Extra map[string]time.Time `config:",remain"`
}

func (v *remainDecode) UnmarshalMapstructure(in any) error {
	type raw remainDecode
	d, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		TagName: "config", Result: (*raw)(v), DecodeHook: mapstructure.TextUnmarshallerHookFunc(),
	})
	if err != nil {
		return err
	}
	err = d.Decode(in)
	return err
}

// textComposite decodes a whole struct from one string, reporting the nested
// decode's error, which quotes it.
type textComposite struct {
	Token time.Time `config:"token"`
}

func (v *textComposite) UnmarshalText(in []byte) error {
	type raw textComposite
	d, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		TagName: "config", Result: (*raw)(v), DecodeHook: mapstructure.TextUnmarshallerHookFunc(),
	})
	if err != nil {
		return err
	}
	err = d.Decode(map[string]any{"token": string(in)})
	return err
}

// A self-decoding struct's error is withheld when the struct could hold a
// sensitive value, whichever way it decodes.
func TestLoad_DecodeErrorWithholdsSelfDecodingStructs(t *testing.T) {
	t.Run("remain map", func(t *testing.T) {
		type cfg struct {
			Block remainDecode `config:"block"`
		}
		_, err := Load[cfg](t.Context(), WithBaseProvider(configtest.RawBytes("block:\n  token: "+configtest.LeakedSecret+"\n"), YAMLParser()), WithSkipValidation())
		require.ErrorIs(t, err, ErrValidation)
		assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		assert.Contains(t, err.Error(), "may hold a sensitive value")
	})
	t.Run("text unmarshaler", func(t *testing.T) {
		type cfg struct {
			Block textComposite `config:"block"`
		}
		_, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"block": configtest.LeakedSecret}), WithSkipValidation())
		require.ErrorIs(t, err, ErrValidation)
		assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		assert.Contains(t, err.Error(), "may hold a sensitive value")
	})
}

// A decode hook's error is a decode failure like any other: withheld on a
// field that could hold a sensitive value, so a hook that quotes its input
// cannot leak through it.
func TestLoad_DecodeHookErrorIsWithheldLikeADecodeError(t *testing.T) {
	type block struct {
		Token string `config:"token"`
		Port  int    `config:"port"`
	}
	type cfg struct {
		Block block `config:"block"`
	}
	hook := func(_, to reflect.Type, data any) (any, error) {
		typeFor := reflect.TypeFor[block]()
		if to == typeFor {
			err := fmt.Errorf("bad block %v", data)
			return nil, err
		}
		return data, nil
	}
	_, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"block.token": configtest.LeakedSecret}), WithDecodeHook(hook), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.NotContains(t, err.Error(), configtest.LeakedSecret)
	assert.Contains(t, err.Error(), "'block'")
}

// Only sensitive fields, and fields that could hold one, are withheld: an
// ordinary field's decoder may quote what it was given, and a type mismatch
// that quotes nothing is kept whole even on a map.
func TestLoad_DecodeErrorOrdinaryFieldsKeepTheirMessage(t *testing.T) {
	type cfg struct {
		Start time.Time      `config:"start"`
		Ports map[string]int `config:"ports"`
	}
	_, err := Load[cfg](t.Context(), WithDefaults(map[string]any{"start": "not-a-time"}), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), `"not-a-time"`)

	_, err = Load[cfg](t.Context(), WithDefaults(map[string]any{"ports": 17}), WithSkipValidation())
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "'ports' expected type 'map[string]int', got unconvertible type 'int'")
	var de *mapstructure.DecodeError
	require.ErrorAs(t, err, &de)
}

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
	require.ErrorContains(t, err, "loading base provider 0: config validation: floats that are not finite numbers: ratio")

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

type durationText string

// A json.Number, as a provider decoding JSON with UseNumber returns it,
// decodes as the number it holds wherever a number belongs and as its text
// elsewhere; any named string type bound for a duration is its string.
func TestLoad_JSONNumbersAndNamedStrings(t *testing.T) {
	type numbers struct {
		Timeout time.Duration `config:"timeout"`
		Large   int64         `config:"large"`
		Ratio   float64       `config:"ratio"`
		Ports   []uint16      `config:"ports"`
		Label   string        `config:"label"`
		Raw     json.Number   `config:"raw"`
	}
	provider, err := NewMapProvider(func(context.Context) (map[string]any, error) {
		data := map[string]any{
			"timeout": durationText("2s"), "large": json.Number("9007199254740993"),
			"ratio": json.Number("1.5"), "ports": []any{json.Number("80"), json.Number("443")},
			"label": json.Number("1.50"), "raw": json.Number("1e3"),
		}
		return data, nil
	}, "")
	require.NoError(t, err)
	got, err := Load[numbers](t.Context(), WithOverrideProvider(provider, nil))
	require.NoError(t, err)
	assert.Equal(t, numbers{
		Timeout: 2 * time.Second, Large: 9007199254740993, Ratio: 1.5,
		Ports: []uint16{80, 443}, Label: "1.50", Raw: "1e3",
	}, *got)

	provider, err = NewMapProvider(func(context.Context) (map[string]any, error) {
		data := map[string]any{"large": json.Number("1" + "00000000000000000000")}
		return data, nil
	}, "")
	require.NoError(t, err)
	_, err = Load[numbers](t.Context(), WithOverrideProvider(provider, nil))
	require.ErrorIs(t, err, ErrValidation)
	assert.Contains(t, err.Error(), "large")
	assert.NotContains(t, err.Error(), "100000000000000000000")
}

type remotes struct {
	API     *url.URL                  `config:"api"`
	Base    url.URL                   `config:"base" default:"https://example.com/base"`
	Mirrors []*url.URL                `config:"mirrors"`
	Named   map[string]url.URL        `config:"named"`
	Zone    *time.Location            `config:"zone" default:"Europe/Paris"`
	Zones   map[string]*time.Location `config:"zones"`
	Office  time.Location             `config:"office"`
}

func parseURL(t *testing.T, text string) *url.URL {
	t.Helper()
	u, err := url.Parse(text)
	require.NoError(t, err)
	return u
}

// A url.URL or time.Location field is one value every source sets with text,
// alone, behind a pointer, in a list or in a map.
func TestLoad_URLsAndLocationsFromText(t *testing.T) {
	file := configtest.WriteYAML(t, `
api: https://svc:example@api.example.com/v1?q=1
mirrors: [https://a.example.com, https://b.example.com]
named: {eu: https://eu.example.com}
zone: America/Chicago
zones: {hq: Asia/Tokyo}
office: Europe/Oslo
`)
	environ := configtest.NewEnvironment(
		"APP_API=https://svc:example@api.example.com/v1?q=1",
		"APP_MIRRORS=https://a.example.com, https://b.example.com",
		"APP_NAMED=eu=https://eu.example.com",
		"APP_ZONE=America/Chicago",
		"APP_ZONES_HQ=Asia/Tokyo",
		"APP_OFFICE=Europe/Oslo",
	)
	for name, opts := range map[string][]Option{
		"file":        {WithRequiredFile(file)},
		"environment": {WithEnvPrefix("APP"), WithEnviron(environ.Environ)},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Load[remotes](t.Context(), opts...)
			require.NoError(t, err)
			assert.Equal(t, parseURL(t, "https://svc:example@api.example.com/v1?q=1"), cfg.API)
			assert.Equal(t, "https://example.com/base", cfg.Base.String(), "the default tag's")
			assert.Equal(t, []*url.URL{parseURL(t, "https://a.example.com"), parseURL(t, "https://b.example.com")}, cfg.Mirrors)
			assert.Equal(t, map[string]url.URL{"eu": *parseURL(t, "https://eu.example.com")}, cfg.Named)
			assert.Equal(t, "America/Chicago", cfg.Zone.String())
			assert.Equal(t, "Asia/Tokyo", cfg.Zones["hq"].String())
			assert.Equal(t, "Europe/Oslo", cfg.Office.String())
		})
	}
}

// Text that is empty is no value: it takes back what a lower source set,
// except from a variable.
func TestLoad_EmptyTextIsNoURLOrLocation(t *testing.T) {
	cfg, err := Load[remotes](t.Context(),
		WithDefaults(map[string]any{"api": "https://api.example.com", "office": "Europe/Oslo"}),
		WithBaseProvider(configtest.MapSource{"api": "", "base": "", "zone": "", "office": ""}, nil))
	require.NoError(t, err)
	assert.Nil(t, cfg.API)
	assert.Equal(t, url.URL{}, cfg.Base)
	assert.Nil(t, cfg.Zone)
	assert.Equal(t, time.Location{}, cfg.Office)

	environ := configtest.NewEnvironment("APP_BASE=", "APP_ZONE=")
	cfg, err = Load[remotes](t.Context(), WithEnvPrefix("APP"), WithEnviron(environ.Environ))
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/base", cfg.Base.String(), "an empty variable is not set")
	assert.Equal(t, "Europe/Paris", cfg.Zone.String())
}

type defaultedRemotes remotes

func (r *defaultedRemotes) SetDefaults() { *r = defaultedRemotes(typedRemotes()) }

func typedRemotes() remotes {
	u := url.URL{Scheme: "https", User: url.UserPassword("svc", "example"), Host: "api.example.com", Path: "/v1"}
	typed := remotes{
		API: &u, Base: u, Mirrors: []*url.URL{&u}, Named: map[string]url.URL{"eu": u},
		Zone: time.Local, Zones: map[string]*time.Location{"hq": time.UTC},
	}
	return typed
}

// A typed value loads whole, from any source, and a location stays the one
// its pointer names: code compares with time.Local and time.UTC.
func TestLoad_TypedURLsAndLocationsLoadWhole(t *testing.T) {
	want := typedRemotes()
	values := map[string]any{"api": want.API, "base": want.Base, "mirrors": want.Mirrors, "named": want.Named, "zone": want.Zone, "zones": want.Zones}
	check := func(t *testing.T, got remotes) {
		t.Helper()
		assert.Equal(t, want, got)
		assert.NotSame(t, want.API, got.API)
		assert.Same(t, time.Local, got.Zone)
		assert.Same(t, time.UTC, got.Zones["hq"])
	}
	for name, opt := range map[string]Option{
		"WithDefaults":         WithDefaults(values),
		"WithBaseProvider":     WithBaseProvider(configtest.MapSource(values), nil),
		"WithOverrideProvider": WithOverrideProvider(configtest.MapSource(values), nil),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load[remotes](t.Context(), opt)
			require.NoError(t, err)
			check(t, *got)
		})
	}
	t.Run("SetDefaults", func(t *testing.T) {
		got, err := Load[defaultedRemotes](t.Context())
		require.NoError(t, err)
		check(t, remotes(*got))
	})
	t.Run("the text Local", func(t *testing.T) {
		got, err := Load[remotes](t.Context(), WithDefaults(map[string]any{"zone": "Local"}))
		require.NoError(t, err)
		assert.Same(t, time.Local, got.Zone)
	})
}

// A caller's hook reads these types its own way before the built-in ones do.
func TestWithDecodeHook_TakesOverURLs(t *testing.T) {
	hook := func(from, to reflect.Type, data any) (any, error) {
		matched := data == "production" && to == reflect.TypeFor[*url.URL]()
		if !matched {
			return data, nil
		}
		u := &url.URL{Scheme: "https", Host: "prod.example.com"}
		return u, nil
	}
	cfg, err := Load[remotes](t.Context(), WithDecodeHook(mapstructure.DecodeHookFuncType(hook)),
		WithDefaults(map[string]any{"api": "production"}))
	require.NoError(t, err)
	assert.Equal(t, "https://prod.example.com", cfg.API.String())
}

// A value that is no URL or location fails the load under its key. A URL can
// hold a password, so nothing of its text is quoted: url.Parse quotes it all,
// and the port it finds in https://svc:hunter2 is the password.
func TestLoad_BadURLsAndLocationsNameTheirKey(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value any
		want  string
	}{
		{"control character", "api", "https://svc:hunter2@api.example.com/\x7f", "'api' is not a URL (its text may hold a password and is not shown)"},
		{"password read as a port", "api", "https://svc:hunter2", "'api' is not a URL"},
		{"by value", "base", "https://svc:hunter2@[api", "'base' is not a URL"},
		{"in a list", "mirrors", []any{"https://ok.example.com", "https://svc:hunter2"}, "'mirrors[1]' is not a URL"},
		{"in a map", "named", map[string]any{"eu": "https://svc:hunter2"}, `'named["eu"]' is not a URL`},
		{"keys beneath a URL", "base", map[string]any{"path": "/hunter2"}, "'base' expected text, got \"map\""},
		{"a number for a URL", "api", 8080, "'api' expected text, got \"int\""},
		{"unknown zone", "zone", "Mars/Base", "'zone' unknown time zone Mars/Base"},
		{"keys beneath a zone", "zone", map[string]any{"name": "hunter2"}, "'zone' expected text, got \"map\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load[remotes](t.Context(), WithBaseProvider(configtest.MapSource{tt.key: tt.value}, nil))
			require.ErrorIs(t, err, ErrValidation)
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), "hunter2")
		})
	}
	t.Run("variable", func(t *testing.T) {
		environ := configtest.NewEnvironment("APP_API=https://svc:hunter2")
		_, err := Load[remotes](t.Context(), WithEnvPrefix("APP"), WithEnviron(environ.Environ))
		require.ErrorIs(t, err, ErrValidation)
		require.ErrorContains(t, err, "'api' is not a URL")
		assert.NotContains(t, err.Error(), "hunter2")
	})
}

func TestFields_AURLAndALocationAreOneKeyEach(t *testing.T) {
	var keys []string
	for _, f := range Fields[remotes]() {
		keys = append(keys, f.Path)
	}
	assert.Equal(t, []string{"api", "base", "mirrors", "named", "zone", "zones", "office"}, keys)
}

func TestDiff_URLsAndLocationsAreTheirText(t *testing.T) {
	before := remotes{
		API: parseURL(t, "https://svc:hunter2@old.example.com/v1"), Base: *parseURL(t, "//svc:hunter2@old.example.com"),
		Named: map[string]url.URL{"eu": *parseURL(t, "https://old.example.com")}, Zone: time.UTC,
	}
	after := remotes{
		API: parseURL(t, "https://svc:hunter3@new.example.com/v1"), Base: *parseURL(t, "//svc:hunter3@new.example.com"),
		Named: map[string]url.URL{"eu": *parseURL(t, "https://new.example.com")}, Zone: time.FixedZone("shop", 3600),
	}
	changes, err := Diff(&before, &after)
	require.NoError(t, err)
	got := map[string][2]string{}
	for _, change := range changes {
		got[change.Key] = [2]string{change.Old.Text, change.New.Text}
	}
	assert.Equal(t, map[string][2]string{
		"api":         {"https://svc:[REDACTED]@old.example.com/v1", "https://svc:[REDACTED]@new.example.com/v1"},
		"base":        {"//svc:[REDACTED]@old.example.com", "//svc:[REDACTED]@new.example.com"},
		`named["eu"]`: {"https://old.example.com", "https://new.example.com"},
		"zone":        {"UTC", "shop"},
	}, got)
	assert.NotContains(t, fmt.Sprintf("%+v", changes), "hunter")
}
