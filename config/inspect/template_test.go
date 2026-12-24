package inspect

import (
	"bytes"
	"io/fs"
	"math"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
)

type tmplDB struct {
	Host     string `config:"host" default:"localhost" desc:"Database host"`
	MaxConns int    `config:"max_conns" default:"25"`
	Password string `config:"password" default:"dev-pass"`
}

type tmplLimits struct {
	Rate  int           `config:"rate" default:"100" desc:"Requests per second"`
	Burst time.Duration `config:"burst" default:"1s"`
}

type tmplItem struct {
	Name string `config:"name"`
	Port int    `config:"port" default:"80"`
}

type TmplBase struct {
	Region string `config:"region" default:"us-east-1"`
}

type tmplEmpty struct {
	X string `config:"x"`
}

type tmplCfg struct {
	TmplBase `config:",squash"`
	Name     string                `config:"name" validate:"required" desc:"Service name"`
	Port     int                   `config:"port" default:"8080" desc:"HTTP listen port"`
	Timeout  time.Duration         `config:"timeout" default:"30s"`
	Tags     []string              `config:"tags" default:"web,api"`
	Debug    bool                  `config:"debug" default:"false"`
	Ratio    float64               `config:"ratio" default:"0.5"`
	Started  time.Time             `config:"started" default:"2026-01-02T03:04:05Z"`
	DB       tmplDB                `config:"db" desc:"Primary database"`
	Opt      *tmplLimits           `config:"opt"`
	Empty    tmplEmpty             `config:"empty"`
	Features map[string]tmplLimits `config:"features"`
	Labels   map[string]string     `config:"labels"`
	Items    []tmplItem            `config:"items"`
	Value    any                   `config:"value"`
	Secret   string                `config:"secret" sensitive:"true" default:"s3"`
}

// A template loads as the defaults: the file a struct generates, loaded with
// strict keys, gives the config no source at all gives.
func TestPrintTemplate_LoadsAsTheDefaults(t *testing.T) {
	want, err := config.Load[tmplCfg](t.Context(), config.WithSkipValidation())
	require.NoError(t, err)
	for _, format := range []string{FormatYAML, FormatJSON} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, PrintTemplate[tmplCfg]("APP", WithWriter(&buf), WithFormat(format)))
			file := filepath.Join(t.TempDir(), "config."+format)
			configtest.WriteFile(t, file, buf.String())
			got, err := config.Load[tmplCfg](t.Context(), config.WithRequiredFile(file), config.WithSkipValidation())
			require.NoError(t, err)
			changes, err := config.Diff(want, got)
			require.NoError(t, err)
			assert.Empty(t, changes)
		})
	}
}

func TestPrintTemplate_WritesEveryKey(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, PrintTemplate[tmplCfg]("APP", WithWriter(&buf)))
	out := buf.String()
	for _, want := range []string{
		"# HTTP listen port\n# int; env APP_PORT\nport: 8080\n",
		"timeout: 30s\n",
		"tags:\n  - web\n  - api\n",
		"started: \"2026-01-02T03:04:05Z\"\n",
		"# Service name\n# string, required; env APP_NAME\n# name:\n",
		"# Primary database\ndb:\n  # Database host\n  # string; env APP_DB_HOST\n  host: localhost\n",
		"  # string, sensitive; env APP_DB_PASSWORD\n  # password:\n",
		"opt:\n  # Requests per second\n  # int; env APP_OPT_RATE\n  rate: 100\n",
		"# empty:\n#   # string; env APP_EMPTY_X\n#   x:\n",
		"# features:\n#   <name>:\n#     # Requests per second\n#     # int; env APP_FEATURES_<KEY>_RATE\n#     rate: 100\n",
		"# labels:\n#   # env APP_LABELS_<KEY>\n#   <name>: <string>\n",
		"# items:\n#   # string\n#   - name:\n#     # int\n#     port: 80\n",
		"# string, sensitive; env APP_SECRET\n# secret:\n",
	} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "dev-pass")
	assert.NotContains(t, out, "s3\n")

	buf.Reset()
	require.NoError(t, PrintTemplate[tmplCfg]("", WithWriter(&buf)))
	assert.NotContains(t, buf.String(), "env ")
}

func TestPrintTemplate_RefusesADefaultThatDoesNotDecode(t *testing.T) {
	type cfg struct {
		Port int `config:"port" default:"eighty"`
	}
	err := PrintTemplate[cfg]("", WithWriter(&bytes.Buffer{}))
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'port'")
	require.Error(t, PrintTemplate[tmplCfg]("", WithWriter(&bytes.Buffer{}), WithFormat(FormatTable)))
}

func loadedTmpl(t *testing.T) *tmplCfg {
	t.Helper()
	cfg, err := config.Load[tmplCfg](t.Context(), config.WithSkipValidation())
	require.NoError(t, err)
	cfg.Name = "api"
	cfg.Features = map[string]tmplLimits{"audit": {Rate: 5, Burst: time.Second}}
	cfg.Labels = map[string]string{"team": "core", "a.b": "x"}
	cfg.Items = []tmplItem{{Name: "a", Port: 81}}
	cfg.DB.Password = "SECRET_DB"
	cfg.Secret = "SECRET_TAGGED"
	return cfg
}

// RedactedTree marshals to a file that loads back as the config, apart from
// what it redacted.
func TestRedactedTree_LoadsBack(t *testing.T) {
	cfg := loadedTmpl(t)
	tree := RedactedTree(cfg)
	assert.Equal(t, "30s", tree["timeout"])
	assert.Equal(t, int64(8080), tree["port"])
	assert.Equal(t, redact.Placeholder, tree["secret"])
	assert.Equal(t, redact.Placeholder, tree["db"].(map[string]any)["password"])

	b, err := yaml.Marshal(tree)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "SECRET_")
	file := configtest.WriteYAML(t, string(b))
	got, err := config.Load[tmplCfg](t.Context(), config.WithRequiredFile(file), config.WithSkipValidation())
	require.NoError(t, err)
	changes, err := config.Diff(cfg, got)
	require.NoError(t, err)
	for _, c := range changes {
		assert.True(t, c.Field.Sensitive, "only redacted keys differ: %s", c.Key)
	}
}

func TestPrintRedacted_YAML(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, PrintRedacted(loadedTmpl(t), WithWriter(&buf), WithFormat(FormatYAML)))
	out := buf.String()
	for _, want := range []string{
		"region: us-east-1\nname: api\nport: 8080\ntimeout: 30s\n",
		"db:\n  host: localhost\n  max_conns: 25\n  password: '[REDACTED]'\n",
		"features:\n  audit:\n    rate: 5\n    burst: 1s\n",
		"labels:\n  a.b: x\n  team: core\n",
		"items:\n  - name: a\n    port: 81\n",
		"value: null\n",
	} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "SECRET_")
}

// PrintEnv writes the variables the loader reads; loading them gives the
// config back, apart from secrets and keys no variable sets.
func TestPrintEnv(t *testing.T) {
	cfg := loadedTmpl(t)
	var buf bytes.Buffer
	require.NoError(t, PrintEnv(cfg, "APP", WithWriter(&buf)))
	out := buf.String()
	for _, want := range []string{
		"export APP_PORT='8080'\n",
		"export APP_TIMEOUT='30s'\n",
		"export APP_TAGS='web,api'\n",
		"export APP_DB_HOST='localhost'\n",
		"# db.password is sensitive and not shown\n# export APP_DB_PASSWORD=\n",
		"export APP_FEATURES_AUDIT_RATE='5'\n",
		"export APP_LABELS_TEAM='core'\n",
		`# labels["a.b"]: no variable sets it alone; set it in a config file` + "\n",
		"# items: no variable sets it; set it in a config file\n",
		"# value is null; no variable sets that\n",
	} {
		assert.Contains(t, out, want)
	}
	assert.NotContains(t, out, "SECRET_")

	var environ []string
	for line := range strings.Lines(out) {
		rest, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "export ")
		if ok {
			name, quoted, _ := strings.Cut(rest, "=")
			value := strings.ReplaceAll(strings.Trim(quoted, "'"), `'\''`, "'")
			environ = append(environ, name+"="+value)
		}
	}
	got, err := config.Load[tmplCfg](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return environ }), config.WithSkipValidation())
	require.NoError(t, err)
	assert.Equal(t, cfg.Port, got.Port)
	assert.Equal(t, cfg.Tags, got.Tags)
	assert.Equal(t, cfg.Features["audit"], got.Features["audit"])
	assert.Equal(t, "core", got.Labels["team"])
	assert.Equal(t, cfg.Started, got.Started)

	require.Error(t, PrintEnv(cfg, ""))
}

type envoutConfig struct {
	Name   string            `config:"name" default:"svc"`
	Tags   []string          `config:"tags" default:"a,b"`
	Labels map[string]string `config:"labels" default:"team=core"`
	Routes []string          `config:"routes" default:"[\"/\"]" format:"json"`
	Addr   netip.Addr        `config:"addr" default:"192.0.2.1"`
	Mode   fs.FileMode       `config:"mode" default:"0600"`
	Modes  []fs.FileMode     `config:"modes"`
	Ratio  float64           `config:"ratio" default:"0.5"`
	Ratios []float64         `config:"ratios"`
}

// PrintEnv exports only what a variable sets as it is: an empty variable is
// not set and no source sets an infinity, so neither is exported, and a file
// mode is written in octal, as its text is read.
func TestPrintEnv_WritesTextTheLoadReadsBack(t *testing.T) {
	var buf bytes.Buffer
	unset := envoutConfig{Tags: []string{}, Labels: map[string]string{"team": ""}, Routes: []string{}, Ratio: math.Inf(1), Ratios: []float64{1, math.NaN()}, Modes: []fs.FileMode{}}
	require.NoError(t, PrintEnv(unset, "APP", WithWriter(&buf)))
	assert.Equal(t, `# name is empty; no variable sets that
# tags is empty; no variable sets that
# labels["team"] is empty; no variable sets that
export APP_ROUTES='[]'
# addr is empty; no variable sets that
export APP_MODE='0'
# modes is empty; no variable sets that
# ratio is +Inf; no variable sets that
# ratios: its list cannot be represented by a variable; set it in a config file
`, buf.String())

	buf.Reset()
	set := envoutConfig{
		Name: "api", Tags: []string{"c"}, Labels: map[string]string{"team": "edge"}, Routes: []string{},
		Addr: netip.MustParseAddr("192.0.2.7"), Mode: 0o644, Modes: []fs.FileMode{0o600, 0o755}, Ratio: 0.25, Ratios: []float64{1},
	}
	require.NoError(t, PrintEnv(set, "APP", WithWriter(&buf)))
	assert.Contains(t, buf.String(), "export APP_MODE='0644'\nexport APP_MODES='0600,0755'\n")
	var environ []string
	for line := range strings.Lines(buf.String()) {
		environ = append(environ, strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(line), "export "), "'", ""))
	}
	got, err := config.Load[envoutConfig](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(func() []string { return environ }))
	require.NoError(t, err)
	assert.Equal(t, set, *got)
}

type modeDefault struct {
	Mode fs.FileMode `config:"mode"`
}

func (c *modeDefault) SetDefaults() { c.Mode = 0o640 }

// A file mode's default set in code is listed as its text is read, so the
// environment template loads as the defaults.
func TestPrintUsage_FileModeDefaultIsOctal(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, PrintUsage[modeDefault]("APP", WithWriter(&buf), WithFormat(FormatEnv)))
	assert.Contains(t, buf.String(), "export APP_MODE='0640'\n")
}
