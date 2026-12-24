# Integrations and recipes

[Documentation](README.md) · [Quick start](../README.md#quick-start) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

- [Recipes](#recipes)
- [CLI flags](#cli-flags)
- [Decoding a map](#decoding-a-map)
- [Keeping an existing koanf loader](#keeping-an-existing-koanf-loader)

## Recipes

Complete programs, each with a test, in the [cookbook](../examples/cookbook):

- [HashiCorp Vault](../examples/cookbook/README.md#hashicorp-vault) — a KV v2 secret as config keys, with the token a Vault Agent keeps current.
- [AWS Secrets Manager](../examples/cookbook/README.md#aws-secrets-manager) — `secret` tags resolved per environment.
- [Settings in a database](../examples/cookbook/README.md#settings-in-a-database) — a table read on every reload through `NewMapProvider`.
- [Kubernetes ConfigMap and Secret volumes](../examples/cookbook/README.md#kubernetes-configmap-and-secret-volumes) — the file watch on a ConfigMap, Secret keys through `k8smount` and its watch.
- [A whole service](../examples/cookbook/README.md#a-whole-service) — Kong flags, validation, hot reload, appliers, admin endpoints, metrics and graceful shutdown.
- [Settings a service writes](../examples/cookbook/README.md#settings-a-service-writes) — an admin API behind a bearer token that stores `CanonicalKey` rows, checks each write with the service's own load and reloads them through `WithOverrideEntries`.

## CLI flags

[kongprovider](../kongprovider) loads the [Kong](https://github.com/alecthomas/kong) flags a user typed as the highest-precedence source, mapped to keys by the config field each flag writes, and fills Kong's help from the config struct. Embed the config in the command that uses it; `kongprovider.Load` loads it while Kong parses, before Kong runs any `Validate` method, and writes it into that struct, so the command's fields and `Run` see the loaded config. The [kongprovider quick start](../kongprovider/README.md#quick-start) is a minimal program and [a complete CLI](../kongprovider/README.md#a-complete-cli) a fuller one; the cookbook's [whole service](../examples/cookbook/README.md#a-whole-service) adds subcommands, a reloader and admin endpoints.

`config` v0.18.0 and later need `config/kongprovider` v0.9.0 or later; upgrade both together.

`kongprovider.LoadReloader` builds a `reload.Reloader` the same way and binds it for `Run`. Loading after `kong.Parse` with `HelpFromConfig` and `WithOverridesFromStruct` leaves the struct inside the CLI holding Kong's defaults and typed flags — and Kong calls its `Validate` method on those during Parse — so prefer `Load`; see the [kongprovider README](../kongprovider/README.md#wiring-by-hand).

A binary that runs several services as subcommands gives each command its own config type and prefixes: each command implements `kongprovider.Configured`, and `kongprovider.Commands` wires every one it finds in the CLI. It claims each sibling's variables; a file the commands share needs each sibling's keys claimed too, with [`WithKeysOf`](schema.md#a-file-shared-with-another-program), or a file per command. See [commands with their own config](../kongprovider/README.md#commands-with-their-own-config).

## Decoding a map

`Decode[T](ctx, data, opts...)` runs a map you already hold — a plugin's settings block, a parsed document, a test fixture — through the same pipeline as `Load`: tag defaults beneath it, aliases and separators, strict keys, decode hooks, secrets, post-load hooks and validation. `data` loads as a base provider, so a file, variable or flag that `opts` add loads above it.

```go
block, ok := settings["audit"].(map[string]any)
if !ok {
	block = map[string]any{} // no audit block: every field takes its default
}
plugin, err := config.Decode[PluginConfig](ctx, block)
```

## Keeping an existing koanf loader

A service that already loads with koanf can take the reload lifecycle alone: hand its loader to `reload.NewFunc` and name the files it reads. Its struct carries both libraries' tags, `koanf:"rate" config:"rate"`: koanf decodes by the first, and the reloader names what changed by the second.

<!-- excerpt: ../examples/cookbook/koanf_test.go -->

```go
reloader, err := reload.NewFunc(ctx, func(context.Context) (*AppConfig, error) {
	k := koanf.New(".")
	err := k.Load(file.Provider(path), yaml.Parser())
	if err != nil {
		return nil, err
	}
	cfg := new(AppConfig)
	err = k.Unmarshal("", cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Rate < 1 {
		err = errors.New("rate must be at least 1")
		return nil, err // return only a complete, valid config
	}
	return cfg, nil
}, logger, reload.WithWatchedFiles(path), reload.WithFileWatch(0))
```
