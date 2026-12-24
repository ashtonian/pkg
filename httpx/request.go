package httpx

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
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
// The body is encoded using the JSON codec by default. Pass nil for no body.
// A [Body] from [NewBody] is sent as is, with its media type. Any other
// [io.Reader] is sent as is without a Content-Type.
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
// DecodeResponse would: a JSON null leaves a pointer T nil. HEAD, 204 and 205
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
		closeRequestBody(req)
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
	mediaType, err := mediaTypeKey(contentType)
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

// Body is a request body that [Post], [Put] and [Patch] send unencoded, with
// its media type as Content-Type. Make one with [NewBody].
type Body struct {
	reader      io.Reader
	contentType string
}

// NewBody returns a body that [Post], [Put] and [Patch] send as reader's
// bytes, with Content-Type set to contentType; an empty contentType sends
// none. A nil *Body sends no body. As with [http.NewRequest], a
// *bytes.Buffer, *bytes.Reader or *strings.Reader replays on a retry or a
// 307/308 redirect; a retry replays any other reader only up to the retry
// layer's [WithMaxReplayBytes].
//
//	result, resp, err := httpx.Post[Import](ctx, client, url, httpx.NewBody("text/csv", file))
func NewBody(contentType string, reader io.Reader) Body {
	body := Body{reader: reader, contentType: contentType}
	return body
}

// doWithBody creates a request with an encoded body and calls Do[T].
func doWithBody[T any](ctx context.Context, client *http.Client, method, url string, body any, opts []DecodeOption) (T, *http.Response, error) {
	var zero T

	var reqBody io.Reader
	var contentType string

	switch v := body.(type) {
	case nil:
		// No body.
	case Body:
		reqBody = v.reader
		contentType = v.contentType
	case *Body:
		if v == nil {
			break // As a nil body.
		}
		reqBody = v.reader
		contentType = v.contentType
	case io.Reader:
		reqBody = v
		if method == MethodQuery {
			contentType = ContentTypeJSON
		}
	default:
		// Encode with JSON codec.
		data, err := JSON.Encode(body)
		if err != nil {
			return zero, nil, err
		}
		reqBody = bytes.NewReader(data)
		contentType = JSON.ContentType()
	}

	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return zero, nil, err
	}

	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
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
