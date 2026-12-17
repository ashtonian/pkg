//go:build unit

package quarryhttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry"
	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// echo is a route that answers the JSON body it read, as it read it, with
// the media type the binding handed it.
func echo(limit int) exchange.Route {
	serve := func(_ context.Context, req exchange.Request) (exchange.Response, error) {
		text, err := io.ReadAll(req.Body)
		if err != nil {
			return exchange.Response{}, err
		}
		body := map[string]any{"media": req.Media, "body": json.RawMessage(text)}
		res := exchange.Response{Status: http.StatusOK, Body: body}
		return res, nil
	}
	route := exchange.Route{Method: "POST", Path: "", BodyLimit: limit, Serve: serve}
	return route
}

// mediaHex is exchangetest.HexJSON's media type: a document no route reads
// as it arrives.
const mediaHex = "application/x-hexjson"

// codecServer serves echo on /echo through a binding that speaks JSON and
// exchangetest.HexJSON.
func codecServer(t *testing.T, rec *recorder) *httptest.Server {
	t.Helper()
	b := newBinding(t, rec, quarryhttp.WithCodec(exchangetest.HexJSON))
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/echo", []exchange.Route{echo(256)}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// post sends body to srv's /echo as contentType, accepting accept.
func post(t *testing.T, srv *httptest.Server, contentType, accept string, body []byte) fetched {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/echo", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", contentType)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	got := do(t, srv, req)
	return got
}

// A body in a codec's media type is carried to JSON text for the route, a
// patch's media type to its JSON counterpart; an answer is encoded as the
// request's Accept prefers. A document the codec does not decode is E2086,
// one whose bytes pass the route's limit E2063.
func TestCodec_CarriesTheJSONDataModel(t *testing.T) {
	var rec recorder
	srv := codecServer(t, &rec)
	doc := map[string]any{"name": "n", "n": 9007199254740993, "tags": []string{"a"}}
	encoded, err := exchangetest.HexJSON.Encode(doc)
	require.NoError(t, err)

	for _, tt := range []struct {
		contentType string
		media       string
	}{
		{mediaHex, "application/json"},
		{"application/merge-patch+x-hexjson", "application/merge-patch+json"},
		{"application/json-patch+x-hexjson", "application/json-patch+json"},
	} {
		t.Run(tt.contentType, func(t *testing.T) {
			resp := post(t, srv, tt.contentType, mediaHex, encoded)
			require.Equal(t, http.StatusOK, resp.status, string(resp.body))
			assert.Equal(t, mediaHex, resp.header.Get("Content-Type"))
			assert.Equal(t, []string{"Accept"}, resp.header.Values("Vary"))
			var answer struct {
				Media string          `json:"media"`
				Body  json.RawMessage `json:"body"`
			}
			require.NoError(t, exchangetest.HexJSON.Decode(resp.body, &answer))
			assert.Equal(t, tt.media, answer.Media)
			assert.JSONEq(t, `{"name":"n","n":9007199254740993,"tags":["a"]}`, string(answer.Body))
			assert.Contains(t, string(answer.Body), "9007199254740993", "integers past 2^53 keep every digit")
		})
	}

	resp := post(t, srv, "application/json", "", []byte(`{"name":"j"}`))
	require.Equal(t, http.StatusOK, resp.status)
	assert.Equal(t, "application/json", resp.header.Get("Content-Type"))
	assert.JSONEq(t, `{"media":"application/json","body":{"name":"j"}}`, string(resp.body), "JSON is passed as it is")

	resp = post(t, srv, mediaHex, "", []byte("zz"))
	assert.Equal(t, http.StatusUnprocessableEntity, resp.status)
	refused := client.DecodeError(resp.status, resp.body)
	assert.Equal(t, client.CodeInvalidJSON, refused.Code)

	long, err := exchangetest.HexJSON.Encode(map[string]string{"name": strings.Repeat("x", 128)})
	require.NoError(t, err)
	resp = post(t, srv, mediaHex, "", long)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.status)
	refused = client.DecodeError(resp.status, resp.body)
	assert.Equal(t, client.CodeInputTooLarge, refused.Code)
	assert.Empty(t, rec.handled())
}

// A route's limit bounds a codec body as it bounds a JSON body, an
// effectively unlimited one (math.MaxInt) included: the byte read past the
// limit, which tells a body over it, never overflows it.
func TestCodec_HoldsABodyToTheRoutesLimit(t *testing.T) {
	encoded, err := exchangetest.HexJSON.Encode(map[string]string{"name": "n"})
	require.NoError(t, err)
	for _, tt := range []struct {
		name  string
		limit int
		code  client.Code // empty: the body reaches the route
	}{
		{"unlimited", math.MaxInt, ""},
		{"one below unlimited", math.MaxInt - 1, ""},
		{"the body's length", len(encoded), ""},
		{"one byte short", len(encoded) - 1, client.CodeInputTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var rec recorder
			b := newBinding(t, &rec, quarryhttp.WithCodec(exchangetest.HexJSON))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/echo", bytes.NewReader(encoded))
			req.Header.Set("Content-Type", mediaHex)
			w := httptest.NewRecorder()
			b.Handler(echo(tt.limit)).ServeHTTP(w, req)
			assert.Empty(t, rec.handled())
			if tt.code != "" {
				refused := client.DecodeError(w.Code, w.Body.Bytes())
				assert.Equal(t, tt.code, refused.Code)
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.JSONEq(t, `{"media":"application/json","body":{"name":"n"}}`, w.Body.String())
		})
	}
}

// A body of a media type no codec carries is handed to the route as it is,
// for the route to read in the type it names or to refuse.
func TestCodec_PassesAnotherMediaTypeToTheRoute(t *testing.T) {
	var rec recorder
	srv := codecServer(t, &rec)
	resp := post(t, srv, "text/plain", "", []byte(`{"raw":true}`))
	require.Equal(t, http.StatusOK, resp.status)
	assert.JSONEq(t, `{"media":"text/plain","body":{"raw":true}}`, string(resp.body))
}

// The answer is encoded as Accept prefers (RFC 9110 §12.5.1): the most
// specific range that names an encoding gives its quality, the higher
// quality wins, and JSON wins a tie or an Accept that names neither.
func TestCodec_NegotiatesTheAnswersEncoding(t *testing.T) {
	var rec recorder
	srv := codecServer(t, &rec)
	for _, tt := range []struct {
		accept string
		want   string
	}{
		{"", "application/json"},
		{"application/x-hexjson", "application/x-hexjson"},
		{"application/json;q=0.5, application/x-hexjson", "application/x-hexjson"},
		{"application/json, application/x-hexjson", "application/json"},
		{"*/*", "application/json"},
		{"application/*;q=0.9, application/json;q=0.1", "application/x-hexjson"},
		{"application/x-hexjson;q=0, */*;q=0.1", "application/json"},
		{"text/html", "application/json"},
		{"application/x-hexjson;q=bogus, application/json;q=0.2", "application/json"},
	} {
		t.Run(tt.accept, func(t *testing.T) {
			resp := post(t, srv, "application/json", tt.accept, []byte(`{}`))
			require.Equal(t, http.StatusOK, resp.status)
			assert.Equal(t, tt.want, resp.header.Get("Content-Type"))
		})
	}
}

// refusingCodec is a codec of media that refuses an answer holding refuses
// in its JSON text, as one of 64-bit integers refuses a wider one.
type refusingCodec struct {
	testCodec
	refuses string
}

func (c refusingCodec) Encode(v any) ([]byte, error) {
	data, err := c.testCodec.Encode(v)
	if err == nil && bytes.Contains(data, []byte(c.refuses)) {
		err = errors.New("integer beyond 64 bits")
	}
	return data, err
}

// A codec that refuses an answer is no encoding it is available in: the
// answer is in the encoding the request prefers of the others, and JSON
// when it accepts none, but for a QUERY, which is 406. Each refusal is
// reported, and the answer keeps its status, its ETag and Vary.
func TestCodec_AnswersWithoutACodecThatRefusesTheAnswer(t *testing.T) {
	const wide = `{"n":123456789012345678901234567890}`
	var rec recorder
	b := newBinding(t, &rec,
		quarryhttp.WithCodec(refusingCodec{testCodec{"application/x-narrow"}, "1234567890123"}),
		quarryhttp.WithCodec(refusingCodec{testCodec{"application/x-wide"}, "unencodable"}),
	)
	page := func(text string) exchange.Route {
		body := json.RawMessage(text)
		serve := func(_ context.Context, req exchange.Request) (exchange.Response, error) {
			res := exchange.Response{Status: http.StatusOK, Header: exchange.ResponseHeader{ETag: `"7"`}, Body: body}
			if req.EncodeQuery == nil {
				return res, nil
			}
			result, err := req.EncodeQuery(body)
			if err != nil {
				return exchange.Response{}, err
			}
			res.Body = result
			if result.Media == "" {
				res = exchange.Response{Status: http.StatusNotAcceptable}
			}
			return res, nil
		}
		route := exchange.Route{Serve: serve}
		return route
	}
	for _, tt := range []struct {
		name, body, accept string
		// want is the answer's media type, query a QUERY's when it differs:
		// "406" for none.
		want, query string
		refused     []string
	}{
		{name: "a value the codec carries", body: `{"n":1}`, accept: "application/x-narrow", want: "application/x-narrow"},
		{name: "JSON alone left", body: wide, accept: "application/x-narrow", want: "application/json", query: "406", refused: []string{"x-narrow"}},
		{name: "JSON accepted", body: wide, accept: "application/x-narrow, application/json;q=0.1", want: "application/json", refused: []string{"x-narrow"}},
		{name: "another codec preferred to JSON", body: wide, accept: "application/x-narrow, application/x-wide;q=0.5, application/json;q=0.1", want: "application/x-wide", refused: []string{"x-narrow"}},
		{name: "every codec refuses", body: `{"n":1234567890123,"s":"unencodable"}`, accept: "application/x-wide, */*;q=0.1", want: "application/json", refused: []string{"x-wide"}},
		{name: "each codec asked once", body: `{"n":1234567890123,"s":"unencodable"}`, accept: "application/x-wide, application/x-narrow;q=0.5", want: "application/json", query: "406", refused: []string{"x-wide", "x-narrow"}},
		{name: "JSON preferred", body: wide, accept: "application/json, application/x-narrow;q=0.5", want: "application/json"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPatch, "QUERY"} {
			t.Run(tt.name+"/"+method, func(t *testing.T) {
				before := len(rec.reported())
				req := httptest.NewRequestWithContext(t.Context(), method, "/docs", http.NoBody)
				req.Header.Set("Accept", tt.accept)
				w := httptest.NewRecorder()
				b.Handler(page(tt.body)).ServeHTTP(w, req)
				want := tt.want
				if method == "QUERY" && tt.query != "" {
					want = tt.query
				}
				assert.Equal(t, []string{"Accept"}, w.Header().Values("Vary"))
				if want == "406" {
					assert.Equal(t, http.StatusNotAcceptable, w.Code)
					assert.Zero(t, w.Body.Len())
				} else {
					assert.Equal(t, http.StatusOK, w.Code)
					assert.Equal(t, want, w.Header().Get("Content-Type"))
					assert.Equal(t, `"7"`, w.Header().Get("ETag"))
					assert.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"))
					assert.Equal(t, tt.body, strings.TrimSpace(w.Body.String()))
				}
				reported := rec.reported()[before:]
				require.Len(t, reported, len(tt.refused))
				for i, media := range tt.refused {
					require.ErrorIs(t, reported[i], quarryhttp.ErrCodecRefused)
					require.ErrorContains(t, reported[i], media)
					require.ErrorContains(t, reported[i], "integer beyond 64 bits")
				}
				assert.Empty(t, rec.handled())
			})
		}
	}
}

// An answer that encodes in JSON no more than in the codec is the server's
// failure, in a QUERY that accepts the codec alone too, and not a refusal to
// report or a 406; JSON text a codec refuses is sent as it is.
func TestCodec_AnAnswerNoEncodingCarries(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec, quarryhttp.WithCodec(refusingCodec{testCodec{"application/x-narrow"}, "wide"}))
	send := func(method string, body any) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, "/docs", http.NoBody)
		req.Header.Set("Accept", "application/x-narrow")
		w := httptest.NewRecorder()
		b.Handler(exchange.Route{Serve: func(_ context.Context, req exchange.Request) (exchange.Response, error) {
			if req.EncodeQuery != nil {
				_, err := req.EncodeQuery(body)
				return exchange.Response{}, err
			}
			res := exchange.Response{Status: http.StatusOK, Body: body}
			return res, nil
		}}).ServeHTTP(w, req)
		return w
	}
	for _, method := range []string{http.MethodGet, "QUERY"} {
		before := len(rec.handled())
		w := send(method, map[string]float64{"n": math.NaN()})
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, method)
		require.Len(t, rec.handled(), before+1, method)
		require.ErrorContains(t, rec.handled()[before], "unsupported value", method)
	}
	assert.Empty(t, rec.reported())

	const text = `{"name": "wide"}`
	w := send(http.MethodGet, jsonText(text))
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Body.String(), text, "its spacing kept")
	require.Len(t, rec.reported(), 1)
	assert.ErrorIs(t, rec.reported()[0], quarryhttp.ErrCodecRefused)
}

// jsonText is an answer that is JSON text already.
type jsonText string

func (j jsonText) MarshalJSON() ([]byte, error) {
	data := []byte(j)
	return data, nil
}

func (j jsonText) Len() int {
	n := len(j)
	return n
}

func (j jsonText) WriteTo(w io.Writer) (int64, error) {
	n, err := io.WriteString(w, string(j))
	written := int64(n)
	return written, err
}

// brokenBody is a request body the client stopped sending partway.
type brokenBody struct{ sent bool }

var errClientGone = errors.New("client gone")

func (b *brokenBody) Read(p []byte) (int, error) {
	if b.sent {
		return 0, errClientGone
	}
	b.sent = true
	n := copy(p, "7b22")
	return n, nil
}

// A codec's body that could not be read to its end reaches the route,
// which reports it as it reports a JSON body's: a *quarry.BodyReadError
// naming the resource, left to the application with the reader's error.
func TestRead_PassesACodecBodysReadFailureToTheRoute(t *testing.T) {
	type gadget struct {
		ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
		Name string `json:"name" db:"name" quarry:"filter"`
	}
	gadgets, err := quarry.New[gadget](onSQLite, "gadgets")
	require.NoError(t, err)
	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) { return quarry.Scope{}, nil }
	routes, err := exchange.Routes(gadgets, scopeOf)
	require.NoError(t, err)
	rec := &recorder{}
	b := newBinding(t, rec, quarryhttp.WithCodec(exchangetest.HexJSON))
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/gadgets", routes))

	for _, contentType := range []string{"application/json", mediaHex} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/gadgets/query", &brokenBody{})
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code, contentType)
	}
	handled := rec.handled()
	require.Len(t, handled, 2)
	for _, err := range handled {
		readErr, ok := errors.AsType[*quarry.BodyReadError](err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, "gadgets", readErr.Table)
		assert.Equal(t, "list", readErr.Request)
		assert.ErrorIs(t, err, errClientGone)
	}
}

// A body in a media type neither the route nor a codec reads is 415, its
// Accept listing the route's types and then each codec's that carries to
// one of them, and Accept-Patch or Accept-Post the same for a PATCH or a
// POST. An empty body keeps the media type it names, so an empty JSON
// body is refused as JSON, never as a type the route does not read.
func TestCodec_ListsItsTypesInAnUnsupportedMediaTypesAnswer(t *testing.T) {
	type gadget struct {
		ID   string `json:"id"   db:"id"   quarry:"filter,sort"`
		Name string `json:"name" db:"name" quarry:"filter,patch"`
	}
	gadgets, err := quarry.New[gadget](onSQLite, "gadgets")
	require.NoError(t, err)
	scopeOf := func(context.Context, exchange.Request) (quarry.Scope, error) { return quarry.Scope{}, nil }
	routes, err := exchange.Routes(gadgets, scopeOf)
	require.NoError(t, err)
	var rec recorder
	b := newBinding(t, &rec, quarryhttp.WithCodec(exchangetest.HexJSON))
	mux := http.NewServeMux()
	require.NoError(t, b.Mount(mux, "/gadgets", routes))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	json := "application/json, application/x-hexjson"
	patches := "application/merge-patch+json, application/json-patch+json, application/json, " +
		"application/merge-patch+x-hexjson, application/json-patch+x-hexjson, application/x-hexjson"
	for _, tt := range []struct {
		name, method, path, contentType, body string
		status                                int
		code                                  client.Code
		accept, field                         string
	}{
		{"a create of another type", http.MethodPost, "/gadgets", "text/plain", `{"id":"a"}`, http.StatusUnsupportedMediaType, client.CodeUnsupportedMediaType, json, "Accept-Post"},
		{"a replace of another type", http.MethodPut, "/gadgets/a", "text/plain", `{"id":"a"}`, http.StatusUnsupportedMediaType, client.CodeUnsupportedMediaType, json, ""},
		{"a patch of another type", http.MethodPatch, "/gadgets/a", "text/plain", `{"name":"n"}`, http.StatusUnsupportedMediaType, client.CodeUnsupportedMediaType, patches, "Accept-Patch"},
		{"a body of no type", http.MethodPost, "/gadgets/query", "", `{}`, http.StatusUnsupportedMediaType, client.CodeUnsupportedMediaType, json, "Accept-Post"},
		{"an empty JSON body", http.MethodPost, "/gadgets", "application/json", "", http.StatusUnprocessableEntity, client.CodeInvalidJSON, "", ""},
		{"an empty merge patch", http.MethodPatch, "/gadgets/a", "application/merge-patch+json", "", http.StatusUnprocessableEntity, client.CodeInvalidJSON, "", ""},
		{"an empty codec body", http.MethodPost, "/gadgets", mediaHex, "", http.StatusUnprocessableEntity, client.CodeInvalidJSON, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tt.method, srv.URL+tt.path, strings.NewReader(tt.body))
			require.NoError(t, err)
			if tt.contentType != "" {
				req.Header.Set("Content-Type", tt.contentType)
			}
			got := do(t, srv, req)

			refused := client.DecodeError(got.status, got.body)
			assert.Equal(t, tt.status, got.status, string(got.body))
			assert.Equal(t, tt.code, refused.Code, refused.Message)
			assert.Equal(t, tt.accept, got.header.Get("Accept"))
			for _, field := range []string{"Accept-Patch", "Accept-Post"} {
				want := ""
				if field == tt.field {
					want = tt.accept
				}
				assert.Equal(t, want, got.header.Get(field), field)
			}
		})
	}
	assert.Empty(t, rec.handled())
}
