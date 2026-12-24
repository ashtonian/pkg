package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Cache defaults.
const (
	DefaultMaxCacheBodyBytes        int64 = 1 << 20
	DefaultMaxRetention                   = 24 * time.Hour
	DefaultRevalidateTimeout              = 30 * time.Second
	DefaultMaxConcurrentRevalidates       = 8
)

// cacheStatusName is the cache identifier in Cache-Status (RFC 9211).
const cacheStatusName = "httpx"

// storableStatuses are the final statuses the cache stores: those RFC 9110
// §15.1 lists as heuristically cacheable. 206 is excluded — range requests
// bypass the cache.
var storableStatuses = map[int]bool{
	http.StatusOK: true, http.StatusNonAuthoritativeInfo: true, http.StatusNoContent: true,
	http.StatusMultipleChoices: true, http.StatusMovedPermanently: true, http.StatusPermanentRedirect: true,
	http.StatusNotFound: true, http.StatusMethodNotAllowed: true, http.StatusGone: true,
	http.StatusRequestURITooLong: true, http.StatusNotImplemented: true,
}

// CacheTransport caches GET and opt-in QUERY responses ([WithQueryCache]).
//
// The key is the effective URI and every request header that holds a
// credential by its name: Authorization, Cookie, X-Api-Key and any other with
// a credential word in it, by the rule [LoggingTransport] redacts by. Only
// those headers and the ones [WithCacheIdentityHeaders] adds keep one caller's
// responses from another. Callers the request does not tell apart, such as two
// client certificates, need separate stores.
//
// Set-Cookie reaches only the caller whose request went to the origin
// ([WithSetCookieReplay]).
//
// Requests for one key that arrive together share one origin request: the rest
// wait for its response to be stored, at most [WithCoalesceTimeout], and send
// their own when it can't answer them.
//
// The cache honors freshness, validators and Vary, and keeps up to
// [WithMaxVaryVariants] variants of a key. HEAD, ranges, caller conditions
// and GETs with bodies bypass storage. Only-if-cached misses return 504.
// Unsafe requests returning status < 400 invalidate GET and QUERY for the
// target in the caller's partition, with every variant and pending read, and in the
// partitions of the same request without one, or any, of the credential
// headers no option names: a CSRF token that only writes carry, for instance.
type CacheTransport struct {
	base                 http.RoundTripper
	store                CacheStore
	queryStore           QueryCacheStore
	maxQueryBytes        int64
	hook                 MetricsHook
	onError              func(context.Context, *CacheError)
	identityHeaders      []string // canonical; in the key ahead of the detected credentials
	replaySetCookie      bool
	staleIfError         time.Duration
	staleWhileRevalidate time.Duration
	maxBodyBytes         int64
	maxRetention         time.Duration
	revalidateTimeout    time.Duration
	maxRevalidations     int
	coalesceTimeout      time.Duration
	maxVariants          int

	// Background revalidation: one per key, at most maxRevalidations at a
	// time, all stopped by Close.
	closeCtx context.Context
	stop     context.CancelFunc
	slots    chan struct{}
	mu       sync.Mutex // orders wg.Add before Close's wait
	wg       sync.WaitGroup

	// Serialize publication with invalidation, never with origin I/O.
	stripes [invalidationStripes]cacheStripe

	// adoptable marks a cache a builder layer constructed and no build owns
	// yet; the caller of NewCacheTransport owns its cache outright.
	adoptable atomic.Bool
}

const invalidationStripes = 256

type cacheStripe struct {
	gate     chan struct{}
	disabled atomic.Bool

	// Keep release independent of blocking store I/O.
	mu     sync.Mutex
	active map[string]map[versionKey]*cacheVersion // by target
	solo   soloKeys
}

// versionKey names what a cacheVersion fences: a Vary variant, or the whole
// entry while the request's variant isn't known.
type versionKey struct {
	entry    string
	selector string
}

// The stripe gate protects generation. The index mutex protects the rest.
type cacheVersion struct {
	generation uint64
	readers    int
	flight     *cacheFlight
	landings   uint64 // flights that ended
}

type cacheRead struct {
	target, entry string
	stripe        *cacheStripe
	whole         *cacheVersion // the entry's
	version       *cacheVersion // the variant's, or whole
	selector      string        // the variant's; empty with whole
	index         *variantIndex // at the last lookup; nil without variants
	stored        string        // the key the last lookup found the response under
	generation    uint64
	landings      uint64       // the version's at the last lookup
	flight        *cacheFlight // the one this read leads
}

func (s *cacheStripe) beginRead(target, entry string) cacheRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	version := s.acquire(target, versionKey{entry: entry})
	read := cacheRead{target: target, entry: entry, stripe: s, whole: version, version: version, stored: entry}
	return read
}

// acquire requires the index mutex, as drop does.
func (s *cacheStripe) acquire(target string, key versionKey) *cacheVersion {
	if s.active == nil {
		s.active = make(map[string]map[versionKey]*cacheVersion)
	}
	group := s.active[target]
	if group == nil {
		group = make(map[versionKey]*cacheVersion)
		s.active[target] = group
	}
	version := group[key]
	if version == nil {
		version = &cacheVersion{}
		group[key] = version
	}
	version.readers++
	return version
}

func (s *cacheStripe) drop(target string, key versionKey) {
	group := s.active[target]
	version := group[key]
	version.readers--
	if version.readers > 0 {
		return
	}
	delete(group, key)
	if len(group) == 0 {
		delete(s.active, target)
	}
}

// follow moves r to the version of selector's variant; "" is the whole entry.
func (r *cacheRead) follow(selector string) {
	if selector == r.selector {
		return
	}
	s := r.stripe
	s.mu.Lock()
	defer s.mu.Unlock()
	next := r.whole
	if selector != "" {
		next = s.acquire(r.target, versionKey{r.entry, selector})
	}
	if r.selector != "" {
		s.drop(r.target, versionKey{r.entry, r.selector})
	}
	r.selector, r.version = selector, next
}

func (r cacheRead) retain() {
	s := r.stripe
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acquire(r.target, versionKey{entry: r.entry})
	if r.selector != "" {
		s.acquire(r.target, versionKey{r.entry, r.selector})
	}
}

func (r cacheRead) release() {
	s := r.stripe
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop(r.target, versionKey{entry: r.entry})
	if r.selector != "" {
		s.drop(r.target, versionKey{r.entry, r.selector})
	}
}

func (s *cacheStripe) invalidateTarget(target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, version := range s.active[target] {
		version.generation++
		version.endFlight()
	}
}

// CacheOption configures a CacheTransport.
type CacheOption func(*CacheTransport)

// NewCacheTransport creates a cache transport over store; a nil store uses
// a default NewMemoryCache.
func NewCacheTransport(base http.RoundTripper, store CacheStore, opts ...CacheOption) (*CacheTransport, error) {
	if base == nil {
		err := invalidConfig("cache: base transport is nil")
		return nil, err
	}
	if store == nil {
		mc, err := NewMemoryCache()
		if err != nil {
			return nil, err
		}
		store = mc
	}
	t := &CacheTransport{
		base:              base,
		store:             store,
		identityHeaders:   []string{"Authorization", "Cookie"},
		maxBodyBytes:      DefaultMaxCacheBodyBytes,
		maxRetention:      DefaultMaxRetention,
		revalidateTimeout: DefaultRevalidateTimeout,
		maxRevalidations:  DefaultMaxConcurrentRevalidates,
		coalesceTimeout:   DefaultCoalesceTimeout,
		maxVariants:       DefaultMaxVaryVariants,
	}
	for _, opt := range opts {
		opt(t)
	}
	if t.maxQueryBytes > 0 {
		t.queryStore, _ = store.(QueryCacheStore)
	}
	err := t.validate()
	if err != nil {
		return nil, err
	}
	for i := range t.stripes {
		t.stripes[i].gate = make(chan struct{}, 1)
	}
	t.hook = metricsHookOrNoop(t.hook)
	t.slots = make(chan struct{}, t.maxRevalidations)
	t.closeCtx, t.stop = context.WithCancel(context.Background())
	return t, nil
}

func (t *CacheTransport) validate() error {
	var errs []error
	if t.staleIfError < 0 {
		errs = append(errs, invalidConfig("cache: WithStaleIfError must be >= 0, got %s", t.staleIfError))
	}
	if t.staleWhileRevalidate < 0 {
		errs = append(errs, invalidConfig("cache: WithStaleWhileRevalidate must be >= 0, got %s", t.staleWhileRevalidate))
	}
	if t.maxQueryBytes < 0 {
		errs = append(errs, invalidConfig("cache: WithQueryCache must be >= 0, got %d", t.maxQueryBytes))
	}
	if t.maxQueryBytes > 0 && t.queryStore == nil {
		errs = append(errs, invalidConfig("cache: WithQueryCache requires a QueryCacheStore"))
	}
	if t.maxBodyBytes < 1 {
		errs = append(errs, invalidConfig("cache: WithMaxCacheBodyBytes must be >= 1, got %d", t.maxBodyBytes))
	}
	if t.maxRetention <= 0 {
		errs = append(errs, invalidConfig("cache: WithMaxRetention must be > 0, got %s", t.maxRetention))
	}
	if t.revalidateTimeout <= 0 {
		errs = append(errs, invalidConfig("cache: WithRevalidation timeout must be > 0, got %s", t.revalidateTimeout))
	}
	if t.maxRevalidations < 1 {
		errs = append(errs, invalidConfig("cache: WithRevalidation concurrency must be >= 1, got %d", t.maxRevalidations))
	}
	if t.coalesceTimeout < 0 {
		errs = append(errs, invalidConfig("cache: WithCoalesceTimeout must be >= 0, got %s", t.coalesceTimeout))
	}
	if t.maxVariants < 1 {
		errs = append(errs, invalidConfig("cache: WithMaxVaryVariants must be >= 1, got %d", t.maxVariants))
	}
	for _, h := range t.identityHeaders {
		if h == "" {
			errs = append(errs, invalidConfig("cache: WithCacheIdentityHeaders contains an empty header name"))
		}
	}
	err := errors.Join(errs...)
	return err
}

// WithStaleIfError lets the cache serve a stale response for up to d when
// revalidation returns an inner transport error (including local admission
// refusal) or 5xx, unless the response says must-revalidate or no-cache, or
// the request's no-cache, max-age or min-fresh refuses it. Caller cancellation
// and expired caller deadlines remain errors. A response's own stale-if-error
// directive also grants permission.
func WithStaleIfError(d time.Duration) CacheOption {
	cacheOption := func(t *CacheTransport) { t.staleIfError = d }
	return cacheOption
}

// WithStaleWhileRevalidate lets the cache serve a stale response for up to d
// while it revalidates in the background, unless the response says
// must-revalidate or no-cache, or the request's no-cache, max-age or min-fresh
// refuses it; such a request validates before it is answered. A response's own
// stale-while-revalidate directive also grants permission.
func WithStaleWhileRevalidate(d time.Duration) CacheOption {
	cacheOption := func(t *CacheTransport) { t.staleWhileRevalidate = d }
	return cacheOption
}

// WithCacheHook sets the metrics hook for hits and misses.
func WithCacheHook(hook MetricsHook) CacheOption {
	cacheOption := func(t *CacheTransport) { t.hook = hook }
	return cacheOption
}

// WithCacheIdentityHeaders adds request headers that identify the caller to
// the partition key. Name those that do so without a credential word in their
// name: X-Tenant, say. Headers with one are in the key already (see
// [CacheTransport]).
func WithCacheIdentityHeaders(names ...string) CacheOption {
	cacheOption := func(t *CacheTransport) {
		for _, n := range names {
			name := http.CanonicalHeaderKey(n)
			if !slices.Contains(t.identityHeaders, name) {
				t.identityHeaders = append(t.identityHeaders, name)
			}
		}
	}
	return cacheOption
}

// WithSetCookieReplay stores a response's Set-Cookie and replays it on every
// hit. By default only the caller whose request reached the origin receives
// it, since a replayed session cookie signs its receiver in as that caller.
// Use it only when an origin's cookies are the same for everyone.
func WithSetCookieReplay() CacheOption {
	cacheOption := func(t *CacheTransport) { t.replaySetCookie = true }
	return cacheOption
}

// WithMaxCacheBodyBytes caps the size of a stored body; larger responses
// pass through unstored. Default DefaultMaxCacheBodyBytes.
func WithMaxCacheBodyBytes(n int64) CacheOption {
	cacheOption := func(t *CacheTransport) { t.maxBodyBytes = n }
	return cacheOption
}

// WithMaxRetention caps how long any response is kept, including responses
// kept only for revalidation. Default DefaultMaxRetention.
func WithMaxRetention(d time.Duration) CacheOption {
	cacheOption := func(t *CacheTransport) { t.maxRetention = d }
	return cacheOption
}

// WithRevalidation sets the timeout and the concurrency cap for background
// (stale-while-revalidate) revalidations. Defaults DefaultRevalidateTimeout
// and DefaultMaxConcurrentRevalidates.
func WithRevalidation(timeout time.Duration, concurrency int) CacheOption {
	cacheOption := func(t *CacheTransport) {
		t.revalidateTimeout = timeout
		t.maxRevalidations = concurrency
	}
	return cacheOption
}

// WithCoalesceTimeout sets how long a request waits for another request's
// fetch of the same key before it sends its own. Zero turns waiting off, so
// that every request the store cannot answer reaches the origin at once.
// Default DefaultCoalesceTimeout.
func WithCoalesceTimeout(d time.Duration) CacheOption {
	cacheOption := func(t *CacheTransport) { t.coalesceTimeout = d }
	return cacheOption
}

// WithMaxVaryVariants caps how many variants of one key the cache keeps when
// responses vary by request headers (Vary). The least recently stored makes
// room for a new one. Default DefaultMaxVaryVariants.
func WithMaxVaryVariants(n int) CacheOption {
	cacheOption := func(t *CacheTransport) { t.maxVariants = n }
	return cacheOption
}

// Close stops background revalidations and waits for them to finish.
func (t *CacheTransport) Close() error {
	t.mu.Lock()
	t.stop()
	t.mu.Unlock()
	t.wg.Wait()
	return nil
}

// RoundTrip implements http.RoundTripper.
func (t *CacheTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	contextErr := req.Context().Err()
	if contextErr != nil {
		closeRequestBody(req)
		return nil, contextErr
	}
	reqCC := parseCacheControl(req.Header)
	bypass := storageBypass(req)
	var query []byte
	if req.Method == MethodQuery && bypass == "" && (!reqCC.noStore || reqCC.onlyIfCached) {
		var err error
		req, query, err = t.prepareQuery(req)
		if err != nil {
			return nil, err
		}
		if query == nil {
			bypass = "bypass"
		}
	}
	if reqCC.onlyIfCached && bypass != "" {
		// The caller forbids origin I/O, and storage never answers this request.
		closeRequestBody(req)
		roundTrip := gatewayTimeout(req, bypass)
		return roundTrip, nil
	}
	// A no-store request may still be answered from storage (RFC 9111
	// §5.2.1.5), which is all only-if-cached allows.
	if bypass != "" || (reqCC.noStore && !reqCC.onlyIfCached) {
		resp, err := t.base.RoundTrip(req)
		if err == nil && !isSafeMethod(req.Method) && resp.StatusCode < 400 {
			t.invalidate(req, resp)
		}
		return resp, err
	}

	target := t.targetKey(req)
	entryKey := target
	if query != nil {
		entryKey = queryEntryKey(target, req.Header, query)
	}
	stripe := &t.stripes[stripeOf(target)]
	read := stripe.beginRead(target, entryKey)
	defer func() { read.release() }()
	wait := t.flightWaitFor(reqCC, entryKey, stripe)
	resp, err := t.answer(req, &read, reqCC, wait)
	return resp, err
}

// answer serves req from the store or from the origin. When another request is
// already fetching the same key, it waits for that one's response to reach the
// store and looks there again.
func (t *CacheTransport) answer(req *http.Request, read *cacheRead, reqCC cacheDirectives, wait flightWait) (*http.Response, error) {
	ctx := req.Context()
	for {
		entry, ok, storeErr := t.lookup(req, read)
		if storeErr != nil {
			t.observeError(ctx, CacheRead, storeErr)
			wait.limit = 0 // nothing a flight stores can be read
		}
		err := ctx.Err()
		if err != nil {
			closeRequestBody(req)
			return nil, err
		}
		policy, fwd := reusePolicy{}, "fwd=miss"
		if ok && varyMatches(entry, req) {
			policy, fwd = t.reusePolicy(entry, reqCC), "fwd=stale"
			resp := t.serveStored(req, *read, policy, wait)
			if resp != nil {
				closeRequestBody(req)
				return resp, nil
			}
		}
		if reqCC.onlyIfCached {
			closeRequestBody(req)
			resp := gatewayTimeout(req, "miss")
			if storeErr != nil {
				resp.Header.Set("Cache-Status", cacheStatusName+"; fwd=miss; detail=store-error")
			}
			return resp, nil
		}
		flight, leads := read.join()
		if leads {
			resp, leadErr := t.lead(req, *read, policy)
			return resp, leadErr
		}
		if flight == nil {
			continue
		}
		if !wait.allows(read.selector) {
			resp, forwardErr := t.forward(req, *read, policy)
			return resp, forwardErr
		}
		err = wait.until(ctx, flight, read.selector, fwd)
		if err != nil {
			closeRequestBody(req)
			return nil, err
		}
	}
}

// serveStored answers req with policy's entry, or returns nil when the entry
// needs validation first.
func (t *CacheTransport) serveStored(req *http.Request, read cacheRead, policy reusePolicy, wait flightWait) *http.Response {
	f := policy.freshness(time.Now())
	switch {
	case policy.allows(reuseDirect, f):
		if wait.flight == nil {
			t.hook.OnCacheHit(req, f.fresh())
			resp := t.serve(req, policy.entry, f, "hit")
			return resp
		}
		// Count the request as the fetch that answered it was counted.
		if wait.flight.validated.Load() {
			t.hook.OnCacheHit(req, true)
		} else {
			t.hook.OnCacheMiss(req)
		}
		resp := t.serve(req, policy.entry, f, wait.reason+"; collapsed")
		return resp
	case policy.req.onlyIfCached:
		return nil
	case policy.allows(reuseWhileRevalidating, f):
		t.hook.OnCacheHit(req, false)
		t.revalidateInBackground(req, read, policy.entry)
		resp := t.serve(req, policy.entry, f, "hit; detail=stale-while-revalidate")
		return resp
	}
	return nil
}

// lead sends the origin request of the flight that read joined as its leader.
func (t *CacheTransport) lead(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
	abandoned := true // also when the base transport panics
	defer func() { read.land(abandoned) }()
	resp, err := t.forward(req, read, policy)
	abandoned = req.Context().Err() != nil
	return resp, err
}

// forward answers req from the origin, by validating policy's entry if it has
// one.
func (t *CacheTransport) forward(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
	if policy.entry != nil {
		resp, err := t.validateSync(req, read, policy)
		return resp, err
	}
	t.hook.OnCacheMiss(req)
	resp, err := t.fetch(req, read, "fwd=miss")
	return resp, err
}

// reusePolicy is the request's freshness decision for entry, under this
// cache's configured stale windows.
func (t *CacheTransport) reusePolicy(entry *CachedResponse, req cacheDirectives) reusePolicy {
	policy := reusePolicy{
		entry:                entry,
		resp:                 parseCacheControl(entry.Header),
		req:                  req,
		staleWhileRevalidate: t.staleWhileRevalidate,
		staleIfError:         t.staleIfError,
	}
	return policy
}

// Evaluate stale-if-error at failure time. Caller cancellation always wins.
func (t *CacheTransport) validateSync(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
	entry := policy.entry
	requestTime := time.Now()
	resp, err := t.base.RoundTrip(conditionalRequest(req.Clone(req.Context()), entry))
	ctxErr := req.Context().Err()
	if ctxErr != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, ctxErr
	}
	if err != nil || resp.StatusCode >= 500 {
		f := policy.freshness(time.Now())
		if policy.allows(reuseOnError, f) {
			if resp != nil {
				DrainAndClose(req.Context(), resp.Body, maxDiscardBytes)
			}
			t.hook.OnCacheHit(req, false)
			validateSync := t.serve(req, entry, f, "hit; detail=stale-if-error")
			return validateSync, nil
		}
		return resp, err
	}
	if resp.StatusCode == http.StatusNotModified {
		updated, storeErr := t.applyNotModified(req, read, entry, resp, requestTime)
		if updated == nil {
			t.hook.OnCacheMiss(req)
			return resp, nil
		}
		status := "fwd=stale; fwd-status=304"
		if storeErr != nil {
			status += "; detail=store-error"
		}
		t.hook.OnCacheHit(req, true)
		validateSync := t.serve(req, updated, computeFreshness(updated, parseCacheControl(updated.Header), time.Now()), status)
		copySetCookies(validateSync.Header, resp.Header) // this caller's request reached the origin
		return validateSync, nil
	}
	t.hook.OnCacheMiss(req)
	t.retire(req.Context(), &read)
	t.storeResponse(req, read, resp, requestTime, "fwd=stale")
	return resp, nil
}

// Returning nil leaves the 304 body open for the caller.
func (t *CacheTransport) applyNotModified(req *http.Request, read cacheRead, entry *CachedResponse, resp *http.Response, requestTime time.Time) (*CachedResponse, error) {
	ctx := req.Context()
	usable, refresh := validationMatch(entry.Header, resp.Header)
	if !usable {
		t.retire(ctx, &read)
		return nil, nil
	}
	DrainAndClose(ctx, resp.Body, maxDiscardBytes)
	var updated *CachedResponse
	if refresh {
		updated = refreshEntry(entry, resp, req, requestTime)
	} else {
		// Never advertise a new strong validator for a weakly matched body.
		once := *entry
		once.Header = entry.Header.Clone()
		once.Header.Set("Cache-Control", "no-store")
		updated = &once
	}
	if !storableHeader(updated.StatusCode, updated.Header) {
		t.retire(ctx, &read)
		if read.stripe.disabled.Load() {
			return updated, ErrCacheDisabled
		}
		return updated, nil
	}
	_, err := t.put(ctx, read, updated)
	if err != nil {
		// A stricter 304 policy must retire the older metadata even when
		// cancellation prevents entering the store.
		if !storedNothing(err) {
			read.stripe.disabled.Store(true)
		}
		t.observeError(ctx, CacheWrite, err)
	}
	if err == nil && read.flight != nil {
		read.flight.validated.Store(true)
	}
	return updated, err
}

// A weak match can satisfy If-None-Match without permitting a metadata update
// under RFC 9111 §4.3.4.
func validationMatch(stored, validation http.Header) (usable, refresh bool) {
	if !hasValidator(stored) {
		return false, false
	}
	tag := validation.Get("ETag")
	if tag != "" {
		old := stored.Get("ETag")
		if old == "" {
			return true, false
		}
		opaque, weak := strings.CutPrefix(tag, "W/")
		previous := strings.TrimPrefix(old, "W/")
		usable = opaque == previous
		refresh = usable && (weak || tag == old)
		return usable, refresh
	}
	modified := validation.Get("Last-Modified")
	previous := stored.Get("Last-Modified")
	if modified == "" || previous == "" {
		return true, false
	}
	usable = modified == previous
	return usable, usable
}

func (t *CacheTransport) fetch(req *http.Request, read cacheRead, status string) (*http.Response, error) {
	requestTime := time.Now()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.storeResponse(req, read, resp, requestTime, status)
	return resp, nil
}

// Restore buffered bytes even on overflow or read failure.
func (t *CacheTransport) storeResponse(req *http.Request, read cacheRead, resp *http.Response, requestTime time.Time, status string) {
	if read.stripe.disabled.Load() {
		if resp.Header == nil {
			resp.Header = make(http.Header)
		}
		resp.Header.Set("Cache-Status", cacheStatusName+"; "+status+"; detail=store-error")
		return
	}

	if !storableResponse(resp) {
		if resp.StatusCode < 500 { // an outage says nothing about the next response
			read.stripe.markSolo(read.entry, true)
		}
		return
	}

	body, complete, readErr := readUpTo(resp.Body, t.maxBodyBytes)
	switch {
	case readErr != nil:
		// A truncated body must not look like a successful empty one.
		resp.Body = prefixedBody{Reader: io.MultiReader(bytes.NewReader(body), errReader{readErr}), Closer: resp.Body}
		return
	case !complete:
		read.stripe.markSolo(read.entry, true)
		resp.Body = prefixedBody{Reader: io.MultiReader(bytes.NewReader(body), resp.Body), Closer: resp.Body}
		return
	}
	_ = resp.Body.Close() // fully read; a close error cannot change what was received
	resp.Body = io.NopCloser(bytes.NewReader(body))

	entry := &CachedResponse{
		StatusCode:   resp.StatusCode,
		Header:       resp.Header.Clone(),
		Body:         body,
		RequestTime:  requestTime,
		ResponseTime: time.Now(),
		VaryHeaders:  varyValues(resp.Header, req),
	}
	stored, err := t.put(req.Context(), read, entry)
	if err != nil {
		t.observeError(req.Context(), CacheWrite, err)
		resp.Header.Set("Cache-Status", cacheStatusName+"; "+status+"; detail=store-error")
	} else if stored {
		resp.Header.Set("Cache-Status", cacheStatusName+"; "+status+"; stored")
	}
}

// lookup returns the response stored for req, which may still need validating,
// and leaves read at the version of the variant req selects.
func (t *CacheTransport) lookup(req *http.Request, read *cacheRead) (*CachedResponse, bool, error) {
	ctx := req.Context()
	s := read.stripe
	if s.disabled.Load() {
		return nil, false, ErrCacheDisabled
	}
	err := s.lock(ctx)
	if err != nil {
		return nil, false, err
	}
	defer s.unlock()
	if s.disabled.Load() {
		return nil, false, ErrCacheDisabled
	}
	entry, ok, err := t.store.Get(ctx, read.entry)
	if err != nil {
		return nil, false, err
	}
	read.index, read.stored = decodeIndex(entry), read.entry
	selector := ""
	if read.index != nil {
		selector = variantSelector(read.index.Fields, func(name string) []string {
			values := requestValues(req, name)
			return values
		})
	}
	// Nothing is stored while this read holds the gate, so what it finds is no
	// older than the landings and the generation it notes.
	read.follow(selector)
	read.observeLandings()
	read.generation = read.version.generation
	if read.index != nil {
		read.stored = read.index.key(selector)
		if read.stored == "" {
			return nil, false, nil
		}
		entry, ok, err = t.store.Get(ctx, read.stored)
		if err != nil {
			return nil, false, err
		}
	}
	if s.disabled.Load() {
		return nil, false, nil
	}
	return entry, ok, nil
}

// Revalidation must leave sibling queries free to publish their own results.
func (t *CacheTransport) retire(ctx context.Context, read *cacheRead) {
	s := read.stripe
	err := s.lock(ctx)
	if err != nil {
		s.disabled.Store(true)
		t.observeError(ctx, CacheDelete, err)
		return
	}
	defer s.unlock()
	if read.version.generation != read.generation {
		return
	}
	read.version.generation++
	if read.version != read.whole {
		read.whole.generation++ // reads that don't know their variant yet
	}
	read.generation = read.version.generation
	err = t.deleteEntry(ctx, read.stored)
	if err != nil {
		s.disabled.Store(true)
		t.observeError(ctx, CacheDelete, err)
	}
}

func stripeOf(key string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key)) // hash.Hash writes never fail
	n := int(h.Sum32() % invalidationStripes)
	return n
}

// Check the generation and publish under one lock to prevent stale fills.
// The caller owns entry, whose Set-Cookie put removes.
func (t *CacheTransport) put(ctx context.Context, read cacheRead, entry *CachedResponse) (bool, error) {
	if !t.replaySetCookie {
		deleteSetCookies(entry.Header)
	}
	cc := parseCacheControl(entry.Header)
	ttl := t.maxRetention
	if !hasValidator(entry.Header) {
		f := computeFreshness(entry, cc, entry.ResponseTime)
		window := max(cc.staleIfError, cc.staleWhileRevalidate, t.staleIfError, t.staleWhileRevalidate, 0)
		ttl = min(ttl, f.lifetime-f.age+window)
	}
	s := read.stripe
	policy := t.reusePolicy(entry, parseCacheControl(nil))
	f := policy.freshness(entry.ResponseTime)
	reusable := policy.allows(reuseDirect, f) || policy.allows(reuseWhileRevalidating, f)
	s.markSolo(read.entry, !reusable)
	if ttl <= 0 {
		return false, nil
	}
	err := s.lock(ctx)
	if err != nil {
		return false, err
	}
	defer s.unlock()
	matched := s.disabled.Load() || read.version.generation != read.generation
	if matched {
		return false, nil
	}
	plan, err := t.planStore(ctx, read, entry, ttl)
	if err != nil {
		return false, err
	}
	err = t.carryOut(ctx, plan, read, entry, ttl)
	if err != nil {
		if storedNothing(err) {
			s.markSolo(read.entry, true)
		} else {
			s.disabled.Store(true)
		}
		return false, err
	}
	ok := !s.disabled.Load()
	return ok, nil
}

// storedNothing reports a Set failure whose outcome is certain: the store
// refused the entry for its size and holds nothing under the key, so the
// stripe need not fail closed.
func storedNothing(err error) bool {
	ok := errors.Is(err, ErrCacheCapacity)
	return ok
}

// serve builds the response for a stored entry.
func (t *CacheTransport) serve(req *http.Request, entry *CachedResponse, f freshness, status string) *http.Response {
	h := entry.Header.Clone()
	if !t.replaySetCookie {
		deleteSetCookies(h) // another transport may have stored one
	}
	h.Set("Age", strconv.FormatInt(int64(f.age/time.Second), 10))
	h.Set("Cache-Status", cacheStatusName+"; "+status)
	response := &http.Response{
		Status:        fmt.Sprintf("%d %s", entry.StatusCode, http.StatusText(entry.StatusCode)),
		StatusCode:    entry.StatusCode,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(entry.Body)),
		ContentLength: int64(len(entry.Body)),
		Request:       req,
	}
	return response
}

// beginRevalidation makes read the leader of a background revalidation, unless
// a request for its key is in flight, the transport is closed or every slot is
// taken; then a later request will revalidate.
func (t *CacheTransport) beginRevalidation(read *cacheRead) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	closed := t.closeCtx.Err() != nil
	if closed {
		return false
	}
	select {
	case t.slots <- struct{}{}:
	default:
		return false
	}
	_, leads := read.join()
	if !leads {
		<-t.slots
		return false
	}
	read.retain()
	t.wg.Add(1)
	return true
}

// Clone before returning so the caller can reuse the request.
func (t *CacheTransport) revalidateInBackground(req *http.Request, read cacheRead, entry *CachedResponse) {
	started := t.beginRevalidation(&read)
	if !started {
		return
	}

	// Detached from the caller's cancellation (it has its response), bounded
	// by the revalidation timeout and stopped by Close.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), t.revalidateTimeout)
	stopOnClose := context.AfterFunc(t.closeCtx, cancel)
	clone := conditionalRequest(req.Clone(ctx), entry)
	if req.Method == MethodQuery {
		// prepareQuery's in-memory snapshot cannot fail to reopen.
		clone.Body, _ = req.GetBody()
	}

	go func() {
		defer func() {
			read.land(ctx.Err() != nil)
			stopOnClose()
			cancel()
			read.release()
			<-t.slots
			t.wg.Done()
		}()
		requestTime := time.Now()
		resp, err := t.base.RoundTrip(clone)
		if err != nil {
			return // the stale entry stays until its retention ends
		}
		if resp.StatusCode == http.StatusNotModified {
			// The cache observer receives storage errors.
			updated, _ := t.applyNotModified(clone, read, entry, resp, requestTime)
			if updated == nil {
				DrainAndClose(ctx, resp.Body, maxDiscardBytes)
			}
			return
		}
		if resp.StatusCode >= 500 {
			DrainAndClose(ctx, resp.Body, maxDiscardBytes)
			return // a failed refresh does not supersede the stale representation
		}
		t.retire(ctx, &read)
		t.storeResponse(clone, read, resp, requestTime, "fwd=stale")
		DrainAndClose(ctx, resp.Body, maxDiscardBytes)
	}()
}

// invalidate removes stored responses a successful unsafe request made
// stale: the target URI and same-origin Location / Content-Location
// (RFC 9111 §4.4), within the caller's partitions.
func (t *CacheTransport) invalidate(req *http.Request, resp *http.Response) {
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	targets := []*url.URL{req.URL}
	for _, h := range []string{"Location", "Content-Location"} {
		v := resp.Header.Get(h)
		if v != "" {
			u, err := req.URL.Parse(v)
			matched := err == nil && OriginOf(u) == OriginOf(req.URL)
			if matched {
				targets = append(targets, u)
			}
		}
	}
	var keys []string
	for _, u := range targets {
		get := req.WithContext(req.Context())
		get.URL = u
		keys = append(keys, t.invalidationKeys(get)...)
	}
	for _, target := range keys {
		s := &t.stripes[stripeOf(target)]
		err := s.lock(req.Context())
		if err != nil {
			s.disabled.Store(true)
			t.observeError(req.Context(), CacheDelete, err)
			resp.Header.Set("Cache-Status", cacheStatusName+"; fwd=bypass; detail=invalidation-error")
			continue
		}
		s.invalidateTarget(target)
		// Without the index no variant can be served, so listing them only
		// frees their space.
		current, _, getErr := t.store.Get(req.Context(), target)
		err = t.store.Delete(req.Context(), target)
		if err != nil {
			s.disabled.Store(true)
		} else {
			t.discard(req.Context(), decodeIndex(current).keys())
		}
		s.unlock()
		if getErr != nil {
			t.observeError(req.Context(), CacheRead, getErr)
		}
		if err != nil {
			t.observeError(req.Context(), CacheDelete, err)
			resp.Header.Set("Cache-Status", cacheStatusName+"; fwd=bypass; detail=invalidation-error")
		}
	}
}

// effectiveHost is the authority a request is sent to: its Host field when
// set, which Go sends instead of the URL's host.
func effectiveHost(req *http.Request) string {
	if req.Host != "" {
		return req.Host
	}
	return req.URL.Host
}

// storageBypass names why storage never answers req, as a Cache-Status fwd
// reason (RFC 9211), or returns "" for a request it may answer.
func storageBypass(req *http.Request) string {
	if req.Method != http.MethodGet && req.Method != MethodQuery {
		return "method"
	}
	if len(req.Trailer) != 0 {
		return "bypass"
	}
	if req.Method == http.MethodGet && req.Body != nil && req.Body != http.NoBody {
		return "bypass" // a GET body has no defined meaning; send it to the origin as is
	}
	for _, h := range []string{"Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range"} {
		valuesFold := headerValuesFold(req.Header, h)
		if len(valuesFold) != 0 {
			return "bypass" // range and caller-conditional requests go to the origin untouched
		}
	}
	return ""
}

func storableResponse(resp *http.Response) bool {
	ok := storableHeader(resp.StatusCode, resp.Header)
	return ok
}

// storableHeader reports whether a response with this status and header may
// be stored (RFC 9111 §3): a heuristically cacheable status, no no-store, no
// Vary containing *, and a validator or explicit freshness.
func storableHeader(status int, h http.Header) bool {
	if !storableStatuses[status] {
		return false
	}
	cc := parseCacheControl(h)
	if cc.noStore || varyWildcard(h) {
		return false
	}
	if hasValidator(h) || cc.maxAge >= 0 {
		return true
	}
	_, err := http.ParseTime(h.Get("Expires"))
	ok := err == nil
	return ok
}

// varyWildcard reports a Vary field naming *, in any position of any line:
// such a response varies on something no request reveals.
func varyWildcard(h http.Header) bool {
	for _, field := range h.Values("Vary") {
		for name := range strings.SplitSeq(field, ",") {
			trimmed := strings.TrimSpace(name)
			if trimmed == "*" {
				return true
			}
		}
	}
	return false
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace, MethodQuery:
		return true
	}
	return false
}

// conditionalRequest turns req into a validation request for entry.
func conditionalRequest(req *http.Request, entry *CachedResponse) *http.Request {
	etag := entry.Header.Get("ETag")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	lm := entry.Header.Get("Last-Modified")
	if lm != "" {
		req.Header.Set("If-Modified-Since", lm)
	}
	return req
}

// notModifiedExcluded are the header fields a 304 does not update
// (RFC 9111 §3.2).
var notModifiedExcluded = map[string]bool{
	"Content-Length": true, "Content-Encoding": true, "Transfer-Encoding": true, "Content-Range": true,
}

// refreshEntry returns entry updated with a 304's header fields and times;
// requestTime is when the validation request was sent.
func refreshEntry(entry *CachedResponse, notModified *http.Response, req *http.Request, requestTime time.Time) *CachedResponse {
	updated := *entry
	updated.Header = entry.Header.Clone()
	for k, v := range notModified.Header {
		if !notModifiedExcluded[k] {
			updated.Header[k] = append([]string(nil), v...)
		}
	}
	updated.RequestTime = requestTime
	updated.ResponseTime = time.Now()
	updated.VaryHeaders = varyValues(updated.Header, req)
	cachedResponse := &updated
	return cachedResponse
}

// varyValues records the request header values a response varies on.
func varyValues(respHeader http.Header, req *http.Request) http.Header {
	var out http.Header
	for _, field := range respHeader.Values("Vary") {
		for name := range strings.SplitSeq(field, ",") {
			name = http.CanonicalHeaderKey(strings.TrimSpace(name))
			if name == "" {
				continue
			}
			if out == nil {
				out = http.Header{}
			}
			out[name] = requestValues(req, name)
		}
	}
	return out
}

// requestValues returns the values of request header name; Host lives in
// its own field, not the header map.
func requestValues(req *http.Request, name string) []string {
	if name == "Host" {
		values := []string{effectiveHost(req)}
		return values
	}
	values := headerValuesFold(req.Header, name)
	return values
}

// optionalWhitespace is RFC 9110's OWS: only SP and HTAB.
const optionalWhitespace = " \t"

// varyMatches reports whether req selects entry under its stored Vary.
func varyMatches(entry *CachedResponse, req *http.Request) bool {
	for name, stored := range entry.VaryHeaders {
		got := requestValues(req, name)
		if len(got) != len(stored) {
			return false
		}
		for i := range got {
			trimmed := strings.Trim(got[i], optionalWhitespace)
			s := strings.Trim(stored[i], optionalWhitespace)
			if trimmed != s {
				return false
			}
		}
	}
	return true
}

// gatewayTimeout is the only-if-cached answer when nothing stored is usable
// (RFC 9111 §5.2.1.7); fwd says why the request would have been forwarded.
func gatewayTimeout(req *http.Request, fwd string) *http.Response {
	h := http.Header{"Cache-Status": {cacheStatusName + "; fwd=" + fwd + "; detail=only-if-cached"}}
	timeout := &http.Response{
		Status: "504 Gateway Timeout", StatusCode: http.StatusGatewayTimeout,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: h, Body: http.NoBody, Request: req,
	}
	return timeout
}

// readUpTo reads r to its end when that is at most limit bytes. Otherwise
// complete is false and buf holds what was read — up to limit+1 bytes — for
// the caller to put back in front of the rest. No arithmetic on limit can
// overflow, whatever its value.
func readUpTo(r io.Reader, limit int64) (buf []byte, complete bool, err error) {
	buf, err = io.ReadAll(io.LimitReader(r, limit))
	if err != nil || int64(len(buf)) < limit {
		complete = err == nil
		return buf, complete, err
	}
	// ReadFull would discard an error returned with the extra byte.
	extra, err := io.ReadAll(io.LimitReader(r, 1))
	buf = append(buf, extra...)
	complete = len(extra) == 0 && err == nil
	return buf, complete, err
}

// errReader returns err after the buffered prefix of a failed body.
type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// CloseIdleConnections forwards to the wrapped transport.
func (t *CacheTransport) CloseIdleConnections() { closeIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *CacheTransport) Unwrap() http.RoundTripper { return t.base }
