//go:build integration

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/filter"
)

// authenticatedRoutes are a request to every route that needs a token.
func authenticatedRoutes() []struct{ method, path, body string } {
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/api/products", ""},
		{"QUERY", "/api/products", `{"page_size":2}`},
		{http.MethodOptions, "/api/products", ""},
		{http.MethodPost, "/api/products/query", `{"page_size":2}`},
		{http.MethodGet, "/api/products?facets=category&page_size=0", ""},
		{http.MethodGet, "/api/products/p01", ""},
		{http.MethodPost, "/api/products", createdP14},
		{http.MethodPost, "/api/products", "[" + createdP14 + "]"},
		{http.MethodPut, "/api/products/p01", `{"name":"Laptop","category":"electronics","price":1}`},
		{http.MethodPatch, "/api/products/p01", `{"price":1}`},
		{http.MethodPatch, "/api/products?id[]=p01", `{"price":1}`},
		{http.MethodDelete, "/api/products/p01", ""},
		{http.MethodDelete, "/api/products?id[]=p01", ""},
		{http.MethodPost, "/api/products/p01/restore", ""},
		{http.MethodGet, "/api/schemas/products", ""},
		{http.MethodGet, "/api/schemas", ""},
	}
	return routes
}

// Every route but the readiness probe refuses a request without a token
// that verifies: 401 E4010 with a Bearer challenge, which names the token
// invalid when the request carried one. Nothing is written.
func TestAuth_EveryAPIRouteNeedsAToken(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		srv := b.server(t)
		expired, err := newTokens(testSigningKey, func() time.Time {
			now := testClock().Add(-2 * time.Hour)
			return now
		})
		require.NoError(t, err)
		stale, err := expired.mint(acmeEditor(), time.Hour)
		require.NoError(t, err)
		for _, tt := range []struct {
			name, token, challenge, message string
		}{
			{"no token", "", `Bearer realm="quarry-example"`, "a bearer token is required"},
			{"an invalid token", "v1.e30.AAAA", `Bearer realm="quarry-example", error="invalid_token"`, "the bearer token is not valid"},
			{"an expired token", stale, `Bearer realm="quarry-example", error="invalid_token", error_description="the token has expired"`, "the bearer token has expired"},
		} {
			for _, rt := range authenticatedRoutes() {
				req, err := http.NewRequestWithContext(t.Context(), rt.method, srv.URL+rt.path, strings.NewReader(rt.body))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				if tt.token != "" {
					req.Header.Set("Authorization", "Bearer "+tt.token)
				}
				res, err := srv.Client().Do(req)
				require.NoError(t, err)
				var body client.Error
				require.NoError(t, json.NewDecoder(res.Body).Decode(&body))
				require.NoError(t, res.Body.Close())
				assert.Equal(t, http.StatusUnauthorized, res.StatusCode, "%s: %s %s", tt.name, rt.method, rt.path)
				assert.Equal(t, tt.challenge, res.Header.Get("WWW-Authenticate"), "%s: %s %s", tt.name, rt.method, rt.path)
				assert.Equal(t, client.Error{Code: codeUnauthenticated, Message: tt.message}, body, "%s: %s %s", tt.name, rt.method, rt.path)
			}
		}
		var p page
		require.Equal(t, http.StatusOK, call(t, srv, http.MethodGet, "/api/products?id=p01", "", &p))
		require.Len(t, p.Items, 1)
		assert.NotEqual(t, 1.0, p.Items[0].Price, "a refused patch writes nothing")

		var ready map[string]any
		assert.Equal(t, http.StatusOK, call(t, srv.anonymous(), http.MethodGet, "/readyz", "", &ready), "the readiness probe needs no token")
	})
}

// A tenant's requests reach its own rows alone: its list, its facets, a
// relation filter through its own suppliers, and its patches. Another
// tenant's product is not found (E2101), alone or in a batch.
func TestAuth_ATenantReachesItsOwnProductsAlone(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		acme := b.server(t)
		globex := acme.as(t, principal{Tenant: tenantGlobex, User: "gus", Role: roleEditor})
		ids := func(p page) []string {
			var out []string
			for _, item := range p.Items {
				out = append(out, item.ID)
			}
			return out
		}

		var all page
		require.Equal(t, http.StatusOK, call(t, globex, http.MethodGet, "/api/products?include_total=exact", "", &all))
		assert.Equal(t, []string{"p13", "p12", "p11"}, ids(all))
		require.NotNil(t, all.PageInfo.TotalCount)
		assert.Equal(t, int64(3), *all.PageInfo.TotalCount)
		require.Equal(t, http.StatusOK, call(t, acme, http.MethodGet, "/api/products?include_total=exact", "", &all))
		require.NotNil(t, all.PageInfo.TotalCount)
		assert.Equal(t, int64(acmeProducts()), *all.PageInfo.TotalCount)

		german := url.Values{filter.ParamFilter: {`{"supplier":{"$is":{"country":"DE"}}}`}}.Encode()
		var de page
		require.Equal(t, http.StatusOK, call(t, globex, http.MethodGet, "/api/products?"+german, "", &de))
		assert.Equal(t, []string{"p12", "p11"}, ids(de), "globex's German supplier's products")
		require.Equal(t, http.StatusOK, call(t, acme, http.MethodGet, "/api/products?"+german, "", &de))
		assert.Equal(t, []string{"p09", "p05", "p03", "p01"}, ids(de), "acme's German supplier's products")

		var facets client.FacetsAnswer
		require.Equal(t, http.StatusOK, call(t, globex, http.MethodGet, "/api/products?facets=supplier_id&page_size=0", "", &facets))
		assert.Equal(t, map[string][]client.FacetBucket{"supplier_id": {{Key: "s04", Count: 2}, {Key: "s05", Count: 1}}}, facets.Facets)

		var missing client.Error
		require.Equal(t, http.StatusNotFound, call(t, globex, http.MethodPatch, "/api/products/p01", `{"price":1}`, &missing))
		assert.Equal(t, client.Error{Code: client.CodeNotFound, Message: "the scope reaches no row with this key"}, missing)
		var batch client.PatchAnswer[Product]
		require.Equal(t, http.StatusOK, call(t, globex, http.MethodPatch, "/api/products?id[]=p01&id[]=p11", `{"price":2}`, &batch))
		require.Len(t, batch.Updated, 1)
		assert.Equal(t, "p11", batch.Updated[0].ID)
		assert.Equal(t, []client.Failure{{ID: "p01", Code: string(client.CodeNotFound), Error: "the scope reaches no row with key p01"}}, batch.Failed)

		var p01 page
		require.Equal(t, http.StatusOK, call(t, acme, http.MethodGet, "/api/products?id=p01", "", &p01))
		require.Len(t, p01.Items, 1)
		assert.InDelta(t, seedProducts()[0].price, p01.Items[0].Price, 0, "globex wrote nothing of acme's")
	})
}

// The pricing role patches a product's price and nothing else, alone or in
// a batch; the editor patches every patchable member.
func TestAuth_PricingWritesThePriceAlone(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		editor := b.server(t)
		pricing := editor.as(t, principal{Tenant: tenantAcme, User: "pat", Role: rolePricing})

		var res client.PatchAnswer[Product]
		require.Equal(t, http.StatusOK, call(t, pricing, http.MethodPatch, "/api/products/p02", `{"price":24}`, &res))
		require.Len(t, res.Updated, 1)
		assert.InDelta(t, 24.0, res.Updated[0].Price, 0)

		for _, tt := range []struct{ path, body, field string }{
			{"/api/products/p02", `{"name":"Mouse"}`, "name"},
			{"/api/products/p02", `{"labels":{"brand":"other"}}`, "labels"},
			{"/api/products/p02", `{"price":25,"category":"home"}`, "category"},
			{"/api/products?id[]=p02&id[]=p03", `{"name":"Mouse"}`, "name"},
		} {
			var refused client.Error
			assert.Equal(t, http.StatusUnprocessableEntity, call(t, pricing, http.MethodPatch, tt.path, tt.body, &refused), tt.body)
			assert.Equal(t, client.CodePatchPolicyForbidden, refused.Code, "%s: %s", tt.body, refused.Message)
			assert.Equal(t, map[string]any{"field": tt.field}, refused.Details, tt.body)
		}
		var p page
		require.Equal(t, http.StatusOK, call(t, editor, http.MethodGet, "/api/products?id=p02", "", &p))
		require.Len(t, p.Items, 1)
		assert.Equal(t, seedProducts()[1].name, p.Items[0].Name, "a refused patch writes nothing")
		assert.InDelta(t, 24.0, p.Items[0].Price, 0)

		require.Equal(t, http.StatusOK, call(t, editor, http.MethodPatch, "/api/products/p02", `{"name":"Mouse","category":"home"}`, &res))
		require.Len(t, res.Updated, 1)
		assert.Equal(t, "Mouse", res.Updated[0].Name)
		assert.Equal(t, "home", res.Updated[0].Category)
	})
}

// The request entry of an authenticated request, and every entry logged
// under it, names its tenant, user and role; a refused request's names
// none, and says why at debug.
func TestAuth_TheRequestLogNamesThePrincipal(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		db := b.open(t)
		var logs bytes.Buffer
		h, err := newServer(db, db.catalog, testTokens(t), newLogger(&logs, slog.LevelDebug), 5*time.Second, rand.Text, testMetricsOnly(t))
		require.NoError(t, err)
		serve := func(principal *principal) map[string]any {
			t.Helper()
			logs.Reset()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/products?page_size=1", nil)
			if principal != nil {
				authorize(t, req, *principal)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			var entry map[string]any
			for line := range strings.Lines(logs.String()) {
				var e map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &e), line)
				if e["msg"] == "request" {
					entry = e
				}
			}
			require.NotNil(t, entry, logs.String())
			return entry
		}

		pat := principal{Tenant: tenantAcme, User: "pat", Role: rolePricing}
		entry := serve(&pat)
		assert.EqualValues(t, http.StatusOK, entry["status"])
		assert.Equal(t, "acme", entry["tenant"])
		assert.Equal(t, "pat", entry["user_id"])
		assert.Equal(t, "pricing", entry["role"])

		entry = serve(nil)
		assert.EqualValues(t, http.StatusUnauthorized, entry["status"])
		assert.NotContains(t, entry, "tenant")
		assert.NotContains(t, entry, "user_id")
		assert.Contains(t, logs.String(), `"msg":"request not authenticated"`)
		assert.Contains(t, logs.String(), `"error":"no bearer token"`)
	})
}
