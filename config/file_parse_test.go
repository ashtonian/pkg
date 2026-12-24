package config

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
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
