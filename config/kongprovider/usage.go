package kongprovider

import (
	"errors"
	"slices"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

// kongDefaultNegation is the value Kong gives a flag's Tag.Negatable for a
// bare `negatable:""`: the flag negates as --no-<name>. Kong keeps the
// constant unexported; a test pins it to Kong's help.
const kongDefaultNegation = "_"

// UsageFlags returns a inspect.PrintOption that adds a Flag column to
// inspect.PrintUsage's table and Markdown: for each key, the flag of the CLI k
// built that writes that field of cfg, named as Kong's help names it —
// --db-host, -p, --port, --[no-]metrics. A key no flag sets has an empty
// cell: a field tagged kong:"-", one whose flag is hidden, a map entry's or
// list element's row. A key several flags set, as when two commands hold
// one config, lists each of them, separated by a comma and a space:
// --mode, --other-mode. They come in the order Kong's model holds them: a
// command's own flags, then those of its subcommands, each as the CLI struct
// declares them. Flags that read the same, such as the --name of two
// commands, are listed once. cfg is the config struct inside the CLI struct
// k was built from, as [HelpFromConfig] takes it, and T the config
// PrintUsage describes:
//
//	var cli CLI
//	parser, err := kong.New(&cli)
//	// ...
//	flags, err := kongprovider.UsageFlags(parser, &cli.Serve.AppConfig)
//	// ...
//	err = inspect.PrintUsage[AppConfig]("APP", inspect.WithFormat(inspect.FormatMarkdown), flags)
//
// It fails as HelpFromConfig does: with config.ErrSchema on an invalid field
// catalog, config.ErrKey on ambiguous field addresses, and an error when no
// flag of the CLI writes into cfg.
func UsageFlags[T any](k *kong.Kong, cfg *T) (inspect.PrintOption, error) {
	if k == nil {
		err := errors.New("kongprovider: nil Kong parser")
		return nil, err
	}
	if cfg == nil {
		err := errors.New("kongprovider: nil config")
		return nil, err
	}
	option, err := usageFlags(indexFlags(k.Model), cfg)
	return option, err
}

// usageFlags is UsageFlags over the flags of index.
func usageFlags[T any](index *flagIndex, cfg *T) (inspect.PrintOption, error) {
	matches, err := config.MatchTargets(cfg, index.targets)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		err = errNoFlag(index.cli)
		return nil, err
	}
	// MatchTargets returns the matches by position in index.flags, the order
	// a key's cell lists its flags in.
	names := make(map[string][]string, len(matches))
	for _, match := range matches {
		fl := index.flags[match.Target]
		if fl.Hidden {
			continue
		}
		key := match.Field.Path
		name := flagUsage(fl)
		if slices.Contains(names[key], name) {
			continue
		}
		names[key] = append(names[key], name)
	}
	cells := make(map[string]string, len(names))
	for key, flags := range names {
		cells[key] = strings.Join(flags, ", ")
	}
	column := inspect.WithUsageColumn("Flag", func(e inspect.UsageEntry) string {
		cell := cells[e.Key]
		return cell
	})
	return column, nil
}

// flagUsage names fl as Kong's help does, without its placeholder: its short
// name, then its long one, and for a negatable boolean its negation.
func flagUsage(fl *kong.Flag) string {
	name := fl.Name
	if fl.IsBool() {
		switch fl.Tag.Negatable {
		case "":
		case kongDefaultNegation:
			name = "[no-]" + name
		default:
			name += "/" + fl.Tag.Negatable
		}
	}
	text := "--" + name
	if fl.Short != 0 {
		text = "-" + string(fl.Short) + ", " + text
	}
	return text
}
