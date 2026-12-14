//go:build unit

package quarryhttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

type benchDevice struct {
	ID        string            `json:"id"         db:"id"         quarry:"filter,sort"`
	Name      string            `json:"name"       db:"name"       quarry:"filter,sort"`
	Status    string            `json:"status"     db:"status"     quarry:"filter"`
	Model     string            `json:"model"      db:"model"`
	Firmware  string            `json:"firmware"   db:"firmware"`
	Rank      int64             `json:"rank"       db:"rank"`
	Labels    map[string]string `json:"labels"     db:"labels"`
	CreatedAt time.Time         `json:"created_at" db:"created_at" quarry:"filter,sort"`
}

// discard is a ResponseWriter that keeps nothing, so a benchmark measures
// the binding alone. It writes strings as net/http's does
// (io.StringWriter).
type discard struct{ header http.Header }

func (d *discard) Header() http.Header { return d.header }
func (d *discard) Write(p []byte) (int, error) {
	n := len(p)
	return n, nil
}
func (d *discard) WriteString(s string) (int, error) {
	n := len(s)
	return n, nil
}
func (d *discard) WriteHeader(int) {}

// BenchmarkSendPage sends a 100-item page of eight members with the
// header fields a list answers it with.
func BenchmarkSendPage(b *testing.B) {
	created := time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)
	page := &filter.Page[benchDevice]{PageInfo: filter.PageInfo{HasNextPage: true, EndCursor: "gqFnzgAAAAOhcIGhZpKDoW6kbmFtZQ"}}
	for i := range 100 {
		n := strconv.Itoa(i)
		page.Items = append(page.Items, benchDevice{
			ID: "dev-" + n, Name: "device " + n, Status: "active", Model: "m-200", Firmware: "4.2." + n,
			Rank: int64(i), Labels: map[string]string{"site": "north", "rack": n}, CreatedAt: created.Add(time.Duration(i) * time.Minute),
		})
	}
	binding, err := quarryhttp.New()
	if err != nil {
		b.Fatal(err)
	}
	r := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "/devices", nil)
	res := exchange.Response{Status: http.StatusOK, Header: exchange.ResponseHeader{Vary: []string{"Prefer"}}, Body: page}
	w := &discard{header: http.Header{}}
	b.ReportAllocs()
	for b.Loop() {
		clear(w.header)
		binding.Send(w, r, res)
	}
}

// benchCatalogDevice has a JSON document a tenant's view declares paths
// into, beside the columns benchDevice lists.
type benchCatalogDevice struct {
	ID        string          `json:"id"         db:"id"         quarry:"filter,sort"`
	Name      string          `json:"name"       db:"name"       quarry:"filter,sort"`
	Status    string          `json:"status"     db:"status"     quarry:"filter"`
	Model     string          `json:"model"      db:"model"      quarry:"filter"`
	Firmware  string          `json:"firmware"   db:"firmware"   quarry:"filter"`
	Rank      int64           `json:"rank"       db:"rank"       quarry:"filter,sort"`
	Attrs     json.RawMessage `json:"attrs"      db:"attrs"      quarry:"filter"`
	CreatedAt time.Time       `json:"created_at" db:"created_at" quarry:"filter,sort"`
}

type benchTenant struct{}

// BenchmarkSchemaRoutes serves schema discovery as a client sees it: a
// resource's document, the conditional GET its ETag answers 304, a
// tenant's view the view function holds, and the list of every document.
func BenchmarkSchemaRoutes(b *testing.B) {
	devices, err := quarry.New[benchCatalogDevice](onSQLite, "devices")
	if err != nil {
		b.Fatal(err)
	}
	tenantView, err := devices.WithPaths(
		filter.PathDecl{Path: "attrs.tier", Type: core.FieldTypeString, Sort: true, Facet: &filter.FacetSchema{Type: filter.FacetTerms}},
		filter.PathDecl{Path: "attrs.rack", Type: core.FieldTypeInt},
	)
	if err != nil {
		b.Fatal(err)
	}
	sites, err := quarry.New[benchDevice](onSQLite, "sites")
	if err != nil {
		b.Fatal(err)
	}
	reg := quarry.NewSchemaRegistry()
	err = quarry.RegisterResourceViews(reg, devices, func(ctx context.Context) (*quarry.Resource[benchCatalogDevice], error) {
		v := ctx.Value(benchTenant{})
		if v == nil {
			return devices, nil
		}
		return tenantView, nil
	})
	if err != nil {
		b.Fatal(err)
	}
	err = quarry.RegisterResource(reg, sites)
	if err != nil {
		b.Fatal(err)
	}
	routes, err := exchange.SchemaRoutes(reg)
	if err != nil {
		b.Fatal(err)
	}
	binding, err := quarryhttp.New()
	if err != nil {
		b.Fatal(err)
	}
	document, list := binding.Handler(routes[0]), binding.Handler(routes[1])
	tenant := context.WithValue(b.Context(), benchTenant{}, "t1")

	rec := httptest.NewRecorder()
	document.ServeHTTP(rec, benchRequest(b.Context(), "devices", ""))
	etag := rec.Header().Get("ETag")
	if rec.Code != http.StatusOK || etag == "" {
		b.Fatalf("GET the devices' document: %d, ETag %q", rec.Code, etag)
	}
	for _, bb := range []struct {
		name    string
		handler http.Handler
		r       *http.Request
	}{
		{"resource", document, benchRequest(b.Context(), "devices", "")},
		{"not-modified", document, benchRequest(b.Context(), "devices", etag)},
		{"view", document, benchRequest(tenant, "devices", "")},
		{"list", list, benchRequest(b.Context(), "", "")},
	} {
		b.Run(bb.name, func(b *testing.B) {
			w := &discard{header: http.Header{}}
			b.ReportAllocs()
			for b.Loop() {
				// Each response starts with no header, as net/http gives it:
				// a Cache-Control left by the last would read as the
				// application's own.
				clear(w.header)
				bb.handler.ServeHTTP(w, bb.r)
			}
		})
	}
}

// benchRequest is a GET of resource's schema document with ctx, conditional
// on ifNoneMatch when it is set; of the document list without resource.
func benchRequest(ctx context.Context, resource, ifNoneMatch string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/schemas", nil)
	if resource != "" {
		r = httptest.NewRequestWithContext(ctx, http.MethodGet, "/schemas/"+resource, nil)
		r.SetPathValue("resource", resource)
	}
	if ifNoneMatch != "" {
		r.Header.Set("If-None-Match", ifNoneMatch)
	}
	return r
}
