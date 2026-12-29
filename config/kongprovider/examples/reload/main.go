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
	Addr            string        `config:"addr" default:":8080" desc:"Listen address"`
	ShutdownTimeout time.Duration `config:"shutdown_timeout" default:"15s" validate:"min=1ms" desc:"Drain deadline on SIGTERM"`
	Greeting        string        `config:"greeting" default:"hello" validate:"required" desc:"What GET / answers"`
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
	var runErr error
	select {
	case runErr = <-reloaderDone:
		if errors.Is(runErr, context.Canceled) {
			runErr = nil
		}
	case <-shutdownCtx.Done():
		if stopErr == nil {
			runErr = shutdownCtx.Err()
		}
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
