package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/kong"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/config"
	"github.com/ashtonian/pkg/config/inspect"
	"github.com/ashtonian/pkg/config/reload"
)

// parse parses args with the service's own Kong options.
func parse(t *testing.T, args ...string) (*CLI, *kong.Context, *slog.LevelVar, error) {
	t.Helper()
	cli := &CLI{}
	level := new(slog.LevelVar)
	opts, err := loading(t.Context(), cli, slog.New(slog.DiscardHandler), level)
	require.NoError(t, err)
	parser, err := kong.New(cli, opts...)
	require.NoError(t, err)
	kctx, err := parser.Parse(args)
	return cli, kctx, level, err
}

func TestService(t *testing.T) {
	file := filepath.Join(t.TempDir(), "service.yaml")
	write := func(content string) { require.NoError(t, os.WriteFile(file, []byte(content), 0o600)) }
	write("greeting: hi\nadmin_token: t0ken\nlog:\n  level: warn\n")

	cli, kctx, level, err := parse(t, "--config", file, "--log-level", "debug")
	require.NoError(t, err)
	bound, err := kctx.Call(func(r *reload.Reloader[AppConfig]) *reload.Reloader[AppConfig] { return r })
	require.NoError(t, err)
	r := bound[0].(*reload.Reloader[AppConfig])
	t.Cleanup(func() { _ = r.Stop(t.Context()) })
	assert.Equal(t, slog.LevelDebug, level.Level(), "the flag beats the file, applied before serving")
	assert.Equal(t, "t0ken", cli.Serve.AdminToken, "the command holds the loaded config, fields with no flag included")

	srv := httptest.NewServer(routes(r, configMetrics(r)))
	t.Cleanup(srv.Close)
	getAs := func(path, authorization string) (int, string) {
		req, requestErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		require.NoError(t, requestErr)
		req.Header.Set("Authorization", authorization)
		resp, doErr := srv.Client().Do(req)
		require.NoError(t, doErr)
		defer func() { assert.NoError(t, resp.Body.Close()) }()
		b, readErr := io.ReadAll(resp.Body)
		require.NoError(t, readErr)
		body := string(b)
		return resp.StatusCode, body
	}
	get := func(path, token string) (int, string) {
		code, body := getAs(path, "Bearer "+token)
		return code, body
	}
	code, body := get("/", "")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, "hi\n", body)
	code, _ = get("/admin/config", "wrong")
	assert.Equal(t, http.StatusUnauthorized, code)
	code, _ = getAs("/admin/config", "t0ken")
	assert.Equal(t, http.StatusUnauthorized, code, "the token is a bearer credential")

	write("greeting: hello again\nadmin_token: t0ken\nlog:\n  level: error\nhttp:\n  addr: :9090\n")
	res, err := r.Reload(t.Context())
	require.NoError(t, err)
	_, body = get("/", "")
	assert.Equal(t, "hello again\n", body, "read from Config on every request")
	assert.Equal(t, slog.LevelDebug, level.Level(), "the flag still wins")
	var pending []string
	for _, c := range res.Snapshot.PendingRestart {
		pending = append(pending, c.Key)
	}
	assert.Equal(t, []string{"http.addr"}, pending, "the listener's address waits for a restart")
	assert.Equal(t, ":8080", cli.Serve.HTTP.Addr, "the listener keeps the startup config")

	code, body = get("/admin/config", "t0ken")
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"pending_restart"`)
	assert.NotContains(t, body, "t0ken")
	code, body = get("/metrics", "")
	assert.Equal(t, http.StatusOK, code, "metrics need no admin token")
	assert.Contains(t, body, "\nconfig_generation 2\n")
	assert.Contains(t, body, "\nconfig_pending_restart_keys 1\n")
	assert.Contains(t, body, "\nconfig_reload_failures_total 0\n")

	write("greeting: \"  \"\nadmin_token: t0ken\n")
	_, err = r.Reload(t.Context())
	require.ErrorIs(t, err, config.ErrValidation, "Validate refuses a blank greeting")
	_, body = get("/", "")
	assert.Equal(t, "hello again\n", body)
	_, body = get("/metrics", "")
	assert.Contains(t, body, "\nconfig_reload_failures_total 1\n", "a refused reload counts")
	assert.Contains(t, body, "\nconfig_generation 2\n", "and publishes nothing")
}

// The environment alone configures a command, and Validate judges the
// loaded config — the environment's blank greeting — not Kong's defaults.
func TestServiceEnvironmentOnly(t *testing.T) {
	t.Setenv("APP_ADMIN_TOKEN", "t0ken")
	t.Setenv("APP_GREETING", "from the environment")
	cli, _, _, err := parse(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"), "print")
	require.NoError(t, err)
	assert.Equal(t, "from the environment", cli.Print.Greeting)

	t.Setenv("APP_GREETING", " ")
	_, _, _, err = parse(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"), "print")
	require.ErrorIs(t, err, config.ErrValidation, "the loaded greeting is blank, though Kong's default is not")
}

// The commands that hold no config run without one: no admin token here.
func TestServiceCommandsWithoutConfig(t *testing.T) {
	for _, command := range []string{"template", "schema"} {
		_, _, _, err := parse(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"), command)
		require.NoError(t, err, command)
	}
}

// The config file's JSON Schema is a valid Draft 2020-12 schema, as an
// independent validator reads it, that accepts a good file and refuses an
// unknown key and a value outside a oneof.
func TestServiceSchema(t *testing.T) {
	raw, err := inspect.JSONSchema[AppConfig]()
	require.NoError(t, err)
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("service.schema.json", doc))
	schema, err := c.Compile("service.schema.json")
	require.NoError(t, err, "the schema must be valid against the Draft 2020-12 metaschema")

	tests := []struct {
		name  string
		file  string
		valid bool
	}{
		{name: "every section", file: `{"greeting": "hi", "admin_token": "t", "log": {"level": "warn"}, "http": {"addr": ":9090", "read_header_timeout": "2s"}}`, valid: true},
		{name: "outside the oneof", file: `{"log": {"level": "loud"}}`},
		{name: "a key no field takes", file: `{"greting": "hi"}`},
		{name: "a duration written as a number", file: `{"http": {"read_header_timeout": 5}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := jsonschema.UnmarshalJSON(strings.NewReader(tt.file))
			require.NoError(t, err)
			err = schema.Validate(v)
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}
