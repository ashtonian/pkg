package config_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/redact"
)

type secretsDB struct {
	Host     string `koanf:"host" default:"localhost"`
	Password string `koanf:"password" secret:"db/password"`
	Replica  string `koanf:"replica" secret:"db/password"`
}

type secretsOpt struct {
	Key string `koanf:"key" secret:"opt/key"`
}

type secretsCfg struct {
	DB      secretsDB     `koanf:"db"`
	Workers int           `koanf:"workers" secret:"app/workers"`
	TTL     time.Duration `koanf:"ttl" secret:"app/ttl"`
	Opt     *secretsOpt   `koanf:"opt"`
}

func fakeStore(values map[string]string, calls map[string]int) func(context.Context, string) (string, error) {
	fn := func(_ context.Context, ref string) (string, error) {
		calls[ref]++
		v, ok := values[ref]
		if !ok {
			err := fmt.Errorf("no secret %s", ref)
			return "", err
		}
		return v, nil
	}
	return fn
}

func TestSecretsFrom(t *testing.T) {
	calls := map[string]int{}
	store := fakeStore(map[string]string{"db/password": "SECRET_DB", "app/workers": "8", "app/ttl": "90s"}, calls)
	cfg, err := config.Load[secretsCfg](t.Context(),
		config.WithDefaults(map[string]any{"db.password": "from-a-file"}),
		config.WithSecretPopulator(config.SecretsFrom(store)))
	require.NoError(t, err)
	assert.Equal(t, "SECRET_DB", cfg.DB.Password, "the secret replaces what the sources set")
	assert.Equal(t, "SECRET_DB", cfg.DB.Replica)
	assert.Equal(t, 8, cfg.Workers, "decoded into the field's type")
	assert.Equal(t, 90*time.Second, cfg.TTL)
	assert.Nil(t, cfg.Opt, "a section no source configured is left alone")
	assert.Zero(t, calls["opt/key"])
	assert.Equal(t, 1, calls["db/password"], "a ref on two fields is fetched once")

	m := inspect.RedactedMap(cfg)
	assert.Equal(t, redact.Placeholder, m["db.password"], "a secret-tagged field is sensitive")
	assert.Equal(t, redact.Placeholder, m["workers"])
}

func TestSecretsFrom_Failures(t *testing.T) {
	missing := errors.New("access denied")
	_, err := config.Load[secretsCfg](t.Context(), config.WithSecretPopulator(config.SecretsFrom(func(context.Context, string) (string, error) {
		return "", missing
	})))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorIs(t, err, missing)
	assert.Contains(t, err.Error(), `resolving secret "db/password" for db.password`)

	_, err = config.Load[secretsCfg](t.Context(), config.WithSecretPopulator(config.SecretsFrom(fakeStore(
		map[string]string{"db/password": "p", "app/workers": "SECRET_NOT_A_NUMBER", "app/ttl": "1s"}, map[string]int{}))))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	assert.NotContains(t, err.Error(), "SECRET_NOT_A_NUMBER")
	assert.Contains(t, err.Error(), "the secret does not decode into int")

	type listed struct {
		Items []secretsDB `koanf:"items"`
	}
	_, err = config.Load[listed](t.Context(), config.WithSecretPopulator(config.SecretsFrom(fakeStore(nil, map[string]int{}))))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	assert.Contains(t, err.Error(), `items[*].password has secret:"db/password" inside a map or list`)
}

// The populator runs with the load's context.
func TestSecretsFrom_UsesTheLoadContext(t *testing.T) {
	type key struct{}
	var seen any
	type cfg struct {
		Token string `koanf:"token" secret:"t"`
	}
	ctx := context.WithValue(t.Context(), key{}, "load")
	_, err := config.Load[cfg](ctx, config.WithSecretPopulator(config.SecretsFrom(func(ctx context.Context, _ string) (string, error) {
		seen = ctx.Value(key{})
		return "x", nil
	})))
	require.NoError(t, err)
	assert.Equal(t, "load", seen)
}

// A #field takes one member of a JSON secret, fetched once for every field
// that reads it; ,optional leaves a field as the sources set it when the
// store has no such secret or member.
func TestSecretsFrom_MembersAndOptional(t *testing.T) {
	type cfg struct {
		User     string `koanf:"user" secret:"prod/db#username"`
		Password string `koanf:"password" secret:"prod/db#password"`
		Port     int    `koanf:"port" secret:"prod/db#port"`
		Region   string `koanf:"region" secret:"prod/db#region,optional"`
		APIKey   string `koanf:"api_key" secret:"prod/api,optional"`
		Plain    string `koanf:"plain" secret:"-"`
	}
	calls := map[string]int{}
	fetch := func(_ context.Context, ref string) (string, error) {
		calls[ref]++
		switch ref {
		case "prod/db":
			return `{"username": "app", "password": "SECRET_PW", "port": 5432}`, nil
		case "prod/api":
			err := fmt.Errorf("%w: %s", config.ErrSecretNotFound, ref)
			return "", err
		}
		err := errors.New("unexpected ref " + ref)
		return "", err
	}
	got, err := config.Load[cfg](t.Context(),
		config.WithDefaults(map[string]any{"region": "us-east-1", "api_key": "dev-key", "plain": "p"}),
		config.WithSecretPopulator(config.SecretsFrom(fetch)))
	require.NoError(t, err)
	assert.Equal(t, "app", got.User)
	assert.Equal(t, "SECRET_PW", got.Password)
	assert.Equal(t, 5432, got.Port)
	assert.Equal(t, "us-east-1", got.Region, "an optional member the secret lacks keeps the source value")
	assert.Equal(t, "dev-key", got.APIKey, "an optional secret the store lacks keeps the source value")
	assert.Equal(t, "p", got.Plain)
	assert.Equal(t, 1, calls["prod/db"])
	assert.Equal(t, "p", inspect.RedactedMap(got)["plain"], `secret:"-" is not a secret`)

	type required struct {
		Key string `koanf:"key" secret:"prod/api"`
	}
	_, err = config.Load[required](t.Context(), config.WithSecretPopulator(config.SecretsFrom(fetch)))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorIs(t, err, config.ErrSecretNotFound)

	type notJSON struct {
		Key string `koanf:"key" secret:"plain#field"`
	}
	_, err = config.Load[notJSON](t.Context(), config.WithSecretPopulator(config.SecretsFrom(func(context.Context, string) (string, error) {
		return "SECRET_RAW", nil
	})))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	assert.Contains(t, err.Error(), "not a JSON object")
	assert.NotContains(t, err.Error(), "SECRET_RAW")
}
