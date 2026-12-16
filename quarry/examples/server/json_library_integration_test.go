//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	gojson "github.com/goccy/go-json"
	gojsontext "github.com/goccy/go-json/jsontext"
	gojsonv2 "github.com/goccy/go-json/v2"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/exchange/rowtag"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// What another JSON library takes before quarry reads requests or writes
// answers with it, shown on github.com/goccy/go-json: its decoder is held to
// core.CheckJSONDecoder, which a resource's declaration runs, and its
// encoder to exchanges recorded with the default one.

// goccyDecoder is goccy/go-json's counterpart of encoding/json, as it
// decodes by default.
type goccyDecoder struct{}

func (goccyDecoder) Decode(data []byte, v any) error {
	err := gojson.Unmarshal(data, v)
	return err
}

// strictGoccyDecoder is its counterpart of encoding/json/v2 with
// encoding/json's data model, a repeated member and invalid UTF-8 refused,
// and a number in an any kept as its text.
type strictGoccyDecoder struct{}

func (strictGoccyDecoder) Decode(data []byte, v any) error {
	err := gojsonv2.Unmarshal(data, v, strictGoccy)
	return err
}

var strictGoccy = gojsonv2.JoinOptions( //nolint:gochecknoglobals // immutable options, built once
	gojson.DefaultOptionsV1(),
	gojsontext.AllowDuplicateNames(false),
	gojsontext.AllowInvalidUTF8(false),
	gojsonv2.WithUnmarshalers(gojsonv2.UnmarshalFromFunc(func(dec *gojsontext.Decoder, v *any) error {
		kind := dec.PeekKind()
		if kind != '0' {
			return errors.ErrUnsupported
		}
		number, err := dec.ReadValue()
		if err != nil {
			return err
		}
		*v = json.Number(number)
		return nil
	})),
)

func TestJSONLibrary_DecodesRequestsUnderStrictOptionsAlone(t *testing.T) {
	declare := func(d core.JSONDecoder) error {
		_, err := quarry.Define[Supplier]("suppliers", quarry.TenantColumn("tenant_id"), quarry.ParserOptions(core.WithJSONDecoder(d)))
		return err
	}

	err := declare(goccyDecoder{})
	require.Error(t, err)
	for _, breach := range []string{"accepts a member named twice", "changes a number", "accepts invalid UTF-8"} {
		require.ErrorContains(t, err, breach)
	}

	err = declare(strictGoccyDecoder{})
	require.NoError(t, err)
}

// goccyEncoder writes answers with goccy/go-json's counterpart of
// encoding/json.
type goccyEncoder struct{}

func (goccyEncoder) Encode(v any) ([]byte, error) {
	body, err := gojson.Marshal(v)
	return body, err
}

// productsBinding serves acme's products on a fresh, seeded database,
// through a binding of opts.
func productsBinding(t *testing.T, opts ...quarryhttp.Option) exchangetest.Binding {
	t.Helper()
	products := sqliteBackend().open(t).products
	scope := func(context.Context, exchange.Request) (quarry.Scope, error) {
		acme := quarry.Scope{Tenant: tenantAcme}
		return acme, nil
	}
	tagger, err := rowtag.Version(products)
	require.NoError(t, err)
	routes, err := exchange.Routes(products, scope, exchange.WithTagger(tagger))
	require.NoError(t, err)
	binding, err := quarryhttp.New(opts...)
	require.NoError(t, err)
	mux := http.NewServeMux()
	require.NoError(t, binding.Mount(mux, productsPath, routes))
	served := exchangetest.Handler(mux)
	return served
}

// The step before deploying an encoder: exchanges recorded through the
// default one are sent again through a binding of the other, on the same
// data, and every answer is the recorded document under the recorded ETag.
func TestJSONLibrary_WritesTheRecordedAnswers(t *testing.T) {
	const jsonBody = "application/json"
	requests := []struct {
		status int
		req    exchangetest.Request
	}{
		{http.StatusOK, exchangetest.Request{Method: http.MethodGet, Path: productsPath, Query: map[string][]string{"include_total": {"exact"}, "page_size": {"5"}}}},
		{http.StatusOK, exchangetest.Request{Method: http.MethodGet, Path: productsPath, Query: map[string][]string{"fields": {"id,price"}, "sort": {"-price"}}}},
		{http.StatusUnprocessableEntity, exchangetest.Request{Method: http.MethodGet, Path: productsPath, Query: map[string][]string{"filter": {`{"nope":1}`}}}},
		{http.StatusCreated, exchangetest.Request{Method: http.MethodPost, Path: productsPath, ContentType: jsonBody, Body: json.RawMessage(createdP14)}},
		{http.StatusOK, exchangetest.Request{Method: http.MethodPatch, Path: productsPath + "/p14", ContentType: jsonBody, Body: json.RawMessage(`{"name":"<Linen & \"Cotton\">","price":35.10}`)}},
		{http.StatusOK, exchangetest.Request{Method: http.MethodGet, Path: productsPath + "/p14"}},
		{http.StatusOK, exchangetest.Request{Method: http.MethodDelete, Path: productsPath + "/p14"}},
		{http.StatusNotFound, exchangetest.Request{Method: http.MethodGet, Path: productsPath + "/p14"}},
	}
	recording := productsBinding(t)
	recorded := make([]exchangetest.Exchange, 0, len(requests))
	for _, sent := range requests {
		res, err := exchangetest.Record(t.Context(), recording, sent.req)
		require.NoError(t, err)
		require.Equal(t, sent.status, res.Status, "%s %s: %s", sent.req.Method, sent.req.Path, res.Body)
		recorded = append(recorded, exchangetest.Exchange{Request: sent.req, Response: res})
	}

	err := exchangetest.Check(t.Context(), productsBinding(t, quarryhttp.WithJSONEncoder(goccyEncoder{})), recorded, exchangetest.JSON)
	require.NoError(t, err)
}
