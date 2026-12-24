package kongprovider_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/kongprovider"
	"github.com/ashtonian/pkg/config/reload"
)

// AppConfig is the whole schema: keys, defaults, descriptions and
// validation. Kong makes a flag of each field once a command embeds it.
type AppConfig struct {
	Port    int  `koanf:"port" config:"port" default:"8080" validate:"min=1,max=65535" short:"p" desc:"HTTP listen port"`
	Metrics bool `koanf:"metrics" config:"metrics" default:"true" negatable:"" desc:"Serve /metrics"`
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
	err = inspect.PrintUsage[AppConfig]("APP", inspect.WithFormat(inspect.FormatMarkdown), flags)
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// | Key | Environment | Flag | Type | Default | Bounds | Description |
	// | --- | --- | --- | --- | --- | --- | --- |
	// | port | APP_PORT | -p, --port | int | 8080 | value &gt;= 1, value &lt;= 65535 | HTTP listen port |
	// | metrics | APP_METRICS | --[no-]metrics | bool | true |  | Serve /metrics |
}

type WorkerConfig struct {
	DBHost string `koanf:"db_host" config:"db_host" default:"localhost" desc:"Database host."`
}

type WorkerCmd struct {
	Instance string       `help:"Deployment: blue or green."`
	Config   WorkerConfig `embed:""`
}

// ConfigBinding declares the worker's config, its prefixes, and the
// instance --instance names, read above them.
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
	fmt.Printf("worker %q: db %s\n", c.Instance, cfg.DBHost)
	return nil
}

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
	fmt.Printf("publisher: queue %s\n", cfg.QueueURL)
	return nil
}

// ExampleCommands wires two commands that each declare their own config.
// The blue worker reads APP_WORKER_BLUE_* above APP_WORKER_* and APP_*, and
// every load fails on a variable no command reads, yet none fails on the
// publisher's variables or the green worker's.
func ExampleCommands() {
	environ := []string{
		"APP_DB_HOST=db-shared",
		"APP_WORKER_BLUE_DB_HOST=db-blue",
		"APP_WORKER_GREEN_DB_HOST=db-green",
		"APP_PUBLISHER_QUEUE_URL=nats://queue:4222",
	}
	opts := func(*kong.Context) ([]config.Option, error) {
		strict := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
			return unknown
		})
		opts := []config.Option{config.WithEnviron(func() []string { return environ }), strict}
		return opts, nil
	}
	for _, args := range [][]string{
		{"worker", "--instance", "blue"},
		{"worker"},
		{"publisher"},
	} {
		var cli struct {
			Worker    WorkerCmd    `cmd:""`
			Publisher PublisherCmd `cmd:""`
		}
		parser, err := kong.New(&cli, kongprovider.Commands(context.Background(), opts))
		if err != nil {
			fmt.Println(err)
			return
		}
		kctx, err := parser.Parse(args)
		if err != nil {
			fmt.Println(err)
			return
		}
		err = kctx.Run()
		if err != nil {
			fmt.Println(err)
		}
	}

	// Output:
	// worker "blue": db db-blue
	// worker "": db db-shared
	// publisher: queue nats://queue:4222
}

// MailerConfig is a command's schema, read from that command's own file.
type MailerConfig struct {
	SMTPHost string `koanf:"smtp_host" config:"smtp_host" default:"localhost" desc:"SMTP relay."`
}

type MailerCmd struct {
	ConfigFile string       `type:"path" default:"mailer.yaml" help:"The mailer's config file."`
	Config     MailerConfig `embed:""`
}

// ConfigBinding gives the mailer a file of its own: a file every command
// loaded would fail each load on the keys only another command reads.
func (c *MailerCmd) ConfigBinding() kongprovider.Binding {
	file := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithFile(c.ConfigFile)}
		return opts, nil
	}
	binding := kongprovider.Bind(&c.Config, []string{"APP_MAILER", "APP"}, kongprovider.WithConfigOptions(file))
	return binding
}

func (c *MailerCmd) Run(cfg *MailerConfig) error {
	fmt.Printf("mailer: relay %s\n", cfg.SMTPHost)
	return nil
}

// ExampleWithConfigOptions loads a command's own file, named by a flag of
// that command, after the options every command shares.
func ExampleWithConfigOptions() {
	dir, err := os.MkdirTemp("", "kongprovider-example")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() {
		removeErr := os.RemoveAll(dir)
		if removeErr != nil {
			fmt.Println(removeErr)
		}
	}()
	path := filepath.Join(dir, "mailer.yaml")
	err = os.WriteFile(path, []byte("smtp_host: mail.internal\n"), 0o600)
	if err != nil {
		fmt.Println(err)
		return
	}

	var cli struct {
		Mailer    MailerCmd    `cmd:""`
		Publisher PublisherCmd `cmd:""`
	}
	opts := func(*kong.Context) ([]config.Option, error) {
		environ := func() []string { return nil } // the example's own: nothing set
		opts := []config.Option{config.WithEnviron(environ)}
		return opts, nil
	}
	parser, err := kong.New(&cli, kongprovider.Commands(context.Background(), opts))
	if err != nil {
		fmt.Println(err)
		return
	}
	kctx, err := parser.Parse([]string{"mailer", "--config-file", path})
	if err != nil {
		fmt.Println(err)
		return
	}
	err = kctx.Run()
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// mailer: relay mail.internal
}

// GreeterConfig is a reloading command's schema.
type GreeterConfig struct {
	Greeting string `koanf:"greeting" config:"greeting" default:"hello" desc:"What the greeter says."`
}

type GreeterCmd struct {
	Config GreeterConfig `embed:""`
}

// ConfigBinding declares a config that reloads: polled every minute once
// Run runs the reloader.
func (c *GreeterCmd) ConfigBinding() kongprovider.Binding {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)) // the reload events' logger
	sources := func(*kong.Context) ([]config.Option, error) {
		environ := func() []string {
			environ := []string{"APP_GREETING=hello from the environment"}
			return environ
		}
		opts := []config.Option{config.WithEnviron(environ), config.WithLogger(logger)}
		return opts, nil
	}
	reloadOpts := []reload.Option{reload.WithPollInterval(time.Minute)}
	binding := kongprovider.BindReloader(&c.Config, []string{"APP"}, reloadOpts, kongprovider.WithConfigOptions(sources))
	return binding
}

// Run receives the reloader, not the config, so it cannot mistake the
// startup copy in c.Config for the live config: each r.Config() is the
// latest published one. A service arms the reloader and runs it here.
func (c *GreeterCmd) Run(r *reload.Reloader[GreeterConfig]) error {
	snap := r.Snapshot()
	fmt.Printf("%s (generation %d)\n", snap.Config.Greeting, snap.Generation)
	return nil
}

// ExampleBindReloader declares a command whose config reloads: Commands
// builds the reloader during Parse and binds it for Run.
func ExampleBindReloader() {
	var cli struct {
		Greeter GreeterCmd `cmd:""`
	}
	parser, err := kong.New(&cli, kongprovider.Commands(context.Background(), nil))
	if err != nil {
		fmt.Println(err)
		return
	}
	kctx, err := parser.Parse([]string{"greeter"})
	if err != nil {
		fmt.Println(err)
		return
	}
	err = kctx.Run()
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// hello from the environment (generation 1)
}

// ExampleWithOverrides forwards a flag whose name is the CLI's own to the
// key it sets. A flag left out is not forwarded, so the key keeps the value
// beneath it.
func ExampleWithOverrides() {
	for _, args := range [][]string{{"--listen", "9000"}, {}} {
		var cli struct {
			Listen int `default:"8080" help:"Port to listen on."`
		}
		parser, err := kong.New(&cli)
		if err != nil {
			fmt.Println(err)
			return
		}
		kctx, err := parser.Parse(args)
		if err != nil {
			fmt.Println(err)
			return
		}
		cfg, err := config.Load[AppConfig](context.Background(),
			config.WithEnvPrefix("APP"),
			config.WithEnviron(func() []string {
				environ := []string{"APP_PORT=7000"}
				return environ
			}),
			kongprovider.WithOverrides(kctx, map[string]string{"listen": "port"}),
		)
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("args %v: port=%d\n", args, cfg.Port)
	}

	// Output:
	// args [--listen 9000]: port=9000
	// args []: port=7000
}

// ListenConfig has two ports: the server's and its admin interface's.
type ListenConfig struct {
	Server PortConfig `koanf:"server" config:"server"`
	Admin  PortConfig `koanf:"admin" config:"admin"`
}

type PortConfig struct {
	Port int `koanf:"port" config:"port" default:"8080"`
}

// ExampleWithOverrides_perCommand builds the mapping for the selected
// command: --port sets the server's port under serve and the admin
// interface's under admin, which one mapping by flag name cannot say.
func ExampleWithOverrides_perCommand() {
	for _, args := range [][]string{{"serve", "--port", "9000"}, {"admin", "--port", "9001"}} {
		var cli struct {
			Serve struct {
				Port int `help:"Server port."`
			} `cmd:""`
			Admin struct {
				Port int `help:"Admin port."`
			} `cmd:""`
		}
		parser, err := kong.New(&cli)
		if err != nil {
			fmt.Println(err)
			return
		}
		kctx, err := parser.Parse(args)
		if err != nil {
			fmt.Println(err)
			return
		}

		mapping := map[string]string{"port": "server.port"}
		command := kctx.Command()
		if command == "admin" {
			mapping = map[string]string{"port": "admin.port"}
		}
		cfg, err := config.Load[ListenConfig](context.Background(), kongprovider.WithOverrides(kctx, mapping))
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("%s: server=%d admin=%d\n", command, cfg.Server.Port, cfg.Admin.Port)
	}

	// Output:
	// serve: server=9000 admin=8080
	// admin: server=8080 admin=9001
}
