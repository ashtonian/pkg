package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files from what the tests see") //nolint:gochecknoglobals // a test flag is registered once per binary

const decodeMatrixFile = "testdata/decode_matrix.golden"

// The types below stand for the kinds of Go type a config or a source holds.

type matrixInt int

type matrixText string

type matrixSection struct {
	Name string `config:"name"`
	Port int    `config:"port"`
}

// matrixOther is a struct of another type than matrixSection with its keys.
type matrixOther struct {
	Name string `config:"name"`
	Port uint16 `config:"port"`
}

// matrixPart holds a value with unexported state, which only a copy of it
// whole keeps.
type matrixPart struct {
	Addr netip.Addr `config:"addr"`
}

type matrixWhole struct {
	Part matrixPart `config:"part"`
	Addr netip.Addr `config:"addr"`
}

type matrixWholeTwin struct {
	Part matrixPart `config:"part"`
	Addr netip.Addr `config:"addr"`
}

type matrixCollecting struct {
	Name string         `config:"name"`
	Rest map[string]int `config:",remain"`
}

type matrixBase struct {
	Name string `config:"name"`
}

// matrixSquashing squashes a struct and a pointer to one, and has a field
// without a tag and one that is no key.
type matrixSquashing struct {
	*MatrixEmbedded `config:",squash"`

	Base   matrixBase `config:",squash"`
	Host   string
	Hidden string `config:"-"`
}

type MatrixEmbedded struct {
	Port int `config:"port"`
}

// matrixEndpoint reads text, and has exported fields a map could name.
type matrixEndpoint struct {
	Host string `config:"host"`
	Port int    `config:"port"`
}

func (e *matrixEndpoint) UnmarshalText(b []byte) error {
	host, port, ok := strings.Cut(string(b), ":")
	if !ok {
		err := errors.New("is not host:port")
		return err
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return err
	}
	e.Host, e.Port = host, n
	return nil
}

// matrixID is an array that reads text.
type matrixID [2]byte

func (id *matrixID) UnmarshalText(b []byte) error {
	if len(b) != len(id) {
		err := fmt.Errorf("has %d bytes, not %d", len(b), len(id))
		return err
	}
	copy(id[:], b)
	return nil
}

// matrixSelf decodes itself: it records what it is handed.
type matrixSelf struct{ Saw string }

func (s *matrixSelf) UnmarshalMapstructure(input any) error {
	s.Saw = fmt.Sprintf("%T %s", input, matrixShow(reflect.ValueOf(input)))
	return nil
}

type matrixSelfInt int

func (s *matrixSelfInt) UnmarshalMapstructure(input any) error {
	text := matrixShow(reflect.ValueOf(input))
	*s = matrixSelfInt(len(text))
	return nil
}

// matrixSource is a value as a tree holds it, built anew for each decode.
type matrixSource struct {
	name  string
	value func() any
}

func matrixSourceOf[T any](name string, v T) matrixSource {
	source := matrixSource{name: name, value: func() any { return v }}
	return source
}

// matrixFresh is a source that hands each decode a copy of v, so one decode
// cannot change what the next is given.
func matrixFresh(name string, v any) matrixSource {
	source := matrixSource{name: name, value: func() any {
		fresh := deepcopy.Value(reflect.ValueOf(v)).Interface()
		return fresh
	}}
	return source
}

// matrixPointer is name behind a pointer.
func matrixPointer[T any](name string, v T) matrixSource {
	source := matrixSource{name: "pointer to " + name, value: func() any {
		p := new(T)
		*p = v
		return p
	}}
	return source
}

func matrixSources(t *testing.T) []matrixSource {
	t.Helper()
	chicago, err := time.LoadLocation("America/Chicago")
	require.NoError(t, err)
	page := url.URL{Scheme: "https", Host: "example.com", Path: "/a"}
	addr := netip.MustParseAddr("192.0.2.1")
	day := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	sources := []matrixSource{
		matrixSourceOf[any]("nil", nil),
		matrixSourceOf("true", true),
		matrixSourceOf("false", false),
		matrixSourceOf("0", 0),
		matrixSourceOf("1", 1),
		matrixSourceOf("8", 8),
		matrixSourceOf("-1", -1),
		matrixSourceOf("127", 127),
		matrixSourceOf("300", 300),
		matrixSourceOf("70000", 70000),
		matrixSourceOf("2^53+1", 1<<53+1),
		matrixSourceOf("int8 8", int8(8)),
		matrixSourceOf("int64 8", int64(8)),
		matrixSourceOf("uint8 8", uint8(8)),
		matrixSourceOf("uint64 max", uint64(math.MaxUint64)),
		matrixSourceOf("named int 8", matrixInt(8)),
		matrixSourceOf("80.0", 80.0),
		matrixSourceOf("80.9", 80.9),
		matrixSourceOf("0.1", 0.1),
		matrixSourceOf("1e30", 1e30),
		matrixSourceOf("1e60", 1e60),
		matrixSourceOf("float32 0.5", float32(0.5)),
		matrixSourceOf("complex 1+2i", complex(1, 2)),
		matrixSourceOf("json.Number 8", json.Number("8")),
		matrixSourceOf("json.Number 1.10", json.Number("1.10")),
		matrixSourceOf("duration 5s", 5*time.Second),
		matrixSourceOf("file mode 0644", fs.FileMode(0o644)),

		matrixSourceOf(`""`, ""),
		matrixSourceOf(`"8"`, "8"),
		matrixSourceOf(`"0080"`, "0080"),
		matrixSourceOf(`"0x10"`, "0x10"),
		matrixSourceOf(`"1_000"`, "1_000"),
		matrixSourceOf(`"300"`, "300"),
		matrixSourceOf(`"-1"`, "-1"),
		matrixSourceOf(`"1.10"`, "1.10"),
		matrixSourceOf(`"NaN"`, "NaN"),
		matrixSourceOf(`"30s"`, "30s"),
		matrixSourceOf(`"true"`, "true"),
		matrixSourceOf(`"T"`, "T"),
		matrixSourceOf(`"no"`, "no"),
		matrixSourceOf(`"a, b,"`, "a, b,"),
		matrixSourceOf(`"1,2"`, "1,2"),
		matrixSourceOf(`"1,2,3"`, "1,2,3"),
		matrixSourceOf(`"a=1, b=2"`, "a=1, b=2"),
		matrixSourceOf(`"a=1,a=2"`, "a=1,a=2"),
		matrixSourceOf(`"192.0.2.1"`, "192.0.2.1"),
		matrixSourceOf(`"2026-01-02T03:04:05Z"`, "2026-01-02T03:04:05Z"),
		matrixSourceOf(`"https://example.com/a"`, "https://example.com/a"),
		matrixSourceOf(`"America/Chicago"`, "America/Chicago"),
		matrixSourceOf(`"warn"`, "warn"),
		matrixSourceOf(`"db:80"`, "db:80"),
		matrixSourceOf(`"ab"`, "ab"),
		matrixSourceOf(`named text "8"`, matrixText("8")),
		matrixSourceOf(`named text "30s"`, matrixText("30s")),
		matrixFresh(`bytes "ab"`, []byte("ab")),
		matrixSourceOf(`byte array "ab"`, [2]byte{'a', 'b'}),

		matrixPointer("8", 8),
		matrixPointer("300", 300),
		matrixPointer(`"8"`, "8"),
		matrixPointer(`"30s"`, "30s"),
		matrixPointer(`"a=1, b=2"`, "a=1, b=2"),
		matrixPointer(`"192.0.2.1"`, "192.0.2.1"),
		matrixPointer("true", true),
		matrixSourceOf[*int]("nil pointer", nil),

		matrixFresh("[]", []any{}),
		matrixFresh("[1 2]", []any{1, 2}),
		matrixFresh("[1 300 x]", []any{1, 300, "x"}),
		matrixFresh("[a b]", []any{"a", "b"}),
		matrixFresh("[nil 8]", []any{nil, 8}),
		matrixFresh("[a=1 b=2]", []any{"a=1", "b=2"}),
		matrixFresh("[[1] [2]]", []any{[]any{1}, []any{2}}),
		matrixFresh("list of maps", []any{map[string]any{"name": "a"}, map[string]any{"name": "b", "port": 80}}),
		matrixFresh("typed [1 2]", []int{1, 2}),
		matrixFresh("typed [a b]", []string{"a", "b"}),
		matrixFresh("typed array [1 2]", [2]int{1, 2}),
		matrixSourceOf[[]string]("typed nil list", nil),
		matrixPointer("typed [1 2]", []int{1, 2}),

		matrixFresh("{}", map[string]any{}),
		matrixFresh("{a:1 b:2}", map[string]any{"a": 1, "b": 2}),
		matrixFresh("{a:x b:nil}", map[string]any{"a": "x", "b": nil}),
		matrixFresh("{name:a port:80}", map[string]any{"name": "a", "port": 80}),
		matrixFresh("{NAME:a Port:80}", map[string]any{"NAME": "a", "Port": 80}),
		matrixFresh("{name:a port:x extra:1}", map[string]any{"name": "a", "port": "x", "extra": 1}),
		matrixFresh("{host:db port:80}", map[string]any{"host": "db", "port": 80}),
		matrixFresh("{host:db port:x}", map[string]any{"host": "db", "port": "x"}),
		matrixFresh("{one:{name:a port:80}}", map[string]any{"one": map[string]any{"name": "a", "port": 80}}),
		matrixFresh("{one:{port:x extra:1}}", map[string]any{"one": map[string]any{"port": "x", "extra": 1}}),
		matrixFresh("{-:a}", map[string]any{"-": "a"}),
		matrixFresh("any-keyed {80:web}", map[any]any{80: "web"}),
		matrixFresh("any-keyed {name:a}", map[any]any{"name": "a"}),
		matrixFresh("typed {a:1}", map[string]int{"a": 1}),
		matrixFresh("typed {80:web}", map[int]string{80: "web"}),
		matrixSourceOf[map[string]int]("typed nil map", nil),
		matrixPointer("typed {a:1}", map[string]int{"a": 1}),

		matrixSourceOf("section", matrixSection{Name: "a", Port: 80}),
		matrixPointer("section", matrixSection{Name: "a", Port: 80}),
		matrixSourceOf("other struct", matrixOther{Name: "a", Port: 80}),
		matrixPointer("other struct", matrixOther{Name: "a", Port: 80}),
		matrixSourceOf("twin", matrixWholeTwin{Part: matrixPart{Addr: addr}, Addr: addr}),
		matrixSourceOf("endpoint", matrixEndpoint{Host: "db", Port: 80}),
		matrixSourceOf("self", matrixSelf{Saw: "set"}),
		matrixPointer("self", matrixSelf{Saw: "set"}),
		matrixSourceOf("address", addr),
		matrixPointer("address", addr),
		matrixSourceOf("time", day),
		matrixSourceOf("url", page),
		matrixPointer("url", page),
		matrixSourceOf("location", chicago),
		matrixSourceOf("local", time.Local),
		matrixFresh("typed [address]", []netip.Addr{addr}),
		matrixFresh("func", strings.ToUpper),
		matrixFresh("chan", make(chan int)),
	}
	return sources
}

// matrixTarget is a field type a source's values are decoded into.
type matrixTarget struct {
	name   string
	decode func(value any, opts ...Option) (reflect.Value, error)
}

func matrixTargetOf[T any](name string) matrixTarget {
	type holder struct {
		Value T `config:"value"`
	}
	target := matrixTarget{name: name, decode: func(value any, opts ...Option) (reflect.Value, error) {
		opts = append(opts, WithSkipValidation())
		got, err := Decode[holder](context.Background(), map[string]any{"value": value}, opts...)
		if err != nil {
			return reflect.Value{}, err
		}
		v := reflect.ValueOf(got).Elem().Field(0)
		return v, nil
	}}
	return target
}

func matrixTargets() []matrixTarget {
	targets := []matrixTarget{
		matrixTargetOf[bool]("bool"),
		matrixTargetOf[int]("int"),
		matrixTargetOf[int8]("int8"),
		matrixTargetOf[int64]("int64"),
		matrixTargetOf[uint16]("uint16"),
		matrixTargetOf[uint64]("uint64"),
		matrixTargetOf[uintptr]("uintptr"),
		matrixTargetOf[float32]("float32"),
		matrixTargetOf[float64]("float64"),
		matrixTargetOf[complex128]("complex128"),
		matrixTargetOf[string]("string"),
		matrixTargetOf[matrixInt]("named int"),
		matrixTargetOf[matrixText]("named string"),
		matrixTargetOf[json.Number]("json.Number"),
		matrixTargetOf[time.Duration]("time.Duration"),
		matrixTargetOf[fs.FileMode]("fs.FileMode"),
		matrixTargetOf[any]("any"),
		matrixTargetOf[fmt.Stringer]("fmt.Stringer"),
		matrixTargetOf[*int]("*int"),
		matrixTargetOf[**int]("**int"),
		matrixTargetOf[*string]("*string"),
		matrixTargetOf[*time.Duration]("*time.Duration"),

		matrixTargetOf[[]byte]("[]byte"),
		matrixTargetOf[[3]byte]("[3]byte"),
		matrixTargetOf[[]int8]("[]int8"),
		matrixTargetOf[[]string]("[]string"),
		matrixTargetOf[[]time.Duration]("[]time.Duration"),
		matrixTargetOf[[]any]("[]any"),
		matrixTargetOf[[][]int]("[][]int"),
		matrixTargetOf[*[]int]("*[]int"),
		matrixTargetOf[[2]int]("[2]int"),
		matrixTargetOf[[2]string]("[2]string"),

		matrixTargetOf[map[string]string]("map[string]string"),
		matrixTargetOf[map[string]int8]("map[string]int8"),
		matrixTargetOf[map[string]any]("map[string]any"),
		matrixTargetOf[map[int]string]("map[int]string"),
		matrixTargetOf[map[any]any]("map[any]any"),
		matrixTargetOf[map[any]matrixSection]("map[any]section"),
		matrixTargetOf[map[string][]int]("map[string][]int"),
		matrixTargetOf[*map[string]int]("*map[string]int"),

		matrixTargetOf[matrixSection]("section"),
		matrixTargetOf[*matrixSection]("*section"),
		matrixTargetOf[[]matrixSection]("[]section"),
		matrixTargetOf[[1]matrixSection]("[1]section"),
		matrixTargetOf[map[string]matrixSection]("map[string]section"),
		matrixTargetOf[map[string]*matrixSection]("map[string]*section"),
		matrixTargetOf[matrixCollecting]("section with remain"),
		matrixTargetOf[matrixSquashing]("section with squash"),
		matrixTargetOf[matrixWhole]("section of addresses"),

		matrixTargetOf[netip.Addr]("netip.Addr"),
		matrixTargetOf[*netip.Addr]("*netip.Addr"),
		matrixTargetOf[[]netip.Addr]("[]netip.Addr"),
		matrixTargetOf[time.Time]("time.Time"),
		matrixTargetOf[slog.Level]("slog.Level"),
		matrixTargetOf[net.IP]("net.IP"),
		matrixTargetOf[matrixID]("text array"),
		matrixTargetOf[matrixEndpoint]("text struct with fields"),
		matrixTargetOf[url.URL]("url.URL"),
		matrixTargetOf[*url.URL]("*url.URL"),
		matrixTargetOf[time.Location]("time.Location"),
		matrixTargetOf[*time.Location]("*time.Location"),
		matrixTargetOf[matrixSelf]("self-decoding struct"),
		matrixTargetOf[*matrixSelf]("*self-decoding struct"),
		matrixTargetOf[matrixSelfInt]("self-decoding int"),
		matrixTargetOf[func(string) string]("func"),
		matrixTargetOf[chan int]("chan"),
	}
	return targets
}

// matrixShow is v written so that two values print alike only when they are
// alike: a pointer by what it points to, a map in key order, nil and empty
// apart.
func matrixShow(v reflect.Value) string {
	kind := v.Kind()
	isNilable := kind == reflect.Pointer || kind == reflect.Interface || kind == reflect.Map || kind == reflect.Slice || kind == reflect.Func || kind == reflect.Chan
	if isNilable && v.IsNil() {
		return "nil"
	}
	isLocation := v.Type() == reflect.TypeFor[*time.Location]()
	if isLocation {
		text := "location " + v.Interface().(*time.Location).String()
		return text
	}
	switch kind {
	case reflect.Pointer:
		text := "&" + matrixShow(v.Elem())
		return text
	case reflect.Interface:
		elem := v.Elem()
		text := elem.Type().String() + "(" + matrixShow(elem) + ")"
		return text
	case reflect.Func, reflect.Chan:
		return "set"
	case reflect.String:
		text := strconv.Quote(v.String())
		return text
	case reflect.Map:
		var entries []string
		for it := v.MapRange(); it.Next(); {
			entries = append(entries, matrixShow(it.Key())+": "+matrixShow(it.Value()))
		}
		slices.Sort(entries)
		text := "{" + strings.Join(entries, ", ") + "}"
		return text
	case reflect.Slice, reflect.Array:
		items := make([]string, v.Len())
		for i := range items {
			items[i] = matrixShow(v.Index(i))
		}
		text := "[" + strings.Join(items, ", ") + "]"
		return text
	case reflect.Struct:
		addressable := reflect.New(v.Type()) // a map's value has no address
		addressable.Elem().Set(v)
		text := matrixShowStruct(addressable.Elem())
		return text
	}
	text := fmt.Sprintf("%v", v.Interface())
	return text
}

// matrixShowStruct is struct v by its text where it has one of its own,
// otherwise by its exported fields.
func matrixShowStruct(v reflect.Value) string {
	location, isLocation := v.Addr().Interface().(*time.Location)
	if isLocation {
		text := "location " + location.String()
		return text
	}
	stringer, ok := v.Addr().Interface().(fmt.Stringer)
	if ok {
		text := "<" + stringer.String() + ">"
		return text
	}
	var fields []string
	for i := range v.NumField() {
		field := v.Type().Field(i)
		fields = append(fields, field.Name+": "+matrixShow(v.Field(i)))
	}
	text := "{" + strings.Join(fields, ", ") + "}"
	return text
}

// matrixResult is what decoding one source into one target came to: the
// value, or why it is refused.
type matrixResult struct {
	value   string
	refusal string
}

func matrixDecode(target matrixTarget, source matrixSource, opts ...Option) (result matrixResult) {
	defer func() {
		r := recover()
		if r != nil {
			result = matrixResult{refusal: fmt.Sprintf("panics: %v", r)}
		}
	}()
	v, err := target.decode(source.value(), opts...)
	if err != nil {
		refusal := strings.TrimPrefix(err.Error(), "config validation: ")
		refusal = strings.TrimPrefix(refusal, "decoding failed due to the following error(s):\n\n")
		unknown, isUnknown := errors.AsType[*UnknownKeysError](err)
		if isUnknown {
			refusal = "unknown keys:"
			for _, key := range unknown.Keys {
				refusal += " " + key.Key
			}
		}
		failures := strings.Split(refusal, "\n")
		slices.Sort(failures) // those of a map's entries come in no fixed order
		result = matrixResult{refusal: strings.Join(failures, "; ")}
		return result
	}
	result = matrixResult{value: matrixShow(v)}
	return result
}

// matrixWrongType is the start of each refusal that says only that the field
// takes no value of the source's type.
var matrixWrongType = []string{ //nolint:gochecknoglobals // fixed table
	"'value' expected type",
	"'value' expected a map or struct, got",
	"'value' source data must be an array or slice, got",
	"'value' expected text, got",
	"'value' unsupported type",
}

func isMatrixWrongType(refusal string) bool {
	ok := slices.ContainsFunc(matrixWrongType, func(start string) bool {
		starts := strings.HasPrefix(refusal, start) && !strings.Contains(refusal, "; ")
		return starts
	})
	return ok
}

// What every kind of source value becomes in every kind of field, as one
// file: a change to how config decodes shows there as the rows it changes.
// Write it again with go test -run TestDecode_Matrix -update.
func TestDecode_Matrix(t *testing.T) {
	var out bytes.Buffer
	sources := matrixSources(t)
	for _, target := range matrixTargets() {
		fmt.Fprintf(&out, "# %s\n", target.name)
		refused := map[string][]string{} // why, to the sources refused for it
		for _, source := range sources {
			result := matrixDecode(target, source)
			if result.refusal == "" {
				fmt.Fprintf(&out, "%s = %s\n", source.name, result.value)
				continue
			}
			why := result.refusal
			if isMatrixWrongType(why) {
				why = "no value of this type"
			}
			refused[why] = append(refused[why], source.name)
		}
		for _, why := range slices.Sorted(maps.Keys(refused)) {
			fmt.Fprintf(&out, "refused: %s\n\t%s\n", why, strings.Join(refused[why], " | "))
		}
		out.WriteString("\n")
	}
	if *updateGolden {
		err := os.MkdirAll(filepath.Dir(decodeMatrixFile), 0o755)
		require.NoError(t, err)
		err = os.WriteFile(decodeMatrixFile, out.Bytes(), 0o600)
		require.NoError(t, err)
	}
	want, err := os.ReadFile(decodeMatrixFile)
	require.NoError(t, err)
	assert.Equal(t, strings.Split(string(want), "\n"), strings.Split(out.String(), "\n"))
}

// passOnHook is a hook of a named type, as other packages declare theirs.
type passOnHook func(from, to reflect.Type, data any) (any, error)

// A hook that passes every value on changes nothing, whichever of the three
// shapes it has.
func TestDecode_MatrixUnderAHookThatPassesValuesOn(t *testing.T) {
	hooks := map[string]Option{
		"by type":                  WithDecodeHook(func(_, _ reflect.Type, data any) (any, error) { return data, nil }),
		"by type, of a named type": WithDecodeHook(passOnHook(func(_, _ reflect.Type, data any) (any, error) { return data, nil })),
		"by kind":                  WithDecodeHook(func(_, _ reflect.Kind, data any) (any, error) { return data, nil }),
		"by value": WithDecodeHook(func(from, _ reflect.Value) (any, error) {
			data := from.Interface()
			return data, nil
		}),
	}
	sources := matrixSources(t)
	for name, hook := range hooks {
		t.Run(name, func(t *testing.T) {
			for _, target := range matrixTargets() {
				for _, source := range sources {
					want := matrixDecode(target, source)
					got := matrixDecode(target, source, hook)
					assert.Equal(t, want, got, "%s into %s", source.name, target.name)
				}
			}
		})
	}
}

// matrixSecrets are the fields a secret is decoded into over the value the
// sources set.
type matrixSecrets struct {
	Text     string            `secret:"text" config:"text"`
	Pointer  *string           `secret:"text" config:"pointer"`
	Number   int               `secret:"number" config:"number"`
	Any      any               `secret:"text" config:"any"`
	AnyInt   any               `secret:"number" config:"anyint"`
	List     []string          `secret:"list" config:"list"`
	Longer   []string          `secret:"list" config:"longer"`
	Array    [3]string         `secret:"text" config:"array"`
	Map      map[string]string `secret:"entries" config:"map"`
	Bytes    []byte            `secret:"text" config:"bytes"`
	URL      *url.URL          `secret:"url" config:"url"`
	NoURL    *url.URL          `secret:"empty" config:"nourl"`
	Location *time.Location    `secret:"zone" config:"location"`
	Level    slog.Level        `secret:"level" config:"level"`
	Self     matrixSelf        `secret:"text" config:"self"`
}

// A secret is decoded over what its field holds: a map keeps its other
// entries, a list takes the secret's length, and an interface keeps the type
// of what it held.
func TestDecode_SecretsOverSetFields(t *testing.T) {
	set := "set"
	target := matrixSecrets{
		Text: "set", Pointer: &set, Number: 1, Any: "set", AnyInt: 1,
		List: []string{"a"}, Longer: []string{"a", "b", "c", "d"}, Array: [3]string{"a", "b", "c"},
		Map: map[string]string{"kept": "1", "b": "1"}, Bytes: []byte("set!!!"),
		URL: &url.URL{Host: "old.example.com"}, NoURL: &url.URL{Host: "old.example.com"}, Location: time.UTC,
		Level: slog.LevelError, Self: matrixSelf{Saw: "set"},
	}
	secrets := map[string]string{
		"text": "new", "number": "8", "list": "x, y", "entries": "b=2,c=3", "empty": "",
		"url": "https://new.example.com", "zone": "America/Chicago", "level": "warn",
	}
	fetch := func(_ context.Context, ref string) (string, error) {
		secret := secrets[ref]
		return secret, nil
	}
	err := SecretsFrom(fetch)(t.Context(), &target)
	require.NoError(t, err)
	got := reflect.ValueOf(&target).Elem()
	want := map[string]string{
		"Text": `"new"`, "Pointer": `&"new"`, "Number": "8", "Any": `string("new")`, "AnyInt": "int(8)",
		"List": `["x", "y"]`, "Longer": `["x", "y"]`, "Array": `["new", "b", "c"]`,
		"Map": `{"b": "2", "c": "3", "kept": "1"}`, "Bytes": "[110, 101, 119]",
		"URL": "&<https://new.example.com>", "NoURL": "&<//old.example.com>", "Location": "location America/Chicago",
		"Level": "WARN", "Self": `{Saw: "string \"new\""}`,
	}
	for name, value := range want {
		field := got.FieldByName(name)
		assert.Equal(t, value, matrixShow(field), name)
	}
	assert.Equal(t, "new", set, "a pointer's target is set in place")
}

// guideTypes are the field types docs/schema.md's two tables name.
func guideTypes() map[string]matrixTarget {
	float := matrixTargetOf[float64]("float64")
	integer := matrixTargetOf[int]("int")
	types := map[string]matrixTarget{
		"`int8`": matrixTargetOf[int8]("int8"), "`uint16`": matrixTargetOf[uint16]("uint16"), "`int`": integer,
		"`float64`": float, "`float32`": matrixTargetOf[float32]("float32"), "`bool`": matrixTargetOf[bool]("bool"),
		"`string`": matrixTargetOf[string]("string"), "`time.Duration`": matrixTargetOf[time.Duration]("time.Duration"),
		"integer": integer, "float": float, "`fs.FileMode`": matrixTargetOf[fs.FileMode]("fs.FileMode"),
	}
	return types
}

// guideRows is the cells of each row of the table in doc that follows header.
func guideRows(t *testing.T, doc, header string) [][]string {
	t.Helper()
	_, table, found := strings.Cut(doc, header+"\n")
	require.True(t, found, "docs/schema.md has no table headed %q", header)
	var rows [][]string
	for line := range strings.Lines(table) {
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "|---") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		rows = append(rows, cells)
	}
	require.NotEmpty(t, rows)
	return rows
}

// guideValue is the value a YAML file holds for literal.
func guideValue(t *testing.T, literal string) any {
	t.Helper()
	path := filepath.Join(t.TempDir(), "value.yaml")
	configtest.WriteFile(t, path, "value: "+literal+"\n")
	got, err := Load[struct {
		Value any `config:"value"`
	}](t.Context(), WithRequiredFile(path))
	require.NoError(t, err)
	return got.Value
}

// Every row of the guide's table of numbers and bools decodes as it says.
func TestDecode_GuideTableOfNumbersAndBools(t *testing.T) {
	doc, err := os.ReadFile("docs/schema.md")
	require.NoError(t, err)
	types := guideTypes()
	for _, row := range guideRows(t, string(doc), "| Value | Field | Loads |") {
		for literal := range strings.SplitSeq(row[0], ", ") {
			for field := range strings.SplitSeq(row[1], ", ") {
				t.Run(literal+" into "+field, func(t *testing.T) {
					target, ok := types[field]
					require.True(t, ok, "the test has no field of type %s", field)
					v, err := target.decode(guideValue(t, strings.Trim(literal, "`")))
					reason, refused := strings.CutPrefix(row[2], "refused: ")
					if refused {
						require.ErrorIs(t, err, ErrValidation)
						reason, _, _ = strings.Cut(strings.TrimPrefix(reason, "a "), ",")
						assert.Contains(t, err.Error(), strings.TrimPrefix(reason, "no "))
						return
					}
					require.NoError(t, err)
					loads, _, _ := strings.Cut(strings.Trim(row[2], "`"), "`")
					assert.Equal(t, strings.Trim(loads, `"`), fmt.Sprint(v.Interface()))
				})
			}
		}
	}
}

// Every row of the guide's table of numbers as text decodes as it says.
func TestDecode_GuideTableOfNumbersAsText(t *testing.T) {
	doc, err := os.ReadFile("docs/schema.md")
	require.NoError(t, err)
	types := guideTypes()
	for _, row := range guideRows(t, string(doc), "| Field | Text | Value |") {
		for text := range strings.SplitSeq(row[1], ", ") {
			t.Run(text+" into "+row[0], func(t *testing.T) {
				target, ok := types[row[0]]
				require.True(t, ok, "the test has no field of type %s", row[0])
				v, err := target.decode(strings.Trim(text, "`"))
				require.NoError(t, err)
				want, _, _ := strings.Cut(strings.TrimPrefix(row[2], "mode "), ":")
				got := fmt.Sprint(v.Interface())
				mode, isMode := v.Interface().(fs.FileMode)
				if isMode {
					got = fmt.Sprintf("`%#o`", uint32(mode))
				}
				assert.Equal(t, want, got)
			})
		}
	}
}
