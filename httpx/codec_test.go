//go:build unit

package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ashtonian/pkg/httpx/compress"
	"github.com/ashtonian/pkg/httpx/internal/httpxtest"
)

type testUser struct {
	ID   int    `json:"id" xml:"id"`
	Name string `json:"name" xml:"name"`
}

func TestJSONCodec(t *testing.T) {
	user := testUser{ID: 1, Name: "John"}

	data, err := JSON.Encode(user)
	if err != nil {
		t.Fatalf("encode failed: %v", err)
	}

	contentType := JSON.ContentType()
	if contentType != "application/json" {
		t.Errorf("expected content type application/json, got %s", JSON.ContentType())
	}

	var decoded testUser
	err = JSON.Decode(data, &decoded)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	if decoded.ID != user.ID || decoded.Name != user.Name {
		t.Errorf("expected %+v, got %+v", user, decoded)
	}
}

func TestXMLCodec(t *testing.T) {
	user := testUser{ID: 1, Name: "John"}

	data, err := XML.Encode(user)
	if err != nil {
		t.Fatalf("encode failed: %v", err)
	}

	contentType := XML.ContentType()
	if contentType != "application/xml" {
		t.Errorf("expected content type application/xml, got %s", XML.ContentType())
	}

	var decoded testUser
	err = XML.Decode(data, &decoded)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}

	if decoded.ID != user.ID || decoded.Name != user.Name {
		t.Errorf("expected %+v, got %+v", user, decoded)
	}
}

// brokenCodec fails every call.
type brokenCodec struct{ jsonCodec }

func (brokenCodec) Encode(any) ([]byte, error) {
	err := errors.New("the reassigned codec encoded a body")
	return nil, err
}

func (brokenCodec) Decode([]byte, any) error {
	err := errors.New("the reassigned codec decoded a body")
	return err
}

// The helpers encode and decode with the built-in codecs themselves, whatever
// the exported variables hold.
func TestAssigningToTheCodecVariablesChangesNoCall(t *testing.T) {
	builtinJSON, builtinXML := JSON, XML
	t.Cleanup(func() { JSON, XML = builtinJSON, builtinXML })
	JSON, XML = brokenCodec{}, brokenCodec{}
	user := testUser{ID: 1, Name: "John"}

	for contentType, answer := range map[string]string{
		ContentTypeJSON: `{"id":1,"name":"John"}`,
		ContentTypeXML:  `<testUser><id>1</id><name>John</name></testUser>`,
	} {
		client := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if string(sent) != `{"id":1,"name":"John"}` {
				t.Errorf("sent the body %s", sent)
			}
			sentType := r.Header.Get("Content-Type")
			if sentType != "application/json" {
				t.Errorf("sent the content type %q", sentType)
			}
			header := http.Header{"Content-Type": {contentType}}
			response := &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(answer)), Request: r}
			return response, nil
		})}
		got, _, err := Post[testUser](t.Context(), client, itemEndpoint, user)
		if err != nil {
			t.Fatalf("%s: %v", contentType, err)
		}
		if got != user {
			t.Errorf("%s: decoded %+v, want %+v", contentType, got, user)
		}
	}
}

func TestEncodeRequest(t *testing.T) {
	user := testUser{ID: 1, Name: "John"}

	req, _ := http.NewRequest("POST", "http://example.com", nil)
	err := EncodeRequest(req, JSON, user)
	if err != nil {
		t.Fatalf("encode request failed: %v", err)
	}

	contentType := req.Header.Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("expected Content-Type application/json, got %s", req.Header.Get("Content-Type"))
	}

	body, _ := io.ReadAll(req.Body)
	if !bytes.Contains(body, []byte(`"name":"John"`)) {
		t.Errorf("unexpected body: %s", string(body))
	}
}

func TestDecodeResponse(t *testing.T) {
	resp := &http.Response{
		StatusCode: 200,
		Body:       io.NopCloser(bytes.NewReader([]byte(`{"id":1,"name":"John"}`))),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}

	var user testUser
	err := DecodeResponse(resp, JSON, &user)
	if err != nil {
		t.Fatalf("decode response failed: %v", err)
	}

	if user.ID != 1 || user.Name != "John" {
		t.Errorf("expected {1, John}, got %+v", user)
	}
}

// mediaCodec is the JSON codec under another content type; decoded counts
// its Decode calls.
type mediaCodec struct {
	contentType string
	decoded     *atomic.Int32
}

func (c mediaCodec) ContentType() string { return c.contentType }

func (mediaCodec) Encode(v any) ([]byte, error) {
	data, err := json.Marshal(v)
	return data, err
}

func (c mediaCodec) Decode(data []byte, v any) error {
	if c.decoded != nil {
		c.decoded.Add(1)
	}
	err := json.Unmarshal(data, v)
	return err
}

// messageCodec stands in for a protobuf codec: it decodes only into a
// *message, the way protobuf decodes only into a proto.Message.
type messageCodec struct{}

type message struct{ Text string }

const contentTypeMessage = "application/x-message"

func (messageCodec) ContentType() string { return contentTypeMessage }

func (messageCodec) Encode(any) ([]byte, error) { return nil, errors.ErrUnsupported }

func (messageCodec) Decode(data []byte, v any) error {
	target, ok := v.(**message)
	if !ok {
		err := fmt.Errorf("messageCodec: %T is not a **message", v)
		return err
	}
	*target = &message{Text: string(data)}
	return nil
}

// dualFormatOrigin serves an item as a message whenever the request accepts
// that media type, and as JSON otherwise, the way an origin preferring
// protobuf negotiates. It records each Accept it receives.
func dualFormatOrigin(accepts *[]string, mu *sync.Mutex) *http.Client {
	formatOrigin := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		accept := r.Header.Get("Accept")
		if accepts != nil {
			mu.Lock()
			*accepts = append(*accepts, accept)
			mu.Unlock()
		}
		contentType, body := ContentTypeJSON, `{"name":"item"}`
		if strings.Contains(accept, contentTypeMessage) {
			contentType, body = contentTypeMessage, "item"
		}
		response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
		return response, nil
	})}
	return formatOrigin
}

func TestDoMatchesResponseMediaTypesCaseInsensitively(t *testing.T) {
	var custom atomic.Int32
	selection := WithResponseCodecs(JSON, mediaCodec{contentType: "Application/VND.Acme+JSON", decoded: &custom})

	for _, tt := range []struct {
		name, contentType string
		wantCustom        bool
		wantErr           error
	}{
		{name: "canonical", contentType: "application/json"},
		{name: "mixed case with a parameter", contentType: "Application/JSON; charset=utf-8"},
		{name: "upper case without a space", contentType: "APPLICATION/JSON;charset=UTF-8"},
		{name: "trailing semicolon", contentType: "application/json;"},
		{name: "malformed parameter", contentType: "application/json; charset", wantErr: ErrNoCodec},
		{name: "conflicting parameter", contentType: "application/json; charset=utf-8; charset=latin1", wantErr: ErrNoCodec},
		{name: "custom type in another case", contentType: "application/vnd.ACME+json", wantCustom: true},
		{name: "a +json type without a codec of its own", contentType: "application/hal+json"},
		{name: "a type outside the selection", contentType: "text/csv", wantErr: ErrNoCodec},
		{name: "no subtype", contentType: "json", wantErr: ErrNoCodec},
		{name: "not a media type", contentType: "application/json/extra", wantErr: ErrNoCodec},
	} {
		t.Run(tt.name, func(t *testing.T) {
			custom.Store(0)
			body := `{"name":"ok"}`
			v, resp, err := Get[named](t.Context(), fixedResponse(200, tt.contentType, body, nil), itemEndpoint, selection)
			if !errors.Is(err, tt.wantErr) || (tt.wantErr == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if resp == nil {
				t.Fatal("no response")
			}
			defer func() { _ = resp.Body.Close() }()
			if tt.wantErr != nil {
				got, _ := io.ReadAll(resp.Body)
				if string(got) != body {
					t.Fatalf("an undecoded body reads %q, want it intact", got)
				}
				return
			}
			if v.Name != "ok" {
				t.Fatalf("decoded %+v", v)
			}
			got := custom.Load() == 1
			if got != tt.wantCustom {
				t.Fatalf("custom codec used = %v, want %v", got, tt.wantCustom)
			}
		})
	}
}

func TestWithResponseCodecs(t *testing.T) {
	ctx := context.Background()

	t.Run("a selection advertises and decodes only its codecs", func(t *testing.T) {
		var accepts []string
		var mu sync.Mutex
		client := dualFormatOrigin(&accepts, &mu)
		v, resp, err := Get[named](ctx, client, itemEndpoint, WithResponseCodecs(JSON))
		if err != nil || v.Name != "item" {
			t.Fatalf("Get = %+v, %v", v, err)
		}
		_ = resp.Body.Close()
		msg, _, err := Get[*message](ctx, client, itemEndpoint, WithResponseCodecs(messageCodec{}))
		if err != nil || msg == nil || msg.Text != "item" {
			t.Fatalf("Get[*message] = %+v, %v", msg, err)
		}
		if accepts[0] != ContentTypeJSON || accepts[1] != contentTypeMessage {
			t.Fatalf("Accept values %q", accepts)
		}
	})

	t.Run("a response outside the selection is ErrNoCodec", func(t *testing.T) {
		_, resp, err := Get[named](ctx, fixedResponse(200, ContentTypeJSON, `{}`, nil), itemEndpoint, WithResponseCodecs(XML))
		if !errors.Is(err, ErrNoCodec) {
			t.Fatalf("err = %v, want ErrNoCodec", err)
		}
		_ = resp.Body.Close()
	})

	t.Run("an explicit Accept is sent unchanged and the selection still decides decoding", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, itemEndpoint, nil)
		req.Header.Set("Accept", contentTypeMessage)
		_, resp, err := Do[named](dualFormatOrigin(nil, nil), req, WithResponseCodecs(JSON))
		unexpected := !errors.Is(err, ErrNoCodec) || resp.Request.Header.Get("Accept") != contentTypeMessage
		if unexpected {
			t.Fatalf("err = %v, Accept %q", err, resp.Request.Header.Get("Accept"))
		}
		_ = resp.Body.Close()
	})

	for _, tt := range []struct {
		name string
		opts []DecodeOption
		want string
	}{
		{"selection order", []DecodeOption{WithResponseCodecs(XML, JSON)}, "application/xml, application/json"},
		{"repeated options add", []DecodeOption{WithResponseCodecs(XML), WithResponseCodecs(JSON)}, "application/xml, application/json"},
		{"problem types follow, each once", []DecodeOption{
			WithResponseCodecs(JSON), WithProblemErrors(), WithProblemMediaTypes(ContentTypeJSON, "application/vnd.acme.error+json"),
		}, "application/json, application/problem+json, application/vnd.acme.error+json"},
		{"canonical, without parameters", []DecodeOption{WithResponseCodecs(mediaCodec{contentType: "Application/X-Test; charset=utf-8"})}, "application/x-test"},
		{"built-in with problem types", []DecodeOption{WithProblemErrors()}, "application/json, application/xml, application/problem+json"},
		{"built-in alone", nil, "application/json, application/xml"},
	} {
		t.Run("Accept: "+tt.name, func(t *testing.T) {
			var accepts []string
			var mu sync.Mutex
			_, resp, _ := Get[named](ctx, dualFormatOrigin(&accepts, &mu), itemEndpoint, tt.opts...)
			_ = resp.Body.Close()
			if accepts[0] != tt.want {
				t.Fatalf("Accept = %q, want %q", accepts[0], tt.want)
			}
		})
	}

	for _, tt := range []struct {
		name string
		opt  DecodeOption
	}{
		{"empty", WithResponseCodecs()},
		{"nil codec", WithResponseCodecs(JSON, nil)},
		{"a codec that is a nil pointer", WithResponseCodecs(JSON, (*mediaCodec)(nil))},
		{"one media type twice", WithResponseCodecs(JSON, mediaCodec{contentType: "Application/JSON; charset=utf-8"})},
		{"one media type in two spellings", WithResponseCodecs(mediaCodec{contentType: "application/x-test"}, mediaCodec{contentType: "Application/X-Test; charset=utf-8"})},
		{"no media type", WithResponseCodecs(mediaCodec{contentType: ""})},
		{"no subtype", WithResponseCodecs(mediaCodec{contentType: "json"})},
		{"an empty subtype", WithResponseCodecs(mediaCodec{contentType: "application/"})},
		{"media range", WithResponseCodecs(mediaCodec{contentType: "application/*"})},
		{"any media type", WithResponseCodecs(mediaCodec{contentType: "*/*"})},
		{"malformed parameter", WithResponseCodecs(mediaCodec{contentType: "application/json; charset"})},
		{"not a media type", WithResponseCodecs(mediaCodec{contentType: "application/json/extra"})},
	} {
		t.Run("invalid: "+tt.name, func(t *testing.T) {
			var sent atomic.Int32
			body := &problemBody{Reader: strings.NewReader("payload")}
			req, _ := http.NewRequestWithContext(ctx, http.MethodPost, itemEndpoint, body)
			_, resp, err := Do[named](fixedResponse(200, ContentTypeJSON, `{}`, &sent), req, tt.opt)
			unexpected := !errors.Is(err, ErrInvalidConfig) || resp != nil || sent.Load() != 0 || body.closed != 1
			if unexpected {
				t.Fatalf("err = %v, resp %v, sent %d, body closed %d", err, resp, sent.Load(), body.closed)
			}
		})
	}
}

// Two clients in one process differ in what they accept: nothing given to one
// reaches the other.
func TestClientsNegotiateIndependently(t *testing.T) {
	type seen struct{ accept, acceptEncoding string }
	origin := func(got *seen) http.RoundTripper {
		roundTripper := httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			got.accept, got.acceptEncoding = r.Header.Get("Accept"), r.Header.Get("Accept-Encoding")
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ContentTypeJSON}}, Body: io.NopCloser(strings.NewReader(`{"name":"item"}`)), Request: r}
			return response, nil
		})
		return roundTripper
	}
	var plain, extended seen
	plainClient := httpxtest.Must(NewClient(WithTransport(origin(&plain)), WithCompression()))
	extendedClient := httpxtest.Must(NewClient(WithTransport(origin(&extended)),
		WithCompression(compress.WithCompressor("x-custom", httpxtest.CountingGzip{Decompressed: new(atomic.Int32)}))))
	extendedCodecs := WithResponseCodecs(messageCodec{}, JSON)

	_, _, err := Get[named](t.Context(), plainClient, itemEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = Get[named](t.Context(), extendedClient, itemEndpoint, extendedCodecs)
	if err != nil {
		t.Fatal(err)
	}

	wantPlain := seen{accept: "application/json, application/xml", acceptEncoding: "gzip, deflate"}
	wantExtended := seen{accept: contentTypeMessage + ", application/json", acceptEncoding: "x-custom, gzip, deflate"}
	if plain != wantPlain || extended != wantExtended {
		t.Fatalf("the plain client sent %+v and the extended one %+v", plain, extended)
	}
}

// Two consumers share one client and pass their own selections: JSON for a
// plain DTO, and the message the origin prefers.
func TestWithResponseCodecsConcurrentConsumers(t *testing.T) {
	client := dualFormatOrigin(nil, nil)
	ctx := context.Background()
	jsonOnly := WithResponseCodecs(JSON)
	messages := WithResponseCodecs(messageCodec{})

	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for range 100 {
		wg.Go(func() {
			v, resp, err := Get[named](ctx, client, itemEndpoint, jsonOnly)
			if err == nil && v.Name != "item" {
				err = fmt.Errorf("DTO %+v", v)
			}
			if resp != nil {
				_ = resp.Body.Close()
			}
			errs <- err
		})
		wg.Go(func() {
			msg, resp, err := Get[*message](ctx, client, itemEndpoint, messages)
			if err == nil && (msg == nil || msg.Text != "item") {
				err = fmt.Errorf("message %+v", msg)
			}
			if resp != nil {
				_ = resp.Body.Close()
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

// problemAwareOrigin answers 422 problem details only to a request that
// accepts them, and 204 otherwise.
func problemAwareOrigin() *http.Client {
	awareOrigin := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		accept := r.Header.Get("Accept")
		if strings.Contains(accept, ContentTypeProblemJSON) {
			response := &http.Response{StatusCode: 422, Header: http.Header{"Content-Type": {ContentTypeProblemJSON}}, Body: io.NopCloser(strings.NewReader(`{"title":"refused"}`)), Request: r}
			return response, nil
		}
		response := &http.Response{StatusCode: 204, Header: http.Header{}, Body: http.NoBody, Request: r}
		return response, nil
	})}
	return awareOrigin
}

func TestDoNegotiatesOnACopyOfTheRequest(t *testing.T) {
	client := problemAwareOrigin()
	call := func(t *testing.T, req *http.Request, problems bool) (status int, problem bool) {
		t.Helper()
		var opts []DecodeOption
		if problems {
			opts = append(opts, WithProblemErrors())
		}
		_, resp, err := Do[named](client, req, opts...)
		var p *Problem
		if err != nil && !errors.As(err, &p) {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		problem = p != nil
		return resp.StatusCode, problem
	}
	for _, order := range [][]bool{{false, true}, {true, false}} {
		t.Run(fmt.Sprintf("problem errors %v", order), func(t *testing.T) {
			reused, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, itemEndpoint, nil)
			for _, problems := range order {
				fresh, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, itemEndpoint, nil)
				wantStatus, wantProblem := call(t, fresh, problems)
				status, problem := call(t, reused, problems)
				if status != wantStatus || problem != wantProblem {
					t.Fatalf("reused request: %d problem=%v; a fresh one: %d problem=%v", status, problem, wantStatus, wantProblem)
				}
				if wantProblem != problems || len(reused.Header) != 0 {
					t.Fatalf("problem=%v for problem errors %v; caller's headers now %v", wantProblem, problems, reused.Header)
				}
			}
		})
	}

	t.Run("a nil Header map", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, itemEndpoint, nil)
		req.Header = nil
		n, problem := call(t, req, true)
		if n != 422 || !problem || req.Header != nil {
			t.Fatalf("status %d problem=%v header %v", n, problem, req.Header)
		}
	})

	t.Run("an explicit Accept is the caller's", func(t *testing.T) {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, itemEndpoint, nil)
		req.Header.Set("Accept", ContentTypeXML)
		n, problem := call(t, req, true)
		unexpected := n != 204 || problem || req.Header.Get("Accept") != ContentTypeXML
		if unexpected {
			t.Fatalf("status %d problem=%v Accept %q", n, problem, req.Header.Get("Accept"))
		}
	})

	t.Run("the copy carries the caller's request", func(t *testing.T) {
		type key struct{}
		reqCtx := context.WithValue(context.Background(), key{}, "value")
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, itemEndpoint, bytes.NewReader([]byte("payload")))
		req.Header.Set("X-Caller", "kept")
		var seen *http.Request
		var body []byte
		client := &http.Client{Transport: httpxtest.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			seen = r
			body, _ = io.ReadAll(r.Body)
			response := &http.Response{StatusCode: 204, Header: http.Header{}, Body: http.NoBody, Request: r}
			return response, nil
		})}
		_, resp, err := Do[named](client, req)
		if resp != nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Error(closeErr)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case seen == req:
			t.Fatal("Do sent the caller's request")
		case seen.Context().Value(key{}) != "value", seen.GetBody == nil, string(body) != "payload":
			t.Fatalf("context %v, GetBody %v, body %q", seen.Context().Value(key{}), seen.GetBody != nil, body)
		case seen.Header.Get("X-Caller") != "kept", seen.Header.Get("Accept") == "":
			t.Fatalf("sent headers %v", seen.Header)
		case len(req.Header) != 1 || req.Header.Get("Accept") != "":
			t.Fatalf("caller's headers now %v", req.Header)
		}
	})
}
