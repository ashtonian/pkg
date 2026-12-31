package httpx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
)

// Get sends a GET request and decodes the response body into T.
//
// The response Content-Type chooses the codec, and a status outside 2xx is a
// [*StatusError], as [Do] describes. A body larger than WithMaxResponseBytes
// (default DefaultMaxResponseBytes) fails with ErrResponseTooLarge. The body
// is already closed when Get returns, and resp.Body replays it.
//
// All transport decorators on the client (retry, auth, cache, compression, etc.)
// apply transparently.
//
//	user, resp, err := httpx.Get[User](ctx, client, "https://api.example.com/users/1")
func Get[T any](ctx context.Context, client *http.Client, url string, opts ...DecodeOption) (T, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		var zero T
		return zero, nil, err
	}
	v, response, err := Do[T](client, req, opts...)
	return v, response, err
}

// Post sends a POST request with an encoded body and decodes the response into T.
//
// What body is decides what is sent, and with which Content-Type:
//
//   - nil, or a nil pointer: no body.
//   - A [Body] from [NewBody] or [NewFormBody]: its bytes, with its media type.
//   - [url.Values]: a form, as NewFormBody sends it.
//   - []byte: refused with ErrInvalidConfig before anything is sent, since
//     nothing names its media type. Use NewBody, or [json.RawMessage] for JSON
//     that is already encoded.
//   - Any other [io.Reader]: its bytes, without a Content-Type.
//   - Anything else, a string included: its JSON encoding, as application/json.
//
// Every one but a reader net/http cannot rewind replays on a retry or a
// 307/308 redirect.
//
//	created, resp, err := httpx.Post[User](ctx, client, url, CreateUserReq{Name: "Alice"})
func Post[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	withBody, response, err := doWithBody[T](ctx, client, http.MethodPost, url, body, opts)
	return withBody, response, err
}

// Put sends a PUT request with an encoded body and decodes the response into T.
// It treats body as [Post] does.
//
//	updated, resp, err := httpx.Put[User](ctx, client, url, UpdateUserReq{Name: "Bob"})
func Put[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	withBody, response, err := doWithBody[T](ctx, client, http.MethodPut, url, body, opts)
	return withBody, response, err
}

// Patch sends a PATCH request with an encoded body and decodes the response into T.
// It treats body as [Post] does.
func Patch[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	withBody, response, err := doWithBody[T](ctx, client, http.MethodPatch, url, body, opts)
	return withBody, response, err
}

// Delete sends a DELETE request. It treats the status and the body as [Do]
// does but decodes nothing: resp.Body replays what the server sent.
// [WithAcceptedStatus] accepts a 404 for a resource that may already be gone.
// [WithProblemErrors] adds the Accept header Do sends; without it Delete sends
// none.
func Delete(ctx context.Context, client *http.Client, url string, opts ...DecodeOption) (*http.Response, error) {
	cfg, err := newDecodeConfig(opts)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return nil, err
	}
	if cfg.problemErrors {
		req = withAccept(req, &cfg)
	}
	resp, _, err := cfg.exchange(client, req)
	return resp, err
}

// Do executes a request and decodes the response body into T.
//
// This is the lowest-level generic helper. Use it when you need full control
// over the request (custom headers, custom codec via [EncodeRequest], etc.).
//
// If the request has no Accept header, Do sends a copy of it that lists the
// media types it can decode (see WithResponseCodecs), so req itself is left
// unchanged for reuse.
//
// A status outside 2xx is a [*StatusError], returned with the response,
// unless [WithAcceptedStatus] names it: then T is zero and the error nil.
// [WithProblemErrors] also decodes the problem details such a response holds.
//
// A 2xx is decoded by the codec for the response's media type, matched
// case-insensitively and ignoring parameters. Without a codec of its own, a
// +json type or text/json decodes with the codec for application/json, and a
// +xml type or text/xml with the one for application/xml. Any other type, a
// malformed Content-Type, or a body with none is ErrNoCodec; an empty body
// with none returns zero T. T is decoded through a *T, as
// DecodeResponse would: a JSON null leaves a pointer T nil, and a body the
// codec cannot decode is a [*DecodeError]. HEAD, 204 and 205
// responses return zero T without decoding, even when their headers include
// a Content-Type.
//
// Whatever the outcome, Do has read the body, up to WithMaxResponseBytes, and
// closed it, so a caller may drop the response. resp.Body replays what was
// read, and closing it is a no-op. After a larger body or a failed read the
// replay ends in the same error Do returned: ErrResponseTooLarge or the read's
// own. To stream a body, or to read one of any size, use client.Do.
//
//	req, _ := http.NewRequest("POST", url, nil)
//	httpx.EncodeRequest(req, msgpack.Codec, body)
//	user, resp, err := httpx.Do[User](client, req)
func Do[T any](client *http.Client, req *http.Request, opts ...DecodeOption) (T, *http.Response, error) {
	var zero T
	cfg, err := newDecodeConfig(opts)
	if err != nil {
		httpbody.CloseRequestBody(req)
		return zero, nil, err
	}
	sent := withAccept(req, &cfg)
	resp, body, err := cfg.exchange(client, sent)
	if err != nil {
		return zero, resp, err
	}
	if !isSuccess(resp.StatusCode) {
		return zero, resp, nil // Accepted: the caller interprets it.
	}
	// These successful responses carry no representation. Content-Type
	// can still describe the corresponding resource, especially for HEAD.
	if req.Method == http.MethodHead || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusResetContent {
		return zero, resp, nil
	}

	contentType := resp.Header.Get("Content-Type")
	if contentType == "" {
		if len(body.data) == 0 {
			return zero, resp, body.err // Nothing to decode, or nothing that arrived.
		}
		err = fmt.Errorf("%w: the response has a body and no Content-Type", ErrNoCodec)
		return zero, resp, err
	}
	mediaType, err := semantics.MediaTypeKey(contentType)
	if err != nil {
		err = fmt.Errorf("%w: Content-Type %q: %w", ErrNoCodec, contentType, err)
		return zero, resp, err
	}
	codec, ok := cfg.codecFor(mediaType)
	if !ok {
		err = fmt.Errorf("%w: %s", ErrNoCodec, mediaType)
		return zero, resp, err
	}
	if body.err != nil {
		return zero, resp, body.err
	}
	result, err := decodeInto[T](codec, body.data)
	if err != nil {
		err = newDecodeError(resp.StatusCode, mediaType, err)
		return zero, resp, err
	}
	return result, resp, nil
}

// exchange sends req and receives the whole response, so the caller of a
// helper has no body to close. A status the call does not accept is a
// *StatusError, returned with the response.
func (c *decodeConfig) exchange(client *http.Client, req *http.Request) (*http.Response, receivedBody, error) {
	if req.Method == MethodQuery && client.CheckRedirect == nil {
		// Keep a caller-owned client safe for concurrent reuse.
		client = &http.Client{Transport: client.Transport, Jar: client.Jar, Timeout: client.Timeout, CheckRedirect: CheckQueryRedirect}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, receivedBody{}, err
	}
	body := receiveBody(resp, c.maxBytes)
	if !c.accepts(resp.StatusCode) {
		statusErr := c.statusError(req, resp, body)
		return resp, body, statusErr
	}
	return resp, body, nil
}

// doWithBody creates a request with an encoded body and calls Do[T].
func doWithBody[T any](ctx context.Context, client *http.Client, method, url string, body any, opts []DecodeOption) (T, *http.Response, error) {
	var zero T
	encoded, err := encodeBody(method, body)
	if err != nil {
		return zero, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, encoded.content())
	if err != nil {
		return zero, nil, err
	}
	if encoded.contentType != "" {
		req.Header.Set("Content-Type", encoded.contentType)
	}
	v, response, err := Do[T](client, req, opts...)
	return v, response, err
}

// withAccept returns the request Do sends: req itself when it names an
// Accept or there is none to add, otherwise a copy carrying the helper's.
// Writing it into req would make a later call on the same request take it
// for the caller's own preference.
func withAccept(req *http.Request, cfg *decodeConfig) *http.Request {
	header := req.Header.Get("Accept")
	if header != "" {
		return req
	}
	accept := cfg.accept()
	if accept == "" {
		return req
	}
	sent := req.WithContext(req.Context())
	sent.Header = req.Header.Clone()
	if sent.Header == nil {
		sent.Header = make(http.Header, 1)
	}
	sent.Header.Set("Accept", accept)
	return sent
}

// Body is a request body that [Post], [Put] and [Patch] send unencoded, with
// its media type as Content-Type. Make one with [NewBody] or [NewFormBody].
type Body struct {
	contentType string
	reader      io.Reader
	// encoded is the content when reader is nil. Each request reads it afresh.
	encoded []byte
}

// NewBody returns a body that [Post], [Put] and [Patch] send as reader's
// bytes, with Content-Type set to contentType; an empty contentType sends
// none. A nil *Body sends no body. As with [http.NewRequest], a
// *bytes.Buffer, *bytes.Reader or *strings.Reader replays on a retry or a
// 307/308 redirect; a retry replays any other reader only up to the retry
// layer's [retry.WithMaxReplayBytes].
//
//	result, resp, err := httpx.Post[Import](ctx, client, url, httpx.NewBody("text/csv", file))
func NewBody(contentType string, reader io.Reader) Body {
	body := Body{contentType: contentType, reader: reader}
	return body
}

// NewFormBody returns a body that [Post], [Put] and [Patch] send as an
// application/x-www-form-urlencoded form, its keys sorted. It encodes values
// now, so later changes to them do not reach it, and one Body can be sent any
// number of times. It replays on a retry or a 307/308 redirect.
//
//	token, resp, err := httpx.Post[Token](ctx, client, url, httpx.NewFormBody(form))
func NewFormBody(values url.Values) Body {
	form := values.Encode()
	body := Body{contentType: ContentTypeFormURL, encoded: []byte(form)}
	return body
}

// content returns the reader a request sends. It is one http.NewRequest can
// rewind unless it is the caller's own.
func (b Body) content() io.Reader {
	if b.reader != nil {
		return b.reader
	}
	content := bytes.NewReader(b.encoded)
	return content
}

// encodeBody returns what a typed helper sends for body, as [Post] documents.
// QUERY content is JSON unless its type says otherwise, so there a reader's
// bytes are taken as encoded JSON.
func encodeBody(method string, body any) (Body, error) {
	if isNilPointer(body) {
		return Body{}, nil
	}
	readerType := ""
	if method == MethodQuery {
		readerType = ContentTypeJSON
	}
	switch v := body.(type) {
	case nil:
		return Body{}, nil
	case Body:
		return v, nil
	case *Body:
		return *v, nil
	case url.Values:
		form := NewFormBody(v)
		return form, nil
	case []byte:
		// Nothing says what the bytes are, and JSON would send them as base64.
		err := cfgerr.Invalid("a []byte body has no media type: send it with NewBody(contentType, bytes.NewReader(b)), or encoded JSON as json.RawMessage")
		return Body{}, err
	case io.Reader:
		content := NewBody(readerType, v)
		return content, nil
	default:
		// The codec's own value, as builtinCodec returns it: assigning to JSON
		// changes no call.
		codec := jsonCodec{}
		data, err := codec.Encode(v)
		if err != nil {
			return Body{}, err
		}
		contentType := codec.ContentType()
		content := Body{contentType: contentType, encoded: data}
		return content, nil
	}
}

// isNilPointer reports whether value is a nil pointer in a non-nil interface.
func isNilPointer(value any) bool {
	reflected := reflect.ValueOf(value)
	kind := reflected.Kind()
	nilPointer := kind == reflect.Pointer && reflected.IsNil()
	return nilPointer
}
