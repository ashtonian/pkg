package reload

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/ashtonian/pkg/config"
)

// Reloader holds a config and replaces it when its sources change. See
// [config.Reloader] for each method.
type Reloader[T any] = config.Reloader[T]

// Option configures a [Reloader].
type Option = config.ReloadOption

// Snapshot is a reloader's published config with its generation, stats and
// appliers' accounts, all from one moment.
type Snapshot[T any] = config.Snapshot[T]

// Stats is a reloader's history: its generation, and when and how its last
// reloads succeeded and failed.
type Stats = config.ReloadStats

// Result is what a reload published: the snapshot, the keys that changed, what
// each applier did, and the edits a higher-precedence source kept from taking
// effect.
type Result[T any] = config.ReloadResult[T]

// Event is what a [WithOnSuccess] callback receives.
type Event[T any] = config.ReloadEvent[T]

// Applier pushes a published config into the running process, for the keys
// under its prefixes.
type Applier[T any] = config.Applier[T]

// ApplyEvent is what an [Applier]'s Apply receives.
type ApplyEvent[T any] = config.ApplyEvent[T]

// ApplyResult is what an [Applier]'s Apply returns: the keys it was given that
// wait for a restart.
type ApplyResult = config.ApplyResult

// ApplierStatus is one applier's account in a [Snapshot].
type ApplierStatus = config.ApplierStatus

// ApplyOutcome is what one applier did for one published config.
type ApplyOutcome = config.ApplyOutcome

// ApplyError reports the appliers that did not apply a config, and those that
// did. It wraps [ErrApply] and every failure's cause.
type ApplyError = config.ApplyError

// ApplierFailure is one applier's failure in an [ApplyError].
type ApplierFailure = config.ApplierFailure

// AbandonedApplyError reports a first load whose context ended after appliers
// had applied it and before it was published. Roll back those it names.
type AbandonedApplyError = config.AbandonedApplyError

// The errors a reload adds to config's own.
var (
	// ErrFailed wraps every reload that ran the pipeline and failed, together
	// with the failure's own category. The previous config stays live.
	ErrFailed = config.ErrReload
	// ErrApply reports a config some applier did not apply. After a reload that
	// config is live, and the applier is called again on the next one; on a
	// first load nothing is published and the reloader is not built.
	ErrApply = config.ErrApply
	// ErrInProgress reports a manual Reload that found another in flight.
	ErrInProgress = config.ErrReloadInProgress
	// ErrStopped reports a call after Stop.
	ErrStopped = config.ErrReloaderStopped
	// ErrRunning reports a Run called while another serves the triggers.
	ErrRunning = config.ErrReloaderRunning
)

// What started a reload: a closed vocabulary, safe as a metric label.
// TriggerInitial is an applier's first call only, never a reload.
const (
	TriggerInitial       = config.TriggerInitial
	TriggerManual        = config.TriggerManual
	TriggerFileChange    = config.TriggerFileChange
	TriggerPoll          = config.TriggerPoll
	TriggerSignal        = config.TriggerSignal
	TriggerSourceChanged = config.TriggerSourceChanged
)

// DefaultFileWatchDebounce is the window [WithFileWatch] uses when given none.
const DefaultFileWatchDebounce = config.DefaultFileWatchDebounce

// New loads the initial config with loader and returns a Reloader that reloads
// it. It watches the loader's files and logs to the loader's logger, unless
// [WithLogger] sets another. Each reload uses the ctx passed to Reload, or Run's
// for automatic triggers.
//
// A first load that fails, a nil loader, or an option that cannot be honoured
// fails construction. A ctx that ends before generation 1 is published does too,
// with an error wrapping ctx.Err() and its cause.
func New[T any](ctx context.Context, loader *config.Loader[T], opts ...Option) (*Reloader[T], error) {
	reloader, err := config.NewLoaderReloader(ctx, loader, opts...)
	return reloader, err
}

// NewFunc returns a Reloader whose loader is the caller's: load builds a
// complete, validated config, and its error keeps the previous one live. A
// panic in load does too: it is a [config.ErrSource], and its stack is logged.
// The file watch covers the files given to [WithWatchedFiles].
func NewFunc[T any](ctx context.Context, load func(ctx context.Context) (*T, error), opts ...Option) (*Reloader[T], error) {
	reloader, err := config.NewReloaderFunc(ctx, load, opts...)
	return reloader, err
}

// WithFileWatch reloads when a file of the loader's, or one given to
// [WithWatchedFiles], changes. debounce coalesces a burst of events into one
// reload; zero or negative selects [DefaultFileWatchDebounce]. A reloader with
// nothing to watch fails construction.
func WithFileWatch(debounce time.Duration) Option {
	option := config.WithFileWatch(debounce)
	return option
}

// WithWatchedFiles adds files to the watch beyond the loader's: one a secret
// populator or provider reads or, for [NewFunc], those the caller's loader
// reads. A directory stands for the files directly in it, those added later
// included: the mount path of a Kubernetes ConfigMap or Secret volume covers
// every key.
func WithWatchedFiles(paths ...string) Option {
	option := config.WithWatchedFiles(paths...)
	return option
}

// WithPollInterval reloads every interval, for a source that sends no file
// event. Every tick runs the whole pipeline, secrets included.
func WithPollInterval(interval time.Duration) Option {
	option := config.WithPollInterval(interval)
	return option
}

// WithSignal reloads when the process receives one of signals.
func WithSignal(signals ...os.Signal) Option {
	option := config.WithSignalReload(signals...)
	return option
}

// WithLogger sets where reload events are logged, in place of the loader's
// logger.
func WithLogger(logger *slog.Logger) Option {
	option := config.WithReloadLogger(logger)
	return option
}

// WithOnSuccess registers a callback run after every reload that published a
// config. It cannot veto the reload, and must not call Stop or Arm.
func WithOnSuccess[T any](fn func(ctx context.Context, ev Event[T])) Option {
	option := config.WithOnReloadSuccess(fn)
	return option
}

// WithOnError registers a callback run after every reload that failed, with the
// trigger that started it. A reload that reached no verdict does not call it:
// [ErrInProgress], [ErrStopped], or one whose context ended.
func WithOnError(fn func(trigger string, err error)) Option {
	option := config.WithOnReloadError(fn)
	return option
}

// WithApplier registers a. Each published config is offered to it with the
// changes under its prefixes.
func WithApplier[T any](a Applier[T]) Option {
	option := config.WithApplier(a)
	return option
}

// WithTags routes changes by the reload struct tags: a key classed restart is
// withheld from appliers and reported as waiting for a restart, and any other
// class is live.
func WithTags() Option {
	option := config.WithReloadTags()
	return option
}

// WithTagChecks is [WithTags], and fails construction with [config.ErrSchema]
// when a live key has no applier or an applier owns no live key.
func WithTagChecks() Option {
	option := config.WithReloadTagChecks()
	return option
}
