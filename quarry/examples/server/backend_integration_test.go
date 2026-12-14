//go:build integration

package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
)

// backend is a database provider the integration tests serve the products
// from, each test on a fresh, seeded database of its own.
type backend struct {
	name string
	// config is the db settings of a fresh database.
	config func(t *testing.T) dbSettings
}

// backends are SQLite in memory, PostgreSQL on a fresh schema of the server
// QUARRY_POSTGRES_DSN names, and CockroachDB on a fresh database of the
// cluster QUARRY_COCKROACH_DSN names. Without its variable a server's
// subtests skip, unless QUARRY_REQUIRE_PG=1 or QUARRY_REQUIRE_COCKROACH=1
// fails them instead.
func backends() []backend {
	all := []backend{
		sqliteBackend(),
		{name: "postgres", config: func(t *testing.T) dbSettings {
			settings := dbSettingsOf(t, map[string]any{"provider": "postgres", "postgres": map[string]any{"dsn": freshSchema(t)}})
			return settings
		}},
		{name: "cockroachdb", config: func(t *testing.T) dbSettings {
			settings := dbSettingsOf(t, map[string]any{"provider": "cockroachdb", "cockroachdb": map[string]any{"dsn": freshDatabase(t)}})
			return settings
		}},
	}
	return all
}

// sqliteBackend is the backend on SQLite in memory, the one that needs no
// server.
func sqliteBackend() backend {
	sqlite := backend{name: "sqlite", config: func(t *testing.T) dbSettings {
		settings := dbSettingsOf(t, map[string]any{})
		return settings
	}}
	return sqlite
}

// eachBackend runs test as a subtest on each backend.
func eachBackend(t *testing.T, test func(t *testing.T, b backend)) {
	t.Helper()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) { test(t, b) })
	}
}

// dbSettingsOf are the db settings values set over their defaults, loaded
// and checked as the server loads them.
func dbSettingsOf(t *testing.T, values map[string]any) dbSettings {
	t.Helper()
	cfg, err := config.Decode[dbSettings](t.Context(), values)
	require.NoError(t, err)
	return *cfg
}

// freshSchema is QUARRY_POSTGRES_DSN on a schema created for the test, first
// on the search path, and dropped once it ends.
func freshSchema(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("QUARRY_POSTGRES_DSN")
	if dsn == "" {
		required := os.Getenv("QUARRY_REQUIRE_PG")
		if required == "1" {
			t.Fatal("QUARRY_REQUIRE_PG=1 and QUARRY_POSTGRES_DSN is unset")
		}
		t.Skip("QUARRY_POSTGRES_DSN is unset")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	schema := "quarry_example_" + strings.ToLower(rand.Text())
	_, err = conn.Exec(t.Context(), "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		// t.Context is done before cleanups run.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		assert.NoError(t, err)
		assert.NoError(t, conn.Close(ctx))
	})
	// pgx sends a URL parameter it does not read as a session setting, and
	// a keyword/value string takes one more pair.
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		scoped := dsn + " search_path=" + schema
		return scoped
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	scoped := u.String()
	return scoped
}

// freshDatabase is QUARRY_COCKROACH_DSN on a database created for the test
// and dropped once it ends.
func freshDatabase(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("QUARRY_COCKROACH_DSN")
	if dsn == "" {
		required := os.Getenv("QUARRY_REQUIRE_COCKROACH")
		if required == "1" {
			t.Fatal("QUARRY_REQUIRE_COCKROACH=1 and QUARRY_COCKROACH_DSN is unset")
		}
		t.Skip("QUARRY_COCKROACH_DSN is unset")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err, "QUARRY_COCKROACH_DSN is a URL")
	conn, err := pgx.Connect(t.Context(), dsn)
	require.NoError(t, err)
	database := "quarry_example_" + strings.ToLower(rand.Text())
	_, err = conn.Exec(t.Context(), "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		// t.Context is done before cleanups run.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, err := conn.Exec(ctx, "DROP DATABASE "+database+" CASCADE")
		assert.NoError(t, err)
		assert.NoError(t, conn.Close(ctx))
	})
	u.Path = "/" + database
	fresh := u.String()
	return fresh
}

// open opens a fresh, seeded database, closed once the test ends.
func (b backend) open(t *testing.T) *store {
	t.Helper()
	db := openAt(t, b.config(t))
	return db
}

// server serves the routes on a fresh, seeded database, to requests that
// carry acme's editor's credential unless they name another.
func (b backend) server(t *testing.T) *apiServer {
	t.Helper()
	srv := serverOn(t, b.open(t))
	return srv
}

// openAt opens the database cfg names, seeded, and closes it once the test
// ends; closing it sooner is harmless, as Close may be called again.
func openAt(t *testing.T, cfg dbSettings) *store {
	t.Helper()
	db, err := openDB(t.Context(), cfg, testClock, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	return db
}

// serverOn serves the routes on db, logging nothing, its tokens verified
// with the test key on the test clock.
func serverOn(t *testing.T, db *store) *apiServer {
	t.Helper()
	h, err := newServer(db, db.catalog, testTokens(t), slog.New(slog.DiscardHandler), 5*time.Second, rand.Text, testMetricsOnly(t))
	require.NoError(t, err)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	validateExchanges(t, srv)
	api := &apiServer{Server: srv}
	editor := api.as(t, acmeEditor())
	return editor
}

// apiServer is a server under test and the bearer token its requests
// carry; none when token is empty.
type apiServer struct {
	*httptest.Server
	token string
}

// as is srv sending a token naming p, minted with the test key on the test
// clock.
func (srv *apiServer) as(t *testing.T, p principal) *apiServer {
	t.Helper()
	token, err := testTokens(t).mint(p, time.Hour)
	require.NoError(t, err)
	other := &apiServer{Server: srv.Server, token: token}
	return other
}

// anonymous is srv sending no credential.
func (srv *apiServer) anonymous() *apiServer {
	other := &apiServer{Server: srv.Server}
	return other
}

// httpClient is an *http.Client to srv, of its own, whose requests carry
// srv's bearer token, as an application's client of the API carries its
// credential.
func (srv *apiServer) httpClient() *http.Client {
	c := *srv.Client()
	c.Transport = bearer{token: srv.token, next: c.Transport}
	authorized := &c
	return authorized
}

// bearer sends each request with token as its bearer credential; none when
// token is empty.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	if b.token == "" {
		resp, err := b.next.RoundTrip(req)
		return resp, err
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	resp, err := b.next.RoundTrip(req)
	return resp, err
}

func acmeEditor() principal {
	p := principal{Tenant: tenantAcme, User: "ana", Role: roleEditor}
	return p
}

// acmeProducts is how many of the seed products are acme's: every request
// a test sends as acme sees these alone.
func acmeProducts() int {
	n := 0
	for _, p := range seedProducts() {
		if p.tenant == tenantAcme {
			n++
		}
	}
	return n
}

// The seed keeps what a database already holds: opened again, a database
// that persists keeps a product's change and holds each product once.
func TestOpenDB_SeedKeepsWhatTheDatabaseHolds(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		cfg := b.config(t)
		if cfg.Provider == "sqlite" {
			cfg.SQLite.DSN = filepath.Join(t.TempDir(), "products.db")
		}
		price := 1.0
		db := openAt(t, cfg)
		srv := serverOn(t, db)
		var patched struct {
			Updated []Product `json:"updated"`
		}
		require.Equal(t, http.StatusOK, call(t, srv, http.MethodPatch, "/api/products/p01", `{"price":1}`, &patched))
		srv.Close()
		require.NoError(t, db.Close())

		srv = serverOn(t, openAt(t, cfg))
		var p page
		require.Equal(t, http.StatusOK, call(t, srv, http.MethodGet, "/api/products?id=p01", "", &p))
		require.Len(t, p.Items, 1)
		assert.InDelta(t, price, p.Items[0].Price, 0, "the change is kept where the database persists")
		var all page
		require.Equal(t, http.StatusOK, call(t, srv, http.MethodGet, "/api/products?include_total=exact", "", &all))
		require.NotNil(t, all.PageInfo.TotalCount)
		assert.Equal(t, int64(acmeProducts()), *all.PageInfo.TotalCount, "each of acme's products once")
	})
}

// The readiness probe answers 200 while the database answers, and 503 with
// a WARN entry once it does not.
func TestServer_ReadinessFollowsTheDatabase(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		db := b.open(t)
		var logs strings.Builder
		h, err := newServer(db, db.catalog, testTokens(t), newLogger(&logs, slog.LevelDebug), 5*time.Second, rand.Text, testMetricsOnly(t))
		require.NoError(t, err)
		probe := func() (int, map[string]any) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil))
			var body map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
			return rec.Code, body
		}

		status, body := probe()
		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, map[string]any{"status": "ready"}, body)
		assert.Empty(t, logs.String(), "the probe's request entry is trace detail")

		require.NoError(t, db.Close())
		status, body = probe()
		assert.Equal(t, http.StatusServiceUnavailable, status)
		assert.Equal(t, codeNotReady, body["code"])
		assert.Contains(t, logs.String(), `"msg":"database not ready"`)
		assert.Contains(t, logs.String(), `"level":"WARN"`)
	})
}

// run opens the database the db settings name, serves on it to the
// holders of tokens its token command prints, serves the stages its
// requests ran on the metrics endpoint, and closes the database once the
// drain ends: with no settings but the address and the signing key, on
// in-memory SQLite; with the environment's db settings, on the provider
// they name.
func TestRun_ServesOnTheConfiguredDatabase(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		cfg := b.config(t)
		t.Setenv("QUARRY_SERVER_AUTH_SIGNING_KEY", testSigningKey)
		srv := serveRun(t, cfg, "--addr", "127.0.0.1:0")
		assert.Equal(t, cfg.Provider, srv.opened)
		token := mintThroughCLI(t, "token", "--tenant", tenantAcme, "--user", "ana")
		get := func(path string, out any) int {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+srv.addr+path, nil)
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer func() { assert.NoError(t, res.Body.Close()) }()
			require.NoError(t, json.NewDecoder(res.Body).Decode(out))
			return res.StatusCode
		}
		var p page
		require.Equal(t, http.StatusOK, get("/api/products?category=books&include_total=exact", &p))
		require.NotNil(t, p.PageInfo.TotalCount)
		assert.Equal(t, int64(3), *p.PageInfo.TotalCount)
		var ready map[string]any
		assert.Equal(t, http.StatusOK, get("/readyz", &ready))
		scrape, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+srv.metricsAddr+"/metrics", nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(scrape)
		require.NoError(t, err)
		metricsText, err := io.ReadAll(res.Body)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		assert.Equal(t, http.StatusOK, res.StatusCode)
		assert.Contains(t, string(metricsText), `quarry_example_stage_duration_seconds_count{operation="list",outcome="ok",pool="writer",stage="page"}`)
		srv.stop(t)
	})
}

// running is the server run serves in the background of a test.
type running struct {
	addr string
	// metricsAddr is the metrics endpoint's address.
	metricsAddr string
	// opened is the provider its database opened entry names.
	opened  string
	entries chan map[string]any
	cancel  context.CancelFunc
	ran     chan error
}

// serveRun runs the serve command args name, as the binary does, on the
// database cfg names, which it hands to run through the environment as an
// operator would, and returns once the server listens. Its metrics
// endpoint listens on a port the system picks, so the test takes no fixed
// port. The test's QUARRY_SERVER_AUTH_SIGNING_KEY, if set, is the
// server's.
func serveRun(t *testing.T, cfg dbSettings, args ...string) *running {
	t.Helper()
	t.Setenv("QUARRY_SERVER_METRICS_ADDR", "127.0.0.1:0")
	t.Setenv("QUARRY_SERVER_DB_PROVIDER", cfg.Provider)
	switch cfg.Provider {
	case "postgres":
		t.Setenv("QUARRY_SERVER_DB_POSTGRES_DSN", cfg.Postgres.DSN)
	case "cockroachdb":
		t.Setenv("QUARRY_SERVER_DB_COCKROACHDB_DSN", cfg.Cockroach.DSN)
	}
	out, in := io.Pipe()
	level := new(slog.LevelVar)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r := &running{entries: make(chan map[string]any, 64), cancel: cancel, ran: make(chan error, 1)}
	args = append(args, "--log-level", "info")
	go func() {
		err := run(ctx, cancel, args, io.Discard, level, newLogger(in, level), testClock)
		assert.NoError(t, in.Close())
		r.ran <- err
	}()
	// Every entry is read, so a log write never holds up the server.
	go func() {
		defer close(r.entries)
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			var entry map[string]any
			assert.NoError(t, json.Unmarshal(lines.Bytes(), &entry), lines.Text())
			r.entries <- entry
		}
	}()
	opened := r.until(t, "database opened")
	r.opened, _ = opened["provider"].(string)
	listening := map[string]string{}
	for range 2 {
		entry := r.until(t, "listening")
		endpoint, _ := entry["endpoint"].(string)
		addr, ok := entry["addr"].(string)
		require.True(t, ok)
		listening[endpoint] = addr
	}
	r.addr = listening[endpointAPI]
	r.metricsAddr = listening[endpointMetrics]
	require.NotEmpty(t, r.addr)
	require.NotEmpty(t, r.metricsAddr)
	return r
}

// until is the next entry logged with msg.
func (r *running) until(t *testing.T, msg string) map[string]any {
	t.Helper()
	for entry := range r.entries {
		if entry["msg"] == msg {
			return entry
		}
	}
	t.Fatalf("no %q entry", msg)
	return nil
}

// stop ends the server, which drains and closes its database.
func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	require.NoError(t, <-r.ran)
	r.until(t, "shutting down")
	for range r.entries {
	}
}

// mintThroughCLI is the token the token command args name prints, signed
// with the test's QUARRY_SERVER_AUTH_SIGNING_KEY on the test clock.
func mintThroughCLI(t *testing.T, args ...string) string {
	t.Helper()
	var printed strings.Builder
	require.NoError(t, run(t.Context(), func() {}, args, &printed, new(slog.LevelVar), slog.New(slog.DiscardHandler), testClock))
	token, ok := strings.CutSuffix(printed.String(), "\n")
	require.True(t, ok, "the token command prints one line: %q", printed.String())
	return token
}
