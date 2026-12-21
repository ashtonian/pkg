package config_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/ashtonian/pkg/config"
)

// The examples in this file are the code the guides in docs/ quote: every Go
// block there is a run of whole lines from this file or example_test.go.

// exampleLogger writes JSON to standard output without the time, so an
// example's output is the same on every run.
func exampleLogger() *slog.Logger {
	dropTime := func(groups []string, attr slog.Attr) slog.Attr {
		if len(groups) == 0 && attr.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return attr
	}
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{ReplaceAttr: dropTime})
	logger := slog.New(handler)
	return logger
}

// Example_overview loads the overview's schema: a variable sets the pool
// size, a fetch for the secret store fills the password, printing withholds
// it, and a file setting max_conns: 0 fails naming db.max_conns.
func Example_overview() {
	type DBConfig struct {
		Host     string `koanf:"host" default:"localhost" desc:"Database host"`
		MaxConns int    `koanf:"max_conns" default:"25" validate:"min=1,max=500" desc:"Connection pool size"`
		Password string `koanf:"password" validate:"required" secret:"prod/db#password" desc:"Database password"`
	}

	type AppConfig struct {
		DB DBConfig `koanf:"db"`
	}

	fetch := func(context.Context, string) (string, error) {
		secret := `{"password":"s3cr3t"}` // what the store holds under prod/db
		return secret, nil
	}
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx,
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_DB_MAX_CONNS=50"}
			return environ
		}),
		config.WithSecretPopulator(config.SecretsFrom(fetch)),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	err = config.PrintRedacted(cfg, config.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println("print:", err)
	}

	path, cleanup := tempFile("config.yaml", "db:\n  max_conns: 0\n")
	defer cleanup()
	_, err = config.Load[AppConfig](ctx, config.WithFile(path), config.WithSecretPopulator(config.SecretsFrom(fetch)))
	fmt.Println(err)

	// Output:
	// FIELD         VALUE       TYPE
	// ------------------------------------------
	// db.host       localhost   string
	// db.max_conns  50          int
	// db.password   [REDACTED]  string
	// validating config: configuration validation failed: db.max_conns(min=1)
}

// ExampleSecretsFrom fills secret fields from a store: two members of one
// JSON secret, and an optional secret the store does not hold.
func ExampleSecretsFrom() {
	type DBConfig struct {
		Host     string `koanf:"host" default:"localhost"`
		User     string `koanf:"user" secret:"prod/db#username"`
		Password string `koanf:"password" secret:"prod/db#password"`
		APIKey   string `koanf:"api_key" secret:"prod/api-key,optional"`
	}
	type AppConfig struct {
		DB DBConfig `koanf:"db"`
	}

	// store stands in for a secret manager. It holds the database login as
	// one JSON secret, and no prod/api-key.
	store := map[string]string{"prod/db": `{"username":"app","password":"s3cr3t"}`}

	fetch := func(_ context.Context, ref string) (string, error) {
		value, ok := store[ref]
		if !ok {
			err := fmt.Errorf("%w: %s", config.ErrSecretNotFound, ref)
			return "", err
		}
		return value, nil
	}
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx, config.WithSecretPopulator(config.SecretsFrom(fetch)))
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	fmt.Printf("user=%s password set=%t api key set=%t\n", cfg.DB.User, cfg.DB.Password != "", cfg.DB.APIKey != "")
	err = config.PrintRedacted(cfg, config.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println("print:", err)
	}

	// Output:
	// user=app password set=true api key set=false
	// FIELD        VALUE       TYPE
	// -----------------------------------------
	// db.host      localhost   string
	// db.user      [REDACTED]  string
	// db.password  [REDACTED]  string
	// db.api_key   [REDACTED]  string
}

// ExampleFieldsChecked describes a config's settings without loading it.
func ExampleFieldsChecked() {
	type Settings struct {
		Port int `koanf:"port" default:"8080" desc:"HTTP port"`
	}
	fields, err := config.FieldsChecked[Settings]()
	if err != nil {
		fmt.Println(err)
		return
	}
	defaultText, _ := fields[0].Tag.Lookup("default")
	fmt.Println(fields[0].Path, fields[0].Type, defaultText)

	// Output:
	// port int 8080
}

// ExampleDecode runs a map already in hand through the load pipeline:
// defaults beneath it, strict keys and validation.
func ExampleDecode() {
	type PluginConfig struct {
		Enabled bool          `koanf:"enabled" default:"true"`
		Timeout time.Duration `koanf:"timeout" default:"5s" validate:"min=1ms"`
	}
	ctx := context.Background()
	settings := map[string]any{ // a parsed document holding every plugin's block
		"audit": map[string]any{"timeout": "30s"},
	}

	block, ok := settings["audit"].(map[string]any)
	if !ok {
		block = map[string]any{} // no audit block: every field takes its default
	}
	plugin, err := config.Decode[PluginConfig](ctx, block)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(plugin.Enabled, plugin.Timeout)

	// Output:
	// true 30s
}

// ExampleNewReloaderFunc_koanf keeps a koanf loader of its own and takes
// the reload lifecycle alone.
func ExampleNewReloaderFunc_koanf() {
	type AppConfig struct {
		Rate int `koanf:"rate"`
	}
	path, cleanup := tempFile("config.yaml", "rate: 10\n")
	defer cleanup()
	ctx := context.Background()

	reloader, err := config.NewReloaderFunc(ctx, func(context.Context) (*AppConfig, error) {
		k := koanf.New(".")
		err := k.Load(file.Provider(path), yaml.Parser())
		if err != nil {
			return nil, err
		}
		cfg := new(AppConfig)
		err = k.Unmarshal("", cfg)
		if err != nil {
			return nil, err
		}
		if cfg.Rate < 1 {
			err = errors.New("rate must be at least 1")
			return nil, err // return only a complete, valid config
		}
		return cfg, nil
	}, config.WithWatchedFiles(path), config.WithFileWatch(0))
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
	fmt.Println("rate:", reloader.Config().Rate)

	// Output:
	// rate: 10
}

// ExampleWithEnviron loads in a test without touching the process
// environment: a file of its own and a fixed list of variables.
func ExampleWithEnviron() {
	type DBConfig struct {
		Host     string `koanf:"host" default:"localhost"`
		Password string `koanf:"password" validate:"required"`
	}
	type AppConfig struct {
		Port int      `koanf:"port" default:"8080"`
		DB   DBConfig `koanf:"db"`
	}
	path, cleanup := tempFile("config.yaml", "port: 9090\n")
	defer cleanup()
	ctx := context.Background()

	cfg, err := config.Load[AppConfig](ctx,
		config.WithFile(path),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_DB_PASSWORD=test"}
			return environ
		}),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	fmt.Println(cfg.Port, cfg.DB.Password)

	// Output:
	// 9090 test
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
		Rate int `koanf:"rate" default:"10" validate:"min=1"`
	}
	path, cleanup := tempFile("config.yaml", "rate: 20\n")
	defer cleanup()
	logger := slog.New(slog.DiscardHandler)
	reloadFailures := &failureCounter{}

	serve := func(ctx context.Context) error {
		reloader, err := config.NewReloader[AppConfig](ctx,
			[]config.Option{
				config.WithFile(path),
				config.WithEnvPrefix("APP"),
				config.WithLogger(logger),
			},
			config.WithFileWatch(0), // 0: the default 500ms debounce
			config.WithSignalReload(syscall.SIGHUP),
			config.WithOnReloadError(func(trigger string, _ error) {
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
		Level string `koanf:"level" default:"info"`
	}
	type DBConfig struct {
		Host     string `koanf:"host" default:"localhost"`
		MaxConns int    `koanf:"max_conns" default:"10"`
	}
	type AppConfig struct {
		Log LogConfig `koanf:"log"`
		DB  DBConfig  `koanf:"db"`
	}
	path, cleanup := tempFile("config.yaml", "db:\n  max_conns: 10\n")
	defer cleanup()
	pool := &connPool{}
	loadOpts := []config.Option{config.WithFile(path)}
	ctx := context.Background()

	logLevel := new(slog.LevelVar)
	reloader, err := config.NewReloader[AppConfig](ctx, loadOpts,
		config.WithFileWatch(0),
		config.WithApplier(config.Applier[AppConfig]{
			Name:     "logging",
			Prefixes: []string{"log.level"},
			Apply: func(_ context.Context, ev config.ApplyEvent[AppConfig]) (config.ApplyResult, error) {
				err := logLevel.UnmarshalText([]byte(ev.Desired.Log.Level))
				return config.ApplyResult{}, err
			},
		}),
		config.WithApplier(config.Applier[AppConfig]{
			Name:     "database",
			Prefixes: []string{"db"},
			Apply: func(_ context.Context, ev config.ApplyEvent[AppConfig]) (config.ApplyResult, error) {
				var restart []string
				for _, ch := range ev.Changes {
					if ch.Key == "db.host" {
						restart = append(restart, ch.Key) // a new host needs a new pool
					}
				}
				pool.SetMaxConns(ev.Desired.DB.MaxConns) // idempotent: a retry may repeat it
				result := config.ApplyResult{RestartKeys: restart}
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

// ExampleWithReloadTags routes by declared reload classes: a broad db
// applier gets the live max_conns change, and the host waits for a restart.
func ExampleWithReloadTags() {
	type Database struct {
		Host     string `koanf:"host" reload:"restart"`
		MaxConns int    `koanf:"max_conns" reload:"live"`
	}
	type AppConfig struct {
		DB Database `koanf:"db"`
	}
	path, cleanup := tempFile("config.yaml", "db:\n  host: db1.internal\n  max_conns: 10\n")
	defer cleanup()
	ctx := context.Background()

	var applied []string
	reloader, err := config.NewReloader[AppConfig](ctx, []config.Option{config.WithFile(path)},
		config.WithReloadTags(),
		config.WithApplier(config.Applier[AppConfig]{
			Name:     "database",
			Prefixes: []string{"db"},
			Apply: func(_ context.Context, ev config.ApplyEvent[AppConfig]) (config.ApplyResult, error) {
				for _, ch := range ev.Changes {
					applied = append(applied, ch.Key)
				}
				return config.ApplyResult{}, nil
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
		Port   int    `koanf:"port" default:"8080" validate:"min=1"`
		APIKey string `koanf:"api_key"`
	}
	ctx := context.Background()
	settings := map[string]any{"api_key": "k-1"} // stands in for a settings table
	source, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		return settings, nil
	}, ".")
	if err != nil {
		fmt.Println(err)
		return
	}
	reloader, err := config.NewReloader[AppConfig](ctx, []config.Option{config.WithBaseProvider(source, nil)})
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
		case errors.Is(reloadErr, config.ErrReloadInProgress):
			http.Error(w, reloadErr.Error(), http.StatusConflict)
		case errors.Is(reloadErr, config.ErrReloaderStopped):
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
	// 422 configuration reload failed: validating config: configuration validation failed: port(min=1)
	// 200 generation 2 failures 1
}

// Column is read by this package and by another library that reads the
// defaults tag.
type Column struct {
	Name string `koanf:"name" defaults:"id"` // read by another library
}

func (Column) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

// ExampleForeignTagDeclarer loads a struct whose tags carry a key another
// library reads, which the misspelt-tag check would otherwise refuse.
func ExampleForeignTagDeclarer() {
	type Table struct {
		Columns []Column `koanf:"columns"`
	}
	ctx := context.Background()
	table, err := config.Decode[Table](ctx, map[string]any{"columns": []any{map[string]any{"name": "email"}}})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(table.Columns[0].Name)

	// Output:
	// email
}

// RedisConfig is one type at two paths, each with its own defaults.
type RedisConfig struct {
	PoolSize int           `koanf:"pool_size" default:"10"`
	TTL      time.Duration `koanf:"ttl" default:"5m"`
}

type Caches struct {
	Sessions RedisConfig `koanf:"sessions"`
	Queries  RedisConfig `koanf:"queries"`
}

// Query results churn: a bigger pool and a shorter TTL than sessions.
func (c *Caches) SetDefaults() {
	c.Queries.PoolSize = 50
	c.Queries.TTL = 30 * time.Second
}

// ExampleDefaulter sets defaults in code where a tag cannot say them: one
// type at two paths, and a source still overriding both.
func ExampleDefaulter() {
	ctx := context.Background()
	caches, err := config.Load[Caches](ctx, config.WithDefaults(map[string]any{"sessions.ttl": "1h"}))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(caches.Sessions.PoolSize, caches.Sessions.TTL, caches.Queries.PoolSize, caches.Queries.TTL)

	// Output:
	// 10 1h0m0s 50 30s
}

// QueueConfig is a section several programs embed; it sets its own defaults.
type QueueConfig struct {
	Channel string `koanf:"channel"`
	Topic   string `koanf:"topic"`
	Retries int    `koanf:"retries" default:"3"`
}

func (q *QueueConfig) SetDefaults() {
	q.Channel = "default"
	q.Topic = "events"
}

type Broker struct {
	Host string `koanf:"host"`
	User string `koanf:"user" default:"guest"`
}

type Brokers struct {
	Primary   Broker `koanf:"primary"`
	Secondary Broker `koanf:"secondary"`
}

// Only the primary broker has a default host.
func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }

type Worker struct {
	Queue   QueueConfig `koanf:"queue"`
	Brokers Brokers     `koanf:"brokers"`
}

// The worker's own channel and topic; every other queue field keeps its tag.
func (w *Worker) SetDefaults() {
	w.Queue.Channel = "worker"
	w.Queue.Topic = "jobs"
}

// ExampleDefaulter_sections runs SetDefaults innermost first, so the program
// that embeds a section has the last word.
func ExampleDefaulter_sections() {
	ctx := context.Background()
	worker, err := config.Load[Worker](ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(worker.Queue.Channel, worker.Queue.Topic, worker.Queue.Retries)
	fmt.Printf("%q %q %s\n", worker.Brokers.Primary.Host, worker.Brokers.Secondary.Host, worker.Brokers.Primary.User)

	// Output:
	// worker jobs 3
	// "tcp://localhost:1883" "" guest
}

// ExampleWithUnknownKeys_log accepts input no field reads and logs it, keys
// and variables alike, with the field each most likely misspells.
func ExampleWithUnknownKeys_log() {
	type AppConfig struct {
		Server struct {
			Port int `koanf:"port" default:"8080"`
		} `koanf:"server"`
	}
	logger := exampleLogger()
	path, cleanup := tempFile("config.yaml", "server:\n  prot: 9000\n")
	defer cleanup()

	warnUnknown := config.WithUnknownKeys(func(ctx context.Context, unknown *config.UnknownKeysError) error {
		logger.WarnContext(ctx, "config input no field reads", slog.Any("error", unknown))
		return nil
	})
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx, config.WithFile(path), warnUnknown)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Server.Port)

	// Output:
	// {"level":"WARN","msg":"config input no field reads","error":"keys no field of config_test.AppConfig decodes: server.prot (did you mean server.port?)"}
	// 8080
}

// ExampleLoad_alias keeps a renamed key's former names working, and warns
// where a source still uses one.
func ExampleLoad_alias() {
	type DBConfig struct {
		MaxConns int `koanf:"max_conns" alias:"maxconns,max_connections"`
	}
	type AppConfig struct {
		DB DBConfig `koanf:"db"`
	}
	ctx := context.Background()
	deployed := map[string]any{"db": map[string]any{"maxconns": 40}} // a file not yet updated
	cfg, err := config.Load[AppConfig](ctx,
		config.WithBaseProvider(overrides(deployed), nil),
		config.WithLogger(exampleLogger()),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.DB.MaxConns)

	// Output:
	// {"level":"WARN","msg":"config keys set under a former name; rename them","keys":["db.maxconns (now db.max_conns) in base provider 0"]}
	// 40
}

// ExampleWithPostLoad derives a value inside the pipeline, so validation
// judges the normalized config.
func ExampleWithPostLoad() {
	type DBConfig struct {
		MaxConns int `koanf:"max_conns" validate:"min=1"`
	}
	type AppConfig struct {
		DB DBConfig `koanf:"db"`
	}
	normalize := config.WithPostLoad(func(_ context.Context, c *AppConfig) error {
		if c.DB.MaxConns == 0 {
			c.DB.MaxConns = 4 * runtime.NumCPU()
		}
		return nil
	})
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx, normalize)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.DB.MaxConns == 4*runtime.NumCPU())

	// Output:
	// true
}

type TLSConfig struct {
	Enabled  bool   `koanf:"enabled"`
	CertFile string `koanf:"cert_file"`
}

// ServerConfig has a rule no tag states.
type ServerConfig struct {
	TLS TLSConfig `koanf:"tls"`
}

func (c *ServerConfig) Validate() error {
	if c.TLS.Enabled && c.TLS.CertFile == "" {
		err := errors.New("tls.cert_file is required when tls.enabled is set")
		return err
	}
	return nil
}

// ExampleValidatable fails a load on a rule its Validate method states.
func ExampleValidatable() {
	ctx := context.Background()
	_, err := config.Load[ServerConfig](ctx, config.WithDefaults(map[string]any{"tls.enabled": true}))
	fmt.Println(errors.Is(err, config.ErrValidation), err)

	// Output:
	// true validating config: configuration validation failed: tls.cert_file is required when tls.enabled is set
}

// ExampleDecodeEdits judges a batch of edits together over one baseline:
// each edit alone breaks the rule that joins them, the batch does not.
func ExampleDecodeEdits() {
	type Limits struct {
		Min int `koanf:"min" default:"0"`
		Max int `koanf:"max" default:"10" validate:"gtefield=Min"`
	}
	type AppConfig struct {
		Limits Limits `koanf:"limits"`
	}
	ctx := context.Background()
	baseline, err := config.Load[AppConfig](ctx)
	if err != nil {
		fmt.Println(err)
		return
	}

	_, err = config.DecodeEdits(ctx, baseline, map[string]any{"limits.min": 12})
	fmt.Println(errors.Is(err, config.ErrValidation))

	candidate, err := config.DecodeEdits(ctx, baseline, map[string]any{
		"limits.min": 12,
		"limits.max": 20,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(candidate.Limits.Min, candidate.Limits.Max)

	// Output:
	// true
	// 12 20
}

// ExampleWithInvalidEntries withholds a stored row that does not decode and
// keeps what the sources beneath it set.
func ExampleWithInvalidEntries() {
	type AppConfig struct {
		Port    int           `koanf:"port" default:"8080"`
		Timeout time.Duration `koanf:"timeout" default:"5s"`
	}
	rows := map[string]any{"port": 9090, "timeout": "soon"} // stands in for a settings table
	store, err := config.NewMapProvider(func(context.Context) (map[string]any, error) {
		return rows, nil
	}, ".")
	if err != nil {
		fmt.Println(err)
		return
	}
	logger := exampleLogger()
	ctx := context.Background()

	reportRejected := func(ctx context.Context, rejected []config.KeyError) error {
		for _, r := range rejected {
			logger.WarnContext(ctx, "stored setting withheld", slog.String("key", r.Key), slog.Any("error", r.Err))
		}
		return nil
	}
	settings := config.WithBaseProvider(store, nil, config.WithInvalidEntries(reportRejected))

	cfg, err := config.Load[AppConfig](ctx, settings)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Port, cfg.Timeout)

	// Output:
	// {"level":"WARN","msg":"stored setting withheld","key":"timeout","error":"configuration validation failed: 'timeout' time: invalid duration"}
	// 9090 5s
}

// ExampleWithOverrideEntries loads stored settings keyed as CanonicalKey
// spells them, and logs the stored keys no field reads instead of failing.
func ExampleWithOverrideEntries() {
	type Pool struct {
		Host string `koanf:"host"`
	}
	type AppConfig struct {
		Names map[string]string `koanf:"names"`
		Pool  []Pool            `koanf:"pool"`
	}
	logger := exampleLogger()
	path, cleanup := tempFile("config.yaml", "pool:\n  - host: a.internal\n")
	defer cleanup()
	ctx := context.Background()

	logUnknown := config.WithUnknownEntries(func(ctx context.Context, unknown []config.UnknownKey) error {
		logger.WarnContext(ctx, "stored settings no field reads", slog.Any("keys", unknown))
		return nil
	})

	loadSettings := func(context.Context) (map[string]any, error) { // a settings table
		rows := map[string]any{ // keys as CanonicalKey spells them
			`names["a.b"]`:   "dotted",
			"pool[1].host":   "b.internal",
			"retired_option": true,
		}
		return rows, nil
	}
	cfg, err := config.Load[AppConfig](ctx,
		config.WithFile(path),
		config.WithOverrideEntries(loadSettings, logUnknown),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Names["a.b"], cfg.Pool[0].Host, cfg.Pool[1].Host)

	// Output:
	// {"level":"WARN","msg":"stored settings no field reads","keys":[{"key":"retired_option"}]}
	// dotted a.internal b.internal
}

// ExampleLoad_jsonVariable takes a list of structs from one variable, as
// JSON, each element checked and defaulted like any other.
func ExampleLoad_jsonVariable() {
	type Route struct {
		Path    string        `koanf:"path"`
		Timeout time.Duration `koanf:"timeout" default:"30s"`
	}

	type AppConfig struct {
		Routes []Route `koanf:"routes" format:"json"`
	}
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx,
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{`APP_ROUTES=[{"path":"/api","timeout":"10s"},{"path":"/health"}]`}
			return environ
		}),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, route := range cfg.Routes {
		fmt.Println(route.Path, route.Timeout)
	}

	// Output:
	// /api 10s
	// /health 30s
}

// ExampleWithVariablesOf claims another service's variables in a shared
// environment, so a strict worker does not report them as unknown.
func ExampleWithVariablesOf() {
	type APIConfig struct {
		Port int `koanf:"port" default:"8080"`
	}
	type WorkerConfig struct {
		Concurrency int `koanf:"concurrency" default:"4"`
	}
	failUnknown := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
		return unknown
	})
	environ := func() []string {
		environ := []string{"APP_WORKER_CONCURRENCY=8", "APP_API_PORT=9090", "APP_PORT=7070"}
		return environ
	}
	ctx := context.Background()

	_, err := config.Load[WorkerConfig](ctx, config.WithEnvPrefixes("APP_WORKER", "APP"), config.WithEnviron(environ), failUnknown)
	fmt.Println(err)

	cfg, err := config.Load[WorkerConfig](ctx,
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(environ),
		config.WithVariablesOf[APIConfig]("APP_API", "APP"), // the api service's
		failUnknown,
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Concurrency)

	// Output:
	// unmarshaling config: configuration validation failed: environment variables no field of config_test.WorkerConfig reads: APP_API_PORT, APP_PORT
	// 8
}

// ExampleLoad_envref claims the variables a field names, so a strict load
// does not report the application's own variables as unknown.
func ExampleLoad_envref() {
	type DBConfig struct {
		PasswordEnv string   `koanf:"password_env" envref:"true"`
		FallbackEnv []string `koanf:"fallback_env" envref:"true"`
	}
	type AppConfig struct {
		DB DBConfig `koanf:"db"`
	}
	failUnknown := config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
		return unknown
	})
	ctx := context.Background()
	cfg, err := config.Load[AppConfig](ctx,
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{
				"APP_DB_PASSWORD_ENV=APP_DB_SECRET",
				"APP_DB_FALLBACK_ENV=APP_DB_OLD_SECRET",
				"APP_DB_SECRET=s3cr3t", // read by the application, not by a key
				"APP_DB_OLD_SECRET=old",
			}
			return environ
		}),
		failUnknown,
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	names := slices.Concat([]string{cfg.DB.PasswordEnv}, cfg.DB.FallbackEnv)
	fmt.Println(strings.Join(names, ", "))

	// Output:
	// APP_DB_SECRET, APP_DB_OLD_SECRET
}

// ExamplePrintRedacted prints the effective config as JSON with each field's
// description, the password withheld.
func ExamplePrintRedacted() {
	type AppConfig struct {
		Port     int    `koanf:"port" desc:"HTTP port"`
		Password string `koanf:"password" desc:"Database password"`
	}
	cfg := &AppConfig{Port: 8080, Password: "s3cr3t"}
	err := config.PrintRedacted(cfg,
		config.WithFormat(config.FormatJSON),
		config.WithIncludeDescriptions(),
		config.WithWriter(os.Stdout),
	)
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// {
	//   "password": {
	//     "value": "[REDACTED]",
	//     "type": "string",
	//     "description": "Database password"
	//   },
	//   "port": {
	//     "value": "8080",
	//     "type": "int",
	//     "description": "HTTP port"
	//   }
	// }
}

// ExampleJSONSchema writes the schema an editor validates a config file
// against.
func ExampleJSONSchema() {
	type AppConfig struct {
		Port int `koanf:"port" default:"8080" validate:"min=1,max=65535" desc:"HTTP port"`
	}
	schema, err := config.JSONSchema[AppConfig]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(schema))

	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "additionalProperties": false,
	//   "properties": {
	//     "port": {
	//       "default": 8080,
	//       "description": "HTTP port",
	//       "maximum": 65535,
	//       "minimum": 1,
	//       "type": "integer",
	//       "x-config-validation": [
	//         "min",
	//         "max"
	//       ],
	//       "x-reload": "restart"
	//     }
	//   },
	//   "title": "config_test.AppConfig",
	//   "type": "object"
	// }
}

// ExampleDecodeKey checks one stored setting against the schema and its
// defaults, with no source read, and spells its key the one way for storage.
func ExampleDecodeKey() {
	type Limits struct {
		Max int `koanf:"max" default:"10" validate:"min=1"`
	}
	type AppConfig struct {
		Limits Limits `koanf:"limits"`
	}
	ctx := context.Background()

	key, err := config.CanonicalKey[AppConfig]("Limits.MAX")
	if err != nil {
		fmt.Println(err)
		return
	}
	cfg, err := config.DecodeKey[AppConfig](ctx, key, 300)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(key, cfg.Limits.Max)

	err = config.CheckKey[AppConfig](ctx, key, 0)
	fmt.Println(errors.Is(err, config.ErrValidation))

	_, err = config.CanonicalKey[AppConfig]("limits.mx")
	fmt.Println(err)

	// Output:
	// limits.max 300
	// true
	// config: unknown key limits.mx
}

// ServeConfig and WorkerConfig are two commands' configs, read from one
// shared file.
type ServeConfig struct {
	ListenAddr string `koanf:"listen_addr" default:":8080"`
	DB         struct {
		Host string `koanf:"host" default:"localhost"`
	} `koanf:"db"`
}

type WorkerConfig struct {
	QueueURL string `koanf:"queue_url"`
	DB       struct {
		Host string `koanf:"host" default:"localhost"`
		Pool int    `koanf:"pool" default:"4"`
	} `koanf:"db"`
}

// ExampleWithKeysOf loads the serve command's config from a file it shares
// with the worker: the worker's keys are claimed, and a key neither reads
// still fails the load.
func ExampleWithKeysOf() {
	path, cleanup := tempFile("shared.yaml", "listen_addr: \":9090\"\nqueue_url: amqp://queue\ndb:\n  host: db.internal\n  pool: 8\n")
	defer cleanup()

	cfg, err := config.Load[ServeConfig](context.Background(),
		config.WithFile(path),
		config.WithKeysOf[WorkerConfig](),
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.ListenAddr, cfg.DB.Host)

	typo, cleanupTypo := tempFile("typo.yaml", "listen_adr: \":9090\"\nqueue_url: amqp://queue\n")
	defer cleanupTypo()
	_, err = config.Load[ServeConfig](context.Background(),
		config.WithFile(typo),
		config.WithKeysOf[WorkerConfig](),
	)
	fmt.Println(err)

	// Output:
	// :9090 db.internal
	// unmarshaling config: configuration validation failed: keys no field of config_test.ServeConfig decodes: listen_adr (did you mean listen_addr?)
}
