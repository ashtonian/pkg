package inspect

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/internal/redact"

	"github.com/ashtonian/pkg/config"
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
