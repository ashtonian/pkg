package main

import (
	"crypto/rand"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/examples/cookbook/internal/runtest"
	"github.com/ashtonian/pkg/config/examples/cookbook/internal/servicetest"
)

// newSecretsManager points the SDK's own configuration, which run loads, at
// the emulator COOKBOOK_AWS_ENDPOINT names, and returns a client on it with a
// secret prefix of the test's own.
func newSecretsManager(t *testing.T) (client *secretsmanager.Client, prefix string) {
	t.Helper()
	endpoint := servicetest.Variable(t, "COOKBOOK_AWS_ENDPOINT")
	absent := filepath.Join(t.TempDir(), "absent")
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL":            endpoint,
		"AWS_REGION":                  "us-east-1",
		"AWS_ACCESS_KEY_ID":           "cookbook",
		"AWS_SECRET_ACCESS_KEY":       "cookbook",
		"AWS_SESSION_TOKEN":           "",
		"AWS_PROFILE":                 "",
		"AWS_CONFIG_FILE":             absent, // never the developer's own account
		"AWS_SHARED_CREDENTIALS_FILE": absent,
	} {
		t.Setenv(name, value)
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(t.Context())
	require.NoError(t, err)
	client = secretsmanager.NewFromConfig(awsCfg)
	prefix = "cookbook-" + strings.ToLower(rand.Text()) + "/"
	return client, prefix
}

// What the fake imitates, through the SDK: a rotation, a secret that does not
// exist, a binary one, and an error that is not a missing secret.
func TestSecretsManagerServer(t *testing.T) {
	client, prefix := newSecretsManager(t)
	db, webhook := aws.String(prefix+"db"), aws.String(prefix+"webhook-key")
	_, err := client.CreateSecret(t.Context(), &secretsmanager.CreateSecretInput{Name: db, SecretString: aws.String(`{"username":"app","password":"SECRET_ONE"}`)})
	require.NoError(t, err)
	r, err := newReloader(t.Context(), client, &BootConfig{SecretPrefix: prefix}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, "app", r.Config().DB.User)
	assert.Equal(t, "SECRET_ONE", r.Config().DB.Password)
	assert.Empty(t, r.Config().WebhookKey, "an optional secret that does not exist is left to the sources")

	_, err = client.PutSecretValue(t.Context(), &secretsmanager.PutSecretValueInput{SecretId: db, SecretString: aws.String(`{"username":"app","password":"SECRET_TWO"}`)})
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password)

	_, err = client.CreateSecret(t.Context(), &secretsmanager.CreateSecretInput{Name: webhook, SecretBinary: []byte("SECRET_KEY")})
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorContains(t, err, "is binary")
	assert.NotContains(t, err.Error(), "SECRET_KEY")

	// Secrets Manager answers a read of a secret scheduled for deletion with
	// InvalidRequestException: it exists, so even an optional tag fails.
	_, err = client.DeleteSecret(t.Context(), &secretsmanager.DeleteSecretInput{SecretId: webhook})
	require.NoError(t, err)
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.NotErrorIs(t, err, config.ErrSecretNotFound)
	var scheduled *types.InvalidRequestException
	require.ErrorAs(t, err, &scheduled)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password, "a failed fetch keeps the last config")
}

func TestRun(t *testing.T) {
	client, prefix := newSecretsManager(t)
	_, err := client.CreateSecret(t.Context(), &secretsmanager.CreateSecretInput{Name: aws.String(prefix + "db"), SecretString: aws.String(`{"username":"app","password":"SECRET_ONE"}`)})
	require.NoError(t, err)
	t.Setenv("BOOT_SECRET_PREFIX", prefix)
	logged := runtest.Until(t, "config reloader started", run)
	assert.Contains(t, logged, `"msg":"running","db_user":"app"`)
	assert.NotContains(t, logged, "SECRET_ONE")
}
