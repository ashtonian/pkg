package kongprovider

import (
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

type plainWorkerCmd struct {
	Bound[WorkerConfig] `envprefixes:"APP_WORKER, APP"`

	ran *WorkerConfig
}

func (c *plainWorkerCmd) Run(cfg *WorkerConfig) error {
	c.ran = cfg
	return nil
}

type queueConfig = Bound[PublisherConfig]

// sharedBase is what several commands embed, a Bound within it.
type sharedBase struct {
	Verbose bool
	Queue   queueConfig `kong:"embed,prefix='queue-'" envprefixes:""`
}

type plainCLI struct {
	Worker plainWorkerCmd `cmd:""`
	Based  struct {
		sharedBase
	} `cmd:""`
	Aliased struct {
		queueConfig `envprefixes:"APP_ALIASED"`
	} `cmd:""`
	Other workerCmd `cmd:""`
}

func TestBound_DeclaresACommandsConfigWithoutAMethod(t *testing.T) {
	environ := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithEnviron(func() []string {
			variables := []string{"APP_DB_HOST=shared", "APP_DB_PORT=1", "APP_WORKER_DB_HOST=own", "QUEUE_URL=unread"}
			return variables
		})}
		return opts, nil
	}
	var cli plainCLI
	parser, err := kong.New(&cli, Commands(t.Context(), environ))
	require.NoError(t, err)

	commands, err := CommandConfigs(parser)
	require.NoError(t, err)
	prefixes := map[string][]string{}
	for _, command := range commands {
		prefixes[command.Command] = command.EnvPrefixes
	}
	assert.Equal(t, map[string][]string{
		"worker":  {"APP_WORKER", "APP"},
		"based":   nil,
		"aliased": {"APP_ALIASED"},
		"other":   {"APP_WORKER", "APP"},
	}, prefixes)

	kctx, err := parser.Parse([]string{"worker", "--db-port", "7"})
	require.NoError(t, err)
	require.NoError(t, kctx.Run())
	want := WorkerConfig{DBHost: "own", DBPort: 7, Pool: WorkerPool{Size: 4}}
	assert.Equal(t, want, cli.Worker.Config)
	assert.Same(t, &cli.Worker.Config, cli.Worker.ran)

	_, err = parser.Parse([]string{"based", "--queue-queue-url", "nats://typed"})
	require.NoError(t, err)
	assert.Equal(t, "nats://typed", cli.Based.Queue.Config.QueueURL)
	_, err = parser.Parse([]string{"based"})
	require.NoError(t, err)
	assert.Equal(t, "nats://localhost:4222", cli.Based.Queue.Config.QueueURL)
}

// A plugin's fields are the application's, so a Bound in one is its config.
func TestBound_InAPlugin(t *testing.T) {
	var plugin struct {
		Bound[PublisherConfig] `envprefixes:"APP"`
	}
	var cli struct {
		kong.Plugins
	}
	cli.Plugins = kong.Plugins{&plugin}
	environ := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithEnviron(func() []string {
			variables := []string{"APP_QUEUE_URL=nats://set"}
			return variables
		})}
		return opts, nil
	}
	parser, err := kong.New(&cli, Commands(t.Context(), environ))
	require.NoError(t, err)
	_, err = parser.Parse(nil)
	require.NoError(t, err)
	assert.Equal(t, "nats://set", plugin.Config.QueueURL)
}

type untaggedCmd struct{ Bound[WorkerConfig] }

type twiceCmd struct {
	Bound[WorkerConfig] `envprefixes:"APP"`
}

func (c *twiceCmd) ConfigBinding() Binding {
	b := Bind(&c.Config, []string{"APP"})
	return b
}

type twoCmd struct {
	Bound[WorkerConfig] `envprefixes:"APP"`
	Queue               Bound[PublisherConfig] `embed:"" envprefixes:"APP"`
}

type nilCmd struct {
	*Bound[WorkerConfig] `envprefixes:"APP"`
}

func TestBound_Refusals(t *testing.T) {
	tests := []struct {
		name string
		cli  any
		want string
	}{
		{"no prefixes tag", &struct {
			Run untaggedCmd `cmd:""`
		}{}, "kongprovider: command run embeds the field Bound with no envprefixes tag to name the environment prefixes of its config"},
		{"a method too", &struct {
			Run twiceCmd `cmd:""`
		}{}, "kongprovider: command run declares its config twice, by the field Bound and by a ConfigBinding method"},
		{"a nil pointer", &struct {
			Run nilCmd `cmd:""`
		}{}, "kongprovider: command run embeds the nil pointer Bound"},
		{"two fields", &struct {
			Run twoCmd `cmd:""`
		}{}, "kongprovider: command run declares two configs, by the fields Bound and Queue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := kong.New(tt.cli, Commands(t.Context(), nil))
			require.ErrorContains(t, err, tt.want)
		})
	}
}
