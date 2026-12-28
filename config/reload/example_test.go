package reload_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/reload"
)

// tempFile writes content to a file in a new temporary directory and
// returns its path and a cleanup function.
func tempFile(name, content string) (string, func()) {
	dir, err := os.MkdirTemp("", "config-example")
	if err != nil {
		panic(err)
	}
	path := filepath.Join(dir, name)
	err = os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		panic(err)
	}
	fn := func() { _ = os.RemoveAll(dir) }
	return path, fn
}

// ExampleNew reloads a file: a valid edit is swapped in, an invalid
// one is refused and the previous config stays live.
func ExampleNew() {
	type AppConfig struct {
		Rate int `config:"rate" validate:"min=1"`
	}
	file, cleanup := tempFile("config.yaml", "rate: 10\n")
	defer cleanup()
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler) // a service passes its own

	loader := config.NewLoader[AppConfig](config.WithFile(file))
	reloader, err := reload.New(ctx, loader, logger,
		reload.WithOnSuccess(func(_ context.Context, ev reload.Event[AppConfig]) {
			old, new := ev.Old, ev.New
			fmt.Printf("rate %d -> %d\n", old.Rate, new.Rate)
		}),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() { _ = reloader.Stop(ctx) }()

	_ = os.WriteFile(file, []byte("rate: 20\n"), 0o600)
	_, err = reloader.Reload(ctx)
	if err != nil {
		fmt.Println("reload:", err)
	}

	_ = os.WriteFile(file, []byte("rate: 0\n"), 0o600)
	_, err = reloader.Reload(ctx)
	fmt.Println(errors.Is(err, reload.ErrFailed), errors.Is(err, config.ErrValidation))
	fmt.Println("live rate:", reloader.Config().Rate)

	// Output:
	// rate 10 -> 20
	// true true
	// live rate: 20
}

// ExampleNewFunc gives an existing loader the reload lifecycle.
func ExampleNewFunc() {
	type AppConfig struct{ Version int }
	version := 0
	load := func(context.Context) (*AppConfig, error) {
		version++
		appConfig := &AppConfig{Version: version}
		return appConfig, nil
	}
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler) // a service passes its own
	reloader, err := reload.NewFunc(ctx, load, logger)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() { _ = reloader.Stop(ctx) }()

	fmt.Println(reloader.Config().Version)
	_, err = reloader.Reload(ctx)
	if err != nil {
		fmt.Println("reload:", err)
	}
	fmt.Println(reloader.Config().Version, reloader.Stats().Successes)

	// Output:
	// 1
	// 2 1
}

// ExampleNewFrom starts a reloader from the load the program made, so that
// its triggers come from the config and every source is read once.
func ExampleNewFrom() {
	type ReloadConfig struct {
		PollInterval time.Duration `config:"poll_interval" default:"1m"`
	}
	type AppConfig struct {
		Rate   int          `config:"rate" default:"10"`
		Reload ReloadConfig `config:"reload"`
	}
	file, cleanup := tempFile("config.yaml", "rate: 20\nreload:\n  poll_interval: 30s\n")
	defer cleanup()
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler) // a service passes its own

	loader := config.NewLoader[AppConfig](config.WithFile(file))
	loaded, err := loader.Load(ctx)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	cfg := loaded.Snapshot.Config // the program builds its parts from this
	reloader, err := reload.NewFrom(ctx, loaded, logger,
		reload.WithFileWatch(0),
		reload.WithPollInterval(cfg.Reload.PollInterval),
	)
	if err != nil {
		fmt.Println("reloader:", err)
		return
	}
	defer func() { _ = reloader.Stop(ctx) }()

	fmt.Println("generation:", reloader.Snapshot().Generation, "rate:", reloader.Config().Rate)
	fmt.Println("the config the program built from:", reloader.Config() == cfg)

	_ = os.WriteFile(file, []byte("rate: 30\nreload:\n  poll_interval: 30s\n"), 0o600)
	result, err := reloader.Reload(ctx)
	if err != nil {
		fmt.Println("reload:", err)
		return
	}
	fmt.Println("generation:", result.Snapshot.Generation, "rate:", reloader.Config().Rate)

	// Output:
	// generation: 1 rate: 20
	// the config the program built from: true
	// generation: 2 rate: 30
}

// failureCounter stands in for a metrics counter labelled by trigger.
type failureCounter struct {
	mu        sync.Mutex
	byTrigger map[string]int
}

func (c *failureCounter) Inc(trigger string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byTrigger == nil {
		c.byTrigger = map[string]int{}
	}
	c.byTrigger[trigger]++
}

// ExampleReloader_Run wires a reloader's whole lifecycle: the first load,
// the triggers, Run in its own goroutine, and a bounded Stop that waits for
// Run to return.
func ExampleReloader_Run() {
	type AppConfig struct {
		Rate int `config:"rate" default:"10" validate:"min=1"`
	}
	path, cleanup := tempFile("config.yaml", "rate: 20\n")
	defer cleanup()
	logger := slog.New(slog.DiscardHandler)
	reloadFailures := &failureCounter{}

	serve := func(ctx context.Context) error {
		loader := config.NewLoader[AppConfig](
			config.WithFile(path),
			config.WithEnvPrefix("APP"),
			config.WithLogger(logger),
		)
		reloader, err := reload.New(ctx, loader, logger,
			reload.WithFileWatch(0), // 0: the default 500ms debounce
			reload.WithSignal(syscall.SIGHUP),
			reload.WithOnError(func(trigger string, _ error) {
				reloadFailures.Inc(trigger)
			}),
		)
		if err != nil {
			return err // the initial load failed
		}
		err = reloader.Arm(ctx)
		if err != nil {
			return err // a trigger cannot be set up, e.g. an unwatchable directory
		}
		runDone := make(chan error, 1)
		go func() { runDone <- reloader.Run(ctx) }()
		defer func() {
			stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			stopErr := reloader.Stop(stopCtx)
			if stopErr != nil {
				logger.WarnContext(ctx, "config reloader did not stop in time", slog.Any("error", stopErr))
			}
			runErr := <-runDone // Stop ends Run at once; only a manual reload outlasts it
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				logger.ErrorContext(ctx, "config reloader ended", slog.Any("error", runErr))
			}
		}()

		cfg := reloader.Config() // one atomic load; call it on every use
		fmt.Println("rate:", cfg.Rate)
		return nil
	}

	err := serve(context.Background())
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// rate: 20
}

// connPool stands in for a connection pool whose limit changes live.
type connPool struct {
	maxConns atomic.Int64
}

func (p *connPool) SetMaxConns(n int) {
	p.maxConns.Store(int64(n))
}

// ExampleWithApplier pushes changes into the running process: a log level,
// set live, and a pool whose limit changes live while a new host waits for a
// restart.
func ExampleWithApplier() {
	type LogConfig struct {
		Level string `config:"level" default:"info"`
	}
	type DBConfig struct {
		Host     string `config:"host" default:"localhost"`
		MaxConns int    `config:"max_conns" default:"10"`
	}
	type AppConfig struct {
		Log LogConfig `config:"log"`
		DB  DBConfig  `config:"db"`
	}
	path, cleanup := tempFile("config.yaml", "db:\n  max_conns: 10\n")
	defer cleanup()
	pool := &connPool{}
	loader := config.NewLoader[AppConfig](config.WithFile(path))
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler) // a service passes its own

	logLevel := new(slog.LevelVar)
	reloader, err := reload.New(ctx, loader, logger,
		reload.WithFileWatch(0),
		reload.WithApplier(reload.Applier[AppConfig]{
			Name:     "logging",
			Prefixes: []string{"log.level"},
			Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
				err := logLevel.UnmarshalText([]byte(ev.Desired.Log.Level))
				return reload.ApplyResult{}, err
			},
		}),
		reload.WithApplier(reload.Applier[AppConfig]{
			Name:     "database",
			Prefixes: []string{"db"},
			Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
				var restart []string
				for _, ch := range ev.Changes {
					if ch.Key == "db.host" {
						restart = append(restart, ch.Key) // a new host needs a new pool
					}
				}
				pool.SetMaxConns(ev.Desired.DB.MaxConns) // idempotent: a retry may repeat it
				result := reload.ApplyResult{RestartKeys: restart}
				return result, nil
			},
		}),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() {
		stopErr := reloader.Stop(ctx)
		if stopErr != nil {
			fmt.Println(stopErr)
		}
	}()

	edit := "log:\n  level: debug\ndb:\n  host: db2.internal\n  max_conns: 40\n"
	err = os.WriteFile(path, []byte(edit), 0o600)
	if err != nil {
		fmt.Println(err)
		return
	}
	result, err := reloader.Reload(ctx)
	if err != nil {
		fmt.Println("reload:", err)
		return
	}
	var pending []string
	for _, ch := range result.Snapshot.PendingRestart {
		pending = append(pending, ch.Key)
	}
	fmt.Println(logLevel.Level(), pool.maxConns.Load(), pending)

	// Output:
	// DEBUG 40 [db.host]
}

// ExampleWithTags routes by declared reload classes: a broad db
// applier gets the live max_conns change, and the host waits for a restart.
func ExampleWithTags() {
	type Database struct {
		Host     string `config:"host" reload:"restart"`
		MaxConns int    `config:"max_conns" reload:"live"`
	}
	type AppConfig struct {
		DB Database `config:"db"`
	}
	path, cleanup := tempFile("config.yaml", "db:\n  host: db1.internal\n  max_conns: 10\n")
	defer cleanup()
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler) // a service passes its own

	var applied []string
	loader := config.NewLoader[AppConfig](config.WithFile(path))
	reloader, err := reload.New(ctx, loader, logger,
		reload.WithTags(),
		reload.WithApplier(reload.Applier[AppConfig]{
			Name:     "database",
			Prefixes: []string{"db"},
			Apply: func(_ context.Context, ev reload.ApplyEvent[AppConfig]) (reload.ApplyResult, error) {
				for _, ch := range ev.Changes {
					applied = append(applied, ch.Key)
				}
				return reload.ApplyResult{}, nil
			},
		}),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() {
		stopErr := reloader.Stop(ctx)
		if stopErr != nil {
			fmt.Println(stopErr)
		}
	}()

	err = os.WriteFile(path, []byte("db:\n  host: db2.internal\n  max_conns: 40\n"), 0o600)
	if err != nil {
		fmt.Println(err)
		return
	}
	result, err := reloader.Reload(ctx)
	if err != nil {
		fmt.Println("reload:", err)
		return
	}
	var pending []string
	for _, ch := range result.Snapshot.PendingRestart {
		pending = append(pending, ch.Key)
	}
	fmt.Println("applied:", applied, "pending restart:", pending)

	// Output:
	// applied: [db.max_conns] pending restart: [db.host]
}

// Example_reloadEndpoint mounts a manual reload and a status endpoint on an
// HTTP mux. A published reload answers with its result, applier outcomes
// included; a refused one with its error. Put authentication in front of
// both.
func Example_reloadEndpoint() {
	type AppConfig struct {
		Port   int    `config:"port" default:"8080" validate:"min=1"`
		APIKey string `config:"api_key"`
	}
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler)      // a service passes its own
	settings := map[string]any{"api_key": "k-1"} // stands in for a settings table
	source, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		return settings, nil
	}, ".")
	if err != nil {
		fmt.Println(err)
		return
	}
	loader := config.NewLoader[AppConfig](config.WithBaseProvider(source, nil))
	reloader, err := reload.New(ctx, loader, logger)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	defer func() {
		stopErr := reloader.Stop(ctx)
		if stopErr != nil {
			fmt.Println(stopErr)
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /admin/config/reload", func(w http.ResponseWriter, r *http.Request) {
		result, reloadErr := reloader.Reload(r.Context())
		switch {
		case result != nil: // published; an ApplyError's outcome is in result.Applied
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(result) // the client went away; nothing to do
		case errors.Is(reloadErr, reload.ErrInProgress):
			http.Error(w, reloadErr.Error(), http.StatusConflict)
		case errors.Is(reloadErr, reload.ErrStopped):
			http.Error(w, reloadErr.Error(), http.StatusServiceUnavailable)
		default:
			http.Error(w, reloadErr.Error(), http.StatusUnprocessableEntity)
		}
	})
	mux.HandleFunc("GET /admin/config/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reloader.Snapshot()) // generation, stats, appliers, pending restarts
	})

	settings = map[string]any{"port": 9090, "api_key": "k-2"}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/config/reload", nil))
	var published struct {
		Snapshot struct {
			Generation uint64 `json:"generation"`
		} `json:"snapshot"`
		Changes []config.Change `json:"changes"`
	}
	err = json.Unmarshal(rec.Body.Bytes(), &published)
	if err != nil {
		fmt.Println(err)
		return
	}
	var changed []string
	for _, ch := range published.Changes {
		changed = append(changed, ch.Key)
	}
	fmt.Println(rec.Code, "generation", published.Snapshot.Generation, "changed", changed)

	settings = map[string]any{"port": 0}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/config/reload", nil))
	fmt.Print(rec.Code, " ", rec.Body.String())

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/admin/config/status", nil))
	var status struct {
		Generation uint64 `json:"generation"`
		Stats      struct {
			Failures uint64 `json:"failures"`
		} `json:"stats"`
	}
	err = json.Unmarshal(rec.Body.Bytes(), &status)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(rec.Code, "generation", status.Generation, "failures", status.Stats.Failures)

	// Output:
	// 200 generation 2 changed [port api_key]
	// 422 config reload: config validation: port(min=1)
	// 200 generation 2 failures 1
}
