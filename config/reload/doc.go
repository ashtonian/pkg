// Package reload keeps a [config] configuration live: it holds the current
// config, loads it again when a file changes, on a signal, on a timer or on
// request, and swaps it only when the new one loads and validates.
//
//	loader := config.NewLoader[AppConfig](
//	    config.WithFile("config.yaml"), config.WithEnvPrefix("APP"),
//	)
//	reloader, err := reload.New(ctx, loader,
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
// a higher-precedence source kept from taking effect. A key meant to change
// live must be set only by sources that change. A failed reload keeps the
// previous config; [WithOnError] and the reloader's Stats report it.
//
// [WithApplier] registers code that pushes a published config into the running
// process, by key prefix. Each applier is called with the changes it owns,
// measured from what it last acknowledged, and is offered them again after a
// failure. What no applier applies is listed as waiting for a restart.
//
// Reloads are serialized: an automatic trigger waits for one in flight and then
// reads the sources again, while a manual Reload returns [ErrInProgress]. For a
// source the reloader cannot watch, call its SourceChanged. [NewFunc] gives a
// caller's own loader the same lifecycle.
//
// Published configs are shared by every reader and must be treated as
// immutable.
//
// # File watch limits
//
// [WithFileWatch] detects direct writes, rename-based saves, symlink swaps of
// the file or of any directory on its path, and directories removed, recreated
// or replaced further up, including Kubernetes ConfigMap and Secret volume
// updates. It cannot detect sources that are not files: use [WithPollInterval]
// or SourceChanged. A ConfigMap mounted by subPath never updates inside the
// container at all; mount the volume without it.
package reload
