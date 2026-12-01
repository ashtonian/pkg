//go:build integration

package corpus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// The wire fixture the SDKs are held to: the requests a client sends and
// the answers quarry's handlers gave them, recorded by serving resources
// with quarryhttp on each engine, whose answers all equal the one fixture.
// The Go client's tests (quarry/client, a module of its own) and the
// TypeScript client's (sdk/ts/src/client.test.ts) replay each exchange: the
// request they build must equal the recorded one, and they decode the
// recorded answer, so both SDKs and the handlers agree on every byte.
//
// Regenerate after an intentional wire change, from quarry (-update after the
// package, which go test passes to the test binary):
//
//	go test -tags=integration -run 'TestCorpus/SDKWire' ./quarrysql -update

type wireItem struct {
	ID     string         `json:"id"     db:"id"     quarry:"filter,sort"`
	Name   string         `json:"name"   db:"name"   quarry:"filter,sort,patch,facet" filter_ops:"eq,ne,like,in" enum:"alpha,bravo,charlie,delta,echo" facet:"terms:5"`
	Labels map[string]any `json:"labels" db:"labels" quarry:"filter,patch"`
	// Unit's name holds "/" and "~", which a JSON Pointer escapes: the SDK
	// must look it up as /unit~1si~0v.
	Unit *string  `json:"unit/si~v" db:"unit" quarry:"patch"`
	Tags []string `json:"-" db:"-" quarry:"filter,include" relation:"wire_item_tags,item_id,tag_id"`
}

// wirePart is the target of wireItem's declared relation "parts".
type wirePart struct {
	ID     string `json:"id"      db:"id"      quarry:"filter"`
	ItemID string `json:"item_id" db:"item_id" quarry:"filter"`
	State  string `json:"state"   db:"state"   quarry:"filter" enum:"ok,worn"`
}

// wireStock is keyed by two columns, so its item URL holds a segment per
// column, each escaped on its own.
type wireStock struct {
	WarehouseID string `json:"warehouse_id" db:"warehouse_id"`
	SKU         string `json:"sku"          db:"sku"`
	Qty         int    `json:"qty"          db:"qty" quarry:"patch"`
}

// wireRequest is a request as the server receives it. Query holds every
// value of each parameter; Header the headers the exchange is about beside
// Content-Type (the view a request asks for, a conditional GET's
// If-None-Match); Body is JSON.
type wireRequest struct {
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	Query       map[string][]string `json:"query,omitempty"`
	Header      map[string]string   `json:"header,omitempty"`
	ContentType string              `json:"content_type,omitempty"`
	Body        json.RawMessage     `json:"body,omitempty"`
}

// wireResponse is an answer as the client receives it. Header holds the
// headers a client reads beside Content-Type: a schema document's ETag, its
// revision. Body is JSON, absent for a 304.
type wireResponse struct {
	Status      int               `json:"status"`
	Header      map[string]string `json:"header,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Body        json.RawMessage   `json:"body,omitempty"`
}

// wireViewHeader names the view of wire_items a request asks for. The
// recording server puts it in the request's context, as an application
// puts the tenant its authentication found, and the view function reads it
// there.
const wireViewHeader = "X-Wire-View"

type wireViewKey struct{}

type wireCall struct {
	Request  wireRequest  `json:"request"`
	Response wireResponse `json:"response"`
}

type sdkWire struct {
	// Params are the list request parameter names (filter.Param*), keyed by
	// constant, so the SDK's query encoding follows the server's names.
	Params   map[string]string `json:"params"`
	PageSize int               `json:"page_size"`
	Sort     string            `json:"sort"`
	// List is a keyset walk of the list route, a page per call, each
	// request carrying the end cursor of the page before it.
	List []wireCall `json:"list"`
	// Exchanges are the other requests the SDK sends, by name, with the
	// answers the handlers gave.
	Exchanges map[string]wireCall `json:"exchanges"`
}

func sdkWireFixture(t *testing.T, engine Engine) {
	runOn(t, engine, runSDKWireFixture)
}

func runSDKWireFixture(t *testing.T, b sqlBackend) {
	path := repositoryFixture(t, "sdk_wire.json")
	got := buildSDKWire(t, b)
	if updating() {
		require.NoError(t, os.WriteFile(path, got, 0o644))
		return
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err, "missing fixture; regenerate with -update")
	require.JSONEq(t, string(want), string(got), "wire fixture is stale; regenerate with -update")
}

// repositoryFixture is the path of one of quarry's testdata files, which in
// the repository lie beside the provider package whose tests run the
// corpus. A downloaded module has none beside it, and the case skips; in
// the repository, a missing fixture fails.
func repositoryFixture(t testing.TB, name string) string {
	t.Helper()
	const dir = "../testdata"
	_, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skipf("%s is quarry's testdata, in the repository beside the provider; a module archive does not carry it", dir)
	}
	require.NoError(t, err)
	fixture := filepath.Join(dir, name)
	return fixture
}

// updating reports whether the test binary runs with -update, which
// rewrites the fixtures a case records instead of comparing them. The
// corpus's cases register no flag: the provider test binary that runs them
// does, in its TestMain, as the corpus's own does for TestCapabilityMatrix.
func updating() bool {
	f := flag.Lookup("update")
	ok := f != nil && f.Value.String() == "true"
	return ok
}

// wireTagsPerOwner is one more tag than an include returns for an owner,
// so the first owner's include is cut and named in _truncated.
const wireTagsPerOwner = filter.DefaultMaxIncludePerRelation + 1

// wirePartsPerOwner is the most parts an expansion carries for an item.
const wirePartsPerOwner = 2

// wireDB is the provider on b the fixture's server runs on, its database
// seeded.
func wireDB(t *testing.T, b sqlBackend) *quarry.Provider {
	t.Helper()
	p, db := b.open(t)
	text := func(name string) sqlColumn {
		text := column[string](name).required()
		return text
	}
	var items [][]any
	for i, name := range []string{"echo", "alpha", "delta", "bravo", "charlie"} {
		items = append(items, []any{string(rune('a' + i)), name, "{}", nil})
	}
	b.load(t, db, sqlTable{name: "wire_items", key: []string{"id"}, columns: []sqlColumn{text("id"), text("name"), column[map[string]any]("labels").required(), column[string]("unit")}}, items)
	// Item b (alpha) has one more part than an expansion carries for an
	// owner, so its expansion is cut and named in _truncated.
	b.load(t, db, sqlTable{name: "wire_parts", key: []string{"id"}, columns: []sqlColumn{text("id"), text("item_id"), text("state")}},
		[][]any{{"p1", "b", "ok"}, {"p2", "b", "worn"}, {"p3", "b", "ok"}, {"p4", "d", "worn"}, {"p5", "a", "ok"}})
	var tags [][]any
	for i := range wireTagsPerOwner {
		tags = append(tags, []any{"b", fmt.Sprintf("t%03d", i+1)})
	}
	tags = append(tags, []any{"d", "t001"}, []any{"d", "t002"})
	b.load(t, db, sqlTable{name: "wire_item_tags", key: []string{"item_id", "tag_id"}, columns: []sqlColumn{text("item_id"), text("tag_id")}}, tags)
	// Each column alone, and the SKU's text up to its slash, names another
	// row than the pair does.
	b.load(t, db, sqlTable{name: "wire_stock", key: []string{"warehouse_id", "sku"}, columns: []sqlColumn{text("warehouse_id"), text("sku"), column[int64]("qty").required()}},
		[][]any{{"w1", "a/b", 0}, {"w1", "a", 0}, {"w2", "a/b", 0}})
	return p
}

// wireServer serves wire_items as a quarry server does: lists by GET and
// POST, facets by OPTIONS, merge patches of one row or of the rows id[]
// names, and the schema routes; and merge patches of one wire_stock row by
// its key of two columns. A request whose X-Wire-View is "env" sees
// wire_items through a view declaring the path labels.env, in its lists,
// its facets and its schema document alike.
func wireServer(t *testing.T, p *quarry.Provider) http.Handler {
	t.Helper()
	items := quarry.MustNew[wireItem](p, "wire_items")
	parts := quarry.MustNew[wirePart](p, "wire_parts")
	items.MustRelate("parts", quarry.HasMany(parts, "item_id", quarry.Indexed(), quarry.Expandable(), quarry.ExpandLimit(wirePartsPerOwner), quarry.OnDelete(quarry.Orphan)))
	stock := quarry.MustNew[wireStock](p, "wire_stock", quarry.PrimaryKey("warehouse_id", "sku"))
	env := filter.PathDecl{Path: "labels.env", Type: core.FieldTypeString, Sort: true, Facet: &filter.FacetSchema{Type: filter.FacetTerms}}
	view := func(ctx context.Context) (*quarry.Resource[wireItem], error) {
		v := ctx.Value(wireViewKey{})
		if v != "env" {
			return items, nil
		}
		view, err := items.WithPaths(env)
		return view, err
	}
	reg := quarry.NewSchemaRegistry()
	require.NoError(t, quarry.RegisterResourceViews(reg, items, view))
	require.NoError(t, quarry.RegisterResource(reg, parts))
	require.NoError(t, quarry.RegisterResource(reg, stock))

	// handle answers a parse error with its body; any other error fails
	// the recording.
	handle := func(serve func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
		handlerFunc := func(w http.ResponseWriter, r *http.Request) {
			err := serve(w, r)
			if err != nil && !quarryhttp.WriteError(w, r, err) {
				t.Fatalf("%s %s: %v", r.Method, r.URL, err)
			}
		}
		return handlerFunc
	}

	mux := http.NewServeMux()
	routeItem(t, mux, items, handle)
	routeItem(t, mux, stock, handle)
	list := handle(func(w http.ResponseWriter, r *http.Request) error {
		res, err := view(r.Context())
		if err != nil {
			return err
		}
		req, err := quarryhttp.ParseList(r, res)
		if err != nil {
			return err
		}
		page, err := res.ListPartial(r.Context(), req, quarry.Scope{})
		if err != nil {
			return err
		}
		err = quarryhttp.WriteJSON(w, r, http.StatusOK, page)
		return err
	})
	mux.Handle("GET /wire_items", list)
	mux.Handle("POST /wire_items", list)
	mux.Handle("OPTIONS /wire_items", handle(func(w http.ResponseWriter, r *http.Request) error {
		res, err := view(r.Context())
		if err != nil {
			return err
		}
		req, err := quarryhttp.ParseFacets(r, res)
		if err != nil {
			return err
		}
		facets, err := res.Facets(r.Context(), req, quarry.Scope{})
		if err != nil {
			return err
		}
		err = quarryhttp.WriteJSON(w, r, http.StatusOK, quarryhttp.FacetsAnswer{Facets: facets})
		return err
	}))
	mux.Handle("PATCH /wire_items", handle(func(w http.ResponseWriter, r *http.Request) error {
		q, err := quarryhttp.Query(r)
		if err != nil {
			return err
		}
		ids := q["id[]"]
		updated, err := wireUpdate(r, items, quarry.ByIDs(anys(ids)...))
		if err != nil {
			return err
		}
		answer := quarryhttp.PatchAnswer[wireItem]{Updated: updated}
		for _, id := range ids {
			if !slices.ContainsFunc(updated, func(it wireItem) bool {
				ok := it.ID == id
				return ok
			}) {
				answer.Failed = append(answer.Failed, quarryhttp.PatchFailure{ID: id, Code: "E4004", Error: "wire item " + id + " not found"})
			}
		}
		err = quarryhttp.WriteJSON(w, r, http.StatusOK, answer)
		return err
	}))
	mux.Handle("GET /{resource}/schema", quarryhttp.SchemaHandler(reg))
	mux.Handle("GET /schemas", quarryhttp.SchemaListHandler(reg))
	server := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), wireViewKey{}, r.Header.Get(wireViewHeader))
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
	return server
}

// routeItem serves the merge patch of one row of res below its table's
// collection path, at a segment per key column (quarryhttp.ItemPattern),
// read back as the row's key (quarryhttp.ItemKey).
func routeItem[T any](t *testing.T, mux *http.ServeMux, res *quarry.Resource[T],
	handle func(func(http.ResponseWriter, *http.Request) error) http.HandlerFunc,
) {
	t.Helper()
	pattern, err := quarryhttp.ItemPattern(res)
	require.NoError(t, err)
	mux.Handle("PATCH /"+res.Table()+"/"+pattern, handle(func(w http.ResponseWriter, r *http.Request) error {
		key, err := quarryhttp.ItemKey(r, res)
		if err != nil {
			return err
		}
		updated, err := wireUpdate(r, res, quarry.ByKey(key))
		if err != nil {
			return err
		}
		err = quarryhttp.WriteJSON(w, r, http.StatusOK, quarryhttp.PatchAnswer[T]{Updated: updated})
		return err
	}))
}

// wireUpdate applies r's merge patch to target's rows of res and returns
// them as the update left them.
func wireUpdate[T any](r *http.Request, res *quarry.Resource[T], target quarry.Target) ([]T, error) {
	parsed, err := quarryhttp.ParsePatch(r, res)
	if err != nil {
		return nil, err
	}
	updated, err := res.Update(r.Context(), parsed, target, quarry.Scope{})
	concat := slices.Concat(updated.Changed, updated.Unchanged)
	return concat, err
}

func anys[T any](vs []T) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = v
	}
	return out
}

// record sends req to h and returns it with h's answer.
func record(t *testing.T, h http.Handler, req wireRequest) wireCall {
	t.Helper()
	target := req.Path
	if len(req.Query) > 0 {
		target += "?" + url.Values(req.Query).Encode()
	}
	r := httptest.NewRequestWithContext(t.Context(), req.Method, target, bytes.NewReader(req.Body))
	for name, value := range req.Header {
		r.Header.Set(name, value)
	}
	if req.ContentType != "" {
		r.Header.Set("Content-Type", req.ContentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	body := bytes.TrimSpace(rec.Body.Bytes())
	if rec.Code == http.StatusNotModified {
		require.Empty(t, body, "%s %s answered 304 with a body", req.Method, target)
	} else {
		require.True(t, json.Valid(body), "%s %s answered %d %s", req.Method, target, rec.Code, rec.Body)
	}
	call := wireCall{Request: req, Response: wireResponse{
		Status: rec.Code, ContentType: rec.Header().Get("Content-Type"), Body: body,
	}}
	etag := rec.Header().Get("ETag")
	if etag != "" {
		call.Response.Header = map[string]string{"ETag": etag}
	}
	return call
}

// listGET is the GET of the list q's parameters ask for.
func listGET(q url.Values) wireRequest {
	request := wireRequest{Method: http.MethodGet, Path: "/wire_items", Query: q}
	return request
}

// The filters the recorded lists send, as the clients encode them: every
// condition in operator form.
const (
	wireNotEcho = `{"name":{"$ne":"echo"}}`
	wireNoRow   = `{"id":{"$eq":"zz"}}`
	wireUnknown = `{"nope":{"$eq":1}}`
)

// pageOf decodes the page of a list call.
func pageOf(t *testing.T, c wireCall) filter.Page[wireItem] {
	t.Helper()
	require.Equal(t, http.StatusOK, c.Response.Status, "%s", c.Response.Body)
	var page filter.Page[wireItem]
	require.NoError(t, json.Unmarshal(c.Response.Body, &page))
	return page
}

func buildSDKWire(t *testing.T, b sqlBackend) []byte {
	t.Helper()
	h := wireServer(t, wireDB(t, b))
	wire := sdkWire{
		Params: map[string]string{
			"ParamFilter": filter.ParamFilter, "ParamSort": filter.ParamSort, "ParamCursor": filter.ParamCursor,
			"ParamPageSize": filter.ParamPageSize, "ParamIncludeTotal": filter.ParamIncludeTotal,
			"ParamIncludeDeleted": filter.ParamIncludeDeleted, "ParamSearch": filter.ParamSearch,
			"ParamFacets": filter.ParamFacets, "ParamFields": filter.ParamFields, "ParamInclude": filter.ParamInclude,
			"ParamExpand": filter.ParamExpand,
		},
		PageSize:  2,
		Sort:      "name",
		Exchanges: map[string]wireCall{},
	}

	pageSize := strconv.Itoa(wire.PageSize)
	walk := url.Values{
		filter.ParamSort: {wire.Sort}, filter.ParamPageSize: {pageSize},
		filter.ParamInclude: {"tags"}, filter.ParamFacets: {"name"},
	}
	from := func(cursor filter.Cursor) url.Values {
		q := maps.Clone(walk)
		q.Set(filter.ParamCursor, string(cursor))
		return q
	}
	for q, n := walk, 0; ; n++ {
		require.Less(t, n, 10, "walk did not terminate")
		call := record(t, h, listGET(q))
		wire.List = append(wire.List, call)
		page := pageOf(t, call)
		if !page.PageInfo.HasNextPage {
			break
		}
		q = from(page.PageInfo.EndCursor)
	}
	require.Len(t, wire.List, 3)

	// The page before the walk's second: its start cursor seeks backwards.
	wire.Exchanges["list_backward"] = record(t, h, listGET(from(pageOf(t, wire.List[1]).PageInfo.StartCursor)))

	filtered := url.Values{
		filter.ParamFilter: {wireNotEcho}, filter.ParamSort: {"-name"},
		filter.ParamPageSize: {pageSize}, filter.ParamIncludeTotal: {"true"},
	}
	wire.Exchanges["list_total"] = record(t, h, listGET(filtered))
	body := json.RawMessage(`{"filter":` + wireNotEcho + `,"sort":"-name","page_size":` + pageSize + `,"include_total":true}`)
	wire.Exchanges["list_post"] = record(t, h, wireRequest{Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json", Body: body})

	// The same list under a field mask: each item has the masked members
	// only, and the page info is the unmasked list's.
	masked := maps.Clone(filtered)
	masked.Set(filter.ParamFields, "name")
	wire.Exchanges["list_masked"] = record(t, h, listGET(masked))
	var maskedPage struct{ Items []map[string]any }
	require.NoError(t, json.Unmarshal(wire.Exchanges["list_masked"].Response.Body, &maskedPage))
	require.NotEmpty(t, maskedPage.Items)
	for _, item := range maskedPage.Items {
		require.Equal(t, []string{"name"}, slices.Sorted(maps.Keys(item)))
	}

	// The first page with each item's parts, by GET and by POST: the parts'
	// keys in _relations, the rows under their own mask in _expanded, and
	// the item with more parts than the expansion carries in _truncated.
	expanded := url.Values{
		filter.ParamSort: {wire.Sort}, filter.ParamPageSize: {pageSize},
		filter.ParamExpand: {"parts"}, filter.ExpandFieldsParam("parts"): {"state"},
	}
	wire.Exchanges["list_expanded"] = record(t, h, listGET(expanded))
	expandedBody := json.RawMessage(`{"sort":"` + wire.Sort + `","page_size":` + pageSize + `,"expand":["parts"],"` + filter.ExpandFieldsParam("parts") + `":["state"]}`)
	wire.Exchanges["list_expanded_post"] = record(t, h, wireRequest{Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json", Body: expandedBody})
	require.JSONEq(t, string(wire.Exchanges["list_expanded"].Response.Body), string(wire.Exchanges["list_expanded_post"].Response.Body))
	var expandedPage struct {
		Relations map[string]map[string][]string `json:"_relations"`
		Truncated map[string][]string            `json:"_truncated"`
		Expanded  map[string]map[string]wirePart `json:"_expanded"`
	}
	require.NoError(t, json.Unmarshal(wire.Exchanges["list_expanded"].Response.Body, &expandedPage))
	require.Equal(t, map[string]map[string][]string{"parts": {"b": {"p1", "p2"}, "d": {"p4"}}}, expandedPage.Relations)
	require.Equal(t, map[string][]string{"parts": {"b"}}, expandedPage.Truncated)
	require.Equal(t, map[string]wirePart{"p1": {State: "ok"}, "p2": {State: "worn"}, "p4": {State: "worn"}}, expandedPage.Expanded["parts"])

	// A list that matches nothing: items [], with its total and facets.
	none := url.Values{
		filter.ParamFilter: {wireNoRow}, filter.ParamIncludeTotal: {"true"},
		filter.ParamInclude: {"tags"}, filter.ParamFacets: {"name"},
	}
	wire.Exchanges["list_empty"] = record(t, h, listGET(none))
	require.Contains(t, string(wire.Exchanges["list_empty"].Response.Body), `"items":[]`)

	facets := listGET(url.Values{filter.ParamFilter: {wireNotEcho}, filter.ParamFacets: {"name"}})
	facets.Method = http.MethodOptions
	wire.Exchanges["facets"] = record(t, h, facets)
	wire.Exchanges["error"] = record(t, h, listGET(url.Values{filter.ParamFilter: {wireUnknown}}))
	wire.Exchanges["schema"] = record(t, h, wireRequest{Method: http.MethodGet, Path: "/wire_items/schema"})
	wire.Exchanges["schemas"] = record(t, h, wireRequest{Method: http.MethodGet, Path: "/schemas"})
	wire.Exchanges["schema_not_found"] = record(t, h, wireRequest{Method: http.MethodGet, Path: "/gadgets/schema"})
	// A request's view: its own document, with its own revision, and a
	// conditional GET of the base document by the revision it was served
	// with, answered 304.
	wire.Exchanges["schema_view"] = record(t, h, wireRequest{Method: http.MethodGet, Path: "/wire_items/schema", Header: map[string]string{wireViewHeader: "env"}})
	etag := wire.Exchanges["schema"].Response.Header["ETag"]
	require.NotEmpty(t, etag)
	require.NotEqual(t, etag, wire.Exchanges["schema_view"].Response.Header["ETag"], "a view has the revision of the paths it declares")
	wire.Exchanges["schema_not_modified"] = record(t, h, wireRequest{Method: http.MethodGet, Path: "/wire_items/schema", Header: map[string]string{"If-None-Match": etag}})

	// Patches last: they change the rows the lists read.
	wire.Exchanges["patch"] = record(t, h, wireRequest{Method: http.MethodPatch, Path: "/wire_items/b", ContentType: "application/json", Body: json.RawMessage(`{"labels":{"env":"prod"}}`)})
	wire.Exchanges["patch_many"] = record(t, h, wireRequest{
		Method: http.MethodPatch, Path: "/wire_items", Query: url.Values{"id[]": {"d", "zz"}},
		ContentType: "application/json", Body: json.RawMessage(`{"labels":{"env":"test"}}`),
	})
	// The row keyed (w1, a/b): a segment per key column, each escaped on
	// its own, so the SKU's slash stays in its segment.
	item := url.PathEscape("w1") + "/" + url.PathEscape("a/b")
	wire.Exchanges["patch_composite_key"] = record(t, h, wireRequest{
		Method: http.MethodPatch, Path: "/wire_stock/" + item, ContentType: "application/json", Body: json.RawMessage(`{"qty":3}`),
	})
	// After the patches, which gave b and d an env: a list through the view
	// filters, sorts and counts the path it declares.
	byEnv := listGET(url.Values{
		filter.ParamFilter: {`{"labels.env":{"$in":["prod","test"]}}`}, filter.ParamSort: {"-labels.env"}, filter.ParamFacets: {"labels.env"},
	})
	byEnv.Header = map[string]string{wireViewHeader: "env"}
	wire.Exchanges["list_view"] = record(t, h, byEnv)
	require.Equal(t, []string{"d", "b"}, quarrytest.ItemIDs(pageOf(t, wire.Exchanges["list_view"]).Items, func(it wireItem) string { return it.ID }))

	for name, call := range wire.Exchanges {
		wantStatus := http.StatusOK
		switch name {
		case "error":
			wantStatus = http.StatusUnprocessableEntity
		case "schema_not_found":
			wantStatus = http.StatusNotFound
		case "schema_not_modified":
			wantStatus = http.StatusNotModified
		}
		require.Equal(t, wantStatus, call.Response.Status, "%s: %s", name, call.Response.Body)
	}
	require.Equal(t, []string{"error", "facets", "list_backward", "list_empty", "list_expanded", "list_expanded_post", "list_masked", "list_post", "list_total", "list_view", "patch", "patch_composite_key", "patch_many", "schema", "schema_not_found", "schema_not_modified", "schema_view", "schemas"},
		slices.Sorted(maps.Keys(wire.Exchanges)))
	var stocked quarryhttp.PatchAnswer[wireStock]
	require.NoError(t, json.Unmarshal(wire.Exchanges["patch_composite_key"].Response.Body, &stocked))
	require.Equal(t, []wireStock{{WarehouseID: "w1", SKU: "a/b", Qty: 3}}, stocked.Updated, "the pair names one row")

	out, err := json.MarshalIndent(wire, "", "  ")
	require.NoError(t, err)
	out = append(out, '\n')
	return out
}

// A facet's statement names the field by its external name, which is no
// SQL alias of the column it reads.
func facetExternalName(t *testing.T, engine Engine) {
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		type labelled struct {
			Label string `json:"display-name" db:"label" quarry:"filter,facet"`
		}
		s, err := filter.GenerateFilterSchema[labelled](core.NewSchemaGenerator())
		require.NoError(t, err)
		db := b.db(t)
		b.load(t, db, sqlTable{name: "labelleds", columns: []sqlColumn{column[string]("label")}}, [][]any{{"a"}, {"a"}, {"b"}})
		got := facetQuery(t, db, b.dialect, s, []filter.FacetRequest{{Field: "display-name"}})
		assert.Equal(t, []filter.FacetResult{{Field: "display-name", Buckets: []filter.FacetBucket{{Key: "a", Count: 2}, {Key: "b", Count: 1}}}}, got)
	})
}

type wireTag struct {
	ID   int64  `json:"id,string" db:"id"`
	Name string `json:"name" db:"name" quarry:"filter"`
}

type wirePlainTag struct {
	ID int64 `json:"id" db:"id"`
}

type wirePost struct {
	ID int64 `json:"id,string" db:"id"`
}

// wirePosts relates posts to quoted-key tags and to plain-key labels, both
// writable, on p.
func wirePosts(t *testing.T, p *quarry.Provider) *quarry.Resource[wirePost] {
	t.Helper()
	tags, err := quarry.New[wireTag](p, "tags")
	require.NoError(t, err)
	labels, err := quarry.New[wirePlainTag](p, "labels")
	require.NoError(t, err)
	posts, err := quarry.New[wirePost](p, "posts")
	require.NoError(t, err)
	require.NoError(t, posts.Relate("tags", quarry.ManyToMany(tags, quarry.Through("post_tags", "post_id", "tag_id"), quarry.Writable())))
	require.NoError(t, posts.Relate("labels", quarry.ManyToMany(labels, quarry.Through("post_labels", "post_id", "label_id"), quarry.Writable())))
	return posts
}

// A relation key that travels as a JSON string (json:",string"), as
// quarry/client's Relation[Quoted[K]] sends it (testdata/client_requests.json),
// binds as the target's integer: on SQLite the junction's untyped column
// keeps the type bound.
func quotedRelationKeys(t *testing.T, engine Engine) {
	var sent struct {
		QuotedRelation struct {
			MergePatch json.RawMessage `json:"merge_patch"`
		} `json:"quoted_relation"`
	}
	data, err := os.ReadFile(repositoryFixture(t, "client_requests.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &sent))
	runOn(t, engine, func(t *testing.T, b sqlBackend) {
		provider, db := b.open(t)
		id := column[int64]("id").required()
		// pair is a pair column SQLite declares no type for.
		pair := func(name string) sqlColumn {
			pair := column[int64](name).holding(SQLite, "")
			return pair
		}
		b.load(t, db, sqlTable{name: "posts", key: []string{"id"}, columns: []sqlColumn{id}}, [][]any{{1}})
		b.load(t, db, sqlTable{name: "tags", key: []string{"id"}, columns: []sqlColumn{id, column[string]("name")}}, [][]any{{5, "five"}, {6, "six"}})
		b.create(t, db, sqlTable{name: "labels", key: []string{"id"}, columns: []sqlColumn{id}})
		b.load(t, db, sqlTable{name: "post_tags", key: []string{"post_id", "tag_id"}, columns: []sqlColumn{pair("post_id"), pair("tag_id")}}, [][]any{{1, 6}})
		b.create(t, db, sqlTable{name: "post_labels", key: []string{"post_id", "label_id"}, columns: []sqlColumn{pair("post_id"), pair("label_id")}})
		posts := wirePosts(t, provider)
		parsed, err := posts.ParseMergePatch(sent.QuotedRelation.MergePatch)
		require.NoError(t, err, "%s", sent.QuotedRelation.MergePatch)
		res, err := posts.Update(t.Context(), parsed, quarry.ByID(int64(1)), quarry.Scope{})
		require.NoError(t, err)
		assert.Positive(t, res.RelationRows)
		var pairs [][]any
		for _, row := range normalizeInts(t, b.tableRows(t, db, "post_tags", "post_id", "tag_id")) {
			if row[0] == int64(1) {
				pairs = append(pairs, row[1:])
			}
		}
		assert.Equal(t, [][]any{{int64(5)}}, pairs)
		if b.engine == SQLite {
			assert.Equal(t, []string{"integer"}, dbtest.QueryRows[string](t, db, `SELECT typeof(tag_id) FROM post_tags WHERE post_id = 1`))
		}
	})
}
