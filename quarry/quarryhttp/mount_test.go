//go:build unit

package quarryhttp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// fetched is an answer, its body read and closed.
type fetched struct {
	status int
	header http.Header
	body   []byte
}

// do sends req to srv.
func do(t *testing.T, srv *httptest.Server, req *http.Request) fetched {
	t.Helper()
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	got := fetched{status: resp.StatusCode, header: resp.Header, body: body}
	return got
}

// fetch sends a GET of path to srv with header.
func fetch(t *testing.T, srv *httptest.Server, path string, header map[string]string) fetched {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
	require.NoError(t, err)
	for name, value := range header {
		req.Header.Set(name, value)
	}
	got := do(t, srv, req)
	return got
}

// patterns is a router that keeps the patterns it is handed.
type patterns []string

func (p *patterns) Handle(pattern string, _ http.Handler) { *p = append(*p, pattern) }

func noAnswer(context.Context, exchange.Request) (exchange.Response, error) {
	res := exchange.Response{Status: http.StatusNoContent}
	return res, nil
}

// Each route is registered as METHOD path/route.Path, its parameters
// ServeMux wildcards; a path that is not "" or absolute, or ends in "/",
// is refused, as is no router.
func TestMount_RegistersEachRoute(t *testing.T) {
	b, err := quarryhttp.New()
	require.NoError(t, err)
	routes := []exchange.Route{
		{Method: "GET", Path: "", Serve: noAnswer},
		{Method: "POST", Path: "query", Serve: noAnswer},
		{Method: "GET", Path: "{warehouse_id}/{sku}", Params: []string{"warehouse_id", "sku"}, Serve: noAnswer},
		{Method: "POST", Path: "{warehouse_id}/{sku}/restore", Params: []string{"warehouse_id", "sku"}, Serve: noAnswer},
	}
	var got patterns
	require.NoError(t, b.Mount(&got, "/api/stock", routes))
	assert.Equal(t, patterns{"GET /api/stock", "POST /api/stock/query", "GET /api/stock/{warehouse_id}/{sku}", "POST /api/stock/{warehouse_id}/{sku}/restore"}, got)

	got = nil
	require.NoError(t, b.Mount(&got, "", []exchange.Route{{Method: "GET", Path: "schemas/{resource}", Params: []string{"resource"}, Serve: noAnswer}}))
	assert.Equal(t, patterns{"GET /schemas/{resource}"}, got)

	for _, path := range []string{"api", "/api/", "/"} {
		require.Error(t, b.Mount(&got, path, routes), path)
	}
	assert.Error(t, b.Mount(nil, "/api", routes))
}

// A request reads into exchange's values: the method, the collection's
// escaped path, each path parameter unescaped on its own, the query and the
// header; a route that reads no body is handed none.
func TestHandler_ReadsTheRequest(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec)
	var got exchange.Request
	route := exchange.Route{
		Method: "DELETE", Path: "{warehouse_id}/{sku}", Params: []string{"warehouse_id", "sku"},
		Serve: func(_ context.Context, req exchange.Request) (exchange.Response, error) {
			got = req
			res := exchange.Response{Status: http.StatusNoContent}
			return res, nil
		},
	}
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/api/stock", []exchange.Route{route}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/api/stock/w1/a%2Fb?x=1&x=2", http.NoBody)
	require.NoError(t, err)
	req.Header.Set("If-Match", `"t"`)
	resp := do(t, srv, req)
	require.Equal(t, http.StatusNoContent, resp.status)
	assert.Equal(t, "DELETE", got.Method)
	assert.Equal(t, "/api/stock", got.Collection)
	assert.Equal(t, []string{"w1", "a/b"}, got.Params, "%2F stays in its segment")
	assert.Equal(t, url.Values{"x": {"1", "2"}}, got.Query)
	assert.Equal(t, []string{`"t"`}, got.Header.Values("If-Match"))
	assert.Nil(t, got.Body)
	assert.Empty(t, rec.handled())
}

// What a route answers is sent: its answer, its problem, the application's
// error to the error handler, and a server failure it answered to the
// reporter beside the answer. A request whose query does not decode is
// refused before the route runs, and one whose route has no value for a
// parameter is the server's defect.
func TestHandler_AnswersEachOutcome(t *testing.T) {
	unauthenticated := errors.New("no bearer token")
	failure := errors.New("encoding failed")
	pe := core.NewError(filter.ECodeInvalidUUID, "invalid UUID")
	served := map[string]func(context.Context, exchange.Request) (exchange.Response, error){
		"answer": func(context.Context, exchange.Request) (exchange.Response, error) {
			res := exchange.Response{Status: http.StatusOK, Body: map[string]int{"n": 1}}
			return res, nil
		},
		"problem": func(context.Context, exchange.Request) (exchange.Response, error) {
			res, err := exchange.Problem(pe)
			return res, err
		},
		"application": func(context.Context, exchange.Request) (exchange.Response, error) {
			return exchange.Response{}, unauthenticated
		},
		"failure": func(context.Context, exchange.Request) (exchange.Response, error) {
			res := exchange.Response{Status: http.StatusInternalServerError, Body: client.Error{Code: "E2120", Message: "schema encoding failed"}}
			return res, failure
		},
	}
	var rec recorder
	b := newBinding(t, &rec)
	mux := http.NewServeMux()
	for name, serve := range served {
		require.NoError(t, b.Mount(mux, "/"+name, []exchange.Route{{Method: "GET", Path: "", Serve: serve}}))
	}
	mux.Handle("GET /unrouted", b.Handler(exchange.Route{Method: "GET", Path: "{id}", Params: []string{"id"}, Serve: served["answer"]}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	resp := fetch(t, srv, "/answer", nil)
	assert.Equal(t, http.StatusOK, resp.status)
	assert.JSONEq(t, `{"n":1}`, string(resp.body))

	resp = fetch(t, srv, "/problem", nil)
	assert.Equal(t, http.StatusBadRequest, resp.status)
	assert.Equal(t, client.CodeInvalidUUID, client.DecodeError(resp.status, resp.body).Code)

	resp = fetch(t, srv, "/application", nil)
	assert.Equal(t, http.StatusServiceUnavailable, resp.status)
	require.Len(t, rec.handled(), 1)
	require.ErrorIs(t, rec.handled()[0], unauthenticated)

	resp = fetch(t, srv, "/failure", nil)
	assert.Equal(t, http.StatusInternalServerError, resp.status)
	assert.JSONEq(t, `{"code":"E2120","message":"schema encoding failed"}`, string(resp.body))
	require.Len(t, rec.reported(), 1)
	require.ErrorIs(t, rec.reported()[0], failure)

	resp = fetch(t, srv, "/answer?filter=%zz", nil)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.status)
	assert.Equal(t, client.CodeInvalidListParam, client.DecodeError(resp.status, resp.body).Code)

	resp = fetch(t, srv, "/unrouted", nil)
	assert.Equal(t, http.StatusServiceUnavailable, resp.status)
	require.Len(t, rec.handled(), 2)
	assert.ErrorIs(t, rec.handled()[1], quarryhttp.ErrNoPathValue)
}

func TestMount_PreservesApplicationOptions(t *testing.T) {
	b, err := quarryhttp.New()
	require.NoError(t, err)
	for _, pattern := range []string{"OPTIONS /", "OPTIONS /products"} {
		t.Run(pattern, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Access-Control-Allow-Origin", "https://example.org")
				w.WriteHeader(http.StatusNoContent)
			})
			routes := []exchange.Route{{Method: "QUERY", Serve: noAnswer}}
			require.NoError(t, b.Mount(mux, "/products", routes))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/products", nil)
			req.Header.Set("Origin", "https://example.org")
			req.Header.Set("Access-Control-Request-Method", "QUERY")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			assert.Equal(t, http.StatusNoContent, w.Code)
			assert.Equal(t, "https://example.org", w.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}

func TestMount_QueryDiscovery(t *testing.T) {
	b, err := quarryhttp.New(quarryhttp.WithQueryDiscovery())
	require.NoError(t, err)
	mux := http.NewServeMux()
	query := exchange.Route{Method: "QUERY", Serve: noAnswer}
	create := exchange.Route{Method: "POST", Serve: noAnswer}
	require.NoError(t, b.Mount(mux, "/read", []exchange.Route{query}))
	require.NoError(t, b.Mount(mux, "/write", []exchange.Route{create}))
	custom := exchange.Route{Method: http.MethodOptions, Serve: noAnswer}
	require.NoError(t, b.Mount(mux, "/custom", []exchange.Route{query, custom}))

	for _, tt := range []struct {
		path         string
		status       int
		allow, types string
	}{
		{"/read", 204, "OPTIONS, QUERY", "application/json"},
		{"/write", 405, "POST", ""},
		{"/custom", 204, "", ""},
	} {
		t.Run(tt.path, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, tt.path, nil)
			w := httptest.NewRecorder()
			w.Header().Set("Access-Control-Allow-Methods", "QUERY")
			w.Header().Add("Vary", "Origin")
			mux.ServeHTTP(w, req)
			assert.Equal(t, tt.status, w.Code)
			assert.Equal(t, tt.allow, w.Header().Get("Allow"))
			assert.Equal(t, tt.types, w.Header().Get("Accept-Query"))
			assert.Equal(t, "QUERY", w.Header().Get("Access-Control-Allow-Methods"))
			assert.Contains(t, w.Header().Values("Vary"), "Origin")
			assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
		})
	}
}
