//go:build unit

package parse_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/ashtonian/pkg/parse/core"
	"github.com/ashtonian/pkg/parse/filter"
	"github.com/ashtonian/pkg/parse/patch"

	"github.com/ashtonian/pkg/parse"
)

type benchWidget struct {
	ID        string     `json:"id"         db:"id"         parse:"filter,sort"`
	TenantID  string     `json:"tenant_id"  db:"tenant_id"`
	Name      string     `json:"name"       db:"name"       parse:"filter,sort,patch,search"`
	Status    string     `json:"status"     db:"status"     parse:"filter,patch,facet" enum:"active,inactive"`
	Rank      int64      `json:"rank"       db:"rank"       parse:"filter,sort,patch"`
	CreatedAt time.Time  `json:"created_at" db:"created_at" parse:"filter,sort"`
	DeletedAt *time.Time `json:"deleted_at" db:"deleted_at"`
}

func benchWidgetResource(b *testing.B) *parse.Resource[benchWidget] {
	b.Helper()
	r, err := parse.NewResource[benchWidget](onPostgres, "widgets", parse.TenantColumn("tenant_id"), parse.DeletedColumn("deleted_at"))
	if err != nil {
		b.Fatal(err)
	}
	return r
}

// BenchmarkNewResource is the boot cost of one resource: every schema, the
// columns and the parser for its type.
func BenchmarkNewResource(b *testing.B) {
	for b.Loop() {
		_, err := parse.NewResource[benchWidget](onPostgres, "widgets", parse.TenantColumn("tenant_id"), parse.DeletedColumn("deleted_at"))
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkResourcePage mints a 25-row page's cursors from its rows, which
// every list request does.
func BenchmarkResourcePage(b *testing.B) {
	r := benchWidgetResource(b)
	req, err := r.ParseList(url.Values{"sort": {"-rank,name"}, "page_size": {"25"}})
	if err != nil {
		b.Fatal(err)
	}
	plan, err := r.BuildList(req, parse.Scope{Tenant: "t1"})
	if err != nil {
		b.Fatal(err)
	}
	rows := make([]benchWidget, 26)
	for i := range rows {
		rows[i] = benchWidget{ID: "w" + string(rune('a'+i)), TenantID: "t1", Name: "widget", Rank: int64(100 - i)}
	}
	page, err := r.Page(rows, plan)
	if err != nil || len(page.Items) != 25 || page.PageInfo.EndCursor == "" {
		b.Fatalf("page: %+v, %v", page, err)
	}
	for b.Loop() {
		_, err = r.Page(rows, plan)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkResourceKey reads a row's primary key.
func BenchmarkResourceKey(b *testing.B) {
	r := benchWidgetResource(b)
	row := benchWidget{ID: "w1", Name: "widget"}
	k, err := r.Key(row)
	if err != nil || len(k) != 1 || k[0] != "w1" {
		b.Fatalf("key: %v, %v", k, err)
	}
	for b.Loop() {
		_, err = r.Key(row)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseList parses a list request: a JSON filter, a flat filter,
// a sort, a page size and the total.
func BenchmarkParseList(b *testing.B) {
	r := benchWidgetResource(b)
	q := url.Values{
		"filter":        {`{"status":"active","rank":{"$gte":10}}`},
		"name_ilike":    {"%pump%"},
		"sort":          {"-rank,name"},
		"page_size":     {"25"},
		"include_total": {"true"},
	}
	req, err := r.ParseList(q)
	unexpected := err != nil || req.Filter() == nil
	if unexpected {
		b.Fatalf("parse: %+v, %v", req, err)
	}
	for b.Loop() {
		_, err = r.ParseList(q)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseMergePatch parses a typed JSON Merge Patch request body.
func BenchmarkParseMergePatch(b *testing.B) {
	r := benchWidgetResource(b)
	body := []byte(`{"name":"pump","status":"inactive","rank":7}`)
	p, err := r.ParseMergePatch(body)
	if err != nil || len(p.Operations) != 3 {
		b.Fatalf("parse: %+v, %v", p, err)
	}
	for b.Loop() {
		_, err = r.ParseMergePatch(body)
		if err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkParseJSONPatch parses a JSON Patch request body.
func BenchmarkParseJSONPatch(b *testing.B) {
	r := benchWidgetResource(b)
	body := []byte(`[{"op":"replace","path":"/name","value":"pump"},{"op":"replace","path":"/rank","value":7}]`)
	p, err := r.ParsePatch(body)
	if err != nil || len(p.Operations) != 2 {
		b.Fatalf("parse: %+v, %v", p, err)
	}
	for b.Loop() {
		_, err = r.ParsePatch(body)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApplyPatch_DirectPath(b *testing.B) {
	tp, err := parse.NewResource[TestDevice](onPostgres, "test_devices")
	if err != nil {
		b.Fatal(err)
	}
	parsed, err := tp.ParseMergePatch([]byte(`{"name":"Updated","status":"offline"}`))
	if err != nil {
		b.Fatal(err)
	}
	original := TestDevice{ID: "d1", Name: "Old", Status: "active"}
	got, err := tp.ApplyValidatedPatch(parsed, original)
	if err != nil || got.Name != "Updated" {
		b.Fatalf("apply: %+v, %v", got, err)
	}
	for b.Loop() {
		_, err := tp.ApplyValidatedPatch(parsed, original)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkApplyPatch_JSONPath(b *testing.B) {
	tp, err := parse.NewResource[TestDeviceMovable](onPostgres, "test_device_movables")
	if err != nil {
		b.Fatal(err)
	}
	parsed, err := tp.ParsePatch([]byte(`[{"op":"move","from":"/name","path":"/alt"}]`))
	if err != nil {
		b.Fatal(err)
	}
	name := "Original"
	original := TestDeviceMovable{ID: "d1", Name: &name}
	got, err := tp.ApplyValidatedPatch(parsed, original)
	if err != nil || got.Alt == nil || *got.Alt != "Original" {
		b.Fatalf("apply: %+v, %v", got, err)
	}
	for b.Loop() {
		_, err := tp.ApplyValidatedPatch(parsed, original)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildPatchSQL_WithStartParam(b *testing.B) {
	schema := newSchema("devices", 0, map[string]*patch.PathSchema{
		"/name":   {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "name"},
		"/status": {AllowedOps: []patch.PatchOp{patch.PatchOpReplace}, DataType: core.FieldTypeString, SQLColumn: "status"},
	})
	parsed, err := patch.NewParser(schema, nil).Parse([]byte(`[{"op":"replace","path":"/name","value":"new"},{"op":"replace","path":"/status","value":"active"}]`))
	if err != nil {
		b.Fatal(err)
	}
	res, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{}, patch.WithStartParam(4))
	if err != nil || res.SetClause != `"name" = $5, "status" = $6` || res.ParamCount != 2 {
		b.Fatalf("build: %+v, %v", res, err)
	}
	for b.Loop() {
		_, err := patch.BuildPatchSQL(parsed, filter.PostgresDialect{}, patch.WithStartParam(4))
		if err != nil {
			b.Fatal(err)
		}
	}
}
