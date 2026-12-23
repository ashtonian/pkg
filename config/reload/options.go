package reload

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/ashtonian/pkg/config/internal/clock"
	"github.com/ashtonian/pkg/config/internal/schema"
	"github.com/ashtonian/pkg/gowalker"

	"github.com/ashtonian/pkg/config"
)

// Option configures a [Reloader].
type Option func(*options)

type options struct {
	reloadTags      bool
	reloadTagChecks bool
	appliers        []applierHook
	onSuccess       []successHook
	onError         []func(trigger string, err error)
	fileWatch       bool
	debounce        time.Duration
	watched         []string
	pollInterval    time.Duration
	signals         []os.Signal
	logger          *slog.Logger
	loggerSet       bool // WithLogger was given, nil included
	clock           clock.Clock
}

// successHook is a [WithOnSuccess] callback with its config type
// erased, so Option stays non-generic; target is the *T it was written
// for, checked when the Reloader is built.
type successHook struct {
	target reflect.Type
	run    func(ctx context.Context, ev any)
}

func buildOptions(opts []Option) *options {
	o := &options{clock: clock.System{}}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// checkHookTypes reports a callback or applier written for a type other than
// cfg, or for a pointer to a config type.
func (o *options) checkHookTypes(cfg reflect.Type) error {
	for i, h := range o.onSuccess {
		err := schema.RefusePointer(h.target.Elem())
		if err != nil {
			err = fmt.Errorf("%w: WithOnSuccess callback %d: %w", config.ErrOption, i, err)
			return err
		}
		if h.target != cfg {
			err = fmt.Errorf("%w: WithOnSuccess callback %d is for %s, the reloader loads %s", config.ErrOption, i, gowalker.TypeText(h.target), gowalker.TypeText(cfg))
			return err
		}
	}
	for _, a := range o.appliers {
		err := schema.RefusePointer(a.target.Elem())
		if err != nil {
			err = fmt.Errorf("%w: WithApplier %q: %w", config.ErrOption, a.name, err)
			return err
		}
		if a.target != cfg {
			err = fmt.Errorf("%w: WithApplier %q is for %s, the reloader loads %s", config.ErrOption, a.name, gowalker.TypeText(a.target), gowalker.TypeText(cfg))
			return err
		}
	}
	return nil
}

// DefaultFileWatchDebounce is the [WithFileWatch] debounce window applied
// when the option's argument is zero or negative. 500ms is large enough to
// coalesce editor rename+write sequences yet small enough that operators
// see fresh config within one human reaction time.
const DefaultFileWatchDebounce = 500 * time.Millisecond

// WithOnSuccess registers a callback invoked after every successful
// reload with the reload's context and a [Event]: the trigger, the
// config replaced and the one published, and the keys that changed. It runs
// after the swap, so it reacts to a config already live and cannot veto it.
// Every successful reload publishes and calls it, a poll that changed nothing
// included — its event's Changes is then empty. Callbacks run in registration
// order, panics are recovered, and they run while the reload holds the
// single-flight slot: hand long work off, and never call [Reloader.Stop] or
// [Reloader.Arm] from one. A callback written for a type other than the
// reloader's fails construction.
func WithOnSuccess[T any](fn func(ctx context.Context, ev Event[T])) Option {
	hook := successHook{
		target: reflect.TypeFor[*T](),
		run:    func(ctx context.Context, ev any) { fn(ctx, ev.(Event[T])) },
	}
	option := func(o *options) {
		o.onSuccess = append(o.onSuccess, hook)
	}
	return option
}

// WithOnError registers a callback invoked after every failed reload,
// whatever triggered it — including the watchers [Reloader.Run] serves,
// whose errors would otherwise reach only the log. It fires in addition to
// the error [Reloader.Reload] returns. trigger is one of the Trigger*
// constants. Callbacks follow the [WithOnSuccess] rules.
//
// Reloads that reach no verdict — [ErrInProgress], [ErrStopped],
// or a reload abandoned because its context ended — do not invoke it.
func WithOnError(fn func(trigger string, err error)) Option {
	option := func(o *options) {
		o.onError = append(o.onError, fn)
	}
	return option
}

// WithFileWatch reloads when a watched file changes: the loader's config
// files, and any given to [WithWatchedFiles]. debounce coalesces a burst of
// filesystem events (editors that rename and write, atomic-write tools) into
// one reload; zero or negative selects [DefaultFileWatchDebounce]. A
// continuous stream of events delays a reload by at most ten debounce
// windows. A reloader with nothing to watch fails construction.
//
// Detected: direct writes, write-temp-then-rename saves, symlink swaps of the
// file or of any directory on its path, and a directory removed and recreated
// — including Kubernetes ConfigMap and Secret volume updates, where the
// watched path is a symlink into `..data` and the leaf file is never written.
// Paths resolve as the kernel resolves them, ".." after a symlink included,
// so the watch follows the file the loader opens. Every four debounce
// windows, and no more often than once a second (every 2s at the default
// debounce), the watch also resolves its paths again with no event to prompt
// it. That catches what sends the watch no event: an ancestor directory
// renamed away and recreated, whose event goes to the old tree; and, on
// kqueue platforms (macOS, *BSD), a relink whose only trace is a temporary
// name renamed over the link (`ln -s new link.tmp && mv -Tf link.tmp link`),
// which fsnotify there does not report because the directory's set of names
// is unchanged.
//
// NOT detected:
//
//   - ConfigMap/Secret volumes mounted with subPath. kubelet cannot swap a
//     symlink through a bind mount, so these never update in the container at
//     all — neither a watch nor polling can see a change. Mount the volume
//     without subPath.
//   - Sources that are not files: environment variables and providers. Use
//     [WithPollInterval], or [Reloader.SourceChanged] from whatever learns of
//     the change.
//   - A symlink directly under the filesystem root, such as /var or /tmp on
//     macOS, being re-pointed. Those belong to the OS; watching / would hold a
//     descriptor per entry on kqueue and can block on automount points.
func WithFileWatch(debounce time.Duration) Option {
	option := func(o *options) {
		o.fileWatch = true
		o.debounce = debounce
	}
	return option
}

// WithWatchedFiles adds files the file watch covers, and that Run compares
// with the last load once the watch is armed, beyond the loader's config
// files: a file a secret populator or base provider reads, or, for [NewFunc],
// the files the caller's load reads. A directory stands for the files directly
// in it, those added later included: the mount path of a Kubernetes ConfigMap
// or Secret volume covers every key. The paths are copied when
// WithWatchedFiles is called.
func WithWatchedFiles(paths ...string) Option {
	owned := slices.Clone(paths)
	option := func(o *options) {
		o.watched = append(o.watched, owned...)
	}
	return option
}

// WithPollInterval reloads every interval: the fallback for sources without
// filesystem events (environment variables, providers) and for filesystems
// whose events are unreliable (NFS, some container runtimes). Every tick runs
// the whole pipeline, secrets included.
func WithPollInterval(interval time.Duration) Option {
	option := func(o *options) {
		o.pollInterval = interval
	}
	return option
}

// WithSignal reloads when the process receives one of signals,
// typically syscall.SIGHUP. The signals are copied when WithSignal is
// called.
func WithSignal(signals ...os.Signal) Option {
	owned := slices.Clone(signals)
	option := func(o *options) {
		o.signals = append(o.signals, owned...)
	}
	return option
}

// WithLogger sets the logger for reload events. Without it, a reloader logs
// through its loader's, the one [config.WithLogger] gave. A nil logger here,
// or no logger anywhere, means slog.Default() as it is when each line is
// written, so a reloader built before the process logger is configured logs
// through the configured one.
func WithLogger(logger *slog.Logger) Option {
	option := func(o *options) {
		o.logger = logger
		o.loggerSet = true
	}
	return option
}

// withClock makes a Reloader keep time by c. Tests use it to drive a file
// watch: fsnotify's reader blocks in a system call, which keeps a
// testing/synctest bubble from ever going idle, so that time cannot be
// virtual.
func withClock(c clock.Clock) Option {
	option := func(o *options) { o.clock = c }
	return option
}
