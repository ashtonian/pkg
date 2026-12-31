// Package reload keeps a [config] configuration live: it holds the current
// config, loads it again when a file changes, on a signal, on a timer or on
// request, and swaps it only when the new one loads and validates.
//
//	loader := config.NewLoader[AppConfig](
//	    config.WithFile("config.yaml"), config.WithEnvPrefix("APP"),
//	)
//	reloader, err := reload.New(ctx, loader, logger,
//	    reload.WithFileWatch(0), // 0 = DefaultFileWatchDebounce
//	    reload.WithSignal(syscall.SIGHUP),
//	    reload.WithApplier(reload.Applier[AppConfig]{
//	        Name:     "server",
//	        Prefixes: []string{"timeout"},
//	        Apply: func(ctx context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
//	            server.SetTimeout(ev.Desired.Timeout) // ev.Changes names what it owes
//	            return reload.ApplyResult{}, nil
//	        },
//	    }),
//	)
//	if err != nil {
//	    return err
//	}
//	err = reloader.Arm(ctx)
//	if err != nil {
//	    return err // a trigger cannot be delivered, e.g. an unwatchable directory
//	}
//	go func() {
//	    runErr := reloader.Run(ctx)
//	    if runErr != nil {
//	        logger.Error("running config reloader", "error", runErr)
//	    }
//	}()
//	defer func() { _ = reloader.Stop(shutdownCtx) }()
//
//	cfg := reloader.Config() // one atomic load
//
// A reload runs the whole pipeline and swaps only on success, returning a
// [Result]: the [Snapshot] it published, the keys that changed, and the edits
// a higher-precedence source kept from taking effect — a file's key that a
// leftover environment variable or a typed flag also sets — each also logged as
// a warning. A key meant to change live must be set only by sources that
// change. A failed reload keeps the previous config; [WithOnError] and
// [Reloader.Stats] report it. A reload that [Reloader.Run] starts also logs its
// outcome, and [Reloader.Reload] returns it to its caller instead.
// [Reloader.Snapshot] returns the config, its generation and the stats from one
// moment, and encodes to JSON for a status endpoint.
//
// A reload that Run starts ends at a deadline ([WithReloadTimeout], 30
// seconds unless set), so a source that never answers fails it with
// [ErrTimeout] and does not hold the reloads behind it. One that failed in a
// source, in the secret populator or at its deadline is tried again
// ([WithRetry]). A manual Reload keeps its caller's context and returns its
// error.
//
// A reload does not end the process over a panic in the code it runs. A
// source's fails it as [config.ErrSource]; the caller's own hooks, handlers
// and validation fail it in the category of the stage that panicked, as
// [config.Loaded.Reload] describes. The first load, in [New], passes such a
// panic on: a process that cannot build the config it starts with should not
// start.
//
// Reloads are serialized: an automatic trigger waits for one in flight and then
// reads the sources again, while a manual Reload returns [ErrInProgress]. For a
// source the reloader cannot watch, call [Reloader.SourceChanged]. [NewFunc]
// gives a caller's own loader the same lifecycle. [NewFrom] starts from a
// load the program has already made, for one that takes its triggers from
// its config or builds its appliers from it: every source is read once.
//
// Published configs are shared by every reader and must be treated as
// immutable: change a [config.Clone] of one instead.
//
// # Appliers
//
// [WithApplier] registers code that pushes a published config into the running
// process — a log level, a pool's limits — by key prefix. Each applier is
// called with the changes it owns, measured from what it last acknowledged, and
// is offered them again after a failure. What no applier applies is listed as
// waiting for a restart.
//
// [WithTags] routes changes by the reload struct tags: a restart key is
// withheld from appliers and listed as pending, even beneath a broad prefix.
// [WithTagChecks] also checks, before loading, that every live key has an
// applier. A type with no reload tag keeps prefix routing.
//
// # Errors
//
// A reload's error wraps [ErrFailed] and, beneath it, the config category of
// what failed; one its deadline ended is [ErrTimeout]. A config that is live
// but that an applier did not apply is [ErrApply]. A NewFunc loader's own
// error is wrapped as it was returned, and
// [ErrInProgress], [ErrStopped] and [ErrRunning] stand alone. An option that
// cannot be honoured fails construction with [config.ErrOption].
//
// # File watch limits
//
// [WithFileWatch] detects direct writes, rename-based saves, symlink swaps of
// the file or of any directory on its path, and directories removed, recreated
// or replaced further up, including Kubernetes ConfigMap and Secret volume
// updates. Paths resolve as the kernel resolves them, and a periodic recheck
// finds what sends no event: an ancestor directory renamed away and recreated,
// or, on macOS and BSD, a relink whose only trace is a temporary name renamed
// over the link. It cannot detect sources that are not files, such as
// environment variables and providers: use [WithPollInterval] or SourceChanged.
// A ConfigMap mounted by subPath never updates inside the container at all;
// mount the volume without it.
//
// # Dependencies
//
// It loads through a [config.Loader] and reads configs with the packages under
// config/internal that compare, address and watch them. config and
// config/inspect do not import it.
package reload
