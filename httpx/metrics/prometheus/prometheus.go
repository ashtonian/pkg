// Package prometheus reports an httpx client's events to Prometheus.
//
// [New] builds a [Hook] and registers it on the Registerer it is given. The
// hook is a [metrics.Hook]: hand it to [httpx.WithMetrics] and the
// client's requests, retries, cache results, breaker changes, limiter waits,
// rate-limit waits and refusals, and hedges reach the registry. It is also a
// Prometheus Collector, so the Registerer that took it can unregister it.
// Nothing is registered on the default registry.
//
// Every label value comes from a fixed set. The client label is the name
// given to New; the method label is a standard method or "other"; the rest
// are a status class, an error reason, a retry cause, a cache result, a
// breaker state or a budget kind. A request's URL, path, query and headers
// never become a label. Its origin does only through [WithOriginLabel],
// whose function maps origins to a set the caller bounds.
//
// One hook can serve several clients, which then share its client label.
// Hooks on one registry need different client names and the same choice of
// origin label, since Prometheus wants one set of label names per metric.
package prometheus

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ashtonian/pkg/httpx"
	"github.com/ashtonian/pkg/httpx/auth"
	"github.com/ashtonian/pkg/httpx/breaker"
	"github.com/ashtonian/pkg/httpx/limit"
	"github.com/ashtonian/pkg/httpx/metrics"
	"github.com/ashtonian/pkg/httpx/origin"
	"github.com/ashtonian/pkg/httpx/retry"
	"github.com/ashtonian/pkg/httpx/transport"
	prom "github.com/prometheus/client_golang/prometheus"
)

const namespace = "httpx"

const (
	labelClient      = "client"
	labelOrigin      = "origin"
	labelMethod      = "method"
	labelStatusClass = "status_class"
	labelReason      = "reason"
	labelCause       = "cause"
	labelResult      = "result"
	labelFrom        = "from"
	labelTo          = "to"
	labelState       = "state"
	labelKind        = "kind"
)

const (
	valueOther = "other"

	classError = "error"

	reasonCircuitOpen        = "circuit_open"
	reasonRateLimited        = "rate_limited"
	reasonLimiterTimeout     = "limiter_timeout"
	reasonAttemptTimeout     = "attempt_timeout"
	reasonDestinationRefused = "destination_refused"
	reasonAuthRefresh        = "auth_refresh"
	reasonCanceled           = "canceled"
	reasonDeadlineExceeded   = "deadline_exceeded"
	reasonTimeout            = "timeout"

	resultFresh = "fresh"
	resultStale = "stale"
	resultMiss  = "miss"

	kindRetry = "retry"
	kindHedge = "hedge"
)

// Option configures a Hook.
type Option func(*config)

type config struct {
	originLabel    func(origin.Origin) string
	originLabelSet bool
	buckets        []float64
	waitBuckets    []float64
}

// defaultRateWaitBuckets is the Prometheus client's DefBuckets and two
// bounds beyond its 10 s: a request can wait behind every request queued
// ahead of it, where a response slower than 10 s is rare.
func defaultRateWaitBuckets() []float64 {
	bounds := append(slices.Clone(prom.DefBuckets), 30, 60)
	return bounds
}

// WithOriginLabel adds an origin label to every metric. Its value is what
// label returns for the origin of the request's URL, or of the breaker for a
// circuit metric; a request without an http or https URL has the zero
// Origin. label must return the same value for the same origin, and must
// return values from a set the caller bounds: name the origins the service
// knows and give every other one a single value. Returning the host of an
// arbitrary URL gives the registry a series per host.
//
// The hook keeps the label of the first 256 scheme and host pairs its
// requests name, each of 264 bytes at most, and calls label once for each.
// For any other request and for every circuit metric it calls label on each
// event, so label must be cheap.
func WithOriginLabel(label func(origin.Origin) string) Option {
	option := func(cfg *config) {
		cfg.originLabel = label
		cfg.originLabelSet = true
	}
	return option
}

// WithDurationBuckets sets the upper bounds, in seconds, of the buckets of the
// request and the attempt duration histograms. They must increase. The default is the
// Prometheus client's DefBuckets, 5 ms to 10 s.
func WithDurationBuckets(bounds ...float64) Option {
	option := func(cfg *config) { cfg.buckets = slices.Clone(bounds) }
	return option
}

// WithRateWaitBuckets sets the upper bounds, in seconds, of the rate wait
// histogram's buckets. They must increase. The default is 5 ms to 60 s: the
// Prometheus client's DefBuckets, then 30 and 60.
func WithRateWaitBuckets(bounds ...float64) Option {
	option := func(cfg *config) { cfg.waitBuckets = slices.Clone(bounds) }
	return option
}

func (cfg config) validate(reg prom.Registerer, client string) error {
	var errs []error
	if reg == nil {
		errs = append(errs, invalidConfig("New requires a Registerer"))
	}
	if client == "" {
		errs = append(errs, invalidConfig("New requires a client name"))
	}
	if cfg.originLabelSet && cfg.originLabel == nil {
		errs = append(errs, invalidConfig("WithOriginLabel requires a non-nil function"))
	}
	if !increasing(cfg.buckets) {
		errs = append(errs, invalidConfig("WithDurationBuckets requires increasing bounds, got %v", cfg.buckets))
	}
	if !increasing(cfg.waitBuckets) {
		errs = append(errs, invalidConfig("WithRateWaitBuckets requires increasing bounds, got %v", cfg.waitBuckets))
	}
	err := errors.Join(errs...)
	return err
}

func invalidConfig(format string, args ...any) error {
	detail := fmt.Sprintf(format, args...)
	err := fmt.Errorf("%w: prometheus: %s", httpx.ErrInvalidConfig, detail)
	return err
}

func increasing(bounds []float64) bool {
	if len(bounds) == 0 {
		return false
	}
	previous := math.Inf(-1)
	for _, bound := range bounds {
		if math.IsNaN(bound) || bound <= previous {
			return false
		}
		previous = bound
	}
	return true
}

// Hook feeds a client's events to the metrics it collects. It is safe for
// concurrent use. Build one with New.
type Hook struct {
	// Embedded so an event httpx adds later is ignored, not a compile error.
	metrics.BaseHook

	originLabel  func(origin.Origin) string
	originLabels originLabels // originLabel's answers, by the URL's scheme and host
	collectors   []prom.Collector

	inFlight        *prom.GaugeVec
	duration        *prom.HistogramVec
	attempts        *prom.HistogramVec
	failures        *prom.CounterVec
	retries         *prom.CounterVec
	cache           *prom.CounterVec
	transitions     *prom.CounterVec
	tripped         *prom.GaugeVec
	limiterBlocked  *prom.CounterVec
	rateLimited     *prom.CounterVec
	rateWait        *prom.HistogramVec
	hedges          *prom.CounterVec
	hedgesWon       *prom.CounterVec
	budgetExhausted *prom.CounterVec
}

var (
	_ metrics.Hook   = (*Hook)(nil)
	_ prom.Collector = (*Hook)(nil)
)

// New registers a hook's metrics on reg and returns the hook. client names
// the client, or the group of clients, the hook is given to; it is the value
// of every metric's client label. The error matches httpx.ErrInvalidConfig
// for a nil reg, an empty client or an invalid option, and is the
// Registerer's own when it refuses the metrics: a second hook with the same
// client name on one registry is the Prometheus client's
// AlreadyRegisteredError.
func New(reg prom.Registerer, client string, opts ...Option) (*Hook, error) {
	cfg := config{buckets: prom.DefBuckets, waitBuckets: defaultRateWaitBuckets()}
	for _, opt := range opts {
		opt(&cfg)
	}
	err := cfg.validate(reg, client)
	if err != nil {
		return nil, err
	}
	hook := newHook(client, cfg)
	err = reg.Register(hook)
	if err != nil {
		err = fmt.Errorf("registering httpx metrics for client %q: %w", client, err)
		return nil, err
	}
	if hook.originLabel == nil {
		hook.exportZeros()
	}
	return hook, nil
}

// vectors builds a hook's metrics with the labels they all share.
type vectors struct {
	constLabels prom.Labels
	origin      bool
}

func (v vectors) labelNames(names []string) []string {
	if v.origin {
		names = append(names, labelOrigin)
	}
	return names
}

func (v vectors) counter(name, help string, names ...string) *prom.CounterVec {
	opts := prom.CounterOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels}
	labelNames := v.labelNames(names)
	vec := prom.NewCounterVec(opts, labelNames)
	return vec
}

func (v vectors) gauge(name, help string, names ...string) *prom.GaugeVec {
	opts := prom.GaugeOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels}
	labelNames := v.labelNames(names)
	vec := prom.NewGaugeVec(opts, labelNames)
	return vec
}

func (v vectors) histogram(name, help string, buckets []float64, names ...string) *prom.HistogramVec {
	opts := prom.HistogramOpts{Namespace: namespace, Name: name, Help: help, ConstLabels: v.constLabels, Buckets: buckets}
	labelNames := v.labelNames(names)
	vec := prom.NewHistogramVec(opts, labelNames)
	return vec
}

func newHook(client string, cfg config) *Hook {
	v := vectors{
		constLabels: prom.Labels{labelClient: client},
		origin:      cfg.originLabel != nil,
	}
	h := &Hook{originLabel: cfg.originLabel}
	h.inFlight = v.gauge("requests_in_flight",
		"Calls still inside the wrapped RoundTripper.")
	h.duration = v.histogram("request_duration_seconds",
		"Duration of the wrapped round trip, including errors, waits and any cache buffering.",
		cfg.buckets, labelMethod, labelStatusClass)
	h.attempts = v.histogram("attempt_duration_seconds",
		"Duration of each attempt the retry layer sent, including errors and waits below it.",
		cfg.buckets, labelMethod, labelStatusClass)
	h.failures = v.counter("request_errors_total",
		"Round trips that returned an error and no response.",
		labelMethod, labelReason)
	h.retries = v.counter("retries_total",
		"Retries scheduled before backoff, including waits canceled before the next attempt.",
		labelMethod, labelCause)
	h.cache = v.counter("cache_requests_total",
		"Requests the cache answered from storage, fresh or stale, or could not.",
		labelResult)
	h.transitions = v.counter("circuit_transitions_total",
		"Circuit breaker state changes.",
		labelFrom, labelTo)
	h.tripped = v.gauge("circuit_breakers_tripped",
		"Origins whose circuit breaker is open or half-open.",
		labelState)
	h.limiterBlocked = v.counter("limiter_blocked_total",
		"Requests that found every concurrency slot taken and waited for one.")
	h.rateLimited = v.counter("rate_limited_total",
		"Requests the rate limiter refused.")
	h.rateWait = v.histogram("rate_wait_seconds",
		"How long a request that found no rate limiter token free had to wait for one.",
		cfg.waitBuckets)
	h.hedges = v.counter("hedges_total",
		"Hedge attempts sent.")
	h.hedgesWon = v.counter("hedges_won_total",
		"Responses that came from a hedge attempt and not from the first.")
	h.budgetExhausted = v.counter("budget_exhausted_total",
		"Retries and hedges the retry budget did not allow.",
		labelKind)
	h.collectors = []prom.Collector{
		h.inFlight, h.duration, h.attempts, h.failures, h.retries, h.cache, h.transitions, h.tripped,
		h.limiterBlocked, h.rateLimited, h.rateWait, h.hedges, h.hedgesWon, h.budgetExhausted,
	}
	return h
}

// exportZeros creates the series whose labels are known before any event, so
// a scrape shows them at zero and a rate or an alert on them has a start.
func (h *Hook) exportZeros() {
	h.inFlight.WithLabelValues()
	h.limiterBlocked.WithLabelValues()
	h.rateLimited.WithLabelValues()
	h.rateWait.WithLabelValues()
	h.hedges.WithLabelValues()
	h.hedgesWon.WithLabelValues()
	for _, result := range []string{resultFresh, resultStale, resultMiss} {
		h.cache.WithLabelValues(result)
	}
	for _, state := range []breaker.State{breaker.StateOpen, breaker.StateHalfOpen} {
		label := state.String()
		h.tripped.WithLabelValues(label)
	}
	// The changes an httpx breaker reports: it opens, probes, and from a
	// probe opens again or closes, and a reset or dropped breaker goes
	// straight to closed.
	changes := []struct{ from, to breaker.State }{
		{from: breaker.StateClosed, to: breaker.StateOpen},
		{from: breaker.StateOpen, to: breaker.StateHalfOpen},
		{from: breaker.StateHalfOpen, to: breaker.StateOpen},
		{from: breaker.StateHalfOpen, to: breaker.StateClosed},
		{from: breaker.StateOpen, to: breaker.StateClosed},
	}
	for _, change := range changes {
		from := change.from.String()
		to := change.to.String()
		h.transitions.WithLabelValues(from, to)
	}
	for _, kind := range []string{kindRetry, kindHedge} {
		h.budgetExhausted.WithLabelValues(kind)
	}
}

// Describe implements the Prometheus Collector.
func (h *Hook) Describe(ch chan<- *prom.Desc) {
	for _, c := range h.collectors {
		c.Describe(ch)
	}
}

// Collect implements the Prometheus Collector.
func (h *Hook) Collect(ch chan<- prom.Metric) {
	for _, c := range h.collectors {
		c.Collect(ch)
	}
}

// labels returns the label values of an event. values end with the origin's
// label, which labels leaves out when the metrics have no origin label: the
// caller's argument list is then the room for it, and nothing is allocated.
func (h *Hook) labels(values ...string) []string {
	if h.originLabel == nil {
		values = values[:len(values)-1]
	}
	return values
}

// labelOf is the origin label of o, and "" when the metrics have none.
func (h *Hook) labelOf(o origin.Origin) string {
	if h.originLabel == nil {
		return ""
	}
	label := h.originLabel(o)
	// The client panics on a label value that is not UTF-8, and a host can
	// carry percent-decoded bytes that are not.
	label = strings.ToValidUTF8(label, "\uFFFD")
	return label
}

// authority is a URL's scheme and host as the URL writes them: what its
// origin, and so its origin label, is read from.
type authority struct{ scheme, host string }

// An originLabels holds maxRememberedAuthorities authorities at most, none
// longer than maxRememberedAuthorityLen bytes, which is room for https, the
// longest DNS name and a port. The label of any other is worked out on each
// event.
const (
	maxRememberedAuthorities  = 256
	maxRememberedAuthorityLen = 264
)

// originLabels remembers the origin label of each authority: a client sends
// to the same few, and working a label out builds two strings per event.
type originLabels struct {
	known atomic.Pointer[map[authority]string] // replaced, never changed
	mu    sync.Mutex                           // serializes the replacements
}

func (l *originLabels) load(key authority) (string, bool) {
	known := l.known.Load()
	if known == nil {
		return "", false
	}
	label, ok := (*known)[key]
	return label, ok
}

func (l *originLabels) store(key authority, label string) {
	if len(key.scheme)+len(key.host) > maxRememberedAuthorityLen {
		return
	}
	known := l.known.Load()
	if known != nil && len(*known) >= maxRememberedAuthorities {
		return // full: every later event of a new authority comes here, so take no lock
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	next := map[authority]string{}
	known = l.known.Load()
	if known != nil {
		if len(*known) >= maxRememberedAuthorities {
			return
		}
		next = maps.Clone(*known)
	}
	// A key of its own: the URL's strings would keep the whole URL.
	key = authority{scheme: strings.Clone(key.scheme), host: strings.Clone(key.host)}
	next[key] = label
	l.known.Store(&next)
}

// OnRequest counts a round trip as in flight.
func (h *Hook) OnRequest(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	h.inFlight.WithLabelValues(labels...).Inc()
}

// OnResponse records the round trip's duration under its method and status
// class and, when it returned an error, counts the error under its reason.
func (h *Hook) OnResponse(req *http.Request, resp *http.Response, duration time.Duration, err error) {
	originLabel := h.requestLabel(req)
	method := methodLabel(req)
	class := statusClass(resp, err)
	inFlightLabels := h.labels(originLabel)
	h.inFlight.WithLabelValues(inFlightLabels...).Dec()
	durationLabels := h.labels(method, class, originLabel)
	seconds := duration.Seconds()
	h.duration.WithLabelValues(durationLabels...).Observe(seconds)
	if err == nil {
		return
	}
	reason := errorReason(req, err)
	failureLabels := h.labels(method, reason, originLabel)
	h.failures.WithLabelValues(failureLabels...).Inc()
}

// OnAttempt records an attempt's duration under its method and status class.
// The retry layer reports it from httpx v0.16.0.
func (h *Hook) OnAttempt(req *http.Request, _ int, resp *http.Response, duration time.Duration, err error) {
	originLabel := h.requestLabel(req)
	method := methodLabel(req)
	class := statusClass(resp, err)
	labels := h.labels(method, class, originLabel)
	seconds := duration.Seconds()
	h.attempts.WithLabelValues(labels...).Observe(seconds)
}

// OnRetry counts a scheduled retry under its cause before the wait.
func (h *Hook) OnRetry(req *http.Request, _ int, cause retry.Cause, _ error) {
	originLabel := h.requestLabel(req)
	method := methodLabel(req)
	label := causeLabel(cause)
	labels := h.labels(method, label, originLabel)
	h.retries.WithLabelValues(labels...).Inc()
}

// OnCacheHit counts a response served from the cache as fresh or stale.
func (h *Hook) OnCacheHit(req *http.Request, fresh bool) {
	originLabel := h.requestLabel(req)
	result := resultStale
	if fresh {
		result = resultFresh
	}
	labels := h.labels(result, originLabel)
	h.cache.WithLabelValues(labels...).Inc()
}

// OnCacheMiss counts a request the cache could not answer from storage.
func (h *Hook) OnCacheMiss(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(resultMiss, originLabel)
	h.cache.WithLabelValues(labels...).Inc()
}

// OnCircuitStateChange counts the change and moves the origin's breaker
// between the tripped gauge's states. httpx reports a dropped or reset
// breaker as a change to closed, so the gauge returns to zero with it.
func (h *Hook) OnCircuitStateChange(o origin.Origin, from, to breaker.State) {
	originLabel := h.labelOf(o)
	fromLabel := from.String()
	toLabel := to.String()
	changeLabels := h.labels(fromLabel, toLabel, originLabel)
	h.transitions.WithLabelValues(changeLabels...).Inc()
	if from != breaker.StateClosed {
		leftLabels := h.labels(fromLabel, originLabel)
		h.tripped.WithLabelValues(leftLabels...).Dec()
	}
	if to != breaker.StateClosed {
		enteredLabels := h.labels(toLabel, originLabel)
		h.tripped.WithLabelValues(enteredLabels...).Inc()
	}
}

// OnLimiterBlocked counts a request that waited for a concurrency slot.
func (h *Hook) OnLimiterBlocked(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	h.limiterBlocked.WithLabelValues(labels...).Inc()
}

// OnRateLimited counts a request the rate limiter refused.
func (h *Hook) OnRateLimited(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	h.rateLimited.WithLabelValues(labels...).Inc()
}

// OnRateWait observes how long a request has to wait for a rate limiter
// token, which the limiter reports when the wait begins.
func (h *Hook) OnRateWait(req *http.Request, wait time.Duration) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	seconds := wait.Seconds()
	h.rateWait.WithLabelValues(labels...).Observe(seconds)
}

// OnHedge counts a hedge attempt sent.
func (h *Hook) OnHedge(req *http.Request, _ int) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	h.hedges.WithLabelValues(labels...).Inc()
}

// OnHedgeWon counts a response that came from a hedge attempt.
func (h *Hook) OnHedgeWon(req *http.Request, _ int) {
	originLabel := h.requestLabel(req)
	labels := h.labels(originLabel)
	h.hedgesWon.WithLabelValues(labels...).Inc()
}

// OnRetryBudgetExhausted counts a retry the retry budget did not allow.
func (h *Hook) OnRetryBudgetExhausted(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(kindRetry, originLabel)
	h.budgetExhausted.WithLabelValues(labels...).Inc()
}

// OnHedgeBudgetExhausted counts a hedge the retry budget did not allow.
func (h *Hook) OnHedgeBudgetExhausted(req *http.Request) {
	originLabel := h.requestLabel(req)
	labels := h.labels(kindHedge, originLabel)
	h.budgetExhausted.WithLabelValues(labels...).Inc()
}

// requestLabel is the origin label of req, and "" when the metrics have none.
func (h *Hook) requestLabel(req *http.Request) string {
	if h.originLabel == nil {
		return ""
	}
	if req == nil || req.URL == nil {
		label := h.labelOf(origin.Origin{})
		return label
	}
	key := authority{scheme: req.URL.Scheme, host: req.URL.Host}
	label, ok := h.originLabels.load(key)
	if ok {
		return label
	}
	o := origin.Of(req.URL)
	label = h.labelOf(o)
	h.originLabels.store(key, label)
	return label
}

// methodLabel bounds the method label: a caller can send any token as a
// method.
func methodLabel(req *http.Request) string {
	if req == nil {
		return valueOther
	}
	switch req.Method {
	case "":
		return http.MethodGet
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace, httpx.MethodQuery:
		return req.Method
	default:
		return valueOther
	}
}

func statusClass(resp *http.Response, err error) string {
	if err != nil || resp == nil {
		return classError
	}
	switch resp.StatusCode / 100 {
	case 1:
		return "1xx"
	case 2:
		return "2xx"
	case 3:
		return "3xx"
	case 4:
		return "4xx"
	case 5:
		return "5xx"
	default:
		return valueOther
	}
}

// errorReason names what refused or ended req's round trip. httpx's own
// refusals come first: an attempt timeout also matches the deadline it wraps.
func errorReason(req *http.Request, err error) string {
	switch {
	case errors.Is(err, breaker.ErrOpen):
		return reasonCircuitOpen
	case errors.Is(err, limit.ErrRateLimited):
		return reasonRateLimited
	case errors.Is(err, limit.ErrAcquireTimeout):
		return reasonLimiterTimeout
	case errors.Is(err, retry.ErrAttemptTimeout):
		return reasonAttemptTimeout
	case errors.Is(err, transport.ErrDestinationRefused):
		return reasonDestinationRefused
	case errors.Is(err, auth.ErrRefresh):
		return reasonAuthRefresh
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadlineExceeded
	}
	if req != nil {
		reason := contextReason(req.Context())
		if reason != "" {
			return reason
		}
	}
	netErr, ok := errors.AsType[net.Error](err)
	if ok && netErr.Timeout() {
		return reasonTimeout
	}
	return valueOther
}

// contextReason reports how ctx ended, or "" while it has not. A round trip
// that http.Client.Timeout ends can return an error that matches no context
// error: net/http stops the transport and expires the request's context at
// the same instant, and the transport's own error can come first. So a
// deadline that has passed counts before the context reports it, which is
// also how net/http decides the request timed out.
func contextReason(ctx context.Context) string {
	err := ctx.Err()
	switch {
	case errors.Is(err, context.Canceled):
		return reasonCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return reasonDeadlineExceeded
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return ""
	}
	now := time.Now()
	if now.Before(deadline) {
		return ""
	}
	return reasonDeadlineExceeded
}

// causeLabel bounds the cause label to the causes this version knows.
func causeLabel(cause retry.Cause) string {
	switch cause {
	case retry.CauseStatus, retry.CauseNetwork, retry.CauseTimeout:
		label := string(cause)
		return label
	default:
		return string(retry.CauseUnknown)
	}
}
