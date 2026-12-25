# Reloading

[kongprovider](../../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

The structs carry each key in a `koanf` and a `config` tag, for the reason the [quick start](../../README.md#quick-start) gives.

`LoadReloader` builds a `reload.Reloader[T]` from the same sources and binds it for `Run`. The command owns its lifecycle — `Arm`, `go r.Run(ctx)` joined before it returns, and `Stop` under a shutdown deadline — and reads `r.Config()` wherever it needs a value that can change. The struct the command embeds holds a copy of the reloader's first snapshot: the startup config, which is what a key that waits for a restart holds for the life of the process, and what this listener's address is read from. The copy shares no storage with the published config — every map, slice and pointer it reaches, the fields an unexported embedded section promotes included, is its own — so changing it never changes `r.Config()`.

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alecthomas/kong"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"
	"github.com/ashtonian/pkg/config/reload"
)

// AppConfig: the listener's settings take effect at start, the greeting on
// every request.
type AppConfig struct {
	Addr            string        `koanf:"addr" config:"addr" default:":8080" desc:"Listen address"`
	ShutdownTimeout time.Duration `koanf:"shutdown_timeout" config:"shutdown_timeout" default:"15s" validate:"min=1ms" desc:"Drain deadline on SIGTERM"`
	Greeting        string        `koanf:"greeting" config:"greeting" default:"hello" validate:"required" desc:"What GET / answers"`
}

type ServeCmd struct {
	AppConfig `embed:""`
}

// Run serves until SIGINT or SIGTERM. The receiver holds the startup config,
// which the listener uses; each request reads r.Config(), so an edit to the
// file, or SIGHUP, changes the greeting without a restart. A reload the
// config refuses keeps the last valid greeting and is logged through logger.
func (c *ServeCmd) Run(r *reload.Reloader[AppConfig], logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := r.Arm(ctx)
	if err != nil {
		return err // a config directory that cannot be watched
	}
	reloaderDone := make(chan error, 1)
	go func() { reloaderDone <- r.Run(ctx) }()

	server := &http.Server{
		Addr:              c.Addr,
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintln(w, r.Config().Greeting)
		}),
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }() // returns at once on Shutdown
	logger.InfoContext(ctx, "serving", slog.String("addr", c.Addr))
	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.ShutdownTimeout)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	stopErr := r.Stop(shutdownCtx)
	runErr := <-reloaderDone // Stop ends Run at once
	if errors.Is(runErr, context.Canceled) {
		runErr = nil // the signal asked for it
	}
	err = errors.Join(err, shutdownErr, stopErr, runErr)
	return err
}

type CLI struct {
	Config string   `type:"path" default:"config.yaml" help:"Config file."`
	Serve  ServeCmd `cmd:"" default:"withargs" help:"Run the server."`
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	var cli CLI
	opts := func(*kong.Context) ([]config.Option, error) {
		opts := []config.Option{config.WithFile(cli.Config), config.WithLogger(logger)}
		return opts, nil
	}
	kctx := kong.Parse(&cli,
		kong.Bind(logger),
		kongprovider.LoadReloader(context.Background(), &cli.Serve.AppConfig, []string{"APP"}, opts,
			reload.WithFileWatch(0),
			reload.WithSignal(syscall.SIGHUP),
		),
	)
	err := kctx.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err) // names the failing key, never a secret's value
		os.Exit(1)
	}
}
```

The program is [`examples/reload`](main.go); run it with `cd examples/reload && go run .`, then edit `config.yaml` or send `SIGHUP`. A reload the config refuses keeps the last valid greeting, and the reloader logs it through the logger `config.WithLogger` gives it, in the program's JSON stream (time omitted):

```txt
{"level":"ERROR","msg":"config reload failed","trigger":"file_change","path":"/srv/app/config.yaml","error":"configuration reload failed: validating config: configuration validation failed: greeting(required)"}
```

- **The reloader, not the config, is bound.** No `*AppConfig` is bound for `Run`: a reloading command asks for the reloader, so it cannot mistake the startup copy for the live config.
- **A typed flag pins its key.** The typed flags are copied when the reloader is built, so every reload keeps the startup command line: `--addr` above wins over every later edit of `addr` in the file. A reload that finds such an edit logs a warning and lists it in `reload.Result.Shadowed`; `Snapshot().Shadowed` lists every shadowed input, those found at startup included (see [shadowed inputs](../../../docs/sources.md#shadowed-inputs)). A key meant to change live must be set only by sources the reloader reads again — files and providers — and not on the command line. A running process's environment does not change, so a variable is read again but holds what it held at start, unless a `config.WithEnviron` function returns something new.
- **Contexts.** `ctx` bounds the initial load only, and `ApplyInitial` appliers run during Parse; reloads use the context given to `Run` or `Reload`.

The cookbook's [whole service](../../../examples/cookbook/service/README.md) is the production-shaped `LoadReloader` program: appliers, admin endpoints for the snapshot and for reloads, Prometheus metrics and a joined shutdown.
