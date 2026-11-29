//go:build unit

package parsehttp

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

	"github.com/ashtonian/pkg/parse"
	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/internal/httpjson"
)

type widget struct {
	ID   string `json:"id"   db:"id"`
	Name string `json:"name" db:"name" parse:"filter"`
}

func widgetRegistry(t *testing.T) *parse.SchemaRegistry {
	t.Helper()
	widgets, err := parse.NewResource[widget](onSQLite, "widgets")
	require.NoError(t, err)
	reg := parse.NewSchemaRegistry()
	require.NoError(t, parse.RegisterResource(reg, widgets))
	return reg
}

// errorRecorder is a WithErrorHandler hook that keeps what it is handed.
type errorRecorder struct {
	reqs []*http.Request
	errs []error
}

func (e *errorRecorder) handle(r *http.Request, err error) {
	e.reqs = append(e.reqs, r)
	e.errs = append(e.errs, err)
}

// Schema discovery answers with the schema, or the error body the SDKs read;
// neither is a failure to report.
func TestSchemaHandler(t *testing.T) {
	reg := widgetRegistry(t)
	var hook errorRecorder
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/{resource}/schema", SchemaHandler(reg, WithErrorHandler(hook.handle)))
	mux.HandleFunc("GET /api/resources", SchemaHandler(reg, WithErrorHandler(hook.handle)))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/widgets/schema", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, strconv.Itoa(rec.Body.Len()), rec.Header().Get("Content-Length"))
	var schema parse.SchemaResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &schema))
	assert.Contains(t, schema.Filter.Fields, "name")
	want, err := httpjson.Encode(reg.SchemaFor("widgets"))
	require.NoError(t, err)
	assert.Equal(t, string(want), rec.Body.String(), "the cached document is the bytes encoding the document gives")
	assert.Empty(t, rec.Header().Values("Cache-Control"), "caching a document that is every request's stays the application's")

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/nope/schema", nil))
	assert.Equal(t, http.StatusNotFound, rec.Code)
	var body Body
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, parse.ECodeSchemaNotFound.String(), body.Code)
	assert.Equal(t, "nope", body.Details["resource"])

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/resources", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"resources": ["widgets"]}`, rec.Body.String())
	assert.Empty(t, rec.Header().Values("Cache-Control"))

	assert.Empty(t, hook.errs)
}

func TestSchemaListHandler(t *testing.T) {
	reg := widgetRegistry(t)
	gadgets, err := parse.NewResource[widget](onSQLite, "gadgets")
	require.NoError(t, err)
	require.NoError(t, parse.RegisterResource(reg, gadgets))
	var hook errorRecorder

	rec := httptest.NewRecorder()
	SchemaListHandler(reg, WithErrorHandler(hook.handle)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/schemas", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, strconv.Itoa(rec.Body.Len()), rec.Header().Get("Content-Length"))
	var list struct {
		Schemas []*parse.SchemaResponse `json:"schemas"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Schemas, 2)
	assert.Equal(t, "gadgets", list.Schemas[0].Resource)
	assert.Equal(t, "widgets", list.Schemas[1].Resource)
	list.Schemas = []*parse.SchemaResponse{reg.SchemaFor("gadgets"), reg.SchemaFor("widgets")}
	want, err := httpjson.Encode(list)
	require.NoError(t, err)
	assert.Equal(t, string(want), rec.Body.String(), "the cached documents are the bytes encoding the list gives")
	assert.Empty(t, rec.Header().Values("Cache-Control"), "no resource has views")
	assert.Empty(t, hook.errs)
}

// A body that cannot be written after its status is sent changes nothing
// the client sees; it reaches the hook as the write error, not as E2120.
func TestSchemaHandlers_ReportWriteErrors(t *testing.T) {
	reg := widgetRegistry(t)
	for name, handler := range map[string]func(*parse.SchemaRegistry, ...Option) http.HandlerFunc{
		"schema": SchemaHandler,
		"list":   SchemaListHandler,
	} {
		t.Run(name, func(t *testing.T) {
			var hook errorRecorder
			w := &failingWriter{header: http.Header{}}
			req := httptest.NewRequest(http.MethodGet, "/api/schemas", nil)
			handler(reg, WithErrorHandler(hook.handle)).ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.status)
			require.Len(t, hook.errs, 1)
			assert.Same(t, req, hook.reqs[0])
			assert.ErrorIs(t, hook.errs[0], io.ErrClosedPipe)
			assert.False(t, errors.Is(hook.errs[0], parse.ECodeSchemaEncodingFailed))
		})
	}
}

// Without a hook a write error is dropped; the handler still answers.
func TestSchemaHandler_WithoutErrorHandler(t *testing.T) {
	w := &failingWriter{header: http.Header{}}
	SchemaHandler(widgetRegistry(t)).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/schemas", nil))
	assert.Equal(t, http.StatusOK, w.status)
}

var errUnencodable = errors.New("unencodable member")

// unencodableSchema stands in for a schema document that cannot be encoded;
// no document SchemaFor builds can fail, so the test reaches the handlers'
// writer directly.
type unencodableSchema struct{}

func (unencodableSchema) MarshalJSON() ([]byte, error) { return nil, errUnencodable }

// A document that fails to encode is answered 500/E2120 before any of it is
// written, and its cause reaches the hook, never the client.
func TestSchemaHandler_EncodingFailure(t *testing.T) {
	var hook errorRecorder
	o := newOptions([]Option{WithErrorHandler(hook.handle)})
	req := httptest.NewRequest(http.MethodGet, "/api/widgets/schema", nil)
	rec := httptest.NewRecorder()

	o.serveSchema(rec, req, http.StatusOK, unencodableSchema{})

	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, strconv.Itoa(rec.Body.Len()), rec.Header().Get("Content-Length"))
	var body Body
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, Body{Code: "E2120", Message: "schema encoding failed"}, body)

	require.Len(t, hook.errs, 1)
	assert.Same(t, req, hook.reqs[0])
	assert.ErrorIs(t, hook.errs[0], parse.ECodeSchemaEncodingFailed)
	assert.ErrorIs(t, hook.errs[0], errUnencodable)
	var marshalErr *json.MarshalerError
	assert.ErrorAs(t, hook.errs[0], &marshalErr)
}

// gizmo has a JSON document a tenant's view declares paths into.
type gizmo struct {
	ID     string          `json:"id"     db:"id"`
	Custom json.RawMessage `json:"custom" db:"custom" parse:"filter"`
}

// tenantKey carries the tenant a request's middleware found, as an
// application's authentication would.
type tenantKey struct{}

// tenantServer serves the schema routes of a registry whose gizmos each
// tenant sees through its view: tenant t1 declares custom.tier, t2
// custom.tier too, and t3 custom.rank; no tenant sees the base resource,
// and the tenant "missing" is a parse error the view function chose.
func tenantServer(t *testing.T, hook *errorRecorder, viewErr error) (*httptest.Server, *parse.Resource[gizmo]) {
	t.Helper()
	gizmos, err := parse.NewResource[gizmo](onSQLite, "gizmos")
	require.NoError(t, err)
	others, err := parse.NewResource[gizmo](onSQLite, "gizmos")
	require.NoError(t, err)
	tier := filter.PathDecl{Path: "custom.tier", Type: core.FieldTypeString, Sort: true}
	decls := map[string]filter.PathDecl{"t1": tier, "t2": tier, "t3": {Path: "custom.rank", Type: core.FieldTypeInt}}
	view := func(ctx context.Context) (*parse.Resource[gizmo], error) {
		tenant, _ := ctx.Value(tenantKey{}).(string)
		switch tenant {
		case "":
			return gizmos, nil
		case "failing":
			return nil, viewErr
		case "missing":
			newErrorErr := core.NewError(parse.ECodeSchemaNotFound, "no tenant missing")
			return nil, newErrorErr
		case "other":
			return others, nil
		}
		view, withPathsErr := gizmos.WithPaths(decls[tenant])
		return view, withPathsErr
	}
	reg := parse.NewSchemaRegistry()
	require.NoError(t, parse.RegisterResourceViews(reg, gizmos, view))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{resource}/schema", SchemaHandler(reg, WithErrorHandler(hook.handle)))
	mux.HandleFunc("GET /schemas", SchemaListHandler(reg, WithErrorHandler(hook.handle)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The application's own caching, as a middleware sets it.
		own := r.Header.Get("X-Cache-Control")
		if own != "" {
			w.Header().Set("Cache-Control", own)
		}
		ctx := context.WithValue(r.Context(), tenantKey{}, r.Header.Get("X-Tenant"))
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv, gizmos
}

// fetched is an answer, its body read and closed.
type fetched struct {
	status int
	header http.Header
	body   []byte
}

// fetch sends a GET of path to srv with header.
func fetch(t *testing.T, srv *httptest.Server, path string, header map[string]string) fetched {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
	require.NoError(t, err)
	for name, value := range header {
		req.Header.Set(name, value)
	}
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	got := fetched{status: resp.StatusCode, header: resp.Header, body: body}
	return got
}

func schemaOf(t *testing.T, body []byte) parse.SchemaResponse {
	t.Helper()
	var doc parse.SchemaResponse
	require.NoError(t, json.Unmarshal(body, &doc))
	return doc
}

// Each request is served the document of its own view, identified by the
// paths the view declares, with its revision as the ETag.
func TestSchemaHandler_ServesTheRequestsView(t *testing.T) {
	var hook errorRecorder
	srv, gizmos := tenantServer(t, &hook, nil)

	resp := fetch(t, srv, "/gizmos/schema", nil)
	require.Equal(t, http.StatusOK, resp.status)
	base := schemaOf(t, resp.body)
	assert.NotContains(t, base.Filter.Fields, "custom.tier")
	assert.Equal(t, `"`+base.Revision+`"`, resp.header.Get("ETag"))
	reg := parse.NewSchemaRegistry()
	require.NoError(t, parse.RegisterResource(reg, gizmos))
	assert.Equal(t, reg.SchemaFor("gizmos"), &base, "the base resource's document, as SchemaFor serves it")

	revisions := map[string]string{}
	for _, tenant := range []string{"t1", "t2", "t3"} {
		resp := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": tenant})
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
	again := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1"})
	assert.Equal(t, revisions["t1"], schemaOf(t, again.body).Revision, "a view built again has the same revision")

	resp = fetch(t, srv, "/schemas", map[string]string{"X-Tenant": "t3"})
	require.Equal(t, http.StatusOK, resp.status)
	var list struct {
		Schemas []parse.SchemaResponse `json:"schemas"`
	}
	require.NoError(t, json.Unmarshal(resp.body, &list))
	require.Len(t, list.Schemas, 1)
	assert.Equal(t, revisions["t3"], list.Schemas[0].Revision, "the list serves each resource as the request sees it")
	assert.Empty(t, resp.header.Get("ETag"), "the list has no entity tag of its own")
	assert.Empty(t, hook.errs)
}

// A request that names the document's ETag in If-None-Match is answered
// 304 with no body, as RFC 9110 has it.
func TestSchemaHandler_AnswersAConditionalGET(t *testing.T) {
	var hook errorRecorder
	srv, _ := tenantServer(t, &hook, nil)
	resp := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1"})
	etag := resp.header.Get("ETag")
	require.NotEmpty(t, etag)

	for _, header := range []string{etag, "W/" + etag, `"x", ` + etag, `"a,b",` + etag, "*"} {
		resp := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1", "If-None-Match": header})
		assert.Equal(t, http.StatusNotModified, resp.status, header)
		assert.Empty(t, resp.body, header)
		assert.Equal(t, etag, resp.header.Get("ETag"), header)
	}
	for _, header := range []string{`"x"`, `"a,` + etag[1:], etag[1 : len(etag)-1], `W/"x"`} {
		resp := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1", "If-None-Match": header})
		assert.Equal(t, http.StatusOK, resp.status, header)
		assert.NotEmpty(t, resp.body, header)
	}
	resp = fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t3", "If-None-Match": etag})
	assert.Equal(t, http.StatusOK, resp.status, "another view's document is another representation")
	assert.Empty(t, hook.errs)
}

// Every answer of a resource registered with views, its view's document,
// the 304 that revalidates it and the view function's error alike, is kept
// out of shared caches and revalidated by a private one, on both routes,
// when the application set no Cache-Control of its own.
func TestSchemaHandlers_KeepAViewsAnswersOutOfSharedCaches(t *testing.T) {
	var hook errorRecorder
	srv, _ := tenantServer(t, &hook, nil)
	for _, path := range []string{"/gizmos/schema", "/schemas"} {
		for _, tenant := range []string{"", "t1", "missing"} {
			resp := fetch(t, srv, path, map[string]string{"X-Tenant": tenant})
			assert.Equal(t, "private, no-cache", resp.header.Get("Cache-Control"), "%s for %q: %d", path, tenant, resp.status)
		}
	}
	etag := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1"}).header.Get("ETag")
	resp := fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "t1", "If-None-Match": etag})
	require.Equal(t, http.StatusNotModified, resp.status)
	assert.Equal(t, "private, no-cache", resp.header.Get("Cache-Control"), "a 304 carries the Cache-Control its 200 does")
	assert.Equal(t, etag, resp.header.Get("ETag"))
	assert.Empty(t, hook.errs)
}

// A Cache-Control the application set before the handler is the answer's,
// on both routes, the 304 and the view function's error too.
func TestSchemaHandlers_KeepTheApplicationsCacheControl(t *testing.T) {
	var hook errorRecorder
	srv, _ := tenantServer(t, &hook, nil)
	own := map[string]string{"X-Tenant": "t1", "X-Cache-Control": "private, max-age=60"}
	for _, path := range []string{"/gizmos/schema", "/schemas"} {
		resp := fetch(t, srv, path, own)
		require.Equal(t, http.StatusOK, resp.status, path)
		assert.Equal(t, []string{"private, max-age=60"}, resp.header.Values("Cache-Control"), path)
	}
	etag := fetch(t, srv, "/gizmos/schema", own).header.Get("ETag")
	own["If-None-Match"] = etag
	resp := fetch(t, srv, "/gizmos/schema", own)
	require.Equal(t, http.StatusNotModified, resp.status)
	assert.Equal(t, []string{"private, max-age=60"}, resp.header.Values("Cache-Control"))
	resp = fetch(t, srv, "/gizmos/schema", map[string]string{"X-Tenant": "missing", "X-Cache-Control": "no-store"})
	require.Equal(t, http.StatusNotFound, resp.status)
	assert.Equal(t, []string{"no-store"}, resp.header.Values("Cache-Control"), "the view's error keeps it too")
	assert.Empty(t, hook.errs)
}

// A view function's parse error is answered as WriteError answers it; any
// other failure is 500/E2121 with the catalog message, its cause going to
// the hook alone.
func TestSchemaHandlers_AnswerAViewThatFails(t *testing.T) {
	cause := errors.New("loading tenant settings: connection refused")
	for _, path := range []string{"/gizmos/schema", "/schemas"} {
		t.Run(path, func(t *testing.T) {
			var hook errorRecorder
			srv, _ := tenantServer(t, &hook, cause)

			resp := fetch(t, srv, path, map[string]string{"X-Tenant": "missing"})
			assert.Equal(t, http.StatusNotFound, resp.status)
			var answer Body
			require.NoError(t, json.Unmarshal(resp.body, &answer))
			assert.Equal(t, Body{Code: "E2078", Message: "no tenant missing"}, answer)
			assert.Empty(t, hook.errs, "a parse error is the answer, not a failure")

			for tenant, want := range map[string]error{"failing": cause, "other": nil} {
				hook = errorRecorder{}
				resp = fetch(t, srv, path, map[string]string{"X-Tenant": tenant})
				assert.Equal(t, http.StatusInternalServerError, resp.status, tenant)
				assert.Empty(t, resp.header.Get("ETag"), tenant)
				require.NoError(t, json.Unmarshal(resp.body, &answer))
				assert.Equal(t, Body{Code: "E2121", Message: "schema view failed"}, answer, tenant)
				require.Len(t, hook.errs, 1, tenant)
				require.ErrorIs(t, hook.errs[0], parse.ECodeSchemaViewFailed, tenant)
				if want != nil {
					require.ErrorIs(t, hook.errs[0], want)
				} else {
					require.ErrorContains(t, hook.errs[0], "parse: gizmos: view: the view function returned a resource that is neither gizmos nor a view of it")
				}
			}
		})
	}
}
