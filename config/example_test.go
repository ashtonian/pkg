package config_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
)

// tempFile writes content to a file in a new temporary directory and
// returns its path and a cleanup function.
func tempFile(name, content string) (string, func()) {
	dir, err := os.MkdirTemp("", "config-example")
	if err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(dir, name)
	err = os.WriteFile(path, []byte(content), 0o600)
	if err != nil {
		log.Fatal(err)
	}
	fn := func() { _ = os.RemoveAll(dir) }
	return path, fn
}

// Example mirrors the README Quick Start: struct-tag defaults, a file and
// APP_* environment variables, then the result printed with the password
// redacted. The example supplies its own file and environment, so its output
// does not depend on where it runs.
func Example() {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost"`
		MaxConns int    `config:"max_conns" default:"25" validate:"min=1"`
		Password string `config:"password" default:"hunter2"`
	}
	type AppConfig struct {
		Port    int           `config:"port" default:"8080" validate:"min=1,max=65535"`
		Timeout time.Duration `config:"timeout" default:"30s"`
		DB      DBConfig      `config:"db"`
	}

	file, cleanup := tempFile("config.yaml", "db:\n  host: db.internal\n")
	defer cleanup()

	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithFile(file),       // optional: skipped when absent
		config.WithEnvPrefix("APP"), // APP_PORT, APP_DB_MAX_CONNS, ...
		config.WithEnviron(func() []string {
			environ := []string{"APP_DB_MAX_CONNS=50"}
			return environ
		}),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println("print:", err)
	}

	// Output:
	// FIELD         VALUE        TYPE
	// -------------------------------------------
	// port          8080         int
	// timeout       30s          time.Duration
	// db.host       db.internal  string
	// db.max_conns  50           int
	// db.password   [REDACTED]   string
}

// ExampleLoad_layers shows every source at its layer: a struct-tag default,
// a programmatic default, a file, an environment variable and an override,
// each winning over the ones below it.
func ExampleLoad_layers() {
	type AppConfig struct {
		Region   string   `config:"region" default:"us-east-1"`
		LogLevel string   `config:"log_level" default:"info"`
		Replicas int      `config:"replicas" default:"1"`
		Tags     []string `config:"tags"`
		Debug    bool     `config:"debug"`
	}

	file, cleanup := tempFile("config.yaml", "replicas: 3\ntags: [web, api]\n")
	defer cleanup()

	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithDefaults(map[string]any{"log_level": "warn"}),
		config.WithFile(file),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_REPLICAS=5", "APP_TAGS=web,api,grpc"}
			return environ
		}),
		config.WithOverrideProvider(overrides{"debug": true}, nil),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	fmt.Printf("region=%s log_level=%s replicas=%d tags=%v debug=%v\n",
		cfg.Region, cfg.LogLevel, cfg.Replicas, cfg.Tags, cfg.Debug)

	// Output:
	// region=us-east-1 log_level=warn replicas=5 tags=[web api grpc] debug=true
}

// ExampleWithEnvPrefixes runs one service of a binary that hosts several:
// APP_* is the layer every service reads, APP_WORKER_* the worker's own,
// which wins key by key. The usage table lists both in the order the load
// reads them.
func ExampleWithEnvPrefixes() {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost" desc:"Database host"`
		MaxConns int    `config:"max_conns" default:"10" desc:"Pool size"`
	}
	type WorkerConfig struct {
		DB          DBConfig `config:"db"`
		Concurrency int      `config:"concurrency" default:"4" desc:"Jobs run at once"`
	}
	environ := []string{
		"APP_DB_HOST=db.internal", // every service
		"APP_DB_MAX_CONNS=20",
		"APP_WORKER_DB_MAX_CONNS=50", // the worker only
		"APP_WORKER_CONCURRENCY=16",
	}

	cfg, err := config.Load[WorkerConfig](context.Background(),
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(func() []string { return environ }),
	)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	fmt.Printf("host=%s max_conns=%d concurrency=%d\n\n", cfg.DB.Host, cfg.DB.MaxConns, cfg.Concurrency)

	err = inspect.PrintUsage[WorkerConfig]("APP_WORKER", inspect.WithFallbackEnvPrefixes("APP"), inspect.WithWriter(os.Stdout))
	if err != nil {
		fmt.Println(err)
	}

	// Output:
	// host=db.internal max_conns=50 concurrency=16
	//
	// KEY           ENV                                        TYPE    DEFAULT    DESCRIPTION
	// db.host       APP_WORKER_DB_HOST, APP_DB_HOST            string  localhost  Database host
	// db.max_conns  APP_WORKER_DB_MAX_CONNS, APP_DB_MAX_CONNS  int     10         Pool size
	// concurrency   APP_WORKER_CONCURRENCY, APP_CONCURRENCY    int     4          Jobs run at once
}

// overrides is a Provider over a fixed map — the shape kongprovider
// gives CLI flags.
type overrides map[string]any

func (o overrides) Read() (map[string]any, error) { return o, nil }
func (overrides) ReadBytes() ([]byte, error) {
	err := errors.New("overrides: use Read")
	return nil, err
}

// ExampleLoad_errors shows the categories a failed load reports, and that a
// value meant for a sensitive field is never quoted.
func ExampleLoad_errors() {
	type AppConfig struct {
		Port     int       `config:"port" validate:"min=1"`
		Rotation time.Time `config:"rotation" sensitive:"true"`
	}
	ctx := context.Background()

	_, err := config.Load[AppConfig](ctx, config.WithDefaults(map[string]any{"port": 0}))
	fmt.Println(errors.Is(err, config.ErrValidation), err)

	_, err = config.Load[AppConfig](ctx, config.WithRequiredFile("/nonexistent/config.yaml"))
	fmt.Println(errors.Is(err, config.ErrFileRead), errors.Is(err, os.ErrNotExist))

	_, err = config.Load[AppConfig](ctx, config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_ROTATION=s3cr3t-not-a-time"}
			return environ
		}))
	fmt.Println(errors.Is(err, config.ErrValidation), err)

	file, cleanup := tempFile("config.yaml", "port: 8080\nrotation: [s3cr3t\n")
	defer cleanup()
	_, err = config.Load[AppConfig](ctx, config.WithFile(file))
	var pe *config.ParseError
	fmt.Println(errors.Is(err, config.ErrFileParse), errors.As(err, &pe), pe.Line > 0)

	// Output:
	// true config validation: port(min=1)
	// true true
	// true config validation: decoding failed due to the following error(s):
	//
	// 'rotation' cannot be decoded into time.Time (the value is sensitive and not shown)
	// true true true
}

// ExampleWithDecodeHook keeps reading files that write a duration as a number
// of seconds, which a load otherwise refuses for having no unit.
func ExampleWithDecodeHook() {
	type AppConfig struct {
		Timeout time.Duration `config:"timeout"`
	}
	file, cleanup := tempFile("config.yaml", "timeout: 45\n")
	defer cleanup()

	seconds := func(_, to reflect.Type, data any) (any, error) {
		fillsDuration := to == reflect.TypeFor[time.Duration]()
		n, isInt := data.(int)
		if !fillsDuration || !isInt {
			return data, nil
		}
		timeout := time.Duration(n) * time.Second
		return timeout, nil
	}
	cfg, err := config.Load[AppConfig](context.Background(), config.WithFile(file), config.WithDecodeHook(seconds))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Timeout)
	// Output: 45s
}

// ExampleWithAllowUnknownKeys shows a typo in a config file failing the load
// instead of leaving the service on the default it meant to override, and
// the option that lets such a key through.
func ExampleWithAllowUnknownKeys() {
	type AppConfig struct {
		Server struct {
			Port int `config:"port" default:"8080"`
		} `config:"server"`
	}
	file, cleanup := tempFile("config.yaml", "server:\n  prot: 9000\n")
	defer cleanup()

	_, err := config.Load[AppConfig](context.Background(), config.WithFile(file))
	fmt.Println(errors.Is(err, config.ErrValidation), err)

	cfg, err := config.Load[AppConfig](context.Background(), config.WithFile(file), config.WithAllowUnknownKeys())
	fmt.Println(cfg.Server.Port, err)

	// Output:
	// true config validation: keys no field of config_test.AppConfig decodes: server.prot (did you mean server.port?)
	// 8080 <nil>
}

// ExampleWithUnknownKeys accepts input no field reads and reports it: a
// misspelled key in the file and a misspelled environment variable, each
// with what it most likely meant.
func ExampleWithUnknownKeys() {
	type AppConfig struct {
		Server struct {
			Port int `config:"port" default:"8080"`
		} `config:"server"`
	}
	file, cleanup := tempFile("config.yaml", "server:\n  prot: 9000\n")
	defer cleanup()

	cfg, err := config.Load[AppConfig](context.Background(),
		config.WithFile(file),
		config.WithEnvPrefix("APP"),
		config.WithEnviron(func() []string {
			environ := []string{"APP_SERVER_PROT=9000"}
			return environ
		}),
		config.WithUnknownKeys(func(_ context.Context, unknown *config.UnknownKeysError) error {
			for _, k := range unknown.Keys {
				fmt.Printf("warning: unknown key %s, did you mean %s?\n", k.Key, k.Suggestion)
			}
			for _, v := range unknown.Variables {
				fmt.Printf("warning: unknown variable %s, did you mean %s?\n", v.Key, v.Suggestion)
			}
			return nil
		}))
	fmt.Println(cfg.Server.Port, err)

	// Output:
	// warning: unknown key server.prot, did you mean server.port?
	// warning: unknown variable APP_SERVER_PROT, did you mean APP_SERVER_PORT?
	// 8080 <nil>
}

// ExampleLoader loads again when a file changed, on the caller's own terms.
// The edit to log_level changes nothing, because the environment holds it.
func ExampleLoader() {
	type AppConfig struct {
		LogLevel string `config:"log_level"`
		Rate     int    `config:"rate"`
	}
	file, cleanup := tempFile("config.yaml", "log_level: info\nrate: 10\n")
	defer cleanup()
	ctx := context.Background()
	environ := func() []string {
		environment := []string{"APP_LOG_LEVEL=warn"}
		return environment
	}

	loader := config.NewLoader[AppConfig](
		config.WithFile(file), config.WithEnvPrefix("APP"), config.WithEnviron(environ),
	)
	loaded, err := loader.Load(ctx)
	if err != nil {
		fmt.Println("load:", err)
		return
	}
	fmt.Println("rate", loaded.Snapshot.Config.Rate)

	_ = os.WriteFile(file, []byte("log_level: debug\nrate: 20\n"), 0o600)
	held, _ := loaded.FileDigest(file)
	data, _ := os.ReadFile(file)
	current := sha256.Sum256(data)
	if current != held {
		next, reloadErr := loaded.Reload(ctx)
		if reloadErr != nil {
			fmt.Println("reload:", reloadErr) // loaded is still good
			return
		}
		loaded = next
	}
	fmt.Println("rate", loaded.Snapshot.Config.Rate)
	for _, shadow := range loaded.ShadowedChanges {
		fmt.Println("no effect:", shadow.Key, "is held by", shadow.By)
	}

	// Output:
	// rate 10
	// rate 20
	// no effect: log_level is held by environment APP_LOG_LEVEL
}

// ExampleDiff lists what changed between two configs, keyed in the package's
// grammar; a credential's change is reported with its values redacted.
func ExampleDiff() {
	type Limits struct {
		Rate int `config:"rate"`
	}
	type AppConfig struct {
		Port     int               `config:"port"`
		Password string            `config:"password"`
		Tags     []string          `config:"tags"`
		Features map[string]Limits `config:"features"`
	}
	old := &AppConfig{Port: 8080, Password: "a", Tags: []string{"web"}, Features: map[string]Limits{"audit": {Rate: 10}}}
	next := &AppConfig{Port: 9090, Password: "b", Tags: []string{"web", "api"}, Features: map[string]Limits{"audit": {Rate: 20}, "export": {Rate: 1}}}

	changes, err := config.Diff(old, next)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, c := range changes {
		switch {
		case c.Structural:
			fmt.Printf("%s: added (%s)\n", c.Key, c.Field.Path)
		case !c.Old.Present:
			fmt.Printf("%s: + %s\n", c.Key, c.New.Text)
		default:
			fmt.Printf("%s: %s -> %s\n", c.Key, c.Old.Text, c.New.Text)
		}
	}

	// Output:
	// port: 8080 -> 9090
	// password: [REDACTED] -> [REDACTED]
	// tags[1]: + api
	// features["audit"].rate: 10 -> 20
	// features["export"]: added (features[*])
	// features["export"].rate: + 1
}

// ExampleClone changes a copy of a config that others are reading.
func ExampleClone() {
	type AppConfig struct {
		Port int
		Tags []string
	}
	published := &AppConfig{Port: 8080, Tags: []string{"web"}}

	mine := config.Clone(published)
	mine.Port = 9090
	mine.Tags[0] = "api"

	fmt.Println(published.Port, published.Tags)
	fmt.Println(mine.Port, mine.Tags)

	// Output:
	// 8080 [web]
	// 9090 [api]
}

func ExampleMatchFields() {
	type Settings struct {
		Port int `config:"port" desc:"HTTP port"`
	}
	cfg := Settings{Port: 8080}
	verbose := false
	fields, err := config.MatchFields(&cfg, []reflect.Value{
		reflect.ValueOf(&cfg.Port).Elem(),
		reflect.ValueOf(&verbose).Elem(),
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(fields[0].Path, fields[0].Tag.Get("desc"))
	fmt.Println(fields[1].Path == "")
	// Output:
	// port HTTP port
	// true
}

func ExampleMatchTargets() {
	type Settings struct {
		Port int `config:"port" desc:"HTTP port"`
	}
	serve, admin := Settings{Port: 8080}, Settings{Port: 9090}
	verbose := false
	// The targets of a whole CLI are indexed once, and each command's config
	// is matched against the index.
	index := config.IndexTargets([]reflect.Value{
		reflect.ValueOf(&verbose).Elem(),
		reflect.ValueOf(&serve.Port).Elem(),
		reflect.ValueOf(&admin.Port).Elem(),
	})
	for _, cfg := range []*Settings{&serve, &admin} {
		matches, err := config.MatchTargets(cfg, index)
		if err != nil {
			panic(err)
		}
		for _, match := range matches {
			fmt.Println(match.Target, match.Field.Path, match.Field.Tag.Get("desc"))
		}
	}
	// Output:
	// 1 port HTTP port
	// 2 port HTTP port
}

// The examples in this file are the code the guides in docs/ quote: every Go
// block there is a run of whole lines from this file, example_test.go or
// reload/example_test.go.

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
		Host     string `config:"host" default:"localhost" desc:"Database host"`
		MaxConns int    `config:"max_conns" default:"25" validate:"min=1,max=500" desc:"Connection pool size"`
		Password string `config:"password" validate:"required" secret:"prod/db#password" desc:"Database password"`
	}

	type AppConfig struct {
		DB DBConfig `config:"db"`
	}

	fetch := func(context.Context, string) (string, error) {
		return `{"password":"s3cr3t"}`, nil // what the store holds under prod/db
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
	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stdout))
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
	// config validation: db.max_conns(min=1)
}

// ExampleSecretsFrom fills secret fields from a store: two members of one
// JSON secret, and an optional secret the store does not hold.
func ExampleSecretsFrom() {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost"`
		User     string `config:"user" secret:"prod/db#username"`
		Password string `config:"password" secret:"prod/db#password"`
		APIKey   string `config:"api_key" secret:"prod/api-key,optional"`
	}
	type AppConfig struct {
		DB DBConfig `config:"db"`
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
	err = inspect.PrintRedacted(cfg, inspect.WithWriter(os.Stdout))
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
		Port int `config:"port" default:"8080" desc:"HTTP port"`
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
		Enabled bool          `config:"enabled" default:"true"`
		Timeout time.Duration `config:"timeout" default:"5s" validate:"min=1ms"`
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

// ExampleWithEnviron loads in a test without touching the process
// environment: a file of its own and a fixed list of variables.
func ExampleWithEnviron() {
	type DBConfig struct {
		Host     string `config:"host" default:"localhost"`
		Password string `config:"password" validate:"required"`
	}
	type AppConfig struct {
		Port int      `config:"port" default:"8080"`
		DB   DBConfig `config:"db"`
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

// Column is read by this package and by another library that reads the
// defaults tag.
type Column struct {
	Name string `config:"name" defaults:"id"` // read by another library
}

func (Column) ForeignTagKeys() []string {
	keys := []string{"defaults"}
	return keys
}

// ExampleForeignTagDeclarer loads a struct whose tags carry a key another
// library reads, which the misspelt-tag check would otherwise refuse.
func ExampleForeignTagDeclarer() {
	type Table struct {
		Columns []Column `config:"columns"`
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
	PoolSize int           `config:"pool_size" default:"10"`
	TTL      time.Duration `config:"ttl" default:"5m"`
}

type Caches struct {
	Sessions RedisConfig `config:"sessions"`
	Queries  RedisConfig `config:"queries"`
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
	Channel string `config:"channel"`
	Topic   string `config:"topic"`
	Retries int    `config:"retries" default:"3"`
}

func (q *QueueConfig) SetDefaults() {
	q.Channel = "default"
	q.Topic = "events"
}

type Broker struct {
	Host string `config:"host"`
	User string `config:"user" default:"guest"`
}

type Brokers struct {
	Primary   Broker `config:"primary"`
	Secondary Broker `config:"secondary"`
}

// Only the primary broker has a default host.
func (b *Brokers) SetDefaults() { b.Primary.Host = "tcp://localhost:1883" }

type Worker struct {
	Queue   QueueConfig `config:"queue"`
	Brokers Brokers     `config:"brokers"`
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
			Port int `config:"port" default:"8080"`
		} `config:"server"`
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
		MaxConns int `config:"max_conns" alias:"maxconns,max_connections"`
	}
	type AppConfig struct {
		DB DBConfig `config:"db"`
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
		MaxConns int `config:"max_conns" validate:"min=1"`
	}
	type AppConfig struct {
		DB DBConfig `config:"db"`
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

// TLSConfig has a rule no tag states.
type TLSConfig struct {
	Enabled  bool   `config:"enabled"`
	CertFile string `config:"cert_file"`
}

func (c *TLSConfig) Validate() error {
	if c.Enabled && c.CertFile == "" {
		err := errors.New("cert_file is required when enabled is set")
		return err
	}
	return nil
}

type ServerConfig struct {
	TLS TLSConfig `config:"tls"`
}

// ExampleValidatable fails a load on a rule a section's Validate method states.
func ExampleValidatable() {
	ctx := context.Background()
	_, err := config.Load[ServerConfig](ctx, config.WithDefaults(map[string]any{"tls.enabled": true}))
	fmt.Println(errors.Is(err, config.ErrValidation), err)

	// Output:
	// true config validation: tls: cert_file is required when enabled is set
}

// ExampleDecodeEdits judges a batch of edits together over one baseline:
// each edit alone breaks the rule that joins them, the batch does not.
func ExampleDecodeEdits() {
	type Limits struct {
		Min int `config:"min" default:"0"`
		Max int `config:"max" default:"10" validate:"gtefield=Min"`
	}
	type AppConfig struct {
		Limits Limits `config:"limits"`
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
		Port    int           `config:"port" default:"8080"`
		Timeout time.Duration `config:"timeout" default:"5s"`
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
	// {"level":"WARN","msg":"stored setting withheld","key":"timeout","error":"config validation: 'timeout' time: invalid duration"}
	// 9090 5s
}

// ExampleWithOverrideEntries loads stored settings keyed as CanonicalKey
// spells them, and logs the stored keys no field reads instead of failing.
func ExampleWithOverrideEntries() {
	type Pool struct {
		Host string `config:"host"`
	}
	type AppConfig struct {
		Names map[string]string `config:"names"`
		Pool  []Pool            `config:"pool"`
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
		Path    string        `config:"path"`
		Timeout time.Duration `config:"timeout" default:"30s"`
	}

	type AppConfig struct {
		Routes []Route `config:"routes" format:"json"`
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
// environment, which would otherwise fail the worker's load as unknown.
func ExampleWithVariablesOf() {
	type APIConfig struct {
		Port int `config:"port" default:"8080"`
	}
	type WorkerConfig struct {
		Concurrency int `config:"concurrency" default:"4"`
	}
	environ := func() []string {
		environ := []string{"APP_WORKER_CONCURRENCY=8", "APP_API_PORT=9090", "APP_PORT=7070"}
		return environ
	}
	ctx := context.Background()

	_, err := config.Load[WorkerConfig](ctx, config.WithEnvPrefixes("APP_WORKER", "APP"), config.WithEnviron(environ))
	fmt.Println(err)

	cfg, err := config.Load[WorkerConfig](ctx,
		config.WithEnvPrefixes("APP_WORKER", "APP"),
		config.WithEnviron(environ),
		config.WithVariablesOf[APIConfig]("APP_API", "APP"), // the api service's
	)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(cfg.Concurrency)

	// Output:
	// config validation: environment variables no field of config_test.WorkerConfig reads: APP_API_PORT, APP_PORT
	// 8
}

// ExampleLoad_envref claims the variables a field names, so the load does not
// refuse the application's own variables as unknown.
func ExampleLoad_envref() {
	type DBConfig struct {
		PasswordEnv string   `config:"password_env" envref:"true"`
		FallbackEnv []string `config:"fallback_env" envref:"true"`
	}
	type AppConfig struct {
		DB DBConfig `config:"db"`
	}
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

// ExampleDecodeKey checks one stored setting against the schema and its
// defaults, with no source read, and spells its key the one way for storage.
func ExampleDecodeKey() {
	type Limits struct {
		Max int `config:"max" default:"10" validate:"min=1"`
	}
	type AppConfig struct {
		Limits Limits `config:"limits"`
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
	ListenAddr string `config:"listen_addr" default:":8080"`
	DB         struct {
		Host string `config:"host" default:"localhost"`
	} `config:"db"`
}

type WorkerConfig struct {
	QueueURL string `config:"queue_url"`
	DB       struct {
		Host string `config:"host" default:"localhost"`
		Pool int    `config:"pool" default:"4"`
	} `config:"db"`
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
	// config validation: keys no field of config_test.ServeConfig decodes: listen_adr (did you mean listen_addr?)
}
