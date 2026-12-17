//go:build unit

package exchangetest_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmihailenco/msgpack/v5"

	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// gadget is an answer whose JSON form differs from its Go form: tagged
// member names, a number past 2^53 and a field encoding/json leaves out.
type gadget struct {
	ID     string `json:"id"`
	Serial int64  `json:"serial"`
	Secret string `json:"-"`
}

// gadgetRoutes serve gadgets without a store: a list, the same list by
// QUERY with an ETag of its encoded bytes, a row with its ETag, a patch that
// answers the JSON text and media type it read, and a delete with no body.
func gadgetRoutes() []exchange.Route {
	header := func(etag string) exchange.ResponseHeader {
		h := exchange.ResponseHeader{ETag: etag, Vary: []string{"Prefer"}}
		return h
	}
	list := func(context.Context, exchange.Request) (exchange.Response, error) {
		body := []gadget{{ID: "g1", Serial: 9007199254740993, Secret: "s"}}
		res := exchange.Response{Status: http.StatusOK, Header: header(""), Body: body}
		return res, nil
	}
	query := func(ctx context.Context, req exchange.Request) (exchange.Response, error) {
		res, err := list(ctx, req)
		if err != nil {
			return exchange.Response{}, err
		}
		data, err := json.Marshal(res.Body)
		if err != nil {
			return exchange.Response{}, err
		}
		if req.EncodeQuery != nil {
			encoded, err := req.EncodeQuery(res.Body)
			if err != nil {
				return exchange.Response{}, err
			}
			data = encoded.Data
			res.Body = encoded
		}
		res.Header = header(fmt.Sprintf(`"%x"`, sha256.Sum256(data)))
		return res, nil
	}
	get := func(_ context.Context, req exchange.Request) (exchange.Response, error) {
		body := gadget{ID: req.Params[0], Serial: 7, Secret: "s"}
		res := exchange.Response{Status: http.StatusOK, Header: header(`"t1"`), Body: body}
		return res, nil
	}
	patch := func(_ context.Context, req exchange.Request) (exchange.Response, error) {
		text, err := io.ReadAll(req.Body)
		if err != nil {
			return exchange.Response{}, err
		}
		body := map[string]any{"id": req.Params[0], "media": req.Media, "patch": json.RawMessage(text)}
		res := exchange.Response{Status: http.StatusOK, Header: header(""), Body: body}
		return res, nil
	}
	remove := func(context.Context, exchange.Request) (exchange.Response, error) {
		res := exchange.Response{Status: http.StatusNoContent, Header: header("")}
		return res, nil
	}
	routes := []exchange.Route{
		{Method: "GET", Path: "", Serve: list},
		{Method: "QUERY", Path: "", BodyLimit: 1024, Serve: query},
		{Method: "GET", Path: "{id}", Params: []string{"id"}, Serve: get},
		{Method: "PATCH", Path: "{id}", Params: []string{"id"}, BodyLimit: 1024, Serve: patch},
		{Method: "DELETE", Path: "{id}", Params: []string{"id"}, Serve: remove},
	}
	return routes
}

// recorded are gadget exchanges, recorded through the bare routes.
func recorded(t *testing.T) []exchangetest.Exchange {
	t.Helper()
	router, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "/gadgets", Routes: gadgetRoutes()})
	require.NoError(t, err)
	var exchanges []exchangetest.Exchange
	for name, req := range map[string]exchangetest.Request{
		"list":   {Method: "GET", Path: "/gadgets"},
		"query":  {Method: "QUERY", Path: "/gadgets", ContentType: "application/json", Body: json.RawMessage(`{}`)},
		"get":    {Method: "GET", Path: "/gadgets/a%2Fb"},
		"patch":  {Method: "PATCH", Path: "/gadgets/g1", ContentType: "application/merge-patch+json", Body: json.RawMessage(`{"serial":9007199254740993}`)},
		"delete": {Method: "DELETE", Path: "/gadgets/g1"},
	} {
		res, recorded := exchangetest.Record(t.Context(), router, req)
		require.NoError(t, recorded, name)
		exchanges = append(exchanges, exchangetest.Exchange{Name: name, Request: req, Response: res})
	}
	return exchanges
}

// overQuarryHTTP serves gadgetRoutes through quarryhttp with opts.
func overQuarryHTTP(t *testing.T, opts ...quarryhttp.Option) exchangetest.Binding {
	t.Helper()
	b, err := quarryhttp.New(opts...)
	require.NoError(t, err)
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/gadgets", gadgetRoutes()))
	binding := exchangetest.Handler(mux)
	return binding
}

// A record holds the answer's JSON form, its contract header fields and
// the path parameter unescaped on its own; the routes, and quarryhttp in
// JSON and in HexJSON, answer each recorded exchange alike.
func TestCheck_HoldsEveryBindingToTheRecords(t *testing.T) {
	exchanges := recorded(t)
	byName := map[string]exchangetest.Exchange{}
	for _, ex := range exchanges {
		byName[ex.Name] = ex
	}
	assert.JSONEq(t, `[{"id":"g1","serial":9007199254740993}]`, string(byName["list"].Response.Body))
	assert.Contains(t, string(byName["list"].Response.Body), "9007199254740993")
	assert.JSONEq(t, `{"id":"a/b","serial":7}`, string(byName["get"].Response.Body))
	assert.Equal(t, map[string]string{"ETag": `"t1"`, "Vary": "Prefer"}, byName["get"].Response.Header)
	assert.JSONEq(t, `{"id":"g1","media":"application/merge-patch+json","patch":{"serial":9007199254740993}}`, string(byName["patch"].Response.Body))
	assert.Equal(t, http.StatusNoContent, byName["delete"].Response.Status)
	assert.Empty(t, byName["delete"].Response.Body)

	router, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "/gadgets", Routes: gadgetRoutes()})
	require.NoError(t, err)
	assert.NoError(t, exchangetest.Check(t.Context(), router, exchanges, exchangetest.JSON))
	assert.NoError(t, exchangetest.Check(t.Context(), overQuarryHTTP(t), exchanges, exchangetest.JSON))
	hex := overQuarryHTTP(t, quarryhttp.WithCodec(exchangetest.HexJSON))
	assert.NoError(t, exchangetest.Check(t.Context(), hex, exchanges, exchangetest.HexJSON))
	assert.NoError(t, exchangetest.Check(t.Context(), hex, exchanges, exchangetest.JSON))
}

// Each part of an answer the record holds is compared: the status, the
// contract's header fields, Vary's members, and the document, numbers
// digit for digit.
func TestCheck_ReportsEachMismatch(t *testing.T) {
	router, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "/gadgets", Routes: gadgetRoutes()})
	require.NoError(t, err)
	for _, tt := range []struct {
		name   string
		change func(ex *exchangetest.Exchange)
		want   string
	}{
		{"status", func(ex *exchangetest.Exchange) { ex.Response.Status = http.StatusCreated }, "status 200, recorded 201"},
		{"ETag", func(ex *exchangetest.Exchange) {
			ex.Response.Header = map[string]string{"ETag": `"t2"`, "Vary": "Prefer"}
		}, `ETag "\"t1\"", recorded "\"t2\""`},
		{"Vary", func(ex *exchangetest.Exchange) {
			ex.Response.Header = map[string]string{"ETag": `"t1"`, "Vary": "Prefer, Origin"}
		}, "Vary"},
		{"a number one past", func(ex *exchangetest.Exchange) { ex.Response.Body = json.RawMessage(`{"id":"a/b","serial":8}`) }, "the document"},
		{"a member more", func(ex *exchangetest.Exchange) {
			ex.Response.Body = json.RawMessage(`{"id":"a/b","serial":7,"secret":"s"}`)
		}, "the document"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var get exchangetest.Exchange
			for _, ex := range recorded(t) {
				if ex.Name == "get" {
					get = ex
				}
			}
			tt.change(&get)
			mismatch := exchangetest.Check(t.Context(), router, []exchangetest.Exchange{get}, exchangetest.JSON)
			require.Error(t, mismatch)
			assert.ErrorContains(t, mismatch, tt.want)
		})
	}
	// A QUERY's tag is of its encoded bytes, so only its presence is held.
	untagged := func(ctx context.Context, req exchangetest.Sent) (exchangetest.Received, error) {
		got, err := router.RoundTrip(ctx, req)
		got.Header.Del("ETag")
		return got, err
	}
	for _, ex := range recorded(t) {
		if ex.Name == "query" {
			mismatch := exchangetest.Check(t.Context(), exchangetest.BindingFunc(untagged), []exchangetest.Exchange{ex}, exchangetest.JSON)
			require.ErrorContains(t, mismatch, `ETag "", recorded`)
		}
	}
	same := json.RawMessage(`{"serial":7.0,"id":"a/b"}`)
	get := exchangetest.Exchange{Name: "get", Request: exchangetest.Request{Method: "GET", Path: "/gadgets/a%2Fb"},
		Response: exchangetest.Response{Status: http.StatusOK, Header: map[string]string{"ETag": `"t1"`, "Vary": "Prefer"}, ContentType: "application/json", Body: same}}
	assert.NoError(t, exchangetest.Check(t.Context(), router, []exchangetest.Exchange{get}, exchangetest.JSON), "7.0 is 7, and members compare in any order")
}

// reflecting is a MessagePack codec that encodes Go values as they are,
// by their field names and json:"-" fields included, rather than their
// JSON form: no carrier of the JSON data model.
type reflecting struct{}

func (reflecting) ContentType() string { return "application/msgpack" }

func (reflecting) Encode(v any) ([]byte, error) {
	data, err := msgpack.Marshal(v)
	return data, err
}

func (reflecting) Decode(data []byte, v any) error {
	err := msgpack.Unmarshal(data, v)
	return err
}

// A binding whose second encoding reflects over Go structs fails Check in
// that encoding, though it answers JSON alike.
func TestCheck_RefusesAnEncoderThatReflects(t *testing.T) {
	exchanges := recorded(t)
	b := overQuarryHTTP(t, quarryhttp.WithCodec(reflecting{}))
	require.NoError(t, exchangetest.Check(t.Context(), b, exchanges, exchangetest.JSON))
	assert.Error(t, exchangetest.Check(t.Context(), b, exchanges, reflecting{}))
}

// A mount's prefix is "" or absolute without a trailing slash, and one
// method and path has one route. A literal segment outranks a parameter,
// and a request no route serves is an error.
func TestRouter_RoutesAsAServeMuxWould(t *testing.T) {
	_, err := exchangetest.NewRouter(exchangetest.Mount{Prefix: "gadgets"})
	require.Error(t, err)
	_, err = exchangetest.NewRouter(exchangetest.Mount{Prefix: "/gadgets/"})
	require.Error(t, err)
	_, err = exchangetest.NewRouter(exchangetest.Mount{Prefix: "/gadgets", Routes: append(gadgetRoutes(), gadgetRoutes()[0])})
	require.ErrorContains(t, err, "GET /gadgets")

	served := func(name string) func(context.Context, exchange.Request) (exchange.Response, error) {
		serve := func(_ context.Context, req exchange.Request) (exchange.Response, error) {
			body := map[string]any{"route": name, "params": req.Params, "collection": req.Collection}
			res := exchange.Response{Status: http.StatusOK, Body: body}
			return res, nil
		}
		return serve
	}
	router, err := exchangetest.NewRouter(
		exchangetest.Mount{Prefix: "/stock", Routes: []exchange.Route{
			{Method: "POST", Path: "{warehouse_id}", Params: []string{"warehouse_id"}, Serve: served("item")},
			{Method: "POST", Path: "query", Serve: served("query")},
			{Method: "GET", Path: "{warehouse_id}/{sku}", Params: []string{"warehouse_id", "sku"}, Serve: served("pair")},
		}},
		exchangetest.Mount{Prefix: "", Routes: []exchange.Route{{Method: "GET", Path: "schemas", Serve: served("schemas")}}},
	)
	require.NoError(t, err)
	for _, tt := range []struct {
		method, path string
		want         string
	}{
		{"POST", "/stock/query", `{"route":"query","params":null,"collection":"/stock"}`},
		{"POST", "/stock/w1", `{"route":"item","params":["w1"],"collection":"/stock"}`},
		{"GET", "/stock/w1/a%2Fb", `{"route":"pair","params":["w1","a/b"],"collection":"/stock"}`},
		{"GET", "/schemas", `{"route":"schemas","params":null,"collection":""}`},
	} {
		got, routed := router.RoundTrip(t.Context(), exchangetest.Sent{Method: tt.method, Path: tt.path})
		require.NoError(t, routed, tt.path)
		assert.JSONEq(t, tt.want, string(got.Body), tt.path)
	}
	for _, sent := range []exchangetest.Sent{
		{Method: "DELETE", Path: "/stock/w1"},
		{Method: "GET", Path: "/stock/w1/a/b"},
		{Method: "GET", Path: "/stock//b"},
		{Method: "GET", Path: "/elsewhere"},
	} {
		_, err = router.RoundTrip(t.Context(), sent)
		assert.ErrorContains(t, err, "no route serves the request", sent.Path)
	}
}
