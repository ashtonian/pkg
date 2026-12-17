package quarryclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/quarry/client"
)

// Config is where a quarry server's API is and how much of it a call reads.
// Its tags are the ones github.com/ashtonian/pkg/config reads, so an
// application loads it with the rest of its configuration (and Kong flags
// through config/kongprovider). A zero member is its default, the value
// its default tag gives the loader, so a Config built in code needs only
// BaseURL.
type Config struct {
	BaseURL          string `koanf:"base_url" validate:"required,url" desc:"The quarry server's API: an http or https origin and path prefix (https://api.example.com/api), with no query, fragment or credentials; every collection's path is below it"`
	SchemaPrefix     string `koanf:"schema_prefix" desc:"Path below base_url of the schema routes ({prefix}/schemas/{name}, {prefix}/schemas); empty, they are beside the collections"`
	MaxURLLength     int    `koanf:"max_url_length" default:"0" validate:"gte=0" desc:"Longest list URL, in bytes, sent as a GET; a longer list is sent as a JSON body by list_body_method. 0 sends every list as a GET"`
	ListBodyMethod   string `koanf:"list_body_method" default:"POST" validate:"omitempty,oneof=POST QUERY" desc:"Method of a list past max_url_length: POST, to {collection}/query, or QUERY (RFC 10008), to the collection itself, which every proxy on the way must pass"`
	MaxResponseBytes int64  `koanf:"max_response_bytes" default:"10485760" validate:"gte=0" desc:"Largest answer body a call reads, error bodies included; 0 is httpx.DefaultMaxResponseBytes (10 MiB)"`
}

// API is a quarry server's API as a client reaches it: the base URL every
// collection is below and the *http.Client every request goes through. It
// is safe for concurrent use, as the *http.Client is.
type API struct {
	http *http.Client
	// base is Config.BaseURL without a trailing slash, and schemaPrefix
	// Config.SchemaPrefix without slashes at either end.
	base           string
	schemaPrefix   string
	maxURLLength   int
	listBodyMethod string
	maxBytes       int64
}

// NewAPI is the API cfg describes, reached through httpClient. Build the
// client with httpx (httpx.NewClient: WithAuth, WithRetry, WithTimeout):
// its transports carry authentication, token refresh, retries and
// deadlines, and this package adds none of its own. A call's context
// bounds the call as well.
func NewAPI(cfg Config, httpClient *http.Client) (*API, error) {
	if httpClient == nil {
		err := errors.New("resource: an API needs the *http.Client its requests go through")
		return nil, err
	}
	base, err := baseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	prefix, err := pathBelow(cfg.SchemaPrefix)
	if err != nil {
		err = fmt.Errorf("resource: schema prefix %q: %w", cfg.SchemaPrefix, err)
		return nil, err
	}
	if cfg.MaxURLLength < 0 {
		err = fmt.Errorf("resource: max URL length %d is negative; 0 sends every list as a GET", cfg.MaxURLLength)
		return nil, err
	}
	listBodyMethod := cfg.ListBodyMethod
	switch listBodyMethod {
	case "":
		listBodyMethod = http.MethodPost
	case http.MethodPost, httpx.MethodQuery:
	default:
		err = fmt.Errorf("resource: list body method %q is neither POST nor QUERY", cfg.ListBodyMethod)
		return nil, err
	}
	if cfg.MaxResponseBytes < 0 {
		err = fmt.Errorf("resource: max response bytes %d is negative; 0 is the default", cfg.MaxResponseBytes)
		return nil, err
	}
	maxBytes := cfg.MaxResponseBytes
	if maxBytes == 0 {
		maxBytes = httpx.DefaultMaxResponseBytes
	}
	api := &API{http: httpClient, base: base, schemaPrefix: prefix, maxURLLength: cfg.MaxURLLength, listBodyMethod: listBodyMethod, maxBytes: maxBytes}
	return api, nil
}

// baseURL is text, an absolute http or https URL, without its trailing
// slashes. Credentials in it would travel in every error message that names
// a URL, so they go through the client's transport instead.
func baseURL(text string) (string, error) {
	u, err := url.Parse(text)
	if err != nil {
		err = fmt.Errorf("resource: base URL: %w", err)
		return "", err
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		err = fmt.Errorf("resource: base URL %q is not an http or https URL", text)
		return "", err
	case u.Host == "":
		err = fmt.Errorf("resource: base URL %q names no host", text)
		return "", err
	case u.User != nil:
		err = errors.New("resource: the base URL carries credentials; send them through the *http.Client's transport (httpx.WithAuth)")
		return "", err
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(text, "#"):
		err = fmt.Errorf("resource: base URL %q carries a query or fragment", text)
		return "", err
	}
	trimRight := strings.TrimRight(text, "/")
	return trimRight, nil
}

// pathBelow is a path below the base URL, as escaped path text, without the
// slashes at either end. A query or fragment would change the URL's
// structure, and a "." or ".." segment, spelt with dots or their escape
// (%2e), its target: URL parsing in a proxy, a server's router or a
// browser resolves either. A control character, which URL parsing
// refuses, would fail every request at the transport instead of here. The
// TypeScript SDK refuses the same paths, and both are held to quarry's
// testdata/request_paths.json.
func pathBelow(p string) (string, error) {
	trimmed := strings.Trim(p, "/")
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsAny(trimmed, "?#") {
		err := errors.New("a path holds no query or fragment")
		return "", err
	}
	control := strings.IndexFunc(trimmed, isControl)
	if control >= 0 {
		err := fmt.Errorf("a path holds no control character, and byte %d is %q; escape it", control, trimmed[control])
		return "", err
	}
	for segment := range strings.SplitSeq(trimmed, "/") {
		if segment == "" {
			err := errors.New("a path has no empty segment")
			return "", err
		}
		unescaped, err := url.PathUnescape(segment)
		if err != nil {
			err = fmt.Errorf("segment %q: %w", segment, err)
			return "", err
		}
		if unescaped == "." || unescaped == ".." {
			err = fmt.Errorf("a path has no %q segment", segment)
			return "", err
		}
	}
	return trimmed, nil
}

// isControl reports the characters net/url refuses in a URL: the ASCII
// control characters.
func isControl(r rune) bool {
	ok := r < 0x20 || r == 0x7f
	return ok
}

// joinURL joins base and the paths below it with one slash each, leaving
// out the empty ones.
func joinURL(base string, paths ...string) string {
	var b strings.Builder
	b.WriteString(base)
	for _, p := range paths {
		if p != "" {
			b.WriteByte('/')
			b.WriteString(p)
		}
	}
	bString := b.String()
	return bString
}

// withQuery is target with q as its query string, if q has any parameter.
func withQuery(target string, q url.Values) string {
	encoded := q.Encode()
	if encoded == "" {
		return target
	}
	s := target + "?" + encoded
	return s
}

const (
	jsonMediaType      = "application/json"
	jsonPatchMediaType = "application/json-patch+json"
	// acceptMediaTypes are the answers a call reads: JSON, and an RFC 9457
	// problem document for a refused request.
	acceptMediaTypes = jsonMediaType + ", " + client.ProblemMediaType
	// discardBytes bounds what a call that reads no answer drains before
	// closing it: enough for the connection to be reused after a typical
	// answer, too little for an unexpected stream to hold the call.
	discardBytes = 64 << 10
)

// request is one request a call sends.
type request struct {
	method string
	// url is the whole URL, its query included.
	url         string
	body        []byte
	contentType string
	// header holds the fields a Call adds beside Accept and Content-Type.
	header http.Header
	// replaySafe declares the request safe for httpx's RetryTransport to
	// send again whatever its method (httpx.WithReplaySafe): a read sent
	// as a POST.
	replaySafe bool
}

// path is the request's URL without its query, as errors name it: a query
// holds filter and search text.
func (r request) path() string {
	path, _, _ := strings.Cut(r.url, "?")
	return path
}

// failed is err, which building or sending r returned, named by r's method
// and path. A *url.Error repeats the whole URL, query and all, which holds
// filter and search text, so the error it wraps stands in for it.
func (r request) failed(err error) error {
	urlErr, ok := errors.AsType[*url.Error](err)
	if ok {
		err = urlErr.Err
	}
	err = fmt.Errorf("resource: %s %s: %w", r.method, r.path(), err)
	return err
}

// unread is a 2xx answer to r that the call cannot read.
func (r request) unread(status int, reason string, err error) error {
	unread := &ResponseError{Method: r.method, URL: r.path(), Status: status, Reason: reason, Err: err}
	return unread
}

// sender is the client r goes through: a.http, with httpx's QUERY redirect
// policy for a QUERY when the caller set none. net/http's own sends a QUERY
// on after a 301 or 302 as a GET without its body, which lists every row.
func (a *API) sender(r request) *http.Client {
	if r.method != httpx.MethodQuery || a.http.CheckRedirect != nil {
		return a.http
	}
	// A copy: the caller's client may be in use elsewhere.
	following := *a.http
	following.CheckRedirect = httpx.CheckQueryRedirect
	sender := &following
	return sender
}

// droppedQuery is the status of the redirect after which net/http sent a
// QUERY on as a GET without its body, under a policy that allowed it; 0 when
// none did. A 303 asks for that GET, of a result the server names.
func droppedQuery(resp *http.Response) int {
	for req := resp.Request; req != nil && req.Response != nil; req = req.Response.Request {
		from := req.Response
		if from.Request == nil {
			return 0
		}
		dropped := from.Request.Method == httpx.MethodQuery && req.Method != httpx.MethodQuery
		if dropped && from.StatusCode != http.StatusSeeOther {
			return from.StatusCode
		}
	}
	return 0
}

// call sends r and reads its answer, returning its header. A 2xx body
// decodes into out once shape, if any, accepts it; out nil reads no body.
// Any other status is the *client.Error its body holds.
func (a *API) call(ctx context.Context, r request, out any, shape shape) (http.Header, error) {
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	reqCtx := ctx
	if r.replaySafe {
		reqCtx = httpx.WithReplaySafe(ctx)
	}
	req, err := http.NewRequestWithContext(reqCtx, r.method, r.url, body)
	if err != nil {
		err = r.failed(err)
		return nil, err
	}
	for name, values := range r.header {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	req.Header.Set("Accept", acceptMediaTypes)
	if r.body != nil {
		req.Header.Set("Content-Type", r.contentType)
	}
	sender := a.sender(r)
	resp, err := sender.Do(req)
	if err != nil {
		err = r.failed(err)
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		err = a.refused(r, resp)
		return nil, err
	}
	redirect := droppedQuery(resp)
	if redirect != 0 {
		httpx.DrainAndClose(ctx, resp.Body, discardBytes)
		reason := fmt.Sprintf("a %d redirect was followed as a GET without the QUERY's body, so this answers another request; let the client's CheckRedirect call httpx.CheckQueryRedirect", redirect)
		err = r.unread(resp.StatusCode, reason, nil)
		return nil, err
	}
	if out == nil {
		httpx.DrainAndClose(ctx, resp.Body, discardBytes)
		return resp.Header, nil
	}
	data, err := httpx.ReadAtMost(resp.Body, a.maxBytes)
	err = errors.Join(err, resp.Body.Close())
	if err != nil {
		err = r.unread(resp.StatusCode, "reading the answer", err)
		return nil, err
	}
	err = decodeAnswer(r, resp, data, out, shape)
	if err != nil {
		return nil, err
	}
	return resp.Header, nil
}

// decodeAnswer decodes a 2xx answer's body into out.
func decodeAnswer(r request, resp *http.Response, data []byte, out any, shape shape) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		err := r.unread(resp.StatusCode, "the answer has no body", nil)
		return err
	}
	if shape != nil {
		lacks, err := shape(data)
		if err != nil {
			err = r.unread(resp.StatusCode, notJSON(resp, err), err)
			return err
		}
		if lacks != "" {
			err = r.unread(resp.StatusCode, lacks, nil)
			return err
		}
	}
	err := client.Unmarshal(data, out)
	if err != nil {
		err = r.unread(resp.StatusCode, notJSON(resp, err), err)
		return err
	}
	return nil
}

// notJSON is the reason a body failed to decode: no JSON at all, when the
// error is a syntax error, else a JSON value of another shape.
func notJSON(resp *http.Response, err error) string {
	_, syntax := errors.AsType[*json.SyntaxError](err)
	if syntax {
		s := fmt.Sprintf("the body is not JSON (Content-Type %q)", resp.Header.Get("Content-Type"))
		return s
	}
	return "decoding the answer"
}

// refused is the *client.Error a non-2xx answer's body holds: quarry's
// error body or an RFC 9457 problem document. A body past the bound, or one
// that fails to read, leaves the status alone.
func (a *API) refused(r request, resp *http.Response) error {
	data, readErr := httpx.ReadAtMost(resp.Body, a.maxBytes)
	readErr = errors.Join(readErr, resp.Body.Close())
	answer := client.DecodeErrorResponse(client.ErrorResponse{
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		URL:         answeredURL(r, resp),
		Body:        data,
	})
	if readErr != nil {
		err := fmt.Errorf("resource: %s %s: %w (reading its body: %w)", r.method, r.path(), answer, readErr)
		return err
	}
	err := fmt.Errorf("resource: %s %s: %w", r.method, r.path(), answer)
	return err
}

// answeredURL is the URL resp answered, the last of any redirects, which a
// problem's relative URIs resolve against (client.ErrorResponse.URL).
func answeredURL(r request, resp *http.Response) string {
	if resp.Request == nil || resp.Request.URL == nil {
		path := r.path()
		return path
	}
	text := resp.Request.URL.String()
	return text
}

// Schemas is the schema document of every resource the server registers,
// from {BaseURL}/{SchemaPrefix}/schemas. A document in a format version
// this module's client package does not read fails the call with a
// *client.SchemaVersionError (errors.As).
func (a *API) Schemas(ctx context.Context) (client.SchemaList, error) {
	var list client.SchemaList
	r := request{method: http.MethodGet, url: joinURL(a.base, a.schemaPrefix, "schemas")}
	_, err := a.call(ctx, r, &list, schemaListShape)
	if err != nil {
		return client.SchemaList{}, err
	}
	return list, nil
}

// Call is a request a Client has no method for: a create, a get, a
// replace, a delete or a restore of quarry's routes, or a route the
// application serves beside them.
type Call struct {
	// Path is below the call's target (the base URL, a collection or a row),
	// sent as given: escape a dynamic segment of it with url.PathEscape,
	// which leaves "." and ".." as they are. Slashes at either end are
	// ignored; a query, a fragment, an empty segment and a "." or ".."
	// segment, spelt with dots or escaped (%2e), are refused.
	Path string
	// Query is the request's query string.
	Query url.Values
	// Header holds the request's header fields beside the two the call
	// sets, Accept and Content-Type, which it refuses: an If-Match, a
	// Prefer.
	Header http.Header
	// Body is encoded with encoding/json and sent as application/json; nil
	// sends no body.
	Body any
}

// ErrCallHeader is a Call whose Header sets a field the call sets itself.
var ErrCallHeader = errors.New("resource: a call sets Accept and Content-Type itself")

// Do sends method to call.Path below the base URL, through the client's
// transport, and decodes a 2xx JSON answer into out, a pointer as
// json.Unmarshal takes; out nil takes any 2xx and reads no body. A 2xx
// without a JSON body, a 204 included, when out is not nil is a
// *ResponseError, and any other status the *client.Error its body holds.
func (a *API) Do(ctx context.Context, method string, call Call, out any) error {
	err := a.do(ctx, method, a.base, call, out)
	return err
}

// do is Do below target.
func (a *API) do(ctx context.Context, method, target string, call Call, out any) error {
	if method == "" {
		err := errors.New("resource: a call names its HTTP method")
		return err
	}
	below, err := pathBelow(call.Path)
	if err != nil {
		err = fmt.Errorf("resource: %s %s: path %q: %w", method, target, call.Path, err)
		return err
	}
	r := request{method: method, url: withQuery(joinURL(target, below), call.Query), header: call.Header}
	for name := range call.Header {
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "Accept" || canonical == "Content-Type" {
			err = fmt.Errorf("resource: %s %s: header %s: %w", method, target, canonical, ErrCallHeader)
			return err
		}
	}
	if call.Body != nil {
		r.body, err = json.Marshal(call.Body)
		if err != nil {
			err = fmt.Errorf("resource: %s %s: encoding the body: %w", r.method, r.path(), err)
			return err
		}
		r.contentType = jsonMediaType
	}
	_, err = a.call(ctx, r, out, nil)
	return err
}
