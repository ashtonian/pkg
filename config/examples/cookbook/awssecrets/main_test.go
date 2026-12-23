package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

// fakeStore answers GetSecretValue from a map, by secret name.
type fakeStore struct {
	secrets map[string]string
	calls   []string
}

func (f *fakeStore) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	name := aws.ToString(in.SecretId)
	f.calls = append(f.calls, name)
	value, ok := f.secrets[name]
	if !ok {
		err := &types.ResourceNotFoundException{Message: aws.String("not found")}
		return nil, err
	}
	secretValue := &secretsmanager.GetSecretValueOutput{SecretString: aws.String(value)}
	return secretValue, nil
}

func TestSecretsFromSecretsManager(t *testing.T) {
	store := &fakeStore{secrets: map[string]string{
		"test/app/db": `{"username":"app","password":"SECRET_ONE"}`,
	}}
	boot := &BootConfig{SecretPrefix: "test/app/", RotationCheck: 0}
	r, err := newReloader(t.Context(), store, boot, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Stop(t.Context()) })

	cfg := r.Config()
	assert.Equal(t, "app", cfg.DB.User)
	assert.Equal(t, "SECRET_ONE", cfg.DB.Password)
	assert.Empty(t, cfg.WebhookKey, "an optional secret the store lacks is left to the sources")
	assert.Equal(t, []string{"test/app/db", "test/app/webhook-key"}, store.calls, "one fetch per secret, both fields included")

	var out bytes.Buffer
	require.NoError(t, inspect.PrintRedacted(cfg, inspect.WithWriter(&out)))
	assert.NotContains(t, out.String(), "SECRET_ONE", "a secret-tagged field is redacted")

	store.secrets["test/app/db"] = `{"username":"app","password":"SECRET_TWO"}`
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password, "a rotation reaches the next load")
	require.Len(t, res.Changes, 1)
	assert.True(t, res.Changes[0].New.Redacted)

	delete(store.secrets, "test/app/db")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrSecretProvider)
	assert.Contains(t, err.Error(), "db.user")
	assert.Equal(t, "SECRET_TWO", r.Config().DB.Password, "a required secret gone keeps the last valid config")
}

// answer is one GetSecretValue answer, whatever is asked for.
type answer struct {
	out *secretsmanager.GetSecretValueOutput
	err error
}

func (a answer) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	return a.out, a.err
}

// Only a secret that does not exist is config.ErrSecretNotFound, which an
// ,optional tag accepts; one that cannot be read is not mistaken for it.
func TestFetchSecret(t *testing.T) {
	denied := &types.DecryptionFailure{Message: aws.String("access to KMS is not allowed")}
	tests := []struct {
		name     string
		answer   answer
		want     string
		wantErr  string
		notFound bool
	}{
		{name: "string", answer: answer{out: &secretsmanager.GetSecretValueOutput{SecretString: aws.String("v")}}, want: "v"},
		{name: "missing", answer: answer{err: &types.ResourceNotFoundException{}}, wantErr: "test/app/key", notFound: true},
		{name: "binary", answer: answer{out: &secretsmanager.GetSecretValueOutput{SecretBinary: []byte("SECRET_KEY")}}, wantErr: "secret test/app/key is binary; store it as a string"},
		{name: "unreadable", answer: answer{err: denied}, wantErr: denied.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := fetchSecret(tt.answer, "test/app/")(t.Context(), "key")
			assert.Equal(t, tt.want, got)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.notFound, errors.Is(err, config.ErrSecretNotFound))
		})
	}
}

// Every variable BootConfig reads is in the README's Run table.
func TestREADMENamesEveryBootVariable(t *testing.T) {
	readme, err := os.ReadFile("../README.md")
	require.NoError(t, err)
	usage, err := inspect.Usage[BootConfig]("BOOT")
	require.NoError(t, err)
	require.NotEmpty(t, usage)
	for _, u := range usage {
		assert.Contains(t, string(readme), "`"+u.Env+"`", "the README's table names no %s", u.Env)
	}
}
