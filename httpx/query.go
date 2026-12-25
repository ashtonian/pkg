package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// MethodQuery is the safe, idempotent HTTP QUERY method (RFC 10008).
const MethodQuery = methodQuery

// Query sends a QUERY request with a JSON body and decodes the response with
// [Do]. It treats body as [Post] does, but requires one, and sends a reader as
// application/json: it must hold encoded JSON.
func Query[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	if isNil(body) {
		var zero T
		err := invalidConfig("QUERY requires a body")
		return zero, nil, err
	}
	value, resp, err := doWithBody[T](ctx, client, MethodQuery, url, body, opts)
	return value, resp, err
}

// CheckQueryRedirect replays QUERY only within the same origin and authority.
// A 303 selects GET. Unreplayable requests keep the redirect response.
func CheckQueryRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		closeRequestBody(req)
		err := errors.New("stopped after 10 redirects")
		return err
	}
	if len(via) == 0 {
		return nil
	}
	prev := via[len(via)-1]
	if prev.Method != MethodQuery || req.Response.StatusCode == http.StatusSeeOther {
		return nil
	}

	previous := OriginOf(prev.URL)
	target := OriginOf(req.URL)
	authority := requestAuthorityOrigin(prev)
	nextAuthority := requestAuthorityOrigin(req)
	if previous.IsZero() || previous != target || authority.IsZero() || authority != nextAuthority || prev.Trailer != nil {
		closeRequestBody(req)
		return http.ErrUseLastResponse
	}

	// Before Go 1.28, net/http drops the body after a 301 or 302, and on any 307
	// or 308 that follows. From Go 1.28 it has set the body by now.
	if req.Body == nil && prev.Body != nil && prev.Body != http.NoBody {
		if prev.GetBody == nil {
			return http.ErrUseLastResponse
		}
		body, err := prev.GetBody()
		if err != nil {
			err = fmt.Errorf("replaying QUERY redirect: %w", err)
			return err
		}
		if body == nil || body == http.NoBody {
			return http.ErrUseLastResponse
		}
		req.Body = body
		req.GetBody = prev.GetBody
		req.ContentLength = prev.ContentLength
	}
	req.Method = MethodQuery
	for _, name := range queryContentHeaders() {
		values := headerValuesFold(req.Header, name)
		if len(values) != 0 {
			continue
		}
		values = headerValuesFold(prev.Header, name)
		if len(values) != 0 {
			req.Header[name] = values
		}
	}
	return nil
}

// Redirects and cache keys must preserve the same representation fields.
func queryContentHeaders() [4]string {
	names := [4]string{"Content-Type", "Content-Encoding", "Content-Language", "Content-Location"}
	return names
}
