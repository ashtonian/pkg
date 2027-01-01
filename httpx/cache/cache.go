// Package cache is a private HTTP cache for an [http.Client].
//
// [New] wraps a transport. It follows freshness, Cache-Control, Vary and
// identity boundaries, revalidates with ETag or Last-Modified, and merges a
// 304 response with the stored representation. Reusing a stale response is
// opt-in, through the origin's directives or [WithStaleIfError] and
// [WithStaleWhileRevalidate].
//
// [Memory] is the built-in [Store], bounded by entries and bytes. A custom
// Store takes a context and returns an error on every operation. A store's
// error never replaces a response that was received: it reaches [WithOnError],
// and a write or delete that may or may not have happened takes 1/256 of the
// keys out of use for a while ([WithFailurePause]).
//
// Stored responses are kept apart by the effective authority, every request
// header that holds a credential by its name (Authorization, Cookie,
// X-Api-Key) and the headers [WithIdentityHeaders] adds. Configure every other
// identity header, and use separate stores for identities hidden in a
// transport, such as mTLS. [WithQuery] caches QUERY results, keyed by content
// and representation headers. Conditional, ranged, HEAD and body-bearing GET
// requests bypass the cache.
//
// Call [Transport.Close], or [Transport.Shutdown] to bound the wait, to stop
// background revalidations before closing the client's idle connections.
package cache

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
	"time"

	"github.com/ashtonian/pkg/httpx/internal/cfgerr"
	"github.com/ashtonian/pkg/httpx/internal/credname"
	"github.com/ashtonian/pkg/httpx/internal/httpbody"
	"github.com/ashtonian/pkg/httpx/internal/semantics"
	"github.com/ashtonian/pkg/httpx/internal/shutdown"
	"github.com/ashtonian/pkg/httpx/origin"
)

// Cache defaults.
const (
	DefaultMaxBodyBytes             int64 = 1 << 20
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

// Transport caches GET and opt-in QUERY responses ([WithQuery]).
//
// The key is the effective URI and every request header that holds a
// credential by its name: Authorization, Cookie, X-Api-Key and any other with
// a credential word in it, by the rule [github.com/ashtonian/pkg/httpx/logging.Transport] redacts by. Only
// those headers and the ones [WithIdentityHeaders] adds keep one caller's
// responses from another. Callers the request does not tell apart, such as two
// client certificates, need separate stores.
//
// A store sees the URL without its credentials: the values of query parameters
// named like one, and of those [WithSensitiveQueryParams] adds, are in the key's
// digest alone, as the headers' are.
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
type Transport struct {
	base                 http.RoundTripper
	store                Store
	queryStore           QueryStore
	maxQueryBytes        int64
	hook                 Hook
	onError              func(context.Context, *Error)
	identityHeaders      []string // canonical; in the key ahead of the detected credentials
	credentialHeaders    credname.HeaderMemo
	credentialParams     credname.ParamMemo
	sensitiveParams      []string // lower-case
	replaySetCookie      bool
	staleIfError         time.Duration
	staleWhileRevalidate time.Duration
	maxBodyBytes         int64
	maxRetention         time.Duration
	revalidateTimeout    time.Duration
	maxRevalidations     int
	coalesceTimeout      time.Duration
	maxVariants          int
	failurePause         time.Duration
	maxFailurePause      time.Duration

	// Background revalidation: one per key, at most maxRevalidations at a
	// time, all stopped by Close.
	closeCtx context.Context
	stop     context.CancelFunc
	stopped  func() <-chan struct{} // closed once they have; call it after stop
	slots    chan struct{}
	mu       sync.Mutex // orders wg.Add before Close's wait
	wg       sync.WaitGroup

	// Serialize publication with invalidation, never with origin I/O.
	stripes [invalidationStripes]cacheStripe
}

const invalidationStripes = 256

type cacheStripe struct {
	gate  chan struct{}
	fence time.Time // under the gate: entries requested before it count as missing

	// Keep release independent of blocking store I/O.
	mu     sync.Mutex
	outage stripePause
	active map[string]map[versionKey]*cacheVersion // by target
	spare  map[versionKey]*cacheVersion            // an emptied map of active, for the next target read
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
		group, s.spare = s.spare, nil
		if group == nil {
			group = make(map[versionKey]*cacheVersion)
		}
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
		s.spare = group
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

// Option configures a Transport.
type Option func(*Transport)

// New creates a cache transport over store; a nil store uses
// a default NewMemory.
func New(base http.RoundTripper, store Store, opts ...Option) (*Transport, error) {
	if cfgerr.IsNil(base) {
		err := cfgerr.Invalid("cache: base transport is nil")
		return nil, err
	}
	if store == nil {
		mc, err := NewMemory()
		if err != nil {
			return nil, err
		}
		store = mc
	}
	if cfgerr.IsNil(store) {
		err := cfgerr.Invalid("cache: store is a nil %T; pass nil itself for the default memory store", store)
		return nil, err
	}
	t := &Transport{
		base:              base,
		store:             store,
		identityHeaders:   []string{"Authorization", "Cookie"},
		maxBodyBytes:      DefaultMaxBodyBytes,
		maxRetention:      DefaultMaxRetention,
		revalidateTimeout: DefaultRevalidateTimeout,
		maxRevalidations:  DefaultMaxConcurrentRevalidates,
		coalesceTimeout:   DefaultCoalesceTimeout,
		maxVariants:       DefaultMaxVaryVariants,
		failurePause:      DefaultFailurePause,
		maxFailurePause:   DefaultMaxFailurePause,
	}
	for _, opt := range opts {
		opt(t)
	}
	if t.maxQueryBytes > 0 {
		t.queryStore, _ = store.(QueryStore)
	}
	err := t.validate()
	if err != nil {
		return nil, err
	}
	for i := range t.stripes {
		t.stripes[i].gate = make(chan struct{}, 1)
	}
	if t.hook == nil {
		t.hook = noopHook{}
	}
	t.slots = make(chan struct{}, t.maxRevalidations)
	t.closeCtx, t.stop = context.WithCancel(context.Background())
	t.stopped = sync.OnceValue(func() <-chan struct{} {
		stopped := make(chan struct{})
		go func() {
			t.wg.Wait()
			close(stopped)
		}()
		return stopped
	})
	return t, nil
}

func (t *Transport) validate() error {
	var errs []error
	if t.staleIfError < 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithStaleIfError must be >= 0, got %s", t.staleIfError))
	}
	if t.staleWhileRevalidate < 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithStaleWhileRevalidate must be >= 0, got %s", t.staleWhileRevalidate))
	}
	if t.maxQueryBytes < 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithQuery must be >= 0, got %d", t.maxQueryBytes))
	}
	if t.maxQueryBytes > 0 && t.queryStore == nil {
		errs = append(errs, cfgerr.Invalid("cache: WithQuery requires a QueryStore"))
	}
	if t.maxBodyBytes < 1 {
		errs = append(errs, cfgerr.Invalid("cache: WithMaxBodyBytes must be >= 1, got %d", t.maxBodyBytes))
	}
	if t.maxRetention <= 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithMaxRetention must be > 0, got %s", t.maxRetention))
	}
	if t.revalidateTimeout <= 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithRevalidation timeout must be > 0, got %s", t.revalidateTimeout))
	}
	if t.maxRevalidations < 1 {
		errs = append(errs, cfgerr.Invalid("cache: WithRevalidation concurrency must be >= 1, got %d", t.maxRevalidations))
	}
	if t.coalesceTimeout < 0 {
		errs = append(errs, cfgerr.Invalid("cache: WithCoalesceTimeout must be >= 0, got %s", t.coalesceTimeout))
	}
	if t.maxVariants < 1 {
		errs = append(errs, cfgerr.Invalid("cache: WithMaxVaryVariants must be >= 1, got %d", t.maxVariants))
	}
	if t.failurePause <= 0 || t.maxFailurePause < t.failurePause {
		errs = append(errs, cfgerr.Invalid("cache: WithFailurePause must be > 0 and no longer than its maximum, got %s and %s", t.failurePause, t.maxFailurePause))
	}
	for _, h := range t.identityHeaders {
		if h == "" {
			errs = append(errs, cfgerr.Invalid("cache: WithIdentityHeaders contains an empty header name"))
		}
	}
	if slices.Contains(t.sensitiveParams, "") {
		errs = append(errs, cfgerr.Invalid("cache: WithSensitiveQueryParams contains an empty parameter name"))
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
func WithStaleIfError(d time.Duration) Option {
	cacheOption := func(t *Transport) { t.staleIfError = d }
	return cacheOption
}

// WithStaleWhileRevalidate lets the cache serve a stale response for up to d
// while it revalidates in the background, unless the response says
// must-revalidate or no-cache, or the request's no-cache, max-age or min-fresh
// refuses it; such a request validates before it is answered. A response's own
// stale-while-revalidate directive also grants permission.
func WithStaleWhileRevalidate(d time.Duration) Option {
	cacheOption := func(t *Transport) { t.staleWhileRevalidate = d }
	return cacheOption
}

// Hook receives a Transport's events. [github.com/ashtonian/pkg/httpx/metrics.Hook] includes it
// and says how a hook is called.
type Hook interface {
	// OnCacheHit reports a response served from the cache, fresh or stale. A
	// request that waited for another's fetch (see Transport) counts as
	// that fetch did: here after a 304, otherwise as a miss.
	OnCacheHit(req *http.Request, fresh bool)
	// OnCacheMiss reports a request the cache could not answer from storage.
	OnCacheMiss(req *http.Request)
}

// noopHook is the hook of a transport given none.
type noopHook struct{}

func (noopHook) OnCacheHit(*http.Request, bool) {}

func (noopHook) OnCacheMiss(*http.Request) {}

// WithHook sets the hook that receives hits and misses.
func WithHook(hook Hook) Option {
	cacheOption := func(t *Transport) { t.hook = hook }
	return cacheOption
}

// WithIdentityHeaders adds request headers that identify the caller to
// the partition key. Name those that do so without a credential word in their
// name: X-Tenant, say. Headers with one are in the key already (see
// [Transport]).
func WithIdentityHeaders(names ...string) Option {
	cacheOption := func(t *Transport) {
		for _, n := range names {
			name := http.CanonicalHeaderKey(n)
			if !slices.Contains(t.identityHeaders, name) {
				t.identityHeaders = append(t.identityHeaders, name)
			}
		}
	}
	return cacheOption
}

// WithSensitiveQueryParams adds query parameters whose values the store's keys
// hold only as part of a digest, in addition to those that hold a credential by
// their name: access_token, signature, X-Amz-Signature and the like. A key
// always tells one value from another. Names are matched case-insensitively.
func WithSensitiveQueryParams(names ...string) Option {
	cacheOption := func(t *Transport) {
		for _, name := range names {
			t.sensitiveParams = append(t.sensitiveParams, strings.ToLower(name))
		}
	}
	return cacheOption
}

// WithSetCookieReplay stores a response's Set-Cookie and replays it on every
// hit. By default only the caller whose request reached the origin receives
// it, since a replayed session cookie signs its receiver in as that caller.
// Use it only when an origin's cookies are the same for everyone.
func WithSetCookieReplay() Option {
	cacheOption := func(t *Transport) { t.replaySetCookie = true }
	return cacheOption
}

// WithMaxBodyBytes caps the size of a stored body; larger responses
// pass through unstored. Default DefaultMaxBodyBytes.
func WithMaxBodyBytes(n int64) Option {
	cacheOption := func(t *Transport) { t.maxBodyBytes = n }
	return cacheOption
}

// WithMaxRetention caps how long any response is kept, including responses
// kept only for revalidation. Default DefaultMaxRetention.
func WithMaxRetention(d time.Duration) Option {
	cacheOption := func(t *Transport) { t.maxRetention = d }
	return cacheOption
}

// WithRevalidation sets the timeout and the concurrency cap for background
// (stale-while-revalidate) revalidations. Defaults DefaultRevalidateTimeout
// and DefaultMaxConcurrentRevalidates.
func WithRevalidation(timeout time.Duration, concurrency int) Option {
	cacheOption := func(t *Transport) {
		t.revalidateTimeout = timeout
		t.maxRevalidations = concurrency
	}
	return cacheOption
}

// WithCoalesceTimeout sets how long a request waits for another request's
// fetch of the same key before it sends its own. Zero turns waiting off, so
// that every request the store cannot answer reaches the origin at once.
// Default DefaultCoalesceTimeout.
func WithCoalesceTimeout(d time.Duration) Option {
	cacheOption := func(t *Transport) { t.coalesceTimeout = d }
	return cacheOption
}

// WithMaxVaryVariants caps how many variants of one key the cache keeps when
// responses vary by request headers (Vary). The least recently stored makes
// room for a new one. Default DefaultMaxVaryVariants.
func WithMaxVaryVariants(n int) Option {
	cacheOption := func(t *Transport) { t.maxVariants = n }
	return cacheOption
}

// Close stops background revalidations and waits for them to finish. It waits
// for as long as the store and the wrapped transport take to notice that they
// were cancelled; [Transport.Shutdown] bounds that.
func (t *Transport) Close() error {
	err := t.Shutdown(context.Background())
	return err
}

// Shutdown is Close that waits no longer than ctx: when ctx ends first it
// returns an error wrapping ctx's. The revalidations are cancelled all the
// same, and end when the store or transport that holds them returns. A later
// Close or Shutdown waits for them again.
func (t *Transport) Shutdown(ctx context.Context) error {
	t.mu.Lock()
	t.stop()
	t.mu.Unlock()
	err := shutdown.Wait(ctx, t.stopped(), "background revalidations")
	return err
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	contextErr := req.Context().Err()
	if contextErr != nil {
		httpbody.CloseRequestBody(req)
		return nil, contextErr
	}
	reqCC := parseCacheControl(req.Header)
	bypass := storageBypass(req)
	var query []byte
	if req.Method == semantics.MethodQuery && bypass == "" && (!reqCC.noStore || reqCC.onlyIfCached) {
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
		httpbody.CloseRequestBody(req)
		roundTrip := gatewayTimeout(req, bypass)
		return roundTrip, nil
	}
	// A no-store request may still be answered from storage (RFC 9111
	// §5.2.1.5), which is all only-if-cached allows.
	if bypass != "" || (reqCC.noStore && !reqCC.onlyIfCached) {
		resp, err := t.base.RoundTrip(req)
		if err == nil && !semantics.IsSafeMethod(req.Method) && resp.StatusCode < 400 {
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
func (t *Transport) answer(req *http.Request, read *cacheRead, reqCC cacheDirectives, wait flightWait) (*http.Response, error) {
	ctx := req.Context()
	for {
		entry, ok, storeErr := t.lookup(req, read)
		if storeErr != nil {
			t.observeError(ctx, OpRead, storeErr)
			wait.limit = 0 // nothing a flight stores can be read
		}
		err := ctx.Err()
		if err != nil {
			httpbody.CloseRequestBody(req)
			return nil, err
		}
		policy, fwd := reusePolicy{}, "fwd=miss"
		if ok && varyMatches(entry, req) {
			policy, fwd = t.reusePolicy(entry, reqCC), "fwd=stale"
			resp := t.serveStored(req, *read, policy, wait)
			if resp != nil {
				httpbody.CloseRequestBody(req)
				return resp, nil
			}
		}
		if reqCC.onlyIfCached {
			httpbody.CloseRequestBody(req)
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
			httpbody.CloseRequestBody(req)
			return nil, err
		}
	}
}

// serveStored answers req with policy's entry, or returns nil when the entry
// needs validation first.
func (t *Transport) serveStored(req *http.Request, read cacheRead, policy reusePolicy, wait flightWait) *http.Response {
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
func (t *Transport) lead(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
	abandoned := true // also when the base transport panics
	defer func() { read.land(abandoned) }()
	resp, err := t.forward(req, read, policy)
	abandoned = req.Context().Err() != nil
	return resp, err
}

// forward answers req from the origin, by validating policy's entry if it has
// one.
func (t *Transport) forward(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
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
func (t *Transport) reusePolicy(entry *Response, req cacheDirectives) reusePolicy {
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
func (t *Transport) validateSync(req *http.Request, read cacheRead, policy reusePolicy) (*http.Response, error) {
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
				httpbody.DrainAndClose(req.Context(), resp.Body, httpbody.MaxDiscardBytes)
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
func (t *Transport) applyNotModified(req *http.Request, read cacheRead, entry *Response, resp *http.Response, requestTime time.Time) (*Response, error) {
	ctx := req.Context()
	usable, refresh := validationMatch(entry.Header, resp.Header)
	if !usable {
		t.retire(ctx, &read)
		return nil, nil
	}
	httpbody.DrainAndClose(ctx, resp.Body, httpbody.MaxDiscardBytes)
	var updated *Response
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
		paused := read.stripe.paused()
		if paused {
			return updated, ErrDisabled
		}
		return updated, nil
	}
	_, err := t.put(ctx, read, updated)
	if err != nil {
		// A stricter 304 policy must retire the older metadata even when
		// cancellation prevents entering the store.
		if !storedNothing(err) {
			t.pause(read.stripe)
		}
		t.observeError(ctx, OpWrite, err)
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

func (t *Transport) fetch(req *http.Request, read cacheRead, status string) (*http.Response, error) {
	requestTime := time.Now()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.storeResponse(req, read, resp, requestTime, status)
	return resp, nil
}

// Restore buffered bytes even on overflow or read failure.
func (t *Transport) storeResponse(req *http.Request, read cacheRead, resp *http.Response, requestTime time.Time, status string) {
	paused := read.stripe.paused()
	if paused {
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

	body, complete, readErr := httpbody.ReadUpTo(resp.Body, httpbody.ExpectedSize(resp), t.maxBodyBytes)
	switch {
	case readErr != nil:
		// A truncated body must not look like a successful empty one.
		resp.Body = httpbody.Prefixed{Reader: io.MultiReader(bytes.NewReader(body), httpbody.ErrReader{Err: readErr}), Closer: resp.Body}
		return
	case !complete:
		read.stripe.markSolo(read.entry, true)
		resp.Body = httpbody.Prefixed{Reader: io.MultiReader(bytes.NewReader(body), resp.Body), Closer: resp.Body}
		return
	}
	_ = resp.Body.Close() // fully read; a close error cannot change what was received
	resp.Body = io.NopCloser(bytes.NewReader(body))

	entry := &Response{
		StatusCode:   resp.StatusCode,
		Header:       resp.Header.Clone(),
		Body:         body,
		RequestTime:  requestTime,
		ResponseTime: time.Now(),
		VaryHeaders:  varyValues(resp.Header, req),
	}
	stored, err := t.put(req.Context(), read, entry)
	if err != nil {
		t.observeError(req.Context(), OpWrite, err)
		resp.Header.Set("Cache-Status", cacheStatusName+"; "+status+"; detail=store-error")
	} else if stored {
		resp.Header.Set("Cache-Status", cacheStatusName+"; "+status+"; stored")
	}
}

// lookup returns the response stored for req, which may still need validating,
// and leaves read at the version of the variant req selects.
func (t *Transport) lookup(req *http.Request, read *cacheRead) (*Response, bool, error) {
	ctx := req.Context()
	s := read.stripe
	resting := s.resting()
	if resting {
		return nil, false, ErrDisabled
	}
	err := s.lock(ctx)
	if err != nil {
		return nil, false, err
	}
	defer s.unlock()
	usable := s.resume()
	if !usable {
		return nil, false, ErrDisabled
	}
	entry, ok, err := t.get(ctx, s, read.entry)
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
		entry, ok, err = t.get(ctx, s, read.stored)
		if err != nil {
			return nil, false, err
		}
	}
	paused := s.paused()
	if paused {
		return nil, false, nil
	}
	return entry, ok, nil
}

// Revalidation must leave sibling queries free to publish their own results.
func (t *Transport) retire(ctx context.Context, read *cacheRead) {
	s := read.stripe
	err := s.lock(ctx)
	if err != nil {
		t.pause(s)
		t.observeError(ctx, OpDelete, err)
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
		t.pause(s)
		t.observeError(ctx, OpDelete, err)
		return
	}
	s.changed()
}

func stripeOf(key string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key)) // hash.Hash writes never fail
	n := int(h.Sum32() % invalidationStripes)
	return n
}

// Check the generation and publish under one lock to prevent stale fills.
// The caller owns entry, whose Set-Cookie put removes.
func (t *Transport) put(ctx context.Context, read cacheRead, entry *Response) (bool, error) {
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
	superseded := s.paused() || s.predates(entry) || read.version.generation != read.generation
	if superseded {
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
			t.pause(s)
		}
		return false, err
	}
	s.changed()
	ok := !s.paused()
	return ok, nil
}

// storedNothing reports a Set failure whose outcome is certain: the store
// refused the entry for its size and holds nothing under the key, so the
// stripe need not fail closed.
func storedNothing(err error) bool {
	ok := errors.Is(err, ErrCapacity)
	return ok
}

// serve builds the response for a stored entry.
func (t *Transport) serve(req *http.Request, entry *Response, f freshness, status string) *http.Response {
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
func (t *Transport) beginRevalidation(read *cacheRead) bool {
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
func (t *Transport) revalidateInBackground(req *http.Request, read cacheRead, entry *Response) {
	started := t.beginRevalidation(&read)
	if !started {
		return
	}

	// Detached from the caller's cancellation (it has its response), bounded
	// by the revalidation timeout and stopped by Close.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), t.revalidateTimeout)
	stopOnClose := context.AfterFunc(t.closeCtx, cancel)
	clone := conditionalRequest(req.Clone(ctx), entry)
	if req.Method == semantics.MethodQuery {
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
				httpbody.DrainAndClose(ctx, resp.Body, httpbody.MaxDiscardBytes)
			}
			return
		}
		if resp.StatusCode >= 500 {
			httpbody.DrainAndClose(ctx, resp.Body, httpbody.MaxDiscardBytes)
			return // a failed refresh does not supersede the stale representation
		}
		t.retire(ctx, &read)
		t.storeResponse(clone, read, resp, requestTime, "fwd=stale")
		httpbody.DrainAndClose(ctx, resp.Body, httpbody.MaxDiscardBytes)
	}()
}

// invalidate removes stored responses a successful unsafe request made
// stale: the target URI and same-origin Location / Content-Location
// (RFC 9111 §4.4), within the caller's partitions.
func (t *Transport) invalidate(req *http.Request, resp *http.Response) {
	if resp.Header == nil {
		resp.Header = make(http.Header)
	}
	targets := []*url.URL{req.URL}
	for _, h := range []string{"Location", "Content-Location"} {
		v := resp.Header.Get(h)
		if v != "" {
			u, err := req.URL.Parse(v)
			matched := err == nil && origin.Of(u) == origin.Of(req.URL)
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
			t.pause(s)
			t.observeError(req.Context(), OpDelete, err)
			resp.Header.Set("Cache-Status", cacheStatusName+"; fwd=bypass; detail=invalidation-error")
			continue
		}
		s.invalidateTarget(target)
		// Without the index no variant can be served, so listing them only
		// frees their space.
		current, _, getErr := t.store.Get(req.Context(), target)
		err = t.store.Delete(req.Context(), target)
		if err != nil {
			t.pause(s)
		} else {
			s.changed()
			t.discard(req.Context(), decodeIndex(current).keys())
		}
		s.unlock()
		if getErr != nil {
			t.observeError(req.Context(), OpRead, getErr)
		}
		if err != nil {
			t.observeError(req.Context(), OpDelete, err)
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
	if req.Method != http.MethodGet && req.Method != semantics.MethodQuery {
		return "method"
	}
	if len(req.Trailer) != 0 {
		return "bypass"
	}
	encoded := semantics.DeclaredEncoded(req.Context())
	if encoded {
		return "bypass" // the store holds decoded bodies; this caller wants the encoded one
	}
	if req.Method == http.MethodGet && req.Body != nil && req.Body != http.NoBody {
		return "bypass" // a GET body has no defined meaning; send it to the origin as is
	}
	for _, h := range []string{"Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range"} {
		valuesFold := semantics.HeaderValuesFold(req.Header, h)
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

// conditionalRequest turns req into a validation request for entry.
func conditionalRequest(req *http.Request, entry *Response) *http.Request {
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
func refreshEntry(entry *Response, notModified *http.Response, req *http.Request, requestTime time.Time) *Response {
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
			values := requestValues(req, name)
			out[name] = slices.Clone(values) // the entry outlives the request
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
	values := semantics.HeaderValuesFold(req.Header, name)
	return values
}

// optionalWhitespace is RFC 9110's OWS: only SP and HTAB.
const optionalWhitespace = " \t"

// varyMatches reports whether req selects entry under its stored Vary.
func varyMatches(entry *Response, req *http.Request) bool {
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

// CloseIdleConnections forwards to the wrapped transport.
func (t *Transport) CloseIdleConnections() { httpbody.CloseIdleConnections(t.base) }

// Unwrap returns the wrapped transport.
func (t *Transport) Unwrap() http.RoundTripper { return t.base }
