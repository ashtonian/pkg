package config

import (
	"fmt"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/configtest"
)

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
