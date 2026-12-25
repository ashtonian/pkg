package config

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type yamlDatabase struct {
	Host string `config:"host" default:"localhost"`
	Port int    `config:"port" default:"5432"`
}

type yamlConfig struct {
	Port    int          `config:"port" default:"8080"`
	Primary yamlDatabase `config:"primary"`
	Replica yamlDatabase `config:"replica"`
}

// loadNamed loads body from a file called name, whose path it returns.
func loadNamed(t *testing.T, name, body string, opts ...Option) (*yamlConfig, string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	configtest.WriteFile(t, path, body)
	cfg, err := Load[yamlConfig](t.Context(), append(opts, WithRequiredFile(path))...)
	return cfg, path, err
}

const hiddenMessage = " (the parser's message may quote the source and is not shown)"

// A YAML file is one document. Anything after it is refused rather than
// dropped, whether or not it parses, and the error quotes none of it.
func TestYAML_SecondDocumentIsRefused(t *testing.T) {
	const many = "it holds more than one YAML document, and a config file is one"
	for name, tc := range map[string]struct {
		body string
		at   string
		line int
	}{
		"second mapping":               {"port: 1\n---\nport: 2\n", " at line 2", 2},
		"after comments":               {"port: 1\n\n# next\n---\n# more\nport: 2\n", " at line 4", 4},
		"after an explicit first":      {"---\nport: 1\n---\nport: 2\n", " at line 3", 3},
		"after an empty first":         {"---\n---\nport: 2\n", " at line 2", 2},
		"empty, after a trailing ---":  {"port: 1\n---\n", " at line 2", 2},
		"after a document end and one": {"port: 1\n...\n---\nport: 2\n", " at line 3", 3},
		"unmarked, after ...":          {"port: 1\n...\nport: 2\n", " at line 2", 2},
		"that does not parse":          {"port: 1\n---\nport: [" + configtest.LeakedSecret + "\n", " at line 2", 2},
		"that no line is given for":    {"port: 1\n---\nport: *" + configtest.LeakedSecret + "\n", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, path, err := loadNamed(t, "c.yaml", tc.body)
			require.ErrorIs(t, err, ErrFileParse)
			assert.Nil(t, cfg)
			var pe *ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.line, pe.Line)
			assert.Equal(t, path+" does not parse"+tc.at+": "+many, pe.Error())
			assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		})
	}
}

func TestYAML_OneDocumentLoads(t *testing.T) {
	defaults := yamlDatabase{Host: "localhost", Port: 5432}
	remote := yamlDatabase{Host: "db.example.com", Port: 5432}
	for name, tc := range map[string]struct {
		body string
		want yamlConfig
	}{
		"empty":                {"", yamlConfig{Port: 8080, Primary: defaults, Replica: defaults}},
		"comments alone":       {"# nothing\n", yamlConfig{Port: 8080, Primary: defaults, Replica: defaults}},
		"a marker alone":       {"---\n", yamlConfig{Port: 8080, Primary: defaults, Replica: defaults}},
		"leading and trailing": {"# c\n---\nport: 3\n...\n# end\n\n", yamlConfig{Port: 3, Primary: defaults, Replica: defaults}},
		"repeated ends":        {"port: 3\n...\n...\n", yamlConfig{Port: 3, Primary: defaults, Replica: defaults}},
		"a directive":          {"%YAML 1.1\n---\nport: 3\n", yamlConfig{Port: 3, Primary: defaults, Replica: defaults}},
		"an alias":             {"primary: &db\n  host: db.example.com\nreplica: *db\n", yamlConfig{Port: 8080, Primary: remote, Replica: remote}},
		"a merge key": {
			"primary: &db\n  host: db.example.com\nreplica:\n  <<: *db\n  port: 1\n",
			yamlConfig{Port: 8080, Primary: remote, Replica: yamlDatabase{Host: "db.example.com", Port: 1}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _, err := loadNamed(t, "c.yaml", tc.body)
			require.NoError(t, err)
			assert.Equal(t, tc.want, *cfg)
		})
	}
}

// What was a parse error with a line still is.
func TestYAML_RefusedDocumentKeepsItsLine(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		line int
	}{
		"duplicate key":    {"port: 1\nport: 2\n", 2},
		"scalar root":      {"5\n", 1},
		"list root":        {"- 1\n", 1},
		"tab indentation":  {"primary:\n\thost: x\n", 2},
		"unterminated":     {"port: 1\nprimary: [a\n", 1},
		"credential in it": {"port: 1\n" + configtest.LeakedSecret + "\n", 2},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := loadNamed(t, "c.yaml", tc.body)
			var pe *ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, tc.line, pe.Line)
			assert.False(t, pe.Unregistered)
			assert.Contains(t, pe.Error(), hiddenMessage)
			assert.NotContains(t, err.Error(), configtest.LeakedSecret)
		})
	}
}

// failingParser rejects everything.
type failingParser struct{ kvParser }

func (failingParser) Unmarshal([]byte) (map[string]any, error) {
	err := errors.New("line 1: no")
	return nil, err
}

// A file read as YAML only because its suffix has no parser says so when it
// does not parse, and nothing says so when the caller chose the parser.
func TestFileParser_UnregisteredSuffixIsNamed(t *testing.T) {
	const toml = "[server]\nport = 1\n"
	for name, tc := range map[string]struct {
		file string
		opts []Option
		want string
	}{
		"no parser for the suffix": {"c.toml", nil, "; it was read as YAML: no parser is registered for .toml (see WithFileParser)"},
		"upper case":               {"C.TOML", nil, "; it was read as YAML: no parser is registered for .toml (see WithFileParser)"},
		"no suffix":                {"config", nil, "; it was read as YAML: its name has no suffix (see WithFileParser)"},
		"the suffix's removed":     {"c.yaml", []Option{WithFileParser(".yaml", nil)}, "; it was read as YAML: no parser is registered for .yaml (see WithFileParser)"},
		"the default's removed":    {"c.toml", []Option{WithFileParser("", nil)}, "; it was read as YAML: no parser is registered for .toml (see WithFileParser)"},
		"built in":                 {"c.yaml", nil, ""},
		"registered":               {"c.toml", []Option{WithFileParser(".toml", failingParser{})}, ""},
		"registered for the rest":  {"c.toml", []Option{WithFileParser("", failingParser{})}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, path, err := loadNamed(t, tc.file, toml, tc.opts...)
			require.ErrorIs(t, err, ErrFileParse)
			var pe *ParseError
			require.ErrorAs(t, err, &pe)
			assert.Equal(t, path+" does not parse at line 1"+hiddenMessage+tc.want, pe.Error())
			assert.Equal(t, tc.want != "", pe.Unregistered)
		})
	}
}

func TestFileParser_UnregisteredSuffixIsYAML(t *testing.T) {
	cfg, _, err := loadNamed(t, "app.conf", "port: 3\n")
	require.NoError(t, err)
	assert.Equal(t, 3, cfg.Port)
}

// A provider's bytes have no suffix to register.
func TestParseError_ProviderHasNoSuffix(t *testing.T) {
	_, err := Load[yamlConfig](t.Context(), WithBaseProvider(configtest.RawBytes("x"), failingParser{}))
	require.ErrorIs(t, err, ErrSource)
	var pe *ParseError
	require.ErrorAs(t, err, &pe)
	assert.Equal(t, "base provider 0 does not parse at line 1"+hiddenMessage, pe.Error())
}

type emptyYAMLServer struct {
	Host string `config:"host" default:"localhost"`
	Port int    `config:"port" default:"8080" validate:"min=1"`
}

type emptyYAMLConfig struct {
	Name    string                      `config:"name" default:"svc"`
	Tags    []string                    `config:"tags" default:"a,b"`
	Labels  map[string]string           `config:"labels" default:"team=core"`
	Server  emptyYAMLServer             `config:"server"`
	Servers []emptyYAMLServer           `config:"servers"`
	Named   map[string]*emptyYAMLServer `config:"named"`
}

// loadYAMLFiles loads T from files holding bodies, each above the one before.
func loadYAMLFiles[T any](t *testing.T, bodies ...string) (Snapshot[T], error) {
	t.Helper()
	dir := t.TempDir()
	paths := make([]string, len(bodies))
	for i, body := range bodies {
		paths[i] = filepath.Join(dir, string(rune('a'+i))+".yaml")
		configtest.WriteFile(t, paths[i], body)
	}
	snap, err := LoadSnapshot[T](t.Context(), WithRequiredFiles(paths...))
	return snap, err
}

func TestLoad_EmptyYAMLValueSetsNothing(t *testing.T) {
	defaults := func(change func(*emptyYAMLConfig)) emptyYAMLConfig {
		cfg := emptyYAMLConfig{
			Name:   "svc",
			Tags:   []string{"a", "b"},
			Labels: map[string]string{"team": "core"},
			Server: emptyYAMLServer{Host: "localhost", Port: 8080},
		}
		if change != nil {
			change(&cfg)
		}
		return cfg
	}
	server := emptyYAMLServer{Host: "localhost", Port: 8080}
	tests := []struct {
		name, body string
		want       emptyYAMLConfig
	}{
		{"keys at the root", "name:\ntags:\nlabels:\n", defaults(nil)},
		{"a section with every key commented out", "server:\n  # host: example.com\n  # port: 1\n", defaults(nil)},
		{"a key in a section", "server:\n  host: h\n  port:\n", defaults(func(c *emptyYAMLConfig) { c.Server.Host = "h" })},
		{"every key of a section", "server:\n  host:\n  port:\n", defaults(nil)},
		{"a key in a list element", "servers:\n  - host: h\n    port:\n", defaults(func(c *emptyYAMLConfig) {
			c.Servers = []emptyYAMLServer{{Host: "h", Port: 8080}}
		})},
		{"a key in a map entry", "named:\n  a:\n    port:\n", defaults(func(c *emptyYAMLConfig) {
			c.Named = map[string]*emptyYAMLServer{"a": &server}
		})},
		{"a map entry", "named:\n  a:\n  b: {}\n", defaults(func(c *emptyYAMLConfig) {
			c.Named = map[string]*emptyYAMLServer{"b": &server}
		})},
		{"flow style", "{name: , server: {host, port: 1}}\n", defaults(func(c *emptyYAMLConfig) { c.Server.Port = 1 })},
		{"an anchor and its alias", "x-name: &name\nname: *name\n", defaults(nil)},
		{"a key beside a merge", "x-server: &s\n  port: 1\nserver:\n  <<: *s\n  port:\n", defaults(func(c *emptyYAMLConfig) { c.Server.Port = 1 })},
		{"an empty document", "---\n", defaults(nil)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snap, err := loadYAMLFiles[emptyYAMLConfig](t, tt.body)
			require.NoError(t, err)
			assert.Equal(t, tt.want, *snap.Config)
		})
	}
}

// An empty value is in no report: it leaves a lower file's value in force,
// and one under a key no field reads is not unknown.
func TestLoad_EmptyYAMLValueIsNoInput(t *testing.T) {
	snap, err := loadYAMLFiles[emptyYAMLConfig](t, "name: low\nserver:\n  port: 1\n", "name:\nserver:\nnmae:\n")
	require.NoError(t, err)
	assert.Equal(t, "low", snap.Config.Name)
	assert.Equal(t, 1, snap.Config.Server.Port)
	assert.Empty(t, snap.Shadowed)
	assert.Equal(t, "a.yaml", filepath.Base(snap.Provenance["name"].Input.Name))
}

// A null the file writes clears what is beneath it, however it is spelled,
// and an empty list item holds its place as one.
func TestLoad_WrittenYAMLNullClears(t *testing.T) {
	for _, null := range []string{"null", "Null", "NULL", "~", "!!null"} {
		t.Run(null, func(t *testing.T) {
			snap, err := loadYAMLFiles[emptyYAMLConfig](t, "name: low\n", "name: "+null+"\ntags: "+null+"\nlabels: "+null+"\nnamed:\n  a: "+null+"\n")
			require.NoError(t, err)
			assert.Empty(t, snap.Config.Name)
			assert.Empty(t, snap.Config.Tags)
			assert.Empty(t, snap.Config.Labels)
			assert.Equal(t, map[string]*emptyYAMLServer{"a": nil}, snap.Config.Named)
		})
	}

	type list struct {
		Items []*int `config:"items"`
	}
	snap, err := loadYAMLFiles[list](t, "items:\n  -\n  - 2\n")
	require.NoError(t, err)
	require.Len(t, snap.Config.Items, 2)
	assert.Nil(t, snap.Config.Items[0])

	empty, err := loadYAMLFiles[emptyYAMLConfig](t, "name: \"\"\n")
	require.NoError(t, err)
	assert.Empty(t, empty.Config.Name, "quoted empty text is a value")
}

func TestLoad_EmptyYAMLValueIsStillParsed(t *testing.T) {
	tests := []struct {
		name, body string
		line       int
	}{
		{"set, then empty", "name: a\nname:\n", 2},
		{"empty, then set", "name:\nname: a\n", 2},
		{"empty twice", "name:\nname:\n", 2},
		{"a merge of nothing", "server:\n  <<:\n", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadYAMLFiles[emptyYAMLConfig](t, tt.body)
			require.ErrorIs(t, err, ErrFileParse)
			var parseErr *ParseError
			require.ErrorAs(t, err, &parseErr)
			assert.Equal(t, tt.line, parseErr.Line)
		})
	}
}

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
