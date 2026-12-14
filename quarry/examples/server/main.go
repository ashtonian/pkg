// Command server is a runnable API built on github.com/ashtonian/pkg/quarry. It serves
// the routes quarry/exchange builds and the TypeScript SDK and the Go
// client call, mounted by quarryhttp: keyset-paginated lists with JSON or
// flat-parameter filters, relation filters among them, read from a GET's
// query string or a JSON body POSTed to the collection's /query, facets as
// a list for no rows (page_size=0), JSON Merge Patch updates under a role's
// write policy, and schema discovery, each for the tenant a bearer token
// names. It runs on the database its db settings name, which
// quarryprovider opens among the providers the binary links (quarrysql,
// quarrypgx, quarrycrdb): an in-memory SQLite database by default,
// PostgreSQL or CockroachDB. It is a module of its own, outside the
// repository's Go workspace; from its directory:
//
//	export QUARRY_SERVER_AUTH_SIGNING_KEY=$(openssl rand -hex 32)
//	GOWORK=off go run . --addr 127.0.0.1:8080 &
//	TOKEN=$(GOWORK=off go run . token --tenant acme --user ana --role editor)
//	curl -H "Authorization: Bearer $TOKEN" '127.0.0.1:8080/api/products?category=books&sort=-price&page_size=2'
//
// On PostgreSQL or CockroachDB:
//
//	QUARRY_SERVER_DB_PROVIDER=postgres QUARRY_SERVER_DB_POSTGRES_DSN='postgres://user:password@127.0.0.1:5432/app?statement_timeout=6s&idle_in_transaction_session_timeout=6s' GOWORK=off go run .
//	QUARRY_SERVER_DB_PROVIDER=cockroachdb QUARRY_SERVER_DB_COCKROACHDB_DSN='postgresql://root@127.0.0.1:26257/app?sslmode=disable&statement_timeout=6s&idle_in_transaction_session_timeout=6s' GOWORK=off go run .
//
// Each DSN bounds the server's side of a request just above request_timeout.
package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/kongprovider"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/quarrycrdb"
	"github.com/ashtonian/pkg/quarry/quarrypgx"
	"github.com/ashtonian/pkg/quarry/quarryprovider"
	"github.com/ashtonian/pkg/quarry/quarrysql"
)

const (
	// serviceName names the process in its startup entry and its CLI.
	serviceName = "quarry-example"
	// envPrefix prefixes every setting's environment variable.
	envPrefix = "QUARRY_SERVER"
)

type serverSettings struct {
	LogLevel          string        `koanf:"log_level" default:"warn" validate:"oneof=trace debug info warn error" desc:"Minimum log level: trace, debug, info, warn or error; applied live on a reload"`
	RequestTimeout    time.Duration `koanf:"request_timeout" default:"5s" validate:"gt=0" desc:"Deadline per request; its database work runs under it"`
	Addr              string        `koanf:"addr" default:"127.0.0.1:8080" validate:"required" desc:"HTTP listen address"`
	MetricsAddr       string        `koanf:"metrics_addr" default:"127.0.0.1:2112" validate:"required" desc:"Listen address of the Prometheus metrics endpoint (GET /metrics), apart from the API's"`
	ShutdownGrace     time.Duration `koanf:"shutdown_grace" default:"10s" validate:"gt=0" desc:"Time to drain in-flight requests on shutdown"`
	ReadHeaderTimeout time.Duration `koanf:"read_header_timeout" default:"5s" validate:"gt=0" desc:"HTTP header read deadline"`
	ReadTimeout       time.Duration `koanf:"read_timeout" default:"10s" validate:"gt=0" desc:"HTTP request read deadline"`
	WriteTimeout      time.Duration `koanf:"write_timeout" default:"10s" validate:"gt=0" desc:"HTTP response write deadline"`
	IdleTimeout       time.Duration `koanf:"idle_timeout" default:"60s" validate:"gt=0" desc:"HTTP keep-alive idle deadline"`
	// DB and Auth have no flags: the environment or the settings file sets
	// them, so a DSN's password and the signing key stay out of the process
	// list and shell history.
	DB   dbSettings   `koanf:"db" kong:"-"`
	Auth authSettings `koanf:"auth" kong:"-"`
}

// dbSettings name the provider the server runs on, and set up each provider
// it links; Open uses the named provider's settings alone.
type dbSettings struct {
	Provider  string            `koanf:"provider" default:"sqlite" validate:"oneof=sqlite postgres cockroachdb" desc:"Database quarry runs on: sqlite, postgres or cockroachdb"`
	SQLite    quarrysql.Config  `koanf:"sqlite"`
	Postgres  quarrypgx.Config  `koanf:"postgres"`
	Cockroach quarrycrdb.Config `koanf:"cockroachdb"`
}

// authSettings verify the API's bearer tokens and sign those the token
// command prints.
type authSettings struct {
	SigningKey string `koanf:"signing_key" sensitive:"true" validate:"omitempty,hexadecimal,min=64" desc:"HMAC-SHA256 key bearer tokens are signed and verified with, as hex: at least 32 bytes (64 digits); unset, every /api request is refused"`
}

// cli is the command line: serve, which runs when no command is named, or
// token.
type cli struct {
	Serve serveCommand `cmd:"" default:"withargs" help:"Serve the API; the command run when none is named"`
	Token tokenCommand `cmd:"" help:"Print a bearer token for a tenant's user, signed with auth.signing_key"`
}

type serveCommand struct {
	ConfigFile string         `name:"config" type:"path" help:"Settings file, YAML or JSON, read beneath the environment and flags; a change to it reloads the settings"`
	Settings   serverSettings `embed:""`
}

type tokenCommand struct {
	ConfigFile string        `name:"config" type:"path" help:"Settings file, YAML or JSON, holding auth.signing_key beneath the environment"`
	Tenant     string        `required:"" help:"Tenant every request with the token is held to: 1 to 64 of a-z, 0-9, '-' and '_'"`
	User       string        `required:"" help:"The token's holder, which the request log names: 1 to 64 of a-z, 0-9, '-' and '_'"`
	Role       string        `default:"editor" enum:"editor,pricing" help:"What the holder may patch: editor, every patchable member; pricing, the price alone"`
	TTL        time.Duration `name:"ttl" default:"1h" help:"How long the token is valid"`
}

func main() {
	// The level is warn until the settings load, and a reload changes it
	// live.
	level := new(slog.LevelVar)
	level.Set(slog.LevelWarn)
	log := newLogger(os.Stderr, level)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, stop, os.Args[1:], os.Stdout, level, log, time.Now)
	stop()
	if err != nil {
		log.ErrorContext(ctx, "server exited", slog.Any("error", err))
		os.Exit(1)
	}
	log.InfoContext(ctx, "stopped")
}

// parseCommandLine reads args: the command they name, and its flags.
func parseCommandLine(args []string) (*cli, *kong.Context, error) {
	c := &cli{}
	parser, err := kong.New(c, kong.Name(serviceName), kongprovider.HelpFromConfig(&c.Serve.Settings, envPrefix))
	if err != nil {
		err = fmt.Errorf("configuring CLI: %w", err)
		return nil, nil, err
	}
	parsed, err := parser.Parse(args)
	if err != nil {
		err = fmt.Errorf("parsing CLI: %w", err)
		return nil, nil, err
	}
	return c, parsed, nil
}

// loadSettings loads the serve command's settings from the environment, the
// --config file when one is named, and the flags parsed gives, each above
// the one before. The reloader re-reads the same sources on every reload: a
// change to the file, or one of opts' triggers.
func loadSettings(ctx context.Context, parsed *kong.Context, serve *serveCommand, opts ...config.ReloadOption) (*config.Reloader[serverSettings], error) {
	sources := []config.Option{config.WithEnvPrefix(envPrefix), kongprovider.WithOverridesFromStruct(parsed, &serve.Settings)}
	if serve.ConfigFile != "" {
		sources = append(sources, config.WithRequiredFile(serve.ConfigFile))
		opts = append(opts, config.WithFileWatch(0))
	}
	settings, err := config.NewReloader[serverSettings](ctx, sources, opts...)
	return settings, err
}

// levelApplier applies a reloaded log_level to level. The other settings
// take a restart, and the reloader logs each change to them as waiting for
// one.
func levelApplier(level *slog.LevelVar, log *slog.Logger) config.ReloadOption {
	applier := config.Applier[serverSettings]{
		Name:     "log_level",
		Prefixes: []string{"log_level"},
		Apply: func(ctx context.Context, ev config.ApplyEvent[serverSettings]) (config.ApplyResult, error) {
			l, err := parseLevel(ev.Desired.LogLevel)
			if err != nil {
				return config.ApplyResult{}, err
			}
			level.Set(l)
			logAlways(ctx, log, "log level changed", slog.String("log_level", levelName(l)))
			return config.ApplyResult{}, nil
		},
	}
	option := config.WithApplier(applier)
	return option
}

// logStart writes the startup entry at any level: what started and how it
// is set up, with the settings redacted as pkg/config judges secrets.
func logStart(ctx context.Context, log *slog.Logger, level slog.Level, settings *serverSettings) {
	logAlways(ctx, log, "starting",
		slog.String("service", serviceName),
		slog.String("version", version()),
		slog.String("log_level", levelName(level)),
		slog.Any("config", config.RedactedTree(settings)),
	)
}

// version is the main module's version as the build recorded it: a module
// version when installed with go install, "(devel)" from a checkout.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if ok {
		return info.Main.Version
	}
	return "unknown"
}

// run runs the command args name: token prints a token to stdout; serve
// serves until ctx ends. now is the clock tokens expire by, the resources
// stamp rows by and the metrics time stages by.
func run(ctx context.Context, stop context.CancelFunc, args []string, stdout io.Writer, level *slog.LevelVar, log *slog.Logger, now func() time.Time) error {
	c, parsed, err := parseCommandLine(args)
	if err != nil {
		return err
	}
	command := parsed.Command()
	switch command {
	case "token":
		err = c.Token.run(ctx, stdout, now)
		return err
	case "serve":
		err = c.Serve.run(ctx, stop, parsed, level, log, now)
		return err
	}
	err = fmt.Errorf("parsing CLI: no command %q", command)
	return err
}

// run prints a token naming the command's tenant, user and role, signed
// with the auth.signing_key the environment or the --config file sets.
func (c *tokenCommand) run(ctx context.Context, stdout io.Writer, now func() time.Time) error {
	sources := []config.Option{config.WithEnvPrefix(envPrefix)}
	if c.ConfigFile != "" {
		sources = append(sources, config.WithRequiredFile(c.ConfigFile))
	}
	settings, err := config.Load[serverSettings](ctx, sources...)
	if err != nil {
		return err
	}
	signer, err := newTokens(settings.Auth.SigningKey, now)
	if err != nil {
		return err
	}
	token, err := signer.mint(principal{Tenant: c.Tenant, User: c.User, Role: role(c.Role)}, c.TTL)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, token)
	if err != nil {
		err = fmt.Errorf("writing token: %w", err)
		return err
	}
	return nil
}

// run loads the settings, serves until ctx ends, then drains the requests in
// flight. It calls stop once ctx has ended, so a second SIGINT or SIGTERM
// ends the process at once rather than waiting out the drain.
func (c *serveCommand) run(ctx context.Context, stop context.CancelFunc, parsed *kong.Context, level *slog.LevelVar, log *slog.Logger, now func() time.Time) (err error) {
	settings, err := loadSettings(ctx, parsed, c,
		config.WithSignalReload(syscall.SIGHUP), config.WithReloadLogger(log), levelApplier(level, log))
	if err != nil {
		return err
	}
	startup := settings.Config()
	initial, err := parseLevel(startup.LogLevel)
	if err != nil {
		return err
	}
	level.Set(initial)
	logStart(ctx, log, initial, startup)
	err = settings.Arm(ctx)
	if err != nil {
		err = fmt.Errorf("arming settings reload: %w", err)
		return err
	}
	reloading := make(chan struct{})
	go func() {
		defer close(reloading)
		runErr := settings.Run(ctx)
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			log.ErrorContext(ctx, "reloading settings", slog.Any("error", runErr))
		}
	}()
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), startup.ShutdownGrace)
		defer cancel()
		err = errors.Join(err, settings.Stop(stopCtx))
		<-reloading
	}()

	verifier, err := newTokens(startup.Auth.SigningKey, now)
	if err != nil {
		return err
	}
	if startup.Auth.SigningKey == "" {
		log.WarnContext(ctx, "auth.signing_key is unset: every /api request is refused")
	}
	reg, err := newRegistry()
	if err != nil {
		return err
	}
	m, err := newMetrics(reg, now)
	if err != nil {
		return err
	}
	db, err := openDB(ctx, startup.DB, now, m.stages)
	if err != nil {
		return err
	}
	// Deferred after the reloader's stop, so it runs before it, once serve
	// has drained the requests that use the database.
	defer func() { err = errors.Join(err, db.Close()) }()
	log.InfoContext(ctx, "database opened", slog.String("provider", db.Provider().Name()))
	err = registerDatabase(reg, db.Database)
	if err != nil {
		return err
	}
	handler, err := newServer(db, db.catalog, verifier, log, startup.RequestTimeout, rand.Text, m)
	if err != nil {
		return err
	}
	metricsHandler := newMetricsHandler(reg, log, startup.RequestTimeout)
	endpoints := []endpoint{
		{name: endpointAPI, addr: startup.Addr, handler: handler},
		{name: endpointMetrics, addr: startup.MetricsAddr, handler: metricsHandler},
	}
	err = serve(ctx, stop, startup, log, endpoints...)
	return err
}

// The endpoints serve runs, as its entries name them.
const (
	endpointAPI     = "api"
	endpointMetrics = "metrics"
)

// endpoint is an address serve listens on and the handler it serves there.
type endpoint struct {
	name    string
	addr    string
	handler http.Handler
}

// serve listens on every endpoint's address, all of them before it serves
// any, so an address in use fails startup with nothing served, and serves
// each endpoint's handler until ctx ends. It then drains the endpoints in
// order within one shutdown grace, the API first so metrics are scraped
// while its requests drain, and closes what is left.
func serve(ctx context.Context, stop context.CancelFunc, settings *serverSettings, log *slog.Logger, endpoints ...endpoint) (err error) {
	listeners, err := listen(ctx, endpoints)
	if err != nil {
		return err
	}
	servers := make([]*http.Server, len(endpoints))
	for i, e := range endpoints {
		servers[i] = &http.Server{
			Handler:           e.handler,
			ReadHeaderTimeout: settings.ReadHeaderTimeout,
			ReadTimeout:       settings.ReadTimeout,
			WriteTimeout:      settings.WriteTimeout,
			IdleTimeout:       settings.IdleTimeout,
		}
	}
	serveErrs := make(chan error, len(servers))
	var serving sync.WaitGroup
	// Close also terminates active connections if graceful shutdown
	// expires, and every Serve returns before serve does.
	defer func() {
		for _, srv := range servers {
			err = errors.Join(err, srv.Close())
		}
		serving.Wait()
	}()
	for i, srv := range servers {
		ln := listeners[i]
		serving.Go(func() { serveErrs <- srv.Serve(ln) })
		log.InfoContext(ctx, "listening", slog.String("endpoint", endpoints[i].name), slog.String("addr", ln.Addr().String()))
	}

	select {
	case err = <-serveErrs:
		return err
	case <-ctx.Done():
	}
	stop()
	log.InfoContext(ctx, "shutting down", slog.String("grace", settings.ShutdownGrace.String()))
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settings.ShutdownGrace)
	defer cancel()
	for i, srv := range servers {
		err = srv.Shutdown(shutdownCtx)
		if err != nil {
			err = fmt.Errorf("shutting down the %s endpoint: %w", endpoints[i].name, err)
			return err
		}
	}
	for range servers {
		err = <-serveErrs
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	return nil
}

// listen binds each endpoint's address, in order. When one cannot be
// bound, it closes those it bound.
func listen(ctx context.Context, endpoints []endpoint) ([]net.Listener, error) {
	var lc net.ListenConfig
	listeners := make([]net.Listener, 0, len(endpoints))
	for _, e := range endpoints {
		ln, err := lc.Listen(ctx, "tcp", e.addr)
		if err != nil {
			err = fmt.Errorf("listening on %s: %w", e.addr, err)
			for _, bound := range listeners {
				err = errors.Join(err, bound.Close())
			}
			return nil, err
		}
		listeners = append(listeners, ln)
	}
	return listeners, nil
}

// store is the database the server runs on and the resources, built on it
// once, at startup.
type store struct {
	quarryprovider.Database
	catalog
}

// openDB opens the database cfg names, its provider reporting each stage
// it runs to observer (nil for none), builds the resources on it with now
// as their clock, creates the tables that are missing, checks the
// resources against the database's catalog, so a declaration the schema
// contradicts stops the server before it serves, and then seeds the
// rows. The check comes before the rows, so a table it refuses gets none.
func openDB(ctx context.Context, cfg dbSettings, now func() time.Time, observer quarry.Observer) (*store, error) {
	db, err := quarryprovider.Open(ctx, cfg.Provider,
		quarrysql.Choice(cfg.SQLite, quarrysql.Observer(observer)),
		quarrypgx.Choice(cfg.Postgres, quarrypgx.Observer(observer)),
		quarrycrdb.Choice(cfg.Cockroach, quarrycrdb.Observer(observer)))
	if err != nil {
		return nil, err
	}
	cat, err := newCatalog(db.Provider(), now)
	var seeds sqlSeeder
	if err == nil {
		seeds, err = seederOf(db)
	}
	if err == nil {
		err = seeds.createTables(ctx)
	}
	if err == nil {
		err = db.Provider().Check(ctx)
	}
	if err == nil {
		err = seeds.insertRows(ctx)
	}
	if err != nil {
		err = errors.Join(err, db.Close())
		return nil, err
	}
	opened := &store{Database: db, catalog: cat}
	return opened, nil
}

// The demonstration's tenants: acme, which holds most of the catalog, and
// globex, whose products and suppliers no request of acme's reaches.
const (
	tenantAcme   = "acme"
	tenantGlobex = "globex"
)

// seedSupplier is a demonstration supplier, of one tenant.
type seedSupplier struct{ id, tenant, name, country string }

// seedSuppliers are the demonstration suppliers.
func seedSuppliers() []seedSupplier {
	suppliers := []seedSupplier{
		{"s01", tenantAcme, "Hansa Werke", "DE"},
		{"s02", tenantAcme, "Atelier Lyon", "FR"},
		{"s03", tenantAcme, "Lone Star Goods", "US"},
		{"s04", tenantGlobex, "Rhein Logistik", "DE"},
		{"s05", tenantGlobex, "Osaka Trading", "JP"},
	}
	return suppliers
}

// seedProduct is a demonstration product, supplied by one of its tenant's
// suppliers.
type seedProduct struct {
	tenant, supplier, name, category, labels string
	price                                    float64
}

// seedProducts are the demonstration products, p01 onwards, each created
// an hour after the one before it from seedEpoch.
func seedProducts() []seedProduct {
	products := []seedProduct{
		{tenantAcme, "s01", "Gaming Laptop", "electronics", `{"brand":"zephyr","refurb":false}`, 1299.99},
		{tenantAcme, "s03", "Wireless Mouse", "electronics", `{"brand":"zephyr"}`, 29.99},
		{tenantAcme, "s01", "USB-C Hub", "electronics", `{"brand":"volt"}`, 45},
		{tenantAcme, "s02", "Cotton T-Shirt", "clothing", `{}`, 19.99},
		{tenantAcme, "s01", "Running Shoes", "clothing", `{"sizes":[40,41,42]}`, 120},
		{tenantAcme, "s03", "Go Programming", "books", `{"format":"paperback"}`, 39.99},
		{tenantAcme, "s03", "Clean Code", "books", `{"format":"hardcover"}`, 32},
		{tenantAcme, "s02", "Design Patterns", "books", `{"format":"paperback"}`, 15},
		{tenantAcme, "s01", "Desk Lamp", "home", `{}`, 55},
		{tenantAcme, "s02", "Coffee Maker", "home", `{"brand":"volt"}`, 79.99},
		{tenantGlobex, "s04", "Cordless Drill", "home", `{"brand":"volt"}`, 89},
		{tenantGlobex, "s04", "Work Gloves", "clothing", `{}`, 12.5},
		{tenantGlobex, "s05", "Field Guide", "books", `{"format":"paperback"}`, 24},
	}
	return products
}

// seedEpoch is when the first seed product was created.
func seedEpoch() time.Time {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return epoch
}

// seedID is the id of the i-th seed product, and seedCreatedAt its
// creation time.
func seedID(i int) string {
	id := fmt.Sprintf("p%02d", i+1)
	return id
}

func seedCreatedAt(i int) time.Time {
	createdAt := seedEpoch().Add(time.Duration(i) * time.Hour)
	return createdAt
}

// seedSchema is one provider's statements for the tables, run in order,
// and the inserts of one supplier (its id, tenant, name and country) and of
// one product (its id, tenant, supplier, name, category, price, labels and
// creation time).
//
// The tables hold what the resources' types read: on SQLite the labels as
// JSON text and the creation and deletion times as quarry's timestamp text
// (core.FormatTimestamp), on PostgreSQL and CockroachDB jsonb and
// timestamptz. A seeded product is at its first version, and live. A
// product's supplier is one of its own tenant's, which the foreign key
// over both columns holds. The indexes lead with the tenant, which every
// statement quarry sends filters by: the default sort's, and the
// supplier's, which the relation filter and its facet read; the labels'
// index is the one their indexed tag declares, PostgreSQL's GIN and
// CockroachDB's inverted index, which the containment filter uses.
type seedSchema struct {
	tables   []string
	supplier string
	product  string
	// createdAt is a creation time as the provider's column holds it.
	createdAt func(time.Time) any
}

// sqliteSeed is the SQLite provider's seed schema.
func sqliteSeed() seedSchema {
	schema := seedSchema{
		tables: []string{`CREATE TABLE IF NOT EXISTS suppliers (
			id        TEXT PRIMARY KEY,
			tenant_id TEXT NOT NULL,
			name      TEXT NOT NULL,
			country   TEXT NOT NULL,
			UNIQUE (tenant_id, id)
		)`, `CREATE TABLE IF NOT EXISTS products (
			id          TEXT PRIMARY KEY,
			tenant_id   TEXT NOT NULL,
			supplier_id TEXT NOT NULL,
			name        TEXT NOT NULL,
			category    TEXT NOT NULL,
			price       REAL NOT NULL,
			labels      TEXT NOT NULL DEFAULT '{}',
			created_at  TEXT NOT NULL,
			version     INTEGER NOT NULL DEFAULT 1,
			deleted_at  TEXT,
			FOREIGN KEY (tenant_id, supplier_id) REFERENCES suppliers (tenant_id, id)
		)`,
			`CREATE INDEX IF NOT EXISTS products_tenant_created ON products (tenant_id, created_at)`,
			`CREATE INDEX IF NOT EXISTS products_tenant_supplier ON products (tenant_id, supplier_id)`,
		},
		supplier: `INSERT INTO suppliers (id, tenant_id, name, country) VALUES (?1, ?2, ?3, ?4) ON CONFLICT (id) DO NOTHING`,
		product:  `INSERT INTO products (id, tenant_id, supplier_id, name, category, price, labels, created_at) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8) ON CONFLICT (id) DO NOTHING`,
		createdAt: func(t time.Time) any {
			text := core.FormatTimestamp(t)
			return text
		},
	}
	return schema
}

// postgresSeed is the PostgreSQL provider's seed schema.
func postgresSeed() seedSchema {
	schema := seedSchema{
		tables:    append(pgxTables(), `CREATE INDEX IF NOT EXISTS products_labels ON products USING gin (labels)`),
		supplier:  pgxSupplierInsert,
		product:   pgxProductInsert,
		createdAt: func(t time.Time) any { return t },
	}
	return schema
}

// cockroachSeed is the CockroachDB provider's seed schema.
func cockroachSeed() seedSchema {
	schema := seedSchema{
		tables:    append(pgxTables(), `CREATE INVERTED INDEX IF NOT EXISTS products_labels ON products (labels)`),
		supplier:  pgxSupplierInsert,
		product:   pgxProductInsert,
		createdAt: func(t time.Time) any { return t },
	}
	return schema
}

// pgxTables are the tables and indexes PostgreSQL and CockroachDB share;
// they index the labels each its own way.
func pgxTables() []string {
	stmts := []string{`CREATE TABLE IF NOT EXISTS suppliers (
			id        text PRIMARY KEY,
			tenant_id text NOT NULL,
			name      text NOT NULL,
			country   text NOT NULL,
			UNIQUE (tenant_id, id)
		)`, `CREATE TABLE IF NOT EXISTS products (
			id          text PRIMARY KEY,
			tenant_id   text NOT NULL,
			supplier_id text NOT NULL,
			name        text NOT NULL,
			category    text NOT NULL,
			price       double precision NOT NULL,
			labels      jsonb NOT NULL DEFAULT '{}',
			created_at  timestamptz NOT NULL,
			version     bigint NOT NULL DEFAULT 1,
			deleted_at  timestamptz,
			FOREIGN KEY (tenant_id, supplier_id) REFERENCES suppliers (tenant_id, id)
		)`,
		`CREATE INDEX IF NOT EXISTS products_tenant_created ON products (tenant_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS products_tenant_supplier ON products (tenant_id, supplier_id)`,
	}
	return stmts
}

const (
	pgxSupplierInsert = `INSERT INTO suppliers (id, tenant_id, name, country) VALUES ($1, $2, $3, $4) ON CONFLICT (id) DO NOTHING`
	pgxProductInsert  = `INSERT INTO products (id, tenant_id, supplier_id, name, category, price, labels, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (id) DO NOTHING`
)

// seederOf seeds db's provider: the demonstration's tables, then the
// suppliers and products they do not hold, so a database that persists
// keeps the changes made to them across restarts.
func seederOf(db quarryprovider.Database) (sqlSeeder, error) {
	switch opened := db.(type) {
	case *quarrysql.Database:
		s := sqlSeeder{schema: sqliteSeed(), exec: sqliteExec(opened.DB())}
		return s, nil
	case *quarrypgx.Database:
		s := sqlSeeder{schema: postgresSeed(), exec: poolExec(opened.Pool())}
		return s, nil
	case *quarrycrdb.Database:
		s := sqlSeeder{schema: cockroachSeed(), exec: poolExec(opened.Pool())}
		return s, nil
	}
	err := fmt.Errorf("seeding: provider %s: no schema for it", db.Provider().Name())
	return sqlSeeder{}, err
}

// execFunc runs one statement.
type execFunc func(ctx context.Context, stmt string, args ...any) error

func sqliteExec(db *sql.DB) execFunc {
	execute := func(ctx context.Context, stmt string, args ...any) error {
		_, err := db.ExecContext(ctx, stmt, args...)
		return err
	}
	return execute
}

func poolExec(pool *pgxpool.Pool) execFunc {
	execute := func(ctx context.Context, stmt string, args ...any) error {
		_, err := pool.Exec(ctx, stmt, args...)
		return err
	}
	return execute
}

// sqlSeeder runs schema's statements through exec.
type sqlSeeder struct {
	schema seedSchema
	exec   execFunc
}

// createTables creates the tables and indexes that are missing.
func (s sqlSeeder) createTables(ctx context.Context) error {
	for _, stmt := range s.schema.tables {
		err := s.exec(ctx, stmt)
		if err != nil {
			err = fmt.Errorf("creating tables: %w", err)
			return err
		}
	}
	return nil
}

// insertRows inserts the suppliers, then the products, that the tables
// do not hold.
func (s sqlSeeder) insertRows(ctx context.Context) error {
	for _, sup := range seedSuppliers() {
		err := s.exec(ctx, s.schema.supplier, sup.id, sup.tenant, sup.name, sup.country)
		if err != nil {
			err = fmt.Errorf("seeding supplier %s: %w", sup.id, err)
			return err
		}
	}
	for i, p := range seedProducts() {
		id := seedID(i)
		err := s.exec(ctx, s.schema.product, id, p.tenant, p.supplier, p.name, p.category, p.price, p.labels, s.schema.createdAt(seedCreatedAt(i)))
		if err != nil {
			err = fmt.Errorf("seeding product %s: %w", id, err)
			return err
		}
	}
	return nil
}
