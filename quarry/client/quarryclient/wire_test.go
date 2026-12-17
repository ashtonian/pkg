//go:build unit

package quarryclient

// The client against quarry's recorded wire (quarry's testdata/sdk_wire.json):
// a server that answers each recorded request with the answer quarry's
// handlers gave it, and fails the test on any request it has no record of.
// Every exchange is sent through the client's own methods, so each request
// the client sends is the recorded one and each recorded answer decodes into
// the client's types; a new exchange fails until a call here sends it.

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/quarry/client"
)

// wireRequest is a recorded request. Header holds the headers the
// exchange is about beside Content-Type: the view a request asks for, a
// conditional GET's If-None-Match.
type wireRequest struct {
	Method      string            `json:"method"`
	Path        string            `json:"path"`
	Query       url.Values        `json:"query"`
	Header      map[string]string `json:"header"`
	ContentType string            `json:"content_type"`
	Body        json.RawMessage   `json:"body"`
}

// wireResponse is a recorded answer. Header holds a schema document's
// ETag; a 304 has no body.
type wireResponse struct {
	Status      int               `json:"status"`
	Header      map[string]string `json:"header"`
	ContentType string            `json:"content_type"`
	Body        json.RawMessage   `json:"body"`
}

type wireCall struct {
	Request  wireRequest  `json:"request"`
	Response wireResponse `json:"response"`
}

type sdkWire struct {
	PageSize  int                 `json:"page_size"`
	Sort      string              `json:"sort"`
	List      []wireCall          `json:"list"`
	Exchanges map[string]wireCall `json:"exchanges"`
}

func readWire(t *testing.T) sdkWire {
	t.Helper()
	var wire sdkWire
	err := json.Unmarshal(readCorpus(t, sdkWirePath), &wire)
	if err != nil {
		t.Fatalf("decoding %s: %v", sdkWirePath, err)
	}
	if len(wire.List) == 0 || len(wire.Exchanges) == 0 {
		t.Fatalf("%s records no exchanges", sdkWirePath)
	}
	return wire
}

// replay is the recorded server: it answers a request the recording holds
// with its recorded answer, and fails the test on any other.
type replay struct {
	t     *testing.T
	calls map[string]wireCall
	// headers are the request headers any exchange records: a request
	// matches an exchange only with each of them as that exchange has it,
	// absent where it records none.
	headers []string
	mu      sync.Mutex
	// sent counts the requests that matched each exchange.
	sent map[string]int
}

func newReplay(t *testing.T, wire sdkWire) *replay {
	calls := maps.Clone(wire.Exchanges)
	for i, c := range wire.List {
		calls["list["+strconv.Itoa(i)+"]"] = c
	}
	var headers []string
	for _, c := range calls {
		for name := range c.Request.Header {
			if !slices.Contains(headers, name) {
				headers = append(headers, name)
			}
		}
	}
	r := &replay{t: t, calls: calls, headers: headers, sent: map[string]int{}}
	return r
}

func (r *replay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		r.t.Errorf("reading the body of %s %s: %v", req.Method, req.URL, err)
	}
	for name, c := range r.calls {
		if !r.matches(c.Request, req, body) {
			continue
		}
		r.mu.Lock()
		r.sent[name]++
		r.mu.Unlock()
		for header, value := range c.Response.Header {
			w.Header().Set(header, value)
		}
		if c.Response.ContentType != "" {
			w.Header().Set("Content-Type", c.Response.ContentType)
		}
		w.WriteHeader(c.Response.Status)
		_, _ = w.Write(c.Response.Body)
		return
	}
	r.t.Errorf("no exchange records %s %s (Content-Type %q) with body %s", req.Method, req.URL, req.Header.Get("Content-Type"), body)
	w.WriteHeader(http.StatusTeapot)
}

// matches reports whether req, with body, is the recorded request.
func (r *replay) matches(recorded wireRequest, req *http.Request, body []byte) bool {
	matched := req.Method != recorded.Method || req.URL.EscapedPath() != recorded.Path
	if matched {
		return false
	}
	for _, name := range r.headers {
		header := req.Header.Get(name)
		if header != recorded.Header[name] {
			return false
		}
	}
	query := req.URL.Query()
	if (len(query) != 0 || len(recorded.Query) != 0) && !reflect.DeepEqual(query, recorded.Query) {
		return false
	}
	if len(recorded.Body) == 0 || string(recorded.Body) == "null" {
		matches := len(body) == 0 && req.Header.Get("Content-Type") == ""
		return matches
	}
	matches := req.Header.Get("Content-Type") == recorded.ContentType && sameJSON(body, recorded.Body)
	return matches
}

// wireItem is a row of the recorded resource, wire_items.
type wireItem struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Unit   *string           `json:"unit/si~v"`
}

type wireItemPatch struct {
	Labels client.Nullable[map[string]string] `json:"labels,omitzero"`
}

// viewTransport sends each request with the recorded server's view header,
// as an application's transport sends the tenant its views are picked by.
type viewTransport struct {
	view string
	next http.RoundTripper
}

func (v viewTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("X-Wire-View", v.view)
	roundTrip, err := v.next.RoundTrip(req)
	return roundTrip, err
}

// stockRow is a row of wire_stock, keyed by two columns.
type stockRow struct {
	WarehouseID string `json:"warehouse_id"`
	SKU         string `json:"sku"`
	Qty         int    `json:"qty"`
}

type stockPatch struct {
	Qty client.Nullable[int] `json:"qty,omitzero"`
}

// Every recorded exchange, sent through the client: each request is the
// recorded one and each answer decodes into the client's types.
func TestWire_EveryExchangeThroughTheClient(t *testing.T) {
	wire := readWire(t)
	served := newReplay(t, wire)
	srv := httptest.NewServer(served)
	t.Cleanup(srv.Close)
	api := newAPI(t, srv, Config{})
	items := newClient[wireItem, wireItemCreate, wireItemPatch](t, api, "wire_items")
	ctx := t.Context()

	name := client.NewSortableText[wireItem](wire.Sort)
	filtered := client.ListParams[wireItem]{Filter: name.Ne("echo"), Sort: client.Sort[wireItem]{name.Desc()}, PageSize: wire.PageSize, IncludeTotal: client.TotalExact}

	t.Run("a walk follows the decoded cursors", func(t *testing.T) {
		walk := client.ListParams[wireItem]{Sort: client.Sort[wireItem]{name.Asc()}, PageSize: wire.PageSize, Include: []string{"tags"}, Facets: []string{"name"}}
		var pages []client.Page[wireItem]
		for page, err := range items.Pages(ctx, walk) {
			must(t, err)
			pages = append(pages, page)
		}
		check(t, len(wire.List), len(pages))
		for i, page := range pages {
			checkJSON(t, string(wire.List[i].Response.Body), encode(t, page), "page", i)
		}
		first := pages[0]
		check(t, 2, len(first.Relations["tags"]["d"]))
		checkDeep(t, []string{"b"}, first.Truncated["tags"], "the first owner's tags are cut at the server's cap")

		back := walk
		back.Cursor = pages[1].PageInfo.StartCursor
		page, err := items.List(ctx, back)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["list_backward"].Response.Body), encode(t, page), "the page before the second")
	})

	t.Run("lists answer their pages", func(t *testing.T) {
		page, err := items.List(ctx, filtered)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["list_total"].Response.Body), encode(t, page))
		if page.PageInfo.TotalCount == nil || *page.PageInfo.TotalCount != 4 {
			t.Errorf("the total is %v, want 4", page.PageInfo.TotalCount)
		}

		estimated := filtered
		estimated.IncludeTotal = client.TotalEstimated
		counted, err := items.List(ctx, estimated)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["list_estimated"].Response.Body), encode(t, counted))
		if counted.PageInfo.TotalCountEstimated {
			t.Error("a population this small is counted, not estimated")
		}

		// wire_stock counts at most two of its three rows.
		stock := newClient[stockRow, stockRow, stockPatch](t, api, "wire_stock")
		bounded, err := stock.List(ctx, client.ListParams[stockRow]{PageSize: 1, IncludeTotal: client.TotalExact})
		must(t, err)
		checkJSON(t, string(wire.Exchanges["list_total_at_least"].Response.Body), encode(t, bounded))
		if bounded.PageInfo.TotalCount == nil || *bounded.PageInfo.TotalCount != 2 || !bounded.PageInfo.TotalCountAtLeast {
			t.Errorf("the total is %v, at least %t; want at least 2", bounded.PageInfo.TotalCount, bounded.PageInfo.TotalCountAtLeast)
		}

		empty, err := items.List(ctx, client.ListParams[wireItem]{Filter: client.NewField[wireItem, string]("id").Eq("zz"), IncludeTotal: client.TotalExact, Include: []string{"tags"}, Facets: []string{"name"}})
		must(t, err)
		if empty.Items == nil || len(empty.Items) != 0 {
			t.Errorf("a list that matches nothing answers items %#v, want []", empty.Items)
		}
	})

	t.Run("a list is one page over each transport", func(t *testing.T) {
		eachTransport(t, srv, served, filtered, "list_total", "list", func(t *testing.T, items wireItems, recorded string) {
			page, err := items.List(ctx, filtered)
			must(t, err)
			checkJSON(t, recorded, encode(t, page))
		})
	})

	t.Run("a list under a field mask", func(t *testing.T) {
		masked := filtered
		masked.Fields = []string{"name"}
		eachTransport(t, srv, served, masked, "list_masked", "list_masked", func(t *testing.T, items wireItems, recorded string) {
			page, err := items.ListInto[wireItemName](ctx, masked)
			must(t, err)
			checkJSON(t, recorded, encode(t, page))
		})
	})

	// The walk's second page, with its includes and facets, from the cursor
	// its first page gave by GET; its own cursor is the one GET gives.
	t.Run("a cursor continues over each transport", func(t *testing.T) {
		var first client.Page[wireItem]
		must(t, json.Unmarshal(wire.List[0].Response.Body, &first))
		next := client.ListParams[wireItem]{Sort: client.Sort[wireItem]{name.Asc()}, PageSize: wire.PageSize, Include: []string{"tags"}, Facets: []string{"name"}, Cursor: first.PageInfo.EndCursor}
		eachTransport(t, srv, served, next, "list[1]", "list_next", func(t *testing.T, items wireItems, recorded string) {
			page, err := items.List(ctx, next)
			must(t, err)
			checkJSON(t, recorded, encode(t, page))
		})
	})

	t.Run("a list's expansions", func(t *testing.T) {
		expanded := client.ListParams[wireItem]{Sort: client.Sort[wireItem]{name.Asc()}, PageSize: wire.PageSize, Expand: []string{"parts"}, ExpandFields: map[string][]string{"parts": {"state"}}}
		type partState struct {
			State string `json:"state"`
		}
		eachTransport(t, srv, served, expanded, "list_expanded", "list_expanded", func(t *testing.T, items wireItems, recorded string) {
			page, err := items.List(ctx, expanded)
			must(t, err)
			checkJSON(t, recorded, encode(t, page))

			checkDeep(t, []string{"p1", "p2"}, page.Relations["parts"]["b"])
			checkDeep(t, []string{"b"}, page.Truncated["parts"], "the first owner's parts are cut at the relation's cap")
			parts, err := client.ExpandedRows[partState](page, "parts")
			must(t, err)
			checkDeep(t, map[string]partState{"p1": {"ok"}, "p2": {"worn"}, "p4": {"worn"}}, parts)
		})
	})

	t.Run("facets are a list for no rows", func(t *testing.T) {
		params := FacetParams[wireItem]{Filter: name.Ne("echo"), Facets: []string{"name"}}
		asList := client.ListParams[wireItem]{Filter: params.Filter, Facets: params.Facets, NoRows: true}
		eachTransport(t, srv, served, asList, "facets", "facets", func(t *testing.T, items wireItems, recorded string) {
			counts, err := items.Facets(ctx, params)
			must(t, err)
			checkDeep(t, client.FacetBucket{Key: "alpha", Count: 1}, counts.Facets["name"][0])
			var want client.FacetsAnswer
			must(t, json.Unmarshal([]byte(recorded), &want))
			checkDeep(t, want, counts)
		})
	})

	t.Run("patches", func(t *testing.T) {
		one, err := items.Patch(ctx, Key{"b"}, wireItemPatch{Labels: client.Set(map[string]string{"env": "prod"})})
		must(t, err)
		checkJSON(t, string(wire.Exchanges["patch"].Response.Body), encode(t, one))

		stock := newClient[stockRow, stockRow, stockPatch](t, api, "wire_stock")
		composite, err := stock.Patch(ctx, Key{"w1", "a/b"}, stockPatch{Qty: client.Set(3)})
		must(t, err)
		checkDeep(t, []stockRow{{WarehouseID: "w1", SKU: "a/b", Qty: 3}}, composite.Updated)

		many, err := items.PatchMany(ctx, []any{"d", "zz"}, wireItemPatch{Labels: client.Set(map[string]string{"env": "test"})})
		must(t, err)
		check(t, 1, len(many.Updated))
		checkDeep(t, []client.Failure{{ID: "zz", Code: string(client.CodeNotFound), Error: "the scope reaches no row with key zz"}}, many.Failed)
	})

	t.Run("schemas", func(t *testing.T) {
		doc, err := items.Schema(ctx)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["schema"].Response.Body), encode(t, doc))
		checkDeep(t, []string{"id"}, doc.Key)

		list, err := api.Schemas(ctx)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["schemas"].Response.Body), encode(t, list))

		_, err = newClient[wireItem, wireItemCreate, wireItemPatch](t, api, "gadgets").Schema(ctx)
		checkErrorIs(t, err, client.CodeSchemaNotFound)
		check(t, http.StatusNotFound, errorAs[*client.Error](t, err).Status)
	})

	t.Run("a request's view", func(t *testing.T) {
		// A copy: srv.Client is the one client every other subtest sends with.
		httpClient := &http.Client{Timeout: 10 * time.Second, Transport: viewTransport{view: "env", next: srv.Client().Transport}}
		viewAPI, err := NewAPI(Config{BaseURL: srv.URL}, httpClient)
		must(t, err)
		viewed := newClient[wireItem, wireItemCreate, wireItemPatch](t, viewAPI, "wire_items")

		// No member newer than the quarry/client release the module requires:
		// the release check compiles this file against that release.
		doc, err := viewed.Schema(ctx)
		must(t, err)
		checkJSON(t, string(wire.Exchanges["schema_view"].Response.Body), encode(t, doc))

		env := client.NewSortableText[wireItem]("labels.env")
		page, err := viewed.List(ctx, client.ListParams[wireItem]{Filter: env.In("prod", "test"), Sort: client.Sort[wireItem]{env.Desc()}, Facets: []string{"labels.env"}})
		must(t, err)
		checkJSON(t, string(wire.Exchanges["list_view"].Response.Body), encode(t, page))
	})

	t.Run("a refused list is its coded error", func(t *testing.T) {
		_, err := items.List(ctx, client.ListParams[wireItem]{Filter: client.NewField[wireItem, int]("nope").Eq(1)})
		checkErrorIs(t, err, client.CodeUnknownField)
		refused := errorAs[*client.Error](t, err)
		check(t, http.StatusUnprocessableEntity, refused.Status)
		checkDeep(t, map[string]any{"field": "nope"}, refused.Details)
		checkErrorHas(t, err, "GET "+srv.URL+"/wire_items:")
		unexpected := strings.Contains(err.Error(), "nope%22") || strings.Contains(err.Error(), "filter=")
		if unexpected {
			t.Errorf("error %q holds the request's query", err)
		}
	})

	// Do sends the routes quarry does not define; these are quarry's, so its
	// requests are held to the same records.
	t.Run("Do sends what the methods send", func(t *testing.T) {
		stock := newClient[stockRow, stockRow, stockPatch](t, api, "wire_stock")
		var patched client.PatchAnswer[stockRow]
		must(t, stock.Do(ctx, http.MethodPatch, Key{"w1", "a/b"}, Call{Body: map[string]int{"qty": 3}}, &patched))
		checkJSON(t, string(wire.Exchanges["patch_composite_key"].Response.Body), encode(t, patched))

		q, err := filtered.Values()
		must(t, err)
		var page client.Page[json.RawMessage]
		must(t, items.Do(ctx, http.MethodGet, nil, Call{Query: q}, &page))
		checkJSON(t, string(wire.Exchanges["list_total"].Response.Body), encode(t, page))

		err = items.Do(ctx, http.MethodGet, nil, Call{Query: wire.Exchanges["error"].Request.Query}, &page)
		checkErrorIs(t, err, client.CodeUnknownField)

		var doc client.Schema
		err = api.Do(ctx, http.MethodGet, Call{Path: "schemas/gadgets"}, &doc)
		checkErrorIs(t, err, client.CodeSchemaNotFound)
	})

	t.Run("the methods send the reads and writes of a row", func(t *testing.T) {
		rowExchanges(t, api, wire)
	})

	// The client keeps no row or schema document between calls, so it
	// sends no conditional GET.
	unsent := map[string]bool{"schema_not_modified": true, "get_not_modified": true}
	for _, name := range slices.Sorted(maps.Keys(served.calls)) {
		count := served.count(name)
		if count == 0 && !unsent[name] {
			t.Errorf("no call sent the recorded exchange %s", name)
		}
	}
}

// wireItems is a client of the recorded resource.
type wireItems = *Client[wireItem, wireItemCreate, wireItemPatch]

// eachTransport runs send, the list params describes, through a client that
// sends it by GET, one that sends its body by POST and one by QUERY, the
// list's URL at the client's bound or one past it. Each must send the
// exchange recorded for its transport, get or body's _post or _query, and is
// given get's recorded answer: the three answer one page.
func eachTransport(t *testing.T, srv *httptest.Server, served *replay, params client.ListParams[wireItem], get, body string, send func(t *testing.T, items wireItems, recorded string)) {
	t.Helper()
	q, err := params.Values()
	must(t, err)
	length := len(srv.URL + "/wire_items?" + q.Encode())
	for _, tt := range []struct {
		cfg      Config
		exchange string
	}{
		{Config{MaxURLLength: length, ListBodyMethod: httpx.MethodQuery}, get},
		{Config{MaxURLLength: length - 1}, body + "_post"},
		{Config{MaxURLLength: length - 1, ListBodyMethod: httpx.MethodQuery}, body + "_query"},
	} {
		t.Run(tt.exchange, func(t *testing.T) {
			items := newClient[wireItem, wireItemCreate, wireItemPatch](t, newAPI(t, srv, tt.cfg), "wire_items")
			before := served.count(tt.exchange)
			send(t, items, string(served.calls[get].Response.Body))
			check(t, before+1, served.count(tt.exchange), "requests that sent", tt.exchange)
		})
	}
}

func (r *replay) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := r.sent[name]
	return count
}

// wireItemCreate is a create body of wire_items: the members a client
// writes, without the unit a create leaves null.
type wireItemCreate struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

// wireNote is a row of wire_notes, whose create may name its key or leave
// it to the server; wireNoteCreate is its create body, whose key member is
// optional, and wireNotePatch its merge patch.
type wireNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type wireNoteCreate struct {
	ID   client.Nullable[string] `json:"id,omitzero"`
	Text string                  `json:"text"`
}

type wireNotePatch struct {
	Text client.Nullable[string] `json:"text,omitzero"`
}

// wireItemName is wire_items' row under the mask fields=name.
type wireItemName struct {
	Name string `json:"name"`
}

// rowExchanges sends the recorded reads and writes of one row through the
// typed methods, each answer decoding into its wire type with the header
// fields the method reads: a get, under a mask, with its relations, of a
// row deleted; creates of one row, of two, of a key held already, of
// three merged on the key (OnConflict), and of one row left and one
// created on it; a replace guarded by the
// create's ETag, and by that tag once stale; deletes of a row and of the
// rows id[] names; a row of two key columns deleted and restored; and the
// schema document of a resource whose create may name its key, with a
// create of a row naming it and of one leaving it to the server. A
// patch under return=minimal, and a preference refused under
// handling=strict, go through Do, since the methods send no Prefer.
func rowExchanges(t *testing.T, api *API, wire sdkWire) {
	t.Helper()
	ctx := t.Context()
	items := newClient[wireItem, wireItemCreate, wireItemPatch](t, api, "wire_items")
	answers := func(name string, got any) {
		t.Helper()
		checkJSON(t, string(wire.Exchanges[name].Response.Body), encode(t, got), name)
	}
	recordedHeader := func(name, field string) string {
		value := wire.Exchanges[name].Response.Header[field]
		return value
	}

	row, err := items.Get(ctx, Key{"b"}, client.GetParams{})
	must(t, err)
	answers("get", row)
	check(t, recordedHeader("get", "ETag"), row.ETag)
	named := newClient[wireItemName, wireItemCreate, wireItemPatch](t, api, "wire_items")
	masked, err := named.Get(ctx, Key{"b"}, client.GetParams{Fields: []string{"name"}})
	must(t, err)
	answers("get_masked", masked)
	check(t, row.ETag, masked.ETag, "a masked read carries the row's tag")
	related := client.GetParams{Include: []string{"tags"}, Expand: []string{"parts"}, ExpandFields: map[string][]string{"parts": {"state"}}}
	withParts, err := items.Get(ctx, Key{"b"}, related)
	must(t, err)
	answers("get_expanded", withParts)
	check(t, row.ETag, withParts.ETag, "a read with its relations carries the row's tag")
	type partState struct {
		State string `json:"state"`
	}
	parts, err := client.ExpandedRowsOf[partState](withParts.Expanded, "parts")
	must(t, err)
	checkDeep(t, map[string]partState{"p1": {"ok"}, "p2": {"worn"}}, parts)
	checkDeep(t, []string{"p1", "p2"}, withParts.Relations["parts"])
	checkDeep(t, []string{"parts", "tags"}, withParts.Truncated)
	_, err = items.Get(ctx, Key{"f"}, client.GetParams{})
	checkErrorIs(t, err, client.CodeNotFound)
	check(t, http.StatusNotFound, errorAs[*client.Error](t, err).Status)

	made, err := items.Create(ctx, wireItemCreate{ID: "f", Name: "alpha", Labels: map[string]string{}})
	must(t, err)
	answers("create", made)
	check(t, recordedHeader("create", "ETag"), made.ETag)
	check(t, "/wire_items/f", made.Location)
	twoRows := []wireItemCreate{{ID: "g", Name: "bravo", Labels: map[string]string{}}, {ID: "h", Name: "charlie", Labels: map[string]string{}}}
	createdMany, err := items.CreateMany(ctx, twoRows)
	must(t, err)
	answers("create_many", createdMany)
	check(t, 2, len(createdMany.Created))
	check(t, "", createdMany.ETag, "a batch's answer names no one row's state")
	_, err = items.Create(ctx, wireItemCreate{ID: "f", Name: "delta", Labels: map[string]string{}})
	checkErrorIs(t, err, client.CodeConflict)
	check(t, http.StatusConflict, errorAs[*client.Error](t, err).Status)
	threeRows := []wireItemCreate{
		{ID: "g", Name: "bravo", Labels: map[string]string{}}, {ID: "i", Name: "echo", Labels: map[string]string{}}, {ID: "h", Name: "delta", Labels: map[string]string{}},
	}
	upserted, err := items.CreateMany(ctx, threeRows, OnConflict(KeyConflict, Merge))
	must(t, err)
	answers("create_upsert", upserted)
	checkDeep(t, &client.CreateIndexes{Created: []int{1}, Updated: []int{2}, Existing: []int{0}}, upserted.Indexes)
	check(t, "", upserted.Location, "a batch names no one row")
	left, err := items.Create(ctx, wireItemCreate{ID: "h", Name: "echo", Labels: map[string]string{}}, OnConflict(KeyConflict, Skip))
	must(t, err)
	answers("create_upsert_existing", left)
	check(t, recordedHeader("create_upsert_existing", "ETag"), left.ETag, "one row's tag, whatever its outcome")
	check(t, "", left.Location, "a row left as it stood was not created")
	madeAnew, err := items.Create(ctx, wireItemCreate{ID: "j", Name: "alpha", Labels: map[string]string{}}, OnConflict(KeyConflict, Merge))
	must(t, err)
	answers("create_upsert_created", madeAnew)
	check(t, "/wire_items/j", madeAnew.Location)

	kg := "kg"
	put := wireItem{ID: "f", Name: "bravo", Labels: map[string]string{"env": "dev"}, Unit: &kg}
	replaced, err := items.Replace(ctx, Key{"f"}, put, IfMatch(made.ETag))
	must(t, err)
	answers("replace", replaced)
	check(t, recordedHeader("replace", "ETag"), replaced.ETag)
	stale := wireItem{ID: "f", Name: "charlie", Labels: map[string]string{}}
	_, err = items.Replace(ctx, Key{"f"}, stale, IfMatch(made.ETag))
	checkErrorIs(t, err, client.CodePreconditionFailed)
	check(t, http.StatusPreconditionFailed, errorAs[*client.Error](t, err).Status)

	minimal := http.Header{"Prefer": {"return=minimal"}}
	must(t, items.Do(ctx, http.MethodPatch, Key{"f"}, Call{Header: minimal, Body: map[string]string{"name": "delta"}}, nil), "a 204 nobody reads")
	strict := http.Header{"Prefer": {"handling=strict, respond-async"}}
	err = items.Do(ctx, http.MethodPatch, Key{"f"}, Call{Header: strict, Body: map[string]string{"name": "echo"}}, nil)
	checkErrorIs(t, err, client.CodePreferenceRefused)
	check(t, http.StatusBadRequest, errorAs[*client.Error](t, err).Status)

	deleted, err := items.Delete(ctx, Key{"f"})
	must(t, err)
	answers("delete", deleted)
	deletedMany, err := items.DeleteMany(ctx, []any{"g", "zz"})
	must(t, err)
	answers("delete_many", deletedMany)
	checkDeep(t, []client.Failure{{ID: "zz", Code: string(client.CodeNotFound), Error: "the scope reaches no row with key zz"}}, deletedMany.Failed)

	stock := newClient[stockRow, stockRow, stockPatch](t, api, "wire_stock")
	gone, err := stock.Delete(ctx, Key{"w2", "a/b"})
	must(t, err)
	answers("delete_composite_key", gone)
	restored, err := stock.Restore(ctx, Key{"w2", "a/b"})
	must(t, err)
	answers("restore_composite_key", restored)
	checkDeep(t, []stockRow{{WarehouseID: "w2", SKU: "a/b", Qty: 0}}, restored.Updated)

	notes := newClient[wireNote, wireNoteCreate, wireNotePatch](t, api, "wire_notes")
	doc, err := notes.Schema(ctx)
	must(t, err)
	answers("schema_optional_key", doc)
	check(t, "client_or_generated", doc.KeySource)
	keyed, err := notes.CreateMany(ctx, []wireNoteCreate{{ID: client.Set("named"), Text: "named by the client"}, {Text: "keyed by the server"}})
	must(t, err)
	answers("create_optional_key", keyed)
	checkDeep(t, []wireNote{{ID: "named", Text: "named by the client"}, {ID: "note-1", Text: "keyed by the server"}}, keyed.Created)
}
