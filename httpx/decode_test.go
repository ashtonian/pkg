//go:build unit

package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

// fixedResponse is a client whose every response has status, Content-Type
// and body; sent counts requests.
func fixedResponse(status int, contentType, body string, sent *atomic.Int32) *http.Client {
	response := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if sent != nil {
			sent.Add(1)
		}
		h := http.Header{}
		if contentType != "" {
			h.Set("Content-Type", contentType)
		}
		response := &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: r}
		return response, nil
	})}
	return response
}

type named struct {
	Name string `json:"name"`
}

const itemEndpoint = "https://api.example.com/item"

func TestDoSkipsBodylessSuccessResponses(t *testing.T) {
	for _, tt := range []struct {
		name   string
		method string
		status int
	}{
		{"HEAD", http.MethodHead, http.StatusOK},
		{"no content", http.MethodGet, http.StatusNoContent},
		{"reset content", http.MethodPost, http.StatusResetContent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, contentType := range []string{ContentTypeJSON, "application/x-unknown"} {
				client := fixedResponse(tt.status, contentType, "", nil)
				req, err := http.NewRequestWithContext(t.Context(), tt.method, itemEndpoint, nil)
				if err != nil {
					t.Fatal(err)
				}
				value, resp, err := Do[*named](client, req)
				if resp != nil {
					closeErr := resp.Body.Close()
					if closeErr != nil {
						t.Fatal(closeErr)
					}
				}
				if err != nil || value != nil || resp == nil || resp.StatusCode != tt.status {
					t.Fatalf("Content-Type %q: value=%v response=%v error=%v", contentType, value, resp, err)
				}
			}
		})
	}
}

// DecodeResponse leaves an oversized body to the caller, who made the request
// and may stream it.
func TestDecodeResponseLeavesAnOversizedBodyWhole(t *testing.T) {
	body := `{"name":"` + strings.Repeat("x", 64) + `"}`
	source := &brokenBody{prefix: strings.NewReader(body), err: io.EOF}
	resp := &http.Response{Body: source}
	var v named
	err := DecodeResponse(resp, JSON, &v, WithMaxResponseBytes(16))
	if !errors.Is(err, ErrResponseTooLarge) || source.closed != 0 {
		t.Fatalf("err = %v, closed %d times; want ErrResponseTooLarge and an open body", err, source.closed)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != body {
		t.Fatalf("resp.Body reads %q, %v; want the whole body", got, err)
	}
	err = resp.Body.Close()
	if err != nil || source.closed != 1 {
		t.Fatalf("Close = %v, body closed %d times", err, source.closed)
	}
}

// Whatever a typed helper returns, it has closed the network body once and
// resp.Body replays what arrived, ending in the error that cut it short.
func TestTypedHelpersFinishTheBody(t *testing.T) {
	const item = `{"name":"ok"}`
	errReset := errors.New("connection reset")
	limit := []DecodeOption{WithMaxResponseBytes(4)}
	accepted := []DecodeOption{WithAcceptedStatus(http.StatusNotFound)}
	for _, tt := range []struct {
		name        string
		method      string // default GET
		status      int
		contentType string
		body        string
		readErr     error // ends the network body in place of io.EOF
		opts        []DecodeOption
		fails       bool
		wantErr     error  // the error it fails with, where a sentinel names it
		wantBody    string // default body
		wantBodyErr error
	}{
		{name: "decoded", status: 200, contentType: ContentTypeJSON, body: item},
		{name: "undecodable", status: 200, contentType: ContentTypeJSON, body: `{"name":`, fails: true},
		{name: "failed status", status: 500, contentType: ContentTypeJSON, body: item, fails: true},
		{name: "accepted status", status: 404, contentType: ContentTypeJSON, body: item, opts: accepted},
		{name: "HEAD", method: http.MethodHead, status: 200, contentType: ContentTypeJSON},
		{name: "reset content with a body", status: 205, contentType: ContentTypeJSON, body: item},
		{name: "no codec", status: 200, contentType: "text/plain", body: item, fails: true, wantErr: ErrNoCodec},
		{name: "no media type", status: 200, body: item, fails: true, wantErr: ErrNoCodec},
		{name: "no media type and a read that brought nothing", status: 200, readErr: errReset, fails: true, wantErr: errReset, wantBodyErr: errReset},
		{name: "malformed media type", status: 200, contentType: "json", body: item, fails: true, wantErr: ErrNoCodec},

		{name: "over the limit", status: 200, contentType: ContentTypeJSON, body: item, opts: limit, fails: true, wantErr: ErrResponseTooLarge, wantBody: item[:4], wantBodyErr: ErrResponseTooLarge},
		{name: "over the limit without a codec", status: 200, contentType: "text/plain", body: item, opts: limit, fails: true, wantErr: ErrNoCodec, wantBody: item[:4], wantBodyErr: ErrResponseTooLarge},
		{name: "failed read", status: 200, contentType: ContentTypeJSON, body: item, readErr: errReset, fails: true, wantErr: errReset, wantBodyErr: errReset},
		{name: "failed read of a failed status", status: 500, contentType: ContentTypeJSON, body: item, readErr: errReset, fails: true, wantErr: errReset, wantBodyErr: errReset},
		{name: "failed read of an accepted status", status: 404, contentType: ContentTypeJSON, body: item, readErr: errReset, opts: accepted, wantBodyErr: errReset},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source := &brokenBody{prefix: strings.NewReader(tt.body), err: io.EOF}
			if tt.readErr != nil {
				source.err = tt.readErr
			}
			client := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := &http.Response{StatusCode: tt.status, Header: http.Header{"Content-Type": {tt.contentType}}, Body: source, Request: r}
				return response, nil
			})}
			req, err := http.NewRequestWithContext(t.Context(), tt.method, itemEndpoint, nil)
			if err != nil {
				t.Fatal(err)
			}

			_, resp, err := Do[named](client, req, tt.opts...)
			if (err != nil) != tt.fails || !errors.Is(err, tt.wantErr) && tt.wantErr != nil {
				t.Fatalf("err = %v, want failure %v, %v", err, tt.fails, tt.wantErr)
			}
			_, isStatus := errors.AsType[*StatusError](err)
			if isStatus != (tt.status >= 500) {
				t.Fatalf("err = %v is a *StatusError: %v", err, isStatus)
			}
			if resp == nil || source.closed != 1 {
				t.Fatalf("response %v, network body closed %d times, want once", resp, source.closed)
			}
			wantBody := tt.body
			if tt.wantBody != "" {
				wantBody = tt.wantBody
			}
			got, readErr := io.ReadAll(resp.Body)
			if string(got) != wantBody || !errors.Is(readErr, tt.wantBodyErr) {
				t.Fatalf("resp.Body reads %q, %v; want %q, %v", got, readErr, wantBody, tt.wantBodyErr)
			}
			err = resp.Body.Close()
			if err != nil || source.closed != 1 {
				t.Fatalf("Close = %v, network body closed %d times", err, source.closed)
			}
		})
	}
}

func TestWithAcceptedStatusRefusesASuccessAndANonStatus(t *testing.T) {
	for _, code := range []int{0, 101, 200, 204, 299, 1000} {
		var sent atomic.Int32
		_, resp, err := Get[named](t.Context(), fixedResponse(200, ContentTypeJSON, `{}`, &sent), itemEndpoint, WithAcceptedStatus(http.StatusNotFound, code))
		requests := sent.Load()
		if !errors.Is(err, ErrInvalidConfig) || resp != nil || requests != 0 {
			t.Fatalf("WithAcceptedStatus(%d): err = %v, response %v, %d requests sent", code, err, resp, requests)
		}
	}
}

func TestDecodeAcceptsABodyAtTheLimit(t *testing.T) {
	body := `{"name":"ok"}`
	v, resp, err := Get[named](context.Background(), fixedResponse(200, ContentTypeJSON, body, nil), itemEndpoint, WithMaxResponseBytes(int64(len(body))))
	if err != nil || v.Name != "ok" {
		t.Fatalf("got %+v, %v", v, err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Fatalf("resp.Body should hold the bytes read, got %q", got)
	}
}

func TestDecodeRejectsAnInvalidLimitBeforeSending(t *testing.T) {
	var sent atomic.Int32
	_, _, err := Get[named](context.Background(), fixedResponse(200, ContentTypeJSON, `{}`, &sent), itemEndpoint, WithMaxResponseBytes(0))
	unexpected := !errors.Is(err, ErrInvalidConfig) || sent.Load() != 0
	if unexpected {
		t.Fatalf("err %v, sent %d", err, sent.Load())
	}
}

func TestDecodePointerTargets(t *testing.T) {
	v, _, err := Get[*named](context.Background(), fixedResponse(200, ContentTypeJSON, `{"name":"ok"}`, nil), itemEndpoint)
	if err != nil || v == nil || v.Name != "ok" {
		t.Fatalf("got %+v, %v", v, err)
	}

	var rec recordingCodec
	_, err = decodeInto[*named](&rec, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	typeFor := reflect.TypeFor[**named]()
	if rec.target != typeFor {
		t.Fatalf("a pointer T decodes through *T, codec received %s", rec.target)
	}
	_, err = decodeInto[named](&rec, []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	value := reflect.TypeFor[*named]()
	if rec.target != value {
		t.Fatalf("a value T decodes through *T, codec received %s", rec.target)
	}
}

// The typed helpers and DecodeResponse hand the codec the same destination,
// so JSON null leaves a pointer nil on both paths.
func TestDecodePreservesNullForPointers(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name, body string
		wantNil    bool
	}{
		{"null", "null", true},
		{"zero-valued object", "{}", false},
		{"object", `{"name":"Ada"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client := fixedResponse(200, ContentTypeJSON, tt.body, nil)
			p, resp, err := Get[*named](ctx, client, itemEndpoint)
			if err != nil || (p == nil) != tt.wantNil {
				t.Fatalf("Get[*named] = %v, %v", p, err)
			}
			var explicit *named
			err = DecodeResponse(resp, JSON, &explicit)
			if err != nil || (explicit == nil) != tt.wantNil {
				t.Fatalf("DecodeResponse = %v, %v", explicit, err)
			}
			if !tt.wantNil && (*p != *explicit) {
				t.Fatalf("Get decoded %+v, DecodeResponse %+v", *p, *explicit)
			}
			defined, _, err := Get[itemPtr](ctx, client, itemEndpoint)
			if err != nil || (defined == nil) != tt.wantNil {
				t.Fatalf("Get[itemPtr] = %v, %v", defined, err)
			}
		})
	}

	type xmlItem struct {
		Name string `xml:"name"`
	}
	p, _, err := Get[*xmlItem](ctx, fixedResponse(200, ContentTypeXML, `<xmlItem><name>Ada</name></xmlItem>`, nil), itemEndpoint)
	if err != nil || p == nil || p.Name != "Ada" {
		t.Fatalf("Get[*xmlItem] = %v, %v", p, err)
	}
}

// brokenBody yields prefix and then fails with err; closed counts Close.
type brokenBody struct {
	prefix *strings.Reader
	err    error
	closed int
}

func (b *brokenBody) Read(p []byte) (int, error) {
	prefix := b.prefix.Len()
	if prefix > 0 {
		n, err := b.prefix.Read(p)
		return n, err
	}
	return 0, b.err
}

func (b *brokenBody) Close() error { b.closed++; return nil }

// A body read can fail after the status and headers arrived. Every decoding
// helper returns that response with the read error, the body closed and
// resp.Body replaying what was received before failing the same way.
func TestDecodeKeepsTheResponseWhenTheBodyFails(t *testing.T) {
	const prefix = `{"name":`
	respond := func(status int, contentType string) (*http.Client, *brokenBody) {
		body := &brokenBody{prefix: strings.NewReader(prefix), err: io.ErrUnexpectedEOF}
		client := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			h := http.Header{"Content-Type": {contentType}, "X-Request-Id": {"example-42"}}
			response := &http.Response{StatusCode: status, Header: h, Body: body, Request: r}
			return response, nil
		})}
		return client, body
	}
	check := func(t *testing.T, resp *http.Response, err error, body *brokenBody, status int) {
		t.Helper()
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("err = %v, want io.ErrUnexpectedEOF", err)
		}
		unexpected := resp == nil || resp.StatusCode != status || resp.Header.Get("X-Request-Id") != "example-42"
		if unexpected {
			t.Fatalf("response %+v", resp)
		}
		if body.closed != 1 {
			t.Fatalf("failed body closed %d times, want 1", body.closed)
		}
		got, readErr := io.ReadAll(resp.Body)
		if string(got) != prefix || !errors.Is(readErr, io.ErrUnexpectedEOF) {
			t.Fatalf("resp.Body reads %q, %v; want the prefix and the same error", got, readErr)
		}
		err = resp.Body.Close()
		if err != nil || body.closed != 1 {
			t.Fatalf("Close = %v, underlying closed %d times", err, body.closed)
		}
	}

	t.Run("typed success", func(t *testing.T) {
		client, body := respond(200, ContentTypeJSON)
		_, resp, err := Get[named](context.Background(), client, itemEndpoint)
		check(t, resp, err, body, 200)
	})
	t.Run("typed problem", func(t *testing.T) {
		client, body := respond(422, ContentTypeProblemJSON)
		_, resp, err := Get[named](context.Background(), client, itemEndpoint, WithProblemErrors())
		check(t, resp, err, body, 422)
	})
	t.Run("DecodeResponse", func(t *testing.T) {
		client, body := respond(200, ContentTypeJSON)
		resp, err := client.Get(itemEndpoint)
		if err != nil {
			t.Fatal(err)
		}
		var v named
		check(t, resp, DecodeResponse(resp, JSON, &v), body, 200)
	})
	t.Run("DecodeProblem", func(t *testing.T) {
		client, body := respond(422, ContentTypeProblemJSON)
		resp, err := client.Get(itemEndpoint)
		if err != nil {
			t.Fatal(err)
		}
		_, err = DecodeProblem(resp)
		check(t, resp, err, body, 422)
	})
}

// recordingCodec records the type it was asked to decode into.
type recordingCodec struct{ target reflect.Type }

func (*recordingCodec) ContentType() string { return "application/x-recording" }

func (*recordingCodec) Encode(any) ([]byte, error) { return nil, nil }

func (c *recordingCodec) Decode(_ []byte, v any) error { c.target = reflect.TypeOf(v); return nil }

func TestReadAtMost(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		limit   int64
		want    string
		wantErr error
	}{
		{name: "under the limit", in: "{}", limit: 3, want: "{}"},
		{name: "exactly the limit", in: "{}", limit: 2, want: "{}"},
		{name: "one byte over is not a prefix", in: "{}x", limit: 2, wantErr: ErrResponseTooLarge},
		{name: "empty", in: "", limit: 1, want: ""},
		{name: "invalid limit", in: "{}", limit: 0, wantErr: ErrInvalidConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ReadAtMost(strings.NewReader(tt.in), tt.limit)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil || string(got) != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestReadAtMostReportsReadFailure(t *testing.T) {
	broken := errors.New("connection reset")
	_, err := ReadAtMost(io.MultiReader(strings.NewReader("{"), httpbody.ErrReader{Err: broken}), 10)
	if !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the read error, not a short success", err)
	}
}

// The largest decode budget keeps every byte.
func TestDecodeAcceptsTheLargestBudget(t *testing.T) {
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(`"payload"`))}
	var out string
	err := DecodeResponse(resp, JSON, &out, WithMaxResponseBytes(math.MaxInt64))
	if err != nil || out != "payload" {
		t.Errorf("DecodeResponse = (%q, %v)", out, err)
	}
}

type itemPtr *named

// A defined pointer type decodes like the pointer it names.
func TestDecodeIntoDefinedPointer(t *testing.T) {
	got, err := decodeInto[itemPtr](JSON, []byte(`{"name":"ok"}`))
	if err != nil || got == nil || got.Name != "ok" {
		t.Fatalf("decodeInto[itemPtr] = (%v, %v)", got, err)
	}
}

// The codec's own text names no HTTP call, so the helpers and DecodeResponse
// say what was being decoded around it.
func TestADecodeErrorSaysWhatWasBeingDecoded(t *testing.T) {
	const body = `{"name":"a"} {"name":"b"}`
	typed := func(client *http.Client) (*http.Response, error) {
		v, resp, err := Get[named](context.Background(), client, itemEndpoint+"?token=secret")
		if v.Name != "" {
			t.Errorf("a failed decode returned %+v, want zero T", v)
		}
		return resp, err
	}
	explicit := func(client *http.Client) (*http.Response, error) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, itemEndpoint+"?token=secret", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var v named
		err = DecodeResponse(resp, JSON, &v)
		return resp, err
	}
	const cause = "invalid character '{' after top-level value"
	tests := []struct {
		name        string
		status      int
		contentType string
		call        func(*http.Client) (*http.Response, error)
		want        DecodeError
		text        string
	}{
		{"typed helper", 200, "application/json", typed, DecodeError{StatusCode: 200, MediaType: "application/json"}, "httpx: decoding 200 application/json response: " + cause},
		{"typed helper, +json", 201, "Application/HAL+json; charset=utf-8", typed, DecodeError{StatusCode: 201, MediaType: "application/hal+json"}, "httpx: decoding 201 application/hal+json response: " + cause},
		{"DecodeResponse", 404, "text/plain", explicit, DecodeError{StatusCode: 404, MediaType: "text/plain"}, "httpx: decoding 404 text/plain response: " + cause},
		{"DecodeResponse, no Content-Type", 200, "", explicit, DecodeError{StatusCode: 200}, "httpx: decoding 200 response: " + cause},
		{"DecodeResponse, malformed Content-Type", 200, "json; \x00", explicit, DecodeError{StatusCode: 200}, "httpx: decoding 200 response: " + cause},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := tt.call(fixedResponse(tt.status, tt.contentType, body, nil))
			if !errors.Is(err, ErrDecode) {
				t.Fatalf("err = %v, want ErrDecode", err)
			}
			decodeErr, matched := errors.AsType[*DecodeError](err)
			unexpected := !matched || decodeErr.StatusCode != tt.want.StatusCode || decodeErr.MediaType != tt.want.MediaType
			if unexpected {
				t.Errorf("err = %+v, want status %d and media type %q", decodeErr, tt.want.StatusCode, tt.want.MediaType)
			}
			text := err.Error()
			if text != tt.text {
				t.Errorf("text %q, want %q", text, tt.text)
			}
			_, reached := errors.AsType[*json.SyntaxError](err)
			if !reached {
				t.Errorf("errors.As does not reach the codec's error through %v", err)
			}
			replayed, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if string(replayed) != body || readErr != nil {
				t.Errorf("resp.Body replays %q, %v", replayed, readErr)
			}
		})
	}
}

// Every other failure of a call with a response keeps its own identity.
func TestOnlyADecodeFailureIsErrDecode(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		opts        []DecodeOption
		want        error
	}{
		{"no codec", 200, "text/plain", "text", nil, ErrNoCodec},
		{"too large", 200, ContentTypeJSON, `{"name":"abc"}`, []DecodeOption{WithMaxResponseBytes(4)}, ErrResponseTooLarge},
		{"status", 500, ContentTypeJSON, "{", nil, nil},
		{"problem that does not decode", 422, ContentTypeProblemJSON, "{", []DecodeOption{WithProblemErrors()}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Get[named](context.Background(), fixedResponse(tt.status, tt.contentType, tt.body, nil), itemEndpoint, tt.opts...)
			if err == nil || errors.Is(err, ErrDecode) {
				t.Fatalf("err = %v, want an error that is not ErrDecode", err)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			_, isStatus := errors.AsType[*StatusError](err)
			if isStatus != (tt.want == nil) {
				t.Errorf("err = %v, *StatusError %t", err, isStatus)
			}
		})
	}
}
