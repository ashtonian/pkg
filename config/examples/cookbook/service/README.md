# A whole service

[Cookbook](../README.md) · [config](../../../README.md) · [Guides](../../../README.md#guides)

One struct is the schema for the file, `APP_*` variables, the flags and their help, and validation — tags plus a `Validate` method for the cross-field rule. It is embedded in the two commands that use it, and kongprovider loads it while Kong parses, before Kong validates: `Validate` and the command's fields see the file, the environment and the flags, never Kong's defaults alone, and `template` and `schema`, which hold no config, run without a valid one. `serve` gets a reloader that watches the file and `SIGHUP`; flags keep winning on every reload. Appliers push the live parts — the log level, and the keys handlers read from `Config` on each request — and the listener's settings, which the command reads from its own fields, the startup config, are reported as waiting for a restart. [`service/main.go`](main.go) adds the routes, an admin status and reload endpoint behind a constant-time bearer-token check, the reloader's failures, generation and pending restarts as Prometheus function metrics on `GET /metrics`, and graceful shutdown that waits for the reloader to stop.

<!-- excerpt: main.go -->

```go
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
```

<!-- excerpt: main.go -->

```go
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
```

<!-- excerpt: main.go -->

```go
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
```

**Run.** It needs no other service. `admin_token` is required and has no flag: set it in `service.yaml` or `APP_ADMIN_TOKEN`. `bin/service --help` lists every flag with its key, variable and default, and `bin/service template > service.yaml` writes a starter file.

```bash
APP_ADMIN_TOKEN=… bin/service
curl localhost:8080/
curl -H "Authorization: Bearer $APP_ADMIN_TOKEN" localhost:8080/admin/config
curl -X POST -H "Authorization: Bearer $APP_ADMIN_TOKEN" localhost:8080/admin/config/reload
kill -HUP "$(pgrep -x service)"
```

```txt
{"time":"…","level":"INFO","msg":"serving","addr":":8080"}
{"time":"…","level":"INFO","msg":"config reloader started","file_watch":true,"poll_interval":0,"signal_count":1}
```
