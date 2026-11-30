//go:build unit

package quarryhttp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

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

// BenchmarkSchemaHandler serves schema discovery as a client sees it: a
// resource's document, the conditional GET its ETag answers 304, a
// tenant's view the view function holds, and the list of every document.
func BenchmarkSchemaHandler(b *testing.B) {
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
	schema, list := quarryhttp.SchemaHandler(reg), quarryhttp.SchemaListHandler(reg)
	tenant := context.WithValue(b.Context(), benchTenant{}, "t1")

	etag := benchServe(b, schema, benchRequest(b.Context(), "devices", "")).Get("ETag")
	if etag == "" {
		b.Fatal("the document has no ETag")
	}
	for _, bb := range []struct {
		name    string
		handler http.HandlerFunc
		r       *http.Request
	}{
		{"resource", schema, benchRequest(b.Context(), "devices", "")},
		{"not-modified", schema, benchRequest(b.Context(), "devices", etag)},
		{"view", schema, benchRequest(tenant, "devices", "")},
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
				bb.handler(w, bb.r)
			}
		})
	}
}

type benchTenant struct{}

// benchRequest is a GET of resource's schema document with ctx, conditional
// on ifNoneMatch when it is set; of the document list without resource.
func benchRequest(ctx context.Context, resource, ifNoneMatch string) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/schemas", nil)
	if resource != "" {
		r = httptest.NewRequestWithContext(ctx, http.MethodGet, "/"+resource+"/schema", nil)
		r.SetPathValue("resource", resource)
	}
	if ifNoneMatch != "" {
		r.Header.Set("If-None-Match", ifNoneMatch)
	}
	return r
}

// benchServe answers r with handler and returns the answer's header.
func benchServe(b *testing.B, handler http.HandlerFunc, r *http.Request) http.Header {
	b.Helper()
	rec := httptest.NewRecorder()
	handler(rec, r)
	if rec.Code != http.StatusOK {
		b.Fatalf("GET %s: %d %s", r.URL, rec.Code, rec.Body)
	}
	header := rec.Header()
	return header
}
