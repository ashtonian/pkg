//go:build unit

package quarryhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/httpjson"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

type widget struct {
	ID   string `json:"id"   db:"id"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

// schemaServer serves reg's schema routes below /api through a binding
// with rec's reporter and error handler.
func schemaServer(t *testing.T, rec *recorder, reg *quarry.SchemaRegistry, middleware func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	routes, err := exchange.SchemaRoutes(reg)
	require.NoError(t, err)
	mux := http.NewServeMux()
	require.NoError(t, newBinding(t, rec).Mount(mux, "/api", routes))
	var handler http.Handler = mux
	if middleware != nil {
		handler = middleware(mux)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func widgetRegistry(t *testing.T) *quarry.SchemaRegistry {
	t.Helper()
	reg := quarry.NewSchemaRegistry()
	for _, table := range []string{"widgets", "gadgets"} {
		res, err := quarry.New[widget](onSQLite, table)
		require.NoError(t, err)
		require.NoError(t, quarry.RegisterResource(reg, res))
	}
	return reg
}

// A resource's document is the bytes its encoding gives, its revision its
// ETag; the list holds every document; a resource the registry lacks is
// E2078. None of them is a failure to report.
func TestSchemaRoutes_AnswerTheRegistrysDocuments(t *testing.T) {
	reg := widgetRegistry(t)
	var rec recorder
	srv := schemaServer(t, &rec, reg, nil)

	resp := fetch(t, srv, "/api/schemas/widgets", nil)
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, "application/json", resp.header.Get("Content-Type"))
	assert.Equal(t, strconv.Itoa(len(resp.body)), resp.header.Get("Content-Length"))
	want, err := httpjson.Encode(reg.SchemaFor("widgets"))
	require.NoError(t, err)
	assert.Equal(t, string(want), string(resp.body), "the cached document is the bytes encoding the document gives")
	assert.Equal(t, `"`+reg.SchemaFor("widgets").Revision+`"`, resp.header.Get("ETag"))
	assert.Equal(t, []string{"Prefer"}, resp.header.Values("Vary"))
	assert.Empty(t, resp.header.Values("Cache-Control"), "caching a document that is every request's stays the application's")

	resp = fetch(t, srv, "/api/schemas/nope", nil)
	assert.Equal(t, http.StatusNotFound, resp.status)
	refused := client.DecodeError(resp.status, resp.body)
	assert.Equal(t, client.CodeSchemaNotFound, refused.Code)
	assert.Equal(t, "nope", refused.Details["resource"])

	resp = fetch(t, srv, "/api/schemas", nil)
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, strconv.Itoa(len(resp.body)), resp.header.Get("Content-Length"))
	list := struct {
		Schemas []*quarry.SchemaResponse `json:"schemas"`
	}{Schemas: []*quarry.SchemaResponse{reg.SchemaFor("gadgets"), reg.SchemaFor("widgets")}}
	want, err = httpjson.Encode(list)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(resp.body), "the cached documents are the bytes encoding the list gives")
	assert.Empty(t, resp.header.Get("ETag"), "the list has no entity tag of its own")
	assert.Empty(t, resp.header.Values("Cache-Control"), "no resource has views")

	assert.Empty(t, rec.reported())
	assert.Empty(t, rec.handled())
}

// A document reaches a codec's client through the codec, the same document
// as JSON's.
func TestSchemaRoutes_AnswerThroughACodec(t *testing.T) {
	reg := widgetRegistry(t)
	routes, err := exchange.SchemaRoutes(reg)
	require.NoError(t, err)
	var rec recorder
	b := newBinding(t, &rec, quarryhttp.WithCodec(testCodec{media: "application/x-test"}))
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/api", routes))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	resp := fetch(t, srv, "/api/schemas/widgets", map[string]string{"Accept": "application/x-test"})
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, "application/x-test", resp.header.Get("Content-Type"))
	assert.Equal(t, []string{"Accept", "Prefer"}, resp.header.Values("Vary"))
	want, err := json.Marshal(reg.SchemaFor("widgets"))
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(resp.body))
}

// A body that cannot be written once its status is sent changes nothing
// the client sees; it reaches the reporter as the write error, not as
// E2120.
func TestSchemaRoutes_ReportWriteErrors(t *testing.T) {
	reg := widgetRegistry(t)
	routes, err := exchange.SchemaRoutes(reg)
	require.NoError(t, err)
	for _, route := range routes {
		t.Run(route.Path, func(t *testing.T) {
			var rec recorder
			b := newBinding(t, &rec)
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/schemas/widgets", nil)
			r.SetPathValue("resource", "widgets")
			w := &failingWriter{header: http.Header{}}
			b.Handler(route).ServeHTTP(w, r)

			assert.Equal(t, http.StatusOK, w.status)
			require.Len(t, rec.reported(), 1)
			require.ErrorIs(t, rec.reported()[0], io.ErrClosedPipe)
			assert.NotErrorIs(t, rec.reported()[0], quarry.ECodeSchemaEncodingFailed)
		})
	}
}

// gizmo has a JSON document a tenant's view declares paths into.
type gizmo struct {
	ID     string          `json:"id"     db:"id"`
	Custom json.RawMessage `json:"custom" db:"custom" quarry:"filter"`
}

// tenantKey carries the tenant a request's middleware found, as an
// application's authentication would.
type tenantKey struct{}

// tenantServer serves the schema routes of a registry whose gizmos each
// tenant sees through its view: tenant t1 declares custom.tier, t2
// custom.tier too, and t3 custom.rank; no tenant sees the base resource,
// and the tenant "missing" is a parse error the view function chose. Its
// middleware sets the Cache-Control X-Cache-Control names, as an
// application's own caching would.
func tenantServer(t *testing.T, rec *recorder, viewErr error) (*httptest.Server, *quarry.Resource[gizmo]) {
	t.Helper()
	gizmos, err := quarry.New[gizmo](onSQLite, "gizmos")
	require.NoError(t, err)
	others, err := quarry.New[gizmo](onSQLite, "gizmos")
	require.NoError(t, err)
	tier := filter.PathDecl{Path: "custom.tier", Type: core.FieldTypeString, Sort: true}
	decls := map[string]filter.PathDecl{"t1": tier, "t2": tier, "t3": {Path: "custom.rank", Type: core.FieldTypeInt}}
	view := func(ctx context.Context) (*quarry.Resource[gizmo], error) {
		tenant, _ := ctx.Value(tenantKey{}).(string)
		switch tenant {
		case "":
			return gizmos, nil
		case "failing":
			return nil, viewErr
		case "missing":
			missing := core.NewError(quarry.ECodeSchemaNotFound, "no tenant missing")
			return nil, missing
		case "other":
			return others, nil
		}
		viewed, withPathsErr := gizmos.WithPaths(decls[tenant])
		return viewed, withPathsErr
	}
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(reg, gizmos, view))
	middleware := func(next http.Handler) http.Handler {
		handler := func(w http.ResponseWriter, r *http.Request) {
			own := r.Header.Get("X-Cache-Control")
			if own != "" {
				w.Header().Set("Cache-Control", own)
			}
			ctx := context.WithValue(r.Context(), tenantKey{}, r.Header.Get("X-Tenant"))
			next.ServeHTTP(w, r.WithContext(ctx))
		}
		tenanted := http.HandlerFunc(handler)
		return tenanted
	}
	srv := schemaServer(t, rec, reg, middleware)
	return srv, gizmos
}

func schemaOf(t *testing.T, body []byte) quarry.SchemaResponse {
	t.Helper()
	var doc quarry.SchemaResponse
	require.NoError(t, json.Unmarshal(body, &doc))
	return doc
}

// Each request is served the document of its own view, identified by the
// paths the view declares, with its revision as the ETag.
func TestSchemaRoutes_ServeTheRequestsView(t *testing.T) {
	var rec recorder
	srv, gizmos := tenantServer(t, &rec, nil)

	unviewed := fetch(t, srv, "/api/schemas/gizmos", nil)
	require.Equal(t, http.StatusOK, unviewed.status)
	base := schemaOf(t, unviewed.body)
	assert.NotContains(t, base.Filter.Fields, "custom.tier")
	assert.Equal(t, `"`+base.Revision+`"`, unviewed.header.Get("ETag"))
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResource(reg, gizmos))
	assert.Equal(t, reg.SchemaFor("gizmos"), &base, "the base resource's document, as SchemaFor serves it")

	revisions := map[string]string{}
	for _, tenant := range []string{"t1", "t2", "t3"} {
		resp := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": tenant})
		require.Equal(t, http.StatusOK, resp.status, "%s: %s", tenant, resp.body)
		doc := schemaOf(t, resp.body)
		assert.Equal(t, "gizmos", doc.Resource, "a view is its resource's")
		assert.Len(t, doc.Revision, 32)
		assert.Equal(t, `"`+doc.Revision+`"`, resp.header.Get("ETag"))
		revisions[tenant] = doc.Revision
		if tenant != "t3" {
			assert.Contains(t, doc.Filter.Fields, "custom.tier")
			assert.Contains(t, doc.Sort.Fields, "custom.tier")
		}
	}
	assert.Equal(t, revisions["t1"], revisions["t2"], "views that declare the same paths share their revision")
	assert.NotEqual(t, revisions["t1"], revisions["t3"])
	assert.NotEqual(t, revisions["t1"], base.Revision)
	again := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1"})
	assert.Equal(t, revisions["t1"], schemaOf(t, again.body).Revision, "a view built again has the same revision")

	listed := fetch(t, srv, "/api/schemas", map[string]string{"X-Tenant": "t3"})
	require.Equal(t, http.StatusOK, listed.status)
	var list struct {
		Schemas []quarry.SchemaResponse `json:"schemas"`
	}
	require.NoError(t, json.Unmarshal(listed.body, &list))
	require.Len(t, list.Schemas, 1)
	assert.Equal(t, revisions["t3"], list.Schemas[0].Revision, "the list serves each resource as the request sees it")
	assert.Empty(t, rec.reported())
}

// A GET or a HEAD whose If-None-Match names the document's ETag is answered
// 304 with no body, as RFC 9110 has it.
func TestSchemaRoutes_AnswerAConditionalGET(t *testing.T) {
	var rec recorder
	srv, _ := tenantServer(t, &rec, nil)
	first := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1"})
	etag := first.header.Get("ETag")
	require.NotEmpty(t, etag)

	for _, header := range []string{etag, "W/" + etag, `"x", ` + etag, `"a,b",` + etag, "*"} {
		resp := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1", "If-None-Match": header})
		assert.Equal(t, http.StatusNotModified, resp.status, header)
		assert.Empty(t, resp.body, header)
		assert.Equal(t, etag, resp.header.Get("ETag"), header)
	}
	for _, header := range []string{`"x"`, `"a,` + etag[1:], etag[1 : len(etag)-1], `W/"x"`} {
		resp := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1", "If-None-Match": header})
		assert.Equal(t, http.StatusOK, resp.status, header)
		assert.NotEmpty(t, resp.body, header)
	}
	head, err := http.NewRequestWithContext(t.Context(), http.MethodHead, srv.URL+"/api/schemas/gizmos", nil)
	require.NoError(t, err)
	head.Header.Set("X-Tenant", "t1")
	head.Header.Set("If-None-Match", etag)
	assert.Equal(t, http.StatusNotModified, do(t, srv, head).status, "a HEAD revalidates as its GET does")
	other := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t3", "If-None-Match": etag})
	assert.Equal(t, http.StatusOK, other.status, "another view's document is another representation")
	assert.Empty(t, rec.reported())
}

// Every answer of a resource registered with views, its view's document,
// the 304 that revalidates it and the view function's error alike, is kept
// out of shared caches and revalidated by a private one, on both routes,
// when the application set no Cache-Control of its own.
func TestSchemaRoutes_KeepAViewsAnswersOutOfSharedCaches(t *testing.T) {
	var rec recorder
	srv, _ := tenantServer(t, &rec, nil)
	for _, path := range []string{"/api/schemas/gizmos", "/api/schemas"} {
		for _, tenant := range []string{"", "t1", "missing"} {
			resp := fetch(t, srv, path, map[string]string{"X-Tenant": tenant})
			assert.Equal(t, "private, no-cache", resp.header.Get("Cache-Control"), "%s for %q: %d", path, tenant, resp.status)
		}
	}
	etag := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1"}).header.Get("ETag")
	resp := fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "t1", "If-None-Match": etag})
	require.Equal(t, http.StatusNotModified, resp.status)
	assert.Equal(t, "private, no-cache", resp.header.Get("Cache-Control"), "a 304 carries the Cache-Control its 200 does")
	assert.Equal(t, etag, resp.header.Get("ETag"))
	assert.Empty(t, rec.reported())
}

// A Cache-Control the application set before the route is the answer's,
// on both routes, the 304 and the view function's error too.
func TestSchemaRoutes_KeepTheApplicationsCacheControl(t *testing.T) {
	var rec recorder
	srv, _ := tenantServer(t, &rec, nil)
	own := map[string]string{"X-Tenant": "t1", "X-Cache-Control": "private, max-age=60"}
	for _, path := range []string{"/api/schemas/gizmos", "/api/schemas"} {
		resp := fetch(t, srv, path, own)
		require.Equal(t, http.StatusOK, resp.status, path)
		assert.Equal(t, []string{"private, max-age=60"}, resp.header.Values("Cache-Control"), path)
	}
	etag := fetch(t, srv, "/api/schemas/gizmos", own).header.Get("ETag")
	own["If-None-Match"] = etag
	resp := fetch(t, srv, "/api/schemas/gizmos", own)
	require.Equal(t, http.StatusNotModified, resp.status)
	assert.Equal(t, []string{"private, max-age=60"}, resp.header.Values("Cache-Control"))
	resp = fetch(t, srv, "/api/schemas/gizmos", map[string]string{"X-Tenant": "missing", "X-Cache-Control": "no-store"})
	require.Equal(t, http.StatusNotFound, resp.status)
	assert.Equal(t, []string{"no-store"}, resp.header.Values("Cache-Control"), "the view's error keeps it too")
	assert.Empty(t, rec.reported())
}

// A view function's parse error is answered as its problem; any other
// failure is 500 E2121 with the catalog message, its cause going to the
// reporter alone.
func TestSchemaRoutes_AnswerAViewThatFails(t *testing.T) {
	cause := errors.New("loading tenant settings: connection refused")
	for _, path := range []string{"/api/schemas/gizmos", "/api/schemas"} {
		t.Run(path, func(t *testing.T) {
			var rec recorder
			srv, _ := tenantServer(t, &rec, cause)

			resp := fetch(t, srv, path, map[string]string{"X-Tenant": "missing"})
			assert.Equal(t, http.StatusNotFound, resp.status)
			assert.JSONEq(t, `{"code":"E2078","message":"no tenant missing"}`, string(resp.body))
			assert.Empty(t, rec.reported(), "a parse error is the answer, not a failure")

			reported := 0
			for tenant, want := range map[string]error{"failing": cause, "other": nil} {
				resp = fetch(t, srv, path, map[string]string{"X-Tenant": tenant})
				assert.Equal(t, http.StatusInternalServerError, resp.status, tenant)
				assert.Empty(t, resp.header.Get("ETag"), tenant)
				assert.JSONEq(t, `{"code":"E2121","message":"schema view failed"}`, string(resp.body), tenant)
				reported++
				errs := rec.reported()
				require.Len(t, errs, reported, tenant)
				last := errs[reported-1]
				require.ErrorIs(t, last, quarry.ECodeSchemaViewFailed, tenant)
				if want != nil {
					require.ErrorIs(t, last, want)
				} else {
					require.ErrorContains(t, last, "quarry: gizmos: view: the view function returned a resource that is neither gizmos nor a view of it")
				}
			}
			assert.Empty(t, rec.handled())
		})
	}
}

// A resource route whose scope names a tenant, on a resource that declares
// neither TenantColumn nor Global, is 500 E2122 with the catalog message,
// ErrTenantUnbound going to the reporter alone and nothing to the error
// handler.
func TestHandler_AnswersAnUnboundTenant(t *testing.T) {
	widgets, err := quarry.New[widget](onSQLite, "widgets")
	require.NoError(t, err)
	tenanted := func(context.Context, exchange.Request) (quarry.Scope, error) {
		scope := quarry.Scope{Tenant: "t-44"}
		return scope, nil
	}
	routes, err := exchange.Routes(widgets, tenanted)
	require.NoError(t, err)
	var rec recorder
	mux := http.NewServeMux()
	require.NoError(t, newBinding(t, &rec).Mount(mux, "/api/widgets", routes))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	resp := fetch(t, srv, "/api/widgets", nil)
	assert.Equal(t, http.StatusInternalServerError, resp.status)
	assert.JSONEq(t, `{"code":"E2122","message":"tenant scope unbound"}`, string(resp.body))
	errs := rec.reported()
	require.Len(t, errs, 1)
	require.ErrorIs(t, errs[0], quarry.ErrTenantUnbound)
	require.ErrorContains(t, errs[0], "quarry: widgets: ")
	assert.Empty(t, rec.handled())
}
