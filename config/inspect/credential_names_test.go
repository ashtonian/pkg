package inspect

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/configtest"
	"github.com/ashtonian/pkg/config/internal/redact"
)

// A field whose name only contains a credential word's letters keeps its
// value in every redacted output; one whose words include it does not.
func TestRedactedMap_JudgesFieldNamesByWords(t *testing.T) {
	type cfg struct {
		Keyspace  string `config:"keyspace"`
		Tokenizer string `config:"tokenizer"`
		Spinning  string `config:"spinning"`
		Salted    string `config:"salted"`
		APIKey    string `config:"api_key"`
	}
	got := RedactedMap(cfg{Keyspace: "events", Tokenizer: "unicode", Spinning: "fast", Salted: "lightly", APIKey: "k-123"})
	assert.Equal(t, map[string]string{
		"keyspace": "events", "tokenizer": "unicode", "spinning": "fast", "salted": "lightly", "api_key": redact.Placeholder,
	}, got)
}

type namedCredentials struct {
	JWT        string            `config:"jwt"`
	Bearer     string            `config:"bearer"`
	WebhookURL string            `config:"webhook_url"`
	Salt       string            `config:"salt"`
	OTP        string            `config:"otp"`
	TOTP       string            `config:"totp"`
	Passcode   string            `config:"passcode"`
	PIN        string            `config:"pin"`
	HMAC       string            `config:"hmac"`
	SAS        string            `config:"sas"`
	Signature  string            `config:"signature"`
	License    string            `config:"license"`
	Assertion  string            `config:"client_assertion"`
	Extra      map[string]string `config:"extra"`
}

func newNamedCredentials(mark string) namedCredentials {
	creds := namedCredentials{
		JWT: mark, Bearer: mark, WebhookURL: "https://hooks.example.com/services/" + mark, Salt: mark, OTP: mark, TOTP: mark,
		Passcode: mark, PIN: mark, HMAC: mark, SAS: mark, Signature: mark, License: mark, Assertion: mark,
		Extra: map[string]string{"webhook": mark, "otp": mark, "user_pin": mark},
	}
	return creds
}

// These values have no shape that gives them away: only their names do.
func TestCredentialNames_WithheldByEveryPrinter(t *testing.T) {
	cfg := newNamedCredentials("MARK-one")
	for _, format := range []string{FormatTable, FormatYAML, FormatJSON} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			err := PrintRedacted(cfg, WithWriter(&buf), WithFormat(format))
			require.NoError(t, err)
			assert.NotContains(t, buf.String(), "MARK")
			assert.Contains(t, buf.String(), "webhook_url")
		})
	}
	t.Run("env", func(t *testing.T) {
		var buf bytes.Buffer
		err := PrintEnv(cfg, "APP", WithWriter(&buf))
		require.NoError(t, err)
		assert.NotContains(t, buf.String(), "MARK")
		assert.Contains(t, buf.String(), "APP_WEBHOOK_URL")
	})
	t.Run("diff", func(t *testing.T) {
		next := newNamedCredentials("MARK-two")
		changes, err := config.Diff(&cfg, &next)
		require.NoError(t, err)
		assert.Len(t, changes, 16)
		assert.NotContains(t, fmt.Sprintf("%+v", changes), "MARK")
	})
}

// The name decides only for a value that can hold text, and only until a tag
// says otherwise.
func TestCredentialNames_TagsAndTypesDecideFirst(t *testing.T) {
	type cfg struct {
		PIN        int    `config:"pin"`
		OTPDigits  int    `config:"otp_digits"`
		WebhookURL string `config:"webhook_url" sensitive:"false"`
	}
	got := RedactedMap(cfg{PIN: 13, OTPDigits: 6, WebhookURL: "https://hooks.example.com/public"})
	assert.Equal(t, map[string]string{"pin": "13", "otp_digits": "6", "webhook_url": "https://hooks.example.com/public"}, got)
}

type keyNamedCredentials struct {
	Upstream string `config:"api_token" default:"MARK-default"`
	Stripe   string `config:"stripe_secret_key"`
	Conn     string `config:"db_password" env:"DB_PASSWORD"`
	Legacy   string `config:"legacy" alias:"old_passphrase"`
	Broker   string `config:"broker" env:"BROKER_URL,BROKER_AUTH_TOKEN"`
	APIToken string `config:"upstream"`
	Region   string `config:"region"`
	Lifetime int    `config:"token_ttl_seconds"`
	Prefix   string `config:"key_prefix" env:"KEY_PREFIX" sensitive:"false"`
	Zoo      string `config:"monkey" alias:"keyspace" env:"TOKENIZER"`
}

func loadKeyNamedCredentials(t *testing.T, mark string) *keyNamedCredentials {
	t.Helper()
	environ := func() []string {
		vars := []string{
			"APP_API_TOKEN=" + mark + "-api_token",
			"APP_STRIPE_SECRET_KEY=" + mark + "-stripe_secret_key",
			"DB_PASSWORD=" + mark + "-db_password",
			"APP_LEGACY=" + mark + "-alias",
			"BROKER_AUTH_TOKEN=" + mark + "-env",
			"APP_UPSTREAM=" + mark + "-goname",
			"APP_REGION=SHOWN-region",
			"APP_TOKEN_TTL_SECONDS=3600",
			"APP_KEY_PREFIX=SHOWN-prefix",
			"APP_MONKEY=SHOWN-monkey",
		}
		return vars
	}
	cfg, err := config.Load[keyNamedCredentials](t.Context(), config.WithEnvPrefix("APP"), config.WithEnviron(environ))
	require.NoError(t, err)
	return cfg
}

// A field is a credential's by any name it is known by: its Go name, its key,
// a former key or a variable. A printout shows the key and the variable, not
// the Go name behind them.
func TestKeyNamedCredentialsAreRedacted(t *testing.T) {
	cfg := loadKeyNamedCredentials(t, "MARK1")
	shown := []string{"SHOWN-region", "3600", "SHOWN-prefix", "SHOWN-monkey"}
	for _, format := range []string{FormatTable, FormatYAML, FormatJSON} {
		t.Run(format, func(t *testing.T) {
			var buf bytes.Buffer
			require.NoError(t, PrintRedacted(cfg, WithWriter(&buf), WithFormat(format)))
			assert.NotContains(t, buf.String(), "MARK")
			for _, value := range shown {
				assert.Contains(t, buf.String(), value)
			}
		})
	}
	t.Run("env", func(t *testing.T) {
		var buf bytes.Buffer
		require.NoError(t, PrintEnv(cfg, "APP", WithWriter(&buf)))
		assert.NotContains(t, buf.String(), "MARK")
		for _, value := range shown {
			assert.Contains(t, buf.String(), value)
		}
	})
	t.Run("diff", func(t *testing.T) {
		changes, err := config.Diff(cfg, loadKeyNamedCredentials(t, "MARK2"))
		require.NoError(t, err)
		var keys []string
		for _, change := range changes {
			keys = append(keys, change.Key)
			assert.Equal(t, redact.Placeholder, change.Old.Text, change.Key)
			assert.Equal(t, redact.Placeholder, change.New.Text, change.Key)
			assert.True(t, change.Old.Redacted, change.Key)
			assert.True(t, change.New.Redacted, change.Key)
		}
		assert.Equal(t, []string{"api_token", "stripe_secret_key", "db_password", "legacy", "broker", "upstream"}, keys)
	})
	t.Run("fields", func(t *testing.T) {
		sensitive := map[string]bool{}
		for _, f := range config.Fields[keyNamedCredentials]() {
			sensitive[f.Path] = f.Sensitive
		}
		assert.Equal(t, map[string]bool{
			"api_token": true, "stripe_secret_key": true, "db_password": true, "legacy": true, "broker": true, "upstream": true,
			"region": false, "token_ttl_seconds": false, "key_prefix": false, "monkey": false,
		}, sensitive)
	})
	t.Run("usage", func(t *testing.T) {
		rows, err := Usage[keyNamedCredentials]("APP")
		require.NoError(t, err)
		require.Equal(t, "api_token", rows[0].Key)
		assert.True(t, rows[0].Sensitive)
		assert.Empty(t, rows[0].Default)
		var buf bytes.Buffer
		require.NoError(t, PrintUsage[keyNamedCredentials]("APP", WithWriter(&buf)))
		assert.NotContains(t, buf.String(), "MARK")
	})
	t.Run("JSON Schema", func(t *testing.T) {
		doc := jsonSchemaOf[keyNamedCredentials](t)
		assert.NotContains(t, configtest.SchemaProperty(t, doc, "api_token"), "default")
		raw, err := JSONSchema[keyNamedCredentials]()
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "MARK")
	})
}
