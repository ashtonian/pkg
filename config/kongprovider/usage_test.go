package kongprovider

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config/inspect"
)

type usageDB struct {
	Host     string `config:"host" default:"localhost" desc:"Database host"`
	Password string `config:"password" kong:"-" desc:"Database password"`
}

type usageConfig struct {
	Port    int               `config:"port" default:"8080" short:"p" desc:"Listen port"`
	Metrics bool              `config:"metrics" default:"true" negatable:"" desc:"Serve metrics"`
	Verbose bool              `config:"verbose" negatable:"quiet" desc:"Log more"`
	Debug   bool              `config:"debug" hidden:"" desc:"Debug endpoints"`
	Labels  map[string]string `config:"labels" kong:"-" desc:"Labels"`
	DB      usageDB           `config:"db" embed:"" prefix:"db-"`
}

type usageCLI struct {
	Config string `type:"path" help:"Config file."`
	Serve  struct {
		App usageConfig `embed:""`
	} `cmd:""`
}

func TestUsageFlags(t *testing.T) {
	var cli usageCLI
	parser, err := kong.New(&cli)
	require.NoError(t, err)
	flags, err := UsageFlags(parser, &cli.Serve.App)
	require.NoError(t, err)
	var md bytes.Buffer
	require.NoError(t, inspect.PrintUsage[usageConfig]("APP", inspect.WithWriter(&md), inspect.WithFormat(inspect.FormatMarkdown), flags))

	rows := flagCells(md.String())
	assert.Equal(t, "Flag", rows["Key"])
	tests := []struct{ key, flag string }{
		{"port", "-p, --port"},
		{"metrics", "--[no-]metrics"},
		{"verbose", "--verbose/quiet"},
		{"debug", ""},     // hidden
		{"labels", ""},    // kong:"-"
		{"labels[*]", ""}, // a map entry's row
		{"db.host", "--db-host"},
		{"db.password", ""}, // kong:"-"
	}
	for _, tt := range tests {
		got, ok := rows[tt.key]
		assert.True(t, ok, "no row for %s", tt.key)
		assert.Equal(t, tt.flag, got, tt.key)
	}
	assert.NotContains(t, md.String(), "--config", "the CLI's own flags are not the config's")
}

// flagCells is the Flag cell of each row of a Markdown usage table, by key.
func flagCells(markdown string) map[string]string {
	rows := map[string]string{}
	for line := range strings.Lines(markdown) {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), " | ")
		if len(cells) > 2 {
			rows[strings.TrimSpace(cells[0])] = strings.TrimSpace(cells[2])
		}
	}
	return rows
}

type sharedUsageConfig struct {
	Mode  string `config:"mode" default:"ephemeral"`
	Debug bool   `config:"debug" hidden:""`
}

type sharedUsageCmd struct {
	Config any `embed:""`
}

type prefixedUsageCmd struct {
	Config any `embed:"" prefix:"other-"`
}

// Commands that hold one config give each of its keys a flag apiece.
func TestUsageFlags_NamesEveryFlagOfAKey(t *testing.T) {
	shared := &sharedUsageConfig{}
	tests := []struct {
		name string
		cli  any
		mode string
	}{
		{
			name: "flags that differ, in the order the commands are declared",
			cli: &struct {
				A sharedUsageCmd   `cmd:""`
				B prefixedUsageCmd `cmd:""`
			}{sharedUsageCmd{shared}, prefixedUsageCmd{shared}},
			mode: "--mode, --other-mode",
		},
		{
			name: "the prefixed command declared first",
			cli: &struct {
				B prefixedUsageCmd `cmd:""`
				A sharedUsageCmd   `cmd:""`
			}{prefixedUsageCmd{shared}, sharedUsageCmd{shared}},
			mode: "--other-mode, --mode",
		},
		{
			name: "a command's own flag before its subcommand's",
			cli: &struct {
				B      prefixedUsageCmd `cmd:""`
				Config any              `embed:""`
			}{prefixedUsageCmd{shared}, shared},
			mode: "--mode, --other-mode",
		},
		{
			name: "flags that read the same are listed once",
			cli: &struct {
				Create sharedUsageCmd `cmd:""`
				Delete sharedUsageCmd `cmd:""`
			}{sharedUsageCmd{shared}, sharedUsageCmd{shared}},
			mode: "--mode",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parser, err := kong.New(tt.cli)
			require.NoError(t, err)
			flags, err := UsageFlags(parser, shared)
			require.NoError(t, err)
			var md bytes.Buffer
			require.NoError(t, inspect.PrintUsage[sharedUsageConfig]("APP", inspect.WithWriter(&md), inspect.WithFormat(inspect.FormatMarkdown), flags))
			rows := flagCells(md.String())
			assert.Equal(t, tt.mode, rows["mode"])
			debug, ok := rows["debug"]
			assert.True(t, ok, "no row for debug")
			assert.Empty(t, debug, "hidden flags are left out")
		})
	}
}

// A flag is named as Kong's own help names it, short name and negation
// included.
func TestUsageFlags_NamesMatchKongHelp(t *testing.T) {
	var cli usageCLI
	var help bytes.Buffer
	parser, err := kong.New(&cli, kong.Writers(&help, &help), kong.Exit(func(int) {}))
	require.NoError(t, err)
	_, _ = parser.Parse([]string{"serve", "--help"})
	fields, err := fieldsOfFlags(&cli.Serve.App, indexFlags(parser.Model))
	require.NoError(t, err)
	for fl := range fields {
		if !fl.Hidden {
			assert.Contains(t, help.String(), flagUsage(fl), fl.Name)
		}
	}
}

func TestUsageFlags_Errors(t *testing.T) {
	var cli usageCLI
	parser, err := kong.New(&cli)
	require.NoError(t, err)
	var outside usageConfig
	tests := []struct {
		name string
		call func() error
	}{
		{"nil parser", func() error { _, err := UsageFlags[usageConfig](nil, &cli.Serve.App); return err }},
		{"nil config", func() error { _, err := UsageFlags[usageConfig](parser, nil); return err }},
		{"config outside the CLI", func() error { _, err := UsageFlags(parser, &outside); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Error(t, tt.call())
		})
	}
}
