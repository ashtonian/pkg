package inspect

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/internal/redact"
)

type optOutCfg struct {
	MaxTokens   int               `config:"max_tokens" sensitive:"false"`
	AuthEnabled bool              `config:"auth_enabled" sensitive:"false"`
	TokenTTL    string            `config:"token_ttl"`
	Headers     map[string]string `config:"headers" sensitive:"false"`
	Vault       struct {
		KeyPath string `config:"key_path" sensitive:"false"`
	} `config:"vault" sensitive:"true"`
}

// sensitive:"false" takes a field out of the credential-name rule, in every
// output; a name without the tag, a key named like a credential beneath it,
// and an enclosing sensitive:"true" still redact.
func TestSensitiveFalse_OptsOutOfTheNameRule(t *testing.T) {
	cfg := &optOutCfg{MaxTokens: 4096, AuthEnabled: true, TokenTTL: "1h",
		Headers: map[string]string{"accept": "json", "authorization": "Bearer x"}}
	cfg.Vault.KeyPath = "transit/app"

	assert.Equal(t, map[string]string{
		"max_tokens":               "4096",
		"auth_enabled":             "true",
		"token_ttl":                redact.Placeholder,
		`headers["accept"]`:        "json",
		`headers["authorization"]`: redact.Placeholder,
		"vault.key_path":           redact.Placeholder,
	}, RedactedMap(cfg))

	next := *cfg
	next.MaxTokens, next.TokenTTL = 8192, "2h"
	changes, err := config.Diff(cfg, &next)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, "max_tokens", changes[0].Key)
	assert.Equal(t, "4096", changes[0].Old.Text)
	assert.Equal(t, "8192", changes[0].New.Text)
	assert.Equal(t, "token_ttl", changes[1].Key)
	assert.True(t, changes[1].New.Redacted)

	sensitive := map[string]bool{}
	for _, f := range config.Fields[optOutCfg]() {
		sensitive[f.Path] = f.Sensitive
	}
	assert.Equal(t, map[string]bool{"max_tokens": false, "auth_enabled": false, "token_ttl": true, "headers": false, "vault.key_path": true}, sensitive)
}

// A sensitive tag must say true or false, and a field that names a secret
// cannot opt out; a misspelled value still redacts where nothing loads.
func TestSensitiveTag_Refused(t *testing.T) {
	type yes struct {
		Note string `config:"note" sensitive:"yes"`
	}
	_, err := config.Load[yes](t.Context(), config.WithSkipValidation())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), `sensitive:"yes"`)
	assert.Equal(t, map[string]string{"note": redact.Placeholder}, RedactedMap(&yes{Note: "x"}))

	type secretOptOut struct {
		Password string `config:"password" secret:"db#password" sensitive:"false"`
	}
	_, err = config.Load[secretOptOut](t.Context(), config.WithSkipValidation())
	require.ErrorIs(t, err, config.ErrSchema)
	assert.Contains(t, err.Error(), "names a secret")
}
