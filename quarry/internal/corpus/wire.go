//go:build integration

package corpus

import (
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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/internal/dbtest"
	"github.com/ashtonian/pkg/quarry/internal/quarrytest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
	"github.com/ashtonian/pkg/quarry/quarryopenapi"
)

// The wire fixture the SDKs are held to: the requests a client sends and
// the answers quarry's routes gave them, recorded by serving resources
// through quarryhttp on each engine, whose answers all equal the one
// fixture. The Go client's tests (quarry/client, a module of its own) and
// the TypeScript client's (sdk/ts/src/client.test.ts) replay each exchange:
// the request they build must equal the recorded one, and they decode the
// recorded answer, so both SDKs and the routes agree on every byte. The
// recorded sequence is replayed through every binding of the contract too
// (exchangetest.Check): the bare routes, and quarryhttp in JSON and in a
// second encoding.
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
// column, each escaped on its own. It is soft-deleted; its deletion stamp,
// the clock's instant, is not sent, so the record does not hold it.
type wireStock struct {
	WarehouseID string     `json:"warehouse_id" db:"warehouse_id"`
	SKU         string     `json:"sku"          db:"sku"`
	Qty         int        `json:"qty"          db:"qty" quarry:"patch"`
	DeletedAt   *time.Time `json:"-"            db:"deleted_at"`
}

// wireNote is keyed by a client or by the server (ClientOrGeneratedKeys):
// a create body may name its key, and the server makes the key of one that
// names none.
type wireNote struct {
	ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
	Text string `json:"text" db:"text" quarry:"patch,required"`
}

// wireNoteKeys numbers the keys it makes from one, note-1 first: a
// server's keys for the wire_notes rows that name none.
type wireNoteKeys struct{ n *atomic.Int64 }

func (k wireNoteKeys) NewKey(context.Context) (quarry.Key, error) {
	n := k.n.Add(1)
	key := quarry.Key{fmt.Sprintf("note-%d", n)}
	return key, nil
}

// wireViewHeader names the view of wire_items a request asks for. Each
// route puts it in the request's context (inWireView), as an application
// puts the tenant its authentication found, and the view function reads it
// there.
const wireViewHeader = "X-Wire-View"

type wireViewKey struct{}

type sdkWire struct {
	// Params are the list request parameter names (filter.Param*), keyed by
	// constant, so the SDK's query encoding follows the server's names.
	Params map[string]string `json:"params"`
	// Totals are the include_total values (filter.Total), and PageInfo the
	// members a page's page_info encodes (filter.PageInfo), so the SDK's
	// totals and page info follow the server's.
	Totals   []filter.Total `json:"totals"`
	PageInfo []string       `json:"page_info"`
	PageSize int            `json:"page_size"`
	Sort     string         `json:"sort"`
	// List is a keyset walk of the list route, a page per call, each
	// request carrying the end cursor of the page before it.
	List []exchangetest.Exchange `json:"list"`
	// Exchanges are the other requests the SDK sends, by name, with the
	// answers the handlers gave.
	Exchanges map[string]exchangetest.Exchange `json:"exchanges"`
}

func sdkWireFixture(t *testing.T, engine Engine) {
	runOn(t, engine, runSDKWireFixture)
}

func runSDKWireFixture(t *testing.T, b sqlBackend) {
	path := repositoryFixture(t, "sdk_wire.json")
	got, sequence := buildSDKWire(t, b)
	if updating() {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	} else {
		want, err := os.ReadFile(path)
		require.NoError(t, err, "missing fixture; regenerate with -update")
		require.JSONEq(t, string(want), string(got), "wire fixture is stale; regenerate with -update")
	}
	checkWireBindings(t, b, sequence)
	t.Run("QUERY", func(t *testing.T) {
		checkQueryHTTP(t, wireServer(t, wireDB(t, b), quarryhttp.WithQueryDiscovery(), quarryhttp.WithCodec(exchangetest.HexJSON)))
	})
}

func checkQueryHTTP(t *testing.T, server http.Handler) {
	t.Helper()
	const media = "application/json"
	hex := exchangetest.HexJSON.ContentType()
	types := media + ", " + hex
	send := func(method, body string, headers http.Header) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, wireItemsPrefix, strings.NewReader(body))
		req.Header = headers
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		return w
	}
	options := send("OPTIONS", "", nil)
	require.Equal(t, http.StatusNoContent, options.Code)
	assert.Equal(t, types, options.Header().Get("Accept-Query"))
	methods := strings.Split(options.Header().Get("Allow"), ", ")
	assert.ElementsMatch(t, []string{"GET", "HEAD", "QUERY", "POST", "DELETE", "OPTIONS", "PATCH"}, methods)
	lower := send("query", "{}", nil)
	require.Equal(t, http.StatusMethodNotAllowed, lower.Code)
	assert.ElementsMatch(t, methods, strings.Split(lower.Header().Get("Allow"), ", "))

	for _, h := range []http.Header{nil, {"Content-Type": {media, hex}}} {
		bad := send("QUERY", "{}", h)
		require.Equal(t, http.StatusUnsupportedMediaType, bad.Code)
		assert.Equal(t, types, bad.Header().Get("Accept-Query"))
	}
	first := send("QUERY", "{}", http.Header{"Content-Type": {media}})
	require.Equal(t, http.StatusOK, first.Code)
	tag := first.Header().Get("ETag")
	require.NotEmpty(t, tag)
	assert.Equal(t, "private, no-cache", first.Header().Get("Cache-Control"))
	assert.Equal(t, types, first.Header().Get("Accept-Query"))
	assert.ElementsMatch(t, []string{"Prefer", "Accept"}, first.Header().Values("Vary"))
	encoded, err := exchangetest.HexJSON.Encode(map[string]any{})
	require.NoError(t, err)
	other := send("QUERY", string(encoded), http.Header{"Content-Type": {hex}, "Accept": {hex}, "If-None-Match": {tag}})
	require.Equal(t, http.StatusOK, other.Code)
	assert.Equal(t, hex, other.Header().Get("Content-Type"))
	otherTag := other.Header().Get("ETag")
	require.NotEmpty(t, otherTag)
	assert.NotEqual(t, tag, otherTag)
	var decoded json.RawMessage
	require.NoError(t, exchangetest.HexJSON.Decode(other.Body.Bytes(), &decoded))
	assert.JSONEq(t, first.Body.String(), string(decoded))
	cached := send("QUERY", "{}", http.Header{"Content-Type": {media}, "Accept": {hex}, "If-None-Match": {"W/" + otherTag}})
	require.Equal(t, http.StatusNotModified, cached.Code)
	assert.Empty(t, cached.Body.Bytes())
	for _, field := range []string{"ETag", "Cache-Control", "Vary", "Accept-Query"} {
		assert.Equal(t, other.Header().Values(field), cached.Header().Values(field), field)
	}
	for _, tt := range []struct {
		name, body, field, value string
		status                   int
	}{
		{"changed filter", `{"filter":` + wireNoRow + `}`, "If-None-Match", tag, 200},
		{"range ignored", "{}", "Range", "bytes=0-1", 200},
		{"wildcard", "{}", "If-None-Match", "*", 304},
		{"weak if-match", "{}", "If-Match", "W/" + tag, 412},
		{"unsupported", "{}", "Accept", "text/plain", 406},
		{"excluded", "{}", "Accept", "*/*;q=0", 406},
		{"required profile", "{}", "Accept", `application/json;profile="urn:example:v2", application/json;q=0`, 406},
		{"profile last", "{}", "Accept", `application/json;q=0, application/json;profile="urn:example:v2"`, 406},
		{"quoted commas", "{}", "Accept", `text/plain;note="a, application/json, b"`, 406},
		{"profile excluded", "{}", "Accept", `application/json;profile="v2";q=0, application/json`, 200},
		{"missing type", "{}", "Content-Type", "", 415},
		{"mismatched type", "{}", "Content-Type", "text/plain", 415},
		{"patch type", "{}", "Content-Type", "application/merge-patch+x-hexjson", 415},
		{"unsupported coding", "{}", "Content-Encoding", "gzip", 415},
		{"bad hex", "{}", "Content-Type", hex, 422},
		{"duplicate field", `{"sort":"id","sort":"name"}`, "Content-Type", media, 422},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{"Content-Type": {media}}
			h.Set(tt.field, tt.value)
			got := send("QUERY", tt.body, h)
			assert.Equal(t, tt.status, got.Code, got.Body.String())
			if tt.status == http.StatusUnsupportedMediaType {
				assert.Equal(t, types, got.Header().Get("Accept-Query"))
			}
		})
	}
}

// checkWireBindings replays sequence, every exchange the fixture recorded in
// the order it was sent, through each binding of the contract, each on a
// database of its own seeded as the recording's was: the bare routes, with
// no HTTP stack; quarryhttp in JSON, encoding/json's and another encoder's;
// and quarryhttp with a second encoding, in it and in JSON. Every answer
// equals the recorded one, its ETag included whatever wrote the body.
func checkWireBindings(t *testing.T, b sqlBackend, sequence []exchangetest.Exchange) {
	t.Helper()
	routes := func(t *testing.T) exchangetest.Binding {
		router, err := exchangetest.NewRouter(wireMounts(t, wireDB(t, b))...)
		require.NoError(t, err)
		return router
	}
	plain := func(t *testing.T) exchangetest.Binding {
		binding := exchangetest.Handler(wireServer(t, wireDB(t, b)))
		return binding
	}
	encoder := func(t *testing.T) exchangetest.Binding {
		binding := exchangetest.Handler(wireServer(t, wireDB(t, b), quarryhttp.WithJSONEncoder(indentedJSON{})))
		return binding
	}
	hex := func(t *testing.T) exchangetest.Binding {
		binding := exchangetest.Handler(wireServer(t, wireDB(t, b), quarryhttp.WithCodec(exchangetest.HexJSON)))
		return binding
	}
	for _, tt := range []struct {
		name     string
		binding  func(t *testing.T) exchangetest.Binding
		encoding exchangetest.Codec
	}{
		{"routes", routes, exchangetest.JSON},
		{"quarryhttp/json", plain, exchangetest.JSON},
		{"quarryhttp+encoder/json", encoder, exchangetest.JSON},
		{"quarryhttp+hexjson/hexjson", hex, exchangetest.HexJSON},
		{"quarryhttp+hexjson/json", hex, exchangetest.JSON},
	} {
		t.Run("binding/"+tt.name, func(t *testing.T) {
			err := exchangetest.Check(t.Context(), tt.binding(t), sequence, tt.encoding)
			require.NoError(t, err)
		})
	}
}

// indentedJSON is a quarryhttp.JSONEncoder that writes other bytes than the
// default for every document.
type indentedJSON struct{}

func (indentedJSON) Encode(v any) ([]byte, error) {
	body, err := json.MarshalIndent(v, "", "  ")
	return body, err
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
	b.load(t, db, sqlTable{name: "wire_stock", key: []string{"warehouse_id", "sku"}, columns: []sqlColumn{text("warehouse_id"), text("sku"), column[int64]("qty").required(), column[time.Time]("deleted_at")}},
		[][]any{{"w1", "a/b", 0, nil}, {"w1", "a", 0, nil}, {"w2", "a/b", 0, nil}})
	b.create(t, db, sqlTable{name: "wire_notes", key: []string{"id"}, columns: []sqlColumn{text("id"), text("text")}})
	return p
}

// wireAPI is what the fixture's server serves: wire_items, wire_stock and
// wire_notes' routes and the schema routes, built by quarry/exchange, and
// the registry the schema routes serve. wire_items' rows are tagged by
// digest (rowtag.Digest); wire_stock's, keyed by two columns and
// soft-deleted, carry no tag, and its totals count at most two of its
// three rows (TotalsUpTo); the server numbers the keys of the
// wire_notes rows that name none, from one for each server. A request
// whose X-Wire-View is "env" sees wire_items through a view declaring the
// path labels.env, in its lists, its facets and its schema document alike.
type wireAPI struct {
	reg          *quarry.SchemaRegistry
	items        *quarry.Resource[wireItem]
	stock        *quarry.Resource[wireStock]
	notes        *quarry.Resource[wireNote]
	itemRoutes   []exchange.Route
	stockRoutes  []exchange.Route
	noteRoutes   []exchange.Route
	schemaRoutes []exchange.Route
}

// The prefixes the fixture's server mounts its routes at.
const (
	wireItemsPrefix   = "/wire_items"
	wireStockPrefix   = "/wire_stock"
	wireNotesPrefix   = "/wire_notes"
	wireSchemasPrefix = ""
)

// newWireAPI builds the fixture's routes on p.
func newWireAPI(tb testing.TB, p *quarry.Provider) wireAPI {
	tb.Helper()
	itemsDef := quarry.MustDefine[wireItem]("wire_items")
	partsDef := quarry.MustDefine[wirePart]("wire_parts")
	model := quarry.MustModel(quarry.Related(itemsDef, "parts", quarry.HasMany(partsDef, "item_id", quarry.Indexed(), quarry.Expandable(), quarry.ExpandLimit(wirePartsPerOwner), quarry.OnDelete(quarry.Orphan))))
	bound := quarrytest.BindModel(tb, model, p)
	items := quarry.Of(bound, itemsDef)
	parts := quarry.Of(bound, partsDef)
	stock := quarry.MustNew[wireStock](p, "wire_stock", quarry.PrimaryKey("warehouse_id", "sku"), quarry.DeletedColumn("deleted_at"), quarry.TotalsUpTo(2))
	notes := quarry.MustNew[wireNote](p, "wire_notes", quarry.ClientOrGeneratedKeys(), quarry.WithKeyGenerator(wireNoteKeys{n: &atomic.Int64{}}))
	env := filter.PathDecl{Path: "labels.env", Type: core.FieldTypeString, Sort: true, Facet: &filter.FacetSchema{Type: filter.FacetTerms}}
	envItems, err := items.WithPaths(env)
	require.NoError(tb, err)
	view := func(ctx context.Context) (*quarry.Resource[wireItem], error) {
		picked := ctx.Value(wireViewKey{})
		if picked == "env" {
			return envItems, nil
		}
		return items, nil
	}
	reg := quarry.NewSchemaRegistry()
	require.NoError(tb, quarry.RegisterResourceViews(reg, items, view))
	require.NoError(tb, quarry.RegisterResource(reg, parts))
	require.NoError(tb, quarry.RegisterResource(reg, stock))
	require.NoError(tb, quarry.RegisterResource(reg, notes))

	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) {
		return quarry.Scope{}, nil
	}
	digest, err := rowtag.Digest(items)
	require.NoError(tb, err)
	itemRoutes, err := exchange.Routes(items, scopeOf, exchange.WithTagger[wireItem](digest), exchange.WithViews(view))
	require.NoError(tb, err)
	stockRoutes, err := exchange.Routes(stock, scopeOf)
	require.NoError(tb, err)
	noteRoutes, err := exchange.Routes(notes, scopeOf)
	require.NoError(tb, err)
	schemaRoutes, err := exchange.SchemaRoutes(reg)
	require.NoError(tb, err)
	api := wireAPI{reg: reg, items: items, stock: stock, notes: notes, itemRoutes: itemRoutes, stockRoutes: stockRoutes, noteRoutes: noteRoutes, schemaRoutes: schemaRoutes}
	return api
}

// wireMounts are the fixture's routes, as a quarry server mounts them.
func wireMounts(t *testing.T, p *quarry.Provider) []exchangetest.Mount {
	t.Helper()
	api := newWireAPI(t, p)
	mounts := []exchangetest.Mount{
		{Prefix: wireItemsPrefix, Routes: inWireView(api.itemRoutes)},
		{Prefix: wireStockPrefix, Routes: api.stockRoutes},
		{Prefix: wireNotesPrefix, Routes: api.noteRoutes},
		{Prefix: wireSchemasPrefix, Routes: inWireView(api.schemaRoutes)},
	}
	return mounts
}

// WireDocument is the OpenAPI document of the routes the SDK wire fixture
// (testdata/sdk_wire.json) was recorded through, built on p, which may be a
// provider that compiles statements without a database: the document
// every recorded request and answer is held to.
func WireDocument(tb testing.TB, p *quarry.Provider) *quarryopenapi.Document {
	tb.Helper()
	api := newWireAPI(tb, p)
	doc, err := quarryopenapi.Build(quarryopenapi.Info{Title: "SDK wire fixture", Version: "1"}, api.reg,
		quarryopenapi.Resource(wireItemsPrefix, api.items, api.itemRoutes),
		quarryopenapi.Resource(wireStockPrefix, api.stock, api.stockRoutes),
		quarryopenapi.Resource(wireNotesPrefix, api.notes, api.noteRoutes),
		quarryopenapi.Schemas(wireSchemasPrefix, api.schemaRoutes),
	)
	require.NoError(tb, err)
	return doc
}

// wireServer serves wireMounts on p through quarryhttp with opts, as a
// quarry server does. Every request the recording sends is answered by a
// route: an error left to the application, or a failure reported, fails
// it.
func wireServer(t *testing.T, p *quarry.Provider, opts ...quarryhttp.Option) http.Handler {
	t.Helper()
	opts = append(opts,
		quarryhttp.WithErrorHandler(func(w http.ResponseWriter, r *http.Request, err error) {
			t.Fatalf("%s %s: %v", r.Method, r.URL, err)
		}),
		quarryhttp.WithReporter(func(r *http.Request, err error) {
			t.Errorf("%s %s: %v", r.Method, r.URL, err)
		}),
	)
	binding, err := quarryhttp.New(opts...)
	require.NoError(t, err)
	mux := http.NewServeMux()
	for _, m := range wireMounts(t, p) {
		require.NoError(t, binding.Mount(mux, m.Prefix, m.Routes))
	}
	return mux
}

// inWireView is routes, each serving a request under the view its
// X-Wire-View names, put in the request's context, where the view
// function the routes and the registry share reads it.
func inWireView(routes []exchange.Route) []exchange.Route {
	viewed := slices.Clone(routes)
	for i := range viewed {
		serve := routes[i].Serve
		viewed[i].Serve = func(ctx context.Context, req exchange.Request) (exchange.Response, error) {
			view := ""
			if req.Header != nil {
				values := req.Header.Values(wireViewHeader)
				if len(values) > 0 {
					view = values[0]
				}
			}
			inView := context.WithValue(ctx, wireViewKey{}, view)
			res, err := serve(inView, req)
			return res, err
		}
	}
	return viewed
}

// wireRecorder records exchanges through a binding, keeping each in the
// order it was sent: a replay reproduces the recording only in that order.
type wireRecorder struct {
	t       *testing.T
	binding exchangetest.Binding
	// exchanges are the named exchanges, the fixture's Exchanges.
	exchanges map[string]exchangetest.Exchange
	// sequence is every exchange sent, in order.
	sequence []exchangetest.Exchange
}

// send sends req through the binding and returns it with the answer,
// appended to the sequence as name.
func (r *wireRecorder) send(name string, req exchangetest.Request) exchangetest.Exchange {
	r.t.Helper()
	res, err := exchangetest.Record(r.t.Context(), r.binding, req)
	require.NoError(r.t, err, name)
	if res.Status == http.StatusNotModified || res.Status == http.StatusNoContent {
		require.Empty(r.t, res.Body, "%s: answered %d with a body", name, res.Status)
	} else {
		require.NotEmpty(r.t, res.Body, "%s: answered %d with no body", name, res.Status)
	}
	ex := exchangetest.Exchange{Name: name, Request: req, Response: res}
	r.sequence = append(r.sequence, ex)
	return ex
}

// record is send, the exchange kept as one of the fixture's named
// exchanges.
func (r *wireRecorder) record(name string, req exchangetest.Request) exchangetest.Exchange {
	r.t.Helper()
	ex := r.send(name, req)
	r.exchanges[name] = ex
	return ex
}

func (r *wireRecorder) checkQuery(body json.RawMessage, want exchangetest.Exchange) exchangetest.Exchange {
	r.t.Helper()
	req := exchangetest.Request{Method: "QUERY", Path: "/wire_items", ContentType: "application/json", Body: body}
	res, err := exchangetest.Record(r.t.Context(), r.binding, req)
	require.NoError(r.t, err)
	require.Equal(r.t, http.StatusOK, res.Status)
	require.JSONEq(r.t, string(want.Response.Body), string(res.Body), want.Name)
	require.NotEmpty(r.t, res.Header["ETag"])
	req.Header = map[string]string{"If-None-Match": res.Header["ETag"]}
	cached, err := exchangetest.Record(r.t.Context(), r.binding, req)
	require.NoError(r.t, err)
	require.Equal(r.t, http.StatusNotModified, cached.Status)
	require.Equal(r.t, res.Header, cached.Header)
	require.Empty(r.t, cached.Body)
	ex := exchangetest.Exchange{Request: req, Response: res}
	return ex
}

// listGET is the GET of the list q's parameters ask for.
func listGET(q url.Values) exchangetest.Request {
	request := exchangetest.Request{Method: http.MethodGet, Path: "/wire_items", Query: q}
	return request
}

// The filters the recorded lists send, as the clients encode them: every
// condition in operator form.
const (
	wireNotEcho = `{"name":{"$ne":"echo"}}`
	wireNoRow   = `{"id":{"$eq":"zz"}}`
	wireUnknown = `{"nope":{"$eq":1}}`
)

// jsonMembers are the JSON member names of struct type typ's fields, in
// field order.
func jsonMembers(typ reflect.Type) []string {
	var members []string
	for i := range typ.NumField() {
		field := typ.Field(i)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		members = append(members, name)
	}
	return members
}

// pageOf decodes the page of a list call.
func pageOf(t *testing.T, c exchangetest.Exchange) filter.Page[wireItem] {
	t.Helper()
	require.Equal(t, http.StatusOK, c.Response.Status, "%s", c.Response.Body)
	var page filter.Page[wireItem]
	require.NoError(t, json.Unmarshal(c.Response.Body, &page))
	return page
}

func buildSDKWire(t *testing.T, b sqlBackend) ([]byte, []exchangetest.Exchange) {
	t.Helper()
	wire := sdkWire{
		Params: map[string]string{
			"ParamFilter": filter.ParamFilter, "ParamSort": filter.ParamSort, "ParamCursor": filter.ParamCursor,
			"ParamPageSize": filter.ParamPageSize, "ParamIncludeTotal": filter.ParamIncludeTotal,
			"ParamIncludeDeleted": filter.ParamIncludeDeleted, "ParamSearch": filter.ParamSearch,
			"ParamFacets": filter.ParamFacets, "ParamFields": filter.ParamFields, "ParamInclude": filter.ParamInclude,
			"ParamExpand": filter.ParamExpand,
		},
		Totals:    []filter.Total{filter.TotalExact, filter.TotalEstimated},
		PageInfo:  jsonMembers(reflect.TypeFor[filter.PageInfo]()),
		PageSize:  2,
		Sort:      "name",
		Exchanges: map[string]exchangetest.Exchange{},
	}
	rec := &wireRecorder{t: t, binding: exchangetest.Handler(wireServer(t, wireDB(t, b))), exchanges: wire.Exchanges}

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
		call := rec.send("list["+strconv.Itoa(n)+"]", listGET(q))
		wire.List = append(wire.List, call)
		page := pageOf(t, call)
		if !page.PageInfo.HasNextPage {
			break
		}
		q = from(page.PageInfo.EndCursor)
	}
	require.Len(t, wire.List, 3)
	cursor := pageOf(t, wire.List[0]).PageInfo.EndCursor
	next := json.RawMessage(`{"sort":"` + wire.Sort + `","page_size":` + pageSize + `,"include":["tags"],"facets":["name"],"cursor":"` + string(cursor) + `"}`)
	second := rec.checkQuery(next, wire.List[1])
	third, err := exchangetest.Record(t.Context(), rec.binding, listGET(from(pageOf(t, second).PageInfo.EndCursor)))
	require.NoError(t, err)
	require.JSONEq(t, string(wire.List[2].Response.Body), string(third.Body))

	// The page before the walk's second: its start cursor seeks backwards.
	rec.record("list_backward", listGET(from(pageOf(t, wire.List[1]).PageInfo.StartCursor)))

	filtered := url.Values{
		filter.ParamFilter: {wireNotEcho}, filter.ParamSort: {"-name"},
		filter.ParamPageSize: {pageSize}, filter.ParamIncludeTotal: {"exact"},
	}
	rec.record("list_total", listGET(filtered))
	// An estimated total of a population this small is counted, on every
	// engine: PostgreSQL's estimate falls below the default threshold.
	estimated := maps.Clone(filtered)
	estimated.Set(filter.ParamIncludeTotal, string(filter.TotalEstimated))
	rec.record("list_estimated", listGET(estimated))
	require.JSONEq(t, string(wire.Exchanges["list_total"].Response.Body), string(wire.Exchanges["list_estimated"].Response.Body))
	// wire_stock's three rows count two, its bound, which the total
	// reports as at least that many.
	bounded := url.Values{filter.ParamPageSize: {"1"}, filter.ParamIncludeTotal: {string(filter.TotalExact)}}
	rec.record("list_total_at_least", exchangetest.Request{Method: http.MethodGet, Path: wireStockPrefix, Query: bounded})
	var stockPage filter.Page[wireStock]
	require.NoError(t, json.Unmarshal(wire.Exchanges["list_total_at_least"].Response.Body, &stockPage))
	require.Equal(t, filter.PageInfo{HasNextPage: true, EndCursor: stockPage.PageInfo.EndCursor, TotalCount: new(int64(2)), TotalCountAtLeast: true}, stockPage.PageInfo)
	body := json.RawMessage(`{"filter":` + wireNotEcho + `,"sort":"-name","page_size":` + pageSize + `,"include_total":"exact"}`)
	rec.record("list_post", exchangetest.Request{Method: http.MethodPost, Path: "/wire_items/query", ContentType: "application/json", Body: body})
	before := rec.checkQuery(body, wire.Exchanges["list_total"])
	require.JSONEq(t, string(wire.Exchanges["list_post"].Response.Body), string(before.Response.Body))

	// The same list under a field mask: each item has the masked members
	// only, and the page info is the unmasked list's.
	masked := maps.Clone(filtered)
	masked.Set(filter.ParamFields, "name")
	rec.record("list_masked", listGET(masked))
	rec.checkQuery(json.RawMessage(`{"filter":`+wireNotEcho+`,"sort":"-name","page_size":`+pageSize+`,"include_total":"exact","fields":["name"]}`), wire.Exchanges["list_masked"])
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
	rec.record("list_expanded", listGET(expanded))
	expandedBody := json.RawMessage(`{"sort":"` + wire.Sort + `","page_size":` + pageSize + `,"expand":["parts"],"` + filter.ExpandFieldsParam("parts") + `":["state"]}`)
	rec.record("list_expanded_post", exchangetest.Request{Method: http.MethodPost, Path: "/wire_items/query", ContentType: "application/json", Body: expandedBody})
	rec.checkQuery(expandedBody, wire.Exchanges["list_expanded"])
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
		filter.ParamFilter: {wireNoRow}, filter.ParamIncludeTotal: {"exact"},
		filter.ParamInclude: {"tags"}, filter.ParamFacets: {"name"},
	}
	rec.record("list_empty", listGET(none))
	require.Contains(t, string(wire.Exchanges["list_empty"].Response.Body), `"items":[]`)

	// Facets ride the list: page_size=0 reads no rows, only the facets,
	// by GET and by the body form.
	rec.record("facets", listGET(url.Values{filter.ParamFilter: {wireNotEcho}, filter.ParamFacets: {"name"}, filter.ParamPageSize: {"0"}}))
	facetsBody := json.RawMessage(`{"filter":` + wireNotEcho + `,"facets":["name"],"page_size":0}`)
	rec.record("facets_post", exchangetest.Request{Method: http.MethodPost, Path: "/wire_items/query", ContentType: "application/json", Body: facetsBody})
	rec.checkQuery(facetsBody, wire.Exchanges["facets"])
	require.JSONEq(t, string(wire.Exchanges["facets"].Response.Body), string(wire.Exchanges["facets_post"].Response.Body))
	require.Contains(t, string(wire.Exchanges["facets"].Response.Body), `"items":[]`)
	rec.record("error", listGET(url.Values{filter.ParamFilter: {wireUnknown}}))
	rec.record("schema", exchangetest.Request{Method: http.MethodGet, Path: "/schemas/wire_items"})
	rec.record("schemas", exchangetest.Request{Method: http.MethodGet, Path: "/schemas"})
	rec.record("schema_not_found", exchangetest.Request{Method: http.MethodGet, Path: "/schemas/gadgets"})
	// A request's view: its own document, with its own revision, and a
	// conditional GET of the base document by the revision it was served
	// with, answered 304.
	rec.record("schema_view", exchangetest.Request{Method: http.MethodGet, Path: "/schemas/wire_items", Header: map[string]string{wireViewHeader: "env"}})
	etag := wire.Exchanges["schema"].Response.Header["ETag"]
	require.NotEmpty(t, etag)
	require.NotEqual(t, etag, wire.Exchanges["schema_view"].Response.Header["ETag"], "a view has the revision of the paths it declares")
	rec.record("schema_not_modified", exchangetest.Request{Method: http.MethodGet, Path: "/schemas/wire_items", Header: map[string]string{"If-None-Match": etag}})

	// Patches next: they change the rows the lists read.
	rec.record("patch", exchangetest.Request{Method: http.MethodPatch, Path: "/wire_items/b", ContentType: "application/json", Body: json.RawMessage(`{"labels":{"env":"prod"}}`)})
	rec.record("patch_many", exchangetest.Request{
		Method: http.MethodPatch, Path: "/wire_items", Query: url.Values{"id[]": {"d", "zz"}},
		ContentType: "application/json", Body: json.RawMessage(`{"labels":{"env":"test"}}`),
	})
	// The row keyed (w1, a/b): a segment per key column, each escaped on
	// its own, so the SKU's slash stays in its segment.
	item := url.PathEscape("w1") + "/" + url.PathEscape("a/b")
	rec.record("patch_composite_key", exchangetest.Request{
		Method: http.MethodPatch, Path: "/wire_stock/" + item, ContentType: "application/json", Body: json.RawMessage(`{"qty":3}`),
	})
	// After the patches, which gave b and d an env: a list through the view
	// filters, sorts and counts the path it declares.
	byEnv := listGET(url.Values{
		filter.ParamFilter: {`{"labels.env":{"$in":["prod","test"]}}`}, filter.ParamSort: {"-labels.env"}, filter.ParamFacets: {"labels.env"},
	})
	byEnv.Header = map[string]string{wireViewHeader: "env"}
	rec.record("list_view", byEnv)
	require.Equal(t, []string{"d", "b"}, quarrytest.ItemIDs(pageOf(t, wire.Exchanges["list_view"]).Items, func(it wireItem) string { return it.ID }))

	recordWireWrites(rec)
	after, err := exchangetest.Record(t.Context(), rec.binding, before.Request)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, after.Status)
	assert.NotEqual(t, before.Response.Header["ETag"], after.Header["ETag"])
	assert.NotEqual(t, before.Response.Body, after.Body)

	wantStatus := map[string]int{
		"error": http.StatusUnprocessableEntity, "schema_not_found": http.StatusNotFound, "schema_not_modified": http.StatusNotModified,
		"get_not_modified": http.StatusNotModified, "get_not_found": http.StatusNotFound,
		"create": http.StatusCreated, "create_many": http.StatusCreated, "create_conflict": http.StatusConflict, "create_upsert_created": http.StatusCreated,
		"create_optional_key": http.StatusCreated, "replace_stale": http.StatusPreconditionFailed,
		"patch_minimal": http.StatusNoContent, "preference_refused": http.StatusBadRequest,
	}
	for name, call := range wire.Exchanges {
		want, ok := wantStatus[name]
		if !ok {
			want = http.StatusOK
		}
		require.Equal(t, want, call.Response.Status, "%s: %s", name, call.Response.Body)
		require.Contains(t, call.Response.Header["Vary"], "Prefer", "%s: every answer varies by Prefer", name)
	}
	require.Equal(t, []string{
		"create", "create_conflict", "create_many", "create_optional_key", "create_upsert", "create_upsert_created", "create_upsert_existing", "delete", "delete_composite_key", "delete_many", "error", "facets", "facets_post",
		"get", "get_expanded", "get_masked", "get_not_found", "get_not_modified", "list_backward", "list_empty", "list_estimated", "list_expanded", "list_expanded_post",
		"list_masked", "list_post", "list_total", "list_total_at_least", "list_view", "patch", "patch_composite_key", "patch_many", "patch_minimal",
		"preference_refused", "replace", "replace_stale", "restore_composite_key", "schema", "schema_not_found", "schema_not_modified", "schema_optional_key",
		"schema_view", "schemas",
	}, slices.Sorted(maps.Keys(wire.Exchanges)))
	requireDistinctRequests(t, wire)
	var stocked client.PatchAnswer[wireStock]
	require.NoError(t, json.Unmarshal(wire.Exchanges["patch_composite_key"].Response.Body, &stocked))
	require.Equal(t, []wireStock{{WarehouseID: "w1", SKU: "a/b", Qty: 3}}, stocked.Updated, "the pair names one row")

	out, err := json.MarshalIndent(wire, "", "  ")
	require.NoError(t, err)
	out = append(out, '\n')
	return out, rec.sequence
}

// requireDistinctRequests fails when two of wire's exchanges hold the same
// request: a replay answers a request by the exchange that records it, so
// each request must name one answer.
func requireDistinctRequests(t *testing.T, wire sdkWire) {
	t.Helper()
	calls := maps.Clone(wire.Exchanges)
	for i, call := range wire.List {
		calls["list["+strconv.Itoa(i)+"]"] = call
	}
	seen := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		req := calls[name].Request
		var body any
		if len(req.Body) > 0 {
			require.NoError(t, json.Unmarshal(req.Body, &body), name)
		}
		// json.Marshal sorts a map's members, so two requests that differ
		// only in member order or spacing encode alike.
		key, err := json.Marshal([]any{req.Method, req.Path, req.Query, req.Header, req.ContentType, body})
		require.NoError(t, err, name)
		other, ok := seen[string(key)]
		require.False(t, ok, "%s and %s record the same request", other, name)
		seen[string(key)] = name
	}
}

// recordWireWrites records the reads and writes of one row the contract
// adds, into exchanges: a get, tagged, by its ETag, under a mask, and with
// its relations' keys and rows (cut at their caps); a create of one row
// and of two, of a key held already, of three that merge on the key
// (on_conflict), one left, one created and one changed, and of one row
// left and one created on the key; a replace
// guarded by the create's ETag, and again by that stale tag; a patch under
// return=minimal and a preference refused under handling=strict; deletes
// of one row and of the rows id[] names, then a get of the deleted row;
// a soft delete of a row keyed by two columns, restored; and the schema
// document of wire_notes, whose create may name its key, with a create of
// a row naming it and of one leaving it to the server.
func recordWireWrites(rec *wireRecorder) {
	t := rec.t
	t.Helper()
	exchanges := rec.exchanges
	rec.record("get", exchangetest.Request{Method: http.MethodGet, Path: "/wire_items/b"})
	etag := exchanges["get"].Response.Header["ETag"]
	require.NotEmpty(t, etag, "a tagged row's get sends its ETag")
	rec.record("get_masked", exchangetest.Request{Method: http.MethodGet, Path: "/wire_items/b", Query: url.Values{filter.ParamFields: {"name"}}})
	require.Equal(t, etag, exchanges["get_masked"].Response.Header["ETag"], "a masked read carries the row's tag")
	related := url.Values{filter.ParamInclude: {"tags"}, filter.ParamExpand: {"parts"}, filter.ExpandFieldsParam("parts"): {"state"}}
	rec.record("get_expanded", exchangetest.Request{Method: http.MethodGet, Path: "/wire_items/b", Query: related})
	require.Equal(t, etag, exchanges["get_expanded"].Response.Header["ETag"], "a read with its relations carries the row's tag")
	var expandedRow struct {
		Relations map[string][]string            `json:"_relations"`
		Truncated []string                       `json:"_truncated"`
		Expanded  map[string]map[string]wirePart `json:"_expanded"`
	}
	require.NoError(t, json.Unmarshal(exchanges["get_expanded"].Response.Body, &expandedRow))
	require.Len(t, expandedRow.Relations["tags"], filter.DefaultMaxIncludePerRelation)
	require.Equal(t, []string{"p1", "p2"}, expandedRow.Relations["parts"])
	require.Equal(t, []string{"parts", "tags"}, expandedRow.Truncated, "b has more of each than the server carries")
	require.Equal(t, map[string]wirePart{"p1": {State: "ok"}, "p2": {State: "worn"}}, expandedRow.Expanded["parts"])
	rec.record("get_not_modified", exchangetest.Request{Method: http.MethodGet, Path: "/wire_items/b", Header: map[string]string{"If-None-Match": etag}})

	rec.record("create", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Body: json.RawMessage(`{"id":"f","name":"alpha","labels":{}}`),
	})
	created := exchanges["create"].Response.Header["ETag"]
	require.NotEmpty(t, created)
	require.Equal(t, "/wire_items/f", exchanges["create"].Response.Header["Location"])
	rec.record("create_many", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Body: json.RawMessage(`[{"id":"g","name":"bravo","labels":{}},{"id":"h","name":"charlie","labels":{}}]`),
	})
	rec.record("create_conflict", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Body: json.RawMessage(`{"id":"f","name":"delta","labels":{}}`),
	})
	rec.record("create_upsert", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Query: url.Values{"on_conflict": {quarry.KeyConflict}, "resolution": {"merge"}},
		Body:  json.RawMessage(`[{"id":"g","name":"bravo","labels":{}},{"id":"i","name":"echo","labels":{}},{"id":"h","name":"delta","labels":{}}]`),
	})
	var upserted client.CreateAnswer[wireItem]
	require.NoError(t, json.Unmarshal(exchanges["create_upsert"].Response.Body, &upserted))
	require.Equal(t, &client.CreateIndexes{Created: []int{1}, Updated: []int{2}, Existing: []int{0}}, upserted.Indexes,
		"g is left as it stands, i created and h renamed")
	require.Empty(t, exchanges["create_upsert"].Response.Header["Location"], "a batch names no one row")
	rec.record("create_upsert_existing", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Query: url.Values{"on_conflict": {quarry.KeyConflict}, "resolution": {"skip"}},
		Body:  json.RawMessage(`{"id":"h","name":"echo","labels":{}}`),
	})
	require.NotEmpty(t, exchanges["create_upsert_existing"].Response.Header["ETag"], "one row's answer carries its tag, whatever its outcome")
	require.Empty(t, exchanges["create_upsert_existing"].Response.Header["Location"], "a row left as it stood was not created")
	rec.record("create_upsert_created", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_items", ContentType: "application/json",
		Query: url.Values{"on_conflict": {quarry.KeyConflict}, "resolution": {"merge"}},
		Body:  json.RawMessage(`{"id":"j","name":"alpha","labels":{}}`),
	})
	require.NotEmpty(t, exchanges["create_upsert_created"].Response.Header["ETag"])
	require.Equal(t, "/wire_items/j", exchanges["create_upsert_created"].Response.Header["Location"])

	replaced := json.RawMessage(`{"id":"f","name":"bravo","labels":{"env":"dev"},"unit/si~v":"kg"}`)
	rec.record("replace", exchangetest.Request{
		Method: http.MethodPut, Path: "/wire_items/f", ContentType: "application/json", Body: replaced,
		Header: map[string]string{"If-Match": created},
	})
	require.NotEqual(t, created, exchanges["replace"].Response.Header["ETag"], "the replace moved the row's tag")
	rec.record("replace_stale", exchangetest.Request{
		Method: http.MethodPut, Path: "/wire_items/f", ContentType: "application/json",
		Body:   json.RawMessage(`{"id":"f","name":"charlie","labels":{},"unit/si~v":null}`),
		Header: map[string]string{"If-Match": created},
	})
	rec.record("patch_minimal", exchangetest.Request{
		Method: http.MethodPatch, Path: "/wire_items/f", ContentType: "application/json", Body: json.RawMessage(`{"name":"delta"}`),
		Header: map[string]string{"Prefer": "return=minimal"},
	})
	rec.record("preference_refused", exchangetest.Request{
		Method: http.MethodPatch, Path: "/wire_items/f", ContentType: "application/json", Body: json.RawMessage(`{"name":"echo"}`),
		Header: map[string]string{"Prefer": "handling=strict, respond-async"},
	})

	rec.record("delete", exchangetest.Request{Method: http.MethodDelete, Path: "/wire_items/f"})
	rec.record("delete_many", exchangetest.Request{Method: http.MethodDelete, Path: "/wire_items", Query: url.Values{"id[]": {"g", "zz"}}})
	rec.record("get_not_found", exchangetest.Request{Method: http.MethodGet, Path: "/wire_items/f"})

	item := url.PathEscape("w2") + "/" + url.PathEscape("a/b")
	rec.record("delete_composite_key", exchangetest.Request{Method: http.MethodDelete, Path: "/wire_stock/" + item})
	rec.record("restore_composite_key", exchangetest.Request{Method: http.MethodPost, Path: "/wire_stock/" + item + "/restore"})

	rec.record("schema_optional_key", exchangetest.Request{Method: http.MethodGet, Path: "/schemas/wire_notes"})
	var notesDoc client.Schema
	require.NoError(t, json.Unmarshal(exchanges["schema_optional_key"].Response.Body, &notesDoc))
	require.Equal(t, string(quarry.KeySourceClientOrGenerated), notesDoc.KeySource)
	require.NotNil(t, notesDoc.Create)
	require.False(t, notesDoc.Create.Fields["id"].Required, "a create may leave the key out")
	rec.record("create_optional_key", exchangetest.Request{
		Method: http.MethodPost, Path: "/wire_notes", ContentType: "application/json",
		Body: json.RawMessage(`[{"id":"named","text":"named by the client"},{"text":"keyed by the server"}]`),
	})
	var notes client.CreateAnswer[wireNote]
	require.NoError(t, json.Unmarshal(exchanges["create_optional_key"].Response.Body, &notes))
	require.Equal(t, []wireNote{{ID: "named", Text: "named by the client"}, {ID: "note-1", Text: "keyed by the server"}}, notes.Created)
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
	tags, err := quarry.Define[wireTag]("tags")
	require.NoError(t, err)
	labels, err := quarry.Define[wirePlainTag]("labels")
	require.NoError(t, err)
	postsDef, err := quarry.Define[wirePost]("posts")
	require.NoError(t, err)
	model, err := quarry.NewModel(
		quarry.Related(postsDef, "tags", quarry.ManyToMany(tags, quarry.Through("post_tags", "post_id", "tag_id"), quarry.Writable())),
		quarry.Related(postsDef, "labels", quarry.ManyToMany(labels, quarry.Through("post_labels", "post_id", "label_id"), quarry.Writable())),
	)
	require.NoError(t, err)
	bound := quarrytest.BindModel(t, model, p)
	posts := quarry.Of(bound, postsDef)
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
