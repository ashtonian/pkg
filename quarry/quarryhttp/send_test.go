//go:build unit

package quarryhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ashtonian/pkg/quarry/client"
	"github.com/ashtonian/pkg/quarry/core"
	"github.com/ashtonian/pkg/quarry/exchange"
	"github.com/ashtonian/pkg/quarry/exchange/exchangetest"
	"github.com/ashtonian/pkg/quarry/filter"
	"github.com/ashtonian/pkg/quarry/quarryhttp"
)

// recorder keeps what a binding's reporter and error handler are handed,
// from the server's goroutines.
type recorder struct {
	mu        sync.Mutex
	reports   []error
	handlings []error
}

func (rec *recorder) report(_ *http.Request, err error) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.reports = append(rec.reports, err)
}

// handle answers as an application's error handler might: 503, no body.
func (rec *recorder) handle(w http.ResponseWriter, _ *http.Request, err error) {
	rec.mu.Lock()
	rec.handlings = append(rec.handlings, err)
	rec.mu.Unlock()
	w.WriteHeader(http.StatusServiceUnavailable)
}

// reported are the errors the reporter was handed, in order.
func (rec *recorder) reported() []error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	reported := slices.Clone(rec.reports)
	return reported
}

// handled are the errors the error handler was handed, in order.
func (rec *recorder) handled() []error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	handled := slices.Clone(rec.handlings)
	return handled
}

// newBinding is a binding with rec's reporter and error handler, and opts.
func newBinding(t testing.TB, rec *recorder, opts ...quarryhttp.Option) *quarryhttp.Binding {
	t.Helper()
	opts = append(opts, quarryhttp.WithReporter(rec.report), quarryhttp.WithErrorHandler(rec.handle))
	b, err := quarryhttp.New(opts...)
	require.NoError(t, err)
	return b
}

// problem is exchange's answer to err, which quarry codes.
func problem(t *testing.T, err error) exchange.Response {
	t.Helper()
	res, unanswered := exchange.Problem(err)
	require.NoError(t, unanswered)
	return res
}

func get(t *testing.T) *http.Request {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/devices", nil)
	return r
}

// A problem is sent with its status, as JSON, its length known before
// anything is written.
func TestSend_AnswersAProblem(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec)
	pe := core.NewError(filter.ECodeInvalidUUID, "invalid UUID", core.WithField("ref"))
	w := httptest.NewRecorder()
	b.Send(w, get(t), problem(t, fmt.Errorf("list devices: %w", pe)))

	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"))
	assert.JSONEq(t, `{"code":"E2116","message":"invalid UUID","details":{"field":"ref"}}`, w.Body.String())
	assert.Empty(t, w.Header().Values("Vary"), "a binding of JSON alone varies by nothing")
	assert.Empty(t, rec.reported())
	assert.Empty(t, rec.handled())
}

// A Details value JSON cannot hold (strconv.ParseFloat accepts "NaN") leaves
// the body, never the code or the entries that encode: the client still
// reads which field failed, and the reporter learns which entry was dropped.
func TestSend_AnswersWithoutDetailsItCannotEncode(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec)
	pe := core.NewError(filter.ECodeValueTypeMismatch, "price out of range",
		core.WithField("price"), core.WithDetail("value", math.NaN()), core.WithDetail("limit", math.Inf(1)))
	w := httptest.NewRecorder()
	b.Send(w, get(t), problem(t, pe))

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"))
	assert.JSONEq(t, `{"code": "E2073", "message": "price out of range", "details": {"field": "price"}}`, w.Body.String())
	require.Len(t, rec.reported(), 1)
	require.ErrorIs(t, rec.reported()[0], quarryhttp.ErrUnencodableDetails)
	var unsupported *json.UnsupportedValueError
	require.ErrorAs(t, rec.reported()[0], &unsupported)
	require.ErrorContains(t, rec.reported()[0], `details["limit"]`)
	require.ErrorContains(t, rec.reported()[0], `details["value"]`)
	assert.Empty(t, rec.handled())
}

// flaky fails its MarshalJSON on the calls fail names, counting from 1.
type flaky struct {
	calls *int
	fail  map[int]bool
}

func (f flaky) MarshalJSON() ([]byte, error) {
	*f.calls++
	if f.fail[*f.calls] {
		err := errors.New("flaky marshal")
		return nil, err
	}
	data := []byte(`"ok"`)
	return data, nil
}

// A value that fails only sometimes still leaves a report that names a
// cause, and the body never claims details it lost.
func TestSend_ReportsDetailsThatFailOnlySometimes(t *testing.T) {
	cases := []struct {
		name     string
		fail     map[int]bool
		wantBody string
		wantErr  string
	}{
		{"fails once, then encodes", map[int]bool{1: true}, `{"code":"E2073","message":"m","details":{"field":"price","v":"ok"}}`, "flaky marshal"},
		{"encodes alone, fails together", map[int]bool{1: true, 3: true}, `{"code":"E2073","message":"m"}`, "every other entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rec recorder
			b := newBinding(t, &rec)
			calls := 0
			pe := core.NewError(core.CodeValueTypeMismatch, "m",
				core.WithField("price"), core.WithDetail("v", flaky{calls: &calls, fail: tc.fail}))
			w := httptest.NewRecorder()
			b.Send(w, get(t), problem(t, pe))

			assert.JSONEq(t, tc.wantBody, w.Body.String())
			require.Len(t, rec.reported(), 1)
			require.ErrorIs(t, rec.reported()[0], quarryhttp.ErrUnencodableDetails)
			require.ErrorContains(t, rec.reported()[0], tc.wantErr)
			assert.NotContains(t, rec.reported()[0].Error(), "%!w")
		})
	}
}

// failingWriter refuses the body after taking the status, as a writer past
// net/http's buffers does once its client has left.
type failingWriter struct {
	header http.Header
	status int
}

func (f *failingWriter) Header() http.Header       { return f.header }
func (f *failingWriter) WriteHeader(status int)    { f.status = status }
func (f *failingWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// A body that cannot be written once its status is sent changes nothing
// the client sees: the reporter learns of it, with its request.
func TestSend_ReportsAFailedWrite(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec)
	w := &failingWriter{header: http.Header{}}
	pe := core.NewError(filter.ECodeInvalidUUID, "invalid UUID")
	b.Send(w, get(t), problem(t, pe))

	assert.Equal(t, http.StatusBadRequest, w.status)
	require.Len(t, rec.reported(), 1)
	require.ErrorIs(t, rec.reported()[0], io.ErrClosedPipe)
	require.NotErrorIs(t, rec.reported()[0], quarryhttp.ErrUnencodableDetails)

	// Without a reporter the failure is dropped; the answer is the same.
	plain, err := quarryhttp.New()
	require.NoError(t, err)
	w = &failingWriter{header: http.Header{}}
	plain.Send(w, get(t), problem(t, pe))
	assert.Equal(t, http.StatusBadRequest, w.status)
}

// An answer that does not encode, or that has no HTTP status, is the error
// handler's, nothing written before it; without one it is 500 with no
// body, since the error may name what a client should not learn.
func TestSend_HandsWhatItCannotSendToTheErrorHandler(t *testing.T) {
	for _, tt := range []struct {
		name string
		res  exchange.Response
		want string
	}{
		{"a body that does not encode", exchange.Response{Status: http.StatusOK, Body: map[string]float64{"n": math.NaN()}}, "unsupported value"},
		{"no status", exchange.Response{}, "status 0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var rec recorder
			b := newBinding(t, &rec)
			w := httptest.NewRecorder()
			b.Send(w, get(t), tt.res)
			assert.Equal(t, http.StatusServiceUnavailable, w.Code)
			assert.Zero(t, w.Body.Len())
			assert.Empty(t, w.Header().Values("Content-Type"))
			require.Len(t, rec.handled(), 1)
			require.ErrorContains(t, rec.handled()[0], tt.want)

			plain, err := quarryhttp.New()
			require.NoError(t, err)
			w = httptest.NewRecorder()
			plain.Send(w, get(t), tt.res)
			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.Zero(t, w.Body.Len())
		})
	}
}

// An answer that does not encode leaves no header field of its own on the
// error handler's answer: no entity-tag of the row, which a client would
// keep for a state it did not receive, and no Vary or caching of it. What
// the application set before stays as it set it.
func TestSend_LeavesNoHeaderOfAnAnswerThatDoesNotEncode(t *testing.T) {
	unencodable := map[string]float64{"weight": math.Inf(1)}
	page := client.Page[map[string]float64]{Items: []map[string]float64{unencodable}}
	row := exchange.ResponseHeader{ETag: `"7"`, CacheControl: "private, no-cache", Vary: []string{"Prefer"}}
	created := exchange.ResponseHeader{ETag: `"1"`, Location: "/devices/d1", PreferenceApplied: "return=representation"}
	var rec recorder
	b := newBinding(t, &rec, quarryhttp.WithCodec(testCodec{"application/x-test"}))
	for _, tt := range []struct {
		name, method string
		res          exchange.Response
	}{
		{"get", http.MethodGet, exchange.Response{Status: http.StatusOK, Header: row, Body: unencodable}},
		{"head", http.MethodHead, exchange.Response{Status: http.StatusOK, Header: row, Body: unencodable}},
		{"list", http.MethodGet, exchange.Response{Status: http.StatusOK, Body: page}},
		{"create", http.MethodPost, exchange.Response{Status: http.StatusCreated, Header: created, Body: unencodable}},
		{"patch", http.MethodPatch, exchange.Response{Status: http.StatusOK, Header: row, Body: unencodable}},
	} {
		for name, own := range map[string]http.Header{
			"alone":                  {},
			"the application's kept": {"X-Request-Id": {"r1"}, "Vary": {"Origin"}, "Cache-Control": {"no-store"}, "Etag": {`"app"`}},
		} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				w := httptest.NewRecorder()
				maps.Copy(w.Header(), own.Clone())
				r := httptest.NewRequestWithContext(t.Context(), tt.method, "/devices", http.NoBody)
				b.Send(w, r, tt.res)
				assert.Equal(t, http.StatusServiceUnavailable, w.Code)
				assert.Equal(t, own, w.Header())
			})
		}
	}
}

// An error handler that answers through Send sends its own answer's fields,
// once.
func TestSend_AnswersItsOwnFailureForTheErrorHandler(t *testing.T) {
	var b *quarryhttp.Binding
	b, err := quarryhttp.New(quarryhttp.WithCodec(testCodec{"application/x-test"}),
		quarryhttp.WithErrorHandler(func(w http.ResponseWriter, r *http.Request, _ error) {
			b.Send(w, r, exchange.Response{Status: http.StatusInternalServerError, Body: client.Error{Code: "APP_FAILED", Message: "failed"}})
		}))
	require.NoError(t, err)
	w := httptest.NewRecorder()
	row := exchange.ResponseHeader{ETag: `"7"`, Vary: []string{"Prefer"}}
	b.Send(w, get(t), exchange.Response{Status: http.StatusOK, Header: row, Body: math.NaN()})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.JSONEq(t, `{"code":"APP_FAILED","message":"failed"}`, w.Body.String())
	assert.Equal(t, http.Header{
		"Content-Type": {"application/json"}, "Content-Length": {strconv.Itoa(w.Body.Len())}, "Vary": {"Accept"},
	}, w.Header())
}

// An answer's header fields add to the application's: Vary joins its
// values, a Cache-Control it set stands, and any other field is the
// answer's. An answer with no body is its status and header alone.
func TestSend_AddsToTheApplicationsHeader(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec)
	w := httptest.NewRecorder()
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", `"app"`)
	header := exchange.ResponseHeader{
		Vary:         []string{"Prefer"},
		CacheControl: "private, no-cache",
		ETag:         `"row"`,
		Location:     "/devices/d1",
	}
	b.Send(w, get(t), exchange.Response{Status: http.StatusNoContent, Header: header})

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, []string{"Origin", "Prefer"}, w.Header().Values("Vary"))
	assert.Equal(t, []string{"no-store"}, w.Header().Values("Cache-Control"))
	assert.Equal(t, []string{`"row"`}, w.Header().Values("ETag"))
	assert.Equal(t, "/devices/d1", w.Header().Get("Location"))
	assert.Empty(t, w.Header().Values("Content-Type"))
	assert.Empty(t, w.Header().Values("Content-Length"))
	assert.Zero(t, w.Body.Len())
}

// indented is a JSON encoder whose bytes are not encoding/json's default.
type indented struct{}

func (indented) Encode(v any) ([]byte, error) {
	body, err := json.MarshalIndent(v, "", "  ")
	return body, err
}

// Every answer in JSON is the configured encoder's bytes, a problem and the
// retry without its unencodable details included. An answer in a codec's
// encoding and one that is JSON text already are not its to write.
func TestWithJSONEncoder_WritesTheAnswersInJSON(t *testing.T) {
	var rec recorder
	b := newBinding(t, &rec, quarryhttp.WithJSONEncoder(indented{}), quarryhttp.WithCodec(exchangetest.HexJSON))
	send := func(accept string, res exchange.Response) *httptest.ResponseRecorder {
		r := get(t)
		r.Header.Set("Accept", accept)
		w := httptest.NewRecorder()
		b.Send(w, r, res)
		assert.Equal(t, strconv.Itoa(w.Body.Len()), w.Header().Get("Content-Length"))
		return w
	}
	row := exchange.Response{Status: http.StatusOK, Body: map[string]any{"id": 9007199254740993}}

	w := send("application/json", row)
	want, err := indented{}.Encode(row.Body)
	require.NoError(t, err)
	assert.Equal(t, want, w.Body.Bytes())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))

	refused := core.NewError(filter.ECodeInvalidUUID, "invalid UUID", core.WithField("ref"), core.WithDetail("ratio", math.NaN()))
	w = send("", problem(t, refused))
	want, err = indented{}.Encode(client.Error{Code: client.CodeInvalidUUID, Message: "invalid UUID", Details: map[string]any{"field": "ref"}})
	require.NoError(t, err)
	assert.Equal(t, want, w.Body.Bytes())
	require.Len(t, rec.reported(), 1)
	require.ErrorIs(t, rec.reported()[0], quarryhttp.ErrUnencodableDetails)

	w = send(mediaHex, row)
	want, err = exchangetest.HexJSON.Encode(row.Body)
	require.NoError(t, err)
	assert.Equal(t, want, w.Body.Bytes())

	// A QUERY's page is encoded before its answer, for its validator.
	query := b.Handler(exchange.Route{Method: "QUERY", Serve: func(_ context.Context, req exchange.Request) (exchange.Response, error) {
		result, err := req.EncodeQuery(row.Body)
		res := exchange.Response{Status: http.StatusOK, Body: result}
		return res, err
	}})
	w = httptest.NewRecorder()
	query.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "QUERY", "/devices", nil))
	want, err = indented{}.Encode(row.Body)
	require.NoError(t, err)
	assert.Equal(t, want, w.Body.Bytes())
	assert.Equal(t, "application/json", w.Header().Get("Content-Type"))
	assert.Empty(t, rec.handled())
}

func TestNew_RefusesANilJSONEncoder(t *testing.T) {
	_, err := quarryhttp.New(quarryhttp.WithJSONEncoder(nil))
	assert.EqualError(t, err, "quarryhttp: WithJSONEncoder(nil)")
}

// A codec of JSON's media type, a codec without one, and two of one type
// are refused: a request's encoding would name two of them.
func TestNew_RefusesCodecsItCannotTellApart(t *testing.T) {
	for _, tt := range []struct {
		name   string
		codecs []quarryhttp.Codec
		want   string
	}{
		{"nil", []quarryhttp.Codec{nil}, "WithCodec(nil)"},
		{"JSON's type", []quarryhttp.Codec{testCodec{media: "application/json"}}, "both application/json"},
		{"JSON patch", []quarryhttp.Codec{testCodec{media: "application/json-patch+json"}}, "application/json-patch+json"},
		{"merge patch", []quarryhttp.Codec{testCodec{media: "application/merge-patch+json"}}, "application/merge-patch+json"},
		{"alias first", []quarryhttp.Codec{testCodec{media: "application/x"}, testCodec{media: "application/merge-patch+x"}}, "application/merge-patch+x"},
		{"alias last", []quarryhttp.Codec{testCodec{media: "application/merge-patch+x"}, testCodec{media: "application/x"}}, "application/merge-patch+x"},
		{"wildcard", []quarryhttp.Codec{testCodec{media: "application/*"}}, "concrete media type"},
		{"no subtype", []quarryhttp.Codec{testCodec{media: "example"}}, "concrete media type"},
		{"no type", []quarryhttp.Codec{testCodec{media: ""}}, "codec content type"},
		{"two of one type", []quarryhttp.Codec{testCodec{media: "application/x-test"}, testCodec{media: "application/x-test; charset=utf-8"}}, "both application/x-test"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var opts []quarryhttp.Option
			for _, c := range tt.codecs {
				opts = append(opts, quarryhttp.WithCodec(c))
			}
			_, err := quarryhttp.New(opts...)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

// testCodec is a codec of media whose documents are JSON text, for tests
// that need a codec's media type and not its encoding.
type testCodec struct {
	media string
}

func (c testCodec) ContentType() string { return c.media }

func (testCodec) Encode(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return data, err
}

func (testCodec) Decode(data []byte, v any) error {
	err := json.Unmarshal(data, v)
	return err
}

func TestSend_MediaParameters(t *testing.T) {
	const media = `application/x-test; profile="a,b"; charset=UTF-8`
	b, err := quarryhttp.New(quarryhttp.WithCodec(testCodec{media: media}))
	require.NoError(t, err)
	for _, tt := range []struct {
		accept string
		want   string
	}{
		{`application/x-test;profile="a,b"`, media},
		{`application/x-test;profile="a,B"`, "application/json"},
		{"application/x-test;charset=utf-8", media},
		{"application/x-test;charset=us-ascii", "application/json"},
		{`application/x-test, application/x-test;profile="a,b";q=0`, "application/json"},
		{`application/x-test;q=0, application/x-test;profile="a,b"`, media},
	} {
		t.Run(tt.accept, func(t *testing.T) {
			req := get(t)
			req.Header.Set("Accept", tt.accept)
			w := httptest.NewRecorder()
			b.Send(w, req, exchange.Response{Status: http.StatusOK, Body: "ok"})
			assert.Equal(t, tt.want, w.Header().Get("Content-Type"))
		})
	}
}
