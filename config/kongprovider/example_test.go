package kongprovider_test

import (
	"context"
	"fmt"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"
)

// AppConfig is the whole schema: keys, defaults, descriptions and
// validation. Kong makes a flag of each field once a command embeds it.
type AppConfig struct {
	Port    int  `koanf:"port" default:"8080" validate:"min=1,max=65535" short:"p" desc:"HTTP listen port"`
	Metrics bool `koanf:"metrics" default:"true" negatable:"" desc:"Serve /metrics"`
}

type ServeCmd struct {
	AppConfig `embed:""`
}

func (c *ServeCmd) Run() error {
	fmt.Printf("port=%d metrics=%v\n", c.Port, c.Metrics)
	return nil
}

// ExampleLoad loads the config while Kong parses: --no-metrics turns metrics
// off, the untyped --port keeps the value from APP_PORT, and Run's receiver
// holds both.
func ExampleLoad() {
	var cli struct {
		Serve ServeCmd `cmd:""`
	}
	parser, err := kong.New(&cli,
		kongprovider.Load(context.Background(), &cli.Serve.AppConfig, []string{"APP"}, func(*kong.Context) ([]config.Option, error) {
			opts := []config.Option{config.WithEnviron(func() []string {
				environ := []string{"APP_PORT=9000"}
				return environ
			})}
			return opts, nil
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	kctx, err := parser.Parse([]string{"serve", "--no-metrics"})
	if err != nil {
		fmt.Println(err)
		return
	}
	err = kctx.Run()
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// port=9000 metrics=false
}

type CLI struct {
	Config    string `type:"path" default:"config.yaml" help:"Config file."`
	AppConfig `embed:""`
}

// ExampleWithOverridesFromStruct wires the same by hand, loading after
// Parse: cli.AppConfig keeps Kong's view, and cfg is the loaded config.
func ExampleWithOverridesFromStruct() {
	var cli CLI
	parser, err := kong.New(&cli, kongprovider.HelpFromConfig(&cli.AppConfig, "APP"))
	if err != nil {
		fmt.Println(err)
		return
	}
	kctx, err := parser.Parse([]string{"--no-metrics"})
	if err != nil {
		fmt.Println(err)
		return
	}

	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_PORT=9000"}
			return environ
		}),
		kongprovider.WithOverridesFromStruct(kctx, &cli.AppConfig),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Printf("loaded: port=%d metrics=%v\n", cfg.Port, cfg.Metrics)
	fmt.Printf("Kong's view: port=%d\n", cli.Port)

	for _, f := range parser.Model.Flags {
		if f.Name == "port" {
			fmt.Println(f.Help)
		}
	}

	// Output:
	// loaded: port=9000 metrics=false
	// Kong's view: port=8080
	// HTTP listen port (config: port; env: APP_PORT)
}

// ExampleUsageFlags documents every setting with its variable and the flag
// that sets it.
func ExampleUsageFlags() {
	var cli struct {
		Serve ServeCmd `cmd:""`
	}
	parser, err := kong.New(&cli)
	if err != nil {
		fmt.Println(err)
		return
	}
	flags, err := kongprovider.UsageFlags(parser, &cli.Serve.AppConfig)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = config.PrintUsage[AppConfig]("APP", config.WithFormat(config.FormatMarkdown), flags)
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// | Key | Environment | Flag | Type | Default | Bounds | Description |
	// | --- | --- | --- | --- | --- | --- | --- |
	// | port | APP_PORT | -p, --port | int | 8080 | value &gt;= 1, value &lt;= 65535 | HTTP listen port |
	// | metrics | APP_METRICS | --[no-]metrics | bool | true |  | Serve /metrics |
}
