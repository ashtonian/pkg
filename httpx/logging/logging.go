// Package logging records each request and response through a [Hook], with
// credentials redacted.
//
// [New] wraps a transport. The hook receives detached snapshots, never the
// live request or response: no bodies, and every header value and query
// parameter that holds a credential by its name replaced with [Redacted].
// [NewSlogHook] writes them to a [slog.Logger], and a [StructuredHook] hands
// each to a function as an [Entry].
package logging

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/credname"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
)

// Redacted replaces the value of every sensitive header and query parameter
// in the snapshots a Transport hands to its hook.
const Redacted = credname.Redacted

// Transport reports each request and response to a Hook.
//
// The hook never sees the live request or response: it receives detached
// snapshots built from an allowlist of fields — method, URL, protocol,
// header, host, length and transfer coding, and the request context — with
// no body, no redirect response and no TLS state. Sensitive header values and
// credential query parameters are replaced with [Redacted]; URL userinfo and
// fragments are removed, from the request URL and from the URLs in headers
// (Referer, Location, Content-Location, Link, Refresh) alike; and an error is
// reported with every such URL in its text redacted. The hook's error is
// detached from the original cause, which only the caller receives.
//
// A header or query parameter is a credential's when one of the words of its
// name is: X-Vault-Token by token, clientSecret by secret. Whole words count,
// so monkey is no key. The rule leans towards redacting, since a value wrongly
// hidden costs a debugging session and one wrongly shown costs a credential;
// docs/observability.md lists the words. Redaction is always on.
// WithSensitiveHeaders and WithSensitiveQueryParams add names the rule misses;
// WithLoggedHeaders and WithLoggedQueryParams show ordinary names it hides;
// WithURLRedactor supplies an application policy for private URL paths.
//
// The error the caller receives is net/http's, and an http.Client's *url.Error
// prints the request URL with its query string: log the hook's record of the
// failure rather than that error.
//
// The guarantee covers what this transport hands its Hook. Hooks of
// other transports — metrics.Hook, retry.Hook, the cache's hook — receive the
// live request, because they act on it rather than record it; do not log
// from them.
type Transport struct {
	base           http.RoundTripper
	hook           Hook
	headers        map[string]struct{} // canonical keys always redacted
	loggedHeaders  map[string]struct{} // canonical keys the word rule leaves alone
	params         map[string]struct{} // lower-case names always redacted
	loggedParams   map[string]struct{} // lower-case names the word rule leaves alone
	urlRedactor    func(url.URL) (url.URL, error)
	urlRedactorSet bool

	credentialHeaders credname.HeaderMemo
	credentialParams  credname.NameMemo
}

// Option configures a Transport.
type Option func(*Transport)

// New creates a new logging transport. A nil hook logs
// nothing.
func New(base http.RoundTripper, hook Hook, opts ...Option) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("logging: base transport is nil")
		return nil, err
	}
	t := &Transport{
		base:          base,
		hook:          hookOrNoop(hook),
		headers:       make(map[string]struct{}, len(credname.Headers)),
		loggedHeaders: make(map[string]struct{}),
		params:        make(map[string]struct{}, len(credname.QueryParams)),
		loggedParams:  make(map[string]struct{}),
	}
	WithSensitiveHeaders(credname.Headers[:]...)(t)
	WithSensitiveQueryParams(credname.QueryParams[:]...)(t)
	for _, opt := range opts {
		opt(t)
	}
	if t.urlRedactorSet && t.urlRedactor == nil {
		err := cfgerr.Invalid("logging: URL redactor is nil")
		return nil, err
	}
	return t, nil
}

// WithURLRedactor applies a privacy policy to every observed URL, including
// those in headers and errors. It receives a detached value after
// built-in redaction, with RawPath cleared; edit Path to normalize private
// components. Built-in redaction is applied again to the result and RawPath
// is discarded, so an alternate escaped path cannot bypass the policy.
//
// An error, panic, opaque URL or invalid output redacts the entire observed
// URL. Policy errors are never formatted or returned to the caller. The
// wire request, response and original error are unchanged. The callback
// runs synchronously without a context and must be safe for concurrent use.
// This does not sanitize arbitrary non-URL error text.
func WithURLRedactor(redact func(url.URL) (url.URL, error)) Option {
	loggingOption := func(t *Transport) {
		t.urlRedactor, t.urlRedactorSet = redact, true
	}
	return loggingOption
}

// WithSensitiveHeaders redacts the named headers in addition to those whose
// name has a credential word (see Transport). Use it for a header whose
// name does not give it away, or whose words run together (X-AuthKey). Names
// are matched case-insensitively, and win over WithLoggedHeaders.
func WithSensitiveHeaders(names ...string) Option {
	loggingOption := func(t *Transport) {
		for _, n := range names {
			t.headers[http.CanonicalHeaderKey(n)] = struct{}{}
		}
	}
	return loggingOption
}

// WithLoggedHeaders shows the named headers although their name has a
// credential word: X-Cache-Key, say. Idempotency-Key and
// Access-Control-Allow-Credentials are shown by default. Names are matched
// case-insensitively. A header named by WithSensitiveHeaders stays redacted, as
// do Authorization, Cookie and the others that options cannot show, listed in
// docs/reference.md.
func WithLoggedHeaders(names ...string) Option {
	loggingOption := func(t *Transport) {
		for _, n := range names {
			t.loggedHeaders[http.CanonicalHeaderKey(n)] = struct{}{}
		}
	}
	return loggingOption
}

// WithSensitiveQueryParams redacts the named query parameters in addition to
// those whose name has a credential word (see Transport). Names are
// matched case-insensitively, and win over WithLoggedQueryParams.
func WithSensitiveQueryParams(names ...string) Option {
	loggingOption := func(t *Transport) {
		for _, n := range names {
			t.params[strings.ToLower(n)] = struct{}{}
		}
	}
	return loggingOption
}

// WithLoggedQueryParams shows the named query parameters although their name
// has a credential word: a pagination cursor named pageToken, say. Names are
// matched case-insensitively. A parameter named by WithSensitiveQueryParams
// stays redacted, as do access_token, code and the others that options cannot
// show, listed in docs/reference.md.
func WithLoggedQueryParams(names ...string) Option {
	loggingOption := func(t *Transport) {
		for _, n := range names {
			t.loggedParams[strings.ToLower(n)] = struct{}{}
		}
	}
	return loggingOption
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	var snap *http.Request
	if t.recordsRequest(ctx) {
		headers := t.recordsHeaders(ctx)
		snap = t.requestSnapshot(req, headers)
		t.hook.LogRequest(snap)
	}

	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	duration := time.Since(start)

	if !t.recordsResponse(ctx, resp, err) {
		return resp, err
	}
	// Asked again: the level can change while the request is under way.
	headers := t.recordsHeaders(ctx)
	if snap == nil {
		snap = t.requestSnapshot(req, headers)
	}
	respSnap := t.responseSnapshot(resp, snap, headers)
	if err != nil {
		safeErr := t.redactError(err, req.URL)
		t.hook.LogResponse(snap, respSnap, duration, safeErr)
		return resp, err
	}
	t.hook.LogResponse(snap, respSnap, duration, nil)
	return resp, nil
}

// recordsRequest reports whether the hook may record a request.
func (t *Transport) recordsRequest(ctx context.Context) bool {
	selective, ok := t.hook.(selectiveHook)
	if !ok {
		return true
	}
	records := selective.recordsRequest(ctx)
	return records
}

// recordsResponse reports whether the hook may record this outcome.
func (t *Transport) recordsResponse(ctx context.Context, resp *http.Response, err error) bool {
	selective, ok := t.hook.(selectiveHook)
	if !ok {
		return true
	}
	records := selective.recordsResponse(ctx, resp, err)
	return records
}

// recordsHeaders reports whether the hook may record headers.
func (t *Transport) recordsHeaders(ctx context.Context) bool {
	selective, ok := t.hook.(selectiveHook)
	if !ok {
		return true
	}
	records := selective.recordsHeaders(ctx)
	return records
}

// requestSnapshot is what the hook sees of req, without its headers unless
// they are recorded.
func (t *Transport) requestSnapshot(req *http.Request, headers bool) *http.Request {
	var header http.Header
	if headers {
		header = t.redactHeader(req.Header)
	}
	snap := &http.Request{
		Method:           req.Method,
		URL:              t.redactURL(req.URL),
		Proto:            req.Proto,
		ProtoMajor:       req.ProtoMajor,
		ProtoMinor:       req.ProtoMinor,
		Header:           header,
		Body:             http.NoBody,
		ContentLength:    req.ContentLength,
		TransferEncoding: append([]string(nil), req.TransferEncoding...),
		Host:             req.Host,
	}
	requestSnapshot := snap.WithContext(req.Context())
	return requestSnapshot
}

// responseSnapshot is what the hook sees of resp, without its headers unless
// they are recorded.
func (t *Transport) responseSnapshot(resp *http.Response, req *http.Request, headers bool) *http.Response {
	if resp == nil {
		return nil
	}
	var header http.Header
	if headers {
		header = t.redactHeader(resp.Header)
	}
	responseSnapshot := &http.Response{
		Status:           resp.Status,
		StatusCode:       resp.StatusCode,
		Proto:            resp.Proto,
		ProtoMajor:       resp.ProtoMajor,
		ProtoMinor:       resp.ProtoMinor,
		Header:           header,
		Body:             http.NoBody,
		ContentLength:    resp.ContentLength,
		TransferEncoding: append([]string(nil), resp.TransferEncoding...),
		Uncompressed:     resp.Uncompressed,
		Request:          req,
	}
	return responseSnapshot
}

func (t *Transport) redactHeader(h http.Header) http.Header {
	if h == nil {
		return nil
	}
	out := make(http.Header, len(h))
	for k, v := range h {
		ck := http.CanonicalHeaderKey(k)
		if t.redactsHeader(ck) {
			out[ck] = []string{Redacted}
			continue
		}
		redactURLs := t.headerURLRedactor(ck)
		if redactURLs != nil {
			out[ck] = make([]string, len(v))
			for i, raw := range v {
				out[ck][i] = redactURLs(raw)
			}
			continue
		}
		out[ck] = append([]string(nil), v...)
	}
	return out
}

func (t *Transport) redactsHeader(canonicalName string) bool {
	_, sensitive := t.headers[canonicalName]
	if sensitive {
		return true
	}
	_, logged := t.loggedHeaders[canonicalName]
	redacts := !logged && t.credentialHeaders.IsCredentialHeader(canonicalName)
	return redacts
}

func (t *Transport) redactsQueryParam(name string) bool {
	lower := strings.ToLower(name)
	_, sensitive := t.params[lower]
	if sensitive {
		return true
	}
	_, logged := t.loggedParams[lower]
	redacts := !logged && t.credentialParams.IsCredential(name) // the name's case tells its words apart
	return redacts
}

func (t *Transport) redactURLString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return Redacted
	}
	redactURLString := t.redactURL(u).String()
	return redactURLString
}

// redactError returns err for a hook: its text with every URL it names —
// the request URL, and any *url.Error's — in redacted form. The caller keeps
// the original error; the hook gets only text, so unwrapping or type assertions
// cannot recover credential-bearing fields from the original cause.
func (t *Transport) redactError(err error, reqURL *url.URL) error {
	msg := err.Error()
	replacements := make(map[string]string)
	replace := func(raw string) {
		if raw == "" {
			return
		}
		safe := t.redactURLString(raw)
		replacements[raw] = safe
		unquoted, uerr := url.PathUnescape(raw)
		if uerr == nil && unquoted != raw {
			replacements[unquoted] = safe
			replacements[quotedURL(unquoted)] = quotedURL(safe)
		}
		replacements[quotedURL(raw)] = quotedURL(safe)
	}
	// Visit every branch, including relative URLs in a joined error; an
	// errors.As lookup alone sees only the first matching *url.Error.
	pending := []error{err}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		urlErr, ok := current.(*url.Error)
		if ok {
			replace(urlErr.URL)
		}
		joined, ok := current.(interface{ Unwrap() []error })
		if ok {
			pending = append(pending, joined.Unwrap()...)
		} else {
			next := errors.Unwrap(current)
			if next != nil {
				pending = append(pending, next)
			}
		}
	}
	if reqURL != nil {
		replace(reqURL.String())
	}
	// Collect before replacing so a non-idempotent policy is never applied
	// to its own output. Relative URLs are supplied by the error chain above.
	for _, raw := range errorHTTPURL.FindAllString(msg, -1) {
		replace(raw)
	}
	// Replace longer URLs first in a single pass: one credential-bearing
	// URL can be a prefix of another, especially in joined relative errors.
	raws := make([]string, 0, len(replacements))
	for raw := range replacements {
		raws = append(raws, raw)
	}
	slices.SortFunc(raws, func(a, b string) int {
		cmp := len(b) - len(a)
		return cmp
	})
	pairs := make([]string, 0, 2*len(raws))
	for _, raw := range raws {
		pairs = append(pairs, raw, replacements[raw])
	}
	if len(pairs) > 0 {
		msg = strings.NewReplacer(pairs...).Replace(msg)
	}
	err = errors.New(msg)
	return err
}

func quotedURL(value string) string {
	quoted := strconv.Quote(value)
	s := quoted[1 : len(quoted)-1]
	return s
}

var errorHTTPURL = regexp.MustCompile(`(?i)https?://[^\s<>"\x60]+`)

func (t *Transport) redactURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	c := t.redactURLCredentials(*u)
	if t.urlRedactor != nil {
		c.RawPath = ""
		if c.Opaque != "" {
			redactURL := &url.URL{Opaque: Redacted}
			return redactURL
		}
		var ok bool
		c, ok = applyURLRedactor(t.urlRedactor, c)
		if !ok {
			redactURL := &url.URL{Opaque: Redacted}
			return redactURL
		}
		c.RawPath = ""
		c = t.redactURLCredentials(c)
		matched := c.Opaque != "" || c.String() == "" || (c.Scheme != "" && (c.Host == "" || (c.Scheme != "http" && c.Scheme != "https")))
		if matched {
			redactURL := &url.URL{Opaque: Redacted}
			return redactURL
		}
		_, err := url.Parse(c.String())
		if err != nil {
			redactURL := &url.URL{Opaque: Redacted}
			return redactURL
		}
	}
	redactURL := &c
	return redactURL
}

// A policy is an observational boundary: its failure cannot change whether
// the request is sent, nor expose its input through a panic/error diagnostic.
func applyURLRedactor(redact func(url.URL) (url.URL, error), input url.URL) (result url.URL, ok bool) {
	defer func() {
		r := recover()
		if r != nil {
			result, ok = url.URL{}, false
		}
	}()
	result, err := redact(input)
	ok = err == nil
	return result, ok
}

func (t *Transport) redactURLCredentials(c url.URL) url.URL {
	c.User = nil
	c.Fragment, c.RawFragment = "", "" // implicit-flow tokens travel in fragments
	if c.RawQuery == "" || t.showsQuery(c.RawQuery) {
		return c
	}
	c.RawQuery = t.redactQuery(c.RawQuery)
	return c
}

// redactQuery is rawQuery with the values of its redacted parameters
// replaced, or rawQuery itself when it has none.
func (t *Transport) redactQuery(rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		// An unparseable query cannot be redacted parameter by parameter.
		return Redacted
	}
	changed := false
	for k := range q {
		if t.redactsQueryParam(k) {
			q[k] = []string{Redacted}
			changed = true
		}
	}
	if !changed {
		return rawQuery
	}
	redacted := q.Encode()
	return redacted
}

// maxScannedParams is how many parameters showsQuery reads before it leaves
// the query to redactQuery, whose parser bounds how many it accepts.
const maxScannedParams = 64

// showsQuery reports whether redactQuery would return rawQuery as written:
// it parses, and none of its parameters is redacted. Most queries are such,
// and showsQuery reads one as url.ParseQuery does without building its
// values. A false answer decides nothing: redactQuery reads the query again.
func (t *Transport) showsQuery(rawQuery string) bool {
	scanned := 0
	for pair := range strings.SplitSeq(rawQuery, "&") {
		scanned++
		if scanned > maxScannedParams || strings.Contains(pair, ";") {
			return false
		}
		if pair == "" {
			continue
		}
		rawName, rawValue, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(rawName)
		if err != nil || t.redactsQueryParam(name) {
			return false
		}
		// Only an escape can fail to parse.
		if !strings.Contains(rawValue, "%") {
			continue
		}
		_, err = url.QueryUnescape(rawValue)
		if err != nil {
			return false
		}
	}
	return true
}

// StructuredHook is a Hook that captures structured data.
type StructuredHook struct {
	LogFunc func(entry Entry)
}

// Entry represents a structured log entry.
type Entry struct {
	Type        string            `json:"type"` // "request" or "response"
	Method      string            `json:"method,omitempty"`
	URL         string            `json:"url,omitempty"`
	StatusCode  int               `json:"status_code,omitempty"`
	Duration    time.Duration     `json:"duration,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	ContentType string            `json:"content_type,omitempty"`
	Error       string            `json:"error,omitempty"`
}

// LogRequest implements Hook.
func (h *StructuredHook) LogRequest(req *http.Request) {
	if h.LogFunc == nil {
		return
	}
	h.LogFunc(Entry{
		Type:        "request",
		Method:      req.Method,
		URL:         req.URL.String(),
		Headers:     firstValues(req.Header),
		ContentType: req.Header.Get("Content-Type"),
	})
}

// LogResponse implements Hook.
func (h *StructuredHook) LogResponse(req *http.Request, resp *http.Response, duration time.Duration, err error) {
	if h.LogFunc == nil {
		return
	}
	entry := Entry{
		Type:     "response",
		Method:   req.Method,
		URL:      req.URL.String(),
		Duration: duration,
	}
	if err != nil {
		entry.Error = err.Error()
	}
	if resp != nil {
		entry.StatusCode = resp.StatusCode
		entry.Headers = firstValues(resp.Header)
		entry.ContentType = resp.Header.Get("Content-Type")
	}
	h.LogFunc(entry)
}

func firstValues(h http.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }

// Hook receives logging events from a Transport. Both methods
// receive redacted snapshots without bodies (see Transport); resp is
// nil when the wrapped transport returned none; a transport may return both
// a response and an error.
type Hook interface {
	LogRequest(req *http.Request)
	LogResponse(req *http.Request, resp *http.Response, duration time.Duration, err error)
}

// selectiveHook is a Hook that knows, before a snapshot is built, that it would
// drop the record or its headers. It is asked about the live response, so it
// reads only what decides that and keeps nothing.
type selectiveHook interface {
	recordsRequest(ctx context.Context) bool
	recordsResponse(ctx context.Context, resp *http.Response, err error) bool
	recordsHeaders(ctx context.Context) bool
}

// noopHook is internal - pass nil to transports instead.
type noopHook struct{}

func (noopHook) recordsRequest(context.Context) bool { return false }

func (noopHook) recordsResponse(context.Context, *http.Response, error) bool { return false }

func (noopHook) recordsHeaders(context.Context) bool { return false }

func (noopHook) LogRequest(*http.Request) {}

func (noopHook) LogResponse(*http.Request, *http.Response, time.Duration, error) {}

// hookOrNoop returns the hook or a noop if nil.
func hookOrNoop(h Hook) Hook {
	if h == nil {
		return noopHook{}
	}
	return h
}
