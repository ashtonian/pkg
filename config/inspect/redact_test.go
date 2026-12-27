package inspect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
)

type shapeConfig struct {
	Endpoint string            `config:"endpoint" sensitive:"false"`
	Values   []string          `config:"values"`
	Named    map[string]string `config:"named"`
}

func TestCredentialShapesAcrossDiagnostics(t *testing.T) {
	for _, tc := range configtest.CredentialExamples() {
		t.Run(tc.Name, func(t *testing.T) {
			value := tc.Input
			cfg, err := config.LoadSnapshot[shapeConfig](t.Context(), config.WithDefaults(map[string]any{
				"endpoint": value, "values": []string{value}, "named": map[string]string{"service": value},
			}))
			require.NoError(t, err)
			var buf bytes.Buffer
			for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
				buf.Reset()
				require.NoError(t, PrintRedacted(cfg.Config, WithWriter(&buf), WithFormat(format)))
				assert.NotContains(t, buf.String(), tc.Secret)
				if format == FormatTable {
					assert.Contains(t, buf.String(), tc.Keep)
				}
			}
			buf.Reset()
			require.NoError(t, PrintExplain(cfg.Config, cfg.Provenance, WithWriter(&buf), WithFormat(FormatJSON)))
			assert.NotContains(t, buf.String(), tc.Secret)
			tree, err := RedactedTreeChecked(cfg.Config)
			require.NoError(t, err)
			b, err := json.Marshal(tree)
			require.NoError(t, err)
			assert.NotContains(t, string(b), tc.Secret)
			changes, err := config.Diff(&shapeConfig{}, cfg.Config)
			require.NoError(t, err)
			for _, c := range changes {
				assert.NotContains(t, c.New.Text, tc.Secret)
				if strings.Contains(c.New.Text, "api.test") {
					assert.True(t, c.New.Redacted)
				}
			}
			raw, err := Tree(cfg.Config)
			require.NoError(t, err)
			assert.Equal(t, value, raw["endpoint"])
			assert.Equal(t, value, cfg.Config.Endpoint, "rendering cannot mutate the source")
		})
	}
}

// A URL held in an ordinary field prints and diffs without the credentials
// its query holds, and with the parameters that are not.
func TestURLQueryCredentialsAreRedacted(t *testing.T) {
	type settings struct {
		StorageURL string `config:"storage_url"`
		Mirror     string `config:"mirror"`
		Catalog    string `config:"catalog"`
	}
	load := func(t *testing.T, mark string) *settings {
		t.Helper()
		environ := func() []string {
			vars := []string{
				"APP_STORAGE_URL=https://account.blob.example.net/backups?sv=2024-11-04&se=2027-01-01&sp=rw&sig=" + mark + "-sig",
				"APP_MIRROR=https://s3.example.com/bucket/key?X-Amz-Credential=AKIAEXAMPLE&X-Amz-Signature=" + mark + "-amz",
				"APP_CATALOG=https://api.example.com/items?page=2&design=SHOWN-design",
			}
			return vars
		}
		cfg, err := config.Load[settings](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
		require.NoError(t, err)
		return cfg
	}
	cfg := load(t, "MARK1")

	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		var buf bytes.Buffer
		require.NoError(t, PrintRedacted(cfg, WithWriter(&buf), WithFormat(format)))
		assert.NotContains(t, buf.String(), "MARK", format)
		assert.Contains(t, buf.String(), "sig=[REDACTED]", format)
		assert.Contains(t, buf.String(), "sp=rw", format)
		assert.Contains(t, buf.String(), "design=SHOWN-design", format)
	}

	changes, err := config.Diff(cfg, load(t, "MARK2"))
	require.NoError(t, err)
	require.Len(t, changes, 2)
	for _, change := range changes {
		assert.NotContains(t, change.Old.Text, "MARK", change.Key)
		assert.NotContains(t, change.New.Text, "MARK", change.Key)
		assert.True(t, change.Old.Redacted, change.Key)
		assert.True(t, change.New.Redacted, change.Key)
	}

	text := config.RedactText("fetching https://account.blob.example.net/backups?sp=r&sig=MARK3-sig: 403")
	assert.Equal(t, "fetching https://account.blob.example.net/backups?sp=r&sig=[REDACTED] 403", text)
}

// An OAuth callback URL prints and diffs without its authorization code. A
// parameter that only holds the word code is shown.
func TestAnAuthorizationCodeInAURLIsRedacted(t *testing.T) {
	type settings struct {
		Callback string `config:"callback"`
		Lookup   string `config:"lookup"`
	}
	load := func(t *testing.T, mark string) *settings {
		t.Helper()
		environ := func() []string {
			vars := []string{
				"APP_CALLBACK=https://idp.example.com/callback?code=" + mark + "-code&state=xyz",
				"APP_LOOKUP=https://api.example.com/geo?country_code=SHOWN-country",
			}
			return vars
		}
		cfg, err := config.Load[settings](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
		require.NoError(t, err)
		return cfg
	}
	cfg := load(t, "MARK1")

	for _, format := range []string{FormatTable, FormatJSON, FormatYAML} {
		var buf bytes.Buffer
		require.NoError(t, PrintRedacted(cfg, WithWriter(&buf), WithFormat(format)))
		assert.NotContains(t, buf.String(), "MARK", format)
		assert.Contains(t, buf.String(), "code=[REDACTED]", format)
		assert.Contains(t, buf.String(), "state=xyz", format)
		assert.Contains(t, buf.String(), "country_code=SHOWN-country", format)
	}

	changes, err := config.Diff(cfg, load(t, "MARK2"))
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, "callback", changes[0].Key)
	assert.NotContains(t, changes[0].Old.Text, "MARK")
	assert.NotContains(t, changes[0].New.Text, "MARK")

	text := config.RedactText("exchanging https://idp.example.com/callback?code=MARK3-code&state=xyz: 400")
	assert.Equal(t, "exchanging https://idp.example.com/callback?code=[REDACTED]&state=xyz: 400", text)
}

func TestCredentialDefaultsAreWithheldInsteadOfChangingTemplates(t *testing.T) {
	type settings struct {
		Endpoint string `config:"endpoint" default:"https://alice:example-password@api.test/path"`
	}
	rows, err := Usage[settings]("")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.True(t, rows[0].Withheld)
	assert.Empty(t, rows[0].Default)
	doc := jsonSchemaOf[settings](t)
	assert.NotContains(t, configtest.SchemaProperty(t, doc, "endpoint"), "default")
	var buf bytes.Buffer
	require.NoError(t, PrintTemplate[settings]("", WithFormat(FormatJSON), WithWriter(&buf)))
	assert.NotContains(t, buf.String(), "example-password")
	var in map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &in))
	got, err := config.Decode[settings](t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, "https://alice:example-password@api.test/path", got.Endpoint)
}

func TestCredentialByteRepresentations(t *testing.T) {
	type settings struct {
		Data  []byte
		Fixed [10]byte
	}
	var cfg settings
	cfg.Data = []byte("Bearer abc")
	copy(cfg.Fixed[:], cfg.Data)
	tree, err := RedactedTreeChecked(&cfg)
	require.NoError(t, err)
	assert.Equal(t, "Bearer [REDACTED]", tree["data"])
	assert.Equal(t, "Bearer [REDACTED]", tree["fixed"])
	var buf bytes.Buffer
	require.NoError(t, PrintRedacted(&cfg, WithWriter(&buf)))
	assert.Equal(t, 2, strings.Count(buf.String(), "Bearer [REDACTED]"))
	compared, err := config.Diff(&settings{}, &cfg)
	require.NoError(t, err)
	for _, change := range compared {
		assert.True(t, change.New.Redacted)
		assert.Equal(t, "Bearer [REDACTED]", change.New.Text)
	}
	raw, err := Tree(&cfg)
	require.NoError(t, err)
	assert.Equal(t, "Bearer abc", raw["data"])
	assert.Len(t, raw["fixed"], 10)
}

// A usage row leaves a sensitive default out of its columns, and out of the
// field it carries when the row is printed.
func TestUsage_PrintedRowsWithholdASensitiveDefault(t *testing.T) {
	type settings struct {
		Password string `config:"password" default:"hunter2"`
	}
	rows, err := Usage[settings]("APP")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "hunter2", rows[0].Field.Tag.Get("default"))
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.NotContains(t, fmt.Sprintf(verb, rows), "hunter2", verb)
	}
}
