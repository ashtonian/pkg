# AWS Secrets Manager

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

Tag the fields with their secrets and resolve them with `SecretsFrom`. The refs are relative to a per-environment prefix, so one config type serves every environment; `#member` reads one key of a JSON secret, each secret is fetched once per load, and `,optional` leaves a field to the file when the store has no such secret. A poll picks up rotations; a fetch that fails keeps the previous config.

<!-- excerpt: main.go -->

```go
type DBConfig struct {
	Host     string `config:"host" default:"localhost"`
	User     string `config:"user" secret:"db#username"`
	Password string `config:"password" secret:"db#password" validate:"required"`
}

type AppConfig struct {
	DB         DBConfig `config:"db"`
	WebhookKey string   `config:"webhook_key" secret:"webhook-key,optional"` // a dev file may set it instead
}
```

<!-- excerpt: main.go -->

```go
// fetchSecret reads the secret prefix+ref. One that does not exist is
// config.ErrSecretNotFound, so an ,optional tag leaves its field as the
// sources set it.
func fetchSecret(sm secretValues, prefix string) func(ctx context.Context, ref string) (string, error) {
	secret := func(ctx context.Context, ref string) (string, error) {
		out, err := sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(prefix + ref)})
		var missing *types.ResourceNotFoundException
		switch {
		case errors.As(err, &missing):
			err = fmt.Errorf("%w: %s%s", config.ErrSecretNotFound, prefix, ref)
			return "", err
		case err != nil:
			return "", err
		case out.SecretString == nil:
			err = fmt.Errorf("secret %s%s is binary; store it as a string", prefix, ref)
			return "", err
		}
		return *out.SecretString, nil
	}
	return secret
}

// newReloader resolves the secret tags over config.yaml and the environment,
// and fetches them again every rotation check. A fetch that fails is logged
// through logger, in the program's own stream, and keeps the previous config.
func newReloader(ctx context.Context, sm secretValues, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithSecretPopulator(config.SecretsFrom(fetchSecret(sm, boot.SecretPrefix))),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(boot.RotationCheck))
	return reloader, err
}
```

[`awssecrets/main.go`](main.go) builds the client with an HTTP timeout from `BootConfig`, the small config the recipe [loads first](../README.md#running-a-recipe) from `BOOT_*` variables.

**Run.** It needs AWS credentials and a region from the SDK's default chain — the environment, the shared config files or an IAM role — allowed `secretsmanager:GetSecretValue` on the secrets under the prefix.

| Variable | Default | Description |
|---|---|---|
| `BOOT_SECRET_PREFIX` | required | The prefix every ref is relative to, such as `prod/app/` |
| `BOOT_FETCH_TIMEOUT` | `10s` | The client's HTTP timeout |
| `BOOT_ROTATION_CHECK` | `15m`, at least `1m` | How often the secrets are fetched again |

```bash
aws secretsmanager create-secret --name dev/app/db --secret-string '{"username":"app","password":"…"}'
BOOT_SECRET_PREFIX=dev/app/ bin/awssecrets
```

```txt
{"time":"…","level":"INFO","msg":"running","db_user":"app"}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":false,"poll_interval":900000000000,"signal_count":0}
```
