package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// MethodQuery is the safe, idempotent HTTP QUERY method (RFC 10008).
const MethodQuery = "QUERY"

// Query sends a JSON query and decodes the response as [Do] does. A reader
// supplies already encoded JSON. For other media types use [Do] with a
// request carrying the appropriate Content-Type.
func Query[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	if isNil(body) {
		var zero T
		err := invalidConfig("QUERY requires a body")
		return zero, nil, err
	}
	value, resp, err := doWithBody[T](ctx, client, MethodQuery, url, body, opts)
	return value, resp, err
}

// CheckQueryRedirect is the CheckRedirect policy used by httpx clients.
// It preserves the ten-request limit and follows QUERY with its content
// only within the same origin and authority. A 303 selects GET. A redirect
// that cannot safely replay the query returns the original response.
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

	origin := OriginOf(prev.URL)
	target := OriginOf(req.URL)
	authority := requestAuthorityOrigin(prev)
	nextAuthority := requestAuthorityOrigin(req)
	if origin.IsZero() || origin != target || authority.IsZero() || authority != nextAuthority || len(prev.Trailer) != 0 {
		closeRequestBody(req)
		return http.ErrUseLastResponse
	}

	// net/http rewrites 301 and 302 to GET and drops content for the
	// rest of the chain, including any later 307 or 308.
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

// net/http drops these representation fields when it rewrites a redirect.
// They also distinguish queries with identical content (RFC 10008 §2.7).
func queryContentHeaders() [4]string {
	names := [4]string{"Content-Type", "Content-Encoding", "Content-Language", "Content-Location"}
	return names
}
