package config

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/ashtonian/pkg/config/internal/cfgerr"
	"github.com/ashtonian/pkg/config/internal/clock"
	"github.com/ashtonian/pkg/config/internal/diff"
	"github.com/ashtonian/pkg/config/internal/filewatch"
	"github.com/ashtonian/pkg/config/internal/schema"
)

// Reloader holds the current configuration and replaces it when a source
// changes, only ever with one that passed the whole load pipeline. Config
// returns the current one with a single atomic load.
//
// A reload is triggered by [Reloader.Reload], or by what [Reloader.Run]
// serves: the file watch, a poll tick, a signal, or [Reloader.SourceChanged].
// On failure the previous config stays live and the error is reported through
// [WithOnReloadError] and [Reloader.Stats]. A reload Run starts logs its
// outcome; Reload logs neither outcome and returns them to its caller.
//
// Reloads are serialized. A manual Reload that finds another reload in flight
// returns [ErrReloadInProgress]; an automatic trigger instead waits for it and
// then reloads, so a change that lands while another reload is reading the
// sources is never lost.
//
// The configs a Reloader publishes are shared by every reader and must be
// treated as immutable, nested maps and slices included: atomic publication
// makes the swap safe, not mutation.
type Reloader[T any] struct {
	// state is the published config with its generation and stats, written
	// whole while holding slot and read lock-free, so a reader never sees a
	// config with another moment's stats.
	state atomic.Pointer[Snapshot[T]]
	root  *schema.Node
	// app accounts for the appliers; nil without any. Guarded by slot.
	app *application
	// load runs the loader once.
	load   func(ctx context.Context) (attempt[T], error)
	logger *slog.Logger // nil: slog.Default() at each line
	clock  clock.Clock

	onSuccess    []successHook
	onError      []func(trigger string, err error)
	fileWatch    bool
	debounce     time.Duration
	pollInterval time.Duration
	signals      []os.Signal
	// paths are the files the watch covers; extra are those of them the
	// loader does not report on, whose digests the reloader takes itself.
	paths []string
	extra []string

	// slot is the single-flight token: holding it is the right to run the
	// load pipeline, publish, and fire callbacks. Stop takes it and never
	// gives it back.
	slot chan struct{}
	// last is the published load; nil when the loader is the caller's.
	// Guarded by slot.
	last *Loaded[T]
	// extraLoaded is what each file of extra held just before the published
	// load. Guarded by slot.
	extraLoaded map[string][sha256.Size]byte

	// armSem guards armed. It is taken before the slot, never while holding
	// it, and waited for under a context, so an Arm queued behind another
	// gives up when its own context ends.
	armSem chan struct{}
	armed  *triggers // set up by Arm for the next Run to serve
	// running reports a Run serving its triggers. Set under armSem, so two
	// Runs cannot both start; cleared when that Run returns.
	running atomic.Bool

	stopOnce sync.Once
	stopCh   chan struct{}
	quiesced chan struct{} // closed once Stop holds the slot
	disarmed chan struct{} // closed once Stop has released triggers no Run took
	// changed holds at most one pending SourceChanged request; further
	// requests coalesce into it.
	changed chan struct{}
}

// Reload trigger names. These form a closed vocabulary so consumers can use
// them directly as a bounded metric label.
const (
	TriggerManual        = "manual"         // an explicit Reload call
	TriggerFileChange    = "file_change"    // WithFileWatch saw a watched file or its symlink target change
	TriggerPoll          = "poll"           // WithPollInterval ticked
	TriggerSignal        = "signal"         // WithSignalReload received one of its signals
	TriggerSourceChanged = "source_changed" // the caller reported a change via SourceChanged
)

// NewReloader loads the initial config with [Load]'s pipeline and loadOpts,
// and returns a Reloader that re-runs that pipeline, with the same options,
// on every reload. Each reload uses the ctx passed to Reload, or Run's for
// automatic triggers. The [WithLogger] logger in loadOpts also receives
// reload events unless [WithReloadLogger] sets another. The file watch covers
// the config files loadOpts name, and any [WithWatchedFiles] adds.
//
// A ctx that ends before generation 1 is published fails construction with
// an error wrapping ctx.Err() and its cause; an [AbandonedApplyError] names
// the ApplyInitial appliers that had already applied it.
func NewReloader[T any](ctx context.Context, loadOpts []Option, opts ...ReloadOption) (*Reloader[T], error) {
	loader := NewLoader[T](loadOpts...)
	r, err := NewLoaderReloader(ctx, loader, opts...)
	return r, err
}

var errNilLoader = fmt.Errorf("%w: the Loader is nil", ErrOption)

// NewLoaderReloader is [NewReloader] for a [Loader] the caller has built. It is
// what the reload package's New calls; use that.
func NewLoaderReloader[T any](ctx context.Context, loader *Loader[T], opts ...ReloadOption) (*Reloader[T], error) {
	if loader == nil {
		return nil, errNilLoader
	}
	ro := buildReloadOptions(opts)
	if ro.provenance {
		loader = loader.withProvenance()
	}
	r, err := newReloader[T](ro, loader.Logger(), loader.Files())
	if err != nil {
		return nil, err
	}
	r.load = func(ctx context.Context) (attempt[T], error) {
		var l *Loaded[T]
		var loadErr error
		if r.last == nil {
			l, loadErr = loader.Load(ctx)
		} else {
			l, loadErr = r.last.Reload(ctx)
		}
		if loadErr != nil {
			return attempt[T]{}, loadErr
		}
		a := attempt[T]{cfg: l.Snapshot.Config, loaded: l}
		return a, nil
	}
	err = r.loadInitial(ctx)
	if err != nil {
		return nil, err
	}
	return r, nil
}

// errProvenanceFunc refuses WithProvenance on a reloader whose loader is the
// caller's: only the package's own pipeline records origins.
var errProvenanceFunc = fmt.Errorf("%w: WithProvenance needs NewReloader's pipeline; NewReloaderFunc's loader is the caller's", ErrOption)

// NewReloaderFunc returns a Reloader whose loader is the caller's: load
// builds a complete, validated config, and its error keeps the previous one
// live. A panic in load does too: it is an [ErrSource], and its stack is
// logged. Use it to give an existing loading path the reload lifecycle. The
// file watch covers the files given to [WithWatchedFiles]; each reload
// compares them with what they held just before the previous load. A ctx
// that ends first fails construction as it does [NewReloader]'s.
func NewReloaderFunc[T any](ctx context.Context, load func(ctx context.Context) (*T, error), opts ...ReloadOption) (*Reloader[T], error) {
	ro := buildReloadOptions(opts)
	if ro.provenance {
		return nil, errProvenanceFunc
	}
	r, err := newReloader[T](ro, nil, nil)
	if err != nil {
		return nil, err
	}
	r.load = func(ctx context.Context) (attempt[T], error) {
		var cfg *T
		var err error
		panicked := cfgerr.Recover(ctx, r.log(), "the reloader's load function", func() error {
			cfg, err = load(ctx)
			return nil
		})
		switch {
		case panicked != nil:
			err = fmt.Errorf("%w: the loader %w", ErrSource, panicked)
		case err == nil && cfg == nil:
			err = fmt.Errorf("%w: the loader returned a nil config", ErrSource)
		}
		a := attempt[T]{cfg: cfg}
		return a, err
	}
	loadInitialErr := r.loadInitial(ctx)
	if loadInitialErr != nil {
		return nil, loadInitialErr
	}
	return r, nil
}

// newReloader builds a Reloader whose events go to inherited — the load
// options' logger, nil for none — unless WithReloadLogger set one.
func newReloader[T any](ro *reloadOptions, inherited *slog.Logger, configFiles []string) (*Reloader[T], error) {
	root, err := schema.Root(reflect.TypeFor[T]())
	if err != nil {
		err = fmt.Errorf("config: a reloader compares the configs it publishes: %w", err)
		return nil, err
	}
	logger := inherited
	if ro.loggerSet {
		logger = ro.logger
	}
	checkHookTypesErr := ro.checkHookTypes(reflect.TypeFor[*T]())
	if checkHookTypesErr != nil {
		return nil, checkHookTypesErr
	}
	var app *application
	policy := ro.reloadTags && hasReloadTags(root)
	if len(ro.appliers) > 0 || policy {
		app, err = newApplication(root, ro.appliers)
		if err != nil {
			return nil, err
		}
	}
	if app != nil {
		app.reloadTags = policy
		if policy && ro.reloadTagChecks {
			err = app.checkReloadOwnership()
			if err != nil {
				return nil, err
			}
		}
	}
	paths := slices.Clone(configFiles)
	var extra []string
	for _, p := range ro.watched {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
			extra = append(extra, p)
		}
	}
	if ro.fileWatch && len(paths) == 0 {
		err = fmt.Errorf("%w: WithFileWatch has no files to watch; name them with WithFile or WithWatchedFiles", ErrOption)
		return nil, err
	}
	reloader := &Reloader[T]{
		root:         root,
		app:          app,
		logger:       logger,
		clock:        ro.clock,
		onSuccess:    ro.onSuccess,
		onError:      ro.onError,
		fileWatch:    ro.fileWatch,
		debounce:     ro.debounce,
		pollInterval: ro.pollInterval,
		signals:      ro.signals,
		paths:        paths,
		extra:        extra,
		slot:         make(chan struct{}, 1),
		armSem:       make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		changed:      make(chan struct{}, 1),
		quiesced:     make(chan struct{}),
		disarmed:     make(chan struct{}),
	}
	return reloader, nil
}

// loadInitial runs the first load, applies it with the ApplyInitial
// appliers, and publishes it as generation 1. Once ctx ends nothing further
// runs and nothing is published: not the loader, not the next applier. An
// applier that already ran keeps what it applied, and the error names it
// (see [AbandonedApplyError]).
func (r *Reloader[T]) loadInitial(ctx context.Context) error {
	err := cfgerr.Ended(ctx)
	if err != nil {
		err = fmt.Errorf("config initial load abandoned: %w", err)
		return err
	}
	a, err := r.runLoad(ctx)
	ctxErr := cfgerr.Ended(ctx)
	if ctxErr != nil {
		matched := err != nil && !errors.Is(err, ctx.Err())
		if matched {
			ctxErr = errors.Join(ctxErr, err)
		}
		err = fmt.Errorf("config initial load abandoned: %w", ctxErr)
		return err
	}
	if err != nil {
		return err
	}
	cfg := a.cfg
	// Every later reload compares against this config, so one that cannot be
	// compared fails here. The walk also lists what an ApplyInitial applier
	// owes: every key it owns, as a change from nothing.
	var owed []published
	err = diff.Compare(r.root, reflect.Value{}, diff.RootValue(cfg), func(d *diff.Delta) {
		if r.app != nil && r.app.initialOwner(d.Path) {
			owed = append(owed, newPublished(r.root, d))
		}
	})
	if err != nil {
		return err
	}
	snap := a.snapshot()
	snap.Generation = 1
	var applied []string
	if r.app != nil {
		r.app.start(owed)
		p := r.app.plan(diff.RootValue(cfg), true)
		applied, err = r.applyInitial(ctx, cfg, p)
		if err != nil {
			return err
		}
		snap.Appliers, snap.PendingRestart = r.app.account(p)
	}
	err = cfgerr.Ended(ctx)
	if err != nil {
		err = abandonedInitial(applied, err)
		return err
	}
	r.last, r.extraLoaded = a.loaded, a.extra
	r.state.Store(snap)
	return nil
}

// attempt is one run of the loader: the config, the Loader's account of the
// load (nil when the loader is the caller's), and what the files the loader
// does not report on held just before it, so a change after that still reads
// as a change.
type attempt[T any] struct {
	cfg    *T
	loaded *Loaded[T]
	extra  map[string][sha256.Size]byte
}

// snapshot is the attempt as a snapshot to publish, its generation unset.
func (a attempt[T]) snapshot() *Snapshot[T] {
	if a.loaded == nil {
		snapshot := &Snapshot[T]{Config: a.cfg}
		return snapshot
	}
	snapshot := new(a.loaded.Snapshot)
	return snapshot
}

func (r *Reloader[T]) runLoad(ctx context.Context) (attempt[T], error) {
	before := digestFiles(r.extra)
	a, err := r.load(ctx)
	if err != nil {
		return attempt[T]{}, err
	}
	a.extra = before
	return a, nil
}

// digestFiles hashes each of paths that can be read; one that cannot is left
// out, as an absent config file is.
func digestFiles(paths []string) map[string][sha256.Size]byte {
	out := make(map[string][sha256.Size]byte, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err == nil {
			out[p] = sha256.Sum256(data)
		}
	}
	return out
}

// Config returns the current configuration. This is an atomic load
// and safe to call from any goroutine without locking.
func (r *Reloader[T]) Config() *T {
	config := r.state.Load().Config
	return config
}

// Snapshot returns the published config with its generation and the reload
// stats, all from one moment. Safe to call from any goroutine.
func (r *Reloader[T]) Snapshot() Snapshot[T] {
	snapshot := r.state.Load().clone()
	return snapshot
}

// Reload triggers an immediate config reload and returns what it published:
// the new snapshot, the keys that changed and what each applier did. On
// failure the previous config is preserved and an error wrapping both
// [ErrReload] and the underlying cause is returned. A config published but
// not applied by every applier returns its result together with an
// [ApplyError], which wraps [ErrApply], not ErrReload.
//
// If another reload is in flight this call does not wait: it returns
// [ErrReloadInProgress], which deliberately does NOT wrap ErrReload — no
// pipeline ran and the config is unchanged. After Stop it returns
// [ErrReloaderStopped]. If ctx ends while the reload runs, the reload is
// abandoned: the error carries ctx.Err(), not ErrReload, and nothing is
// recorded. Callers that alert on breakage check ErrReload alone.
func (r *Reloader[T]) Reload(ctx context.Context) (*ReloadResult[T], error) {
	err := r.acquire(ctx, TriggerManual, false)
	if err != nil {
		return nil, err
	}
	defer r.release()
	reload, err := r.reloadHeld(ctx, TriggerManual)
	return reload, err
}

// SourceChanged requests a reload because a source changed that the reloader
// does not watch itself — a provider source, or anything else the caller
// learns about through its own events. It never blocks: requests made while
// one is pending coalesce into it, and the reload they trigger starts after
// the latest of them, so it reads every change made before the call. Like the
// watchers, it waits for a reload already in flight instead of being dropped.
//
// Run serves the requests; one made before Run starts is served once it
// does, and requests after Stop are ignored. Use Reload instead when the
// caller needs the outcome.
func (r *Reloader[T]) SourceChanged() {
	select {
	case r.changed <- struct{}{}:
	default: // a request is already pending; it will read this change too
	}
}

// Stats returns this reloader's reload history. Safe to call from any
// goroutine; every field describes the same moment.
func (r *Reloader[T]) Stats() ReloadStats {
	stats := r.state.Load().Stats.clone()
	return stats
}

// acquire takes the single-flight slot for trigger. With wait false it fails
// fast with ErrReloadInProgress; with wait true it blocks until the slot
// frees, Stop is called, or ctx ends.
func (r *Reloader[T]) acquire(ctx context.Context, trigger string, wait bool) error {
	select {
	case <-r.stopCh:
		return ErrReloaderStopped
	default:
	}

	select {
	case r.slot <- struct{}{}:
	default:
		if !wait {
			return ErrReloadInProgress
		}
		r.log().DebugContext(ctx, "config reload waiting for the reload in flight", "trigger", trigger)
		select {
		case r.slot <- struct{}{}:
		case <-r.stopCh:
			return ErrReloaderStopped
		case <-ctx.Done():
			err := ctx.Err()
			return err
		}
	}

	// Stop may have been called while this caller waited; its own wait for the
	// slot proceeds as soon as the slot is handed back.
	select {
	case <-r.stopCh:
		r.release()
		return ErrReloaderStopped
	default:
		return nil
	}
}

func (r *Reloader[T]) release() { <-r.slot }

// reloadHeld runs one attempt attributed to trigger. The caller holds the
// slot. Every reload path funnels through here so stats, callbacks, and
// logging stay uniform across manual, file-watch, poll, and signal triggers.
//
// A reload whose context has ended is abandoned, not refuted: it publishes
// nothing, counts as neither success nor failure and fires no callback — even
// when the context ends after the sources were read, say inside a post-load
// hook that went on to return nil.
func (r *Reloader[T]) reloadHeld(ctx context.Context, trigger string) (*ReloadResult[T], error) {
	err := cfgerr.Ended(ctx)
	if err != nil {
		err = fmt.Errorf("config reload abandoned: %w", err)
		return nil, err
	}
	a, err := r.runLoad(ctx)
	cfg := a.cfg
	ctxErr := cfgerr.Ended(ctx)
	if ctxErr != nil {
		// Say nothing about the sources, which may be fine.
		matched := err != nil && !errors.Is(err, ctx.Err())
		if matched {
			ctxErr = errors.Join(ctxErr, err)
		}
		err = fmt.Errorf("config reload abandoned: %w", ctxErr)
		return nil, err
	}
	prev := r.state.Load()
	var changes []Change
	var pubs []published
	if err == nil {
		err = diff.Compare(r.root, diff.RootValue(prev.Config), diff.RootValue(cfg), func(d *diff.Delta) {
			if r.app == nil {
				changes = append(changes, publishedChange(d.Change(r.root)))
				return
			}
			p := newPublished(r.root, d)
			pubs = append(pubs, p)
			changes = append(changes, p.change)
		})
	}
	var acks *pending
	if err == nil && r.app != nil {
		acks, err = r.app.rebase(diff.RootValue(prev.Config), diff.RootValue(cfg), pubs)
	}
	if err != nil {
		reloadErr := fmt.Errorf("%w: %w", ErrReload, err)
		r.publishFailure(prev, trigger, reloadErr)
		r.notifyReloadError(ctx, trigger, reloadErr)
		return nil, reloadErr
	}
	ctxErr = cfgerr.Ended(ctx)
	if ctxErr != nil {
		// Ended while the configs were compared: still nothing published.
		err = fmt.Errorf("config reload abandoned: %w", ctxErr)
		return nil, err
	}

	r.last, r.extraLoaded = a.loaded, a.extra
	var shadowed []Shadow
	if a.loaded != nil {
		shadowed = a.loaded.ShadowedChanges
	}
	next := a.snapshot()
	next.Generation, next.Stats = prev.Generation+1, prev.Stats
	next.Stats.Attempts++
	next.Stats.Successes++
	next.Stats.LastTrigger = trigger
	next.Stats.LastSuccess = r.clock.Now().UTC()
	next.Stats.LastError = nil
	var plan *applyPlan
	if r.app != nil {
		// Published with what the appliers owe, so it shows while they run,
		// then again with what they did.
		r.app.commit(acks)
		plan = r.app.plan(diff.RootValue(cfg), false)
		next.Appliers, next.PendingRestart = r.app.account(plan)
		next.Applying = slices.ContainsFunc(plan.events, func(e []owed) bool {
			ok := len(e) > 0
			return ok
		})
	}
	r.state.Store(next)
	for _, s := range shadowed {
		r.log().WarnContext(ctx, "config input changed beneath a higher-precedence source; the change does not take effect",
			"trigger", trigger, "generation", next.Generation, "key", s.Key, "source", s.Source.String(), "by", s.By.String())
	}
	result := ReloadResult[T]{Changes: changes, Shadowed: shadowed}
	if result.Changes == nil {
		result.Changes = []Change{}
	}
	var failures []ApplierFailure
	if r.app != nil {
		result.Applied, failures = r.applyAll(ctx, trigger, next.Generation, prev.Config, cfg, plan)
		done := *next
		done.Applying = false
		done.Appliers, done.PendingRestart = r.app.account(plan)
		r.state.Store(&done)
	}
	result.Snapshot = *r.state.Load()
	r.notifySuccess(ctx, ReloadEvent[T]{Trigger: trigger, Old: prev.Config, New: cfg, Result: result})
	out := result.clone()
	if len(failures) > 0 {
		applyErr := &ApplyError{Failures: failures, Applied: appliedBy(result.Applied)}
		reloadHeld := &out
		return reloadHeld, applyErr
	}
	reloadHeld := &out
	return reloadHeld, nil
}

// publishFailure records a rejected reload; the config and generation stay.
func (r *Reloader[T]) publishFailure(prev *Snapshot[T], trigger string, err error) {
	next := &Snapshot[T]{
		Config: prev.Config, Generation: prev.Generation, Stats: prev.Stats,
		Appliers: prev.Appliers, PendingRestart: prev.PendingRestart, Provenance: prev.Provenance, UnknownKeys: prev.UnknownKeys,
		Shadowed: prev.Shadowed,
	}
	next.Stats.Attempts++
	next.Stats.Failures++
	next.Stats.LastTrigger = trigger
	next.Stats.LastFailure = r.clock.Now().UTC()
	next.Stats.LastError = Diagnose(err)
	r.state.Store(next)
}

// Arm sets up the reloader's triggers — the file watch and the signal
// registration — and reports whether they could be: nil once every configured
// trigger is armed, the setup error otherwise, with nothing left armed. A
// caller that must not report itself ready on a reloader that cannot deliver
// what it was configured for calls Arm before Run:
//
//	if err := reloader.Arm(ctx); err != nil {
//		return err // e.g. a config directory that cannot be watched
//	}
//	go reloader.Run(ctx)
//
// Run serves the triggers Arm set up, so nothing is missed in between: a
// change to a config file after Arm returns, or one made after NewReloader
// loaded and before the watch existed, is reloaded once Run starts, and a
// signal received in between is served then instead of taking the signal's
// default action. Poll ticks begin with Run. Run arms the triggers itself
// when Arm was not called.
//
// Arm returns nil without arming again when the triggers are already armed —
// by an earlier Arm, or by a Run serving them — and [ErrReloaderStopped]
// after Stop. Comparing the files with the last load waits for a reload in
// flight, and a concurrent Arm waits for this one; ctx bounds both waits, and
// an Arm whose ctx ends while it waits returns ctx's error. Triggers Arm sets
// up are released when the Run serving them returns, or by Stop. Like
// Stop, Arm must not be called from a WithOnReloadSuccess or WithOnReloadError
// callback.
func (r *Reloader[T]) Arm(ctx context.Context) error {
	err := r.lockArm(ctx)
	if err != nil {
		return err
	}
	defer r.unlockArm()
	if r.stopped() {
		return ErrReloaderStopped
	}
	if r.armed != nil || r.running.Load() {
		return nil
	}
	t, err := r.arm(ctx)
	if err != nil {
		return err
	}
	r.armed = t
	return nil
}

// lockArm takes armSem, or returns ctx's error if ctx ends first — including
// when it has already ended, so an expired caller never proceeds.
func (r *Reloader[T]) lockArm(ctx context.Context) error {
	err := ctx.Err()
	if err != nil {
		return err
	}
	select {
	case r.armSem <- struct{}{}:
	case <-ctx.Done():
		err = ctx.Err()
		return err
	}
	err = ctx.Err()
	if err != nil {
		r.unlockArm()
		return err
	}
	return nil
}

func (r *Reloader[T]) unlockArm() { <-r.armSem }

// triggers are what arm sets up and Run serves.
type triggers struct {
	watch   *filewatch.Watch // nil without a file watch
	signals chan os.Signal   // nil without signal reload
	// stale reports that a config file differed from the last load once the
	// watch was live: a change no watch event will report.
	stale bool
}

func (t *triggers) close() error {
	if t.signals != nil {
		signal.Stop(t.signals)
	}
	if t.watch != nil {
		err := t.watch.Close()
		return err
	}
	return nil
}

// arm sets up the triggers. The caller holds armSem. The files are compared
// with the last load only once the watch is live, so every change is either
// found by the comparison or reported by the watch.
func (r *Reloader[T]) arm(ctx context.Context) (*triggers, error) {
	t := &triggers{}
	if r.fileWatch {
		watch, err := filewatch.New(r.paths, cmp.Or(max(r.debounce, 0), DefaultFileWatchDebounce), r.clock, r.log)
		if err != nil {
			err = fmt.Errorf("setting up file watch: %w", err)
			return nil, err
		}
		err = r.acquire(ctx, TriggerFileChange, true)
		if err != nil {
			err = errors.Join(err, watch.Close())
			return nil, err
		}
		_, t.stale = r.changedSinceLoad()
		r.release()
		t.watch = watch
	}
	if len(r.signals) > 0 {
		t.signals = make(chan os.Signal, 1)
		signal.Notify(t.signals, r.signals...)
	}
	return t, nil
}

// serve hands Run the triggers Arm set up, or arms them, unless another Run
// is serving: a second set of triggers would reload every change twice.
func (r *Reloader[T]) serve(ctx context.Context) (*triggers, error) {
	lockArmErr := r.lockArm(ctx)
	if lockArmErr != nil {
		return nil, lockArmErr
	}
	defer r.unlockArm()
	if r.stopped() {
		return nil, ErrReloaderStopped
	}
	if r.running.Load() {
		return nil, ErrReloaderRunning
	}
	t := r.armed
	r.armed = nil
	if t == nil {
		var err error
		t, err = r.arm(ctx)
		if err != nil {
			return nil, err
		}
	}
	r.running.Store(true)
	return t, nil
}

// unserve releases the triggers a returning Run served.
func (r *Reloader[T]) unserve(ctx context.Context, t *triggers) {
	r.running.Store(false)
	err := t.close()
	if err != nil {
		r.log().WarnContext(ctx, "closing config file watcher", "error", err)
	}
}

func (r *Reloader[T]) stopped() bool {
	select {
	case <-r.stopCh:
		return true
	default:
		return false
	}
}

// Run runs the reload loop until Stop is called or ctx ends: the configured
// watchers — file watch, poll interval, signals — and [Reloader.SourceChanged]
// requests. It returns nil after Stop (immediately if already stopped) and
// ctx.Err() when ctx ends. Typically called in a goroutine:
// go reloader.Run(ctx), after [Reloader.Arm] when the caller needs to know
// the triggers armed. Without Arm, Run arms them and returns the error when
// it cannot.
//
// One Run serves a Reloader at a time. A Run called while another runs
// returns [ErrReloaderRunning] and arms nothing; once a Run has returned
// because its ctx ended, Run may be called again.
//
// Every automatic reload runs on Run's goroutine with a context that Stop
// also cancels, and the file-watch debounce timer is owned by the same loop,
// so no automatic reload can begin once Run has returned.
func (r *Reloader[T]) Run(ctx context.Context) error {
	if r.stopped() {
		return nil
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Stop cancels runCtx so an automatic reload in flight abandons its
	// secret lookups instead of holding Stop up. Exits when Run returns.
	go func() {
		select {
		case <-r.stopCh:
			cancel()
		case <-runCtx.Done():
		}
	}()

	t, err := r.serve(runCtx)
	if err != nil {
		runCtxErr := runCtx.Err()
		if runCtxErr != nil || errors.Is(err, ErrReloaderStopped) {
			err = r.exit(ctx)
			return err
		}
		return err
	}
	defer r.unserve(ctx, t)

	var (
		events    <-chan fsnotify.Event
		watchErrs <-chan error
		settled   <-chan time.Time
		recheck   <-chan time.Time
	)
	if t.watch != nil {
		events, watchErrs, settled = t.watch.Watcher.Events, t.watch.Watcher.Errors, t.watch.Timer.C()
		recheckTicker := r.clock.NewTicker(t.watch.RecheckEvery)
		defer recheckTicker.Stop()
		recheck = recheckTicker.C()
		if t.stale {
			r.catchUp(runCtx)
		}
	}

	var tickCh <-chan time.Time
	if r.pollInterval > 0 {
		pollTicker := r.clock.NewTicker(r.pollInterval)
		tickCh = pollTicker.C()
		defer pollTicker.Stop()
	}

	r.log().InfoContext(ctx, "config reloader started",
		"file_watch", t.watch != nil,
		"poll_interval", r.pollInterval,
		"signal_count", len(r.signals),
	)

	for {
		select {
		case <-runCtx.Done():
			err = r.exit(ctx)
			return err

		case <-tickCh:
			r.autoReload(runCtx, TriggerPoll)

		case <-r.changed:
			r.autoReload(runCtx, TriggerSourceChanged)

		case sig := <-t.signals:
			r.log().InfoContext(ctx, "config reload triggered by signal", "signal", sig)
			r.autoReload(runCtx, TriggerSignal)

		case ev, ok := <-events:
			if !ok {
				r.log().ErrorContext(ctx, "config file watcher closed unexpectedly; file-change reloads are off")
				events, watchErrs, settled, recheck = nil, nil, nil, nil
				continue
			}
			t.watch.Observe(ev)

		case err, ok := <-watchErrs:
			if !ok {
				watchErrs = nil
				continue
			}
			r.log().ErrorContext(ctx, "config file watcher error", "error", err)

		case <-settled:
			r.fileChanged(ctx, runCtx)(t.watch.Settle())

		case <-recheck:
			r.fileChanged(ctx, runCtx)(t.watch.Recheck())
		}
	}
}

// fileChanged acts on a file watch's verdict: reloads when something the
// reloader reads changed, and logs a directory it can no longer watch.
func (r *Reloader[T]) fileChanged(ctx, runCtx context.Context) func(path string, changed bool, err error) {
	fileChanged := func(path string, changed bool, err error) {
		if err != nil {
			r.log().ErrorContext(ctx, "config file watch is missing directories; changes there will not reload", "error", err)
		}
		if changed {
			r.autoReload(runCtx, TriggerFileChange, "path", path)
		}
	}
	return fileChanged
}

// exit is Run's return once its run context has ended: nil after Stop,
// ctx.Err() when the caller's ctx ended.
func (r *Reloader[T]) exit(ctx context.Context) error {
	if r.stopped() {
		r.log().InfoContext(ctx, "config reloader stopped")
		return nil
	}
	r.log().InfoContext(ctx, "config reloader context cancelled")
	err := ctx.Err()
	return err
}

// autoReload runs one watcher-driven reload, waiting for any reload already in
// flight so the change that triggered this one is read after it lands.
func (r *Reloader[T]) autoReload(ctx context.Context, trigger string, attrs ...any) {
	err := r.acquire(ctx, trigger, true)
	if err != nil {
		return // stopping: Stop or ctx ended, and Run's loop exits next
	}
	defer r.release()
	r.reloadAndLog(ctx, trigger, attrs...)
}

// catchUp reloads if a config file still differs from what the last load
// read; a reload since arming may already have read it.
func (r *Reloader[T]) catchUp(ctx context.Context) {
	err := r.acquire(ctx, TriggerFileChange, true)
	if err != nil {
		return
	}
	defer r.release()
	path, changed := r.changedSinceLoad()
	if changed {
		r.reloadAndLog(ctx, TriggerFileChange, "path", path, "changed", "before the watch started")
	}
}

// changedSinceLoad compares every watched file with what it held at the last
// load: changed, newly present or gone. The caller holds the slot.
func (r *Reloader[T]) changedSinceLoad() (string, bool) {
	for _, path := range r.paths {
		was, loaded := r.heldAtLoad(path)
		data, err := os.ReadFile(path)
		switch {
		case err != nil && loaded, err == nil && !loaded:
			return path, true
		case err == nil && sha256.Sum256(data) != was:
			return path, true
		}
	}
	return "", false
}

// heldAtLoad is what the watched file at path held for the published load,
// and whether that load read it.
func (r *Reloader[T]) heldAtLoad(path string) ([sha256.Size]byte, bool) {
	was, ok := r.extraLoaded[path]
	if ok {
		return was, true
	}
	if r.last == nil {
		return was, false
	}
	was, ok = r.last.FileDigest(path)
	return was, ok
}

// reloadAndLog runs one automatic reload and logs its outcome. The caller
// holds the slot.
func (r *Reloader[T]) reloadAndLog(ctx context.Context, trigger string, attrs ...any) {
	args := append([]any{"trigger", trigger}, attrs...)
	res, err := r.reloadHeld(ctx, trigger)
	if res == nil {
		ctxErr := ctx.Err()
		if ctxErr != nil {
			return
		}
		r.log().ErrorContext(ctx, "config reload failed", append(args, "error", err)...)
		return
	}
	keys := make([]string, len(res.Changes))
	for i, ch := range res.Changes {
		keys[i] = ch.Key
	}
	level := slog.LevelInfo
	if trigger == TriggerPoll && len(keys) == 0 {
		level = slog.LevelDebug // a poll reloads on every tick; Info would flood
	}
	args = append(args, "generation", res.Snapshot.Generation, "changed_keys", keys)
	pendingRestart := res.Snapshot.PendingRestart
	if len(pendingRestart) > 0 {
		waiting := make([]string, len(pendingRestart))
		for i, ch := range pendingRestart {
			waiting[i] = ch.Key
		}
		args = append(args, "pending_restart", waiting)
	}
	r.log().Log(ctx, level, "config reloaded", args...)
	if err != nil {
		r.log().ErrorContext(ctx, "config published but not fully applied", append(args, "error", err)...)
	}
}

// Stop stops the reloader. From the moment it is called, Reload returns
// [ErrReloaderStopped], no new reload starts, an automatic reload in flight
// is cancelled, and Run returns.
//
// Stop then waits for the reload in flight, if any, and for the release of
// triggers Arm set up that no Run took. When it returns nil both are done:
// no reload is running or will run, and no WithOnReloadSuccess or WithOnReloadError
// callback will fire, so it is safe to tear down whatever the callbacks
// touch. A manual Reload in flight runs to completion under its caller's
// context; if ctx ends first, Stop returns ctx's error and that guarantee is
// not yet given: the reloader finishes stopping in the background once the
// reload returns, and a later Stop call waits for it again.
//
// Stop is idempotent and safe for concurrent use, but must not be called from
// a WithOnReloadSuccess or WithOnReloadError callback: those run holding the slot
// Stop waits for.
func (r *Reloader[T]) Stop(ctx context.Context) error {
	r.stopOnce.Do(func() {
		close(r.stopCh)
		go func() {
			// Taking the slot waits out whichever reload holds it; never
			// giving it back is what keeps later reloads from starting.
			r.slot <- struct{}{}
			close(r.quiesced)
		}()
		logCtx := context.WithoutCancel(ctx)
		go func() {
			// An Arm or serve holding armSem sees the closed stopCh and
			// returns; none sets triggers up after this.
			r.armSem <- struct{}{}
			if r.armed != nil {
				err := r.armed.close()
				if err != nil {
					r.log().WarnContext(logCtx, "closing config file watcher", "error", err)
				}
				r.armed = nil
			}
			<-r.armSem
			close(r.disarmed)
		}()
	})
	for _, done := range []chan struct{}{r.quiesced, r.disarmed} {
		select {
		case <-done:
		case <-ctx.Done():
			err := fmt.Errorf("stopping config reloader: waiting for the reload in flight: %w", ctx.Err())
			return err
		}
	}
	return nil
}

// notifySuccess invokes the WithOnReloadSuccess callbacks, recovering a
// panic so a misbehaving callback cannot crash the process. Each gets its own
// copy of the result, so none can alter what the next one or Reload's caller
// sees.
func (r *Reloader[T]) notifySuccess(ctx context.Context, ev ReloadEvent[T]) {
	result := ev.Result
	for _, h := range r.onSuccess {
		ev.Result = result.clone()
		func() {
			defer func() {
				p := recover()
				if p != nil {
					r.log().ErrorContext(ctx, "config reload success callback panicked", "panic", p)
				}
			}()
			h.run(ctx, ev)
		}()
	}
}

// notifyReloadError invokes the WithOnReloadError callbacks, with the same
// panic isolation.
func (r *Reloader[T]) notifyReloadError(ctx context.Context, trigger string, err error) {
	for _, fn := range r.onError {
		func() {
			defer func() {
				p := recover()
				if p != nil {
					r.log().ErrorContext(ctx, "config reload error callback panicked", "panic", p)
				}
			}()
			fn(trigger, err)
		}()
	}
}

// log is the logger for one line: the configured one, or slog.Default() now.
func (r *Reloader[T]) log() *slog.Logger {
	if r.logger != nil {
		return r.logger
	}
	log := slog.Default()
	return log
}
