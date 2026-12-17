//go:build unit

package client

// The client against quarry's recorded wire (quarry's testdata/sdk_wire.json):
// the requests quarry's handlers answered and their answers, recorded from
// the handlers themselves. Every answer decodes into its type here and
// encodes back to the recorded JSON, so a member the server adds, drops or
// spells differently fails these tests; every request the client builds is
// the recorded one.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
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
	// Params are the server's list parameter names, by the name of their
	// constant in quarry's filter package.
	Params map[string]string `json:"params"`
	// Totals are the server's include_total values, and PageInfo the
	// members its page_info encodes.
	Totals    []Total             `json:"totals"`
	PageInfo  []string            `json:"page_info"`
	PageSize  int                 `json:"page_size"`
	Sort      string              `json:"sort"`
	List      []wireCall          `json:"list"`
	Exchanges map[string]wireCall `json:"exchanges"`
}

func readWire(t *testing.T) sdkWire {
	t.Helper()
	var wire sdkWire
	decodeCorpus(t, sdkWirePath, &wire)
	if len(wire.List) == 0 || len(wire.Exchanges) == 0 {
		t.Fatalf("%s records no exchanges", sdkWirePath)
	}
	return wire
}

// The kinds of answer the server gives, each read by one type.
const (
	kindPage = "page"
	// kindFacets is a list for no rows (page_size=0): a page of no items
	// beside its facets.
	kindFacets     = "facets"
	kindRow        = "row"
	kindCreate     = "create"
	kindPatch      = "patch"
	kindDelete     = "delete"
	kindError      = "error"
	kindSchema     = "schema"
	kindSchemaList = "schema list"
	// kindNotModified is a conditional GET whose tag the request names: no
	// body.
	kindNotModified = "not modified"
	// kindNoContent is a write under Prefer: return=minimal: no body.
	kindNoContent = "no content"
)

// answerKind is the kind of c's answer, from the route the request took
// (quarry/exchange's route table).
func answerKind(t *testing.T, name string, c wireCall) string {
	t.Helper()
	req := c.Request
	segments := strings.Split(strings.TrimPrefix(req.Path, "/"), "/")
	collection := len(segments) == 1
	switch {
	case c.Response.Status >= http.StatusBadRequest:
		return kindError
	case c.Response.Status == http.StatusNotModified:
		return kindNotModified
	case c.Response.Status == http.StatusNoContent:
		return kindNoContent
	case req.Path == "/schemas":
		return kindSchemaList
	case segments[0] == "schemas":
		return kindSchema
	case req.Query.Get(paramPageSize) == "0", strings.Contains(string(req.Body), `"page_size":0`):
		return kindFacets
	case req.Method == http.MethodGet && collection, req.Method == "QUERY", req.Method == http.MethodPost && segments[len(segments)-1] == "query":
		return kindPage
	case req.Method == http.MethodGet:
		return kindRow
	case req.Method == http.MethodPost && collection:
		return kindCreate
	case req.Method == http.MethodPatch, req.Method == http.MethodPut, req.Method == http.MethodPost && segments[len(segments)-1] == "restore":
		return kindPatch
	case req.Method == http.MethodDelete:
		return kindDelete
	}
	t.Fatalf("exchange %s: %s %s is no route this client reads the answer of", name, req.Method, req.Path)
	return ""
}

// calls are every recorded exchange, by name; the list walk's pages are
// list[0], list[1], ….
func (w sdkWire) calls() map[string]wireCall {
	all := maps.Clone(w.Exchanges)
	for i, c := range w.List {
		all[fmt.Sprintf("list[%d]", i)] = c
	}
	return all
}

// roundTrip decodes body into a new T, refusing members T does not hold,
// and fails unless T encodes back to the same JSON.
func roundTrip[T any](t *testing.T, name string, body json.RawMessage) T {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var v T
	err := dec.Decode(&v)
	if err != nil {
		t.Fatalf("%s: decoding %T: %v", name, v, err)
	}
	checkJSON(t, string(body), encode(t, v), name, "encoded back")
	return v
}

// Each decode type reads every recorded answer of its kind and encodes it
// back to the recorded JSON.
func TestWire_AnswersRoundTrip(t *testing.T) {
	wire := readWire(t)
	read := map[string]int{}
	for name, c := range wire.calls() {
		kind := answerKind(t, name, c)
		read[kind]++
		t.Run(name, func(t *testing.T) {
			body := c.Response.Body
			if kind == kindNotModified || kind == kindNoContent {
				if len(body) != 0 {
					t.Errorf("%s: a %d has no body, the recording holds %s", name, c.Response.Status, body)
				}
				return
			}
			check(t, "application/json", c.Response.ContentType)
			switch kind {
			case kindPage:
				roundTrip[Page[json.RawMessage]](t, name, body)
			case kindFacets:
				page := roundTrip[Page[json.RawMessage]](t, name, body)
				check(t, 0, len(page.Items), "a list for no rows")
				var counts FacetsAnswer
				must(t, json.Unmarshal(body, &counts))
				checkDeep(t, page.Facets, counts.Facets, "FacetsAnswer reads the page's facets")
			case kindRow:
				roundTrip[Row[json.RawMessage]](t, name, body)
			case kindCreate:
				roundTrip[CreateAnswer[json.RawMessage]](t, name, body)
			case kindPatch:
				roundTrip[PatchAnswer[json.RawMessage]](t, name, body)
			case kindDelete:
				roundTrip[DeleteAnswer[json.RawMessage]](t, name, body)
			case kindSchema:
				doc := roundTrip[Schema](t, name, body)
				check(t, `"`+doc.Revision+`"`, c.Response.Header["ETag"], "the document's revision is its ETag")
			case kindSchemaList:
				roundTrip[SchemaList](t, name, body)
			case kindError:
				refused := DecodeError(c.Response.Status, body)
				check(t, c.Response.Status, refused.Status)
				if refused.Code == "" {
					t.Fatalf("%s: %s holds no parse error body", name, body)
				}
				checkJSON(t, string(body), encode(t, refused), "encoded back")
			}
		})
	}
	for _, kind := range []string{kindPage, kindFacets, kindRow, kindCreate, kindPatch, kindDelete, kindError, kindSchema, kindSchemaList, kindNotModified, kindNoContent} {
		if read[kind] == 0 {
			t.Errorf("%s records no %s answer", sdkWirePath, kind)
		}
	}
}

// The client's list parameter names are the server's.
func TestWire_ParamsAreTheServersNames(t *testing.T) {
	checkDeep(t, map[string]string{
		"ParamFilter": paramFilter, "ParamSort": paramSort, "ParamCursor": paramCursor,
		"ParamPageSize": paramPageSize, "ParamIncludeTotal": paramIncludeTotal,
		"ParamIncludeDeleted": paramIncludeDeleted, "ParamSearch": paramSearch,
		"ParamFacets": paramFacets, "ParamFields": paramFields, "ParamInclude": paramInclude,
		"ParamExpand": paramExpand,
	}, readWire(t).Params)
}

// The client's totals are the server's include_total values.
func TestWire_TotalsAreTheServersValues(t *testing.T) {
	checkDeep(t, []Total{TotalExact, TotalEstimated}, readWire(t).Totals)
}

// The client's PageInfo decodes every member the server's page_info
// encodes, the estimate flag among them.
func TestWire_PageInfoIsTheServers(t *testing.T) {
	var members []string
	typ := reflect.TypeFor[PageInfo]()
	for i := range typ.NumField() {
		tag := typ.Field(i).Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		members = append(members, name)
	}
	checkDeep(t, readWire(t).PageInfo, members)
}

// wireItem is a row of the recorded resource, wire_items.
type wireItem struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
	Unit   *string           `json:"unit/si~v"`
}

// A keyset walk: each page's end cursor, sent back, is the next recorded
// request, and the walk ends where the recording does.
func TestWire_WalkFollowsTheDecodedCursors(t *testing.T) {
	wire := readWire(t)
	name := NewSortableText[item](wire.Sort)
	walk := ListParams[item]{Sort: Sort[item]{name.Asc()}, PageSize: wire.PageSize, Include: []string{"tags"}, Facets: []string{"name"}}
	var pages []Page[wireItem]
	for i, c := range wire.List {
		q, err := walk.Values()
		must(t, err)
		checkDeep(t, c.Request.Query, q, "request", i)
		var page Page[wireItem]
		must(t, json.Unmarshal(c.Response.Body, &page))
		pages = append(pages, page)
		if !page.PageInfo.HasNextPage {
			check(t, len(wire.List)-1, i, "the last page has no next page")
			break
		}
		if page.PageInfo.EndCursor == "" {
			t.Fatalf("page %d has a next page and no end cursor", i)
		}
		walk.Cursor = page.PageInfo.EndCursor
	}

	// The second page's start cursor fetches the page before it.
	back := walk
	back.Cursor = pages[1].PageInfo.StartCursor
	q, err := back.Values()
	must(t, err)
	checkDeep(t, wire.Exchanges["list_backward"].Request.Query, q)

	first := pages[0]
	check(t, "alpha", first.Items[0].Name)
	check(t, 2, len(first.Relations["tags"]["d"]))
	checkDeep(t, []string{"b"}, first.Truncated["tags"], "the first owner's tags are cut at the server's cap")
	check(t, 5, len(first.Facets["name"]))
}

// Every other request the client builds is the recorded one. The routes
// are the server application's: the client builds the parameters, an
// item's path below its collection and the patch body.
func TestWire_RequestsAreTheRecordedOnes(t *testing.T) {
	wire := readWire(t)
	call := func(name string) wireCall {
		c, ok := wire.Exchanges[name]
		if !ok {
			t.Fatalf("%s records no exchange %s", sdkWirePath, name)
		}
		return c
	}
	name := NewSortableText[item]("name")
	env := NewSortableText[item]("labels.env")
	filtered := ListParams[item]{Filter: name.Ne("echo"), Sort: Sort[item]{name.Desc()}, PageSize: wire.PageSize, IncludeTotal: TotalExact}
	estimated := filtered
	estimated.IncludeTotal = TotalEstimated
	masked := filtered
	masked.Fields = []string{"name"}
	expanded := ListParams[item]{Sort: Sort[item]{name.Asc()}, PageSize: wire.PageSize, Expand: []string{"parts"}, ExpandFields: map[string][]string{"parts": {"state"}}}
	queries := map[string]ListParams[item]{
		"list_total":     filtered,
		"list_estimated": estimated,
		"list_masked":    masked,
		"list_expanded":  expanded,
		"list_empty":     {Filter: NewField[item, string]("id").Eq("zz"), IncludeTotal: TotalExact, Include: []string{"tags"}, Facets: []string{"name"}},
		"facets":         {Filter: name.Ne("echo"), Facets: []string{"name"}, NoRows: true},
		"error":          {Filter: NewField[item, int]("nope").Eq(1)},
		// A view's path is a field of the view's catalog like any other.
		"list_view": {Filter: env.In("prod", "test"), Sort: Sort[item]{env.Desc()}, Facets: []string{"labels.env"}},
		// wire_stock's list names no field, so item's parameters are its.
		"list_total_at_least": {PageSize: 1, IncludeTotal: TotalExact},
	}
	for exchange, params := range queries {
		q, err := params.Values()
		must(t, err)
		checkDeep(t, call(exchange).Request.Query, q, exchange)
	}

	gets := map[string]GetParams{
		"get":          {},
		"get_masked":   {Fields: []string{"name"}},
		"get_expanded": {Include: []string{"tags"}, Expand: []string{"parts"}, ExpandFields: map[string][]string{"parts": {"state"}}},
	}
	for exchange, params := range gets {
		check(t, call(exchange).Request.Query.Encode(), params.Values().Encode(), exchange)
	}

	facets := ListParams[item]{Filter: name.Ne("echo"), Facets: []string{"name"}, NoRows: true}
	var first Page[wireItem]
	must(t, json.Unmarshal(wire.List[0].Response.Body, &first))
	next := ListParams[item]{Sort: Sort[item]{name.Asc()}, PageSize: wire.PageSize, Include: []string{"tags"}, Facets: []string{"name"}, Cursor: first.PageInfo.EndCursor}
	for exchange, params := range map[string]ListParams[item]{"list": filtered, "list_masked": masked, "list_next": next, "list_expanded": expanded, "facets": facets} {
		body, err := params.Body()
		must(t, err)
		post, query := call(exchange+"_post").Request, call(exchange+"_query").Request
		check(t, http.MethodPost, post.Method, exchange)
		check(t, "/wire_items/query", post.Path, exchange)
		checkJSON(t, string(post.Body), string(body), exchange)
		check(t, "QUERY", query.Method, exchange)
		check(t, "/wire_items", query.Path, exchange)
		checkJSON(t, string(query.Body), string(body), exchange)
	}

	// A row's routes are its item path, an action's below it.
	items := map[string]struct {
		key    []any
		action string
	}{
		"get": {[]any{"b"}, ""}, "get_expanded": {[]any{"b"}, ""}, "replace": {[]any{"f"}, ""}, "delete": {[]any{"f"}, ""},
		"delete_composite_key":  {[]any{"w2", "a/b"}, ""},
		"restore_composite_key": {[]any{"w2", "a/b"}, "/restore"},
	}
	for exchange, it := range items {
		req := call(exchange).Request
		item, err := ItemPath(it.key...)
		must(t, err)
		collection, _, _ := strings.Cut(strings.TrimPrefix(req.Path, "/"), "/")
		check(t, req.Path, "/"+collection+"/"+item+it.action, exchange)
	}

	type itemPatch struct {
		Labels Nullable[map[string]string] `json:"labels,omitzero"`
	}
	type stockPatch struct {
		Qty Nullable[int] `json:"qty,omitzero"`
	}
	patches := map[string]struct {
		key  []any
		body any
	}{
		"patch":               {[]any{"b"}, itemPatch{Labels: Set(map[string]string{"env": "prod"})}},
		"patch_composite_key": {[]any{"w1", "a/b"}, stockPatch{Qty: Set(3)}},
		// The batch names its rows in id[], the application's parameter.
		"patch_many": {nil, itemPatch{Labels: Set(map[string]string{"env": "test"})}},
	}
	for exchange, p := range patches {
		req := call(exchange).Request
		checkJSON(t, string(req.Body), encode(t, p.body), exchange)
		if p.key == nil {
			continue
		}
		item, err := ItemPath(p.key...)
		must(t, err)
		collection, _, _ := strings.Cut(strings.TrimPrefix(req.Path, "/"), "/")
		check(t, req.Path, "/"+collection+"/"+item, exchange)
	}
}

// The answers decode into the types an SDK declares for them.
func TestWire_AnswersDecodeIntoTheirTypes(t *testing.T) {
	wire := readWire(t)

	var masked Page[struct {
		Name string `json:"name"`
	}]
	must(t, json.Unmarshal(wire.Exchanges["list_masked"].Response.Body, &masked))
	check(t, "delta", masked.Items[0].Name)
	if masked.PageInfo.TotalCount == nil || *masked.PageInfo.TotalCount != 4 {
		t.Errorf("list_masked's total is %v, want 4", masked.PageInfo.TotalCount)
	}

	// wire_stock counts at most two of its three rows.
	var bounded Page[json.RawMessage]
	must(t, json.Unmarshal(wire.Exchanges["list_total_at_least"].Response.Body, &bounded))
	if bounded.PageInfo.TotalCount == nil || *bounded.PageInfo.TotalCount != 2 || !bounded.PageInfo.TotalCountAtLeast {
		t.Errorf("list_total_at_least's total is %v, at least %t; want at least 2", bounded.PageInfo.TotalCount, bounded.PageInfo.TotalCountAtLeast)
	}

	var expanded Page[wireItem]
	must(t, json.Unmarshal(wire.Exchanges["list_expanded"].Response.Body, &expanded))
	type partState struct {
		State string `json:"state"`
	}
	parts, err := ExpandedRows[partState](expanded, "parts")
	must(t, err)
	checkDeep(t, map[string]partState{"p1": {"ok"}, "p2": {"worn"}, "p4": {"worn"}}, parts)
	checkDeep(t, []string{"p1", "p2"}, expanded.Relations["parts"]["b"], "an item's parts name its rows")
	checkDeep(t, []string{"b"}, expanded.Truncated["parts"], "the item with more parts than the server carries")
	none, err := ExpandedRows[partState](expanded, "tags")
	must(t, err)
	if none != nil {
		t.Errorf("a relation the page did not expand decodes as %v, want nil", none)
	}
	_, err = ExpandedRows[int](expanded, "parts")
	if err == nil {
		t.Error("a part decoded as an int")
	}

	var row Row[wireItem]
	must(t, json.Unmarshal(wire.Exchanges["get_expanded"].Response.Body, &row))
	check(t, "b", row.Item.ID)
	rowParts, err := ExpandedRowsOf[partState](row.Expanded, "parts")
	must(t, err)
	checkDeep(t, map[string]partState{"p1": {"ok"}, "p2": {"worn"}}, rowParts)
	checkDeep(t, []string{"p1", "p2"}, row.Relations["parts"])
	checkDeep(t, []string{"parts", "tags"}, row.Truncated, "b has more of each than the server carries")

	var empty Page[wireItem]
	must(t, json.Unmarshal(wire.Exchanges["list_empty"].Response.Body, &empty))
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Errorf("an empty page's items are %#v, want []", empty.Items)
	}
	checkJSON(t, string(wire.Exchanges["list_empty"].Response.Body), encode(t, Page[wireItem]{PageInfo: empty.PageInfo}), "a nil Items encodes as []")

	var facets FacetsAnswer
	must(t, json.Unmarshal(wire.Exchanges["facets"].Response.Body, &facets))
	checkDeep(t, FacetBucket{Key: "alpha", Count: 1}, facets.Facets["name"][0])
	checkJSON(t, `{"facets":{}}`, encode(t, FacetsAnswer{}), "a nil Facets encodes as {}")

	var many PatchAnswer[wireItem]
	must(t, json.Unmarshal(wire.Exchanges["patch_many"].Response.Body, &many))
	checkDeep(t, map[string]string{"env": "test"}, many.Updated[0].Labels)
	if len(many.Failed) != 1 || many.Failed[0].ID != "zz" || many.Failed[0].Code == "" {
		t.Errorf("patch_many's failures are %#v, want the key zz with its code", many.Failed)
	}
	checkJSON(t, `{"updated":[]}`, encode(t, PatchAnswer[wireItem]{}), "a nil Updated encodes as []")

	var schemas SchemaList
	must(t, json.Unmarshal(wire.Exchanges["schemas"].Response.Body, &schemas))
	var schema Schema
	must(t, json.Unmarshal(wire.Exchanges["schema"].Response.Body, &schema))
	resources := make([]string, 0, len(schemas.Schemas))
	for _, s := range schemas.Schemas {
		resources = append(resources, s.Resource)
	}
	if !slices.Contains(resources, schema.Resource) {
		t.Errorf("the schema list holds %v, not %s", resources, schema.Resource)
	}
	checkDeep(t, []string{"id"}, schema.Key)
	if !reflect.DeepEqual(schema.Filter.Fields["name"].EnumValues, []string{"alpha", "bravo", "charlie", "delta", "echo"}) {
		t.Errorf("wire_items' name enumerates %v", schema.Filter.Fields["name"].EnumValues)
	}
	check(t, schema.Revision, schemas.Schemas[slices.Index(resources, schema.Resource)].Revision, "a document has one revision in the list and alone")

	// A request's view is the same resource with its own revision, and the
	// revision a client holds is what its conditional GET names.
	var view Schema
	must(t, json.Unmarshal(wire.Exchanges["schema_view"].Response.Body, &view))
	check(t, schema.Resource, view.Resource)
	_, viewHas := view.Filter.Fields["labels.env"]
	_, baseHas := schema.Filter.Fields["labels.env"]
	if view.Revision == schema.Revision || !viewHas || baseHas {
		t.Errorf("the view's document (%s) is the resource's (%s) with labels.env", view.Revision, schema.Revision)
	}
	conditional := wire.Exchanges["schema_not_modified"]
	check(t, `"`+schema.Revision+`"`, conditional.Request.Header["If-None-Match"])
	check(t, `"`+schema.Revision+`"`, conditional.Response.Header["ETag"])
}

// wireNote is a row of wire_notes, whose create may name its key or leave
// it to the server.
type wireNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// A resource whose create may name its key or leave it to the server says
// so in key_source, its create body's key member optional, and a batch's
// answer holds the key each row was given: the one it named, or the
// server's.
func TestWire_AKeyACreateMayLeaveToTheServer(t *testing.T) {
	wire := readWire(t)
	var doc Schema
	must(t, json.Unmarshal(wire.Exchanges["schema_optional_key"].Response.Body, &doc))
	check(t, "client_or_generated", doc.KeySource)
	if doc.Create == nil {
		t.Fatalf("%s: wire_notes' document has no create section", sdkWirePath)
	}
	check(t, false, doc.Create.Fields["id"].Required, "a create may leave the key out")
	check(t, true, doc.Create.Fields["text"].Required)
	var created CreateAnswer[wireNote]
	must(t, json.Unmarshal(wire.Exchanges["create_optional_key"].Response.Body, &created))
	checkDeep(t, []wireNote{{ID: "named", Text: "named by the client"}, {ID: "note-1", Text: "keyed by the server"}}, created.Created)
}

// A refused request is an *Error for errors.As, and its code an errors.Is
// target, through the wrapping an SDK adds.
func TestWire_ErrorsMatchByCode(t *testing.T) {
	wire := readWire(t)
	for exchange, code := range map[string]Code{"error": CodeUnknownField, "schema_not_found": CodeSchemaNotFound} {
		c := wire.Exchanges[exchange]
		err := fmt.Errorf("listing wire_items: %w", DecodeError(c.Response.Status, c.Response.Body))
		refused, ok := errors.AsType[*Error](err)
		if !ok {
			t.Fatalf("%s: %v is no *Error", exchange, err)
		}
		check(t, code, refused.Code, exchange)
		check(t, c.Response.Status, refused.Status, exchange)
		checkErrorIs(t, err, code, exchange)
		if errors.Is(err, CodeInvalidJSON) {
			t.Errorf("%s: %v matches another code", exchange, err)
		}
	}
	refused := DecodeError(http.StatusUnprocessableEntity, wire.Exchanges["error"].Response.Body)
	checkDeep(t, map[string]any{"field": "nope"}, refused.Details)
}
