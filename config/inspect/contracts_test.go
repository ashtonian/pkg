package inspect

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/redact"
)

func TestSensitivity_NumericCredentialNames(t *testing.T) {
	type cfg struct {
		AllowCredentials bool          `config:"allow_credentials"`
		TokenCount       int           `config:"token_count"`
		KeyRotation      time.Duration `config:"key_rotation"`
		Password         string        `config:"password"`
		SecretCount      int           `config:"secret_count" sensitive:"true"`
	}
	for _, key := range []string{"allow_credentials", "token_count", "key_rotation"} {
		f, err := config.FieldFor[cfg](key)
		require.NoError(t, err)
		assert.False(t, f.Sensitive, key)
	}
	changes, err := config.Diff(&cfg{}, &cfg{AllowCredentials: true, TokenCount: 3, KeyRotation: time.Minute, Password: "secret", SecretCount: 3})
	require.NoError(t, err)
	for _, change := range changes {
		assert.Equal(t, change.Key == "password" || change.Key == "secret_count", change.Field.Sensitive, change.Key)
	}
	tree := RedactedTree(cfg{AllowCredentials: true, TokenCount: 3, KeyRotation: time.Minute, Password: "secret", SecretCount: 3})
	assert.Equal(t, true, tree["allow_credentials"])
	assert.Equal(t, int64(3), tree["token_count"])
	assert.Equal(t, "1m0s", tree["key_rotation"])
	assert.Equal(t, redact.Placeholder, tree["password"])
	assert.Equal(t, redact.Placeholder, tree["secret_count"])
	_, err = config.Decode[cfg](t.Context(), map[string]any{"allow_credentials": "maybe"})
	require.ErrorIs(t, err, config.ErrValidation)
	assert.Contains(t, err.Error(), "'allow_credentials' cannot parse value as 'bool'")
	assert.NotContains(t, err.Error(), "sensitive")
}

func TestUsage_MarkdownEscapesCells(t *testing.T) {
	type cfg struct {
		Text string "config:\"text\" default:\"a|b\" desc:\"a `quote` and pipe| and newline\\nnext\""
	}
	var out bytes.Buffer
	err := PrintUsage[cfg]("APP", WithFormat("markdown"), WithWriter(&out))
	require.NoError(t, err)
	assert.Contains(t, out.String(), "a\\|b")
	assert.Contains(t, out.String(), "a \\`quote\\` and pipe\\| and newline<br>next")
}

type numericCredential int

func (v *numericCredential) UnmarshalText([]byte) error { *v = 1; return nil }

func TestSensitivity_ContainersAndExplicitTags(t *testing.T) {
	type child struct {
		Count int `config:"count" sensitive:"false"`
	}
	type cfg struct {
		TokenCounts []int             `config:"token_counts"`
		Values      map[string]bool   `config:"values"`
		AuthCode    numericCredential `config:"auth_code"`
		Inherited   child             `config:"inherited" sensitive:"true"`
		Password    string            `config:"password" sensitive:"false"`
	}
	for key, want := range map[string]bool{"token_counts": false, `values["password"]`: false, "auth_code": true, "inherited.count": true, "password": false} {
		f, err := config.FieldFor[cfg](key)
		require.NoError(t, err)
		assert.Equal(t, want, f.Sensitive, key)
	}
	old, next := cfg{Values: map[string]bool{"password": false}}, cfg{Values: map[string]bool{"password": true}}
	changes, err := config.Diff(&old, &next)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.False(t, changes[0].New.Redacted)
	assert.Equal(t, "true", changes[0].New.Text)
	assert.Equal(t, map[string]any{"password": true}, RedactedTree(next)["values"])
}
