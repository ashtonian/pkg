package kongprovider

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/reload"
)

// Configured is a command whose config [Commands] wires: a type of the CLI
// struct — a command, a branching argument, or the CLI struct itself — that
// declares the config struct its flags write. Declare the method on a pointer
// receiver and bind a field of that receiver, so the binding points into the
// parsed CLI:
//
//	func (c *WorkerCmd) ConfigBinding() kongprovider.Binding {
//	    return kongprovider.Bind(&c.Config, []string{"APP_WORKER", "APP"})
//	}
type Configured interface {
	ConfigBinding() Binding
}

// Binding is a command's config as [Commands] wires it, made by [Bind] or
// [BindReloader].
type Binding struct {
	binder binder
}

// Bind declares cfg, a config struct inside the command, as the command's
// config, read from the environment under envPrefixes, most specific first,
// as config.WithEnvPrefixes takes them. [Commands] loads it as [Load] does:
// during Parse, before Kong validates, into *cfg, and binds cfg for Run.
func Bind[T any](cfg *T, envPrefixes []string, opts ...BindOption) Binding {
	b := newBinding(cfg, envPrefixes, loadConfig(cfg))
	for _, opt := range opts {
		opt(&b.bindOptions)
	}
	binding := Binding{binder: b}
	return binding
}

// BindReloader is [Bind] for a command that reloads. [Commands] loads it as
// [LoadReloader] does: it builds a reload.Reloader[T] with reloadOpts, writes
// a copy of the reloader's first snapshot into *cfg, and binds the reloader
// for Run.
func BindReloader[T any](cfg *T, envPrefixes []string, reloadOpts []reload.Option, opts ...BindOption) Binding {
	b := newBinding(cfg, envPrefixes, loadReloader[T](reloadOpts))
	for _, opt := range opts {
		opt(&b.bindOptions)
	}
	binding := Binding{binder: b}
	return binding
}

// BindOption configures a [Bind] or [BindReloader] binding.
type BindOption func(*bindOptions)

type bindOptions struct {
	opts     func(*kong.Context) ([]config.Option, error)
	instance *instance
}

// WithConfigOptions adds the command's own config options to its load,
// after those [Commands] is given: a file only this command reads, its
// validator or hooks. opts runs as Load's does, once per Parse that loads
// the command, after the command line is applied. An environment option
// among them is overridden by the binding's prefixes. A binding takes one
// options function: the last WithConfigOptions given wins.
func WithConfigOptions(opts func(*kong.Context) ([]config.Option, error)) BindOption {
	option := func(o *bindOptions) {
		o.opts = opts
	}
	return option
}

// WithInstance makes the command one of several deployments of a service
// that share an environment, told apart by an instance name. A load whose
// name returns an instance reads, above the binding's prefixes, the
// instance's own: the first prefix and the name upper-cased, a "-" written
// "_". With prefixes APP_WORKER and APP, `--instance blue` reads
// APP_WORKER_BLUE_* above APP_WORKER_* and APP_*. An empty name reads the
// binding's prefixes alone.
//
// instances returns the declared instance names. A name that is not one of
// them fails the load, naming them. Every load [Commands] makes claims the
// variables the other declared instances' prefixes would set, so a
// command's unknown-variable report leaves out APP_WORKER_GREEN_DB_HOST and
// still names a misspelled instance, APP_WORKER_BLEU_DB_HOST. instances is
// called for the loads of the CLI's other commands too, so it reads what
// every parse sets: a list in code, or a flag of the application.
//
// Both run once per Parse that needs them, after the command line is
// applied, and their errors fail Parse. A binding with an instance needs an
// environment prefix; the help names the binding's prefixes.
func WithInstance(name func(*kong.Context) (string, error), instances func(*kong.Context) ([]string, error)) BindOption {
	option := func(o *bindOptions) {
		o.instance = &instance{name: name, instances: instances}
	}
	return option
}

type instance struct {
	name      func(*kong.Context) (string, error)
	instances func(*kong.Context) ([]string, error)
}

// declared returns the prefix of every declared instance under base, by
// instance name, and the names in the order instances returned them.
func (in *instance) declared(kctx *kong.Context, base string) ([]string, map[string]string, error) {
	listed, err := in.instances(kctx)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	prefixes := make(map[string]string, len(listed))
	byPrefix := make(map[string]string, len(listed))
	for _, name := range listed {
		_, repeated := prefixes[name]
		if repeated {
			continue
		}
		prefix, prefixErr := instancePrefix(base, name)
		if prefixErr != nil {
			return nil, nil, prefixErr
		}
		other, taken := byPrefix[prefix]
		if taken {
			err = fmt.Errorf("kongprovider: instances %q and %q both read %s_*", other, name, prefix)
			return nil, nil, err
		}
		byPrefix[prefix] = name
		prefixes[name] = prefix
		names = append(names, name)
	}
	return names, prefixes, nil
}

// instancePrefix is the prefix an instance's variables are named under:
// base, then the name upper-cased with "-" written "_".
func instancePrefix(base, name string) (string, error) {
	segment := strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
	if !variableSegment(segment) {
		err := fmt.Errorf("kongprovider: instance name %q: want letters, digits, \"-\" and \"_\", not only \"-\" and \"_\"", name)
		return "", err
	}
	prefix := base + "_" + segment
	return prefix, nil
}

// variableSegment reports s, an upper-cased name, usable inside a variable
// name: upper-case letters, digits and "_", not "_" alone.
func variableSegment(s string) bool {
	trimmed := strings.Trim(s, "_")
	if trimmed == "" {
		return false
	}
	for _, r := range s {
		letter := r >= 'A' && r <= 'Z'
		digit := r >= '0' && r <= '9'
		if !letter && !digit && r != '_' {
			return false
		}
	}
	return true
}

// basePrefix is the first non-empty prefix of envPrefixes, without its
// trailing "_", as config.WithEnvPrefixes reads it; "" when there is none.
func basePrefix(envPrefixes []string) string {
	for _, p := range envPrefixes {
		trimmed := strings.TrimSuffix(p, "_")
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// environment is what one load of a binding reads from the environment:
// its prefixes, an instance's above them, and the claims on the other
// declared instances' variables.
type environment struct {
	prefixes []string
	claims   []config.Option
}

func (b *binding[T]) environment(kctx *kong.Context) (environment, error) {
	if b.instance == nil {
		env := environment{prefixes: b.envPrefixes}
		return env, nil
	}
	base := basePrefix(b.envPrefixes)
	names, prefixes, err := b.instance.declared(kctx, base)
	if err != nil {
		return environment{}, err
	}
	chosen, err := b.instance.name(kctx)
	if err != nil {
		return environment{}, err
	}
	env := environment{prefixes: b.envPrefixes}
	if chosen != "" {
		prefix, ok := prefixes[chosen]
		if !ok {
			err = fmt.Errorf("kongprovider: instance %q is not declared; the instances are %s", chosen, strings.Join(names, ", "))
			return environment{}, err
		}
		env.prefixes = append([]string{prefix}, b.envPrefixes...)
	}
	var others []string
	for _, name := range names {
		if name != chosen {
			others = append(others, prefixes[name])
		}
	}
	if len(others) > 0 {
		env.claims = append(env.claims, config.WithVariablesOf[T](others...))
	}
	return env, nil
}

func (b *binding[T]) claim(kctx *kong.Context) (config.Option, error) {
	var prefixes []string
	if b.instance != nil {
		base := basePrefix(b.envPrefixes)
		names, byName, err := b.instance.declared(kctx, base)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			prefixes = append(prefixes, byName[name])
		}
	}
	prefixes = append(prefixes, b.envPrefixes...)
	claim := config.WithVariablesOf[T](prefixes...)
	return claim, nil
}

func (b *binding[T]) printUsage(index *flagIndex, opts []inspect.PrintOption) error {
	flags, err := usageFlags(index, b.cfg)
	if err != nil {
		return err
	}
	var prefix string
	var fallbacks []string
	if len(b.envPrefixes) > 0 {
		prefix, fallbacks = b.envPrefixes[0], b.envPrefixes[1:]
	}
	printOpts := append([]inspect.PrintOption{inspect.WithFallbackEnvPrefixes(fallbacks...), flags}, opts...)
	err = inspect.PrintUsage[T](prefix, printOpts...)
	return err
}

// Commands returns a Kong option that wires the config of every command the
// CLI declares one for, by implementing [Configured]: the application
// itself, commands and branching arguments, at any depth. Each is wired as
// [Load] or [LoadReloader] wires one config, from its [Bind] or
// [BindReloader] binding: its flags are described in help under its
// prefixes, and when the parsed path holds one of its flags, it loads
// during Parse, before Kong validates, into the struct it binds, which Run
// methods then receive.
//
//	kctx := kong.Parse(&cli, kongprovider.Commands(ctx,
//	    func(*kong.Context) ([]config.Option, error) {
//	        return []config.Option{config.WithLogger(logger)}, nil
//	    }))
//	kctx.FatalIfErrorf(kctx.Run())
//
// with each command's own file in its binding, since a file every command
// loads fails each load on the keys only another command reads:
//
//	func (c *WorkerCmd) ConfigBinding() kongprovider.Binding {
//	    file := func(*kong.Context) ([]config.Option, error) {
//	        return []config.Option{config.WithFile(c.ConfigFile)}, nil
//	    }
//	    return kongprovider.Bind(&c.Config, []string{"APP_WORKER", "APP"},
//	        kongprovider.WithConfigOptions(file))
//	}
//
// A load takes the options opts returns, then those of the binding's
// [WithConfigOptions], then the environment under its prefixes, an
// instance's included (see [WithInstance]), and the typed flags above both.
// It claims every variable the CLI's other configs read under their
// prefixes and their declared instances', with config.WithVariablesOf, so
// its unknown-variable report (config.WithUnknownKeys) leaves out the
// variables a sibling command reads and still names a misspelling none of
// them reads. Keys are not claimed: config fails a load on a key no field
// of the command's config reads, so a file the commands share fails each
// command on its siblings' keys. Give each command its own file, or claim
// the siblings' keys in opts with config.WithKeysOf where the config
// release in the build provides it.
//
// Adding a command adds its type's ConfigBinding method and nothing else;
// [CommandConfigs] lists the same declarations for a config reference.
//
// opts runs once per command that loads, after the command line is applied;
// it may be nil. ctx bounds each load: a reloader's initial load. A CLI
// with no Configured type fails when Kong builds the parser, as does a
// binding no flag of its command writes into. Do not also pass Load,
// LoadReloader, HelpFromConfig or WithOverridesFromStruct for a config
// Commands wires.
func Commands(ctx context.Context, opts func(*kong.Context) ([]config.Option, error)) kong.Option {
	optionFunc := kong.OptionFunc(func(k *kong.Kong) error {
		// What Kong's build of this parser wired, kept for its parses.
		var wired wiring
		build := kong.PostBuild(func(k *kong.Kong) error {
			commands, err := CommandConfigs(k)
			if err != nil {
				return err
			}
			if len(commands) == 0 {
				err = fmt.Errorf("kongprovider: no type of the CLI %s implements Configured", k.Model.Name)
				return err
			}
			for _, c := range commands {
				fields, describeErr := c.binder.describe(c.flags)
				if describeErr != nil {
					err = fmt.Errorf("%s: %w", c.name(k), describeErr)
					return err
				}
				if len(fields) == 0 {
					err = fmt.Errorf("kongprovider: no flag of %s writes a field of the config its ConfigBinding binds; bind a field of a pointer receiver", c.name(k))
					return err
				}
				wired.add(c.binder, fields)
			}
			return nil
		})
		hook := kong.WithBeforeApply(func(kctx *kong.Context, at *kong.Path) error {
			if !lastElement(kctx, at) {
				return nil
			}
			for _, position := range wired.selected(kctx.Path) {
				err := wired.binders[position].loadInto(ctx, kctx, wired.fields[position], opts, wired.binders)
				if err != nil {
					return err
				}
			}
			return nil
		})
		for _, o := range []kong.Option{build, hook} {
			err := o.Apply(k)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return optionFunc
}

// wiring is the configs Commands wired for one parser, in the order it
// loads them.
type wiring struct {
	binders []binder
	// fields is, for each binder, the flags that write into its config.
	fields []map[*kong.Flag]config.Field
	// writes is the positions of the binders whose config a flag writes
	// into, so a parse finds its configs from the flags on its path alone.
	writes map[*kong.Flag][]int
}

func (w *wiring) add(b binder, fields map[*kong.Flag]config.Field) {
	if w.writes == nil {
		w.writes = map[*kong.Flag][]int{}
	}
	position := len(w.binders)
	w.binders = append(w.binders, b)
	w.fields = append(w.fields, fields)
	for fl := range fields {
		w.writes[fl] = append(w.writes[fl], position)
	}
}

// selected returns the positions of the configs a node on path — the
// application, a command, an argument — holds a flag of, ascending.
func (w *wiring) selected(path []*kong.Path) []int {
	var positions []int
	for _, el := range path {
		n := el.Node()
		if n == nil {
			continue
		}
		for _, fl := range n.Flags {
			for _, position := range w.writes[fl] {
				if !slices.Contains(positions, position) {
					positions = append(positions, position)
				}
			}
		}
	}
	slices.Sort(positions)
	return positions
}

// CommandConfig is the config one command of a CLI declares by implementing
// [Configured].
type CommandConfig struct {
	// Command is the command's path below the application, as its usage
	// line names it: "worker", "db migrate", "deploy <env>". It is empty for
	// the application itself.
	Command string
	// EnvPrefixes are the prefixes its binding reads, most specific first,
	// as the help names them.
	EnvPrefixes []string

	binder binder
	// flags is every flag of the CLI the command belongs to.
	flags *flagIndex
}

// PrintUsage prints the command's config reference as inspect.PrintUsage
// does for its config type under its prefixes, with the Flag column of
// [UsageFlags]. opts are inspect.PrintUsage's: the format, the writer, more
// columns.
func (c CommandConfig) PrintUsage(opts ...inspect.PrintOption) error {
	err := c.binder.printUsage(c.flags, opts)
	return err
}

// name is the command as an error names it.
func (c CommandConfig) name(k *kong.Kong) string {
	if c.Command == "" {
		name := "the application " + k.Model.Name
		return name
	}
	name := "command " + c.Command
	return name
}

// CommandConfigs returns the config of every type of the CLI k built that
// implements [Configured], in the order Kong's help lists the commands, the
// application first. It is what [Commands] wires, for a reference that
// renders each command's config:
//
//	commands, err := kongprovider.CommandConfigs(parser)
//	// ...
//	for _, c := range commands {
//	    fmt.Printf("## %s\n\n", c.Command)
//	    err = c.PrintUsage(inspect.WithFormat(inspect.FormatMarkdown))
//	    // ...
//	}
//
// A binding that cannot be wired — a nil config, an instance with no
// prefix — returns an error naming its command.
func CommandConfigs(k *kong.Kong) ([]CommandConfig, error) {
	if k == nil {
		err := errors.New("kongprovider: nil Kong parser")
		return nil, err
	}
	flags := indexFlags(k.Model)
	var commands []CommandConfig
	var walk func(n *kong.Node) error
	walk = func(n *kong.Node) error {
		configured, ok := configuredBy(n)
		if ok {
			binding := configured.ConfigBinding()
			c := CommandConfig{Command: commandPath(n), flags: flags, binder: binding.binder}
			if c.binder == nil {
				err := fmt.Errorf("kongprovider: %s returned an empty Binding; make it with Bind or BindReloader", c.name(k))
				return err
			}
			err := c.binder.check()
			if err != nil {
				err = fmt.Errorf("%s: %w", c.name(k), err)
				return err
			}
			c.EnvPrefixes = c.binder.prefixes()
			commands = append(commands, c)
		}
		for _, child := range n.Children {
			err := walk(child)
			if err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(k.Model.Node)
	if err != nil {
		return nil, err
	}
	return commands, nil
}

// configuredBy returns the Configured the value of node n implements
// through its address.
func configuredBy(n *kong.Node) (Configured, bool) {
	target := n.Target
	if !target.IsValid() {
		return nil, false
	}
	kind := target.Kind()
	if kind != reflect.Pointer {
		if !target.CanAddr() {
			return nil, false
		}
		target = target.Addr()
	}
	if !target.CanInterface() {
		return nil, false
	}
	configured, ok := target.Interface().(Configured)
	return configured, ok
}

// commandPath names node n below the application as its usage line does:
// commands by name, branching arguments as <name>.
func commandPath(n *kong.Node) string {
	var parts []string
	for at := n; at != nil && at.Type != kong.ApplicationNode; at = at.Parent {
		part := at.Name
		if at.Type == kong.ArgumentNode {
			part = "<" + at.Name + ">"
		}
		parts = append(parts, part)
	}
	slices.Reverse(parts)
	path := strings.Join(parts, " ")
	return path
}
