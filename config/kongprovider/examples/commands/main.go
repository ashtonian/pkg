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
	DBHost  string `koanf:"db_host" config:"db_host" default:"localhost" desc:"Database host."`
	Workers int    `koanf:"workers" config:"workers" default:"4" validate:"min=1" desc:"Concurrent jobs."`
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
	QueueURL string `koanf:"queue_url" config:"queue_url" default:"nats://localhost:4222" desc:"Queue URL."`
}

type PublisherCmd struct {
	Config PublisherConfig `embed:""`
}

func (c *PublisherCmd) ConfigBinding() kongprovider.Binding {
	binding := kongprovider.Bind(&c.Config, []string{"APP_PUBLISHER", "APP"})
	return binding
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
