//go:build integration

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// allowOrigin answers the CORS preflights of pages at origin, and lets them
// read next's answers: the policy ../../docs/http-errors.md gives for the
// list transports. It goes outside the API's authentication, as a browser
// sends a preflight without credentials.
func allowOrigin(origin string, next http.Handler) http.Handler {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		from := r.Header.Get("Origin")
		if from != origin {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Expose-Headers", "Accept-Query, ETag")
		asked := r.Header.Get("Access-Control-Request-Method")
		if r.Method == http.MethodOptions && asked != "" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, QUERY, POST")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, If-None-Match")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
	return handler
}

// A page at an allowed origin lists products by QUERY: the preflight, which
// carries no credential, allows the method and the header fields the request
// needs, and the answer can be read. Without the middleware, and for another
// origin, the preflight is the API's 401 and the browser sends no QUERY.
func TestCORS_AnAllowedPageSendsQUERY(t *testing.T) {
	const page = "https://app.example.com"
	api := sqliteBackend().server(t)
	srv := httptest.NewServer(allowOrigin(page, api.Config.Handler))
	t.Cleanup(srv.Close)

	// send is the status and header of the answer to a page at origin.
	send := func(t *testing.T, base, method, origin, body string, header map[string]string) (int, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, base+productsPath, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Origin", origin)
		for name, value := range header {
			req.Header.Set(name, value)
		}
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		return res.StatusCode, res.Header
	}
	preflight := map[string]string{"Access-Control-Request-Method": "QUERY", "Access-Control-Request-Headers": "authorization,content-type"}

	status, allowed := send(t, srv.URL, http.MethodOptions, page, "", preflight)
	assert.Equal(t, http.StatusNoContent, status)
	assert.Equal(t, page, allowed.Get("Access-Control-Allow-Origin"))
	methods := strings.Split(allowed.Get("Access-Control-Allow-Methods"), ", ")
	assert.Contains(t, methods, "QUERY")
	fields := strings.Split(allowed.Get("Access-Control-Allow-Headers"), ", ")
	assert.Subset(t, fields, []string{"Authorization", "Content-Type"})

	status, listed := send(t, srv.URL, "QUERY", page, `{"page_size":2}`, map[string]string{"Authorization": "Bearer " + api.token, "Content-Type": "application/json"})
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, page, listed.Get("Access-Control-Allow-Origin"))
	assert.NotEmpty(t, listed.Get("ETag"))
	assert.Contains(t, listed.Values("Vary"), "Origin")

	for _, refused := range []struct{ name, base, origin string }{
		{"another origin", srv.URL, "https://elsewhere.example.com"},
		{"no middleware", api.URL, page},
	} {
		status, header := send(t, refused.base, http.MethodOptions, refused.origin, "", preflight)
		assert.Equal(t, http.StatusUnauthorized, status, refused.name)
		assert.Empty(t, header.Get("Access-Control-Allow-Origin"), refused.name)
	}
}
