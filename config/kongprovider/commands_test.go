package kongprovider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/reload"
)

type WorkerPool struct {
	Size int `config:"size" default:"4" desc:"Pool size."`
}

// Validate is a section's rule. It refuses a value no default holds, so it
// fails only on the loaded config.
func (p *WorkerPool) Validate() error {
	if p.Size == 13 {
		err := errors.New("pool size 13 is refused")
		return err
	}
	return nil
}

type WorkerConfig struct {
	DBHost string     `config:"db_host" default:"localhost" desc:"Database host."`
	DBPort int        `config:"db_port" default:"5432" desc:"Database port."`
	Pool   WorkerPool `config:"pool" embed:"" prefix:"pool-"`
}

type workerCmd struct {
	Instance string       `help:"Instance name."`
	Config   WorkerConfig `embed:""`

	ran *WorkerConfig
}

func (c *workerCmd) ConfigBinding() Binding {
	instance := func(*kong.Context) (string, error) { return c.Instance, nil }
	instances := func(*kong.Context) ([]string, error) {
		declared := []string{"blue", "green"}
		return declared, nil
	}
	b := Bind(&c.Config, []string{"APP_WORKER", "APP"}, WithInstance(instance, instances))
	return b
}

func (c *workerCmd) Run(cfg *WorkerConfig) error {
	c.ran = cfg
	return nil
}

type PublisherConfig struct {
	QueueURL string `config:"queue_url" default:"nats://localhost:4222" desc:"Queue URL."`
}

type publisherCmd struct {
	Config PublisherConfig `embed:""`

	reloader *reload.Reloader[PublisherConfig]
}

func (c *publisherCmd) ConfigBinding() Binding {
	b := BindReloader(&c.Config, []string{"APP_PUBLISHER", "APP"}, nil)
	return b
}

func (c *publisherCmd) Run(r *reload.Reloader[PublisherConfig]) error {
	c.reloader = r
	return nil
}

type commandsCLI struct {
	Worker    workerCmd    `cmd:""`
	Publisher publisherCmd `cmd:""`
	Template  templateCmd  `cmd:""`
}

// commandsRun is one parse of commandsCLI by Commands, and the variables
// its load reported as unknown.
type commandsRun struct {
	cli      commandsCLI
	kctx     *kong.Context
	reported []string
	unknown  []config.UnknownKey
	loads    int
}

// emptyEnvironment is the options of a load that reads no variable of the
// machine: a container image may set one under a test's prefix, such as
// APP_UID, and a load refuses a variable that names no key.
func emptyEnvironment(*kong.Context) ([]config.Option, error) {
	opts := []config.Option{config.WithEnviron(func() []string { return nil })}
	return opts, nil
}

// parseCommands parses args with Commands, every load reading environ and
// reporting unknown variables without failing.
func parseCommands(t *testing.T, environ []string, args ...string) (*commandsRun, error) {
	t.Helper()
	run := &commandsRun{}
	opts := func(*kong.Context) ([]config.Option, error) {
		run.loads++
		report := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
			for _, v := range unknown.Variables {
				run.reported = append(run.reported, v.Key)
				run.unknown = append(run.unknown, v)
			}
			return nil
		})
		out := []config.Option{config.WithEnviron(func() []string { return environ }), report, discardLogs()}
		return out, nil
	}
	parser, err := kong.New(&run.cli, Commands(t.Context(), opts), kong.Exit(func(int) { t.Fatal("kong exited") }))
	require.NoError(t, err)
	run.kctx, err = parser.Parse(args)
	slices.Sort(run.reported)
	return run, err
}

// The instance's prefix is read above the command's, and the command's
// above the shared one; *cfg and Run's parameter are the loaded config.
func TestCommands_InstanceReadsItsPrefixFirst(t *testing.T) {
	environ := []string{
		"APP_DB_HOST=shared",
		"APP_WORKER_DB_HOST=worker",
		"APP_WORKER_BLUE_DB_HOST=blue",
		"APP_WORKER_GREEN_DB_PORT=6000",
	}
	for _, tt := range []struct {
		name string
		args []string
		want WorkerConfig
	}{
		{
			name: "no instance reads the command's prefix above the shared one",
			args: []string{"worker"},
			want: WorkerConfig{DBHost: "worker", DBPort: 5432, Pool: WorkerPool{Size: 4}},
		},
		{
			name: "an instance reads its own prefix first",
			args: []string{"worker", "--instance", "blue"},
			want: WorkerConfig{DBHost: "blue", DBPort: 5432, Pool: WorkerPool{Size: 4}},
		},
		{
			name: "a key the instance leaves unset comes from the command's prefix",
			args: []string{"worker", "--instance", "green"},
			want: WorkerConfig{DBHost: "worker", DBPort: 6000, Pool: WorkerPool{Size: 4}},
		},
		{
			name: "a typed flag outranks the instance",
			args: []string{"worker", "--instance", "blue", "--db-host", "flag"},
			want: WorkerConfig{DBHost: "flag", DBPort: 5432, Pool: WorkerPool{Size: 4}},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run, err := parseCommands(t, environ, tt.args...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, run.cli.Worker.Config)
			require.NoError(t, run.kctx.Run())
			assert.Same(t, &run.cli.Worker.Config, run.cli.Worker.ran, "Run's *T parameter is the config the receiver holds")
			assert.Equal(t, 1, run.loads, "only the selected command loads")
		})
	}
}

// Kong's validators see the instance's value: a section rule only Kong
// calls fails on what the instance's variable set, and a value set for an
// instance the parse did not select is not read.
func TestCommands_ValidateSeesTheLoadedInstance(t *testing.T) {
	environ := []string{"APP_WORKER_BLUE_POOL_SIZE=13"}
	_, err := parseCommands(t, environ, "worker", "--instance", "blue")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "pool size 13 is refused")

	run, err := parseCommands(t, environ, "worker", "--instance", "green")
	require.NoError(t, err)
	assert.Equal(t, 4, run.cli.Worker.Config.Pool.Size)
}

// A misspelling under the instance's prefix is reported as it was set,
// with the instance's variable it most likely meant.
func TestCommands_DiagnosticsNameTheVariableSet(t *testing.T) {
	run, err := parseCommands(t, []string{"APP_WORKER_BLUE_DB_HSOT=typo", "APP_WORKER_DB_HOST=worker"}, "worker", "--instance", "blue")
	require.NoError(t, err)
	assert.Equal(t, []config.UnknownKey{{Key: "APP_WORKER_BLUE_DB_HSOT", Suggestion: "APP_WORKER_BLUE_DB_HOST"}}, run.unknown)
}

// A command's unknown-variable report leaves out what its sibling reads and
// what the other declared instances' variables set, and names a misspelled
// key or instance, whichever command loads.
func TestCommands_UnknownVariables(t *testing.T) {
	environ := []string{
		"APP_DB_HOST=db",
		"APP_QUEUE_URL=nats://queue:4222",
		"APP_PUBLISHER_QUEUE_URL=nats://pub:4222",
		"APP_WORKER_BLUE_DB_HOST=blue",
		"APP_WORKER_GREEN_DB_HOST=green",
		"APP_WORKER_BLEU_DB_HOST=misspelled-instance",
		"APP_DB_HSOT=typo",
	}
	misspelled := []string{"APP_DB_HSOT", "APP_WORKER_BLEU_DB_HOST"}
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "an instance", args: []string{"worker", "--instance", "blue"}, want: misspelled},
		{name: "the command without an instance", args: []string{"worker"}, want: misspelled},
		{name: "the reloading sibling", args: []string{"publisher"}, want: misspelled},
		{name: "a command with no config loads nothing", args: []string{"template"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run, err := parseCommands(t, environ, tt.args...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, run.reported)
		})
	}
}

// With no handler, a command's load accepts what its siblings and the other
// declared instances read, so one environment serves every command.
func TestCommands_SiblingVariablesLoadWithoutAHandler(t *testing.T) {
	environ := []string{"APP_WORKER_DB_HOST=db", "APP_WORKER_GREEN_DB_HOST=green", "APP_PUBLISHER_QUEUE_URL=nats://pub:4222", "APP_QUEUE_URL=nats://queue:4222"}
	opts := func(*kong.Context) ([]config.Option, error) {
		out := []config.Option{config.WithEnviron(func() []string { return environ }), discardLogs()}
		return out, nil
	}
	for _, args := range [][]string{{"worker"}, {"worker", "--instance", "blue"}, {"publisher"}} {
		var cli commandsCLI
		parser, err := kong.New(&cli, Commands(t.Context(), opts))
		require.NoError(t, err)
		_, err = parser.Parse(args)
		require.NoError(t, err, "%v", args)
		if args[0] == "worker" {
			assert.Equal(t, "db", cli.Worker.Config.DBHost)
		} else {
			assert.Equal(t, "nats://pub:4222", cli.Publisher.Config.QueueURL)
		}
	}
}

func TestCommands_UndeclaredInstanceFailsTheLoad(t *testing.T) {
	_, err := parseCommands(t, nil, "worker", "--instance", "bleu")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `instance "bleu" is not declared; the instances are blue, green`)
}

// The reloading command is bound its reloader, and *cfg is a copy of its
// first snapshot, read under its own prefixes.
func TestCommands_ReloadingCommand(t *testing.T) {
	run, err := parseCommands(t, []string{"APP_QUEUE_URL=nats://shared:4222", "APP_PUBLISHER_QUEUE_URL=nats://pub:4222"}, "publisher")
	require.NoError(t, err)
	require.NoError(t, run.kctx.Run())
	r := run.cli.Publisher.reloader
	require.NotNil(t, r)
	t.Cleanup(func() { require.NoError(t, r.Stop(context.WithoutCancel(t.Context()))) })
	assert.Equal(t, "nats://pub:4222", r.Config().QueueURL)
	assert.Equal(t, *r.Config(), run.cli.Publisher.Config)
	assert.NotSame(t, r.Config(), &run.cli.Publisher.Config)
}

// Each command's help names its keys and its own variables, with no entry
// for the command anywhere but its type.
func TestCommands_HelpForEachCommand(t *testing.T) {
	for _, tt := range []struct {
		command string
		want    []string
	}{
		{command: "worker", want: []string{
			"Database host. (config: db_host; env: APP_WORKER_DB_HOST, APP_DB_HOST)",
			"Pool size. (config: pool.size; env: APP_WORKER_POOL_SIZE, APP_POOL_SIZE)",
		}},
		{command: "publisher", want: []string{
			"Queue URL. (config: queue_url; env: APP_PUBLISHER_QUEUE_URL, APP_QUEUE_URL)",
		}},
	} {
		t.Run(tt.command, func(t *testing.T) {
			var cli commandsCLI
			var help bytes.Buffer
			parser, err := kong.New(&cli, Commands(t.Context(), nil), kong.Writers(&help, &help), kong.Exit(func(int) {}))
			require.NoError(t, err)
			_, _ = parser.Parse([]string{tt.command, "--help"})
			unwrapped := strings.Join(strings.Fields(help.String()), " ")
			for _, want := range tt.want {
				assert.Contains(t, unwrapped, want)
			}
		})
	}
}

// CommandConfigs lists what Commands wires, and renders each command's
// reference with its flags.
func TestCommandConfigs(t *testing.T) {
	var cli commandsCLI
	parser, err := kong.New(&cli)
	require.NoError(t, err)
	commands, err := CommandConfigs(parser)
	require.NoError(t, err)
	require.Len(t, commands, 2)
	assert.Equal(t, "worker", commands[0].Command)
	assert.Equal(t, []string{"APP_WORKER", "APP"}, commands[0].EnvPrefixes)
	assert.Equal(t, "publisher", commands[1].Command)
	assert.Equal(t, []string{"APP_PUBLISHER", "APP"}, commands[1].EnvPrefixes)

	var out bytes.Buffer
	err = commands[0].PrintUsage(inspect.WithFormat(inspect.FormatMarkdown), inspect.WithWriter(&out))
	require.NoError(t, err)
	assert.Contains(t, out.String(), "| db_host | APP_WORKER_DB_HOST, APP_DB_HOST | --db-host |")
	assert.Contains(t, out.String(), "| pool.size | APP_WORKER_POOL_SIZE, APP_POOL_SIZE | --pool-size |")
}

// boundCmd declares the binding its test gives it.
type boundCmd struct {
	Config WorkerConfig `embed:""`

	binding func(c *boundCmd) Binding
}

func (c *boundCmd) ConfigBinding() Binding {
	b := c.binding(c)
	return b
}

type boundCLI struct {
	Bound boundCmd `cmd:""`
}

// valueCmd declares its binding on a value receiver, which binds a copy.
type valueCmd struct {
	Config WorkerConfig `embed:""`
}

func (c valueCmd) ConfigBinding() Binding {
	b := Bind(&c.Config, []string{"APP"})
	return b
}

// A CLI Commands cannot wire fails when Kong builds the parser, naming the
// command.
func TestCommands_WiringErrors(t *testing.T) {
	noInstance := func(*kong.Context) (string, error) { return "", nil }
	instances := func(*kong.Context) ([]string, error) { return nil, nil }
	for _, tt := range []struct {
		name    string
		binding func(c *boundCmd) Binding
		want    string
	}{
		{
			name:    "an empty binding",
			binding: func(*boundCmd) Binding { return Binding{} },
			want:    "kongprovider: command bound returned an empty Binding",
		},
		{
			name: "a nil config",
			binding: func(*boundCmd) Binding {
				b := Bind[WorkerConfig](nil, []string{"APP"})
				return b
			},
			want: "command bound: kongprovider: nil config",
		},
		{
			name: "an instance with no prefix",
			binding: func(c *boundCmd) Binding {
				b := Bind(&c.Config, []string{"", "_"}, WithInstance(noInstance, instances))
				return b
			},
			want: "command bound: kongprovider: an instance needs an environment prefix",
		},
		{
			name: "a config outside the command",
			binding: func(*boundCmd) Binding {
				b := Bind(&WorkerConfig{}, []string{"APP"})
				return b
			},
			want: "kongprovider: no flag of command bound writes a field of the config it declares",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cli := boundCLI{Bound: boundCmd{binding: tt.binding}}
			_, err := kong.New(&cli, Commands(t.Context(), nil))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	t.Run("a value receiver", func(t *testing.T) {
		var cli struct {
			Value valueCmd `cmd:""`
		}
		_, err := kong.New(&cli, Commands(t.Context(), nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "binds a field of its pointer receiver")
	})

	t.Run("no Configured type", func(t *testing.T) {
		var cli struct {
			Template templateCmd `cmd:""`
		}
		_, err := kong.New(&cli, Commands(t.Context(), nil))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "no type of the CLI")
		assert.Contains(t, err.Error(), "declares a config")
	})
}

// An instance name is spelled into its variables upper-cased with "-" as
// "_"; one no variable name can hold, and two that would share a prefix,
// fail the load.
func TestCommands_InstanceNames(t *testing.T) {
	for _, tt := range []struct {
		name     string
		declared []string
		instance string
		environ  []string
		want     string
		wantErr  string
	}{
		{
			name:     "a dash is an underscore",
			declared: []string{"us-east", "eu-west"},
			instance: "us-east",
			environ:  []string{"APP_US_EAST_DB_HOST=east"},
			want:     "east",
		},
		{
			name:     "a repeated name is one instance",
			declared: []string{"blue", "blue"},
			instance: "blue",
			environ:  []string{"APP_BLUE_DB_HOST=blue"},
			want:     "blue",
		},
		{
			name:     "a name no variable can hold",
			declared: []string{"blue!"},
			wantErr:  `instance name "blue!": want letters, digits`,
		},
		{
			name:     "separators alone",
			declared: []string{"-_"},
			wantErr:  `instance name "-_"`,
		},
		{
			name:     "two names that share a prefix",
			declared: []string{"us-east", "us_east"},
			wantErr:  `instances "us-east" and "us_east" both read APP_US_EAST_*`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			instance := func(*kong.Context) (string, error) { return tt.instance, nil }
			declared := func(*kong.Context) ([]string, error) { return tt.declared, nil }
			cli := boundCLI{Bound: boundCmd{binding: func(c *boundCmd) Binding {
				b := Bind(&c.Config, []string{"APP"}, WithInstance(instance, declared))
				return b
			}}}
			environ := tt.environ
			parser, err := kong.New(&cli, Commands(t.Context(), func(*kong.Context) ([]config.Option, error) {
				opts := []config.Option{config.WithEnviron(func() []string { return environ })}
				return opts, nil
			}))
			require.NoError(t, err)
			_, err = parser.Parse([]string{"bound"})
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, cli.Bound.Config.DBHost)
		})
	}
}

// The command's own options come after those Commands is given, and an
// error from either, or from the instance functions, fails Parse.
func TestCommands_ConfigOptions(t *testing.T) {
	shared := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithDefaults(map[string]any{"db_host": "shared", "db_port": 6000})}
		return opts, nil
	}
	own := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithDefaults(map[string]any{"db_host": "own"})}
		return opts, nil
	}
	cli := boundCLI{Bound: boundCmd{binding: func(c *boundCmd) Binding {
		b := Bind(&c.Config, nil, WithConfigOptions(own))
		return b
	}}}
	parser, err := kong.New(&cli, Commands(t.Context(), shared))
	require.NoError(t, err)
	_, err = parser.Parse([]string{"bound"})
	require.NoError(t, err)
	assert.Equal(t, "own", cli.Bound.Config.DBHost)
	assert.Equal(t, 6000, cli.Bound.Config.DBPort)

	failing := errors.New("no options today")
	for _, tt := range []struct {
		name    string
		binding func(c *boundCmd) Binding
	}{
		{name: "the command's options", binding: func(c *boundCmd) Binding {
			b := Bind(&c.Config, nil, WithConfigOptions(func(*kong.Context) ([]config.Option, error) { return nil, failing }))
			return b
		}},
		{name: "the instance's name", binding: func(c *boundCmd) Binding {
			b := Bind(&c.Config, []string{"APP"}, WithInstance(
				func(*kong.Context) (string, error) { return "", failing },
				func(*kong.Context) ([]string, error) { return nil, nil }))
			return b
		}},
		{name: "the declared instances", binding: func(c *boundCmd) Binding {
			b := Bind(&c.Config, []string{"APP"}, WithInstance(
				func(*kong.Context) (string, error) { return "", nil },
				func(*kong.Context) ([]string, error) { return nil, failing }))
			return b
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cli := boundCLI{Bound: boundCmd{binding: tt.binding}}
			parser, err := kong.New(&cli, Commands(t.Context(), nil))
			require.NoError(t, err)
			_, err = parser.Parse([]string{"bound"})
			require.ErrorIs(t, err, failing)
		})
	}
}

// The issue's repro: wiring that walks Kong's model after build describes
// each command's flags with DescribeFlags, where HelpFromConfig applied from
// the hook would describe nothing.
func TestDescribeFlags_InAPostBuildHook(t *testing.T) {
	var cli commandsCLI
	walk := kong.PostBuild(func(k *kong.Kong) error {
		err := DescribeFlags(k, &cli.Worker.Config, "APP_WORKER", "APP")
		return err
	})
	parser, err := kong.New(&cli, walk)
	require.NoError(t, err)
	var help string
	for _, n := range parser.Model.Children {
		for _, fl := range n.Flags {
			if fl.Name == "db-host" {
				help = fl.Help
			}
		}
	}
	assert.Equal(t, "Database host. (config: db_host; env: APP_WORKER_DB_HOST, APP_DB_HOST)", help)

	err = DescribeFlags[WorkerConfig](parser, nil)
	require.Error(t, err)
	err = DescribeFlags(nil, &cli.Worker.Config)
	require.Error(t, err)
}

type regionConfig struct {
	Name string `config:"name" default:"none"`
}

type regionSubCmd struct {
	Region regionConfig `embed:"" prefix:"sub-"`

	ran *regionConfig
}

func (c *regionSubCmd) ConfigBinding() Binding {
	b := Bind(&c.Region, []string{"SUB"})
	return b
}

func (c *regionSubCmd) Run(cfg *regionConfig) error {
	c.ran = cfg
	return nil
}

type regionCLI struct {
	Region regionConfig `embed:"" prefix:"root-"`
	Sub    regionSubCmd `cmd:""`
}

func (c *regionCLI) ConfigBinding() Binding {
	b := Bind(&c.Region, []string{"ROOT"})
	return b
}

// When the application and a command on the parsed path bind configs of
// one type, both load into their own structs, and a Run parameter of that
// type receives the command's: Kong binds by type, and the deeper binding
// is bound last.
func TestCommands_OneTypeTwiceOnThePathBindsTheDeeper(t *testing.T) {
	var cli regionCLI
	environ := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithEnviron(func() []string {
			environ := []string{"ROOT_NAME=root-env", "SUB_NAME=sub-env"}
			return environ
		})}
		return opts, nil
	}
	parser, err := kong.New(&cli, Commands(t.Context(), environ))
	require.NoError(t, err)
	kctx, err := parser.Parse([]string{"sub"})
	require.NoError(t, err)
	require.NoError(t, kctx.Run())

	assert.Equal(t, "root-env", cli.Region.Name)
	assert.Equal(t, "sub-env", cli.Sub.Region.Name)
	require.NotNil(t, cli.Sub.ran)
	assert.Same(t, &cli.Sub.Region, cli.Sub.ran)
}

type tenantConfig struct {
	Name string `config:"name" default:"none" desc:"Tenant name."`
}

// tenantLeafCmd binds a config it holds no flag of: the flags are its
// parent command's.
type tenantLeafCmd struct {
	cfg *tenantConfig
	ran *tenantConfig
}

func (c *tenantLeafCmd) ConfigBinding() Binding {
	b := Bind(c.cfg, []string{"TENANT"})
	return b
}

func (c *tenantLeafCmd) Run(cfg *tenantConfig) error {
	c.ran = cfg
	return nil
}

type tenantVersionCmd struct{}

func (tenantVersionCmd) Run() error { return nil }

type tenantCLI struct {
	Tenant struct {
		Config tenantConfig  `embed:""`
		Show   tenantLeafCmd `cmd:""`
	} `cmd:""`
	Version tenantVersionCmd `cmd:""`
}

// A config is found by the flags that write into it wherever they sit in
// the CLI: one a parent command's flags write loads when a node on the
// parsed path holds them, and not for a command beside it.
func TestCommands_ConfigWrittenByAParentCommandsFlags(t *testing.T) {
	parse := func(t *testing.T, args ...string) (*tenantCLI, int, string) {
		t.Helper()
		cli := &tenantCLI{}
		cli.Tenant.Show.cfg = &cli.Tenant.Config
		loads := 0
		environ := func(*kong.Context) ([]config.Option, error) {
			loads++
			opts := []config.Option{config.WithEnviron(func() []string {
				environ := []string{"TENANT_NAME=from-env"}
				return environ
			})}
			return opts, nil
		}
		var help bytes.Buffer
		parser, err := kong.New(cli, Commands(t.Context(), environ), kong.Writers(&help, &help), kong.Exit(func(int) {}))
		require.NoError(t, err)
		kctx, err := parser.Parse(args)
		if slices.Contains(args, "--help") {
			printed := help.String()
			return cli, loads, printed
		}
		require.NoError(t, err)
		require.NoError(t, kctx.Run())
		return cli, loads, ""
	}

	t.Run("the environment", func(t *testing.T) {
		cli, loads, _ := parse(t, "tenant", "show")
		assert.Equal(t, 1, loads)
		assert.Equal(t, "from-env", cli.Tenant.Config.Name)
		assert.Same(t, &cli.Tenant.Config, cli.Tenant.Show.ran)
	})
	t.Run("the parent's flag, typed after the command", func(t *testing.T) {
		cli, _, _ := parse(t, "tenant", "show", "--name", "typed")
		assert.Equal(t, "typed", cli.Tenant.Config.Name)
	})
	t.Run("a command beside it", func(t *testing.T) {
		cli, loads, _ := parse(t, "version")
		assert.Zero(t, loads)
		assert.Equal(t, "none", cli.Tenant.Config.Name, "Kong's default, not the load's")
	})
	t.Run("the help", func(t *testing.T) {
		_, _, help := parse(t, "tenant", "show", "--help")
		assert.Contains(t, help, "config: name; env: TENANT_NAME")
	})
}

type accountConfig struct {
	Name string `config:"name" default:"none" desc:"Account name."`
}

// accountCmd embeds its config through an interface, the one embedded field
// Kong follows to a struct the CLI already holds and does not allocate.
type accountCmd struct {
	Account any `embed:""`
}

func (c *accountCmd) ConfigBinding() Binding {
	cfg, _ := c.Account.(*accountConfig)
	b := Bind(cfg, []string{"ACCOUNT"})
	return b
}

func (c *accountCmd) Run() error { return nil }

type accountCLI struct {
	Create accountCmd `cmd:""`
	Delete accountCmd `cmd:""`
}

// Two commands that hold one config each have a flag that writes the same
// field. Both flags are described, and either loads the config.
func TestCommands_FlagsThatShareAnAddress(t *testing.T) {
	for _, command := range []string{"create", "delete"} {
		t.Run(command, func(t *testing.T) {
			shared := &accountConfig{}
			cli := &accountCLI{Create: accountCmd{Account: shared}, Delete: accountCmd{Account: shared}}
			var help bytes.Buffer
			parser, err := kong.New(cli, Commands(t.Context(), emptyEnvironment), kong.Writers(&help, &help), kong.Exit(func(int) {}))
			require.NoError(t, err)
			var targets []uintptr
			for _, fl := range allFlags(parser.Model.Node) {
				if fl.Name == "name" {
					targets = append(targets, fl.Target.UnsafeAddr())
				}
			}
			require.Len(t, targets, 2)
			require.Equal(t, targets[0], targets[1], "the two flags write one field")

			_, _ = parser.Parse([]string{command, "--help"})
			assert.Contains(t, help.String(), "Account name. (config: name; env: ACCOUNT_NAME", "the help of %s", command)

			kctx, err := parser.Parse([]string{command, "--name", "typed"})
			require.NoError(t, err)
			require.NoError(t, kctx.Run())
			assert.Equal(t, "typed", shared.Name)
		})
	}
}

// The work of a start follows the CLI's flags: one index of the flags
// serves every command's config, and only the selected command's config
// loads. Twice the commands allocate twice as often; matching every config
// against every flag would allocate three times as often here.
func TestCommands_AStartCostsItsFlags(t *testing.T) {
	allocsOf := func(commands int) float64 {
		cliType := benchCLI(commands)
		allocs := testing.AllocsPerRun(3, func() {
			cli := reflect.New(cliType).Interface()
			parser, err := kong.New(cli, kong.Writers(io.Discard, io.Discard), Commands(t.Context(), emptyEnvironment))
			if err != nil {
				t.Fatal(err)
			}
			_, err = parser.Parse([]string{"c0"})
			if err != nil {
				t.Fatal(err)
			}
		})
		return allocs
	}
	growth := allocsOf(160) / allocsOf(80)
	assert.Less(t, growth, 2.2, "allocations of a start, 160 commands over 80")
}
