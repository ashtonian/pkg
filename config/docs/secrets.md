# Secrets

[Documentation](README.md) · [Quick start](../README.md#quick-start) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

Tag a field with where its value lives and give the load a fetch function for your store. `SecretsFrom` sets every `secret` field to what the fetch returns, decoded into the field's type, after decoding and before post-load hooks and validation:

```go
type DBConfig struct {
	Host     string `config:"host" default:"localhost"`
	User     string `config:"user" secret:"prod/db#username"`
	Password string `config:"password" secret:"prod/db#password"`
	APIKey   string `config:"api_key" secret:"prod/api-key,optional"`
}
type AppConfig struct {
	DB DBConfig `config:"db"`
}

// store stands in for a secret manager. It holds the database login as
// one JSON secret, and no prod/api-key.
store := map[string]string{"prod/db": `{"username":"app","password":"s3cr3t"}`}

fetch := func(_ context.Context, ref string) (string, error) {
	value, ok := store[ref]
	if !ok {
		err := fmt.Errorf("%w: %s", config.ErrSecretNotFound, ref)
		return "", err
	}
	return value, nil
}
ctx := context.Background()
cfg, err := config.Load[AppConfig](ctx, config.WithSecretPopulator(config.SecretsFrom(fetch)))
```

A fetch reports a secret the store does not hold by wrapping `ErrSecretNotFound`. The cookbook's [AWS Secrets Manager recipe](../examples/cookbook/README.md#aws-secrets-manager) is this fetch over the AWS SDK, its `ResourceNotFoundException` mapped to `ErrSecretNotFound`, and [HashiCorp Vault](../examples/cookbook/README.md#hashicorp-vault) loads a KV v2 secret as config keys instead.

- `ref#field` reads one member of a JSON-object secret; each ref is fetched once per load, with the load's context.
- `,optional` keeps what the sources set when the fetch reports `ErrSecretNotFound` — a development file can supply what production keeps in the store.
- A failure fails the load with `ErrSecretProvider`, naming the key and the ref. A value that does not decode is reported by type, never quoted.
- Under a reloader the fetch runs on every reload, so a poll picks up rotations; a store outage fails that reload and keeps the previous config live.
- A tag inside a map, a list or a `,remain` field fails the load too: one ref cannot name every entry.

`WithSecretPopulator` takes any `func(context.Context, any) error` when `SecretsFrom` does not fit.

## Without a populator

A load that has a `secret` tag and no `WithSecretPopulator` fails with `ErrSecretProvider`, naming every such key and never a value, so a binary that forgot the option does not start on an empty password:

```txt
populating secrets: secret provider error: db.password: secret "prod/db#password", db.user: secret "prod/db#username" have no populator; add WithSecretPopulator, or mark the tags ,optional to take the values from the sources
```

- **Every load.** `Load`, `LoadSnapshot`, a `Loader` and `Decode` check it, and a reloader is not built when its first load fails. The check reads the config type, so a tag in a section nothing configured counts.
- **`,optional`** takes the value the sources set.
- **Not checked** by `CheckKey`, `DecodeKey` and `DecodeEdits`, which fill no secrets, or by the `inspect` generators.

A test gives the load a populator backed by a map, through the same tags production uses:

```go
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
```
