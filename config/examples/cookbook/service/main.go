// Command service is a whole HTTP service around one config struct: Kong
// makes its flags and help from the struct, the config file, environment and
// flags load through one validated pipeline while Kong parses, and a reloader
// applies what can change live — the log level, the greeting — on a file
// change or SIGHUP and reports the rest as waiting for a restart.
//
//	service --config service.yaml --log-level debug
//	service print       # the effective config, secrets redacted
//	service template    # a starter config file
//	service schema      # the config file's JSON Schema, for an editor
//	kill -HUP $(pidof service)
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/kongprovider"
	"github.com/ashtonian/pkg/config/reload"
	"github.com/ashtonian/pkg/slogx"
)

type HTTPConfig struct {
	Addr              string        `config:"addr" default:":8080" desc:"Listen address"`
	ReadHeaderTimeout time.Duration `config:"read_header_timeout" default:"5s" validate:"min=1ms" desc:"Time to read request headers"`
	ShutdownTimeout   time.Duration `config:"shutdown_timeout" default:"15s" validate:"min=1ms" desc:"Drain deadline on SIGTERM"`
}

type LogConfig struct {
	Level string `config:"level" default:"info" validate:"oneof=trace debug info warn error" desc:"Log level"`
}

// AppConfig is the whole schema: keys, defaults, validation, help and flags.
type AppConfig struct {
	HTTP       HTTPConfig `config:"http" embed:"" prefix:"http-"`
	Log        LogConfig  `config:"log" embed:"" prefix:"log-"`
	Greeting   string     `config:"greeting" default:"hello" desc:"What GET / answers"`
	AdminToken string     `config:"admin_token" validate:"required" kong:"-"` // file or APP_ADMIN_TOKEN only
}

// Validate holds the rule no tag states. It runs on the loaded config, on
// every load and reload.
func (c *AppConfig) Validate() error {
	trimmed := strings.TrimSpace(c.Greeting)
	if trimmed == "" {
		err := errors.New("greeting must not be blank")
		return err
	}
	return nil
}

// ServeCmd and PrintCmd hold the config; TemplateCmd and SchemaCmd need none,
// so they run without a valid one.
type CLI struct {
	Config string `type:"path" default:"service.yaml" help:"Config file."`

	Serve    ServeCmd    `cmd:"" default:"withargs" help:"Run the service."`
	Print    PrintCmd    `cmd:"" help:"Print the effective configuration, secrets redacted."`
	Template TemplateCmd `cmd:"" help:"Write a starter config file."`
	Schema   SchemaCmd   `cmd:"" help:"Write the config file's JSON Schema."`
}

// loading returns the Kong options that load the config, while Kong parses,
// for the command that runs: for serve a reloader over the file, APP_* and
// the flags, with an applier for each part that changes live — the log
// level, set into level, and the greeting and admin token, which handlers
// read from Config on every request; for print the same sources, once. The
// http section is the listener's, fixed at start: a change to it waits for a
// restart.
func loading(ctx context.Context, cli *CLI, logger *slog.Logger, level *slog.LevelVar) ([]kong.Option, error) {
	var zero AppConfig
	levelKey, err := config.KeyOf(&zero, &zero.Log.Level)
	if err != nil {
		return nil, err
	}
	greetingKey, err := config.KeyOf(&zero, &zero.Greeting)
	if err != nil {
		return nil, err
	}
	tokenKey, err := config.KeyOf(&zero, &zero.AdminToken)
	if err != nil {
		return nil, err
	}
	sources := func(*kong.Context) ([]config.Option, error) {
		sources := []config.Option{config.WithFile(cli.Config), config.WithLogger(logger)}
		return sources, nil
	}
	options := []kong.Option{
		kongprovider.LoadReloader(ctx, &cli.Serve.AppConfig, []string{"APP"}, sources,
			reload.WithFileWatch(0),
			reload.WithSignal(syscall.SIGHUP),
			reload.WithApplier(reload.Applier[AppConfig]{
				Name:         "log",
				Prefixes:     []string{levelKey},
				ApplyInitial: true,
				Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
					var desired slogx.Level
					err := desired.UnmarshalText([]byte(ev.Desired.Log.Level))
					if err != nil {
						return reload.ApplyResult{}, err
					}
					level.Set(desired.Level())
					return reload.ApplyResult{}, nil
				},
			}),
			reload.WithApplier(reload.Applier[AppConfig]{
				Name:     "handlers",
				Prefixes: []string{greetingKey, tokenKey},
				Apply: func(context.Context, reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
					return reload.ApplyResult{}, nil // read from Config on every request
				},
			}),
		),
		kongprovider.Load(ctx, &cli.Print.AppConfig, []string{"APP"}, sources),
		kong.BindTo(ctx, (*context.Context)(nil)),
		kong.Bind(logger),
	}
	return options, nil
}

// ServeCmd's fields are the startup config: the listener's settings for the
// life of the process.
type ServeCmd struct {
	AppConfig `embed:""`
}

// Run serves until ctx ends, reloading the config as its sources change.
func (c *ServeCmd) Run(ctx context.Context, reloader *reload.Reloader[AppConfig], logger *slog.Logger) error {
	err := reloader.Arm(ctx)
	if err != nil {
		return err
	}
	reloaderDone := make(chan error, 1)
	go func() { reloaderDone <- reloader.Run(ctx) }()

	server := &http.Server{Addr: c.HTTP.Addr, Handler: routes(reloader, configMetrics(reloader)), ReadHeaderTimeout: c.HTTP.ReadHeaderTimeout}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.ListenAndServe() }() // returns at once on Shutdown
	logger.InfoContext(ctx, "serving", slog.String("addr", c.HTTP.Addr))

	select {
	case err = <-serveErr:
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.HTTP.ShutdownTimeout)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownCtx)
	stopErr := reloader.Stop(shutdownCtx)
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

type PrintCmd struct {
	AppConfig `embed:""`
}

func (c *PrintCmd) Run() error {
	err := inspect.PrintRedacted(&c.AppConfig, inspect.WithFormat(inspect.FormatYAML), inspect.WithWriter(os.Stdout))
	return err
}

type TemplateCmd struct{}

func (TemplateCmd) Run() error {
	err := inspect.PrintTemplate[AppConfig]("APP")
	return err
}

type SchemaCmd struct{}

func (SchemaCmd) Run() error {
	schema, err := inspect.JSONSchema[AppConfig]()
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(schema, '\n'))
	return err
}

// configMetrics exports the reloader's state as function metrics, read from
// Stats and Snapshot at each scrape.
func configMetrics(reloader *reload.Reloader[AppConfig]) *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		prometheus.NewCounterFunc(prometheus.CounterOpts{
			Name: "config_reload_failures_total",
			Help: "Reloads refused; the previous config stayed live.",
		}, func() float64 {
			failures := float64(reloader.Stats().Failures)
			return failures
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "config_generation",
			Help: "Generation of the live config: 1 at start, +1 per published reload.",
		}, func() float64 {
			generation := float64(reloader.Snapshot().Generation)
			return generation
		}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "config_pending_restart_keys",
			Help: "Changed keys that wait for a restart.",
		}, func() float64 {
			pending := float64(len(reloader.Snapshot().PendingRestart))
			return pending
		}),
	)
	return registry
}

// routes serves the greeting and the metrics, and the config's status and a
// reload behind the admin token.
func routes(reloader *reload.Reloader[AppConfig], metrics *prometheus.Registry) http.Handler {
	admin := func(next http.HandlerFunc) http.HandlerFunc {
		guarded := func(w http.ResponseWriter, r *http.Request) {
			presented, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			matches := subtle.ConstantTimeCompare([]byte(presented), []byte(reloader.Config().AdminToken)) == 1
			if !isBearer || !matches {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
		return guarded
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintln(w, reloader.Config().Greeting) // the client went away; nothing to do
	})
	mux.Handle("GET /metrics", promhttp.HandlerFor(metrics, promhttp.HandlerOpts{}))
	mux.HandleFunc("GET /admin/config", admin(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, reloader.Snapshot()) // generation, stats, appliers, pending restarts
	}))
	mux.HandleFunc("POST /admin/config/reload", admin(func(w http.ResponseWriter, r *http.Request) {
		result, err := reloader.Reload(r.Context())
		switch {
		case result != nil: // published; an ApplyError's outcome is in result.Applied
			writeJSON(w, http.StatusOK, result)
		case errors.Is(err, reload.ErrInProgress):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, reload.ErrStopped):
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		}
	}))
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client went away; nothing to do
}

func main() {
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err) // names the failing key, never a secret's value
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	level := new(slog.LevelVar)
	logger := slogx.New(os.Stderr, level)

	var cli CLI
	opts, err := loading(ctx, &cli, logger, level)
	if err != nil {
		return err
	}
	parser, err := kong.New(&cli, opts...)
	if err != nil {
		return err
	}
	kctx, err := parser.Parse(os.Args[1:])
	parser.FatalIfErrorf(err) // Kong's message and exit status: 80 for a usage error, 1 for a failed load
	err = kctx.Run()
	return err
}
