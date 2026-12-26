package kongprovider

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/internal/deepcopy"
	"github.com/ashtonian/pkg/config/reload"
)

// Load returns a Kong option that makes cfg, a config struct inside the CLI
// struct, the loaded config for the command that holds it. It describes
// cfg's flags in help as [HelpFromConfig] does. When the selected command
// path holds a flag that writes into cfg, Load runs config.Load for T
// during Parse, before Kong validates anything: the options opts returns,
// the environment under envPrefixes, and the flags typed on the command line
// above both. It writes the result into *cfg and binds cfg, so a Run method
// can take it as a *T parameter or read it from its receiver.
//
//	kctx := kong.Parse(&cli, kongprovider.Load(ctx, &cli.Serve.AppConfig, []string{"APP"},
//	    func(*kong.Context) ([]config.Option, error) {
//	        return []config.Option{config.WithFile(cli.Config)}, nil
//	    }))
//	kctx.FatalIfErrorf(kctx.Run())
//
// After Parse, every field of *cfg holds the loaded value — fields with no
// flag (`kong:"-"`) included — and the Validate methods Kong runs on the
// command, cfg and cfg's embedded sections see that value, never Kong's
// defaults and typed flags alone. config.Load runs cfg's own Validate, and
// its validate tags, as part of the load.
//
// opts runs once, after Kong has parsed the command line and before the load,
// so it can read the CLI's own flags and arguments, such as a config file's
// path. It may be nil. envPrefixes is the load's whole environment layer, as
// config.WithEnvPrefixes takes it, and the variables the help names: an
// environment option among opts is overridden, and with no prefixes the
// environment is not read. Do not also pass HelpFromConfig or
// [WithOverridesFromStruct] for cfg; Load does both.
//
// ctx bounds the load. A failed load fails Parse with the load's error,
// which keeps the config package's categories (config.ErrValidation, …) and
// exits 1 under kong.Parse, never Kong's usage-error status; Kong prints its
// usage with it only when the parser was built with kong.UsageOnError. A
// command whose path holds none of cfg's flags loads nothing, so a sibling
// command — one that prints a starter file, say — runs without a valid
// config. A CLI none of whose flags writes into cfg fails when Kong builds
// the parser.
func Load[T any](ctx context.Context, cfg *T, envPrefixes []string, opts func(*kong.Context) ([]config.Option, error)) kong.Option {
	b := newBinding(cfg, envPrefixes, loadConfig(cfg))
	b.opts = opts
	option := wire(ctx, b)
	return option
}

// LoadReloader is [Load] for a service that reloads. From the same sources,
// it builds a reload.Reloader[T] with reloadOpts, writes a copy of the
// reloader's first snapshot into *cfg, and binds the *reload.Reloader[T]
// for Run methods. It binds no *T: code reads r.Config() wherever it needs
// the live value. *cfg is the startup config — what keys that wait for a
// restart hold for the life of the process — and never changes after Parse.
//
// The options opts returns must include config.WithLogger: the reloader's
// events go to that logger, as a reload that fails in the background has no
// caller to return its error to. Parse fails with config.ErrOption without
// one. opts runs after the command line is parsed, so a flag can set its level.
//
// LoadReloader does not arm, run or stop the reloader; that stays with the
// command:
//
//	func (c *ServeCmd) Run(r *reload.Reloader[AppConfig]) error {
//	    if err := r.Arm(ctx); err != nil {
//	        return err
//	    }
//	    go r.Run(ctx)
//	    // ... serve, reading r.Config() for live keys ...
//	    stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
//	    defer cancel()
//	    return r.Stop(stopCtx)
//	}
//
// ctx bounds the initial load only, and the ApplyInitial appliers among
// reloadOpts run during Parse; reloads use the context passed to Run or
// Reload. The typed flags are copied when the reloader is built, so every
// reload keeps the startup command line: a flag pins its key for the life of
// the process.
func LoadReloader[T any](ctx context.Context, cfg *T, envPrefixes []string, opts func(*kong.Context) ([]config.Option, error), reloadOpts ...reload.Option) kong.Option {
	b := newBinding(cfg, envPrefixes, loadReloader[T](reloadOpts))
	b.opts = opts
	option := wire(ctx, b)
	return option
}

// loadFunc loads T from the options a binding assembled, binds what Run
// methods take, and returns the config to write into the CLI's struct.
type loadFunc[T any] func(ctx context.Context, kctx *kong.Context, loadOpts []config.Option) (*T, error)

// loadConfig loads T and binds cfg, the CLI's copy, for Run.
func loadConfig[T any](cfg *T) loadFunc[T] {
	load := func(ctx context.Context, kctx *kong.Context, loadOpts []config.Option) (*T, error) {
		loaded, err := config.Load[T](ctx, loadOpts...)
		if err != nil {
			return nil, err
		}
		kctx.Bind(cfg)
		return loaded, nil
	}
	return load
}

// loadReloader builds a reload.Reloader[T], binds it for Run, and returns a
// copy of its first snapshot.
func loadReloader[T any](reloadOpts []reload.Option) loadFunc[T] {
	reloadOpts = slices.Clone(reloadOpts)
	load := func(ctx context.Context, kctx *kong.Context, loadOpts []config.Option) (*T, error) {
		loader := config.NewLoader[T](loadOpts...)
		r, err := newReloader(ctx, loader, reloadOpts)
		if err != nil {
			return nil, err
		}
		kctx.Bind(r)
		// Published configs are shared and immutable; *cfg is the caller's.
		startup := deepcopy.Value(reflect.ValueOf(r.Config()).Elem()).Interface().(T)
		p := &startup
		return p, nil
	}
	return load
}

var errNoLogger = fmt.Errorf("%w: a reloading command has no logger for its reload events; add config.WithLogger to its options, with slog.New(slog.DiscardHandler) to log nothing", config.ErrOption)

// newReloader builds the reloader over loader, its events going to loader's
// logger.
//
// reload.New takes that logger as a parameter from config v0.19.0 on, and
// reads it from the loader in v0.18.0. This module is built against both, the
// release it requires and the working tree, until it requires v0.19.0; then
// this calls reload.New alone.
func newReloader[T any](ctx context.Context, loader *config.Loader[T], opts []reload.Option) (*reload.Reloader[T], error) {
	logger := loader.Logger()
	if logger == nil {
		return nil, errNoLogger
	}
	switch construct := any(reload.New[T]).(type) {
	case func(context.Context, *config.Loader[T], *slog.Logger, ...reload.Option) (*reload.Reloader[T], error):
		r, err := construct(ctx, loader, logger, opts...)
		return r, err
	case func(context.Context, *config.Loader[T], ...reload.Option) (*reload.Reloader[T], error):
		r, err := construct(ctx, loader, opts...)
		return r, err
	default:
		err := fmt.Errorf("kongprovider does not support this version of config: reload.New is a %T", construct)
		return nil, err
	}
}

// wire is Load and LoadReloader for the binding they build: its help, the
// check that the CLI writes into its config, and the hook that loads it
// during Parse.
func wire[T any](ctx context.Context, b *binding[T]) kong.Option {
	optionFunc := kong.OptionFunc(func(k *kong.Kong) error {
		err := b.check()
		if err != nil {
			return err
		}
		// The flags that write into the config, found when Kong builds this
		// parser and kept for its parses.
		var fields map[*kong.Flag]config.Field
		build := kong.PostBuild(func(k *kong.Kong) error {
			described, err := b.describe(indexFlags(k.Model))
			if err != nil {
				return err
			}
			if len(described) == 0 {
				err = errNoFlag(k.Model.Name)
				return err
			}
			fields = described
			return nil
		})
		hook := kong.WithBeforeApply(func(kctx *kong.Context, at *kong.Path) error {
			if !lastElement(kctx, at) || !selected(kctx.Path, fields) {
				return nil
			}
			err := b.loadInto(ctx, kctx, fields, nil, nil)
			return err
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

// lastElement reports the call of a BeforeApply hook for the last element of
// the parsed path. Kong calls an option's hook once for every element, and
// the last element's call comes after every BeforeApply method the CLI's own
// types declare, so those still see Kong's semantics: values not yet
// applied.
func lastElement(kctx *kong.Context, at *kong.Path) bool {
	last := at == kctx.Path[len(kctx.Path)-1]
	return last
}

// binding is one config struct's wiring: the help of the flags that write
// into it, its environment, and its load during Parse. Load and
// LoadReloader wire one; Commands wires every one a CLI declares.
type binding[T any] struct {
	bindOptions
	cfg         *T
	envPrefixes []string
	load        loadFunc[T]
}

func newBinding[T any](cfg *T, envPrefixes []string, load loadFunc[T]) *binding[T] {
	b := &binding[T]{cfg: cfg, envPrefixes: slices.Clone(envPrefixes), load: load}
	return b
}

// binder is a binding with its config type erased, so that bindings of
// different config types are wired as one set.
type binder interface {
	// check reports a binding that cannot be wired, before Kong builds.
	check() error
	// describe describes, in the CLI's help, the flags of index that write
	// into the config, and returns them with their fields.
	describe(index *flagIndex) (map[*kong.Flag]config.Field, error)
	// loadInto loads the config for a parse that selected it: fields are the
	// flags describe returned. shared supplies the options every binding of
	// the set takes, and set is the set, whose other members' variables the
	// load claims.
	loadInto(ctx context.Context, kctx *kong.Context, fields map[*kong.Flag]config.Field, shared func(*kong.Context) ([]config.Option, error), set []binder) error
	// claim claims, for another binding's load, every variable this
	// binding's config reads under its prefixes and every declared
	// instance's.
	claim(kctx *kong.Context) (config.Option, error)
	// prefixes are the environment prefixes the help names.
	prefixes() []string
	// printUsage prints the config's reference, as inspect.PrintUsage does,
	// with each key's flag among those of index.
	printUsage(index *flagIndex, opts []inspect.PrintOption) error
}

func (b *binding[T]) check() error {
	if b.cfg == nil {
		err := errors.New("kongprovider: nil config")
		return err
	}
	base := basePrefix(b.envPrefixes)
	if b.instance != nil && base == "" {
		err := errors.New("kongprovider: an instance needs an environment prefix to name its variables under")
		return err
	}
	return nil
}

func (b *binding[T]) describe(index *flagIndex) (map[*kong.Flag]config.Field, error) {
	fields, err := describeFlags(index, b.cfg, b.envPrefixes)
	return fields, err
}

func (b *binding[T]) prefixes() []string {
	prefixes := slices.Clone(b.envPrefixes)
	return prefixes
}

// loadInto loads T for the parse kctx records, whose command path holds one
// of the config's flags, and leaves Kong to apply the loaded values.
//
// Kong's Parse runs Reset, Resolve, the BeforeApply hooks, Apply, Validate,
// then AfterApply, and offers no hook between Apply and Validate; loading
// any later would let Kong validate its own defaults and typed flags. So the
// load runs here, and the parsed values of the config's flags are replaced
// with the loaded ones: Kong's Apply then writes the loaded config, and its
// validators see it.
func (b *binding[T]) loadInto(ctx context.Context, kctx *kong.Context, fields map[*kong.Flag]config.Field, shared func(*kong.Context) ([]config.Option, error), set []binder) error {
	// Applying what Kong parsed now, which its Apply repeats, gives the
	// options functions the CLI's own values and WithOverridesFromStruct the
	// typed flags'.
	_, applyErr := kctx.Apply()
	if applyErr != nil {
		return applyErr
	}
	var loadOpts []config.Option
	for _, optsOf := range []func(*kong.Context) ([]config.Option, error){shared, b.opts} {
		if optsOf == nil {
			continue
		}
		more, optsErr := optsOf(kctx)
		if optsErr != nil {
			return optsErr
		}
		loadOpts = append(loadOpts, more...)
	}
	env, err := b.environment(kctx)
	if err != nil {
		return err
	}
	loadOpts = append(loadOpts, env.claims...)
	for _, other := range set {
		if other == binder(b) {
			continue
		}
		claim, claimErr := other.claim(kctx)
		if claimErr != nil {
			return claimErr
		}
		loadOpts = append(loadOpts, claim)
	}
	loadOpts = append(loadOpts,
		config.WithEnvPrefixes(env.prefixes...),
		typedOverrides(kctx.Path, fields),
	)
	loaded, err := b.load(ctx, kctx, loadOpts)
	if err != nil {
		return err
	}
	a := assigner{targets: flagTargets(fields), seen: map[uintptr]bool{}}
	a.assign(reflect.ValueOf(b.cfg).Elem(), reflect.ValueOf(loaded).Elem())
	for _, el := range kctx.Path {
		if el.Flag == nil {
			continue
		}
		_, ok := fields[el.Flag]
		if !ok {
			continue
		}
		parsed := kctx.Value(el)
		if !parsed.CanSet() {
			err = fmt.Errorf("kongprovider: Kong's parsed value of --%s cannot be replaced with the loaded one; this Kong version is not supported", el.Flag.Name)
			return err
		}
		parsed.Set(el.Flag.Target)
	}
	return nil
}

// selected reports whether a node on path — the application, a command, an
// argument — holds a flag that writes into the config.
func selected(path []*kong.Path, fields map[*kong.Flag]config.Field) bool {
	for _, el := range path {
		n := el.Node()
		if n == nil {
			continue
		}
		for _, fl := range n.Flags {
			_, ok := fields[fl]
			if ok {
				return true
			}
		}
	}
	return false
}

// flagTargets returns the address of every field a flag of the config
// writes.
func flagTargets(fields map[*kong.Flag]config.Field) []uintptr {
	targets := make([]uintptr, 0, len(fields))
	for fl := range fields {
		targets = append(targets, fl.Target.UnsafeAddr())
	}
	return targets
}

// assigner writes a loaded config into the CLI's. Kong allocates the struct
// an embedded pointer section points at, and each flag writes through the
// address it was built with, so a pointer leading to a flag's field is kept
// and the loaded section written into what it points at; replacing it would
// detach those flags from the config. A section the load left nil is set
// nil, so the config equals the loaded one.
type assigner struct {
	targets []uintptr
	seen    map[uintptr]bool // pointed-at sections already written
}

func (a *assigner) assign(dst, src reflect.Value) {
	switch {
	case dst.Kind() == reflect.Pointer && !src.IsNil() && a.leads(dst, map[uintptr]bool{}):
		pointer := dst.Pointer()
		if a.seen[pointer] {
			return
		}
		a.seen[dst.Pointer()] = true
		a.assign(dst.Elem(), src.Elem())
	case dst.Kind() == reflect.Struct && (!dst.CanSet() || a.leads(dst, map[uintptr]bool{})):
		// Field by field: an unexported embedded struct cannot be set whole,
		// though its exported fields can.
		for i := range dst.NumField() {
			a.assign(dst.Field(i), src.Field(i))
		}
	case dst.CanSet():
		dst.Set(src)
	}
}

// leads reports whether v, an addressable struct or a pointer to one, holds
// a flag's field or reaches one through the struct pointers it holds.
func (a *assigner) leads(v reflect.Value, visiting map[uintptr]bool) bool {
	kind := v.Kind()
	switch kind {
	case reflect.Pointer:
		matched := v.IsNil() || v.Type().Elem().Kind() != reflect.Struct || visiting[v.Pointer()]
		if matched {
			return false
		}
		visiting[v.Pointer()] = true
		leads := a.leads(v.Elem(), visiting)
		return leads
	case reflect.Struct:
		addr, size := v.UnsafeAddr(), v.Type().Size()
		if slices.ContainsFunc(a.targets, func(t uintptr) bool {
			ok := t >= addr && t < addr+size
			return ok
		}) {
			return true
		}
		// A nested struct lies within v's bytes; only pointers lead outside.
		for i := range v.NumField() {
			f := v.Field(i)
			fKind := f.Kind()
			if fKind == reflect.Pointer && a.leads(f, visiting) {
				return true
			}
		}
	}
	return false
}

func errNoFlag(cli string) error {
	err := fmt.Errorf("kongprovider: no flag of the CLI %s writes a field of the supplied config; pass a pointer into the parsed CLI struct", cli)
	return err
}
