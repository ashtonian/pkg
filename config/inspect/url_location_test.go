package inspect

import (
	"bytes"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"

	"github.com/ashtonian/pkg/config"
)

type remotes struct {
	API     *url.URL           `config:"api" desc:"Where requests go."`
	Base    url.URL            `config:"base" default:"https://example.com/base"`
	Mirrors []url.URL          `config:"mirrors"`
	Named   map[string]url.URL `config:"named"`
	Zone    *time.Location     `config:"zone" default:"Europe/Paris"`
}

// The password a URL was loaded with is in no output, and the rest of the
// URL is in each.
func TestPrinters_WithholdAURLsPassword(t *testing.T) {
	file := configtest.WriteYAML(t, `
api: https://svc:hunter2@api.example.com/v1
mirrors: [https://svc:hunter2@a.example.com, //svc:hunter2@b.example.com]
`)
	environ := configtest.NewEnvironment(
		"APP_API=https://svc:hunter2@api.example.com/v1",
		"APP_MIRRORS=https://svc:hunter2@a.example.com,//svc:hunter2@b.example.com",
	)
	const shownAPI = "https://svc:[REDACTED]@api.example.com/v1"
	for source, opts := range map[string][]config.Option{
		"file":        {config.WithRequiredFile(file)},
		"environment": {config.WithEnvPrefix("APP"), config.WithEnviron(environ.Environ)},
	} {
		cfg, err := config.Load[remotes](t.Context(), opts...)
		require.NoError(t, err)
		for _, format := range []string{FormatTable, FormatYAML, FormatJSON} {
			t.Run(source+"/"+format, func(t *testing.T) {
				var buf bytes.Buffer
				err := PrintRedacted(cfg, WithWriter(&buf), WithFormat(format))
				require.NoError(t, err)
				assert.NotContains(t, buf.String(), "hunter2")
				for _, shown := range []string{shownAPI, "https://svc:[REDACTED]@a.example.com", "//svc:[REDACTED]@b.example.com", "https://example.com/base", "Europe/Paris"} {
					assert.Contains(t, buf.String(), shown)
				}
			})
		}
		t.Run(source+"/env", func(t *testing.T) {
			var buf bytes.Buffer
			err := PrintEnv(cfg, "APP", WithWriter(&buf))
			require.NoError(t, err)
			assert.NotContains(t, buf.String(), "hunter2")
			assert.Contains(t, buf.String(), "# api holds a credential, which is not shown\n# export APP_API='"+shownAPI+"'\n")
			assert.Contains(t, buf.String(), "\nexport APP_BASE='https://example.com/base'\n")
			assert.Contains(t, buf.String(), "\n# mirrors holds sensitive values and is not shown\n")
			assert.Contains(t, buf.String(), "\nexport APP_ZONE='Europe/Paris'\n")
		})
	}
}

func TestRedactedMap_AListsNilURLs(t *testing.T) {
	type cfg struct {
		Mirrors []*url.URL `config:"mirrors"`
	}
	in := cfg{Mirrors: []*url.URL{{Scheme: "https", Host: "a.example.com"}, nil}}
	assert.Equal(t, map[string]string{"mirrors": "[https://a.example.com <nil>]"}, RedactedMap(in))
}

func TestRedactedMap_URLsAndLocationsAreTheirText(t *testing.T) {
	cfg := remotes{Mirrors: []url.URL{{Scheme: "https", Host: "a.example.com"}, {Scheme: "https", Host: "b.example.com"}}, Zone: time.UTC}
	assert.Equal(t, map[string]string{
		"api": "<nil>", "base": "", "mirrors": "[https://a.example.com https://b.example.com]", "named": "map[]", "zone": "UTC",
	}, RedactedMap(cfg))
}

// A zero URL has no text, and no variable sets one.
func TestPrintEnv_AZeroURLIsNotExported(t *testing.T) {
	var buf bytes.Buffer
	err := PrintEnv(remotes{Mirrors: []url.URL{}, Zone: time.UTC}, "APP", WithWriter(&buf))
	require.NoError(t, err)
	assert.Equal(t, `# api is null; no variable sets that
# base is empty; no variable sets that
# mirrors is empty; no variable sets that
# named is null; no variable sets that
export APP_ZONE='UTC'
`, buf.String())
}

// Text of several lines that holds a credential stays out of PrintEnv whole:
// a shell reading the comment would run its second line.
func TestPrintEnv_NeverSplitsACommentedValue(t *testing.T) {
	type cfg struct {
		Motd string `config:"motd"`
	}
	var buf bytes.Buffer
	err := PrintEnv(cfg{Motd: "https://svc:hunter2@api.example.com\nrm -rf /tmp/x"}, "APP", WithWriter(&buf))
	require.NoError(t, err)
	assert.Equal(t, "# motd is sensitive and not shown\n# export APP_MOTD=\n", buf.String())
}

func TestTree_URLsAndLocationsRoundTrip(t *testing.T) {
	want, err := config.Decode[remotes](t.Context(), map[string]any{
		"api":     "https://svc:hunter2@api.example.com/v1?q=a%20b#top",
		"mirrors": []any{"https://a.example.com", "//b.example.com/%2Fescaped"},
		"named":   map[string]any{"eu": "https://eu.example.com"},
		"zone":    "America/Chicago",
	})
	require.NoError(t, err)
	tree, err := Tree(want)
	require.NoError(t, err)
	assert.Equal(t, "https://svc:hunter2@api.example.com/v1?q=a%20b#top", tree["api"])
	assert.Equal(t, "America/Chicago", tree["zone"])
	got, err := config.Decode[remotes](t.Context(), tree)
	require.NoError(t, err)
	changes, err := config.Diff(want, got)
	require.NoError(t, err)
	assert.Empty(t, changes)
	assert.Equal(t, want.API, got.API)
}

func TestPrintTemplate_URLsAndLocationsRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	err := PrintTemplate[remotes]("APP", WithWriter(&buf))
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "\nbase: https://example.com/base\n")
	assert.Contains(t, buf.String(), "\nzone: Europe/Paris\n")
	assert.Contains(t, buf.String(), "# *url.URL; env APP_API\n# api:")
	got, err := config.Load[remotes](t.Context(), config.WithRequiredFile(configtest.WriteYAML(t, buf.String())))
	require.NoError(t, err)
	want, err := config.Load[remotes](t.Context())
	require.NoError(t, err)
	changes, err := config.Diff(want, got)
	require.NoError(t, err)
	assert.Empty(t, changes)
}

func TestUsageAndJSONSchema_AURLAndALocationAreText(t *testing.T) {
	rows, err := Usage[remotes]("APP")
	require.NoError(t, err)
	got := map[string][2]string{}
	for _, row := range rows {
		got[row.Key] = [2]string{row.Env, row.Default}
	}
	assert.Equal(t, [2]string{"APP_API", ""}, got["api"])
	assert.Equal(t, [2]string{"APP_BASE", "https://example.com/base"}, got["base"])
	assert.Equal(t, [2]string{"APP_ZONE", "Europe/Paris"}, got["zone"])
	assert.NotContains(t, got, "api.host")

	doc := jsonSchemaOf[remotes](t)
	api := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "api"))
	assert.Equal(t, map[string]any{"type": "string", "format": "uri", "x-config-type": "url.URL"}, api)
	zone := configtest.SchemaNonNull(t, configtest.SchemaProperty(t, doc, "zone"))
	assert.Equal(t, map[string]any{"type": "string", "x-config-type": "time.Location"}, zone)
	assert.Equal(t, "https://example.com/base", configtest.SchemaProperty(t, doc, "base")["default"])
}
