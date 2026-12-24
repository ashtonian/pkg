# config cookbook

Complete programs that use [`config`](../../README.md) the way a service does, each with a test. The blocks below are excerpts of the files they name, and `make docs-check` fails when one drifts from its file.

| Recipe | Shows | Tested against |
|---|---|---|
| [HashiCorp Vault](#hashicorp-vault) | A KV v2 secret as config keys, with the token a Vault Agent keeps current | A fake endpoint; a Vault dev server |
| [AWS Secrets Manager](#aws-secrets-manager) | `secret` tags resolved through `SecretsFrom`, per environment | An in-memory store; moto's Secrets Manager, never AWS itself |
| [Settings in a database](#settings-in-a-database) | A settings table read on every reload through `NewMapProvider` | SQLite; PostgreSQL 19 |
| [Kubernetes ConfigMap and Secret volumes](#kubernetes-configmap-and-secret-volumes) | The file watch on a ConfigMap and a Secret volume; Secret keys through koanf's `k8smount` provider | Directories updated as the kubelet updates a volume, not a cluster |
| [A whole service](#a-whole-service) | Kong flags, validation, hot reload, appliers, admin endpoints, metrics and graceful shutdown | The service in the test's process |
| [Settings a service writes](#settings-a-service-writes) | An admin API that stores `CanonicalKey` rows, checks each write with the service's own load, serializes writers across replicas and reloads the table through `WithOverrideEntries` | SQLite; PostgreSQL 19 |

This is a module of its own, so the `config` module takes none of the SDKs and drivers it uses. In this repository it builds against the working tree through `replace` directives; a recipe copied out of it gets the `config` and `kongprovider` releases its `go.mod` requires.

## Running a recipe

Every recipe reads `config.yaml` from its working directory when one is there, and `APP_*` variables, beneath its own source. A recipe that needs something before it can reach that source loads a small `BootConfig` first, from `BOOT_*` variables (`SETTINGS_*` for the settings store). Every recipe logs JSON, on stdout, or on stderr for the whole service and the settings store, and gives `config` that logger, so a refused reload is logged there too. Each section ends with a **Run** block: what the recipe needs, its variables, the command and what it logs. Build them all from this directory:

```bash
GOWORK=off go build -o bin/ ./...
```

## HashiCorp Vault

Vault's Go client reads a KV v2 secret as config keys — `db.password` sets `db.password` — layered over the file and the environment. A key naming no field fails the load, so a typo in Vault does not pass silently; a poll picks up rotations. The token comes from the sink file of a Vault Agent's auto-auth, read on every load: the Agent renews the token and writes a new one after it logs in again, which a token read once at start would miss.

A load that cannot read the secret fails and keeps the previous config: a refused token, a secret that does not exist, or one whose latest version is deleted. Restore a deleted version with `vault kv undelete`, or write a new one, and the next poll reads it.

<!-- excerpt: vault/main.go -->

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

## AWS Secrets Manager

Tag the fields with their secrets and resolve them with `SecretsFrom`. The refs are relative to a per-environment prefix, so one config type serves every environment; `#member` reads one key of a JSON secret, each secret is fetched once per load, and `,optional` leaves a field to the file when the store has no such secret. A poll picks up rotations; a fetch that fails keeps the previous config.

<!-- excerpt: awssecrets/main.go -->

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

<!-- excerpt: awssecrets/main.go -->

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

[`awssecrets/main.go`](awssecrets/main.go) builds the client with an HTTP timeout from `BootConfig`.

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

## Settings in a database

`NewMapProvider` turns a query into a source read on every load. Strict keys and validation apply to the table as to a file: a row naming no field, or a value out of range, fails that reload and the previous settings stay live. A poll picks up edits; code that writes the table calls `SourceChanged` to apply its change at once, and so can a `LISTEN` loop. The connection string and the pool come from a small `BootConfig` loaded first. Each value is text decoded as an environment variable's would be; the [settings store](#settings-a-service-writes)'s table holds JSON instead, so a table written for one does not load in the other.

<!-- excerpt: database/main.go -->

```go
// settings reads the settings table on every load: one row per key in the
// package's dotted grammar, each value text that decodes as an environment
// variable's would.
func settings(db *sql.DB, timeout time.Duration) (config.ContextProvider, error) {
	mapProvider, err := config.NewMapProvider(func(ctx context.Context) (_ map[string]any, err error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		rows, err := db.QueryContext(ctx, "SELECT key, value FROM settings")
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, rows.Close()) }()
		out := map[string]any{}
		for rows.Next() {
			var key, value string
			err = rows.Scan(&key, &value)
			if err != nil {
				return nil, err
			}
			out[key] = value
		}
		err = rows.Err()
		if err != nil {
			return nil, err
		}
		return out, nil
	}, ".")
	return mapProvider, err
}

// newReloader layers the table over config.yaml and the environment and
// reads it again every poll interval. Code that writes the table calls
// SourceChanged to apply its change without waiting for the poll. A refused
// reload is logged through logger, in the program's own stream.
func newReloader(ctx context.Context, db *sql.DB, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	table, err := settings(db, boot.QueryTimeout)
	if err != nil {
		return nil, err
	}
	loader := config.NewLoader[AppConfig](
		config.WithFile("config.yaml"),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(table, nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger, reload.WithPollInterval(boot.PollInterval))
	return reloader, err
}
```

**Run.** It needs a database and the table. For PostgreSQL, `eval "$(make -s cookbook-postgres-up)"` at the repository root starts a server in Docker and exports its URL as `COOKBOOK_POSTGRES_DSN`; for SQLite, see [SQLite](#sqlite).

```sql
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT INTO settings VALUES ('rate_limit', '200'), ('features.export', 'true');
```

| Variable | Default | Description |
|---|---|---|
| `BOOT_DATABASE_DRIVER` | `pgx` | `pgx` for PostgreSQL, `sqlite` for [SQLite](#sqlite) |
| `BOOT_DATABASE_URL` | required | The driver's connection string; sensitive |
| `BOOT_MAX_OPEN_CONNS` | `2` | The pool's open connections |
| `BOOT_MAX_IDLE_CONNS` | `1` | The pool's idle connections, at most the open ones |
| `BOOT_CONN_MAX_IDLE_TIME` | `5m` | How long a connection idles before it closes |
| `BOOT_CONN_MAX_LIFETIME` | `30m` | How long a connection lives |
| `BOOT_QUERY_TIMEOUT` | `5s` | The bound on one read of the table |
| `BOOT_POLL_INTERVAL` | `30s`, at least `1s` | How often the table is read again |

```bash
BOOT_DATABASE_URL="$COOKBOOK_POSTGRES_DSN" bin/database
```

```txt
{"time":"…","level":"INFO","msg":"running","rate_limit":200}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":false,"poll_interval":30000000000,"signal_count":0}
```

A row naming no field, `INSERT INTO settings VALUES ('rate_limt', '10')`, fails each poll until it is deleted, and the settings stay as they were:

```txt
{"time":"…","level":"ERROR","msg":"config reload failed","trigger":"poll","error":"configuration reload failed: unmarshaling config: configuration validation failed: keys no field of main.AppConfig decodes: rate_limt (did you mean rate_limit?)"}
```

## Kubernetes ConfigMap and Secret volumes

Mount the ConfigMap that holds `config.yaml` and the Secret that holds the credentials as volumes — without `subPath`, which the kubelet never updates. koanf's `k8smount` provider reads each Secret key as a config key. The file watch follows the `..data` swap of both volumes: `WithWatchedFiles` takes the Secret's directory, so a rotated value or a key added later reloads, and so does a rotation between the first load and the start of the watch. An invalid update keeps the last valid config. [`kubernetes/main.go`](kubernetes/main.go) has the manifest and the `main` that arms the reloader before reporting ready.

<!-- excerpt: kubernetes/main.go -->

```go
// secretVolume reads every key of a mounted Secret as a key of the config:
// the Secret key db.password sets db.password.
func secretVolume(dir string) *k8smount.K8SMount {
	volume := k8smount.Provider(dir, ".", k8smount.Opt{
		TransformFunc: func(key, value string) (string, any) {
			trimmed := strings.TrimSpace(value)
			return key, trimmed
		},
	})
	return volume
}

// newReloader layers the Secret over config.yaml from the ConfigMap volume
// and the environment, and watches both volumes: config.yaml as the loader's
// file, and the Secret's directory for a rotated value or a key added later.
// A refused update is logged through logger, in the program's own stream.
func newReloader(ctx context.Context, boot *BootConfig, logger *slog.Logger) (*reload.Reloader[AppConfig], error) {
	loader := config.NewLoader[AppConfig](
		config.WithRequiredFile(filepath.Join(boot.ConfigDir, "config.yaml")),
		config.WithEnvPrefix("APP"),
		config.WithOverrideProvider(secretVolume(boot.SecretDir), nil),
		config.WithLogger(logger),
	)
	reloader, err := reload.New(ctx, loader, logger,
		reload.WithFileWatch(0),
		reload.WithWatchedFiles(boot.SecretDir),
	)
	return reloader, err
}
```

**Run.** In a pod, mount the volumes at the default paths, as the manifest at the top of [`kubernetes/main.go`](kubernetes/main.go) does. Elsewhere, point the boot variables at two directories: one holding `config.yaml`, one holding a file per Secret key.

| Variable | Default | Description |
|---|---|---|
| `BOOT_CONFIG_DIR` | `/etc/app/config` | The ConfigMap volume's mount path; its `config.yaml` is required |
| `BOOT_SECRET_DIR` | `/etc/app/secrets` | The Secret volume's mount path |

```bash
mkdir -p config secrets
printf 'db:\n  host: db.internal\n' > config/config.yaml
printf '…' > secrets/db.password
BOOT_CONFIG_DIR=config BOOT_SECRET_DIR=secrets bin/kubernetes
```

```txt
{"time":"…","level":"INFO","msg":"running","db_host":"db.internal"}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":true,"poll_interval":0,"signal_count":0}
```

Writing `max_conns: 0` into `config.yaml` is refused, and the previous config stays live:

```txt
{"time":"…","level":"ERROR","msg":"config reload failed","trigger":"file_change","path":"/srv/app/config/config.yaml","error":"configuration reload failed: validating config: configuration validation failed: db.max_conns(min=1)"}
```

## A whole service

One struct is the schema for the file, `APP_*` variables, the flags and their help, and validation — tags plus a `Validate` method for the cross-field rule. It is embedded in the two commands that use it, and kongprovider loads it while Kong parses, before Kong validates: `Validate` and the command's fields see the file, the environment and the flags, never Kong's defaults alone, and `template` and `schema`, which hold no config, run without a valid one. `serve` gets a reloader that watches the file and `SIGHUP`; flags keep winning on every reload. Appliers push the live parts — the log level, and the keys handlers read from `Config` on each request — and the listener's settings, which the command reads from its own fields, the startup config, are reported as waiting for a restart. [`service/main.go`](service/main.go) adds the routes, an admin status and reload endpoint behind a constant-time bearer-token check, the reloader's failures, generation and pending restarts as Prometheus function metrics on `GET /metrics`, and graceful shutdown that waits for the reloader to stop.

<!-- excerpt: service/main.go -->

```go
type HTTPConfig struct {
	Addr              string        `config:"addr" default:":8080" desc:"Listen address"`
	ReadHeaderTimeout time.Duration `config:"read_header_timeout" default:"5s" validate:"min=1ms" desc:"Time to read request headers"`
	ShutdownTimeout   time.Duration `config:"shutdown_timeout" default:"15s" validate:"min=1ms" desc:"Drain deadline on SIGTERM"`
}

type LogConfig struct {
	Level string `config:"level" default:"info" validate:"oneof=debug info warn error" desc:"Log level"`
}

// AppConfig is the whole schema: keys, defaults, validation, help and flags.
type AppConfig struct {
	HTTP       HTTPConfig `config:"http" embed:"" prefix:"http-"`
	Log        LogConfig  `config:"log" embed:"" prefix:"log-"`
	Greeting   string     `config:"greeting" default:"hello" desc:"What GET / answers"`
	AdminToken string     `config:"admin_token" validate:"required" kong:"-"` // file or APP_ADMIN_TOKEN only
}

// Validate holds the rule no tag states. It runs on the loaded config, on
// every load and reload.
func (c *AppConfig) Validate() error {
	trimmed := strings.TrimSpace(c.Greeting)
	if trimmed == "" {
		err := errors.New("greeting must not be blank")
		return err
	}
	return nil
}

// ServeCmd and PrintCmd hold the config; TemplateCmd and SchemaCmd need none,
// so they run without a valid one.
type CLI struct {
	Config string `type:"path" default:"service.yaml" help:"Config file."`

	Serve    ServeCmd    `cmd:"" default:"withargs" help:"Run the service."`
	Print    PrintCmd    `cmd:"" help:"Print the effective configuration, secrets redacted."`
	Template TemplateCmd `cmd:"" help:"Write a starter config file."`
	Schema   SchemaCmd   `cmd:"" help:"Write the config file's JSON Schema."`
}
```

<!-- excerpt: service/main.go -->

```go
// loading returns the Kong options that load the config, while Kong parses,
// for the command that runs: for serve a reloader over the file, APP_* and
// the flags, with an applier for each part that changes live — the log
// level, set into level, and the greeting and admin token, which handlers
// read from Config on every request; for print the same sources, once. The
// http section is the listener's, fixed at start: a change to it waits for a
// restart.
func loading(ctx context.Context, cli *CLI, logger *slog.Logger, level *slog.LevelVar) ([]kong.Option, error) {
	var zero AppConfig
	levelKey, err := config.KeyOf(&zero, &zero.Log.Level)
	if err != nil {
		return nil, err
	}
	greetingKey, err := config.KeyOf(&zero, &zero.Greeting)
	if err != nil {
		return nil, err
	}
	tokenKey, err := config.KeyOf(&zero, &zero.AdminToken)
	if err != nil {
		return nil, err
	}
	sources := func(*kong.Context) ([]config.Option, error) {
		sources := []config.Option{config.WithFile(cli.Config), config.WithLogger(logger)}
		return sources, nil
	}
	options := []kong.Option{
		kongprovider.LoadReloader(ctx, &cli.Serve.AppConfig, []string{"APP"}, sources,
			reload.WithFileWatch(0),
			reload.WithSignal(syscall.SIGHUP),
			reload.WithApplier(reload.Applier[AppConfig]{
				Name:         "log",
				Prefixes:     []string{levelKey},
				ApplyInitial: true,
				Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
					err := level.UnmarshalText([]byte(ev.Desired.Log.Level))
					return reload.ApplyResult{}, err
				},
			}),
			reload.WithApplier(reload.Applier[AppConfig]{
				Name:     "handlers",
				Prefixes: []string{greetingKey, tokenKey},
				Apply: func(context.Context, reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
					return reload.ApplyResult{}, nil // read from Config on every request
				},
			}),
		),
		kongprovider.Load(ctx, &cli.Print.AppConfig, []string{"APP"}, sources),
		kong.BindTo(ctx, (*context.Context)(nil)),
		kong.Bind(logger),
	}
	return options, nil
}
```

<!-- excerpt: service/main.go -->

```go
// ServeCmd's fields are the startup config: the listener's settings for the
// life of the process.
type ServeCmd struct {
	AppConfig `embed:""`
}

// Run serves until ctx ends, reloading the config as its sources change.
func (c *ServeCmd) Run(ctx context.Context, reloader *reload.Reloader[AppConfig], logger *slog.Logger) error {
	err := reloader.Arm(ctx)
	if err != nil {
		return err
	}
	reloaderDone := make(chan error, 1)
	go func() { reloaderDone <- reloader.Run(ctx) }()

	server := &http.Server{Addr: c.HTTP.Addr, Handler: routes(reloader, configMetrics(reloader)), ReadHeaderTimeout: c.HTTP.ReadHeaderTimeout}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }() // returns at once on Shutdown
	logger.InfoContext(ctx, "serving", slog.String("addr", c.HTTP.Addr))

	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.HTTP.ShutdownTimeout)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	stopErr := reloader.Stop(shutdownCtx)
	runErr := <-reloaderDone // Stop ends Run at once
	if errors.Is(runErr, context.Canceled) {
		runErr = nil // the shutdown ctx asked for
	}
	err = errors.Join(err, shutdownErr, stopErr, runErr)
	return err
}
```

**Run.** It needs nothing else. `admin_token` is required and has no flag: set it in `service.yaml` or `APP_ADMIN_TOKEN`. `bin/service --help` lists every flag with its key, variable and default, and `bin/service template > service.yaml` writes a starter file.

```bash
APP_ADMIN_TOKEN=… bin/service
curl localhost:8080/
curl -H "Authorization: Bearer $APP_ADMIN_TOKEN" localhost:8080/admin/config
curl -X POST -H "Authorization: Bearer $APP_ADMIN_TOKEN" localhost:8080/admin/config/reload
kill -HUP "$(pgrep -x service)"
```

```txt
{"time":"…","level":"INFO","msg":"serving","addr":":8080"}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":true,"poll_interval":0,"signal_count":1}
```

## Settings a service writes

When the service writes the table itself — an admin API, a settings page — store each key as `config.CanonicalKey` spells it and load the table through `config.WithOverrideEntries`, so the writer and the loader share one key grammar. [`settingsstore/main.go`](settingsstore/main.go) has the `PUT /admin/settings` handler, behind a bearer token, and the `main` that serves it. Its tests run every path on SQLite and on PostgreSQL ([Build and test](#build-and-test)): two replicas writing at once among them, and on PostgreSQL a write that waits on the lock row and then reads what the write holding it committed, on a session whose default isolation is `SERIALIZABLE`. The table holds each value as JSON text, unlike the [database recipe](#settings-in-a-database)'s.

### Keys and rows

- **One grammar.** Keys are spelled `limits.max`, `upstreams["api.internal"].timeout` (a map key holding a dot) and `routes[1].path`. Every spelling of a key — a former name in an `alias` tag, another letter case — writes the one row.
- **A write replaces what is beneath it.** `Key.Within` finds the rows beneath a key, which its write replaces and its `null` deletes.
- **A write cuts into a row above it.** A row stored above a key — `limits` holding `{"max": 300}` when `limits.max` is written — has the key cut out of its value, under any spelling the value holds it by, in the same transaction and checked by the same load, so a set or a `null` beneath a row takes effect. A row left setting nothing is deleted.
- **Not a key and a key within it.** One write may not name both `limits` and `limits.max`: which wins would be the load's merge to decide, so the write is refused naming both, and the client sends the parent with the child folded in.
- **Lists and scalars are written whole.** A list or a scalar cannot be cut into, so a key beneath one a row stores, `routes[0].path` beneath a stored `routes` list, is refused: write the row's key whole.
- **Rows a release left behind stop no load.** A release that removes a field leaves rows, or parts of rows' values, at keys the schema no longer reads. The table's source is under `config.WithUnknownEntries`, which claims the keys no field reads that only the table sets, by the decoder's own rules: the service still starts, reloads and writes, and each load that finds any logs them at `Warn`. A key another source sets stays the load's, and fails it as before. A write's check claims them the same way, but refuses the write as unknown when one lies within a key the write sets.
- **A `null` deletes them.** Such a key may still be written as `null`: that deletes the rows stored at and beneath it that the schema does not read either. Any other value for such a key, a `null` with no such row stored, or a key holding `[*]`, which names no one key, is refused as unknown, and a spelling the schema refuses never deletes a row it reads.

### Checking a write

A write is checked by the load that will read it. The service's options come from one builder; a write builds the table it would leave and loads it with those options, the table read replaced by that one. So `limits.min` and `limits.max` move together, the file and the environment beneath the table are read as the next reload reads them, and a table the service would refuse is never committed. `DecodeEdits` over the live config is not that check: it misses a lower source that changed and a row deleted since the config loaded.

### The API

`PUT /admin/settings` takes one JSON object of keys and values, all written or none, with `Authorization: Bearer` and the admin token. A key set to `null` is deleted.

- **204.** Written; the reloader reads the table at once.
- **400 `the body is not one JSON object`.** Nothing is read.
- **401 `unauthorized`.** No bearer token, or the wrong one; nothing is read.
- **413 `too large`.** The body is larger than `SETTINGS_MAX_BODY_BYTES`.
- **422.** Refused, and nothing changes. The body names the client's own keys, never a value, and its `reason`:
  - `unknown`: a key names nothing the service reads.
  - `repeated`: one key spelled two ways.
  - `invalid`: the settings the write leaves do not load.
  - `full`: the table would pass its cap.
  - `enclosed`: a key lies inside a list or a scalar a stored row sets.
  - `overlap`: the write names a key and a key within it.
  - `too many`: the write names more keys than `SETTINGS_MAX_WRITE_KEYS`; `keys` is empty.
  - `too long`: a key, as it would be stored, is longer than `SETTINGS_MAX_KEY_BYTES`.

  `too many` and `too long` are refused before the write waits for its turn, so a write past them holds up no other.
- **503 `busy`, with a `Retry-After` of the query timeout.** The write ran out of time. Retrying is safe: a write sets its keys to their values, so a retry after a commit the deadline cut short, which the database may have completed, sets them again.
- **503 `unavailable`.** The settings fail to load without the write as well, so the fault is beneath it — in the file, the environment or a row already stored — or the database failed, or the client went away. See [troubleshooting](#troubleshooting).

### Writers on every replica

- **Writes take turns.** Each updates one lock row as its first statement, which the database holds until the write ends, so each reads the table the one before it left.
- **At `READ COMMITTED`.** The transaction runs at `READ COMMITTED` whatever the server's default: the level at which a write that waited reads what the one before it committed. SQLite's driver ignores the level, since its transactions are serializable and the lock row's update takes its write lock.
- **Bounded.** Configured caps bound the table in rows and in bytes, and each write in keys and in the bytes of each key. Values are read with `UseNumber`, so integers keep every digit.
- **Linear.** While a write holds the lock row it reads each stored key once and finds the rows at, above and beneath each of its keys by the key's depth, so its work grows with the table and with the write, never with their product.

### The code

<!-- excerpt: settingsstore/main.go -->

```go
// Sources are how the service loads AppConfig: Options builds the options,
// the table read through entries under the table's source options, and
// Beneath names the sources beneath the table, for an operator to check
// when the settings fail to load.
type Sources struct {
	Options func(entries Entries, table ...config.SourceOption) []config.Option
	Beneath string
}

// appSources layers the table over the file and APP_* variables.
func appSources(file string, logger *slog.Logger) Sources {
	sources := Sources{
		Options: func(entries Entries, table ...config.SourceOption) []config.Option {
			options := []config.Option{
				config.WithFile(file),
				config.WithEnvPrefix("APP"),
				config.WithOverrideEntries(entries, table...),
				config.WithLogger(logger),
			}
			return options
		},
		Beneath: file + " and the APP_* variables",
	}
	return sources
}
```

<!-- excerpt: settingsstore/main.go -->

```go
// Write applies edits to the table, all or nothing, and returns the keys it
// wrote: each key, spelled canonically, set to its value and replacing the
// rows stored beneath it, or, set to nil, deleted with them, and in either
// case cut out of the values of the rows stored above it. A key the
// schema does not read may be set only to nil, to delete the rows a release
// that removed its field left. A write naming more keys than its limits
// allow, or a longer key, is refused before it waits for its turn. Unless
// the table the write leaves loads with the service's options, and fits the
// caps or is no larger than before, the write is refused with a
// *RefusedError and nothing changes. A write whose time runs out, waiting
// for its turn or once it has it, is ErrBusy.
func (s *Settings) Write(ctx context.Context, edits map[string]any) ([]string, error) {
	if len(edits) > s.writeLimits.Keys {
		err := &RefusedError{Reason: ReasonTooMany, Keys: []string{}}
		return nil, err
	}
	writes, unread, err := canonical[AppConfig](edits, s.writeLimits.KeyBytes)
	if err != nil || len(writes) == 0 && len(unread) == 0 {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	keys, err := s.store(ctx, writes, unread)
	// Whichever step the deadline cut short, the client retries the write,
	// so every one is ErrBusy; a refusal stands, as no retry changes it.
	_, refused := errors.AsType[*RefusedError](err)
	timedOut := err != nil && !refused && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if timedOut {
		err = fmt.Errorf("%w: %w", ErrBusy, err)
		return nil, err
	}
	return keys, err
}

// store makes the write in its turn: it waits for this replica's other
// write and for the lock row, then reads the table, checks the table the
// write leaves and commits it.
func (s *Settings) store(ctx context.Context, writes map[string]any, unread []string) ([]string, error) {
	select {
	case s.writing <- struct{}{}:
		defer func() { <-s.writing }()
	case <-ctx.Done():
		err := fmt.Errorf("waiting for this replica's other settings write: %w", context.Cause(ctx))
		return nil, err
	}
	// At READ COMMITTED each statement reads what committed before it, so a
	// write that waited for the lock row reads the table the write before it
	// left; at REPEATABLE READ or SERIALIZABLE, a server default some
	// deployments set, Postgres refuses the waiting write's update instead.
	// SQLite's driver ignores the level: its transactions are serializable,
	// and updating the lock row takes the database's write lock.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		err = fmt.Errorf("beginning a settings write: %w", err)
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // after Commit, a no-op
	// Updating the lock row is the write's first statement: the database
	// holds the row until the write ends, so writes from every replica take
	// turns, and each reads the table the one before it left.
	locked, err := tx.ExecContext(ctx, "UPDATE settings_lock SET writes = writes + 1 WHERE id = 1")
	if err != nil {
		err = fmt.Errorf("taking the settings lock: %w", err)
		return nil, err
	}
	n, err := locked.RowsAffected()
	if err != nil {
		err = fmt.Errorf("taking the settings lock: %w", err)
		return nil, err
	}
	if n != 1 {
		err = errors.New("taking the settings lock: settings_lock has no row 1; run `settingsstore migrate`")
		return nil, err
	}
	stored, err := readRows(ctx, tx, s.limits.read())
	if err != nil {
		return nil, err
	}
	c, err := apply[AppConfig](stored.values, writes, unread)
	if err != nil {
		return nil, err
	}
	keys := append(slices.Collect(maps.Keys(writes)), unread...)
	slices.Sort(keys)
	texts, err := encode(writes, c.rewritten)
	if err != nil {
		return nil, err
	}
	after := tableSize{rows: len(c.table)}
	for key := range c.table {
		text, ok := texts[key]
		if ok {
			after.bytes += int64(len(key) + len(text))
		} else {
			after.bytes += stored.sizes[key]
		}
	}
	size := stored.size()
	if s.limits.refuses(size, after) {
		err = &RefusedError{Reason: ReasonFull, Keys: keys}
		return nil, err
	}
	err = s.check(ctx, stored.values, c.table, writes, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range c.deleted {
		_, err = tx.ExecContext(ctx, "DELETE FROM settings WHERE key = $1", key)
		if err != nil {
			err = fmt.Errorf("deleting %s: %w", key, err)
			return nil, err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(texts)) {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = excluded.value",
			key, texts[key])
		if err != nil {
			err = fmt.Errorf("storing %s: %w", key, err)
			return nil, err
		}
	}
	err = tx.Commit()
	if err != nil {
		err = fmt.Errorf("committing a settings write: %w", err)
		return nil, err
	}
	return keys, nil
}
```

<!-- excerpt: settingsstore/main.go -->

```go
// check loads after, the table a write of writes leaves, with the service's
// options. A table that does not load refuses the write, as does a key no
// field reads inside a value the write sets; one a stored row holds is
// tolerated, as loads tolerate it. The write is not refused when before,
// the table stored now, does not load either: then the fault lies in a
// source beneath the table or in a row already stored, and no client can
// fix it by retrying.
func (s *Settings) check(ctx context.Context, before, after, writes map[string]any, keys []string) error {
	_, err := config.Load[AppConfig](ctx, s.sources.Options(fixed(after), config.WithUnknownEntries(unknownInWrites(writes)))...)
	if err == nil || !errors.Is(err, config.ErrValidation) && !errors.Is(err, config.ErrKey) {
		return err
	}
	_, storedErr := config.Load[AppConfig](ctx, s.sources.Options(fixed(before), config.WithUnknownEntries(nil))...)
	if storedErr != nil {
		err = fmt.Errorf("the settings fail to load without this write; check %s and the settings table: %w", s.sources.Beneath, storedErr)
		return err
	}
	reason := ReasonInvalid
	_, ok := errors.AsType[*writtenUnknownError](err)
	if ok {
		reason = ReasonUnknown
	}
	err = &RefusedError{Reason: reason, Keys: keys, Err: err}
	return err
}
```

### Run

| Command | Does |
|---|---|
| `settingsstore migrate` | Applies `Schema`, which creates only what is missing, and exits. Run it once per release, before the replicas start, with a role that may create tables. |
| `settingsstore` | Serves the admin API. It runs no DDL, so its role needs only `SELECT`, `INSERT`, `UPDATE` and `DELETE` on `settings` and `settings_lock`, and replicas never race one another creating tables, which Postgres can refuse with a unique violation. Started against a database without the schema, it exits naming the migrate step. |

Both commands read the variables below: the pool, the request timeouts and caps, and the log level, `warn` by default, at which the service writes its one startup entry and nothing else while healthy.

| `SETTINGS_DATABASE_DRIVER` | `pgx`, `sqlite` | `pgx` | `pgx` for PostgreSQL, `sqlite` for [SQLite](#sqlite) |
| `SETTINGS_DATABASE_URL` | string | required | The driver's connection string; sensitive, shown in the startup entry only as `set` or `unset` |
| `SETTINGS_CONFIG_FILE` | path | `config.yaml` | The optional file beneath the environment and the table |
| `SETTINGS_ADDR` | address | `:8080` | The admin API's listen address |
| `SETTINGS_ADMIN_TOKEN` | string | required to serve | The bearer token `PUT /admin/settings` requires; sensitive, shown in the startup entry only as `set` or `unset`. `migrate` reads none |
| `SETTINGS_LOG_LEVEL` | `debug`, `info`, `warn`, `error` | `warn` | The JSON log's level; `info` adds one entry per write, written or refused, with its `key_count`; `debug` adds the `keys` to it, a key whose field is sensitive shown as its field's pattern (`tokens[*]`), since a sensitive map's entries may be named by secrets |
| `SETTINGS_MAX_OPEN_CONNS` | int | `4` | The pool's open connections |
| `SETTINGS_MAX_IDLE_CONNS` | int | `2` | The pool's idle connections, at most the open ones |
| `SETTINGS_CONN_MAX_IDLE_TIME` | duration | `5m` | How long a connection idles before it closes |
| `SETTINGS_CONN_MAX_LIFETIME` | duration | `30m` | How long a connection lives |
| `SETTINGS_QUERY_TIMEOUT` | duration | `5s` | The bound on a read of the table, and on a write with its wait for its turn |
| `SETTINGS_POLL_INTERVAL` | duration | `30s` | How often the reloader reads the table besides after a write |
| `SETTINGS_MAX_ROWS` | int, at most `1000000` | `1000` | The table's row cap: a write that would grow the table past it is refused. A read accepts up to twice the cap, so a cap lowered beneath the table leaves it readable, and fails past that, so what a read holds stays bounded |
| `SETTINGS_MAX_TABLE_BYTES` | int, at most `1073741824` | `1048576` | The table's byte cap, counting every row's key and its value's JSON text in bytes, by the row cap's rule: a write that would grow the table past it is refused, and a read accepts up to twice it. The database sends a row's key and value only while the running total of the rows' bytes, in key order, is within twice the cap, so one read holds at most twice the cap in keys and values however large a row another writer stored |
| `SETTINGS_MAX_WRITE_KEYS` | int, at most `1000000` | `SETTINGS_MAX_ROWS` | The most keys one write may name; more is a 422 `too many`, refused before the write waits for its turn. Unset, the row cap |
| `SETTINGS_MAX_KEY_BYTES` | int, at most `2048` | `1024` | The longest key a write may name, in bytes, spelled as it is stored; longer is a 422 `too long`, refused before the write waits for its turn. The bound stays beneath the largest entry PostgreSQL's btree index on `key` takes, about 2.7 KB. A row stored under a longer key, the cap since lowered, is deleted by a `null` at a key above it, or after raising the cap |
| `SETTINGS_MAX_BODY_BYTES` | int | `1048576` | The largest request body; a larger one is a 413 |
| `SETTINGS_READ_HEADER_TIMEOUT`, `SETTINGS_READ_TIMEOUT` | duration | `5s`, `10s` | The server's bounds on reading a request's headers, and the whole request |
| `SETTINGS_WRITE_TIMEOUT` | duration | `15s` | The server's bound on a response; longer than the query timeout |
| `SETTINGS_IDLE_TIMEOUT` | duration | `60s` | How long a keep-alive connection idles |
| `SETTINGS_SHUTDOWN_TIMEOUT` | duration | `10s` | The drain deadline on `SIGTERM` |

```bash
export SETTINGS_DATABASE_URL="$COOKBOOK_POSTGRES_DSN"
bin/settingsstore migrate
SETTINGS_ADMIN_TOKEN=… bin/settingsstore
curl -X PUT -H "Authorization: Bearer $SETTINGS_ADMIN_TOKEN" -d '{"limits.max": 200}' localhost:8080/admin/settings
```

```txt
{"time":"…","level":"INFO","msg":"starting","service":"settingsstore","version":"…","command":"serve","log_level":"WARN","config":{"addr":":8080","admin_token":"set","database_url":"set",…}}
```

### Security

- **A bearer token guards the API.** `settingsstore` refuses to serve without `SETTINGS_ADMIN_TOKEN`, and answers 401 to a request whose `Authorization` header is not `Bearer` and that token, compared in constant time. The token travels in clear text: serve the API on a private network or behind TLS.
- **The token and the URL stay out of the logs.** Both are sensitive fields; the startup entry shows each only as `set` or `unset`.
- **No value is echoed.** A 422's body and every log entry name keys, never values; at `debug`, a key whose field is sensitive is shown as its field's pattern.
- **Least privilege.** Serving runs no DDL, so its database role needs no privilege to create tables.

### Troubleshooting

- **`settings write timed out` at `Warn`, a 503 `busy`.** The write ran out of time waiting for its turn — behind another write of the same replica, for a pooled connection, or for the lock row another replica holds — or once it had it, reading the table, checking the write or storing it. Frequent ones mean writes take too long or arrive too fast for `SETTINGS_QUERY_TIMEOUT`: the entry's error says which step the deadline cut short.
- **`settings write abandoned` at `Warn`, a 503 `unavailable`.** The client's request ended before the write did. Nothing on the server needs fixing.
- **`writing settings` at `Error`, naming `the settings fail to load without this write`.** The service's own settings do not load even with the write left out, so no client is at fault. The entry names what to check — `SETTINGS_CONFIG_FILE`, the `APP_*` variables and the settings table — and the wrapped error names the key that fails. Fix the file or the variable and redeploy, or fix or delete the row — a row whose field a release removed is deleted by writing its key as `null`, as is a hand-written row whose key does not parse (`key "limits[x]" does not parse`), by its text — and the next poll recovers. Until then every reload fails and the service keeps its previous config.
- **`writing settings` at `Error`, naming `taking the settings lock`.** The lock row is gone: run `settingsstore migrate`, which restores it. Any other `writing settings` error is the database's.
- **`settings table over its cap` at `Warn`, on every read.** `SETTINGS_MAX_ROWS` or `SETTINGS_MAX_TABLE_BYTES` was lowered beneath the table; the entry gives the table's `rows` and `bytes` beside each cap. The service still loads the table and takes every write that does not grow it past a cap, deletes among them, and refuses one that does as `full`: delete rows through the API until the warning stops.
- **`the table holds more than N rows` or `more than N bytes`.** The table is past twice a cap, so every read fails: reloads keep the previous config, writes fail and restarts fail. Raise that cap to at least half the table's size, delete rows through the API, then lower it. Lower a cap by at most half at a time.
- **`settings the schema does not read left out of the load` at `Warn`, on every load that finds one.** `keys` names what a removed field left: write each key as `null` to delete its row, or, for a part of a row's value such as `limits.old` inside the `limits` row, write the row's key whole again.
- **`serving the admin API: SETTINGS_ADMIN_TOKEN is unset`.** Set the token; `migrate` needs none.
- **`checking the settings schema; run settingsstore migrate`.** `settingsstore` started against a database without the schema: run the migrate step.

## SQLite

The [database](#settings-in-a-database) and [settings store](#settings-a-service-writes) recipes run on SQLite with their `DATABASE_DRIVER` variable set to `sqlite` and a file for their URL:

```bash
export SETTINGS_DATABASE_DRIVER=sqlite
export SETTINGS_DATABASE_URL='/var/lib/app/settings.db?_busy_timeout=10000&_journal_mode=WAL'
```

- **`_busy_timeout=10000`** makes a connection wait up to 10 seconds for another's write. Without it, a second writer fails at once with `database is locked`. The query timeout still ends a write that waits longer than it.
- **`_journal_mode=WAL`** lets reads go on during a write. The mode is kept in the file, beside which SQLite keeps `settings.db-wal` and `settings.db-shm`: the service needs write access to the directory, and a copy of `settings.db` alone can miss committed settings.
- **One host only.** Replicas may share the file as processes on one machine. Never put it on a network filesystem, such as an NFS or `ReadWriteMany` volume: WAL needs memory the processes share, and file locks there are unreliable. Replicas on several hosts need PostgreSQL.

## Build and test

Run the tests from this directory with `GOWORK=off go test ./...`, or from the repository root:

| Command | Runs |
|---|---|
| `make cookbook-check` | `go mod tidy -diff`, `go vet`, every recipe's race tests, and the tests that load koanf's `confmap` and `file` providers and YAML parser through `config`. A test whose server's variable is unset skips |
| `make lint-cookbook` | `go vet`, `go fix -diff`, staticcheck, and golangci-lint with the repository's configuration over every issue |
| `make cookbook-integration` | The tests of the recipes that have a server, and their fixtures': the database recipes on SQLite and PostgreSQL, the Vault recipe on Vault, the AWS recipe on moto |
| `eval "$(make -s cookbook-services-up)"` | Starts PostgreSQL, Vault and moto in Docker and exports the variables that name them. `cookbook-postgres-up`, `cookbook-vault-up` and `cookbook-aws-up` start one each; `make cookbook-services-down` removes them all |

| Variable | Default | Description |
|---|---|---|
| `COOKBOOK_POSTGRES_DSN` | unset | A PostgreSQL URL. Each test gets a schema of its own, the only one on its search path, dropped when the test ends, so tests share any server |
| `COOKBOOK_VAULT_ADDR`, `COOKBOOK_VAULT_TOKEN` | unset | A Vault with a KV v2 engine at `secret/`, and a token that may write secrets and policies and create tokens. Each test writes a secret and a policy of its own and removes them |
| `COOKBOOK_AWS_ENDPOINT` | unset | An AWS emulator's URL. The tests send it made-up credentials and leave secrets under a random prefix, so never name AWS itself |
| `COOKBOOK_REQUIRE_SERVICES` | unset | `1` fails a test whose server's variable is unset instead of skipping it, so a run meant to cover the servers cannot pass without them. CI sets it |
| `COOKBOOK_PG_IMAGE`, `COOKBOOK_PG_NAME`, `COOKBOOK_PG_PORT` | `postgres:19`, `cookbook-postgres`, `55433` | Make variables: PostgreSQL's image, container name and host port |
| `COOKBOOK_VAULT_IMAGE`, `COOKBOOK_VAULT_NAME`, `COOKBOOK_VAULT_PORT` | `hashicorp/vault:2.2.3`, `cookbook-vault`, `58200` | Make variables: the same for Vault |
| `COOKBOOK_AWS_IMAGE`, `COOKBOOK_AWS_NAME`, `COOKBOOK_AWS_PORT` | `motoserver/moto:5.2.7`, `cookbook-aws`, `55000` | Make variables: the same for moto |
| `COOKBOOK_READY_SECONDS` | `60` | Make variable: how many seconds from a container's start its target waits for the server to be ready. A server that stops before then, or is not ready by then, fails the target, which prints the container's log and removes the container, so a rerun starts cleanly ([tools/service-up.sh](../../../tools/service-up.sh)) |

A server that is named and unreachable fails its tests rather than skipping them. [`internal/servicetest`](internal/servicetest/servicetest.go) reads the variables, [`internal/pgtest`](internal/pgtest/pgtest.go) is the PostgreSQL fixture, and [`internal/dbtest`](internal/dbtest/dbtest.go) runs a test on both databases.

## Code map

| Path | Holds |
|---|---|
| `vault/`, `awssecrets/`, `database/`, `kubernetes/`, `service/`, `settingsstore/` | One recipe each: a `main` package and its tests |
| `internal/dbtest` | The databases the database recipes' tests run on: SQLite, and PostgreSQL through `internal/pgtest` |
| `internal/pgtest` | The PostgreSQL fixture: a schema per test on the server `COOKBOOK_POSTGRES_DSN` names |
| `internal/runtest` | Runs a recipe's `run` until it logs a message, then stops it, and clears the machine's own variables under a recipe's prefix |
| `internal/servicetest` | The variables that name the tests' servers |
| `koanf_test.go` | Holds `config.Provider` and `config.Parser` to koanf's interfaces, loads koanf's `confmap` and `file` providers and YAML parser, and keeps an existing koanf loader under a reloader. Here because `config`'s own tests would put koanf in every consumer's module graph |
| `readme_test.go` | Holds this README's tables to the Makefile's cookbook variables |
