package httpx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
	"github.com/ashtonian/pkg/httpx/origin"
)

// QueryMediaRange holds an Accept-Query range with lowercase media type and parameter names.
type QueryMediaRange struct {
	MediaType string
	Params    map[string]string
}

// ErrInvalidAcceptQuery indicates a malformed Accept-Query list.
var ErrInvalidAcceptQuery = errors.New("httpx: invalid Accept-Query")

// ParseAcceptQuery parses all field lines as one list (RFC 10008 §3).
// An absent field returns nil, nil. One invalid item rejects the list.
func ParseAcceptQuery(h http.Header) ([]QueryMediaRange, error) {
	lines := semantics.HeaderValuesFold(h, "Accept-Query")
	raw := strings.Join(lines, ", ")
	raw = strings.TrimLeft(raw, " ")
	var ranges []QueryMediaRange
	for raw != "" {
		item, rest, ok := parseQueryRange(raw)
		if !ok {
			return nil, ErrInvalidAcceptQuery
		}
		ranges = append(ranges, item)
		raw = strings.TrimLeft(rest, " \t")
		if raw == "" {
			break
		}
		raw, ok = strings.CutPrefix(raw, ",")
		raw = strings.TrimLeft(raw, " \t")
		if !ok || raw == "" {
			return nil, ErrInvalidAcceptQuery
		}
	}
	return ranges, nil
}

// Accept-Query allows only Structured Field tokens and strings (RFC 9651).
var (
	queryFieldValue = regexp.MustCompile(`^(?:[A-Za-z*][A-Za-z0-9!#$%&'*+.^_~|:/\x60-]*|"(?:[\x20-\x21\x23-\x5b\x5d-\x7e]|\\["\\])*")`)
	queryParamKey   = regexp.MustCompile(`^[a-z*][a-z0-9_.*-]*`)
)

func parseQueryRange(raw string) (QueryMediaRange, string, bool) {
	value, rest, ok := queryStringOrToken(raw)
	if !ok {
		return QueryMediaRange{}, "", false
	}
	media, err := semantics.MediaTypeKey(value)
	if err != nil || !strings.EqualFold(media, value) {
		return QueryMediaRange{}, "", false
	}
	kind, subtype, _ := strings.Cut(media, "/")
	if media != "*/*" && (strings.Contains(kind, "*") || (subtype != "*" && strings.Contains(subtype, "*"))) {
		return QueryMediaRange{}, "", false
	}

	item := QueryMediaRange{MediaType: media}
	for strings.HasPrefix(rest, ";") {
		rest = strings.TrimLeft(rest[1:], " ")
		name := queryParamKey.FindString(rest)
		if name == "" {
			return QueryMediaRange{}, "", false
		}
		rest, ok = strings.CutPrefix(rest[len(name):], "=")
		if !ok {
			return QueryMediaRange{}, "", false
		}
		value, rest, ok = queryStringOrToken(rest)
		if !ok {
			return QueryMediaRange{}, "", false
		}
		if item.Params == nil {
			item.Params = make(map[string]string)
		}
		item.Params[name] = value
	}
	return item, rest, true
}

func queryStringOrToken(raw string) (string, string, bool) {
	match := queryFieldValue.FindString(raw)
	if match == "" {
		return "", "", false
	}
	rest := raw[len(match):]
	if match[0] != '"' {
		return match, rest, true
	}
	value, err := strconv.Unquote(match)
	ok := err == nil
	return value, rest, ok
}

// MethodQuery is the safe, idempotent HTTP QUERY method (RFC 10008).
const MethodQuery = semantics.MethodQuery

// Query sends a QUERY request with a JSON body and decodes the response with
// [Do]. It treats body as [Post] does, but requires one, and sends a reader as
// application/json: it must hold encoded JSON.
func Query[T any](ctx context.Context, client *http.Client, url string, body any, opts ...DecodeOption) (T, *http.Response, error) {
	if cfgerr.IsNil(body) {
		var zero T
		err := cfgerr.Invalid("QUERY requires a body")
		return zero, nil, err
	}
	value, resp, err := doWithBody[T](ctx, client, MethodQuery, url, body, opts)
	return value, resp, err
}

// CheckQueryRedirect replays QUERY only within the same origin and authority.
// A 303 selects GET. Unreplayable requests keep the redirect response.
func CheckQueryRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		httpbody.CloseRequestBody(req)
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

	previous := origin.Of(prev.URL)
	target := origin.Of(req.URL)
	authority := origin.OfRequest(prev)
	nextAuthority := origin.OfRequest(req)
	if previous.IsZero() || previous != target || authority.IsZero() || authority != nextAuthority || prev.Trailer != nil {
		httpbody.CloseRequestBody(req)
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
	for _, name := range semantics.QueryContentHeaders() {
		values := semantics.HeaderValuesFold(req.Header, name)
		if len(values) != 0 {
			continue
		}
		values = semantics.HeaderValuesFold(prev.Header, name)
		if len(values) != 0 {
			req.Header[name] = slices.Clone(values)
		}
	}
	return nil
}
