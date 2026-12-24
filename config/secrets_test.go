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
	Host     string `config:"host" default:"localhost"`
	Password string `config:"password" secret:"db/password"`
	Replica  string `config:"replica" secret:"db/password"`
}

type secretsOpt struct {
	Key string `config:"key" secret:"opt/key"`
}

type secretsCfg struct {
	DB      secretsDB     `config:"db"`
	Workers int           `config:"workers" secret:"app/workers"`
	TTL     time.Duration `config:"ttl" secret:"app/ttl"`
	Opt     *secretsOpt   `config:"opt"`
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
		Items []secretsDB `config:"items"`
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
		Token string `config:"token" secret:"t"`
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
		User     string `config:"user" secret:"prod/db#username"`
		Password string `config:"password" secret:"prod/db#password"`
		Port     int    `config:"port" secret:"prod/db#port"`
		Region   string `config:"region" secret:"prod/db#region,optional"`
		APIKey   string `config:"api_key" secret:"prod/api,optional"`
		Plain    string `config:"plain" secret:"-"`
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
		Key string `config:"key" secret:"prod/api"`
	}
	_, err = config.Load[required](t.Context(), config.WithSecretPopulator(config.SecretsFrom(fetch)))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorIs(t, err, config.ErrSecretNotFound)

	type notJSON struct {
		Key string `config:"key" secret:"plain#field"`
	}
	_, err = config.Load[notJSON](t.Context(), config.WithSecretPopulator(config.SecretsFrom(func(context.Context, string) (string, error) {
		return "SECRET_RAW", nil
	})))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	assert.Contains(t, err.Error(), "not a JSON object")
	assert.NotContains(t, err.Error(), "SECRET_RAW")
}

// A load with no populator refuses a type with a secret tag that isn't
// ,optional, naming every key the store was to fill: in a section no source
// configured, in a type two fields share, and in the entries of a map, a list
// and a remain field.
func TestSecretTagWithoutPopulator(t *testing.T) {
	type tree struct {
		Key   string           `config:"key" secret:"tree"`
		Child map[string]*tree `config:"child"`
	}
	type cfg struct {
		DB     secretsDB            `config:"db"`
		Backup secretsDB            `config:"backup"`
		Opt    *secretsOpt          `config:"opt"`
		Items  []secretsOpt         `config:"items"`
		Tree   tree                 `config:"tree"`
		User   string               `config:"user" secret:"prod/db#username"`
		Dev    string               `config:"dev" secret:"dev/key,optional"`
		Plain  string               `config:"plain" secret:"-"`
		Rest   map[string]secretsDB `config:",remain"`
	}
	_, err := config.Load[cfg](t.Context(), config.WithDefaults(map[string]any{"db.password": "SECRET_FROM_A_FILE"}))
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.EqualError(t, err, `populating secrets: secret provider error: [*].password: secret "db/password", [*].replica: secret "db/password", `+
		`backup.password: secret "db/password", backup.replica: secret "db/password", db.password: secret "db/password", db.replica: secret "db/password", `+
		`items[*].key: secret "opt/key", opt.key: secret "opt/key", tree.key: secret "tree", user: secret "prod/db#username" `+
		`have no populator; add WithSecretPopulator, or mark the tags ,optional to take the values from the sources`)
}

// Every entry point that fills secrets refuses a missing populator, and the
// ones that check stored values without filling any do not.
func TestSecretTagWithoutPopulator_EntryPoints(t *testing.T) {
	type cfg struct {
		User     string `config:"user" default:"svc"`
		Password string `config:"password" secret:"prod/db#password"`
	}
	const want = `password: secret "prod/db#password" has no populator; add WithSecretPopulator, or mark the tag ,optional to take the value from the sources`
	values := map[string]any{"user": "app", "password": "SECRET_VALUE"}
	loads := map[string]func() error{
		"Load":         func() error { _, err := config.Load[cfg](t.Context()); return err },
		"LoadSnapshot": func() error { _, err := config.LoadSnapshot[cfg](t.Context()); return err },
		"Loader":       func() error { _, err := config.NewLoader[cfg]().Load(t.Context()); return err },
		"Decode":       func() error { _, err := config.Decode[cfg](t.Context(), values); return err },
	}
	for name, load := range loads {
		t.Run(name, func(t *testing.T) {
			err := load()
			require.ErrorIs(t, err, config.ErrSecretProvider)
			require.ErrorContains(t, err, want)
			assert.NotContains(t, err.Error(), "SECRET_VALUE")
		})
	}

	require.NoError(t, config.CheckKey[cfg](t.Context(), "password", "p"))
	decoded, err := config.DecodeKey[cfg](t.Context(), "password", "p")
	require.NoError(t, err)
	assert.Equal(t, "p", decoded.Password)
	edited, err := config.DecodeEdits(t.Context(), decoded, map[string]any{"user": "other"})
	require.NoError(t, err)
	assert.Equal(t, cfg{User: "other", Password: "p"}, *edited)
}

// An ,optional secret with no populator takes the value the sources set.
func TestOptionalSecretWithoutPopulator(t *testing.T) {
	type cfg struct {
		Password string `config:"password" secret:"prod/db#password,optional"`
	}
	got, err := config.Decode[cfg](t.Context(), map[string]any{"password": "dev-only"})
	require.NoError(t, err)
	assert.Equal(t, "dev-only", got.Password)
}

// The keys a remain field collects are a map's entries, so a secret tag in
// one, or on the field, names no single secret.
func TestSecretsFrom_RemainField(t *testing.T) {
	populator := config.WithSecretPopulator(config.SecretsFrom(fakeStore(map[string]string{"db/password": "p", "rest": "r"}, map[string]int{})))
	type entries struct {
		Rest map[string]secretsDB `config:",remain"`
	}
	_, err := config.Load[entries](t.Context(), populator)
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorContains(t, err, `[*].password has secret:"db/password" inside a map or list`)

	type tagged struct {
		Rest map[string]string `config:",remain" secret:"rest"`
	}
	_, err = config.Load[tagged](t.Context(), populator)
	require.ErrorIs(t, err, config.ErrSecretProvider)
	require.ErrorContains(t, err, `[*] has secret:"rest" inside a map or list`)
}

// A test builds a config from a map with the tags production uses, its
// secrets in a map of their own.
func TestSecretsFrom_MapBackedPopulator(t *testing.T) {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost"`
		User     string `config:"user" secret:"prod/db#username"`
		Password string `config:"password" secret:"prod/db#password"`
	}
	type AppConfig struct {
		DB DBConfig `config:"db"`
	}
	secrets := map[string]string{"prod/db": `{"username":"app","password":"test"}`}
	populator := config.SecretsFrom(func(_ context.Context, ref string) (string, error) {
		value, ok := secrets[ref]
		if !ok {
			err := fmt.Errorf("%w: %s", config.ErrSecretNotFound, ref)
			return "", err
		}
		return value, nil
	})
	cfg, err := config.Decode[AppConfig](t.Context(), map[string]any{"db": map[string]any{"host": "db.test"}}, config.WithSecretPopulator(populator))
	require.NoError(t, err)
	assert.Equal(t, DBConfig{Host: "db.test", User: "app", Password: "test"}, cfg.DB)
}
