// Package kongprovider brings Kong CLI flags into config as its
// highest-precedence source, and describes the config struct in Kong's help.
//
// It lives in its own module so that config does not depend on
// alecthomas/kong; only callers who import kongprovider take that dependency.
//
// Only flags the user typed on the command line are forwarded, in any
// spelling Kong accepts: long, short, alias, `--flag=value`, and negated
// booleans (`--no-flag`). Kong defaults and values Kong resolved from its own
// resolvers are not forwarded, so they never override a config file or an
// environment variable — the config struct's `default` tags are the defaults.
//
// The default wiring embeds the config struct in the command that uses it:
// Kong makes a flag of each field, and [Load] loads the config during Parse,
// before Kong validates, and writes it into that struct. The command's
// fields, a Run method's *AppConfig parameter, and the Validate methods Kong
// calls all see the loaded config: files, environment, secrets and typed
// flags.
//
//	type AppConfig struct {
//	    Port  int  `config:"port" default:"8080" short:"p" desc:"HTTP listen port"`
//	    Debug bool `config:"debug" negatable:""`
//	}
//	type ServeCmd struct {
//	    AppConfig `embed:""`
//	}
//	func (c *ServeCmd) Run() error { return serve(c.Port) }
//
//	type CLI struct {
//	    Config string   `type:"path" default:"config.yaml" help:"Config file."`
//	    Serve  ServeCmd `cmd:""`
//	}
//
//	var cli CLI
//	kctx := kong.Parse(&cli, kongprovider.Load(ctx, &cli.Serve.AppConfig, []string{"APP"},
//	    func(*kong.Context) ([]config.Option, error) {
//	        return []config.Option{config.WithFile(cli.Config)}, nil
//	    }))
//	kctx.FatalIfErrorf(kctx.Run())
//
// A service that reloads uses [LoadReloader], which binds a
// reload.Reloader[T] for Run instead.
//
// A binary that runs several services as subcommands declares each
// command's config on its type, by embedding a [Bound] or implementing
// [Configured], and wires them all with [Commands]. Each command reads its
// own prefixes above a shared one, a deployment's instance above those
// ([WithInstance]), and its unknown-variable report leaves out what the other
// commands and instances read:
//
//	type WorkerCmd struct {
//	    Instance string       `help:"Deployment."`
//	    Config   WorkerConfig `embed:""`
//	}
//	func (c *WorkerCmd) ConfigBinding() kongprovider.Binding {
//	    return kongprovider.Bind(&c.Config, []string{"APP_WORKER", "APP"},
//	        kongprovider.WithInstance(
//	            func(*kong.Context) (string, error) { return c.Instance, nil },
//	            func(*kong.Context) ([]string, error) { return []string{"blue", "green"}, nil }))
//	}
//
//	kctx := kong.Parse(&cli, kongprovider.Commands(ctx, nil))
//
// `app worker --instance blue` then reads APP_WORKER_BLUE_* above
// APP_WORKER_* and APP_*. [CommandConfigs] lists the same declarations for a
// reference of every command's settings.
//
// [HelpFromConfig] and [WithOverridesFromStruct] are the two halves of that
// wiring, for a program that loads the config itself after Parse. Kong then
// validates and exposes its own copy of the struct — defaults and typed
// flags only — so a Validate method on the config is called on that copy
// before any file or variable is read. For a CLI struct that does not hold
// the config struct, [WithOverrides] takes an explicit flag name → key
// mapping. [UsageFlags] adds each key's flag to inspect.PrintUsage's tables,
// and [DescribeFlags] describes one config's flags on a built parser, for
// wiring that walks Kong's model itself.
package kongprovider

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
)

// New returns a provider over the flags the user typed. mapping maps a Kong
// flag name to the config dot-path it sets ("port" → "server.port").
//
// Kong records each flag it parses from argv as an element of ctx.Path, under
// the flag's canonical name whatever spelling was typed, with the value
// already applied — so `--no-feature` arrives as feature=false. Elements a
// resolver supplied are marked Resolved, and defaults never appear: that is
// exactly the "typed by the user" distinction. Flag.Set cannot be used for
// it: Kong sets that for applied defaults too.
//
// Values unflatten into the key tree, so a flag mapped to "listeners.tcp"
// overrides that nested key instead of adding a literal dotted top-level key.
// A mapping key that names no flag anywhere in the CLI — a typo, or a flag
// since renamed — makes Read fail, so the load fails with config.ErrSource
// instead of the override silently never applying.
//
// Pass the provider to config.WithOverrideProvider with a nil parser, or use
// [WithOverrides].
func New(ctx *kong.Context, mapping map[string]string) config.OriginProvider {
	v := provider{ctx: ctx, mapping: mapping}
	return v
}

// provider reads typed flags: through a name mapping (New), or as values
// copied when an option was built (WithOverridesFromStruct). It is a
// config.OriginProvider: a snapshot with provenance names the flag behind
// each value.
type provider struct {
	ctx     *kong.Context
	mapping map[string]string
	values  map[string]any
	flags   map[string]string // key → the flag that set it
	err     error
}

func (p provider) Read() (map[string]any, error) {
	values, _, err := p.read()
	if err != nil {
		return nil, err
	}
	entries, err := nested(values)
	return entries, err
}

// nested is values, keyed by dot-path, as the key tree a load reads.
func nested(values map[string]any) (map[string]any, error) {
	read := func(context.Context) (map[string]any, error) { return values, nil }
	p, err := config.NewMapProvider(read, ".")
	if err != nil {
		return nil, err
	}
	entries, err := p.Read()
	return entries, err
}

// ReadWithOrigins returns what Read does, and the flag behind each key.
func (p provider) ReadWithOrigins(context.Context) (map[string]any, map[string]config.Source, error) {
	values, flags, err := p.read()
	if err != nil {
		return nil, nil, err
	}
	data, err := nested(values)
	if err != nil {
		return nil, nil, err
	}
	origins := make(map[string]config.Source, len(flags))
	for key, flag := range flags {
		origins[key] = config.Source{Kind: config.SourceFlag, Name: "--" + flag}
	}
	return data, origins, nil
}

// read returns the typed values by key, and the flag that set each.
func (p provider) read() (values map[string]any, flags map[string]string, err error) {
	if p.err != nil {
		return nil, nil, p.err
	}
	if p.ctx == nil {
		return p.values, p.flags, nil
	}
	unknown := unknownFlags(p.ctx.Model.Node, p.mapping)
	if len(unknown) > 0 {
		err = fmt.Errorf("kongprovider: the CLI has no flag named %s", strings.Join(unknown, ", "))
		return nil, nil, err
	}
	values, flags = make(map[string]any), make(map[string]string)
	for _, el := range p.ctx.Path {
		if el.Flag == nil || el.Resolved {
			continue
		}
		key, ok := p.mapping[el.Flag.Name]
		if ok {
			values[key] = listElements(el.Flag, el.Flag.Target).Interface()
			flags[key] = el.Flag.Name
		}
	}
	return values, flags, nil
}

func (provider) ReadBytes() ([]byte, error) {
	err := errors.New("kongprovider: the provider returns a map; load it without a parser")
	return nil, err
}

// WithOverrides returns a config.Option that loads [New]'s provider as an
// override, above the environment.
//
// A flag name is one key for the whole CLI. When two subcommands give one
// flag name different meanings (`serve --port` and `admin --port`), build
// the mapping for the command that was selected:
//
//	mapping := map[string]string{"port": "server.port"}
//	if kctx.Command() == "admin" {
//	    mapping = map[string]string{"port": "admin.port"}
//	}
//	cfg, err := config.Load[AppConfig](ctx, kongprovider.WithOverrides(kctx, mapping))
func WithOverrides(ctx *kong.Context, mapping map[string]string) config.Option {
	option := config.WithOverrideProvider(New(ctx, mapping), nil)
	return option
}

// WithOverridesFromStruct loads, as overrides, every flag typed on the
// command line that writes a field of cfg — the config struct the CLI struct
// embeds (`embed:""`), holds, or is:
//
//	var cli CLI // embeds AppConfig
//	kctx := kong.Parse(&cli, kongprovider.HelpFromConfig(&cli.AppConfig, "APP"))
//	cfg, err := config.Load[AppConfig](ctx, kongprovider.WithOverridesFromStruct(kctx, &cli.AppConfig))
//
// That is [Load]'s wiring done by hand, after Parse: cli.AppConfig keeps
// Kong's defaults and typed flags, and Kong has already called its Validate
// methods on them. Prefer Load unless the program needs the load outside
// Parse.
//
// Each flag is mapped to the key of the field it writes, by the field's
// address (see config.MatchFields), so no tag has to name a flag and no flag name,
// prefix or alias has to agree with a key; flags outside cfg — the config
// file's path, say — are the CLI's own and are not forwarded. The typed
// values are copied when the option is built, so a reloader built from it
// keeps the command line it started with. A CLI none of whose flags writes
// into cfg fails the load with config.ErrSource.
// Invalid config field catalogs fail the load with config.ErrSchema, including
// when no CLI flag maps to the conflicting fields. Ambiguous field addresses
// fail with config.ErrKey. Both errors also match config.ErrSource during loading.
func WithOverridesFromStruct[T any](ctx *kong.Context, cfg *T) config.Option {
	fields, err := writtenFields(ctx.Model, cfg)
	if err != nil {
		option := config.WithOverrideProvider(provider{err: err}, nil)
		return option
	}
	option := typedOverrides(ctx.Path, fields)
	return option
}

// writtenFields returns the flags of the CLI model that write a field of
// cfg, with their fields; a CLI with none is an error.
func writtenFields[T any](model *kong.Application, cfg *T) (map[*kong.Flag]config.Field, error) {
	if cfg == nil {
		err := errors.New("kongprovider: nil config")
		return nil, err
	}
	fields, err := fieldsOfFlags(cfg, indexFlags(model))
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		err = errNoFlag(model.Name)
		return nil, err
	}
	return fields, nil
}

// typedOverrides loads, as overrides, the flags of fields typed on the
// command line path records.
func typedOverrides(path []*kong.Path, fields map[*kong.Flag]config.Field) config.Option {
	values, flags := typedValues(path, fields)
	option := config.WithOverrideProvider(provider{values: values, flags: flags}, nil)
	return option
}

// HelpFromConfig returns a Kong option that describes each flag that writes
// a field of cfg. A flag with no help of its own takes the field's `desc`
// tag, and its help gains the config key it sets and the environment
// variables that set the same key under envPrefixes, as
// config.WithEnvPrefixes takes them, in the order the load reads them: the
// key's variable under each prefix, most specific first, then those its
// `env` tag lists. A load with config.WithEnvPrefixes("APP_WORKER", "APP")
// passes HelpFromConfig(cfg, "APP_WORKER", "APP"). The key's default — its
// tag's, or what a config.Defaulter sets at that path, as inspect.Usage
// shows it — is added when Kong shows none, and replaces Kong's placeholder
// when a Defaulter sets another than the tag Kong shows; one that must be
// withheld is kept out of Kong's placeholder too.
//
// Kong does not read those flags' `env` tags: the config package reads the
// variables in its environment layer, where they have their precedence and
// a value that does not decode is reported without being quoted. Kong would
// parse them as flag defaults before the config loads, failing — and quoting
// the value — on a variable meant for something else, such as a Kubernetes
// service link (REDIS_PORT=tcp://10.0.0.1:6379).
//
// Declare no Kong `required` on the config struct: Kong checks it against
// the command line alone, so a required flag could not be satisfied by a
// file, the environment or a secret. The config struct's `validate` rules,
// which run after every source, are the ones that apply.
// An invalid config field catalog returns config.ErrSchema during parser
// construction, even when the conflicting fields have no CLI flags.
// Ambiguous field addresses return config.ErrKey. [Load], [LoadReloader]
// and [Commands] describe the flags themselves.
func HelpFromConfig[T any](cfg *T, envPrefixes ...string) kong.Option {
	envPrefixes = slices.Clone(envPrefixes)
	helpFromConfig := kong.PostBuild(func(k *kong.Kong) error {
		err := DescribeFlags(k, cfg, envPrefixes...)
		return err
	})
	return helpFromConfig
}

// DescribeFlags is [HelpFromConfig]'s work done at once on the parser k
// built: it describes every flag of k's CLI that writes a field of cfg. It
// is for wiring that walks Kong's model itself, in a kong.PostBuild hook,
// where Kong no longer applies the post-build options a hook's own options
// add, so HelpFromConfig applied there describes nothing. It fails as
// HelpFromConfig does, and on a nil parser or config.
func DescribeFlags[T any](k *kong.Kong, cfg *T, envPrefixes ...string) error {
	if k == nil {
		err := errors.New("kongprovider: nil Kong parser")
		return err
	}
	if cfg == nil {
		err := errors.New("kongprovider: nil config")
		return err
	}
	_, err := describeFlags(indexFlags(k.Model), cfg, envPrefixes)
	return err
}

// describeFlags describes every flag of index that writes a field of cfg,
// and returns those flags with their fields.
func describeFlags[T any](index *flagIndex, cfg *T, envPrefixes []string) (map[*kong.Flag]config.Field, error) {
	fields, err := fieldsOfFlags(cfg, index)
	if err != nil {
		return nil, err
	}
	defaults, err := defaultsOf[T](envPrefixes)
	if err != nil {
		return nil, err
	}
	for fl, f := range fields {
		describe(fl, f, defaults[f.Path], envPrefixes)
	}
	return fields, nil
}

// flagDefault is a key's default as diagnostics may show it: its text, or
// withheld.
type flagDefault struct {
	text     string
	withheld bool
}

// defaultsOf is the default of every key of T, by key, from its usage
// catalog: a tag's as written, or what a Defaulter sets at that path.
func defaultsOf[T any](envPrefixes []string) (map[string]flagDefault, error) {
	rows, err := inspect.Usage[T](envPrefixes...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]flagDefault, len(rows))
	for _, r := range rows {
		out[r.Key] = flagDefault{text: r.Default, withheld: r.Withheld}
	}
	return out, nil
}

// describe writes field f's description into flag fl's help, and its
// default where Kong would show another or none. Kong interpolates help and
// placeholders after post-build hooks run, so all it writes from the config
// struct is escaped (kongText); a help tag of the CLI's own is left to
// Kong's interpolation.
func describe(fl *kong.Flag, f config.Field, def flagDefault, envPrefixes []string) {
	if fl.Help == "" {
		fl.Help = kongText(f.Tag.Get("desc"))
	}
	fl.Tag.Envs, fl.Envs = nil, nil
	hints := []string{"config: " + f.Path}
	envs := f.EnvVars(envPrefixes...)
	if len(envs) > 0 {
		hints = append(hints, "env: "+strings.Join(envs, ", "))
	}
	switch {
	case def.withheld:
		if fl.HasDefault {
			fl.PlaceHolder = "VALUE" // Kong would print the default as the placeholder
		}
	case !fl.HasDefault:
		if def.text != "" {
			hints = append(hints, "default: "+def.text)
		}
	case fl.Default != def.text:
		// A Defaulter sets another default at this path than the tag Kong shows.
		placeholder := def.text
		kind := fl.Target.Kind()
		if kind == reflect.String {
			placeholder = strconv.Quote(def.text)
		}
		fl.PlaceHolder = kongText(placeholder)
	}
	described := fl.Help + " (" + kongText(strings.Join(hints, "; ")) + ")"
	fl.Help = strings.TrimSpace(described)
}

// kongText is s as Kong's interpolation writes it back: each $ doubled.
func kongText(s string) string {
	escaped := strings.ReplaceAll(s, "$", "$$")
	return escaped
}

// flagIndex is every flag of one CLI, indexed by the address it writes.
// Kong fixes a parser's flags and their targets when it builds, so one index
// serves every config of the CLI, at build and at each parse: matching a
// config costs its own fields, whatever the number of flags.
type flagIndex struct {
	cli     string
	flags   []*kong.Flag
	targets *config.TargetIndex
}

func indexFlags(model *kong.Application) *flagIndex {
	flags := allFlags(model.Node)
	targets := make([]reflect.Value, len(flags))
	for i, fl := range flags {
		targets[i] = fl.Target
	}
	index := &flagIndex{cli: model.Name, flags: flags, targets: config.IndexTargets(targets)}
	return index
}

// fieldsOfFlags returns the flags of index that write a field of cfg, with
// their fields, in one traversal of cfg.
func fieldsOfFlags[T any](cfg *T, index *flagIndex) (map[*kong.Flag]config.Field, error) {
	matches, err := config.MatchTargets(cfg, index.targets)
	if err != nil {
		return nil, err
	}
	fields := make(map[*kong.Flag]config.Field, len(matches))
	for _, match := range matches {
		fields[index.flags[match.Target]] = match.Field
	}
	return fields, nil
}

// typedValues copies the value of every flag of fields typed on the command
// line path records, keyed by its field's key, and names the flag.
func typedValues(path []*kong.Path, fields map[*kong.Flag]config.Field) (map[string]any, map[string]string) {
	values, flags := make(map[string]any), make(map[string]string)
	for _, el := range path {
		if el.Flag == nil || el.Resolved {
			continue
		}
		f, ok := fields[el.Flag]
		if ok {
			values[f.Path] = listElements(el.Flag, deepcopy.Value(el.Flag.Target)).Interface()
			flags[f.Path] = el.Flag.Name
		}
	}
	return values, flags
}

// listElements is v, the value of flag fl, with the string elements of a
// list Kong split from the command line kept as config.ListElements keeps
// those of a list split from a string — trimmed, the empty ones dropped — so
// --hosts "a, b" sets the list APP_HOSTS="a, b" does. A flag Kong does not
// split (sep:"none") and any other value are returned as they are; a list
// that changes is a new slice, never v's storage.
func listElements(fl *kong.Flag, v reflect.Value) reflect.Value {
	matched := fl.Tag.Sep == -1 || v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.String
	if matched {
		return v
	}
	parts := make([]string, v.Len())
	for i := range parts {
		parts[i] = v.Index(i).String()
	}
	kept := config.ListElements(parts)
	if slices.Equal(kept, parts) {
		return v
	}
	out := reflect.MakeSlice(v.Type(), len(kept), len(kept))
	for i, p := range kept {
		out.Index(i).SetString(p)
	}
	return out
}

// allFlags returns every flag of the CLI rooted at n, subcommands included.
func allFlags(n *kong.Node) []*kong.Flag {
	flags := appendFlags(nil, n)
	return flags
}

func appendFlags(flags []*kong.Flag, n *kong.Node) []*kong.Flag {
	flags = append(flags, n.Flags...)
	for _, child := range n.Children {
		flags = appendFlags(flags, child)
	}
	return flags
}

// unknownFlags returns the mapping's flag names that no flag of the CLI
// rooted at n has, sorted.
func unknownFlags(n *kong.Node, mapping map[string]string) []string {
	flags := allFlags(n)
	var unknown []string
	for name := range mapping {
		if !slices.ContainsFunc(flags, func(fl *kong.Flag) bool {
			ok := fl.Name == name
			return ok
		}) {
			unknown = append(unknown, "--"+name)
		}
	}
	slices.Sort(unknown)
	return unknown
}
