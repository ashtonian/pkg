# Commands with their own config

[kongprovider](../../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

A binary that runs several services as subcommands gives each its own config type and its own prefixes above a shared one. Each command declares its config on its type, and `Commands` wires every one it finds in the CLI, so adding a command adds no entry at the root. A command that needs only its prefixes embeds a `Bound`, as the publisher does; one with an instance, options of its own or a reloader has a `ConfigBinding` method, as the worker does:

```go
package main

import (
	"context"
	"fmt"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"
)

// WorkerConfig is the worker's schema. Kong makes a flag of each field.
type WorkerConfig struct {
	DBHost  string `config:"db_host" default:"localhost" desc:"Database host."`
	Workers int    `config:"workers" default:"4" validate:"min=1" desc:"Concurrent jobs."`
}

type WorkerCmd struct {
	Instance string       `help:"Deployment: blue or green. Reads APP_WORKER_<INSTANCE>_* first."`
	Config   WorkerConfig `embed:""`
}

// ConfigBinding declares the worker's config: the struct its flags write,
// the prefixes it reads, and the instance read above them. The instances are
// the deployments of the worker that share one environment, each with
// variables of its own: APP_WORKER_BLUE_*, APP_WORKER_GREEN_*.
func (c *WorkerCmd) ConfigBinding() kongprovider.Binding {
	instance := func(*kong.Context) (string, error) { return c.Instance, nil }
	instances := func(*kong.Context) ([]string, error) {
		declared := []string{"blue", "green"}
		return declared, nil
	}
	binding := kongprovider.Bind(&c.Config, []string{"APP_WORKER", "APP"}, kongprovider.WithInstance(instance, instances))
	return binding
}

func (c *WorkerCmd) Run(cfg *WorkerConfig) error {
	fmt.Printf("worker %q: db %s, %d workers\n", c.Instance, cfg.DBHost, cfg.Workers)
	return nil
}

// PublisherConfig is the publisher's schema, a type of its own.
type PublisherConfig struct {
	QueueURL string `config:"queue_url" default:"nats://localhost:4222" desc:"Queue URL."`
}

// PublisherCmd needs only its prefixes, so it embeds a Bound and has no method.
type PublisherCmd struct {
	kongprovider.Bound[PublisherConfig] `envprefixes:"APP_PUBLISHER,APP"`
}

func (c *PublisherCmd) Run(cfg *PublisherConfig) error {
	fmt.Printf("publishing to %s\n", cfg.QueueURL)
	return nil
}

// SettingsCmd holds no config: it lists every command's settings from the
// same declarations Commands wires.
type SettingsCmd struct{}

func (SettingsCmd) Run(k *kong.Kong) error {
	commands, err := kongprovider.CommandConfigs(k)
	if err != nil {
		return err
	}
	for _, c := range commands {
		fmt.Printf("%s\n", c.Command)
		err = c.PrintUsage()
		if err != nil {
			return err
		}
	}
	return nil
}

type CLI struct {
	Worker    WorkerCmd    `cmd:"" help:"Run jobs."`
	Publisher PublisherCmd `cmd:"" help:"Publish events."`
	Settings  SettingsCmd  `cmd:"" help:"List every command's settings."`
}

func main() {
	ctx := context.Background()
	var cli CLI
	// Every load fails on a variable no command reads, such as APP_DB_HSOT,
	// and on a key the selected command's config does not read. A variable
	// another command or another instance reads is not reported.
	strict := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
			return unknown
		})}
		return opts, nil
	}
	kctx := kong.Parse(&cli, kongprovider.Commands(ctx, strict))
	kctx.FatalIfErrorf(kctx.Run())
}
```

```txt
$ export APP_DB_HOST=db-shared APP_WORKER_BLUE_DB_HOST=db-blue APP_WORKER_GREEN_WORKERS=8 APP_PUBLISHER_QUEUE_URL=nats://queue:4222

$ app worker --instance blue
worker "blue": db db-blue, 4 workers

$ app worker --instance green
worker "green": db db-shared, 8 workers

$ app publisher
publishing to nats://queue:4222

$ APP_DB_HSOT=db app worker --instance blue
app: error: config validation: environment variables no field of main.WorkerConfig reads: APP_DB_HSOT (did you mean APP_DB_HOST?)

$ app worker --instance bleu
app: error: kongprovider: instance "bleu" is not declared; the instances are blue, green

$ app worker --help
Usage: app worker [flags]

Run jobs.

Flags:
  -h, --help                   Show context-sensitive help.

      --instance=STRING        Deployment: blue or green. Reads
                               APP_WORKER_<INSTANCE>_* first.
      --db-host="localhost"    Database host. (config: db_host; env:
                               APP_WORKER_DB_HOST, APP_DB_HOST)
      --workers=4              Concurrent jobs. (config: workers; env:
                               APP_WORKER_WORKERS, APP_WORKERS)

$ app settings
worker
KEY      ENV                              FLAG       TYPE    DEFAULT    DESCRIPTION
db_host  APP_WORKER_DB_HOST, APP_DB_HOST  --db-host  string  localhost  Database host.
workers  APP_WORKER_WORKERS, APP_WORKERS  --workers  int     4          Concurrent jobs.
publisher
KEY        ENV                                     FLAG         TYPE    DEFAULT                DESCRIPTION
queue_url  APP_PUBLISHER_QUEUE_URL, APP_QUEUE_URL  --queue-url  string  nats://localhost:4222  Queue URL.
```

The program is [`examples/commands`](main.go); run it with `cd examples/commands && APP_WORKER_BLUE_DB_HOST=db-blue go run . worker --instance blue`. `ExampleCommands` in `example_test.go` runs the same wiring with its output checked.

- **Each command loads its own config.** `Bound[T]` holds the struct the command's flags write, as `Config`, and its `envprefixes` tag lists the prefixes it reads, most specific first; the tag is required, and `envprefixes:""` reads no variable. In a `ConfigBinding` method, `Bind` declares the same two and takes options; `BindReloader` does the same for a command that reloads, whose `Run` takes the `*reload.Reloader[T]` (`ExampleBindReloader`). `Commands` loads the selected command's config as `Load` or `LoadReloader` would: during Parse, before Kong validates, into the struct the binding names, which `Run` then receives. Its options function runs for every command that loads, and `WithConfigOptions` adds a command's own options after it (`ExampleWithConfigOptions`); a binding takes one, the last given. A command that declares no config, such as `settings`, loads nothing.
- **Instances.** `WithInstance` makes a command one of several deployments that share an environment. The instance a parse names is read above the binding's prefixes, under the first prefix and its name upper-cased with `-` written `_`: `--instance blue` reads `APP_WORKER_BLUE_*` above `APP_WORKER_*` and `APP_*`, and the command's struct and its `Validate` methods hold what that reads. Instances are declared: a name that is not one of them fails the load. The declared list is read for every command's load, so it comes from code or a flag of the application, never one of the command's own flags.
- **A sibling's variables are not unknown.** Every load claims, with `config.WithVariablesOf`, what each other declared config reads under its prefixes and its declared instances' prefixes. The config module fails a load on a variable no key reads from v0.19.0 on, and before that with a strict `config.WithUnknownKeys` handler. A load then fails only on a variable no command reads: the blue worker's load accepts `APP_PUBLISHER_QUEUE_URL` and `APP_WORKER_GREEN_WORKERS` and refuses `APP_DB_HSOT`, and it would refuse `APP_WORKER_BLEU_DB_HOST`, a misspelled instance, too. The report names the variable as it was set.
- **A sibling's file keys are.** `Commands` claims variables, not keys, and config fails a load on a key no field of the command's config reads. A file every command loads therefore fails each command on the keys only its siblings read. Give each command a file of its own through `WithConfigOptions`, named by a flag of that command, as `ExampleWithConfigOptions` does. Or claim the siblings' keys among the shared options with `config.WithKeysOf[PublisherConfig]()`, from the first config release that has it, which keeps the file strict for every key no command reads. `config.WithAllowUnknownKeys` accepts the file too, but gives up typo detection for it.
- **One config type twice on a path.** When the application and a command on the parsed path both bind a config of one type, both load into their own structs, and a `Run` parameter of that type receives the command's: Kong binds by type, and the deeper binding is bound last.
- **Help and reference from the same declarations.** Each command's flags are described under its own prefixes. `CommandConfigs` lists the declared configs in help order, and `CommandConfig.PrintUsage` renders each one as `inspect.PrintUsage` does, with the Flag column `UsageFlags` makes.
- **Wiring of your own.** `DescribeFlags` describes one config's flags on a built parser. It is for a `kong.PostBuild` hook that walks Kong's model: Kong does not apply post-build options that such a hook adds, so `HelpFromConfig` applied there describes nothing.
