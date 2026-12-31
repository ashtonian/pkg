# Integrations

[config](../README.md) · [Guides](../README.md#guides) · [Go API](https://pkg.go.dev/github.com/ashtonian/pkg/config)

## Recipes

Complete programs, each with a test and a page beside its code, are in the
[cookbook](../examples/cookbook/README.md): HashiCorp Vault, AWS Secrets Manager, settings
in a database, Kubernetes ConfigMap and Secret volumes, a whole service, and a settings API
a service writes through.

## CLI flags

[kongprovider](../kongprovider) loads the [Kong](https://github.com/alecthomas/kong) flags a user typed as the highest-precedence source, mapped to keys by the config field each flag writes, and fills Kong's help from the config struct. Embed the config in the command that uses it; `kongprovider.Load` loads it while Kong parses, before Kong runs any `Validate` method, and writes it into that struct, so the command's fields and `Run` see the loaded config. The [kongprovider quick start](../kongprovider/README.md#quick-start) is a minimal program and [a complete CLI](../kongprovider/examples/cli/README.md) a fuller one; the cookbook's [whole service](../examples/cookbook/service/README.md) adds subcommands, a reloader and admin endpoints.

Upgrade `config` and `config/kongprovider` together: the provider's [operations table](../kongprovider/README.md#operations) says which versions build with which.

`kongprovider.LoadReloader` builds a `reload.Reloader` the same way and binds it for `Run`. Loading after `kong.Parse` with `HelpFromConfig` and `WithOverridesFromStruct` leaves the struct inside the CLI holding Kong's defaults and typed flags — and Kong calls its `Validate` method on those during Parse — so prefer `Load`; see the [kongprovider README](../kongprovider/README.md#wiring-by-hand).

A binary that runs several services as subcommands gives each command its own config type and prefixes: each command embeds a `kongprovider.Bound` or implements `kongprovider.Configured`, and `kongprovider.Commands` wires every one it finds in the CLI. It claims each sibling's variables; a file the commands share needs each sibling's keys claimed too, with [`WithKeysOf`](schema.md#a-file-shared-with-another-program), or a file per command. See [commands with their own config](../kongprovider/examples/commands/README.md).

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
