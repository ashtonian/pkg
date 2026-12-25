# HashiCorp Vault

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

Vault's Go client reads a KV v2 secret as config keys — `db.password` sets `db.password` — layered over the file and the environment. A key naming no field fails the load, so a typo in Vault does not pass silently; a poll picks up rotations. The token comes from the sink file of a Vault Agent's auto-auth, read on every load: the Agent renews the token and writes a new one after it logs in again, which a token read once at start would miss.

A load that cannot read the secret fails and keeps the previous config: a refused token, a secret that does not exist, or one whose latest version is deleted. Restore a deleted version with `vault kv undelete`, or write a new one, and the next poll reads it.

<!-- excerpt: main.go -->

```go
// newVaultClient is the client every load reads through. Vault's own VAULT_*
// variables set what BootConfig does not, such as VAULT_CACERT and
// VAULT_NAMESPACE.
func newVaultClient(boot *BootConfig) (*vault.Client, error) {
	settings := vault.DefaultConfig()
	settings.Address = boot.Vault.Address
	settings.Timeout = boot.Vault.Timeout
	client, err := vault.NewClient(settings)
	return client, err
}

// vaultSecret reads the latest version of the KV v2 secret on every load,
// each key split on "." into the config's tree. The Agent writes a new token
// once the old one reaches its maximum TTL, so each load reads the sink file
// and gives the client what it holds now.
func vaultSecret(client *vault.Client, boot *BootConfig) (config.ContextProvider, error) {
	kv := client.KVv2(boot.Vault.Mount)
	read := func(ctx context.Context) (map[string]any, error) {
		token, err := os.ReadFile(boot.Vault.TokenFile)
		if err != nil {
			err = fmt.Errorf("reading the Vault token: %w", err)
			return nil, err
		}
		client.SetToken(strings.TrimSpace(string(token)))
		secret, err := kv.Get(ctx, boot.Vault.Path)
		if err != nil {
			return nil, err
		}
		// A deleted version has metadata and no data. Read as an empty source,
		// it would set every key back to its default.
		if secret.Data == nil {
			err = fmt.Errorf("the latest version of the Vault secret %s/%s is deleted", boot.Vault.Mount, boot.Vault.Path)
			return nil, err
		}
		return secret.Data, nil
	}
	provider, err := config.NewMapProvider(read, ".")
	return provider, err
}

// newReloader layers the secret over config.yaml and the environment, and
// reads it again every poll. A refused reload is logged through logger, in
// the program's own stream.
func newReloader(ctx context.Context, secret config.ContextProvider, poll time.Duration, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(secret, nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(poll))
	return reloader, err
}
```

**Run.** It needs Vault with a KV v2 engine at `secret/`, and a Vault Agent whose auto-auth sink writes a token that may read the secret.

| Variable | Default | Description |
|---|---|---|
| `BOOT_VAULT_ADDRESS` | `https://vault.internal:8200` | Vault's address |
| `BOOT_VAULT_TOKEN_FILE` | required | The Agent's sink file, read on every load |
| `BOOT_VAULT_MOUNT` | `secret` | The KV v2 engine's mount path |
| `BOOT_VAULT_PATH` | `app` | The secret's path in the engine, as `vault kv get` takes it |
| `BOOT_VAULT_TIMEOUT` | `5s` | The bound on one read, its retries included |
| `BOOT_VAULT_POLL` | `5m` | How often the secret is read again |

Vault's own `VAULT_*` variables set the rest of the client, such as `VAULT_CACERT` and `VAULT_NAMESPACE`.

```bash
vault kv put secret/app db.password=… signing_key=…
BOOT_VAULT_ADDRESS=https://vault.example:8200 BOOT_VAULT_TOKEN_FILE=/vault/agent/token bin/vault
```

```txt
{"time":"…","level":"INFO","msg":"running","db_host":"localhost"}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":false,"poll_interval":300000000000,"signal_count":0}
```
