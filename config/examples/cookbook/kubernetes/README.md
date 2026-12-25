# Kubernetes ConfigMap and Secret volumes

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

Mount the ConfigMap that holds `config.yaml` and the Secret that holds the credentials as volumes — without `subPath`, which the kubelet never updates. koanf's `k8smount` provider reads each Secret key as a config key. The file watch follows the `..data` swap of both volumes: `WithWatchedFiles` takes the Secret's directory, so a rotated value or a key added later reloads, and so does a rotation between the first load and the start of the watch. An invalid update keeps the last valid config. [`kubernetes/main.go`](main.go) has the manifest and the `main` that arms the reloader before reporting ready.

<!-- excerpt: main.go -->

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

**Run.** In a pod, mount the volumes at the default paths, as the manifest at the top of [`kubernetes/main.go`](main.go) does. Elsewhere, point the boot variables at two directories: one holding `config.yaml`, one holding a file per Secret key.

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
