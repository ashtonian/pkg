package reload

import (
	"context"
	"fmt"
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
	onError         []func(ctx context.Context, trigger string, err error)
	fileWatch       bool
	debounce        time.Duration
	watched         []string
	pollInterval    time.Duration
	signals         []os.Signal
	reloadTimeout   time.Duration
	retryInitial    time.Duration
	retryMax        time.Duration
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
	o := &options{
		reloadTimeout: DefaultReloadTimeout,
		retryInitial:  DefaultRetryInitial,
		retryMax:      DefaultRetryMax,
		clock:         clock.System{},
	}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

// checkTimes reports a reload deadline, a poll interval or a retry wait that
// cannot be kept.
func (o *options) checkTimes() error {
	if o.reloadTimeout < 0 {
		err := fmt.Errorf("%w: WithReloadTimeout(%s) is negative; zero turns the deadline off", config.ErrOption, o.reloadTimeout)
		return err
	}
	if o.pollInterval < 0 {
		err := fmt.Errorf("%w: WithPollInterval(%s) is negative; zero turns polling off", config.ErrOption, o.pollInterval)
		return err
	}
	off := o.retryInitial == 0 && o.retryMax == 0
	if off {
		return nil
	}
	if o.retryInitial <= 0 || o.retryMax < o.retryInitial {
		err := fmt.Errorf("%w: WithRetry(%s, %s) needs a first wait above zero and a longest wait no shorter; WithRetry(0, 0) turns retries off", config.ErrOption, o.retryInitial, o.retryMax)
		return err
	}
	return nil
}

// checkCallbacks reports a callback that is nil: it would fail each time it is
// called, long after construction.
func (o *options) checkCallbacks() error {
	for i, hook := range o.onSuccess {
		if hook.run == nil {
			err := fmt.Errorf("%w: WithOnSuccess callback %d is nil", config.ErrOption, i)
			return err
		}
	}
	for i, fn := range o.onError {
		if fn == nil {
			err := fmt.Errorf("%w: WithOnError callback %d is nil", config.ErrOption, i)
			return err
		}
	}
	return nil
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
// [Reloader.Arm] from one. A nil callback, or one written for a type other
// than the reloader's, fails construction with [config.ErrOption].
func WithOnSuccess[T any](fn func(ctx context.Context, ev Event[T])) Option {
	hook := successHook{target: reflect.TypeFor[*T]()}
	if fn != nil {
		hook.run = func(ctx context.Context, ev any) { fn(ctx, ev.(Event[T])) }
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
// ctx is the reload's context, so what the callback logs with it carries the
// reload's ids. It has ended when the reload failed with [ErrTimeout]: work
// that must still run then takes context.WithoutCancel(ctx) and a deadline of
// its own.
//
// Reloads that reach no verdict — [ErrInProgress], [ErrStopped],
// or a reload abandoned because its context ended — do not invoke it.
func WithOnError(fn func(ctx context.Context, trigger string, err error)) Option {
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
//   - A config path that is not a regular file, a pipe say. It yields its
//     bytes once, to the load that reads it, so the watch has nothing to
//     compare and never opens it.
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
// the whole pipeline, secrets included. Zero turns polling off, as without
// this option; a negative interval fails construction with [config.ErrOption].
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

// DefaultReloadTimeout is the deadline of an automatic reload when
// [WithReloadTimeout] sets none. It is long enough for a secret store or a
// remote provider that answers slowly, and short enough that a source that
// hangs is reported within one scrape of most alerting.
const DefaultReloadTimeout = 30 * time.Second

// WithReloadTimeout gives every automatic reload, the ones [Reloader.Run]
// starts, a deadline of d from the moment it starts loading:
// [DefaultReloadTimeout] without this option, and none when d is zero. A
// negative d fails construction with [config.ErrOption]. A manual
// [Reloader.Reload] keeps its caller's context and gets no deadline.
//
// The deadline ends the reload's context. A reload it ends before a config
// is published has failed: the previous config stays live, the attempt
// counts, and [WithOnError], [Reloader.Stats] and the log report an error
// wrapping [ErrFailed] and [ErrTimeout]. The deadline covers the appliers and
// [WithOnSuccess] callbacks too, which run after the config is published; one
// that ends there leaves the config published, and an applier it kept from
// being called is reported under [ErrApply] and called on the next reload.
//
// It bounds what honours a context: an entries function, a
// [config.ContextProvider], the secret populator, a post-load hook, a
// [NewFunc] loader. One that ignores its context still holds the reload up.
// A plain [config.Provider], whose reads take none, is left behind instead:
// the reload fails at the deadline, the read goes on alone, and until it
// returns every reload fails at once with ErrTimeout without calling the
// provider again. [Reloader.Stop] does not wait for such a read.
func WithReloadTimeout(d time.Duration) Option {
	option := func(o *options) {
		o.reloadTimeout = d
	}
	return option
}

// DefaultRetryInitial and DefaultRetryMax are the first and the longest wait
// before an automatic reload that failed in passing is tried again, when
// [WithRetry] sets none.
const (
	DefaultRetryInitial = time.Second
	DefaultRetryMax     = time.Minute
)

// WithRetry sets how long the reloader waits before it tries again an
// automatic reload that failed for a reason that may pass: a source or the
// secret populator failed ([config.ErrSource], [config.ErrSecretProvider]),
// or the reload timed out ([ErrTimeout]). The first retry follows initial
// after the failure, and the wait doubles after each further failure, up to
// longest, until a reload succeeds. Without this option the waits are
// [DefaultRetryInitial] and [DefaultRetryMax]. WithRetry(0, 0) turns retries
// off; any other value that is not above zero, or a longest below initial,
// fails construction with [config.ErrOption].
//
// A retry reads every source again and reports the trigger [TriggerRetry]. A
// reload any other trigger starts takes the place of the retry that was
// waiting. A failure only an edit fixes is not retried: a value that does
// not decode or validate, a file or a provider's bytes that do not parse, a
// post-load hook's error. Neither is a manual [Reloader.Reload], whose error
// goes to its caller. A [NewFunc] loader's own error is judged by the
// sentinels it wraps.
func WithRetry(initial, longest time.Duration) Option {
	option := func(o *options) {
		o.retryInitial = initial
		o.retryMax = longest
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
